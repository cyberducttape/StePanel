#!/usr/bin/env bash

# upgrade_assert_legacy_php_pool_migrated SITE VERSION POOL...
# Validate the actual PHP-FPM pool(s) expected for one historical site.
upgrade_assert_legacy_php_pool_migrated() {
  local site=$1 version=$2 pool inspected=0 display_count opcache_count
  shift 2
  for pool in "$@"; do
    [[ -e $pool || -L $pool ]] || continue
    [[ -f $pool && ! -L $pool ]] || {
      echo "expected PHP-FPM pool is missing, unsafe, or a symbolic link: $pool" >&2
      return 1
    }
    inspected=$((inspected + 1))
    if grep -Eq '^php_admin_flag\[(display_errors|opcache\.enable)\][[:space:]]*=[[:space:]]*[01][[:space:]]*$' "$pool"; then
      echo "candidate upgrade left a PHP-FPM numeric boolean in $pool" >&2
      return 1
    fi
    if [[ $version == 0.7.0 ]]; then
      display_count=$(grep -Ec '^[[:space:]]*php_admin_flag\[display_errors\][[:space:]]*=' "$pool" || true)
      opcache_count=$(grep -Ec '^[[:space:]]*php_admin_flag\[opcache\.enable\][[:space:]]*=' "$pool" || true)
      [[ $display_count == 1 && $opcache_count == 1 ]] || {
        echo "expected exactly one migrated setting for each historical PHP-FPM boolean in $pool (site $site)" >&2
        return 1
      }
      grep -Eq '^php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*off[[:space:]]*$' "$pool" || {
        echo "candidate upgrade changed the historical display_errors value in $pool" >&2
        return 1
      }
      grep -Eq '^php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*on[[:space:]]*$' "$pool" || {
        echo "candidate upgrade changed the historical opcache value in $pool" >&2
        return 1
      }
    fi
  done
  if (( inspected == 0 )); then
    echo "No expected PHP-FPM pool was inspected for $site" >&2
    return 1
  fi
}
