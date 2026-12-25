#!/usr/bin/env bash

# upgrade_assert_legacy_php_pool_settings_migrated SITE VERSION POOL...
# Validate the actual PHP-FPM pool(s) expected for one historical site.
upgrade_assert_legacy_php_pool_settings_migrated() {
  local site=$1 version=$2 pool inspected=0 display_count opcache_count idle_timeout_count grep_status
  shift 2
  for pool in "$@"; do
    [[ -e $pool || -L $pool ]] || continue
    [[ -f $pool && ! -L $pool ]] || {
      echo "expected PHP-FPM pool is missing, unsafe, or a symbolic link: $pool" >&2
      return 1
    }
    inspected=$((inspected + 1))
    idle_timeout_count=$(grep -Ec '^[[:space:]]*pm\.process_idle_timeout[[:space:]]*=' "$pool") || {
      grep_status=$?
      (( grep_status == 1 )) && idle_timeout_count=0 || {
        echo "could not inspect PHP-FPM idle timeout in $pool" >&2
        return 1
      }
    }
    [[ $idle_timeout_count == 1 ]] || {
      echo "candidate upgrade left a missing or duplicate PHP-FPM idle timeout in $pool" >&2
      return 1
    }
    grep -Fxq 'pm.process_idle_timeout = 60s' "$pool" || {
      echo "candidate upgrade did not migrate the PHP-FPM idle timeout to 60s in $pool" >&2
      return 1
    }
    if grep -Eq '^php_admin_flag\[(display_errors|opcache\.enable)\][[:space:]]*=[[:space:]]*[01][[:space:]]*$' "$pool"; then
      grep_status=0
    else
      grep_status=$?
    fi
    if (( grep_status == 0 )); then
      echo "candidate upgrade left a PHP-FPM numeric boolean in $pool" >&2
      return 1
    elif (( grep_status != 1 )); then
      echo "could not inspect PHP-FPM boolean settings in $pool" >&2
      return 1
    fi
    if [[ $version == 0.7.0 ]]; then
      display_count=$(grep -Ec '^[[:space:]]*php_admin_flag\[display_errors\][[:space:]]*=' "$pool") || {
        grep_status=$?
        (( grep_status == 1 )) || {
          echo "could not count display_errors settings in $pool" >&2
          return 1
        }
      }
      opcache_count=$(grep -Ec '^[[:space:]]*php_admin_flag\[opcache\.enable\][[:space:]]*=' "$pool") || {
        grep_status=$?
        (( grep_status == 1 )) || {
          echo "could not count opcache settings in $pool" >&2
          return 1
        }
      }
      display_count=${display_count:-0}
      opcache_count=${opcache_count:-0}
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
