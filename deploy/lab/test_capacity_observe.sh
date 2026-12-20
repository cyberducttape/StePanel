#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'python3 -c "import shutil,sys; shutil.rmtree(sys.argv[1])" "$work"' EXIT
mkdir -p "$work/bin" "$work/diagnostics"
cat > "$work/bin/long-monitor" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$$" >> "$CAPACITY_TEST_MONITOR_PIDS"
printf '%s started\n' "$(basename "$0")"
while :; do sleep 1; done
EOF
chmod 0755 "$work/bin/long-monitor"
for tool in iostat vmstat pidstat ss systemd-cgtop; do
  ln -s long-monitor "$work/bin/$tool"
done

set +e
CAPACITY_DIAGNOSTICS_DIR="$work/diagnostics" \
CAPACITY_TEST_MONITOR_PIDS="$work/monitor-pids" \
PATH="$work/bin:$PATH" \
  bash "$root/deploy/lab/capacity-observe.sh" -- bash -c 'printf "diagnostics-dir=%s\\n" "$CAPACITY_DIAGNOSTICS_DIR"; sleep 2; echo profile-output; exit 7' \
  > "$work/wrapper-output" 2>&1
status=$?
set -e
[[ $status == 7 ]] || { cat "$work/wrapper-output" >&2; echo "profile status changed to $status" >&2; exit 1; }
grep -Fq profile-output "$work/diagnostics/profile.log"
grep -Fq profile-output "$work/wrapper-output"
grep -Fxq "diagnostics-dir=$work/diagnostics" "$work/diagnostics/profile.log"
for monitor in iostat vmstat pidstat sockets systemd-cgtop pressure; do
  grep -q 'started\|pressure\|No such file' "$work/diagnostics/$monitor.log" || {
    echo "capacity monitor $monitor did not produce evidence" >&2
    exit 1
  }
done
while read -r pid; do
  if kill -0 "$pid" 2>/dev/null; then
    echo "capacity monitor process $pid survived cleanup" >&2
    exit 1
  fi
done < "$work/monitor-pids"
echo 'capacity diagnostic monitor lifecycle passed'
