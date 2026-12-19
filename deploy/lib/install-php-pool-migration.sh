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

# Snapshot and restore the historical PHP-FPM pools as one installer
# transaction. install.sh initializes the globals and journal writer before
# calling these functions; keeping the operations here makes the migration
# failure/rollback contract directly testable without running package scripts.
# shellcheck disable=SC2154
snapshot_early_php_pool() {
  local pool_path=$1 backup_path
  [[ -n ${EARLY_PHP_POOL_BACKUPS[$pool_path]:-} ]] && return 0
  if [[ -L $EARLY_PHP_POOL_BACKUP_ROOT || ( -e $EARLY_PHP_POOL_BACKUP_ROOT && ! -d $EARLY_PHP_POOL_BACKUP_ROOT ) ]]; then
    echo "Refusing an unsafe PHP-FPM rollback snapshot root: $EARLY_PHP_POOL_BACKUP_ROOT" >&2
    return 1
  fi
  install -d -o root -g root -m 0700 -- "$EARLY_PHP_POOL_BACKUP_ROOT" || {
    echo "Could not create private PHP-FPM rollback snapshot root: $EARLY_PHP_POOL_BACKUP_ROOT" >&2
    return 1
  }
  [[ ! -L $EARLY_PHP_POOL_BACKUP_ROOT && $(stat -c '%u:%a' -- "$EARLY_PHP_POOL_BACKUP_ROOT") == 0:700 ]] || {
    echo "PHP-FPM rollback snapshot root has unsafe ownership or permissions: $EARLY_PHP_POOL_BACKUP_ROOT" >&2
    return 1
  }
  if [[ -z $EARLY_PHP_POOL_BACKUP_DIR ]]; then
    EARLY_PHP_POOL_BACKUP_DIR=$(mktemp -d "$EARLY_PHP_POOL_BACKUP_ROOT/php-pool-migration.XXXXXX") || {
      echo "Could not create private PHP-FPM rollback snapshot directory under $EARLY_PHP_POOL_BACKUP_ROOT" >&2
      return 1
    }
  fi
  backup_path="$EARLY_PHP_POOL_BACKUP_DIR/${#EARLY_PHP_POOL_BACKUPS[@]}"
  if ! cp -a -- "$pool_path" "$backup_path"; then
    rm -f -- "$backup_path" || true
    echo "Could not snapshot historical PHP-FPM pool before migration: $pool_path" >&2
    return 1
  fi
  if ! sync -- "$backup_path" || ! sync -- "$EARLY_PHP_POOL_BACKUP_DIR"; then
    rm -f -- "$backup_path" || true
    echo "Could not make the PHP-FPM rollback snapshot durable: $pool_path" >&2
    return 1
  fi
  EARLY_PHP_POOL_BACKUPS[$pool_path]=$backup_path
  install_journal_record configuration legacy_php_pool_snapshot reversible \
    "target=$pool_path backup=$backup_path" || return 1
}

# shellcheck disable=SC2154
restore_early_php_pool_snapshots() {
  local pool_path backup_path staged
  for pool_path in "${!EARLY_PHP_POOL_BACKUPS[@]}"; do
    backup_path=${EARLY_PHP_POOL_BACKUPS[$pool_path]}
    staged=$(mktemp "$(dirname -- "$pool_path")/.stepanel-pool-rollback.XXXXXX") || {
      echo "Could not stage rollback of PHP-FPM pool $pool_path from $backup_path" >&2
      return 1
    }
    if ! cp -a -- "$backup_path" "$staged" || ! mv -fT -- "$staged" "$pool_path"; then
      rm -f -- "$staged" || true
      echo "Could not restore pre-upgrade PHP-FPM pool $pool_path from $backup_path" >&2
      return 1
    fi
    sync -- "$(dirname -- "$pool_path")" || {
      echo "Restored PHP-FPM pool $pool_path, but rollback durability is unconfirmed" >&2
      return 1
    }
  done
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
