#!/usr/bin/env bash

# install_php_pool_normalize_legacy_flags FILE converts the numeric booleans
# emitted by historical StePanel releases to PHP-FPM's textual boolean syntax.
# It preserves the file metadata and replaces the file atomically. The caller
# validates ownership and the StePanel marker before invoking this function.
install_php_pool_validate_config() {
  local validator=$1 validation_log=$2 phase=${3:-}
  if ! "$validator" -tt >/dev/null 2>"$validation_log"; then
    cat "$validation_log" >&2 || true
    echo "$validator rejected the PHP-FPM configuration${phase:+ $phase}" >&2
    return 1
  fi
  rm -f -- "$validation_log" || {
    echo "Could not remove PHP-FPM validation log: $validation_log" >&2
    return 1
  }
}

install_php_pool_normalize_legacy_flags() {
  local pool_path=$1 parent temp cmp_status grep_status source_metadata staged_metadata source_context source_context_record staged_context staged_context_record
  INSTALL_PHP_POOL_FLAGS_CHANGED=0
  [[ -f $pool_path && ! -L $pool_path ]] || { echo "Unsafe PHP-FPM pool path: $pool_path" >&2; return 1; }
  if grep -Fxq '; Managed by StePanel. Manual changes will be replaced.' "$pool_path"; then
    :
  else
    grep_status=$?
    (( grep_status == 1 )) && return 0
    echo "Could not inspect PHP-FPM pool ownership marker: $pool_path" >&2
    return 1
  fi
  if grep -Eq '^([[:space:]]*)php_admin_flag\[(display_errors|opcache\.enable)\][[:space:]]*=[[:space:]]*[01][[:space:]]*$' "$pool_path"; then
    :
  else
    grep_status=$?
    (( grep_status == 1 )) && return 0
    echo "Could not inspect PHP-FPM boolean settings: $pool_path" >&2
    return 1
  fi

  source_metadata=$(stat -c '%u:%g:%a' -- "$pool_path") || {
    echo "Could not inspect PHP-FPM pool ownership and permissions: $pool_path" >&2
    return 1
  }
  source_context_record=$(ls -Zd -- "$pool_path") || {
    echo "Could not inspect PHP-FPM pool security context: $pool_path" >&2
    return 1
  }
  source_context=${source_context_record%% *}
  [[ -n $source_context ]] || {
    echo "Could not parse PHP-FPM pool security context: $pool_path" >&2
    return 1
  }
  parent=$(dirname -- "$pool_path") || return 1
  temp=$(mktemp "$parent/.stepanel-pool-migration.XXXXXX") || {
    echo "Could not create a temporary PHP-FPM pool beside $pool_path" >&2
    return 1
  }
  if ! cp --preserve=all -- "$pool_path" "$temp"; then
    echo "Could not preserve metadata while staging $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  fi
  staged_metadata=$(stat -c '%u:%g:%a' -- "$temp") || {
    echo "Could not inspect staged PHP-FPM pool metadata: $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  }
  staged_context_record=$(ls -Zd -- "$temp") || {
    echo "Could not inspect staged PHP-FPM pool security context: $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  }
  staged_context=${staged_context_record%% *}
  if [[ $source_metadata != "$staged_metadata" || $source_context != "$staged_context" ]]; then
    echo "Staging changed PHP-FPM pool ownership, permissions, or security context: $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  fi
  if ! sed -E -i \
    -e 's/^([[:space:]]*php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*)0([[:space:]]*)$/\1off\2/' \
    -e 's/^([[:space:]]*php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*)1([[:space:]]*)$/\1on\2/' \
    -e 's/^([[:space:]]*php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*)0([[:space:]]*)$/\1off\2/' \
    -e 's/^([[:space:]]*php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*)1([[:space:]]*)$/\1on\2/' \
    -- "$temp"; then
    echo "Could not normalize legacy booleans in staged pool $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  fi
  if [[ -n $source_context && $source_context != '?' ]]; then
    if ! command -v chcon >/dev/null 2>&1 || ! chcon --reference="$pool_path" -- "$temp"; then
      echo "Could not preserve SELinux context while staging $pool_path" >&2
      rm -f -- "$temp" || true
      return 1
    fi
  fi
  staged_metadata=$(stat -c '%u:%g:%a' -- "$temp") || {
    echo "Could not verify normalized PHP-FPM pool metadata: $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  }
  staged_context_record=$(ls -Zd -- "$temp") || {
    echo "Could not verify normalized PHP-FPM pool security context: $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  }
  staged_context=${staged_context_record%% *}
  if [[ $source_metadata != "$staged_metadata" || $source_context != "$staged_context" ]]; then
    echo "Normalization changed PHP-FPM pool ownership, permissions, or security context: $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  fi
  if cmp -s -- "$pool_path" "$temp"; then
    rm -f -- "$temp" || return 1
    return 0
  else
    cmp_status=$?
    if (( cmp_status != 1 )); then
      echo "Could not compare staged PHP-FPM pool $pool_path" >&2
      rm -f -- "$temp" || true
      return 1
    fi
  fi
  if ! sync -- "$temp"; then
    echo "Could not sync staged PHP-FPM pool $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  fi
  if ! mv -fT -- "$temp" "$pool_path"; then
    echo "Could not atomically replace PHP-FPM pool $pool_path" >&2
    rm -f -- "$temp" || true
    return 1
  fi
  # Consumed by install.sh and the migration contract test, including when
  # directory sync reports uncertain durability after the atomic replacement.
  # shellcheck disable=SC2034
  INSTALL_PHP_POOL_FLAGS_CHANGED=1
  if ! sync -- "$parent"; then
    echo "PHP-FPM pool $pool_path was replaced, but directory durability is unconfirmed" >&2
    return 1
  fi
}
