#!/usr/bin/env bash
# Shared privileged Apache lifecycle checks for StePanel route helpers.
# The caller sets apache_service to apache2 or httpd before sourcing.
# shellcheck disable=SC2154

apache_lifecycle_snapshot() {
  systemctl show "$apache_service" \
    --property=ActiveState --property=SubState --property=MainPID \
    --property=NRestarts --property=Restart --property=RestartUSec \
    --property=TimeoutStartUSec \
    --property=Result --no-pager
}

# A unit can briefly be deactivating both because an operator requested a
# stop and because its main process exited during our operation. Preserve a
# requested stop, but do not infer user intent from ActiveState alone. systemd
# exposes the queued job type through list-jobs; a stop job is the authoritative
# indication that the manager is carrying out an explicit stop transaction.
apache_lifecycle_stop_job_pending() {
  local jobs
  jobs=$(LC_ALL=C systemctl list-jobs --no-legend --no-pager "$apache_service" 2>&1) || {
    printf 'Could not inspect pending systemd jobs while Apache was deactivating: %s\n' "$jobs" >&2
    return 2
  }
  awk -v unit="$apache_service" '$2 == unit && $3 == "stop" { found=1 } END { exit !found }' <<< "$jobs"
}

# /proc/uptime is monotonic and available in the Apache helper's service
# environment. Route stability must cover the manager's configured restart
# horizon, not merely a fixed count of fast successful HTTP requests.
apache_lifecycle_monotonic_seconds() {
  awk '{ print $1; exit }' /proc/uptime
}

apache_lifecycle_value() {
  local snapshot=$1 property=$2
  awk -F= -v property="$property" '$1 == property { print substr($0, index($0, "=") + 1); exit }' <<< "$snapshot"
}

# EL's apachectl wrapper rejects arguments after its service verbs. Use the
# httpd executable there for DUMP_RUN_CFG; Debian/Ubuntu keeps the environment
# setup in apachectl and generally has no `httpd` command.
apache_lifecycle_dump_run_config() {
  if command -v httpd >/dev/null 2>&1; then
    httpd -t -D DUMP_RUN_CFG
  elif command -v apachectl >/dev/null 2>&1; then
    apachectl -t -D DUMP_RUN_CFG
  else
    echo 'neither httpd nor apachectl is available' >&2
    return 1
  fi
}

