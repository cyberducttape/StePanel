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
  command -v unshare >/dev/null 2>&1 || { printf '%s' 'Account provisioning requires unshare; install util-linux.'; return 1; }
  unshare --mount --propagation private -- true 2>/dev/null || {
    printf '%s' 'Account provisioning requires private mount namespaces. This host denies them; ask the VPS provider to enable CAP_SYS_ADMIN/mount namespaces or use a compatible guest.'
    return 1
  }
  printf '%s' 'private mount namespace creation supported'
}
