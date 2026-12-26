#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-php-pool-migration.sh
. "$root/deploy/lib/install-php-pool-migration.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "PHP-FPM migration contract: $*" >&2; exit 1; }

pool="$work/stepanel-shop.conf"
cat > "$pool" <<'EOF'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-shop]
pm = ondemand
pm.process_idle_timeout = 10s
php_admin_flag[display_errors] = 0
php_admin_flag[opcache.enable] = 1
php_admin_value[memory_limit] = 128M
EOF
chmod 0640 "$pool"
install_php_pool_migrate_managed_settings "$pool"
[[ $INSTALL_PHP_POOL_SETTINGS_CHANGED == 1 ]] || { echo 'legacy PHP-FPM settings were not migrated' >&2; exit 1; }
grep -Fxq 'pm.process_idle_timeout = 60s' "$pool"
grep -Fxq 'php_admin_flag[display_errors] = off' "$pool"
grep -Fxq 'php_admin_flag[opcache.enable] = on' "$pool"
grep -Fxq 'php_admin_value[memory_limit] = 128M' "$pool"
[[ $(stat -c '%a' -- "$pool") == 640 ]] || { echo 'pool mode changed during migration' >&2; exit 1; }

first_hash=$(sha256sum -- "$pool")
install_php_pool_migrate_managed_settings "$pool"
[[ $INSTALL_PHP_POOL_SETTINGS_CHANGED == 0 && $(sha256sum -- "$pool") == "$first_hash" ]] || {
  echo 'PHP-FPM settings migration is not idempotent' >&2
  exit 1
}

# Existing managed pools with valid boolean syntax still need the timeout
# update. Historical managed pools without an explicit timeout receive it too.
idle_only="$work/stepanel-idle-only.conf"
cat > "$idle_only" <<'EOF'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-idle-only]
pm = ondemand
pm.process_idle_timeout = 10s
php_admin_flag[display_errors] = off
EOF
install_php_pool_migrate_managed_settings "$idle_only"
[[ $INSTALL_PHP_POOL_SETTINGS_CHANGED == 1 ]] || fail 'idle-only migration was skipped'
grep -Fxq 'pm.process_idle_timeout = 60s' "$idle_only" || fail 'idle-only migration retained the 10-second timeout'

missing_timeout="$work/stepanel-missing-timeout.conf"
cat > "$missing_timeout" <<'EOF'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-missing-timeout]
pm = ondemand
php_admin_flag[display_errors] = off
EOF
install_php_pool_migrate_managed_settings "$missing_timeout"
[[ $INSTALL_PHP_POOL_SETTINGS_CHANGED == 1 ]] || fail 'managed pool without an idle timeout was not updated'
grep -Fxq 'pm.process_idle_timeout = 60s' "$missing_timeout" || fail 'missing idle timeout was not inserted'

duplicate="$work/stepanel-duplicate.conf"
printf '%s\n' '; Managed by StePanel. Manual changes will be replaced.' '[stepanel-duplicate]' 'pm = ondemand' 'pm.process_idle_timeout = 10s' 'pm.process_idle_timeout = 60s' > "$duplicate"
before=$(sha256sum -- "$duplicate")
if install_php_pool_migrate_managed_settings "$duplicate" 2>/dev/null; then
  fail 'duplicate idle-timeout configuration was accepted'
fi
[[ $(sha256sum -- "$duplicate") == "$before" ]] || fail 'duplicate migration modified its original pool'

nondefault_timeout="$work/stepanel-nondefault-timeout.conf"
printf '%s\n' '; Managed by StePanel. Manual changes will be replaced.' '[stepanel-nondefault-timeout]' 'pm = ondemand' 'pm.process_idle_timeout = 30s' > "$nondefault_timeout"
install_php_pool_migrate_managed_settings "$nondefault_timeout"
[[ $INSTALL_PHP_POOL_SETTINGS_CHANGED == 1 ]] || fail 'managed nondefault timeout was not normalized'
grep -Fxq 'pm.process_idle_timeout = 60s' "$nondefault_timeout" || fail 'managed nondefault timeout was not replaced'