# A successful systemctl reload or signal delivery only acknowledges that the
# request was sent. Apache's graceful restart is asynchronous. Capture both
# supported completion channels before signalling so a route cannot be
# reported active until Apache has logged that it loaded a new configuration.
apache_lifecycle_reload_ack_prepare() {
  local output error_log cursor metadata
  apache_lifecycle_ack_log=''
  apache_lifecycle_ack_dev=''
  apache_lifecycle_ack_inode=''
  apache_lifecycle_ack_size=''
  apache_lifecycle_ack_cursor=''

  if [[ ${apache_lifecycle_config_dump_valid:-0} == 1 ]]; then
    error_log=${apache_lifecycle_main_error_log:-}
  else
    output=$(apache_lifecycle_dump_run_config 2>&1) || output=''
    error_log=$(apache_lifecycle_error_log_from_dump "$output")
  fi
  if [[ $error_log == /* && -f $error_log && ! -L $error_log && -r $error_log ]]; then
    metadata=$(stat -c '%d %i %s' -- "$error_log") || return 1
    read -r apache_lifecycle_ack_dev apache_lifecycle_ack_inode apache_lifecycle_ack_size <<< "$metadata"
    apache_lifecycle_ack_log=$error_log
  fi

  if command -v journalctl >/dev/null 2>&1; then
    cursor=$(journalctl -u "$apache_service" --no-pager --lines=0 --show-cursor 2>/dev/null |
      sed -n 's/^-- cursor: //p' | tail -n 1)
    apache_lifecycle_ack_cursor=$cursor
  fi

  if [[ -z $apache_lifecycle_ack_log && -z $apache_lifecycle_ack_cursor ]]; then
    echo 'Cannot capture an Apache error-log or systemd-journal cursor to verify graceful-reload completion' >&2
    return 1
  fi
}

apache_lifecycle_reload_ack_seen() {
  local output metadata dev inode size
  if [[ -n $apache_lifecycle_ack_log && -f $apache_lifecycle_ack_log && ! -L $apache_lifecycle_ack_log ]]; then
    metadata=$(stat -c '%d %i %s' -- "$apache_lifecycle_ack_log") || metadata=''
    if [[ -n $metadata ]]; then
      read -r dev inode size <<< "$metadata"
      if [[ $dev == "$apache_lifecycle_ack_dev" && $inode == "$apache_lifecycle_ack_inode" &&
            $size =~ ^[0-9]+$ && $apache_lifecycle_ack_size =~ ^[0-9]+$ &&
            $size -gt $apache_lifecycle_ack_size ]]; then
        output=$(tail -c "+$((apache_lifecycle_ack_size + 1))" -- "$apache_lifecycle_ack_log") || output=''
        if grep -Eq 'AH00163: .*configured -- resuming normal operations|Server configured, listening on:' <<< "$output"; then
          return 0
        fi
      fi
    fi
  fi

  if [[ -n $apache_lifecycle_ack_cursor ]] && output=$(journalctl -u "$apache_service" \
    --no-pager --after-cursor="$apache_lifecycle_ack_cursor" -o cat 2>/dev/null); then
    if grep -Eq 'AH00163: .*configured -- resuming normal operations|Server configured, listening on:' <<< "$output"; then
      return 0
    fi
  fi
  return 1
}

apache_lifecycle_error_log_from_dump() {
  sed -n 's/^[[:space:]]*Main ErrorLog: "\([^"|]*\)".*/\1/p' <<< "$1" | head -n 1
}

# systemctl show exposes usec_t properties as systemd time-span strings (for
# example, RestartUSec=1s or RestartUSec=250ms), not as decimal microseconds.
# Normalize through systemd-analyze instead of guessing at the accepted unit
# grammar; the numeric result is used only for a bounded liveness horizon.
apache_lifecycle_timespan_usec() {
  local value=${1:-} output
  [[ -n $value && $value != infinity ]] || {
    echo 'Apache systemd time span is empty or unbounded' >&2
    return 1
  }
  command -v systemd-analyze >/dev/null 2>&1 || {
    echo 'systemd-analyze is required to parse Apache systemd time spans' >&2
    return 1
  }
  output=$(LC_ALL=C systemd-analyze timespan "$value" 2>&1) || {
    printf 'Could not parse Apache systemd time span %q: %s\n' "$value" "$output" >&2
    return 1
  }
  awk -F: '
    $1 ~ /^[[:space:]]*us[[:space:]]*$/ {
      gsub(/[[:space:]]/, "", $2)
      if ($2 !~ /^[0-9]+$/ || ++count != 1) exit 1
      value=$2
    }
    END { if (count != 1) exit 1; print value }
  ' <<< "$output"
}

# Apache's graceful reload is asynchronous. On large or SELinux-enforcing
# hosts it can take materially longer than a small fixed polling window. Use
# systemd's finite start/reload timeout as the operation bound, with a small
# notification margin. Refuse unbounded or unusually large unit policies so
# a privileged route mutation always has a predictable recovery budget.
apache_lifecycle_reload_timeout_seconds() {
  local value=${1:-} usec
  usec=$(apache_lifecycle_timespan_usec "$value") || return 1
  [[ $usec =~ ^[1-9][0-9]*$ ]] && (( usec <= 120000000 )) || {
    printf 'Apache TimeoutStartUSec is outside the supported bounded reload window: %s\n' "${value:-unavailable}" >&2
    return 1
  }
  printf '%s\n' "$(((usec + 999999) / 1000000 + 2))"
}

apache_lifecycle_set_reload_ack_deadline() {
  local snapshot=$1 timeout deadline
  timeout=$(apache_lifecycle_reload_timeout_seconds \
    "$(apache_lifecycle_value "$snapshot" TimeoutStartUSec)") || return 1
  deadline=$((SECONDS + timeout))
  if [[ ${apache_lifecycle_operation_deadline:-} =~ ^[1-9][0-9]*$ ]] &&
     (( apache_lifecycle_operation_deadline < deadline )); then
    deadline=$apache_lifecycle_operation_deadline
  fi
  apache_lifecycle_reload_ack_deadline=$deadline
}

apache_lifecycle_wait_reload_ack() {
  local deadline=${apache_lifecycle_reload_ack_deadline:-0} snapshot state pid restarts stop_job_status
  [[ $deadline =~ ^[1-9][0-9]*$ && $deadline -gt $SECONDS ]] || {
    apache_lifecycle_diagnostics 'Apache graceful-reload acknowledgement has no remaining bounded deadline'
    return 1
  }
  while (( SECONDS < deadline )); do
    snapshot=$(apache_lifecycle_snapshot) || {
      apache_lifecycle_diagnostics 'could not read Apache systemd state while waiting for graceful-reload completion'
      return 1
    }
    state=$(apache_lifecycle_value "$snapshot" ActiveState)
    pid=$(apache_lifecycle_value "$snapshot" MainPID)
    restarts=$(apache_lifecycle_value "$snapshot" NRestarts)
    case $state in
      active|reloading) ;;
      deactivating)
        if apache_lifecycle_stop_job_pending; then
          apache_lifecycle_recovery_allowed=0
          apache_lifecycle_diagnostics "Apache has an explicit systemd stop job before acknowledging graceful-reload completion (MainPID: $pid, NRestarts: $restarts); preserving the requested stopped state"
        else
          stop_job_status=$?
          if (( stop_job_status == 2 )); then
            apache_lifecycle_recovery_allowed=0
            apache_lifecycle_diagnostics 'could not establish whether Apache deactivation was operator-requested; preserving the stopped state'
          else
            apache_lifecycle_diagnostics "Apache entered deactivating without an explicit systemd stop job before acknowledging graceful-reload completion (MainPID: $pid, NRestarts: $restarts)"
          fi
        fi
        return 1
        ;;
      inactive|failed|activating) ;;
      *)
        apache_lifecycle_diagnostics "Apache reported an unexpected service state before graceful-reload completion (state: $state, MainPID: $pid, NRestarts: $restarts)"
        return 1
        ;;
    esac
    if [[ $state == active ]] && apache_lifecycle_reload_ack_seen; then
      printf 'Apache acknowledged graceful configuration load (MainPID %s, NRestarts %s)\n' "$pid" "$restarts" >&2
      return 0
    fi
    sleep 0.2
  done
  apache_lifecycle_diagnostics 'Apache did not acknowledge loading the graceful-reload configuration before the deadline'
  return 1
}

apache_lifecycle_report_config_access() {
  local output=$1 denied_path
  denied_path=$(sed -n 's/.*Could not open configuration file \(.*\): Permission denied.*/\1/p' <<< "$output" | head -n 1)
  [[ -n $denied_path ]] || return 0
  printf 'Apache could not read configuration path; inspecting every path component: %s\n' "$denied_path" >&2
  if command -v namei >/dev/null 2>&1; then namei -lZ -- "$denied_path" >&2 || true; fi
  ls -ldZ -- "$denied_path" >&2 || true
  if command -v matchpathcon >/dev/null 2>&1; then matchpathcon -V -- "$denied_path" >&2 || true; fi
}

