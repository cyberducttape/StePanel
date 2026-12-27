#!/usr/bin/env bash
set -Eeuo pipefail

service=${1:-}
[[ $service == apache2 || $service == httpd ]] || {
  echo 'usage: apache-restart-policy-smoke.sh apache2|httpd' >&2
  exit 64
}
unit="$service.service"
policy="/etc/systemd/system/$unit.d/stepanel-restart.conf"
[[ -f $policy && ! -L $policy ]] || {
  echo "managed Apache restart drop-in is missing or unsafe: $policy" >&2
  exit 1
}
grep -Fxq 'Restart=on-success' "$policy" || {
  echo "managed Apache restart drop-in does not restart clean exits: $policy" >&2
  exit 1
}
grep -Fxq 'RestartSec=1s' "$policy" || {
  echo "managed Apache restart drop-in has an unexpected restart delay: $policy" >&2
  exit 1
}
[[ $(systemctl show "$unit" --property=Restart --value) == on-success ]] || {
  echo "systemd did not load the clean-exit recovery policy for $unit" >&2
  exit 1
}

probe="stepanel-restart-policy-smoke-$$"
probe_marker="/run/$probe.started"
cleanup() {
  systemctl stop "$probe.service" >/dev/null 2>&1 || true
  systemctl reset-failed "$probe.service" >/dev/null 2>&1 || true
  rm -f -- "$probe_marker"
}
trap cleanup EXIT
rm -f -- "$probe_marker"
systemd-run --quiet --unit="$probe" \
  --property=Type=simple \
  --property=Restart=on-success \
  --property=RestartSec=1s \
  /bin/sh -c 'marker=$1; if [ ! -e "$marker" ]; then : >"$marker"; exit 0; fi; exec sleep 60' \
  stepanel-restart-policy-smoke "$probe_marker"

restarts=0
state=
for _ in {1..60}; do
  restarts=$(systemctl show "$probe.service" --property=NRestarts --value)
  [[ $restarts =~ ^[0-9]+$ ]] || {
    echo "systemd returned an invalid restart count for $probe.service: $restarts" >&2
    exit 1
  }
  state=$(systemctl show "$probe.service" --property=ActiveState --value)
  (( restarts >= 1 )) && [[ $state == active ]] && break
  sleep 0.1
done
(( restarts >= 1 )) || {
  echo "systemd did not restart $probe.service after its clean exit" >&2
  exit 1
}
[[ $state == active ]] || {
  echo "$probe.service did not remain active after its clean-exit restart (state: $state)" >&2
  exit 1
}

systemctl stop "$probe.service"
sleep 1.2
[[ $(systemctl show "$probe.service" --property=ActiveState --value) == inactive ]] || {
  echo "systemctl stop did not keep $probe.service stopped" >&2
  exit 1
}
stopped_restarts=$(systemctl show "$probe.service" --property=NRestarts --value)
[[ $stopped_restarts == "$restarts" ]] || {
  echo "$probe.service restarted after an intentional systemctl stop" >&2
  exit 1
}

echo "Apache clean-exit recovery policy passed for $unit; intentional systemctl stop remains effective"
