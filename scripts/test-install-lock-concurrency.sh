#!/usr/bin/env bash
set -Eeuo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
holder_pid=
cleanup() {
  if [[ -n $holder_pid ]]; then
    kill "$holder_pid" 2>/dev/null || true
    wait "$holder_pid" 2>/dev/null || true
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT

# Model two independent checkouts invoking the same host lock helper. The
# second process must fail while the first is preparing an installation.
for checkout in a b; do
  mkdir -p "$tmp/checkout-$checkout/deploy/lib"
  cp "$repo/deploy/lib/install-lock.sh" "$tmp/checkout-$checkout/deploy/lib/install-lock.sh"
done
cat > "$tmp/hold-lock.sh" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
. "$1/deploy/lib/install-lock.sh"
install_acquire_host_lock "$2" "$3" "$4"
: > "$5"
sleep 3
SH
cat > "$tmp/try-lock.sh" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
. "$1/deploy/lib/install-lock.sh"
install_acquire_host_lock "$2" "$3" "$4"
SH
chmod 0700 "$tmp/hold-lock.sh" "$tmp/try-lock.sh"
lock_dir="$tmp/host-lock"
ready="$tmp/holder-ready"
uid=$(id -u)
gid=$(id -g)
bash "$tmp/hold-lock.sh" "$tmp/checkout-a" "$lock_dir" "$uid" "$gid" "$ready" &
holder_pid=$!
for _ in {1..100}; do
  [[ -f $ready ]] && break
  sleep 0.02
done
[[ -f $ready ]] || { echo 'first checkout did not acquire the host lock' >&2; exit 1; }
if bash "$tmp/try-lock.sh" "$tmp/checkout-b" "$lock_dir" "$uid" "$gid" >"$tmp/contender.log" 2>&1; then
  echo 'second checkout entered the host install while the first held the lock' >&2
  kill "$holder_pid" 2>/dev/null || true
  wait "$holder_pid" 2>/dev/null || true
  exit 1
else
  status=$?
  [[ $status == 75 ]] || { cat "$tmp/contender.log" >&2; exit "$status"; }
fi
wait "$holder_pid"
holder_pid=
grep -Fq 'Another StePanel installer is already changing this host' "$tmp/contender.log"

# The installer must acquire this lock before setup, config snapshots, and the
# host inventory/plan. This makes the contention test cover its actual entry
# point rather than only testing flock in isolation.
lock_line=$(grep -n 'install_acquire_host_lock /run/stepanel-installer' "$repo/install.sh" | head -1 | cut -d: -f1)
guided_line=$(grep -Fn 'if (( GUIDED == 1 )); then' "$repo/install.sh" | head -1 | cut -d: -f1)
snapshot_line=$(grep -n 'CONFIG_SNAPSHOT=$(read_settings_snapshot' "$repo/install.sh" | head -1 | cut -d: -f1)
inventory_line=$(grep -n 'install_capture_service_state' "$repo/install.sh" | head -1 | cut -d: -f1)
[[ -n $lock_line && -n $guided_line && -n $snapshot_line && -n $inventory_line && \
  $lock_line -lt $guided_line && $lock_line -lt $snapshot_line && $lock_line -lt $inventory_line ]] || {
  echo 'host lock must precede guided setup, settings loading, and host inventory' >&2
  exit 1
}

echo 'installer early-lock concurrency contract passed'
