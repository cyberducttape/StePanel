#!/usr/bin/env bash

# install_php_pool_migrate_managed_settings FILE upgrades generated settings
# in a trusted, StePanel-managed PHP-FPM pool. It preserves file metadata and
# replaces the file atomically. The caller validates ownership and the
# StePanel marker before invoking this function.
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

# Return 0 when a pool contains the StePanel ownership marker, 1 when it does
# not, and 2 when the file could not be inspected. Callers must distinguish an
# unreadable pool from an ordinary unmanaged pool before permitting package
# scripts to restart PHP-FPM.
install_php_pool_managed_marker() {
  local pool_path=$1 grep_status
  if grep -Fx '; Managed by StePanel. Manual changes will be replaced.' "$pool_path" >/dev/null; then
    return 0
  else
    grep_status=$?
  fi
  if (( grep_status == 1 )); then
    return 1
  fi
  echo "Could not inspect PHP-FPM pool ownership marker: $pool_path" >&2
  return 2
}

# Return 0 when a pool contains a historical numeric boolean, 1 when it does
# not, and 2 when the complete file could not be inspected.
install_php_pool_has_legacy_boolean_flags() {
  local pool_path=$1 grep_status
  if grep -E '^([[:space:]]*)php_admin_flag\[(display_errors|opcache\.enable)\][[:space:]]*=[[:space:]]*[01][[:space:]]*$' "$pool_path" >/dev/null; then
    return 0
  else
    grep_status=$?
  fi
  if (( grep_status == 1 )); then
    return 1
  fi
  echo "Could not inspect PHP-FPM boolean settings: $pool_path" >&2
  return 2
}

install_php_pool_migrate_managed_settings() {
  local pool_path=$1 parent temp cmp_status grep_status boolean_status source_metadata staged_metadata source_context source_context_record staged_context staged_context_record
  local idle_timeout_count idle_timeout_status pm_mode_count pm_mode_status needs_migration=0
  local -a sed_args=()
  INSTALL_PHP_POOL_SETTINGS_CHANGED=0
  [[ -f $pool_path && ! -L $pool_path ]] || { echo "Unsafe PHP-FPM pool path: $pool_path" >&2; return 1; }
  if install_php_pool_managed_marker "$pool_path"; then
    :
  else
    grep_status=$?
    (( grep_status == 1 )) && return 0
    return 1
  fi
  if install_php_pool_has_legacy_boolean_flags "$pool_path"; then
    needs_migration=1
  else
    boolean_status=$?
    (( boolean_status == 1 )) || return 1
  fi

  if pm_mode_count=$(grep -Ec '^[[:space:]]*pm[[:space:]]*=[[:space:]]*ondemand[[:space:]]*$' "$pool_path"); then
    :
  else
    pm_mode_status=$?
    if (( pm_mode_status == 1 )); then
      pm_mode_count=0
    else
      echo "Could not inspect PHP-FPM process manager mode: $pool_path" >&2
      return 1
    fi
  fi
  (( pm_mode_count == 1 )) || {
    echo "Refusing to migrate an unexpected PHP-FPM process manager configuration: $pool_path" >&2
    return 1
  }

  if idle_timeout_count=$(grep -Ec '^[[:space:]]*pm\.process_idle_timeout[[:space:]]*=' "$pool_path"); then
    :
  else
    idle_timeout_status=$?
    if (( idle_timeout_status == 1 )); then
      idle_timeout_count=0
    else
      echo "Could not inspect PHP-FPM idle timeout: $pool_path" >&2
      return 1
    fi
  fi
  if (( idle_timeout_count > 1 )); then
    echo "Refusing to migrate duplicate PHP-FPM idle timeout directives: $pool_path" >&2
    return 1
  elif (( idle_timeout_count == 1 )); then
    if grep -Fxq 'pm.process_idle_timeout = 60s' "$pool_path"; then
      :
    else
      grep_status=$?
      (( grep_status == 1 )) || {
        echo "Could not inspect PHP-FPM idle timeout value: $pool_path" >&2
        return 1
      }
      needs_migration=1
      sed_args+=( -e 's/^[[:space:]]*pm\.process_idle_timeout[[:space:]]*=.*$/pm.process_idle_timeout = 60s/' )
    fi
  else
    needs_migration=1
    sed_args+=( -e '/^[[:space:]]*pm[[:space:]]*=[[:space:]]*ondemand[[:space:]]*$/a pm.process_idle_timeout = 60s' )
  fi
  (( needs_migration )) || return 0
  sed_args+=(
    -e 's/^([[:space:]]*php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*)0([[:space:]]*)$/\1off\2/'
    -e 's/^([[:space:]]*php_admin_flag\[display_errors\][[:space:]]*=[[:space:]]*)1([[:space:]]*)$/\1on\2/'
    -e 's/^([[:space:]]*php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*)0([[:space:]]*)$/\1off\2/'
    -e 's/^([[:space:]]*php_admin_flag\[opcache\.enable\][[:space:]]*=[[:space:]]*)1([[:space:]]*)$/\1on\2/'
  )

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
  if ! sed -E -i "${sed_args[@]}" -- "$temp"; then
    echo "Could not migrate generated PHP-FPM settings in staged pool $pool_path" >&2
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
  INSTALL_PHP_POOL_SETTINGS_CHANGED=1
  if ! sync -- "$parent"; then
    echo "PHP-FPM pool $pool_path was replaced, but directory durability is unconfirmed" >&2
    return 1
  fi
}

