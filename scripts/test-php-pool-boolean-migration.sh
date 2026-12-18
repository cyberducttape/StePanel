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
php_admin_flag[display_errors] = 0
php_admin_flag[opcache.enable] = 1
php_admin_value[memory_limit] = 128M
EOF
chmod 0640 "$pool"
install_php_pool_normalize_legacy_flags "$pool"
[[ $INSTALL_PHP_POOL_FLAGS_CHANGED == 1 ]] || { echo 'legacy PHP-FPM flags were not migrated' >&2; exit 1; }
grep -Fxq 'php_admin_flag[display_errors] = off' "$pool"
grep -Fxq 'php_admin_flag[opcache.enable] = on' "$pool"
grep -Fxq 'php_admin_value[memory_limit] = 128M' "$pool"
[[ $(stat -c '%a' -- "$pool") == 640 ]] || { echo 'pool mode changed during migration' >&2; exit 1; }

first_hash=$(sha256sum -- "$pool")
install_php_pool_normalize_legacy_flags "$pool"
[[ $INSTALL_PHP_POOL_FLAGS_CHANGED == 0 && $(sha256sum -- "$pool") == "$first_hash" ]] || {
  echo 'PHP-FPM flag migration is not idempotent' >&2
  exit 1
}

foreign="$work/foreign.conf"
printf '%s\n' '[foreign]' 'php_admin_flag[display_errors] = 0' > "$foreign"
before=$(sha256sum -- "$foreign")
install_php_pool_normalize_legacy_flags "$foreign"
[[ $INSTALL_PHP_POOL_FLAGS_CHANGED == 0 && $(sha256sum -- "$foreign") == "$before" ]] || {
  echo 'unmanaged PHP-FPM configuration was modified' >&2
  exit 1
}

ln -s -- "$pool" "$work/linked.conf"
if install_php_pool_normalize_legacy_flags "$work/linked.conf" 2>/dev/null; then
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
php_admin_flag[display_errors] = 0
php_admin_flag[opcache.enable] = 1
EOF
  original=$(sha256sum -- "$candidate")
  status=0
  if PATH="$failbin:$PATH" FAIL_COMMAND="$command" \
      bash -c '. "$1"; install_php_pool_normalize_legacy_flags "$2"' _ \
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

# A failed directory sync happens after rename: report the uncertain durability
# and expose that the semantic-preserving replacement has already occurred.
candidate="$work/failure-parent-sync.conf"
cat > "$candidate" <<'EOF'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-failure]
php_admin_flag[display_errors] = 0
EOF
status=0
if PATH="$failbin:$PATH" FAIL_SYNC_PARENT="$work" \
    bash -c '. "$1"; install_php_pool_normalize_legacy_flags "$2"' _ \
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
php_admin_flag[display_errors] = 0
EOF
PATH="$no_label_bin:$PATH" bash -c '. "$1"; install_php_pool_normalize_legacy_flags "$2"' _ \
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
