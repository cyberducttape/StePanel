#!/usr/bin/env bash
# shellcheck shell=bash

# Sourced by install.sh. backup_managed_target snapshots a managed file into
# the install transaction before it changes; rollback_install, installed by
# install.sh as its ERR and EXIT trap, restores those files, the control-plane
# database, and the pre-install service state when the installation fails.
# Both use install.sh's globals (INSTALL_TXN, TXN_TARGETS, TXN_BACKUPS,
# TXN_EXISTED, the journal, and service state) at call time.

backup_managed_target() {
  local target=$1 index backup existing=0
  for index in "${!TXN_TARGETS[@]}"; do [[ ${TXN_TARGETS[$index]} != "$target" ]] || return 0; done
  [[ ! -d $target || -L $target ]] || { echo "Refusing unexpected directory at managed file path $target." >&2; return 1; }
  backup="$INSTALL_TXN/${#TXN_TARGETS[@]}"
  if [[ -n ${EARLY_PHP_POOL_BACKUPS[$target]:-} ]]; then
    cp -a -- "${EARLY_PHP_POOL_BACKUPS[$target]}" "$backup"
    existing=1
  elif [[ -e $target || -L $target ]]; then
    cp -a "$target" "$backup"
    existing=1
  fi
  TXN_TARGETS+=("$target")
  TXN_BACKUPS+=("$backup")
  TXN_EXISTED+=("$existing")
}

# restore_managed_target INDEX puts one managed file back. The original is
# staged beside the target, verified and renamed into place, so a full disk or
# an interruption leaves the candidate's file rather than no file at all.
restore_managed_target() {
  local index=$1 target=${TXN_TARGETS[$1]} backup=${TXN_BACKUPS[$1]} stage_dir stage
  if [[ -d $target && ! -L $target ]]; then return 1; fi
  if [[ ${TXN_EXISTED[$index]} != 1 ]]; then
    rm -f -- "$target" || return 1
    # A bare return would repeat the status from before the exit trap.
    return 0
  fi
  stage_dir=$(mktemp -d "$(dirname -- "$target")/.stepanel-rollback.XXXXXX") || return 1
  stage=$stage_dir/file
  if ! cp -a -- "$backup" "$stage" ||
     ! { if [[ -L $backup ]]; then [[ $(readlink -- "$stage") == "$(readlink -- "$backup")" ]]; else cmp -s -- "$backup" "$stage" && sync -- "$stage"; fi; } ||
     ! mv -fT -- "$stage" "$target"; then
    rm -rf -- "$stage_dir" # best-effort: unpublished staging directory
    return 1
  fi
  rmdir -- "$stage_dir" || echo "Could not remove the empty rollback directory $stage_dir." >&2
  sync -- "$(dirname -- "$target")"
}

# restore_managed_target_or_preserve INDEX restores one file and, on failure,
# keeps the transaction and says which snapshot belongs to which file: the
# snapshots are numbered, so nothing else on the host records that.
restore_managed_target_or_preserve() {
  local index=$1
  restore_managed_target "$index" && return 0
  INSTALL_TXN_PRESERVE=1
  if [[ ${TXN_EXISTED[$index]} == 1 ]]; then
    echo "Could not restore or confirm ${TXN_TARGETS[$index]}; its original is kept at ${TXN_BACKUPS[$index]}." >&2
  else
    echo "Could not remove or confirm the removal of ${TXN_TARGETS[$index]}, which did not exist before this installation." >&2
  fi
  return 1
}