foreign="$work/foreign.conf"
printf '%s\n' '[foreign]' 'php_admin_flag[display_errors] = 0' > "$foreign"
before=$(sha256sum -- "$foreign")
install_php_pool_migrate_managed_settings "$foreign"
[[ $INSTALL_PHP_POOL_SETTINGS_CHANGED == 0 && $(sha256sum -- "$foreign") == "$before" ]] || {
  echo 'unmanaged PHP-FPM configuration was modified' >&2
  exit 1
}

ln -s -- "$pool" "$work/linked.conf"
if install_php_pool_migrate_managed_settings "$work/linked.conf" 2>/dev/null; then
  echo 'symlinked PHP-FPM pool was accepted' >&2
  exit 1
fi

# Inject command failures while the helper is called in a conditional, where
# errexit cannot be relied on. Every pre-replacement failure must leave the
# original byte-for-byte intact and remove its temporary file.
failbin="$work/failbin"
mkdir -p "$failbin"
for command in grep mktemp cp sed sync mv; do
  cat > "$failbin/$command" <<'EOF'
#!/usr/bin/env bash
name=${0##*/}
if [[ ${FAIL_COMMAND:-} == "$name" ]]; then exit 97; fi
if [[ $name == sync && -n ${FAIL_SYNC_PARENT:-} ]]; then
  for argument in "$@"; do
    [[ $argument != "$FAIL_SYNC_PARENT" ]] || exit 97
  done
fi
exec "/usr/bin/$name" "$@"
EOF
  chmod 0700 "$failbin/$command"
done
for command in grep mktemp cp sed sync mv; do
  candidate="$work/failure-$command.conf"
  cat > "$candidate" <<'EOF'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-failure]
pm = ondemand
pm.process_idle_timeout = 10s
php_admin_flag[display_errors] = 0
php_admin_flag[opcache.enable] = 1
EOF
  original=$(sha256sum -- "$candidate")
  status=0
  if PATH="$failbin:$PATH" FAIL_COMMAND="$command" \
      bash -c '. "$1"; install_php_pool_migrate_managed_settings "$2"' _ \
      "$root/deploy/lib/install-php-pool-migration.sh" "$candidate"; then
    fail "injected $command failure was ignored"
  else
    status=$?
  fi
  [[ $status != 0 ]] || fail "injected $command failure returned success"
  if [[ $command != mv ]]; then
    [[ $(sha256sum -- "$candidate") == "$original" ]] || fail "$command failure changed the original pool"
  else
    [[ $(sha256sum -- "$candidate") == "$original" ]] || fail 'failed atomic rename changed the original pool'
  fi
  if compgen -G "$work/.stepanel-pool-migration.*" >/dev/null; then
    fail "$command failure left a staged pool behind"
  fi
done

# Marker inspection has a three-state contract: an ordinary absent marker is
# unmanaged, while an I/O/command error is unknown and must fail closed.
candidate="$work/marker-inspection-error.conf"
printf '%s\n' '[stepanel-marker-error]' 'pm = ondemand' > "$candidate"
status=0
if PATH="$failbin:$PATH" FAIL_COMMAND=grep \
    bash -c '. "$1"; install_php_pool_managed_marker "$2"' _ \
    "$root/deploy/lib/install-php-pool-migration.sh" "$candidate" \
    2>"$work/marker-inspection-error.log"; then
  fail 'PHP-FPM marker inspection error was treated as an unmanaged pool'
else
  status=$?
fi
[[ $status == 2 ]] || fail "marker inspection error returned $status instead of the unknown state"
grep -Fq 'Could not inspect PHP-FPM pool ownership marker' "$work/marker-inspection-error.log" ||
  fail 'marker inspection error omitted actionable diagnostics'
status=0
if PATH="$failbin:$PATH" FAIL_COMMAND=grep \
    bash -c '. "$1"; install_php_pool_has_legacy_boolean_flags "$2"' _ \
    "$root/deploy/lib/install-php-pool-migration.sh" "$candidate" \
    2>"$work/boolean-inspection-error.log"; then
  fail 'PHP-FPM boolean inspection error was treated as no legacy setting'
else
  status=$?
fi
[[ $status == 2 ]] || fail "boolean inspection error returned $status instead of the unknown state"
grep -Fq 'Could not inspect PHP-FPM boolean settings' "$work/boolean-inspection-error.log" ||
  fail 'boolean inspection error omitted actionable diagnostics'
