#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
. "$root/deploy/lib/install-php-pool-migration.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "PHP-FPM installer rollback contract: $*" >&2; exit 1; }

if (( EUID != 0 )); then
  echo 'PHP-FPM installer rollback contract requires root (or a root-mapped user namespace)' >&2
  exit 77
fi

pool_dir="$work/pools"
backup_root="$work/rollback"
install -d -o root -g root -m 0755 "$pool_dir"
pool="$pool_dir/stepanel-shop.conf"
cat > "$pool" <<'POOL'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-shop]
pm = ondemand
pm.process_idle_timeout = 10s
php_admin_flag[display_errors] = 0
php_admin_flag[opcache.enable] = 1
POOL
chown root:root "$pool"
chmod 0640 "$pool"
original_hash=$(sha256sum -- "$pool" | cut -d' ' -f1)
original_metadata=$(stat -c '%u:%g:%a' -- "$pool")

declare -A EARLY_PHP_POOL_BACKUPS=()
EARLY_PHP_POOL_BACKUP_ROOT=$backup_root
EARLY_PHP_POOL_BACKUP_DIR=
journal_records="$work/journal-records"
install_journal_record() {
  printf '%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4" >> "$journal_records"
}

# Use the production snapshot routine before inducing a failure after rename.
snapshot_early_php_pool "$pool" || fail 'installer could not create the durable pre-migration snapshot'
[[ ${#EARLY_PHP_POOL_BACKUPS[@]} == 1 ]] || fail 'installer did not register the pool snapshot'
grep -Fq $'configuration\tlegacy_php_pool_snapshot\treversible\t' "$journal_records" || fail 'snapshot was not recorded in the installer journal'
backup=${EARLY_PHP_POOL_BACKUPS[$pool]}
[[ $(sha256sum -- "$backup" | cut -d' ' -f1) == "$original_hash" ]] || fail 'snapshot does not contain the original pool'

failbin="$work/failbin"
mkdir -p "$failbin"
cat > "$failbin/sync" <<'SYNC'
#!/usr/bin/env bash
for argument in "$@"; do
  [[ $argument != "${FAIL_SYNC_PARENT:-}" ]] || exit 97
done
exec /usr/bin/sync "$@"
SYNC
chmod 0700 "$failbin/sync"
status=0
if PATH="$failbin:$PATH" FAIL_SYNC_PARENT="$pool_dir" \
    install_php_pool_migrate_managed_settings "$pool" 2>"$work/migration.err"; then
  fail 'injected post-rename directory sync failure was ignored'
else
  status=$?
fi
[[ $status != 0 ]] || fail 'post-rename sync failure returned success'
grep -Fq 'durability is unconfirmed' "$work/migration.err" || fail 'migration failure was not actionable'
grep -Fq 'php_admin_flag[display_errors] = off' "$pool" || fail 'failure injection did not reach the post-rename state'

# This is the same restore function invoked by install.sh rollback traps.
restore_early_php_pool_snapshots || fail 'installer failed to restore the pool snapshot'
[[ $(sha256sum -- "$pool" | cut -d' ' -f1) == "$original_hash" ]] || fail 'installer rollback did not restore original pool bytes'
[[ $(stat -c '%u:%g:%a' -- "$pool") == "$original_metadata" ]] || fail 'installer rollback did not restore original pool metadata'
[[ -f $backup ]] || fail 'rollback snapshot was removed before the transaction completed'

# Assert the actual caller records a snapshot before migration and the error
# traps restore it. This guards the production wiring as well as the helper.
# migrate_managed_php_pool_file (install-php-pool-migration.sh) is the
# caller; install.sh's exit trap and rollback_install (install-rollback.sh)
# restore the snapshots.
migration_library="$root/deploy/lib/install-php-pool-migration.sh"
grep -Fq '. "$ROOT_DIR/deploy/lib/install-php-pool-migration.sh"' "$root/install.sh" || fail 'installer does not source the PHP-FPM pool migration'
grep -Fq 'migrate_managed_php_pool_file "$pool_path" || exit 1' "$root/install.sh" || fail 'installer does not migrate existing PHP-FPM pools'
snapshot_call=$(grep -n 'snapshot_early_php_pool "$pool_path" || return 1' "$migration_library" | cut -d: -f1)
migration_call=$(grep -n 'install_php_pool_migrate_managed_settings "$pool_path" || return 1' "$migration_library" | head -n 1 | cut -d: -f1)
[[ -n $snapshot_call && -n $migration_call && $snapshot_call -lt $migration_call ]] || fail 'installer migration is not preceded by a durable snapshot'
grep -q 'restore_early_php_pool_snapshots' "$root/install.sh" || fail 'installer exit trap does not restore PHP-FPM snapshots'
grep -q 'restore_early_php_pool_snapshots' "$root/deploy/lib/install-rollback.sh" || fail 'installer rollback does not restore PHP-FPM snapshots'

# A migration that ran before package installation must also be checked with
# the validator installed by that package transaction.
validator="$work/php-fpm-validator"
validator_log="$work/validator-invoked"
cat > "$validator" <<'VALIDATOR'
#!/usr/bin/env bash
[[ ${1:-} == -tt ]] || exit 2
: > "$VALIDATOR_LOG"
VALIDATOR
chmod 0700 "$validator"
export VALIDATOR_LOG="$validator_log"
declare -A EARLY_PHP_POOL_VALIDATORS=([8.3]="$validator")
legacy_php_pool_boolean_targets=()
INSTALL_JOURNAL_DIR=$work
INSTALL_TXN=$work
migrate_legacy_php_pool_settings || fail 'post-package validation rejected an early managed-pool migration'
[[ -f $validator_log ]] || fail 'post-package validation skipped pools migrated before package installation'
grep -Fq $'configuration\tphp_pool_migration_complete\treversible\t' "$journal_records" || fail 'post-package validation did not complete its journal record'

echo 'PHP-FPM post-rename failure was rolled back through the installer snapshot transaction'