# web_service stays local even though this function does not read it: bash
# locals are visible to the functions it calls.
# shellcheck disable=SC2034
rollback_install() {
  local status=$? index temporary web_service host_service unit load_state active_state database_users_stopped apache_service apache_lifecycle_file apache_config_valid caddy_route_rollback_ok=1
  local -a HOST_SERVICE_RESTORE_FAILURES=() CADDY_DEFERRED_HELPER_INDEXES=()
  trap - ERR EXIT
  # Finish the rollback whatever happens to the terminal: a second Ctrl-C, a
  # dropped SSH session or a closed output pipe must not leave the host between
  # two releases. Every step below reports its own failure, so one of them
  # (even a message that cannot be written) must not end the rollback either.
  trap '' HUP INT TERM PIPE
  set +e
  if (( INSTALL_COMMITTED )); then exit "$status"; fi
  install_journal_record recovery started partial "restoring registered StePanel files, control-plane database and core service state" || echo 'Could not append installer recovery-start journal record.' >&2
  echo 'Installation failed; restoring the previous StePanel-owned files.' >&2
  # The candidate may already have migrated the control-plane database. Stop
  # every process that can open it before restoring the database the previous
  # release left. The root broker has its own SQLite connections and must not
  # keep using the file set while it is replaced underneath it.
  if (( CONTROL_PLANE_TXN_ACTIVE )); then
    database_users_stopped=1
    for unit in stepanel.service stepanel-worker.service stepanel-root-broker.service; do
      if ! load_state=$(systemctl show --property=LoadState --value "$unit" 2>/dev/null); then
        echo "Could not verify whether $unit is loaded; refusing to replace the control-plane database." >&2
        database_users_stopped=0
        break
      fi
      # A masked unit can still be active if it was masked after starting.
      # Only a genuinely absent unit has nothing for systemd to stop.
      [[ $load_state == not-found ]] && continue
      if ! systemctl stop "$unit" 2>/dev/null; then
        echo "Could not stop $unit; refusing to replace the control-plane database." >&2
        database_users_stopped=0
        break
      fi
      active_state=$(systemctl is-active "$unit" 2>/dev/null || true)
      if [[ $active_state != inactive && $active_state != failed ]]; then
        echo "Could not verify that $unit stopped (state: ${active_state:-unknown}); refusing to replace the control-plane database." >&2
        database_users_stopped=0
        break
      fi
    done
    if (( database_users_stopped )); then
      if ! control_plane_txn_rollback; then
        echo 'Restoring the control-plane database failed; the install transaction snapshot is being retained for operator recovery.' >&2
        INSTALL_TXN_PRESERVE=1
        HOST_SERVICE_RESTORE_FAILURES+=(control-plane-database-rollback)
      fi
    else
      echo "The control-plane database snapshot is being retained at $INSTALL_TXN for operator recovery." >&2
      INSTALL_TXN_PRESERVE=1
      HOST_SERVICE_RESTORE_FAILURES+=(control-plane-database-users-stop)
    fi
    # The restored release reads backups only from the backup root.
    if (( database_users_stopped && ! INSTALL_TXN_PRESERVE && BACKUP_LAYOUT_INTRODUCED )) && [[ -d $BACKUP_ROOT_DIR/sites ]]; then
      upgrade_cli backup-layout flatten "$BACKUP_ROOT_DIR" || echo "Could not move backups back into $BACKUP_ROOT_DIR; run 'stepanel backup-layout flatten $BACKUP_ROOT_DIR' from this source tree as the service user." >&2
    fi
  fi
  # The snapshot was taken while the upgrade drain was set; the restored
  # release must accept changes again (the flag would otherwise expire).
  if (( UPGRADE_DRAIN_ACTIVE )); then
    upgrade_cli upgrade-drain end "$DATA_DIR/stepanel-control.db" || echo 'Could not clear the upgrade drain; it expires on its own.' >&2
  fi
  # Caddy routes added during an authorized Apache migration also create
  # isolated view mount units. Remove those through the managed helper before
  # restoring the route-file snapshots, so rollback removes the mount units
  # and returns the original Apache service with no orphaned Caddy views.
  for index in "${!APACHE_CADDY_MIGRATION_SITES[@]}"; do
    migration_site=${APACHE_CADDY_MIGRATION_SITES[$index]}
    migration_domain=${APACHE_CADDY_MIGRATION_DOMAINS[$index]}
    migration_route="/etc/caddy/stepanel.d/site-${migration_site}-${migration_domain//./_}.caddy"
    [[ -e $migration_route || -L $migration_route ]] || continue
    if [[ -x /usr/local/sbin/stepanel-vhostctl ]] && ! /usr/local/sbin/stepanel-vhostctl delete "site-${migration_site}-${migration_domain//./_}.caddy" "$migration_domain"; then
      HOST_SERVICE_RESTORE_FAILURES+=(apache-caddy-route-cleanup)
      echo "Could not remove migrated Caddy route $migration_domain during rollback; inspect its route and view mount." >&2
    fi
  done
  for (( index=${#TXN_TARGETS[@]}-1; index>=0; index-- )); do
    # Keep the candidate's trusted location resolver until historical Caddy
    # routes have been migrated. Supported older releases may not have shipped
    # this library, so restoring its original absence first makes filesystem
    # migration recovery impossible.
    if [[ ${WEB_SERVER:-} == caddy && ${INSTALL_HOST_SERVICE_WAS_ACTIVE[caddy]:-0} == 1 &&
          ( ${TXN_TARGETS[$index]} == /usr/local/lib/stepanel/site-location.sh ||
            ${TXN_TARGETS[$index]} == /usr/local/lib/stepanel/caddy-legacy-permissions.sh ) ]]; then
      CADDY_DEFERRED_HELPER_INDEXES+=("$index")
      continue
    fi
    if ! restore_managed_target_or_preserve "$index"; then
      HOST_SERVICE_RESTORE_FAILURES+=("managed-file:${TXN_TARGETS[$index]}")
    fi
  done
  for temporary in "${TXN_TEMPS[@]}"; do rm -f "$temporary"; done
  systemctl daemon-reload 2>/dev/null || true
  # Filesystem migration is intentionally not rolled back. If this candidate
  # installed the isolated Caddy views and the prior route snapshot points at
  # a historical /var/www/sites root, migrate that restored route before
  # returning Caddy to service. The document root may no longer be traversable
  # by Caddy after the candidate applied tenant-only permissions.
  if [[ ${WEB_SERVER:-} == caddy && ${INSTALL_HOST_SERVICE_WAS_ACTIVE[caddy]:-0} == 1 ]]; then
    if ! bash "$ROOT_DIR/deploy/integrations/stepanel-caddy-vhostctl" migrate-legacy --defer-stopped; then
      HOST_SERVICE_RESTORE_FAILURES+=(caddy-route-rollback)
      caddy_route_rollback_ok=0
      INSTALL_TXN_PRESERVE=1
      echo 'Could not migrate restored historical Caddy routes to the isolated view; candidate Caddy helper libraries and installer transaction are retained for operator recovery.' >&2
    fi
  fi
  for host_service in "${INSTALL_HOST_SERVICES[@]}"; do
    if ! install_restore_service_state "$host_service"; then
      HOST_SERVICE_RESTORE_FAILURES+=("$host_service")
      echo "Could not restore pre-install active/enabled state for $host_service; inspect it manually." >&2
    fi
  done
  if [[ ${WEB_SERVER:-} == caddy && ${INSTALL_HOST_SERVICE_WAS_ACTIVE[caddy]:-0} == 1 ]]; then
    if ! bash "$ROOT_DIR/deploy/integrations/stepanel-caddy-vhostctl" verify-views; then
      HOST_SERVICE_RESTORE_FAILURES+=(caddy-route-rollback-verification)
      caddy_route_rollback_ok=0
      INSTALL_TXN_PRESERVE=1
      echo 'Caddy was restored, but one or more historical site views could not be verified; candidate Caddy helper libraries and installer transaction are retained for operator recovery.' >&2
    fi
  fi
  if (( caddy_route_rollback_ok && ${#CADDY_DEFERRED_HELPER_INDEXES[@]} > 0 )); then
    for index in "${CADDY_DEFERRED_HELPER_INDEXES[@]}"; do
      if ! restore_managed_target_or_preserve "$index"; then
        HOST_SERVICE_RESTORE_FAILURES+=(caddy-helper-library-restore)
      fi
    done
  fi
  if (( STEPANEL_SERVICES_STOPPED && ! INSTALL_TXN_PRESERVE )); then
    # Restore the broker, then the panel, then the worker. Starting the panel
    # also pulls in its Wants= worker dependency. A second `restart` of the
    # worker here can cancel its still-pending ExecStartPre on slower hosts,
    # leaving a successful file rollback with an unavailable installation.
    if (( STEPANEL_BROKER_WAS_ENABLED )); then
      systemctl enable stepanel-root-broker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-root-broker-enable)
    else
      systemctl disable stepanel-root-broker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-root-broker-disable)
    fi
    if (( STEPANEL_BROKER_WAS_ACTIVE )); then
      systemctl start stepanel-root-broker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-root-broker-start)
    else
      systemctl stop stepanel-root-broker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-root-broker-stop)
    fi
    if (( STEPANEL_WAS_ENABLED )); then
      systemctl enable stepanel.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-enable)
    else
      systemctl disable stepanel.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-disable)
    fi
    if (( STEPANEL_WAS_ACTIVE )); then
      systemctl start stepanel.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-start)
    else
      systemctl stop stepanel.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-stop)
    fi
    if (( STEPANEL_WORKER_WAS_ENABLED )); then
      systemctl enable stepanel-worker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-worker-enable)
    else
      systemctl disable stepanel-worker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-worker-disable)
    fi
    if (( STEPANEL_WORKER_WAS_ACTIVE )); then
      # This joins an in-flight start requested by stepanel.service instead of
      # replacing it, while still starting the worker when the panel was down.
      systemctl start stepanel-worker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-worker-start)
    else
      systemctl stop stepanel-worker.service 2>/dev/null || HOST_SERVICE_RESTORE_FAILURES+=(stepanel-worker-stop)
    fi
    if (( STEPANEL_WAS_ACTIVE )); then
      local rollback_ready=0
      for _ in {1..30}; do
        if curl --noproxy '*' --fail --silent --max-time 2 http://127.0.0.1:8090/readyz >/dev/null; then
          rollback_ready=1
          break
        fi
        sleep 1
      done
      if (( rollback_ready != 1 )); then
        HOST_SERVICE_RESTORE_FAILURES+=(stepanel-readiness)
        echo 'The restored StePanel services did not become ready; inspect the restored panel, worker and broker before accepting traffic.' >&2
        curl --noproxy '*' --silent --max-time 2 http://127.0.0.1:8090/readyz >&2 || true
        echo >&2
        systemctl --no-pager --full status stepanel.service stepanel-worker.service stepanel-root-broker.service >&2 || true
      fi
    fi
  fi
  if (( STEPANEL_SERVICES_STOPPED && INSTALL_TXN_PRESERVE )); then
    HOST_SERVICE_RESTORE_FAILURES+=(stepanel-services-not-started)
    echo 'StePanel services were not deliberately restarted because the rollback is incomplete; verify their state and recover from the retained install transaction before accepting traffic.' >&2
  fi
  if [[ ${INSTALL_HOST_SERVICE_WAS_ACTIVE[$APACHE_SERVICE]:-0} == 1 ]]; then
    apache_service=$APACHE_SERVICE
    apache_lifecycle_file=/usr/local/lib/stepanel/apache-lifecycle.sh
    apache_config_valid=0
    if command -v apachectl >/dev/null 2>&1; then
      apachectl -t >/dev/null 2>&1 && apache_config_valid=1
    elif command -v httpd >/dev/null 2>&1; then
      httpd -t >/dev/null 2>&1 && apache_config_valid=1
    fi
    if (( apache_config_valid )); then
      if [[ -f $apache_lifecycle_file && ! -L $apache_lifecycle_file &&
            $(stat -c '%u' -- "$apache_lifecycle_file") == 0 &&
            $(( 8#$(stat -c '%a' -- "$apache_lifecycle_file") & 022 )) == 0 ]]; then
        # shellcheck source=../integrations/stepanel-apache-lifecycle.sh
        . "$apache_lifecycle_file"
        if ! apache_lifecycle_recover || ! apache_lifecycle_reload; then
          HOST_SERVICE_RESTORE_FAILURES+=(apache)
          echo 'Apache configuration was restored, but its service did not recover; inspect the Apache journal and retained installer transaction.' >&2
        fi
      elif ! systemctl reload "$APACHE_SERVICE"; then
        if ! systemctl start "$APACHE_SERVICE" || ! systemctl is-active --quiet "$APACHE_SERVICE"; then
          HOST_SERVICE_RESTORE_FAILURES+=(apache)
          echo 'Apache configuration was restored, but reload and recovery failed; inspect the Apache journal and retained installer transaction.' >&2
        else
          echo 'Apache was restarted after its rollback reload failed; verify managed sites before accepting traffic.' >&2
        fi
      fi
    else
      HOST_SERVICE_RESTORE_FAILURES+=(apache-configuration)
      echo 'Apache configuration failed validation during rollback; the previous service may still be running, and the restored files need operator review.' >&2
    fi
  fi
  if ((${#EARLY_PHP_POOL_BACKUPS[@]})) && ! restore_early_php_pool_snapshots; then
    HOST_SERVICE_RESTORE_FAILURES+=(php-fpm-pool-rollback)
    echo "Historical PHP-FPM pool rollback failed; snapshots remain in $EARLY_PHP_POOL_BACKUP_DIR" >&2
  fi
  if (( INSTALL_TXN_PRESERVE )); then
    echo "Preserved installer transaction data for recovery: $INSTALL_TXN" >&2
  else
    rm -rf "$INSTALL_TXN"
  fi
  if (( ${#EARLY_PHP_POOL_BACKUPS[@]} )) && ((${#HOST_SERVICE_RESTORE_FAILURES[@]} == 0)); then
    rm -rf -- "$EARLY_PHP_POOL_BACKUP_DIR" || echo "Could not remove PHP-FPM rollback snapshots: $EARLY_PHP_POOL_BACKUP_DIR" >&2
  fi
  if (( ${#HOST_SERVICE_RESTORE_FAILURES[@]} )); then
    install_journal_record recovery required manual "registered files restored where possible; host service state restoration failed for ${HOST_SERVICE_RESTORE_FAILURES[*]}; packages and unregistered host configuration may remain" || echo 'Could not append installer recovery result; operator inspection is required.' >&2
  else
    install_journal_record recovery required manual "registered files and pre-install web/mail/core service active-enabled state restored where possible; packages, repository/module changes and unregistered host configuration may remain" || echo 'Could not append installer recovery result; operator inspection is required.' >&2
  fi
  echo "Installation rollback ended; host-level recovery is not complete. Journal: $INSTALL_JOURNAL" >&2
  exit "$status"
}
