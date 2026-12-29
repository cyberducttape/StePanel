#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-service-state.sh
. "$repo_root/deploy/lib/install-service-state.sh"

declare -A states=() pids=() loads=()
calls=()
fail_stop=0
fail_show=0
stop_calls=0
keep_activating=0

systemctl() {
  local action=$1 unit=$2 property
  calls+=("$*")
  case $action in
    show)
      (( fail_show == 0 )) || return 1
      property=${3#--property=}
      case $property in
        LoadState)
          if [[ -n ${loads[$unit]:-} ]]; then
            printf '%s\n' "${loads[$unit]}"
          elif [[ -n ${states[$unit]:-} ]]; then
            printf 'loaded\n'
          else
            printf 'not-found\n'
          fi
          ;;
        ActiveState) printf '%s\n' "${states[$unit]:-inactive}" ;;
        MainPID) printf '%s\n' "${pids[$unit]:-0}" ;;
        *) return 2 ;;
      esac
      [[ $property == LoadState || $property == ActiveState || $property == MainPID || -n ${states[$unit]:-} ]] || return 1
      ;;
    stop)
      stop_calls=$((stop_calls + 1))
      (( fail_stop == 0 )) || return 1
      if (( keep_activating == 0 )); then
        states[$unit]=inactive
        pids[$unit]=0
      fi
      ;;
    *) echo "unexpected systemctl call: $*" >&2; return 99 ;;
  esac
}

sleep() { :; }

assert() {
  "$@" || { echo "assertion failed: $*" >&2; exit 1; }
}

if install_service_is_active_or_starting missing; then
  echo 'not-found systemd unit was classified as active' >&2
  exit 1
else
  assert test "$?" -eq 1
fi
stop_calls_before=$stop_calls
install_stop_service_quiescent missing || { echo 'confirmed absent unit blocked a clean installation' >&2; exit 1; }
assert test "$stop_calls" -eq "$stop_calls_before"

# A deleted unit file can still have a live systemd runtime object. Do not
# confuse LoadState=not-found with proof that the database writer is stopped.
loads[orphan]=not-found
states[orphan]=active
pids[orphan]=407
assert install_service_is_active_or_starting orphan
stop_calls_before=$stop_calls
install_stop_service_quiescent orphan 2
assert test "$stop_calls" -eq "$((stop_calls_before + 1))"
assert test "${states[orphan]}" = inactive
assert test "${pids[orphan]}" = 0
loads[orphan]=not-found
states[orphan]=active
pids[orphan]=409
fail_stop=1
if install_stop_service_quiescent orphan 2 >/dev/null 2>&1; then
  echo 'live not-found service that refused stop was accepted as quiescent' >&2
  exit 1
fi
fail_stop=0
states[orphan]=inactive
pids[orphan]=0
if install_service_is_active_or_starting orphan; then
  echo 'inactive not-found service was classified as active' >&2
  exit 1
else
  assert test "$?" -eq 1
fi
unset 'loads[orphan]' 'states[orphan]' 'pids[orphan]'

states[panel]=active
assert install_service_is_active_or_starting panel
states[panel]=activating
assert install_service_is_active_or_starting panel
states[panel]=reloading
assert install_service_is_active_or_starting panel
states[panel]=inactive
if install_service_is_active_or_starting panel; then
  echo 'inactive service was classified as active' >&2
  exit 1
else
  assert test "$?" -eq 1
fi
states[panel]=failed
if install_service_is_active_or_starting panel; then
  echo 'failed service was classified as active' >&2
  exit 1
else
  assert test "$?" -eq 1
fi
states[panel]=unknown
if install_service_is_active_or_starting panel 2>/dev/null; then
  echo 'unknown service state was accepted' >&2
  exit 1
else
  assert test "$?" -eq 2
fi

fail_show=1
if install_service_is_active_or_starting panel >/dev/null 2>&1; then
  echo 'systemd inspection outage was accepted as a known unit state' >&2
  exit 1
else
  assert test "$?" -eq 2
fi
stop_calls_before=$stop_calls
if install_stop_service_quiescent panel 2 >/dev/null 2>&1; then
  echo 'systemd inspection outage was accepted before stopping services' >&2
  exit 1
fi
assert test "$stop_calls" -eq "$stop_calls_before"
fail_show=0

states[panel]=activating
pids[panel]=325
install_stop_service_quiescent panel 2
assert test "${states[panel]}" = inactive
assert test "${pids[panel]}" = 0

states[panel]=active
pids[panel]=329
fail_stop=1
if install_stop_service_quiescent panel 2 2>/dev/null; then
  echo 'failed systemctl stop was accepted' >&2
  exit 1
fi
fail_stop=0

states[panel]=activating
pids[panel]=331
keep_activating=1
if install_stop_service_quiescent panel 2 2>/dev/null; then
  echo 'service that remained in auto-restart was accepted as quiescent' >&2
  exit 1
fi
keep_activating=0

states[panel]=active
pids[panel]=337
states[worker]=activating
pids[worker]=341
states[broker]=inactive
pids[broker]=0
install_stop_services_quiescent panel worker broker
assert test "${states[panel]}" = inactive
assert test "${states[worker]}" = inactive
assert test "${states[broker]}" = inactive

install_source=$(<"$repo_root/install.sh")
quiesce_line=$(grep -nF 'install_stop_services_quiescent stepanel.service stepanel-worker.service stepanel-root-broker.service' \
  "$repo_root/install.sh" | head -n 1 | cut -d: -f1)
snapshot_line=$(grep -nF 'control_plane_txn_begin "$DATA_DIR/stepanel-control.db" "$INSTALL_TXN"' \
  "$repo_root/install.sh" | head -n 1 | cut -d: -f1)
[[ -n $quiesce_line && -n $snapshot_line && $quiesce_line -lt $snapshot_line ]] || {
  echo 'installer must verify all StePanel services stopped before snapshotting SQLite' >&2
  exit 1
}
for service in stepanel.service stepanel-worker.service stepanel-root-broker.service; do
  [[ $install_source == *"install_service_is_active_or_starting $service"* ]] || {
    echo "installer does not capture transitional state for $service" >&2
    exit 1
  }
done

echo 'PASS: activating services count as live, stop failures propagate, and database snapshots require inactive zero-PID services'
