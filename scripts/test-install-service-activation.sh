#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-service-activation.sh
. "$repo_root/deploy/lib/install-service-activation.sh"

calls=()
path_access=1
start_status=0
panel_active_status=0
worker_active_status=0
ready_status=0

runuser() {
  [[ $path_access == 1 ]]
}

systemctl() {
  calls+=("$*")
  case " $* " in
    *' enable stepanel.service stepanel-worker.service '*) return 0 ;;
    *' start --no-block stepanel.service stepanel-worker.service '*) return "$start_status" ;;
    *' is-active --quiet stepanel.service '*) return "$panel_active_status" ;;
    *' is-active --quiet stepanel-worker.service '*) return "$worker_active_status" ;;
    *) echo "unexpected systemctl call: $*" >&2; return 99 ;;
  esac
}

curl() { return "$ready_status"; }
sleep() { :; }

assert() {
  "$@" || { echo "assertion failed: $*" >&2; exit 1; }
}

path_access=0
if install_service_activation_start stepanel /opt/stepanel /opt/stepanel/stepanel 2>/dev/null; then
  echo 'inaccessible service directory was accepted' >&2
  exit 1
fi
for call in "${calls[@]}"; do
  case $call in
    'enable stepanel.service'*|'start --no-block stepanel.service'*)
      echo 'systemd activation was queued for an inaccessible service directory' >&2
      exit 1
      ;;
  esac
done
calls=()

path_access=1
install_service_activation_start stepanel /opt/stepanel /opt/stepanel/stepanel
assert test "${calls[0]}" = 'enable stepanel.service stepanel-worker.service'
assert test "${calls[1]}" = 'start --no-block stepanel.service stepanel-worker.service'

start_status=1
if install_service_activation_start stepanel /opt/stepanel /opt/stepanel/stepanel 2>/dev/null; then
  echo 'failed systemd start request was accepted' >&2
  exit 1
fi
start_status=0

panel_active_status=1
ready_status=0
if install_service_activation_wait_ready 1 2>/dev/null; then
  echo 'inactive service was reported ready' >&2
  exit 1
fi
panel_active_status=0
worker_active_status=1
if install_service_activation_wait_ready 1 2>/dev/null; then
  echo 'inactive worker was reported ready' >&2
  exit 1
fi
worker_active_status=0
ready_status=1
if install_service_activation_wait_ready 1 2>/dev/null; then
  echo 'failed readiness endpoint was reported ready' >&2
  exit 1
fi
ready_status=0
assert install_service_activation_wait_ready 1

echo 'PASS: service activation rejects inaccessible paths and failed starts, queues starts without blocking, and requires active panel and worker readiness'
