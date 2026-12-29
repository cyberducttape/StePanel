#!/usr/bin/env bash
# Record the host web-service state before installer package scripts or
# takeover logic can change it. Restore these two operator-visible properties
# if a pre-commit install/upgrade fails; foreign service configuration itself
# is deliberately never overwritten by this helper.
declare -Ag INSTALL_HOST_SERVICE_WAS_ACTIVE=()
declare -Ag INSTALL_HOST_SERVICE_WAS_ENABLED=()

install_capture_service_state() {
  local service=$1 active enabled
  active=$(systemctl is-active "$service" 2>/dev/null || true)
  enabled=$(systemctl is-enabled "$service" 2>/dev/null || true)
  INSTALL_HOST_SERVICE_WAS_ACTIVE[$service]=0
  INSTALL_HOST_SERVICE_WAS_ENABLED[$service]=0
  [[ $active != active ]] || INSTALL_HOST_SERVICE_WAS_ACTIVE[$service]=1
  [[ $enabled != enabled && $enabled != enabled-runtime ]] || INSTALL_HOST_SERVICE_WAS_ENABLED[$service]=1
}

# systemctl is-active only reports the stable "active" state in its plain
# output. During a systemd restart delay, a service is "activating" while
# still able to reopen its database. Treat transitional live states as running
# when deciding whether to drain and stop StePanel before snapshotting SQLite.
install_service_is_active_or_starting() {
  local service=$1 load_state state pid
  load_state=$(systemctl show "$service" --property=LoadState --value) || {
    printf 'Could not inspect systemd load state for %s before the installer transaction.\n' "$service" >&2
    return 2
  }
  [[ -n $load_state ]] || {
    printf 'Systemd returned an empty load state for %s before the installer transaction.\n' "$service" >&2
    return 2
  }
  if [[ $load_state == not-found ]]; then
    state=$(systemctl show "$service" --property=ActiveState --value) || {
      printf 'Could not inspect runtime state for absent systemd unit %s.\n' "$service" >&2
      return 2
    }
    pid=$(systemctl show "$service" --property=MainPID --value) || {
      printf 'Could not inspect MainPID for absent systemd unit %s.\n' "$service" >&2
      return 2
    }
    case $state in
      active|activating|deactivating|reloading|refreshing|maintenance) return 0 ;;
      inactive|failed)
        [[ $pid == 0 ]] && return 1
        ;;
    esac
    printf 'Absent systemd unit %s has an unsafe runtime state (ActiveState=%s, MainPID=%s).\n' \
      "$service" "${state:-empty}" "${pid:-unknown}" >&2
    return 2
  fi
  case $load_state in
    loaded|masked|stub|generated|transient|merged|dependency) ;;
    *)
      printf 'Unexpected systemd LoadState for %s: %s\n' "$service" "$load_state" >&2
      return 2
      ;;
  esac
  state=$(systemctl show "$service" --property=ActiveState --value) || {
    printf 'Could not inspect systemd state for %s before the installer transaction.\n' "$service" >&2
    return 2
  }
  case $state in
    active|activating|deactivating|reloading|refreshing|maintenance) return 0 ;;
    inactive|failed) return 1 ;;
    *)
      printf 'Unexpected systemd ActiveState for %s: %s\n' "$service" "${state:-empty}" >&2
      return 2
      ;;
  esac
}

install_any_service_active_or_starting() {
  local service status active=0
  for service in "$@"; do
    if install_service_is_active_or_starting "$service"; then
      active=1
    else
      status=$?
      (( status == 1 )) || return "$status"
    fi
  done
  (( active ))
}

