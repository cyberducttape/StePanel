#!/usr/bin/env bash
# Run a capacity profile alongside host-level diagnostics. All data is written
# under a disposable lab host's /var/log/stepanel-cert directory.
set -Eeuo pipefail

[[ $# -ge 2 && $1 == -- ]] || {
  echo 'usage: capacity-observe.sh -- COMMAND [ARG...]' >&2
  exit 64
}
shift

out=${CAPACITY_DIAGNOSTICS_DIR:-/var/log/stepanel-cert/capacity-diagnostics}
mkdir -p -- "$out"
chmod 0700 "$out"
export CAPACITY_DIAGNOSTICS_DIR=$out
pids=()

start_monitor() {
  local name=$1
  shift
  if ! command -v "$1" >/dev/null 2>&1; then
    printf 'missing diagnostic command: %s\n' "$1" > "$out/$name.log"
    return 0
  fi
  setsid "$@" > "$out/$name.log" 2>&1 &
  pids+=("$!")
}

snapshot_monitor() {
  local name=$1 interval=$2 command=$3
  setsid bash -c '
    while :; do
      printf "\\n===== %s =====\\n" "$(date -u +%FT%TZ)"
      bash -c "$1" || true
      sleep "$2"
    done
  ' bash "$command" "$interval" > "$out/$name.log" 2>&1 &
  pids+=("$!")
}

finish_monitors() {
  local pid
  for pid in "${pids[@]}"; do
    kill -- "-$pid" 2>/dev/null || kill "$pid" 2>/dev/null || true
  done
  for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null || true; done
}
trap finish_monitors EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

start_monitor iostat iostat -xz 1
start_monitor vmstat vmstat -w 1
start_monitor pidstat pidstat -dur 1
snapshot_monitor sockets 5 'ss -xlpn'
snapshot_monitor systemd-cgtop 5 'systemd-cgtop --batch --iterations=1 --depth=4'
snapshot_monitor pressure 2 'for f in /proc/pressure/cpu /proc/pressure/memory /proc/pressure/io; do echo "--- $f"; cat "$f"; done'

if "$@" > "$out/profile.log" 2>&1; then
  status=0
else
  status=$?
fi
cat "$out/profile.log"
exit "$status"
