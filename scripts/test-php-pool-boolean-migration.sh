#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-php-pool-migration.sh
. "$root/deploy/lib/install-php-pool-migration.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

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

echo 'legacy PHP-FPM booleans migrate atomically, preserve settings and metadata, and leave foreign files unchanged'