apache_lifecycle_report_error_log() {
  local config_output=$1 error_log
  error_log=$(sed -n 's/^[[:space:]]*Main ErrorLog: "\([^"]*\)".*/\1/p' <<< "$config_output" | head -n 1)
  [[ -n $error_log ]] || return 0
  if [[ $error_log != /* || ! -f $error_log || -L $error_log ]]; then
    printf 'Apache main error log is not a safe readable regular file: %s\n' "$error_log" >&2
    return 0
  fi
  printf 'Recent Apache error log (%s):\n' "$error_log" >&2
  tail -n 120 -- "$error_log" >&2 || printf 'Could not read Apache error log: %s\n' "$error_log" >&2
}

apache_lifecycle_report_service_state() {
  local output
  output=$(systemctl show "$apache_service" --no-pager \
    --property=ActiveState --property=SubState --property=MainPID \
    --property=NRestarts --property=Result --property=ExecMainCode \
    --property=ExecMainStatus --property=ExecMainStartTimestamp \
    --property=InvocationID --property=ControlGroup \
    --property=TasksCurrent --property=TasksMax \
    --property=MemoryCurrent --property=MemoryPeak \
    --property=LimitNOFILE 2>&1) || {
      printf 'Could not collect Apache systemd exit and resource state: %s\n' "$output" >&2
      return 0
    }
  printf 'Apache systemd process and resource state:\n%s\n' "$output" >&2
}

apache_lifecycle_report_host_resources() {
  local pressure
  if command -v free >/dev/null 2>&1; then free -h >&2 || true; fi
  if command -v df >/dev/null 2>&1; then df -hP / /run >&2 || true; fi
  if command -v ps >/dev/null 2>&1; then
    printf 'Apache processes (including worker count and resident memory):\n' >&2
    ps -eo pid,ppid,state,etime,nlwp,rss,comm --sort=-rss 2>&1 |
      awk 'NR == 1 || $7 == "httpd" || $7 == "apache2" { print; shown++; if (shown >= 41) exit }' >&2 || true
  fi
  for pressure in cpu memory io; do
    if [[ -r /proc/pressure/$pressure ]]; then
      printf 'Linux %s pressure:\n' "$pressure" >&2
      cat "/proc/pressure/$pressure" >&2 || true
    fi
  done
}

apache_lifecycle_diagnostics() {
  local reason=${1:-Apache lifecycle operation failed} output
  printf '%s\n' "$reason" >&2
  apache_lifecycle_report_service_state
  apache_lifecycle_report_host_resources
  output=$(apache_lifecycle_dump_run_config 2>&1) || true
  [[ -z $output ]] || printf 'Apache configuration validation output:\n%s\n' "$output" >&2
  apache_lifecycle_report_config_access "$output"
  apache_lifecycle_report_error_log "$output"
  systemctl status "$apache_service" --no-pager >&2 || true
  journalctl -u "$apache_service" --no-pager -n 80 >&2 || true
  journalctl -k --no-pager -n 80 >&2 || true
  if command -v ausearch >/dev/null 2>&1; then
    ausearch -m AVC,USER_AVC -ts recent -c httpd 2>&1 | tail -n 80 >&2 || true
  fi
  if command -v dmesg >/dev/null 2>&1; then
    dmesg --ctime 2>&1 | tail -n 80 >&2 || true
  fi
  df -h / /run >&2 || true
  free -h >&2 || true
}

apache_lifecycle_relabel() {
  local path=$1
  [[ -e $path && ! -L $path ]] || { echo "refusing to relabel missing or linked Apache configuration: $path" >&2; return 1; }
  if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then
    command -v restorecon >/dev/null 2>&1 || { echo 'restorecon is required to label Apache configuration on an enforcing SELinux host' >&2; return 1; }
    command -v matchpathcon >/dev/null 2>&1 || { echo 'matchpathcon is required to verify Apache configuration labels on an enforcing SELinux host' >&2; return 1; }
    restorecon -F -- "$path" || {
      echo "could not restore the expected SELinux label on Apache configuration: $path" >&2
      return 1
    }
    if ! matchpathcon -V "$path" >/dev/null 2>&1; then
      echo "Apache configuration label does not match SELinux policy: $path" >&2
      matchpathcon "$path" >&2 || true
      ls -ldZ -- "$path" >&2 || true
      return 1
    fi
  fi
}

# Restore a configuration snapshot and reapply the label expected at its
# destination. Snapshots live in /tmp; moving one back preserves its temporary
# SELinux type unless the destination is explicitly relabeled.
apache_lifecycle_restore_file() {
  local backup=$1 path=$2 existed=$3
  if (( existed )); then
    mv -f -- "$backup" "$path" || {
      echo "could not restore Apache configuration snapshot to $path" >&2
      return 1
    }
    apache_lifecycle_relabel "$path" || {
      echo "restored Apache configuration could not be safely labeled: $path" >&2
      return 1
    }
  else
    rm -f -- "$path" || {
      echo "could not remove newly published Apache configuration $path" >&2
      return 1
    }
  fi
}

apache_lifecycle_config_test() {
  local output
  apache_lifecycle_config_dump_valid=0
  if output=$(apache_lifecycle_dump_run_config 2>&1); then
    apache_lifecycle_config_dump_valid=1
    apache_lifecycle_main_error_log=$(apache_lifecycle_error_log_from_dump "$output")
    printf '%s\n' "$output"
    return 0
  fi
  printf '%s\n' "$output" >&2
  apache_lifecycle_report_config_access "$output"
  return 1
}

apache_lifecycle_active() {
  local snapshot state pid
  snapshot=$(apache_lifecycle_snapshot) || return 1
  state=$(apache_lifecycle_value "$snapshot" ActiveState)
  pid=$(apache_lifecycle_value "$snapshot" MainPID)
  [[ $state == active && $pid =~ ^[1-9][0-9]*$ ]]
}

apache_lifecycle_recover() {
  local snapshot state pid deadline
  if [[ ${apache_lifecycle_recovery_allowed:-1} == 0 ]]; then
    echo 'Apache was stopped before this StePanel operation; leaving it stopped during rollback' >&2
    return 0
  fi
  snapshot=$(apache_lifecycle_snapshot) || {
    apache_lifecycle_diagnostics 'could not read Apache systemd state during recovery'
    return 1
  }
  state=$(apache_lifecycle_value "$snapshot" ActiveState)
  pid=$(apache_lifecycle_value "$snapshot" MainPID)
  [[ $state == active && $pid =~ ^[1-9][0-9]*$ ]] && return 0
  echo "Apache is $state during rollback; starting the previously active service" >&2
  if ! systemctl start "$apache_service"; then
    apache_lifecycle_diagnostics 'systemd could not start Apache during rollback'
    return 1
  fi
  deadline=$((SECONDS + 12))
  while (( SECONDS < deadline )); do
    snapshot=$(apache_lifecycle_snapshot) || break
    state=$(apache_lifecycle_value "$snapshot" ActiveState)
    pid=$(apache_lifecycle_value "$snapshot" MainPID)
    [[ $state == active && $pid =~ ^[1-9][0-9]*$ ]] && return 0
    sleep 0.2
  done
  apache_lifecycle_diagnostics "Apache did not become active during rollback (state: $state, MainPID: $pid)"
  return 1
}

apache_lifecycle_reload() {
  local before after before_pid before_restarts state pid restarts deadline stop_job_status
  apache_lifecycle_route_batch_guard || {
    apache_lifecycle_diagnostics 'a grouped Apache route batch is pending; reconcile it before reloading Apache'
    return 1
  }
  before=$(apache_lifecycle_snapshot) || {
    apache_lifecycle_diagnostics 'could not read Apache systemd state before reload'
    return 1
  }
  state=$(apache_lifecycle_value "$before" ActiveState)
  if [[ -z ${apache_lifecycle_recovery_allowed+x} ]]; then
    if [[ $state == active ]]; then
      apache_lifecycle_recovery_allowed=1
    else
      apache_lifecycle_recovery_allowed=0
    fi
  fi
  [[ $state == active ]] || {
    apache_lifecycle_diagnostics "Apache was not active before StePanel change (state: $(apache_lifecycle_value "$before" ActiveState))"
    return 1
  }
  before_pid=$(apache_lifecycle_value "$before" MainPID)
  before_restarts=$(apache_lifecycle_value "$before" NRestarts)
  [[ $before_pid =~ ^[1-9][0-9]*$ && $before_restarts =~ ^[0-9]+$ ]] || {
    apache_lifecycle_diagnostics 'Apache systemd process identity was unavailable before reload'
    return 1
  }

  apache_lifecycle_reload_ack_prepare || {
    apache_lifecycle_diagnostics 'could not establish an Apache graceful-reload completion cursor'
    return 1
  }
  apache_lifecycle_set_reload_ack_deadline "$before" || {
    apache_lifecycle_diagnostics 'could not establish a finite Apache graceful-reload deadline from systemd'
    return 1
  }

  # `systemctl reload` invokes the distribution unit's ExecReload. On EL that
  # is `httpd -k graceful`, which can spawn an unmanaged daemon if Apache's
  # main process exits between our state check and ExecReload's PID-file
  # lookup. Signal the unit's tracked main process through systemd instead:
  # a stop/restart race then fails closed without starting Apache outside its
  # service cgroup. SIGUSR1 is Apache's documented graceful-restart signal.
  if ! systemctl kill --kill-whom=main --signal=SIGUSR1 "$apache_service"; then
    apache_lifecycle_diagnostics 'systemd could not deliver Apache graceful-reload signal to the tracked main process'
    return 1
  fi

  # SIGUSR1 delivery and systemctl success are not completion acknowledgments.
  # In particular, systemd can still report active while Apache has not loaded
  # the changed configuration. Wait for Apache's post-signal configuration
  # event, while rejecting unit exits and restart failures immediately.
  if ! apache_lifecycle_wait_reload_ack; then
    after=$(apache_lifecycle_snapshot) || {
      apache_lifecycle_diagnostics 'could not read Apache state after graceful-reload acknowledgement failed'
      return 1
    }
    state=$(apache_lifecycle_value "$after" ActiveState)
    if [[ ( $state == inactive || $state == failed ) && ${apache_lifecycle_recovery_allowed:-1} != 0 ]]; then
      echo 'Apache exited before acknowledging its graceful reload; attempting service recovery' >&2
      if ! systemctl start "$apache_service"; then
        apache_lifecycle_diagnostics 'systemd could not recover Apache after an unacknowledged graceful reload'
        return 1
      fi
      apache_lifecycle_set_reload_ack_deadline "$after" || {
        apache_lifecycle_diagnostics 'could not establish a finite Apache recovery deadline from systemd'
        return 1
      }
      if ! apache_lifecycle_wait_reload_ack; then
        apache_lifecycle_diagnostics 'Apache service recovery did not acknowledge loading the changed configuration'
        return 1
      fi
    else
      return 1
    fi
  fi

  # Observe unit transitions rather than assuming reload completion means the
  # old daemon survived. A changed PID or restart counter proves systemd
  # replaced the process; the caller then verifies the exact route response.
  deadline=$((SECONDS + 12))
  while (( SECONDS < deadline )); do
    after=$(apache_lifecycle_snapshot) || {
      apache_lifecycle_diagnostics 'could not read Apache systemd state after reload'
      return 1
    }
    state=$(apache_lifecycle_value "$after" ActiveState)
    pid=$(apache_lifecycle_value "$after" MainPID)
    restarts=$(apache_lifecycle_value "$after" NRestarts)
    if [[ $state == deactivating ]]; then
      if apache_lifecycle_stop_job_pending; then
        apache_lifecycle_recovery_allowed=0
        echo 'Apache has an explicit systemd stop job during the StePanel operation; preserving the requested stopped state' >&2
      else
        stop_job_status=$?
        if (( stop_job_status == 2 )); then
          apache_lifecycle_recovery_allowed=0
          apache_lifecycle_diagnostics 'could not establish whether Apache deactivation was operator-requested; preserving the stopped state'
        else
          echo 'Apache entered deactivating without an explicit systemd stop job during the StePanel operation; rollback may recover the service' >&2
        fi
      fi
      return 1
    fi
    if [[ $state == active && $pid =~ ^[1-9][0-9]*$ && $restarts =~ ^[0-9]+$ ]]; then
      if [[ $pid != "$before_pid" || $restarts != "$before_restarts" ]]; then
        printf 'Apache process transition verified (MainPID %s -> %s, NRestarts %s -> %s)\n' "$before_pid" "$pid" "$before_restarts" "$restarts" >&2
        return 0
      fi
      # Same-process graceful reloads are verified by the caller's unique
      # response marker, which proves the loaded route generation.
      return 0
    fi
    sleep 0.2
  done
  if [[ ( $state == inactive || $state == failed ) && ${apache_lifecycle_recovery_allowed:-1} != 0 ]]; then
    echo 'Apache stopped during a StePanel reload; attempting service recovery' >&2
    if systemctl start "$apache_service"; then
      deadline=$((SECONDS + 12))
      while (( SECONDS < deadline )); do
        after=$(apache_lifecycle_snapshot) || break
        state=$(apache_lifecycle_value "$after" ActiveState)
        pid=$(apache_lifecycle_value "$after" MainPID)
        restarts=$(apache_lifecycle_value "$after" NRestarts)
        if [[ $state == active && $pid =~ ^[1-9][0-9]*$ ]]; then
          printf 'Apache recovered after reload failure (MainPID: %s, NRestarts: %s)\n' "$pid" "$restarts" >&2
          return 0
        fi
        sleep 0.2
      done
    fi
  fi
  apache_lifecycle_diagnostics "Apache did not return to an active state after reload (last state: $state, MainPID: $pid, NRestarts: $restarts)"
  return 1
}

# Route batches stage several individually valid vhosts before one activation.
# Every other Apache writer shares this lifecycle library, so a pending batch
# must block its reload unless the caller holds that exact batch identity.
apache_lifecycle_load_route_batch_journal() {
  declare -F route_batch_journal_guard_action >/dev/null && return 0
  local lifecycle_source=${BASH_SOURCE[0]} source_dir candidate owner mode
  source_dir=${lifecycle_source%/*}
  local -a candidates=(
    "$source_dir/route-batch-journal.sh"
    "$source_dir/../lib/route-batch-journal.sh"
  )
  for candidate in "${candidates[@]}"; do
    [[ -f $candidate && ! -L $candidate ]] || continue
    owner=$(stat -c '%u' -- "$candidate") || continue
    [[ $owner == 0 || $owner == "$EUID" ]] || continue
    mode=$(stat -c '%a' -- "$candidate") || continue
    [[ $mode =~ ^[0-7]{3,4}$ ]] || continue
    (( (8#$mode & 022) == 0 )) || continue
    # shellcheck source=../lib/route-batch-journal.sh
    . "$candidate" || continue
    declare -F route_batch_journal_guard_action >/dev/null && return 0
  done
  return 1
}

apache_lifecycle_route_batch_guard() {
  local directory=${route_batch_journal_dir:-/var/lib/ste-panel/route-batches}
  apache_lifecycle_load_route_batch_journal || {
    echo 'trusted Apache route-batch journal guard is unavailable' >&2
    return 1
  }
  route_batch_journal_guard_action \
    "$directory" apache apply-staged "${STEPANEL_APACHE_BATCH_TXN:-}"
}

apache_lifecycle_new_revision() {
  local site=$1 domain=$2 now
  now=$(date +%s%N) || return 1
  printf '%s:%s:%s:%s\n' "$site" "$domain" "$now" "$RANDOM" | sha256sum | cut -c1-32
}

apache_lifecycle_read_revision() {
  local path=$1 revision
  revision=$(awk '
    tolower($1) == "header" && tolower($2) == "always" && tolower($3) == "set" && tolower($4) == "x-stepanel-route-revision" {
      gsub(/^"/, "", $5)
      gsub(/"$/, "", $5)
      print $5
      exit
    }
  ' "$path") || return 1
  [[ -z $revision || $revision =~ ^[0-9a-f]{32}$ ]] || return 1
  printf '%s' "$revision"
}

apache_lifecycle_probe() {
  local domain=$1 expected_revision=$2 expected_status=${3:-any} absent_revision=${4:-}
  local deadline=$((SECONDS + 20)) response status headers revision route_domain tls_response tls_status
  local route_ok before after before_state before_pid before_restarts before_restart before_restart_usec
  local state pid restarts after_restart restart_usec stable_horizon stable_now stable_elapsed
  local stable_samples=0 stable_pid='' stable_restarts='' stable_since=''
  local configured_restart_usec='' configured_restart_value=''
  local required_stable_samples=7
  command -v curl >/dev/null 2>&1 || { echo 'curl is required to verify the live Apache route' >&2; return 1; }
  while (( SECONDS < deadline )); do
    before=$(apache_lifecycle_snapshot) || {
      apache_lifecycle_diagnostics 'could not read Apache systemd state during live route verification'
      return 1
    }
    before_state=$(apache_lifecycle_value "$before" ActiveState)
    before_pid=$(apache_lifecycle_value "$before" MainPID)
    before_restarts=$(apache_lifecycle_value "$before" NRestarts)
    before_restart=$(apache_lifecycle_value "$before" Restart)
    before_restart_usec=$(apache_lifecycle_value "$before" RestartUSec)
    state=$before_state
    pid=$before_pid
    restarts=$before_restarts
    if [[ $before_state == reloading && $before_pid =~ ^[1-9][0-9]*$ && $before_restarts =~ ^[0-9]+$ ]]; then
      # systemd reports ActiveState=reloading while ExecReload or Apache's
      # graceful restart is still settling. This is not proof of failure, but
      # it is also not a sample that can establish route availability. Keep
      # observing within the existing deadline and only probe once the unit
      # returns to active.
      stable_samples=0
      stable_pid=''
      stable_restarts=''
      stable_since=''
      sleep 0.2
      continue
    fi
    if [[ $before_state != active || ! $before_pid =~ ^[1-9][0-9]*$ || ! $before_restarts =~ ^[0-9]+$ ]]; then
      apache_lifecycle_diagnostics "Apache left its active process state during live route verification (state: $before_state, MainPID: $before_pid, NRestarts: $before_restarts)"
      return 1
    fi
    if [[ $before_restart != on-success && $before_restart != always ]]; then
      apache_lifecycle_diagnostics "Apache lacks a bounded clean-exit recovery policy (Restart: ${before_restart:-unavailable}, RestartUSec: ${before_restart_usec:-unavailable}); run the StePanel installer upgrade or repair to restore its Apache restart drop-in"
      return 1
    fi
    if [[ -z $configured_restart_usec ]]; then
      configured_restart_usec=$(apache_lifecycle_timespan_usec "$before_restart_usec") || {
        apache_lifecycle_diagnostics "Apache restart interval could not be normalized (RestartUSec: ${before_restart_usec:-unavailable})"
        return 1
      }
      [[ $configured_restart_usec =~ ^[1-9][0-9]*$ ]] &&
        (( configured_restart_usec <= 16000000 )) || {
          apache_lifecycle_diagnostics "Apache restart interval is outside the safe bound (RestartUSec: ${before_restart_usec:-unavailable})"
          return 1
        }
      configured_restart_value=$before_restart_usec
    elif [[ $before_restart_usec != "$configured_restart_value" ]]; then
      apache_lifecycle_diagnostics 'Apache restart interval changed during live route verification'
      return 1
    fi

    route_ok=0
    if response=$(curl --noproxy '*' --silent --show-error --connect-timeout 1 --max-time 2 \
      --resolve "$domain:80:127.0.0.1" --dump-header - --output /dev/null \
      --write-out $'\nSTEPANEL_STATUS=%{http_code}' "http://$domain/" 2>/dev/null); then
      status=$(awk -F= '/^STEPANEL_STATUS=/ { value=$2 } END { print value }' <<< "$response")
      headers=$(sed '/^STEPANEL_STATUS=/d' <<< "$response")
      revision=$(awk -F: 'tolower($1) == "x-stepanel-route-revision" { gsub(/[[:space:]]/, "", $2); print $2; exit }' <<< "$headers")
      route_domain=$(awk -F: 'tolower($1) == "x-stepanel-route-domain" { gsub(/^[[:space:]]+|[[:space:]]+$/, "", $2); print tolower($2); exit }' <<< "$headers")
      if [[ $expected_revision == absent ]]; then
        # An unmatched Host may reach Apache's first configured vhost. Its
        # revision marker belongs to another site and must not block deletion.
        if [[ $route_domain != "${domain,,}" &&
              ( -z $absent_revision || $revision != "$absent_revision" ) ]]; then
          route_ok=1
        fi
      elif [[ $expected_revision == legacy || $revision == "$expected_revision" ]]; then
        case "$expected_status" in
          any) [[ $status =~ ^[1-5][0-9][0-9]$ ]] && route_ok=1 ;;
          503|non-503)
            if [[ $status == 503 && $expected_status == 503 ]] ||
               [[ $status =~ ^[1-5][0-9][0-9]$ && $status != 503 && $expected_status == non-503 ]]; then
              route_ok=1
            fi
            if (( ! route_ok )) && [[ $status =~ ^30[1278]$ ]] &&
               tls_response=$(curl --noproxy '*' --silent --show-error --insecure --connect-timeout 1 --max-time 2 \
                 --resolve "$domain:443:127.0.0.1" --dump-header - --output /dev/null \
                 --write-out $'\nSTEPANEL_STATUS=%{http_code}' "https://$domain/" 2>/dev/null); then
              tls_status=$(awk -F= '/^STEPANEL_STATUS=/ { value=$2 } END { print value }' <<< "$tls_response")
              if [[ $tls_status == 503 && $expected_status == 503 ]] ||
                 [[ $tls_status =~ ^[1-5][0-9][0-9]$ && $tls_status != 503 && $expected_status == non-503 ]]; then
                route_ok=1
              fi
            fi
            ;;
        esac
      fi
    fi

    after=$(apache_lifecycle_snapshot) || {
      apache_lifecycle_diagnostics 'could not read Apache systemd state after a live route response'
      return 1
    }
    state=$(apache_lifecycle_value "$after" ActiveState)
    pid=$(apache_lifecycle_value "$after" MainPID)
    restarts=$(apache_lifecycle_value "$after" NRestarts)
    after_restart=$(apache_lifecycle_value "$after" Restart)
    restart_usec=$(apache_lifecycle_value "$after" RestartUSec)
    if [[ $state == reloading && $pid =~ ^[1-9][0-9]*$ && $restarts =~ ^[0-9]+$ ]]; then
      # The request may have completed just as systemd began a reload. Do not
      # count that response toward the stable window; the next active sample
      # must prove the route and process identity after the transition.
      stable_samples=0
      stable_pid=''
      stable_restarts=''
      stable_since=''
      sleep 0.2
      continue
    fi
    if [[ $state != active || ! $pid =~ ^[1-9][0-9]*$ || ! $restarts =~ ^[0-9]+$ ]]; then
      apache_lifecycle_diagnostics "Apache stopped during live route verification (state: $state, MainPID: $pid, NRestarts: $restarts)"
      return 1
    fi
    if [[ $before_restart != "$after_restart" || $before_restart_usec != "$restart_usec" ]]; then
      apache_lifecycle_diagnostics 'Apache systemd restart policy changed during live route verification'
      return 1
    fi

    # A successful curl is only one observation. Require the route response
    # and the same active systemd process identity to remain stable across
    # several samples and beyond the manager's configured restart interval by
    # more than one poll interval. A clean exit can be delayed beyond a
    # handful of successful requests; returning before systemd has had time to
    # observe and schedule that exit would recreate the false-success window.
    if (( route_ok )) && [[ $before_pid == "$pid" && $before_restarts == "$restarts" &&
                            $before_restart == "$after_restart" &&
                            $configured_restart_usec =~ ^[1-9][0-9]*$ &&
                            $restart_usec == "$before_restart_usec" ]]; then
      if [[ $stable_pid == "$pid" && $stable_restarts == "$restarts" ]]; then
        stable_samples=$((stable_samples + 1))
        if [[ -z $stable_since ]]; then
          stable_since=$(apache_lifecycle_monotonic_seconds) || {
            apache_lifecycle_diagnostics 'could not read a monotonic clock while verifying Apache route stability'
            return 1
          }
        fi
      else
        stable_pid=$pid
        stable_restarts=$restarts
        stable_samples=1
        stable_since=$(apache_lifecycle_monotonic_seconds) || {
          apache_lifecycle_diagnostics 'could not read a monotonic clock while verifying Apache route stability'
          return 1
        }
      fi
      if (( stable_samples >= required_stable_samples )); then
        stable_now=$(apache_lifecycle_monotonic_seconds) || {
          apache_lifecycle_diagnostics 'could not read a monotonic clock while verifying Apache route stability'
          return 1
        }
        [[ $stable_since =~ ^[0-9]+([.][0-9]+)?$ && $stable_now =~ ^[0-9]+([.][0-9]+)?$ ]] || {
          apache_lifecycle_diagnostics 'monotonic clock returned an invalid value while verifying Apache route stability'
          return 1
        }
        stable_horizon=$(awk -v restart_usec="$configured_restart_usec" 'BEGIN { printf "%.3f", (restart_usec + 300000) / 1000000 }') || return 1
        stable_elapsed=$(awk -v start="$stable_since" -v now="$stable_now" 'BEGIN { printf "%.3f", now - start }') || return 1
        if awk -v elapsed="$stable_elapsed" -v horizon="$stable_horizon" 'BEGIN { exit !(elapsed >= horizon) }'; then
          printf 'Apache route verified across %s stable observations for %ss (MainPID %s, NRestarts %s)\n' \
            "$stable_samples" "$stable_elapsed" "$pid" "$restarts" >&2
          return 0
        fi
      fi
    else
      stable_samples=0
      stable_pid=$pid
      stable_restarts=$restarts
      stable_since=''
    fi
    sleep 0.2
  done
  apache_lifecycle_diagnostics "live route verification did not remain stable for $domain (expected revision: $expected_revision, status policy: $expected_status, stable observations: $stable_samples/$required_stable_samples, MainPID: $pid, NRestarts: $restarts)"
  return 1
}

# Probe a bounded route group in parallel waves. The shared Apache listener
# should not receive an unbounded burst from one site's aliases, but serial
# two-second probes can exceed the broker's recovery window for 32 domains.
apache_lifecycle_probe_batch_routes() {
  local output_dir start end index domain expected_revision response status headers revision route_domain
  local failed=0
  local -a domains=() revisions=() pids=()
  (($# >= 4 && $# <= 64 && $# % 2 == 0)) || { echo 'Apache batch route check requires 2 to 32 domain/revision pairs' >&2; return 1; }
  while (($#)); do
    domain=${1,,}; expected_revision=$2; shift 2
    [[ $domain =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ && ( $expected_revision == absent || $expected_revision =~ ^[0-9a-f]{32}$ ) ]] || {
      echo 'invalid Apache route identity in batch probe' >&2
      return 1
    }
    domains+=("$domain")
    revisions+=("$expected_revision")
  done
  output_dir=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-apache-batch-probe.XXXXXX") || {
    echo 'could not create temporary storage for Apache batch route verification' >&2
    return 1
  }
  local parallelism=8
  for (( start=0; start<${#domains[@]}; start+=parallelism )); do
    end=$((start + parallelism))
    (( end > ${#domains[@]} )) && end=${#domains[@]}
    pids=()
    for (( index=start; index<end; index++ )); do
      domain=${domains[index]}
      curl --noproxy '*' --silent --show-error --connect-timeout 1 --max-time 2 \
        --resolve "$domain:80:127.0.0.1" --dump-header - --output /dev/null \
        --write-out $'\nSTEPANEL_STATUS=%{http_code}' "http://$domain/" >"$output_dir/$index" 2>&1 &
      pids+=("$!")
    done
    for (( index=start; index<end; index++ )); do
      domain=${domains[index]}
      if ! wait "${pids[index-start]}"; then
        echo "Apache did not return a response for batch route $domain" >&2
        sed -n '1,8p' "$output_dir/$index" >&2 || true
        failed=1
        continue
      fi
      if ! response=$(cat -- "$output_dir/$index"); then
        echo "could not read Apache response for batch route $domain" >&2
        failed=1
        continue
      fi
      status=$(awk -F= '/^STEPANEL_STATUS=/ { value=$2 } END { print value }' <<< "$response")
      headers=$(sed '/^STEPANEL_STATUS=/d' <<< "$response")
      revision=$(awk -F: 'tolower($1) == "x-stepanel-route-revision" { gsub(/[[:space:]]/, "", $2); print $2; exit }' <<< "$headers")
      route_domain=$(awk -F: 'tolower($1) == "x-stepanel-route-domain" { gsub(/^[[:space:]]+|[[:space:]]+$/, "", $2); print tolower($2); exit }' <<< "$headers")
      if [[ ${revisions[index]} == absent ]]; then
        # An unrelated fallback vhost may answer, but the route being removed
        # must not retain its StePanel route identity.
        if [[ $route_domain == "$domain" || ! $status =~ ^[1-5][0-9][0-9]$ ]]; then
          echo "Apache rolled-back route is still active: $domain" >&2
          failed=1
        fi
      elif [[ $route_domain != "$domain" || $revision != "${revisions[index]}" || ! $status =~ ^[1-5][0-9][0-9]$ ]]; then
        echo "Apache batch route verification failed for $domain (reported domain: ${route_domain:-missing}, revision: ${revision:-missing}, status: ${status:-missing})" >&2
        failed=1
      fi
    done
  done
  if ! rm -rf -- "$output_dir"; then
    echo "could not remove temporary Apache batch probe data at $output_dir" >&2
    return 1
  fi
  (( failed == 0 ))
}

# apache_lifecycle_probe_batch verifies every newly published domain during
# one process-stability window. Calling apache_lifecycle_probe once per route
# would repeat the full systemd RestartUSec horizon for every domain and erase
# the time saved by a single batched reload.
apache_lifecycle_probe_batch() {
  # Wait for the complete systemd restart horizon before probing routes. A
  # route response observed before that horizon can precede a delayed Apache
  # exit, so it cannot count as stable evidence. The final eight-wide waves
  # take at most eight seconds; the deadline includes the maximum permitted
  # restart horizon and manager/scheduling margin.
  local deadline=$((SECONDS + 30)) before after state pid restarts before_pid before_restarts final final_state final_pid final_restarts
  local stop_job_status
  local restart_policy restart_usec after_restart_policy after_restart_usec configured_restart_usec='' stable_samples=0 stable_pid='' stable_restarts=''
  local stable_since='' stable_now stable_horizon stable_elapsed domain expected_revision
  local -a domains=() route_pairs=()
  if [[ ${apache_lifecycle_operation_deadline:-} =~ ^[1-9][0-9]*$ ]] &&
     (( apache_lifecycle_operation_deadline < deadline )); then
    deadline=$apache_lifecycle_operation_deadline
  fi
  (($# >= 4 && $# <= 64 && $# % 2 == 0)) || { echo 'Apache route batch probe requires 2 to 32 domain/revision pairs' >&2; return 1; }
  while (($#)); do
    domain=${1,,}; expected_revision=$2; shift 2
    [[ $domain =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ && ( $expected_revision == absent || $expected_revision =~ ^[0-9a-f]{32}$ ) ]] || {
      echo 'invalid Apache route batch probe identity' >&2
      return 1
    }
    domains+=("$domain")
    route_pairs+=("$domain" "$expected_revision")
  done
  command -v curl >/dev/null 2>&1 || { echo 'curl is required to verify live Apache routes' >&2; return 1; }

  while (( SECONDS < deadline )); do
    before=$(apache_lifecycle_snapshot) || {
      apache_lifecycle_diagnostics 'could not inspect Apache before batch route verification'
      return 1
    }
    state=$(apache_lifecycle_value "$before" ActiveState)
    before_pid=$(apache_lifecycle_value "$before" MainPID)
    before_restarts=$(apache_lifecycle_value "$before" NRestarts)
    restart_policy=$(apache_lifecycle_value "$before" Restart)
    restart_usec=$(apache_lifecycle_value "$before" RestartUSec)
    if [[ $state == deactivating ]]; then
      if apache_lifecycle_stop_job_pending; then
        apache_lifecycle_recovery_allowed=0
        apache_lifecycle_diagnostics 'Apache has an explicit systemd stop job during batch route verification; preserving the requested stopped state'
      else
        stop_job_status=$?
        if (( stop_job_status == 2 )); then
          apache_lifecycle_recovery_allowed=0
          apache_lifecycle_diagnostics 'could not establish whether Apache deactivation was operator-requested during batch route verification; preserving the stopped state'
        else
          apache_lifecycle_diagnostics 'Apache entered deactivating during batch route verification without an explicit stop job'
        fi
      fi
      return 1
    fi
    if [[ $state == reloading ]]; then
      stable_samples=0; stable_pid=''; stable_restarts=''; stable_since=''
      sleep 0.2
      continue
    fi
    if [[ $state != active || ! $before_pid =~ ^[1-9][0-9]*$ || ! $before_restarts =~ ^[0-9]+$ ]]; then
      apache_lifecycle_diagnostics "Apache left its active process state during route batch verification (state: $state, MainPID: $before_pid, NRestarts: $before_restarts)"
      return 1
    fi
    if [[ $restart_policy != on-success && $restart_policy != always ]]; then
      apache_lifecycle_diagnostics "Apache lacks a bounded clean-exit recovery policy (Restart: ${restart_policy:-unavailable}, RestartUSec: ${restart_usec:-unavailable})"
      return 1
    fi
    if [[ -z $configured_restart_usec ]]; then
      configured_restart_usec=$(apache_lifecycle_timespan_usec "$restart_usec") || {
        apache_lifecycle_diagnostics "Apache restart interval could not be normalized (RestartUSec: ${restart_usec:-unavailable})"
        return 1
      }
      [[ $configured_restart_usec =~ ^[1-9][0-9]*$ ]] && (( configured_restart_usec <= 16000000 )) || {
        apache_lifecycle_diagnostics "Apache restart interval is outside the safe bound (RestartUSec: ${restart_usec:-unavailable})"
        return 1
      }
    elif [[ $(apache_lifecycle_timespan_usec "$restart_usec") != "$configured_restart_usec" ]]; then
      apache_lifecycle_diagnostics 'Apache restart interval changed during route batch verification'
      return 1
    fi

    after=$(apache_lifecycle_snapshot) || {
      apache_lifecycle_diagnostics 'could not inspect Apache after a process-stability observation'
      return 1
    }
    state=$(apache_lifecycle_value "$after" ActiveState)
    pid=$(apache_lifecycle_value "$after" MainPID)
    restarts=$(apache_lifecycle_value "$after" NRestarts)
    after_restart_policy=$(apache_lifecycle_value "$after" Restart)
    after_restart_usec=$(apache_lifecycle_value "$after" RestartUSec)
    if [[ $state == reloading ]]; then
      stable_samples=0; stable_pid=''; stable_restarts=''; stable_since=''
      sleep 0.2
      continue
    fi
    if [[ $state != active || ! $pid =~ ^[1-9][0-9]*$ || ! $restarts =~ ^[0-9]+$ ]]; then
      apache_lifecycle_diagnostics "Apache stopped during route batch verification (state: $state, MainPID: $pid, NRestarts: $restarts)"
      return 1
    fi
    if [[ $restart_policy != "$after_restart_policy" || $restart_usec != "$after_restart_usec" ]]; then
      apache_lifecycle_diagnostics 'Apache systemd restart policy changed during batch route verification'
      return 1
    fi
    if [[ $before_pid == "$pid" && $before_restarts == "$restarts" ]]; then
      if [[ $stable_pid == "$pid" && $stable_restarts == "$restarts" ]]; then
        stable_samples=$((stable_samples + 1))
      else
        stable_pid=$pid; stable_restarts=$restarts; stable_samples=1
        stable_since=$(apache_lifecycle_monotonic_seconds) || return 1
      fi
      if (( stable_samples >= 7 )); then
        stable_now=$(apache_lifecycle_monotonic_seconds) || return 1
        stable_horizon=$(awk -v usec="$configured_restart_usec" 'BEGIN { printf "%.3f", (usec + 300000) / 1000000 }') || return 1
        stable_elapsed=$(awk -v start="$stable_since" -v now="$stable_now" 'BEGIN { printf "%.3f", now - start }') || return 1
        if awk -v elapsed="$stable_elapsed" -v horizon="$stable_horizon" 'BEGIN { exit !(elapsed >= horizon) }'; then
          apache_lifecycle_probe_batch_routes "${route_pairs[@]}" || {
            apache_lifecycle_diagnostics 'Apache service stayed active, but the final batch route verification failed'
            return 1
          }
          final=$(apache_lifecycle_snapshot) || {
            apache_lifecycle_diagnostics 'could not inspect Apache after final batch route verification'
            return 1
          }
          final_state=$(apache_lifecycle_value "$final" ActiveState)
          final_pid=$(apache_lifecycle_value "$final" MainPID)
          final_restarts=$(apache_lifecycle_value "$final" NRestarts)
          if [[ $final_state != active || $final_pid != "$pid" || $final_restarts != "$restarts" ]]; then
            apache_lifecycle_diagnostics "Apache changed process state during final batch route verification (state: $final_state, MainPID: $final_pid, NRestarts: $final_restarts)"
            return 1
          fi
          printf 'Apache route batch verified %s domain(s) across %s stable observations for %ss (MainPID %s, NRestarts %s)\n' \
            "${#domains[@]}" "$stable_samples" "$stable_elapsed" "$pid" "$restarts" >&2
          return 0
        fi
      fi
    else
      stable_samples=0; stable_pid=''; stable_restarts=''; stable_since=''
    fi
    sleep 0.2
  done
  apache_lifecycle_diagnostics 'not every affected Apache route remained correctly served across the systemd restart horizon'
  return 1
}