# Stop is synchronous for ordinary units, but verify both ActiveState and
# MainPID before the installer copies SQLite's database/WAL/SHM file set.
# Return only after no process can mutate or checkpoint the database.
install_stop_service_quiescent() {
  local service=$1 attempts=${2:-40} load_state state pid attempt
  [[ $attempts =~ ^[1-9][0-9]*$ ]] || {
    echo 'Invalid systemd stop verification deadline.' >&2
    return 1
  }
  load_state=$(systemctl show "$service" --property=LoadState --value) || {
    printf 'Could not inspect systemd load state for %s before stopping it.\n' "$service" >&2
    return 1
  }
  if [[ $load_state == not-found ]]; then
    state=$(systemctl show "$service" --property=ActiveState --value) || {
      printf 'Could not inspect runtime state for absent systemd unit %s before stopping it.\n' "$service" >&2
      return 1
    }
    pid=$(systemctl show "$service" --property=MainPID --value) || {
      printf 'Could not inspect MainPID for absent systemd unit %s before stopping it.\n' "$service" >&2
      return 1
    }
    if [[ ( $state == inactive || $state == failed ) && $pid == 0 ]]; then
      return 0
    fi
    case $state in
      active|activating|deactivating|reloading|refreshing|maintenance) ;;
      *)
        printf 'Absent systemd unit %s is not proven quiescent (ActiveState=%s, MainPID=%s).\n' \
          "$service" "${state:-empty}" "${pid:-unknown}" >&2
        return 1
        ;;
    esac
  fi
  case $load_state in
    loaded|stub|generated|transient|merged|dependency|not-found) ;;
    masked)
      state=$(systemctl show "$service" --property=ActiveState --value) || return 1
      pid=$(systemctl show "$service" --property=MainPID --value) || return 1
      if [[ ( $state == inactive || $state == failed ) && $pid == 0 ]]; then
        return 0
      fi
      printf 'Masked service %s is not quiescent (ActiveState=%s, MainPID=%s).\n' "$service" "${state:-empty}" "${pid:-unknown}" >&2
      return 1
      ;;
    *)
      printf 'Unexpected systemd LoadState for %s before stop: %s\n' "$service" "${load_state:-empty}" >&2
      return 1
      ;;
  esac
  systemctl stop "$service" || {
    printf 'Could not stop %s before the installer database snapshot.\n' "$service" >&2
    return 1
  }
  for ((attempt = 0; attempt < attempts; attempt++)); do
    state=$(systemctl show "$service" --property=ActiveState --value) || {
      printf 'Could not recheck %s after stop was requested.\n' "$service" >&2
      return 1
    }
    pid=$(systemctl show "$service" --property=MainPID --value) || {
      printf 'Could not verify the MainPID for %s after stop was requested.\n' "$service" >&2
      return 1
    }
    if [[ ( $state == inactive || $state == failed ) && $pid == 0 ]]; then
      return 0
    fi
    sleep 0.25
  done
  printf 'Timed out waiting for %s to stop (ActiveState=%s, MainPID=%s).\n' \
    "$service" "${state:-empty}" "${pid:-unknown}" >&2
  return 1
}

install_stop_services_quiescent() {
  local service
  for service in "$@"; do
    install_stop_service_quiescent "$service" || return 1
  done
}

install_restore_service_state() {
  local service=$1 active_now enabled_now wanted_active wanted_enabled
  active_now=$(systemctl is-active "$service" 2>/dev/null || true)
  enabled_now=$(systemctl is-enabled "$service" 2>/dev/null || true)
  wanted_active=${INSTALL_HOST_SERVICE_WAS_ACTIVE[$service]:-0}
  wanted_enabled=${INSTALL_HOST_SERVICE_WAS_ENABLED[$service]:-0}

  if (( wanted_enabled )); then
    if [[ $enabled_now != enabled && $enabled_now != enabled-runtime ]]; then
      systemctl enable "$service" || return
    fi
  elif [[ $enabled_now == enabled || $enabled_now == enabled-runtime ]]; then
    systemctl disable "$service" || return
  fi

  if (( wanted_active )); then
    [[ $active_now == active ]] || systemctl start "$service" || return
  elif [[ $active_now == active ]]; then
    systemctl stop "$service" || return
  fi
}
