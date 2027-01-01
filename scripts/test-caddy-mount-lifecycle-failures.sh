#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
sed -n -e '/^start_managed_mount() {/,/^}/p' \
  -e '/^host_mount_target() {/,/^}/p' \
  -e '/^prepare_managed_mount_policy() {/,/^}/p' \
  -e '/^activate_managed_mount_policy() {/,/^}/p' \
  -e '/^ensure_managed_mount_policy() {/,/^}/p' \
  -e '/^stop_managed_mount() {/,/^}/p' \
  "$repo_root/deploy/integrations/stepanel-caddy-vhostctl" > "$work/start.sh"
[[ -s $work/start.sh ]] || { echo 'could not extract Caddy mount activation' >&2; exit 1; }
# shellcheck disable=SC1091
. "$work/start.sh"

failure=
flags_active=0
host_mount_visible=1
host_mount_inspection_fails=0
mount_active=0
calls=()

mount_unit() { printf 'stepanel-test.mount\n'; }
mount_flags_unit() { printf 'stepanel-test-nosymfollow.service\n'; }
policy_current=0
managed_mount_policy_current() { (( policy_current )); }
write_mount_unit() { calls+=(write-mount); [[ $failure != write-mount ]]; }
write_mount_flags_unit() { calls+=(write-policy); [[ $failure != write-policy ]]; }
reload_mount_units() { calls+=(daemon-reload); [[ $failure != daemon-reload ]]; }
require_caddy_unit() { calls+=(require-caddy-policy); [[ $failure != require-caddy-policy ]]; }
unrequire_caddy_unit() { calls+=(unrequire-caddy-policy); [[ $failure != unrequire-caddy-policy ]]; }
host_findmnt() {
  [[ $1 == -no && $2 == TARGET && $3 == -T ]] || return 97
  (( host_mount_inspection_fails == 0 )) || { echo 'injected findmnt failure' >&2; return 1; }
  if (( host_mount_visible )); then printf '/view\n'; else printf '/\n'; fi
}
systemctl() {
  calls+=("$*")
  case $* in
    '--no-reload enable stepanel-test.mount') [[ $failure != enable-mount ]] ;;
    '--no-reload enable stepanel-test-nosymfollow.service') [[ $failure != enable-policy ]] ;;
    'start stepanel-test.mount') [[ $failure != start-mount ]] ;;
    'stop stepanel-test.mount') calls+=(stop-mount); mount_active=0 ;;
    'stop stepanel-test-nosymfollow.service') calls+=(stop-policy); flags_active=0 ;;
    'is-active --quiet stepanel-test.mount') (( mount_active )) ;;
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
    enable-mount) expected_last='--no-reload enable stepanel-test.mount' ;;
    enable-policy) expected_last='--no-reload enable stepanel-test-nosymfollow.service' ;;
    require-caddy-policy) expected_last=require-caddy-policy ;;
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
  require-caddy-policy start-mount reload-policy; do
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
flags_active=0
mount_active=0
host_mount_inspection_fails=1
calls=()
if stop_managed_mount /view; then
  echo 'mount inspection failure was treated as proof that the view was unmounted' >&2
  exit 1
fi
[[ " ${calls[*]} " != *' stop stepanel-test.mount '* ]] || {
  echo "mount stop continued after topology inspection failed: ${calls[*]}" >&2
  exit 1
}
host_mount_inspection_fails=0

failure=
flags_active=1
calls=()
start_managed_mount /view /home/site
require_index=-1
mount_start_index=-1
for index in "${!calls[@]}"; do
  case ${calls[$index]} in
    require-caddy-policy) require_index=$index ;;
    'start stepanel-test.mount') mount_start_index=$index ;;
  esac
done
[[ $require_index -ge 0 && $mount_start_index -gt $require_index &&
   " ${calls[*]} " == *' reload stepanel-test-nosymfollow.service '* ]] || {
  echo 'successful mount activation exposed the view before requiring its policy' >&2
  exit 1
}

# Existing mounts from older installs need the same required policy migration
# even when their host source identity is already correct.
failure=
flags_active=1
calls=()
ensure_managed_mount_policy /existing-view
require_index=-1
reload_policy_index=-1
for index in "${!calls[@]}"; do
  case ${calls[$index]} in
    require-caddy-policy) require_index=$index ;;
    'reload stepanel-test-nosymfollow.service') reload_policy_index=$index ;;
  esac
done
[[ $require_index -ge 0 && $reload_policy_index -gt $require_index ]] || {
  echo "existing Caddy view policy was not required before reapplication: ${calls[*]}" >&2
  exit 1
}

# A route change for a site whose policy is already in force only reapplies it.
policy_current=1
calls=()
ensure_managed_mount_policy /existing-view
[[ " ${calls[*]} " != *daemon-reload* && " ${calls[*]} " != *write-policy* &&
   " ${calls[*]} " == *' reload stepanel-test-nosymfollow.service '* ]] || {
  echo "an unchanged Caddy view policy was published again: ${calls[*]}" >&2
  exit 1
}
policy_current=0

# Nothing of the old layout is mounted: nothing to stop, nothing to reload.
flags_active=0
mount_active=0
host_mount_visible=0
calls=()
stop_managed_mount /view
[[ " ${calls[*]} " != *daemon-reload* && " ${calls[*]} " == *' unrequire-caddy-policy '* ]] || {
  echo "systemd was reloaded for a mount that does not exist: ${calls[*]}" >&2
  exit 1
}

# Publishing a new view reloads systemd once, before anything is started.
flags_active=0
host_mount_visible=1
calls=()
start_managed_mount /view /home/site
reloads=0
for call in "${calls[@]}"; do [[ $call != daemon-reload ]] || reloads=$((reloads + 1)); done
[[ $reloads == 1 && " ${calls[*]} " == *' daemon-reload start stepanel-test.mount '* ]] || {
  echo "a new view did not reload systemd exactly once before its start: ${calls[*]}" >&2
  exit 1
}

failure=
flags_active=1
mount_active=1
host_mount_visible=0
calls=()
stop_managed_mount /view
unrequire_index=-1
stop_policy_index=-1
stop_mount_index=-1
for index in "${!calls[@]}"; do
  case ${calls[$index]} in
    unrequire-caddy-policy) unrequire_index=$index ;;
    stop\ stepanel-test-nosymfollow.service) stop_policy_index=$index ;;
    stop-policy) stop_policy_index=$index ;;
    stop\ stepanel-test.mount) stop_mount_index=$index ;;
    stop-mount) stop_mount_index=$index ;;
  esac
done
[[ $unrequire_index -ge 0 && $stop_policy_index -gt $unrequire_index &&
   $stop_mount_index -gt $stop_policy_index ]] || {
  echo "mount replacement stopped Caddy policy before removing its requirement: ${calls[*]}" >&2
  exit 1
}

failure=unrequire-caddy-policy
flags_active=1
mount_active=1
calls=()
if stop_managed_mount /view; then
  echo 'failed Caddy dependency removal was ignored before stopping the view policy' >&2
  exit 1
fi
[[ " ${calls[*]} " == *' unrequire-caddy-policy '* &&
   " ${calls[*]} " != *' stop-policy '* ]] || {
  echo "view policy stop proceeded while Caddy still required it: ${calls[*]}" >&2
  exit 1
}

echo 'PASS: Caddy mount publication, systemd enable/start/reload, mount visibility, and inspection failures remain failures'
