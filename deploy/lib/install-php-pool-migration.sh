#!/usr/bin/env bash

# install_php_pool_normalize_legacy_flags FILE converts the numeric booleans
# emitted by historical StePanel releases to PHP-FPM's textual boolean syntax.
# It preserves the file metadata and replaces the file atomically. The caller
# validates ownership and the StePanel marker before invoking this function.
install_php_pool_normalize_legacy_flags() {
  local pool_path=$1 parent temp
  INSTALL_PHP_POOL_FLAGS_CHANGED=0
  [[ -f $pool_path && ! -L $pool_path ]] || { echo "Unsafe PHP-FPM pool path: $pool_path" >&2; return 1; }
  grep -Fxq '; Managed by StePanel. Manual changes will be replaced.' "$pool_path" || return 0
  grep -Eq '^([[:space:]]*)php_admin_flag\[(display_errors|opcache\.enable)\][[:space:]]*=[[:space:]]*[01][[:space:]]*$' "$pool_path" || return 0

  parent=$(dirname -- "$pool_path")
  temp=$(mktemp "$parent/.stepanel-pool-migration.XXXXXX")
  cp -p -- "$pool_path" "$temp"
  sed -E -i \
    -e 's/^([[:space:]]*php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*)0([[:space:]]*)$/\1off\2/' \
    -e 's/^([[:space:]]*php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*)1([[:space:]]*)$/\1on\2/' \
    -e 's/^([[:space:]]*php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*)0([[:space:]]*)$/\1off\2/' \
    -e 's/^([[:space:]]*php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*)1([[:space:]]*)$/\1on\2/' \
    -- "$temp"
  if cmp -s -- "$pool_path" "$temp"; then
    rm -f -- "$temp"
    return 0
  fi
  sync -- "$temp"
  mv -fT -- "$temp" "$pool_path"
  sync -- "$parent"
  # Consumed by install.sh and the migration contract test.
  # shellcheck disable=SC2034
  INSTALL_PHP_POOL_FLAGS_CHANGED=1
}
