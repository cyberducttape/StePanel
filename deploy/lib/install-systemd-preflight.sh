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
  local existing_policy legacy_policy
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
  policy=$'# Managed by StePanel: recover from a clean Apache exit after reload.\n[Service]\nExecStartPre=+/usr/local/sbin/stepanel-vhostctl recover-batch\nRestart=on-success\nRestartSec=1s\nLimitNOFILE=65536'
  legacy_policy=$'# Managed by StePanel: recover from a clean Apache exit after reload.\n[Service]\nRestart=on-success\nRestartSec=1s'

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
    existing_policy=$(<"$target")
    [[ $existing_policy == "$policy" || $existing_policy == "$legacy_policy" ]] || {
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

  if [[ -f $target && $(<"$target") == "$policy" ]]; then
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

# Raise one identified Apache process and verify the new resource limit.
install_apache_raise_process_nofile_limit() {
  local service=$1 pid=$2 master_exe=$3 limit=$4 proc_root=$5 prlimit_cmd=$6
  local exe limits soft hard target_hard output
  [[ $pid =~ ^[1-9][0-9]*$ && -d $proc_root/$pid ]] || return 1
  if ! exe=$(readlink -e -- "$proc_root/$pid/exe"); then
    printf 'Could not identify %s process PID %s while applying descriptor limit\n' "$service" "$pid" >&2
    return 1
  fi
  [[ $exe == "$master_exe" ]] || {
    printf 'Refusing to change PID %s: executable %s does not match Apache master %s\n' "$pid" "$exe" "$master_exe" >&2
    return 1
  }
  limits=$(awk '$1 == "Max" && $2 == "open" && $3 == "files" { print $4, $5; found=1; exit } END { if (!found) exit 1 }' \
    "$proc_root/$pid/limits") || {
    printf 'Could not inspect the open-file limit for %s PID %s\n' "$service" "$pid" >&2
    return 1
  }
  read -r soft hard <<< "$limits"
  [[ $soft =~ ^[0-9]+$ && $hard =~ ^[0-9]+$ ]] || {
    printf 'Invalid open-file limit reported for %s PID %s: %s\n' "$service" "$pid" "$limits" >&2
    return 1
  }
  (( soft >= limit && hard >= limit )) && return 0
  target_hard=$hard
  (( target_hard >= limit )) || target_hard=$limit
  if ! output=$("$prlimit_cmd" --pid "$pid" --nofile="$limit:$target_hard" 2>&1); then
    printf 'Could not raise %s PID %s open-file limit to %s: %s\n' "$service" "$pid" "$limit" "$output" >&2
    printf 'Check CAP_SYS_RESOURCE and the loaded systemd unit limit; Apache was not restarted.\n' >&2
    return 1
  fi
  [[ -d $proc_root/$pid ]] || return 0
  limits=$(awk '$1 == "Max" && $2 == "open" && $3 == "files" { print $4, $5; found=1; exit } END { if (!found) exit 1 }' \
    "$proc_root/$pid/limits") || {
    printf 'Could not verify the updated open-file limit for %s PID %s\n' "$service" "$pid" >&2
    return 1
  }
  read -r soft hard <<< "$limits"
  [[ $soft =~ ^[0-9]+$ && $hard =~ ^[0-9]+$ ]] && (( soft >= limit && hard >= limit )) || {
    printf 'The open-file limit for %s PID %s did not reach %s (reported %s)\n' "$service" "$pid" "$limit" "$limits" >&2
    return 1
  }
}

# The managed file may have been published even when a prior daemon-reload
# failed. Compare systemd's loaded value on every installer run so retrying an
# interrupted install can complete the policy transition.
install_apache_ensure_loaded_nofile_limit() {
  local service=${1:-} limit=${2:-65536} systemctl_cmd=${3:-systemctl}
  local loaded restart reload_output
  [[ $service == apache2 || $service == httpd ]] || {
    echo 'Apache descriptor limit requires apache2 or httpd' >&2
    return 64
  }
  [[ $limit =~ ^[0-9]+$ && $limit -ge 65536 ]] || {
    echo 'Apache descriptor limit must be an integer of at least 65536' >&2
    return 64
  }
  if ! loaded=$("$systemctl_cmd" show "$service" --property=LimitNOFILE --value --no-pager 2>&1); then
    printf 'Could not inspect the loaded %s descriptor limit: %s\n' "$service" "$loaded" >&2
    return 1
  fi
  if ! restart=$("$systemctl_cmd" show "$service" --property=Restart --value --no-pager 2>&1); then
    printf 'Could not inspect the loaded %s recovery policy: %s\n' "$service" "$restart" >&2
    return 1
  fi
  if [[ $loaded =~ ^[0-9]+$ ]] && (( loaded >= limit )) && [[ $restart == on-success ]]; then
    printf '%s' unchanged
    return 0
  fi
  if ! reload_output=$("$systemctl_cmd" daemon-reload 2>&1); then
    printf 'Could not reload systemd after installing the %s descriptor policy: %s\n' "$service" "$reload_output" >&2
    return 1
  fi
  if ! loaded=$("$systemctl_cmd" show "$service" --property=LimitNOFILE --value --no-pager 2>&1); then
    printf 'Could not verify the loaded %s descriptor limit after daemon-reload: %s\n' "$service" "$loaded" >&2
    return 1
  fi
  if ! restart=$("$systemctl_cmd" show "$service" --property=Restart --value --no-pager 2>&1); then
    printf 'Could not verify the loaded %s recovery policy after daemon-reload: %s\n' "$service" "$restart" >&2
    return 1
  fi
  [[ $loaded =~ ^[0-9]+$ ]] && (( loaded >= limit )) || {
    printf 'systemd still reports %s LimitNOFILE=%s after daemon-reload; expected at least %s\n' \
      "$service" "${loaded:-missing}" "$limit" >&2
    return 1
  }
  [[ $restart == on-success ]] || {
    printf 'systemd still reports %s Restart=%s after daemon-reload; expected on-success\n' \
      "$service" "${restart:-missing}" >&2
    return 1
  }
  printf '%s' reloaded
}

# Apache's current service process may predate this drop-in (package managers
# often start it before StePanel installs its systemd policy). Raise the
# running master before enumerating direct worker children, then raise each
# existing worker in place. New workers inherit the master's updated limit.
# The unit setting remains the persistent source of truth for future starts.
install_apache_raise_live_nofile_limit() {
  local service=${1:-} limit=${2:-65536}
  local systemctl_cmd=${3:-systemctl} prlimit_cmd=${4:-prlimit}
  local proc_root=${5:-/proc} snapshot state main_pid unit_limit master_exe children pid
  local verify_snapshot verify_state verify_pid
  local -a worker_pids=()
  [[ $service == apache2 || $service == httpd ]] || {
    echo 'Apache descriptor limit requires apache2 or httpd' >&2
    return 64
  }
  [[ $limit =~ ^[0-9]+$ && $limit -ge 65536 ]] || {
    echo 'Apache descriptor limit must be an integer of at least 65536' >&2
    return 64
  }
  if ! snapshot=$("$systemctl_cmd" show "$service" --property=ActiveState --property=MainPID --property=LimitNOFILE --no-pager 2>&1); then
    printf 'Could not inspect %s before applying its descriptor limit: %s\n' "$service" "$snapshot" >&2
    return 1
  fi
  state=$(awk -F= '$1 == "ActiveState" { print $2; exit }' <<< "$snapshot")
  main_pid=$(awk -F= '$1 == "MainPID" { print $2; exit }' <<< "$snapshot")
  unit_limit=$(awk -F= '$1 == "LimitNOFILE" { print $2; exit }' <<< "$snapshot")
  [[ $unit_limit =~ ^[0-9]+$ ]] && (( unit_limit >= limit )) || {
    printf 'systemd has not loaded the managed %s open-file limit (LimitNOFILE=%s, expected at least %s)\n' \
      "$service" "${unit_limit:-missing}" "$limit" >&2
    return 1
  }
  if [[ $state != active ]]; then
    printf '%s is not active; its persistent systemd descriptor limit will apply at the next start\n' "$service" >&2
    return 0
  fi
  [[ $main_pid =~ ^[1-9][0-9]*$ && -d $proc_root/$main_pid ]] || {
    printf 'Could not verify the active %s MainPID (%s) before changing descriptor limits\n' "$service" "${main_pid:-missing}" >&2
    return 1
  }
  master_exe=$(readlink -e -- "$proc_root/$main_pid/exe") || {
    printf 'Could not identify the active %s executable at PID %s\n' "$service" "$main_pid" >&2
    return 1
  }
  case ${master_exe##*/} in
    apache2|httpd) ;;
    *) printf 'Refusing to change descriptor limits for unexpected %s MainPID executable: %s\n' "$service" "$master_exe" >&2; return 1 ;;
  esac
  install_apache_raise_process_nofile_limit "$service" "$main_pid" "$master_exe" "$limit" "$proc_root" "$prlimit_cmd" || return 1
  children=$(<"$proc_root/$main_pid/task/$main_pid/children") || {
    printf 'Could not enumerate current %s worker processes for descriptor-limit update\n' "$service" >&2
    return 1
  }
  read -r -a worker_pids <<< "$children"
  for pid in "${worker_pids[@]}"; do
    [[ -d $proc_root/$pid ]] || continue
    install_apache_raise_process_nofile_limit "$service" "$pid" "$master_exe" "$limit" "$proc_root" "$prlimit_cmd" || {
      [[ ! -d $proc_root/$pid ]] && continue
      return 1
    }
  done
  if ! verify_snapshot=$("$systemctl_cmd" show "$service" --property=ActiveState --property=MainPID --no-pager 2>&1); then
    printf 'Could not verify %s stayed on the same service process while applying descriptor limits: %s\n' "$service" "$verify_snapshot" >&2
    return 1
  fi
  verify_state=$(awk -F= '$1 == "ActiveState" { print $2; exit }' <<< "$verify_snapshot")
  verify_pid=$(awk -F= '$1 == "MainPID" { print $2; exit }' <<< "$verify_snapshot")
  [[ $verify_state == active && $verify_pid == "$main_pid" ]] || {
    printf '%s changed service state or process while applying descriptor limits (state=%s MainPID=%s, initial MainPID=%s)\n' \
      "$service" "${verify_state:-missing}" "${verify_pid:-missing}" "$main_pid" >&2
    return 1
  }
  printf '%s' 'active Apache master and current workers use the managed open-file limit'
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
