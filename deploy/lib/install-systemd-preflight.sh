#!/usr/bin/env bash

# A native installation manages system services and cannot run in a container
# or chroot without a live systemd manager. Keep this check read-only so it can
# run before package installation or service changes.
install_preflight_systemd() {
  local runtime_dir=${1:-/run/systemd/system} systemctl_cmd=${2:-systemctl}
  if ! command -v "$systemctl_cmd" >/dev/null 2>&1; then
    printf '%s' 'systemctl is missing. Native StePanel installation requires systemd; use `bash scripts/evaluate-local.sh` for a local UI-only demo.'
    return 1
  fi
  if [[ ! -d $runtime_dir ]]; then
    printf '%s' 'No running systemd manager was detected. Install on a systemd host; use `bash scripts/evaluate-local.sh` for a local UI-only demo.'
    return 1
  fi
  printf '%s' 'systemd manager detected'
}

install_preflight_mount_namespace() {
  local systemd_run=${1:-systemd-run} unshare_bin=${2:-unshare}
  local unit="stepanel-mount-namespace-check-$$-${RANDOM}"
  command -v "$unshare_bin" >/dev/null 2>&1 || {
    printf '%s' 'Account provisioning requires unshare from util-linux; install util-linux.'
    return 1
  }
  command -v "$systemd_run" >/dev/null 2>&1 || {
    printf '%s' 'Account provisioning requires systemd-run to verify the broker namespace policy; install or repair systemd.'
    return 1
  }
  # Account deletion runs inside the root broker's RestrictNamespaces=mnt
  # sandbox. Testing only in the installer's namespace can succeed in an
  # LXC/VPS environment where the broker's systemd unit is denied mount
  # namespace creation, so probe with the same policy before completing setup.
  "$systemd_run" --quiet --wait --collect --unit="$unit" \
    --property=RestrictNamespaces=mnt \
    "$unshare_bin" --mount --propagation private -- true >/dev/null 2>&1 || {
    printf '%s' 'Account provisioning requires private mount namespaces inside systemd RestrictNamespaces=mnt. This host or container denies the broker namespace operation; ask the VPS provider to enable mount namespaces and CAP_SYS_ADMIN, or use a compatible VM. No customer accounts should be created on this host.'
    return 1
  }
  printf '%s' 'private mount namespace creation supported inside the broker systemd policy'
}
