#!/usr/bin/env bash
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
awk '/^python_listener_owned\(\) \{/,/^\}/' "$root/deploy/integrations/stepanel-appctl" > "$work/functions"
awk '/^reset_failed_python_unit\(\) \{/,/^\}/' "$root/deploy/integrations/stepanel-appctl" >> "$work/functions"
. "$work/functions"
current_group=$(awk -F: 'NR==1 {print $3}' /proc/self/cgroup)
# A normal test runner may use the root cgroup; emulate a named unit by
# rewriting only the proc-cgroup read. The socket PID and group must match.
ss() { printf 'LISTEN 0 128 127.0.0.1:8000 *:* users:(("gunicorn",pid=%s,fd=5))\n' "$$"; }
test_group=/system.slice/test-python.service
systemctl() { printf '%s\n' "$test_group"; }
awk() {
  if [[ ${*: -1} == /proc/$$/cgroup ]]; then
    printf '0::%s\n' "$test_group" | command awk "${@:1:$#-1}"
  else command awk "$@"; fi
}
python_listener_owned test-python.service 8000
# Account and site names with hyphens produce literal systemd \x2d
# components. awk -v must not decode these into a different cgroup path.
test_group='/stepanel-account-ci\x2dapp.slice/stepanel-account-ci\x2dapp-site-shop.slice/test-python.service'
python_listener_owned test-python.service 8000
systemctl() { printf '/system.slice/another.service\n'; }
if python_listener_owned test-python.service 8000; then echo 'foreign listener accepted' >&2; exit 1; fi
ss() { printf 'LISTEN 0 128 127.0.0.1:8000 *:*\n'; }
if python_listener_owned test-python.service 8000; then echo 'unattributed listener accepted' >&2; exit 1; fi

test_load_state=loaded
systemctl() {
  case $1 in
    show) printf '%s\n' "$test_load_state" ;;
    reset-failed) printf 'reset-failed\n' >>"$work/systemctl.calls" ;;
    *) return 1 ;;
  esac
}
reset_failed_python_unit test-python.service
[[ $(wc -l <"$work/systemctl.calls") == 1 ]] || { echo 'loaded unit was not reset' >&2; exit 1; }
test_load_state=not-found
reset_failed_python_unit test-python.service
[[ $(wc -l <"$work/systemctl.calls") == 1 ]] || { echo 'unloaded unit unexpectedly reset' >&2; exit 1; }
test_load_state=bad-state
if reset_failed_python_unit test-python.service; then
  echo 'invalid unit load state accepted' >&2
  exit 1
fi
systemctl() { return 1; }
if reset_failed_python_unit test-python.service; then
  echo 'load-state inspection failure accepted' >&2
  exit 1
fi

# systemd may unload a stopped, disabled unit after show reports loaded but
# before reset-failed runs. Confirm that this race is harmless only when the
# post-failure inspection sees not-found.
show_calls=0
reset_calls=0
systemctl() {
  case $1 in
    show)
      printf 'show\n' >>"$work/systemctl.calls"
      if [[ $(wc -l <"$work/systemctl.calls") == 1 ]]; then printf 'loaded\n'; else printf 'not-found\n'; fi
      ;;
    reset-failed)
      printf 'reset-failed\n' >>"$work/systemctl.calls"
      printf 'Failed to reset failed state: Unit not loaded.\n' >&2
      return 1
      ;;
    *) return 1 ;;
  esac
}
: >"$work/systemctl.calls"
reset_failed_python_unit test-python.service
[[ $(wc -l <"$work/systemctl.calls") == 3 ]] || {
  echo 'unit unload between state inspection and reset-failed was not recovered' >&2
  exit 1
}

# A reset failure with a still-loaded unit remains a real rollback failure.
systemctl() {
  case $1 in
    show) printf 'show\n' >>"$work/systemctl.calls"; printf 'loaded\n' ;;
    reset-failed) printf 'reset-failed\n' >>"$work/systemctl.calls"; printf 'systemd D-Bus failure\n' >&2; return 1 ;;
    *) return 1 ;;
  esac
}
: >"$work/systemctl.calls"
if reset_failed_python_unit test-python.service; then
  echo 'failed reset with a still-loaded unit was accepted' >&2
  exit 1
fi
[[ $(wc -l <"$work/systemctl.calls") == 3 ]] || { echo 'failed reset did not recheck unit load state' >&2; exit 1; }
echo 'Python listener ownership tests passed'