grep -Fq 'install_php_pool_managed_marker "$pool_path"' "$root/install.sh" ||
  fail 'installer bypasses fail-closed PHP-FPM marker inspection'
grep -Fq 'install_php_pool_has_legacy_boolean_flags "$pool_path"' "$root/install.sh" ||
  fail 'installer bypasses fail-closed PHP-FPM setting inspection'

# A failed directory sync happens after rename: report the uncertain durability
# and expose that the semantic-preserving replacement has already occurred.
candidate="$work/failure-parent-sync.conf"
cat > "$candidate" <<'EOF'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-failure]
pm = ondemand
pm.process_idle_timeout = 10s
php_admin_flag[display_errors] = 0
EOF
status=0
if PATH="$failbin:$PATH" FAIL_SYNC_PARENT="$work" \
    bash -c '. "$1"; install_php_pool_migrate_managed_settings "$2"' _ \
    "$root/deploy/lib/install-php-pool-migration.sh" "$candidate" 2>"$work/parent-sync.err"; then
  fail 'parent-directory sync failure was ignored'
else
  status=$?
fi
[[ $status != 0 && $(cat "$work/parent-sync.err") == *'durability is unconfirmed'* ]] || fail 'parent sync failure was not actionable'
grep -Fxq 'php_admin_flag[display_errors] = off' "$candidate" || fail 'the replaced pool is incomplete after directory-sync failure'

# Ubuntu runners do not have SELinux xattrs, and stat -c %C returns an error
# there. ls -Z reports an unknown label with success; migration must still work.
no_label_bin="$work/no-label-bin"
mkdir -p "$no_label_bin"
cat > "$no_label_bin/ls" <<'EOF'
#!/usr/bin/env bash
if [[ ${1:-} == -Zd ]]; then
  printf '? %s\n' "${@: -1}"
  exit 0
fi
exec /usr/bin/ls "$@"
EOF
chmod 0700 "$no_label_bin/ls"
candidate="$work/no-selinux-label.conf"
cat > "$candidate" <<'EOF'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-no-label]
pm = ondemand
pm.process_idle_timeout = 10s
php_admin_flag[display_errors] = 0
EOF
PATH="$no_label_bin:$PATH" bash -c '. "$1"; install_php_pool_migrate_managed_settings "$2"' _ \
  "$root/deploy/lib/install-php-pool-migration.sh" "$candidate"
grep -Fxq 'php_admin_flag[display_errors] = off' "$candidate" || fail 'an unavailable SELinux label prevented migration'

# Full PHP-FPM configuration validation must fail closed and retain the
# validator's diagnostic. The same contract is used before and after package
# installation by install.sh.
validator="$work/php-fpm-validator"
cat > "$validator" <<'EOF'
#!/usr/bin/env bash
printf 'injected complete configuration diagnostic\n' >&2
exit "${VALIDATOR_STATUS:-0}"
EOF
chmod 0700 "$validator"
validation_log="$work/php-fpm-validation.log"
install_php_pool_validate_config "$validator" "$validation_log" 'before package installation'
[[ ! -e $validation_log ]] || fail 'successful PHP-FPM validation retained its temporary log'
if VALIDATOR_STATUS=42 install_php_pool_validate_config "$validator" "$validation_log" 'before package installation' 2>"$work/php-fpm-validation.err"; then
  fail 'failed PHP-FPM configuration validation was ignored'
fi
grep -Fq 'injected complete configuration diagnostic' "$work/php-fpm-validation.err" || fail 'PHP-FPM validation failure omitted the validator diagnostic'
grep -Fq 'before package installation' "$work/php-fpm-validation.err" || fail 'PHP-FPM validation failure omitted its phase'

preflight_validation_line=$(grep -n "'before package scripts can restart the service'" "$root/install.sh" | head -n 1 | cut -d: -f1)
package_phase_line=$(grep -n '^install_phase "installing base PHP and host utility packages"' "$root/install.sh" | cut -d: -f1)
[[ -n $preflight_validation_line && -n $package_phase_line && $preflight_validation_line -lt $package_phase_line ]] || \
  fail 'complete PHP-FPM configuration validation does not precede package scripts'

echo 'legacy PHP-FPM migration is atomic, validated before package restarts, metadata-preserving, and fail-closed'
