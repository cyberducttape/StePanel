#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
sed -n '/^start_managed_mount() {/,/^}/p' \
  "$repo_root/deploy/integrations/stepanel-caddy-vhostctl" > "$work/start.sh"
[[ -s $work/start.sh ]] || { echo 'could not extract Caddy mount activation' >&2; exit 1; }
# shellcheck disable=SC1091
. "$work/start.sh"

failure=
flags_active=0
host_mount_visible=1
calls=()

mount_unit() { printf 'stepanel-test.mount\n'; }
mount_flags_unit() { printf 'stepanel-test-nosymfollow.service\n'; }
write_mount_unit() { calls+=(write-mount); [[ $failure != write-mount ]]; }
write_mount_flags_unit() { calls+=(write-policy); [[ $failure != write-policy ]]; }
reload_mount_units() { calls+=(daemon-reload); [[ $failure != daemon-reload ]]; }
remove_legacy_caddy_required_by() { calls+=(remove-legacy-require); [[ $failure != remove-legacy-require ]]; }
host_findmnt() {
  [[ $1 == -no && $2 == TARGET && $3 == -T ]] || return 97
  (( host_mount_visible )) || return 1
  printf '%s\n' "$4"
}
systemctl() {
  calls+=("$*")
  case $* in
    'enable stepanel-test.mount') [[ $failure != enable-mount ]] ;;
    'enable stepanel-test-nosymfollow.service') [[ $failure != enable-policy ]] ;;
    'start stepanel-test.mount') [[ $failure != start-mount ]] ;;
    'is-active --quiet stepanel-test-nosymfollow.service') (( flags_active )) ;;
    'reload stepanel-test-nosymfollow.service') [[ $failure != reload-policy ]] ;;
    'start stepanel-test-nosymfollow.service') [[ $failure != start-policy ]] ;;
    *) echo "unexpected systemctl call: $*" >&2; return 97 ;;
  esac
}

assert_failed_at() {
  local point=$1 expected_last last
  failure=$point
  calls=()
  if start_managed_mount /view /home/site; then
    echo "mount activation hid failure at $point" >&2
    exit 1
  fi
  case $point in
    write-mount) expected_last=write-mount ;;
    write-policy) expected_last=write-policy ;;
    daemon-reload) expected_last=daemon-reload ;;
    enable-mount) expected_last='enable stepanel-test.mount' ;;
    enable-policy) expected_last='enable stepanel-test-nosymfollow.service' ;;
    remove-legacy-require) expected_last=remove-legacy-require ;;
    start-mount) expected_last='start stepanel-test.mount' ;;
    reload-policy) expected_last='reload stepanel-test-nosymfollow.service' ;;
    *) echo "unknown failure point $point" >&2; exit 1 ;;
  esac
  last=${calls[${#calls[@]}-1]}
  [[ $last == "$expected_last" ]] || {
    echo "mount activation continued after $point failed: ${calls[*]}" >&2
    exit 1
  }
}

for point in write-mount write-policy daemon-reload enable-mount enable-policy \
  remove-legacy-require start-mount reload-policy; do
  flags_active=1
  assert_failed_at "$point"
done

failure=start-policy
flags_active=0
calls=()
if start_managed_mount /view /home/site; then
  echo 'failed policy start was reported as success' >&2
  exit 1
fi
[[ $failure == start-policy && " ${calls[*]} " == *' start stepanel-test-nosymfollow.service '* ]] || {
  echo 'inactive policy unit was not started or its failure was ignored' >&2
  exit 1
}

failure=
flags_active=1
host_mount_visible=0
if start_managed_mount /view /home/site; then
  echo 'missing host mount was reported as success' >&2
  exit 1
fi
host_mount_visible=1

failure=
flags_active=1
calls=()
start_managed_mount /view /home/site
[[ " ${calls[*]} " == *' start stepanel-test.mount '* &&
   " ${calls[*]} " == *' reload stepanel-test-nosymfollow.service '* ]] || {
  echo 'successful mount activation skipped a required lifecycle operation' >&2
  exit 1
}

echo 'PASS: Caddy mount publication, systemd enable/start/reload, and mount visibility failures remain failures'
