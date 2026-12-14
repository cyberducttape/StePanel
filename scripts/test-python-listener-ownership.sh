#!/usr/bin/env bash
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
awk '/^python_listener_owned\(\) \{/,/^\}/' "$root/deploy/integrations/stepanel-appctl" > "$work/functions"
. "$work/functions"
current_group=$(awk -F: 'NR==1 {print $3}' /proc/self/cgroup)
# A normal test runner may use the root cgroup; emulate a named unit by
# rewriting only the proc-cgroup read. The socket PID and group must match.
ss() { printf 'LISTEN 0 128 127.0.0.1:8000 *:* users:(("gunicorn",pid=%s,fd=5))\n' "$$"; }
systemctl() { printf '/system.slice/test-python.service\n'; }
awk() {
  if [[ ${*: -1} == /proc/$$/cgroup ]]; then
    printf '0::/system.slice/test-python.service\n' | command awk "${@:1:$#-1}"
  else command awk "$@"; fi
}
python_listener_owned test-python.service 8000
systemctl() { printf '/system.slice/another.service\n'; }
if python_listener_owned test-python.service 8000; then echo 'foreign listener accepted' >&2; exit 1; fi
ss() { printf 'LISTEN 0 128 127.0.0.1:8000 *:*\n'; }
if python_listener_owned test-python.service 8000; then echo 'unattributed listener accepted' >&2; exit 1; fi
echo 'Python listener ownership tests passed'
