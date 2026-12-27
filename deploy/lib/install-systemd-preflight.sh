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

# Keep the Apache unit alive if its main process exits successfully after a
# graceful reload. systemd does not restart a service stopped with
# `systemctl stop`, so an operator can still intentionally take it offline.
# Return "changed" or "unchanged" on stdout so callers can reload the manager
# only when this managed drop-in actually changed.
install_apache_restart_policy() {
  local systemd_root=${1:-/etc/systemd/system} service=${2:-} action=${3:-ensure}
  local owner_id=${4:-0} group_id=${5:-0}
  local dir target tmp owner mode policy
  [[ $service == apache2 || $service == httpd ]] || {
    echo 'Apache restart policy requires apache2 or httpd' >&2
    return 64
  }
  [[ $action == ensure || $action == remove ]] || {
    echo 'Apache restart policy action must be ensure or remove' >&2
    return 64
  }

  dir="$systemd_root/$service.service.d"
  target="$dir/stepanel-restart.conf"
  policy=$'# Managed by StePanel: recover from a clean Apache exit after reload.\n[Service]\nRestart=on-success\nRestartSec=1s'

  if [[ -L $dir || ( -e $dir && ! -d $dir ) ]]; then
    echo "Refusing an unsafe Apache systemd drop-in directory: $dir" >&2
    return 1
  fi
  if [[ -d $dir ]]; then
    owner=$(stat -c '%u' -- "$dir") || return 1
    mode=$(stat -c '%a' -- "$dir") || return 1
    [[ $(( 8#$mode & 022 )) == 0 && $owner == "$owner_id" ]] || {
      echo "Refusing an unsafe Apache systemd drop-in directory: $dir" >&2
      return 1
    }
    if [[ $systemd_root == /etc/systemd/system && $owner != 0 ]]; then
      echo "Refusing a non-root-owned Apache systemd drop-in directory: $dir" >&2
      return 1
    fi
  fi

  if [[ -L $target || ( -e $target && ! -f $target ) ]]; then
    echo "Refusing an unsafe Apache restart drop-in: $target" >&2
    return 1
  fi
  if [[ -e $target ]]; then
    owner=$(stat -c '%u' -- "$target") || return 1
    mode=$(stat -c '%a' -- "$target") || return 1
    [[ $(( 8#$mode & 022 )) == 0 ]] || {
      echo "Refusing a writable Apache restart drop-in: $target" >&2
      return 1
    }
    if [[ $owner != "$owner_id" || ( $systemd_root == /etc/systemd/system && $owner != 0 ) ]]; then
      echo "Refusing a non-root-owned Apache restart drop-in: $target" >&2
      return 1
    fi
    [[ $(<"$target") == "$policy" ]] || {
      echo "Refusing to replace an unexpected Apache restart drop-in: $target" >&2
      return 1
    }
  fi

  if [[ $action == remove ]]; then
    if [[ ! -e $target ]]; then
      printf '%s' unchanged
      return 0
    fi
    rm -f -- "$target" || return 1
    printf '%s' changed
    return 0
  fi

  if [[ -f $target ]]; then
    printf '%s' unchanged
    return 0
  fi
  if [[ ! -d $dir ]]; then
    install -d -m 0755 -o "$owner_id" -g "$group_id" -- "$dir" || return 1
  fi
  tmp=$(mktemp "$dir/.stepanel-restart.XXXXXX") || return 1
  if ! printf '%s\n' "$policy" > "$tmp" || ! chmod 0644 -- "$tmp" || \
     ! chown "$owner_id:$group_id" -- "$tmp" || ! mv -fT -- "$tmp" "$target"; then
    rm -f -- "$tmp"
    return 1
  fi
  printf '%s' changed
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
