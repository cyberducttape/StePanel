#!/usr/bin/env bash
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lab/upgrade-php-pool-check.sh
. "$root/deploy/lab/upgrade-php-pool-check.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "upgrade PHP-FPM pool assertion: $*" >&2; exit 1; }
valid="$work/stepanel-shop.conf"
cat > "$valid" <<'POOL'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-shop]
pm = ondemand
pm.process_idle_timeout = 60s
php_admin_flag[display_errors] = off
php_admin_flag[opcache.enable] = on
POOL
upgrade_assert_legacy_php_pool_settings_migrated shop 0.7.0 "$valid"

if upgrade_assert_legacy_php_pool_settings_migrated shop 0.7.0 2>/dev/null; then
  fail 'a missing pool passed without inspection'
fi
ln -s -- "$valid" "$work/linked.conf"
if upgrade_assert_legacy_php_pool_settings_migrated shop 0.7.0 "$work/linked.conf" 2>/dev/null; then
  fail 'an unexpected symbolic link passed'
fi

cat > "$work/duplicate.conf" <<'POOL'
[stepanel-shop]
pm = ondemand
pm.process_idle_timeout = 60s
php_admin_flag[display_errors] = off
php_admin_flag[display_errors] = off
php_admin_flag[opcache.enable] = on
POOL
if upgrade_assert_legacy_php_pool_settings_migrated shop 0.7.0 "$work/duplicate.conf" 2>/dev/null; then
  fail 'duplicate settings passed'
fi

cat > "$work/partial.conf" <<'POOL'
[stepanel-shop]
pm = ondemand
pm.process_idle_timeout = 60s
php_admin_flag[display_errors] = off
php_admin_flag[opcache.enable] = 1
POOL
if upgrade_assert_legacy_php_pool_settings_migrated shop 0.7.0 "$work/partial.conf" 2>/dev/null; then
  fail 'partially migrated settings passed'
fi

# v0.6 pools did not carry the v0.7 flag pair, but the assertion must still
# inspect an actual non-linked pool rather than vacuously succeed.
upgrade_assert_legacy_php_pool_settings_migrated shop 0.6.0 "$valid"

cat > "$work/old-timeout.conf" <<'POOL'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-shop]
pm = ondemand
pm.process_idle_timeout = 10s
php_admin_flag[display_errors] = off
POOL
if upgrade_assert_legacy_php_pool_settings_migrated shop 0.6.0 "$work/old-timeout.conf" 2>/dev/null; then
  fail 'a pool with the old idle timeout passed'
fi

cat > "$work/missing-timeout.conf" <<'POOL'
; Managed by StePanel. Manual changes will be replaced.
[stepanel-shop]
pm = ondemand
php_admin_flag[display_errors] = off
POOL
if upgrade_assert_legacy_php_pool_settings_migrated shop 0.6.0 "$work/missing-timeout.conf" 2>/dev/null; then
  fail 'a pool missing the idle timeout passed'
fi

failbin="$work/failbin"
mkdir -p "$failbin"
cat > "$failbin/grep" <<'GREP'
#!/usr/bin/env bash
exit 2
GREP
chmod 0700 "$failbin/grep"
if PATH="$failbin:$PATH" upgrade_assert_legacy_php_pool_settings_migrated shop 0.6.0 "$valid" 2>/dev/null; then
  fail 'a pool inspection failure was interpreted as a migrated pool'
fi
echo 'historical PHP-FPM upgrade assertion rejects missing, linked, duplicate, partial, and old-timeout pools'