# migrate_managed_php_pool_file converts one StePanel PHP-FPM pool before
# package scripts can restart an upgraded PHP-FPM service; install.sh calls it
# for each pool early in the installation. The counters and the associative
# EARLY_PHP_POOL_VALIDATORS array are install.sh globals.
# shellcheck disable=SC2034,SC2154
migrate_managed_php_pool_file() {
  local pool_path=$1 mode version validator marker_status
  [[ -f $pool_path && ! -L $pool_path ]] || { echo "Refusing an unsafe StePanel PHP-FPM pool path: $pool_path" >&2; return 1; }
  if install_php_pool_managed_marker "$pool_path"; then
    :
  else
    marker_status=$?
    (( marker_status == 1 )) && return 0
    return 1
  fi
  mode=$(stat -c '%a' -- "$pool_path") || return 1
  [[ $(stat -c '%u' -- "$pool_path") == 0 && $(( 8#$mode & 022 )) == 0 ]] || {
    echo "Refusing to migrate an unsafe StePanel PHP-FPM pool: $pool_path" >&2
    return 1
  }
  snapshot_early_php_pool "$pool_path" || return 1
  install_php_pool_migrate_managed_settings "$pool_path" || return 1
  (( INSTALL_PHP_POOL_SETTINGS_CHANGED )) || return 0
  case "$pool_path" in
    /etc/php/*/fpm/pool.d/stepanel-*.conf)
      version=${pool_path#/etc/php/}
      version=${version%%/*}
      validator=$(command -v "php-fpm$version") || {
        echo "php-fpm$version is required to validate the migrated pool before package scripts can restart PHP-FPM" >&2
        return 1
      }
      EARLY_PHP_POOL_VALIDATORS[$version]=$validator
      ;;
    /etc/php-fpm.d/stepanel-*.conf)
      validator=$(command -v php-fpm) || {
        echo 'php-fpm is required to validate the migrated pool before package scripts can restart PHP-FPM' >&2
        return 1
      }
      EARLY_PHP_POOL_VALIDATORS[default]=$validator
      ;;
    *)
      echo "Unexpected StePanel PHP-FPM pool path during pre-package migration: $pool_path" >&2
      return 1
      ;;
  esac
  PHP_POOL_MIGRATION_CHANGED=1
  PHP_POOL_MIGRATION_CHANGED_COUNT=$((PHP_POOL_MIGRATION_CHANGED_COUNT + 1))
}

# Revalidate historical numeric boolean conversions after package installation.
# install.sh snapshots changed targets and restores them on rollback.
# legacy_php_pool_boolean_targets and PHP_POOL_MIGRATION_CHANGED are globals.
# shellcheck disable=SC2034,SC2154
migrate_legacy_php_pool_settings() {
  local pool_path validator version
  local -A validators_by_version=()
  ((${#legacy_php_pool_boolean_targets[@]} || ${#EARLY_PHP_POOL_VALIDATORS[@]})) || return 0
  for version in "${!EARLY_PHP_POOL_VALIDATORS[@]}"; do
    validators_by_version[$version]=${EARLY_PHP_POOL_VALIDATORS[$version]}
  done
  install_journal_record configuration php_pool_migration_started reversible \
    "validating managed StePanel PHP-FPM setting migrations in ${#legacy_php_pool_boolean_targets[@]} legacy boolean pool(s) and ${#EARLY_PHP_POOL_VALIDATORS[@]} PHP version(s)"
  for pool_path in "${legacy_php_pool_boolean_targets[@]}"; do
    install_php_pool_migrate_managed_settings "$pool_path" || return 1
    (( INSTALL_PHP_POOL_SETTINGS_CHANGED )) || continue
    case "$pool_path" in
      /etc/php/*/fpm/pool.d/stepanel-*.conf)
        version=${pool_path#/etc/php/}
        version=${version%%/*}
        validator=$(command -v "php-fpm$version") || { echo "php-fpm$version is required to validate the migrated pool" >&2; return 1; }
        ;;
      /etc/php-fpm.d/stepanel-*.conf)
        validator=$(command -v php-fpm) || { echo 'php-fpm is required to validate the migrated pool' >&2; return 1; }
        version=default
        ;;
      *) echo "Unexpected StePanel PHP-FPM pool path: $pool_path" >&2; return 1 ;;
    esac
    validators_by_version[$version]=$validator
  done
  if (( ${#validators_by_version[@]} )); then
    PHP_POOL_MIGRATION_CHANGED=1
    for version in "${!validators_by_version[@]}"; do
      validator=${validators_by_version[$version]}
      install_php_pool_validate_config "$validator" "$INSTALL_TXN/php-fpm-validation.log" \
        'after package installation' || return 1
    done
  fi
  install_journal_record configuration php_pool_migration_complete reversible \
    'legacy StePanel PHP-FPM boolean settings were validated after package installation'
}
