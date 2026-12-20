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
  local timeout_bin=${3:-timeout} output rc
  local unit="stepanel-mount-namespace-check-$$-${RANDOM}"
  command -v "$unshare_bin" >/dev/null 2>&1 || {
    printf '%s' 'Account provisioning requires unshare from util-linux; install util-linux.'
    return 1
  }
  command -v "$systemd_run" >/dev/null 2>&1 || {
    printf '%s' 'Account provisioning requires systemd-run to verify the broker namespace policy; install or repair systemd.'
    return 1
  }
  command -v "$timeout_bin" >/dev/null 2>&1 || {
    printf '%s' 'Account provisioning preflight requires timeout from coreutils; install coreutils.'
    return 1
  }
  # This is an early, non-destructive gate. The authoritative check runs as
  # ExecStartPre in the installed broker unit and exercises bind/unmount under
  # its complete loaded sandbox before the broker socket is exposed.
  if output=$("$timeout_bin" --foreground --kill-after=5s 30s \
    "$systemd_run" --wait --collect --unit="$unit" \
      --property=RestrictNamespaces=mnt \
      "$unshare_bin" --mount --propagation private -- true 2>&1); then
    printf '%s' 'private mount namespace creation passed the early systemd policy check; the broker self-test will verify its full sandbox before accepting operations'
    return 0
  else
    rc=$?
  fi
  printf 'Private mount namespace preflight failed (exit %s).\n' "$rc" >&2
  [[ -z $output ]] || printf '%s\n' "$output" >&2
  if (( rc == 124 || rc == 137 )); then
    printf '%s\n' 'The namespace preflight timed out after 30 seconds; inspect systemd and D-Bus before retrying.' >&2
  elif grep -Eq '(^|[[:space:]])unshare:.*(Operation not permitted|Permission denied)' <<<"$output"; then
    printf '%s\n' 'The host denied private mount namespace creation. Ask the VPS provider to enable mount namespaces and CAP_SYS_ADMIN, or use a compatible VM.' >&2
  else
    printf 'Inspect transient unit %s.service with: journalctl -u %s.service --no-pager\n' "$unit" "$unit" >&2
    printf '%s\n' 'This may be a systemd, D-Bus, unit-policy, or execution failure; the diagnostic above is required before classifying it.' >&2
  fi
  printf '%s' 'Account provisioning requires a successful private mount namespace check under systemd RestrictNamespaces=mnt. No customer accounts should be created on this host.'
  return 1
}
