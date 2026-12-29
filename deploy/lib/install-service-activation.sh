#!/usr/bin/env bash

# Sourced by install.sh. Starting a unit with `systemctl --now` can block for
# the full systemd job timeout when Restart=on-failure keeps a unit in a start
# loop (for example, when the service user cannot enter WorkingDirectory).
# Queue starts without waiting, then require both units and the panel's
# readiness endpoint to confirm success.

install_service_activation_diagnostics() {
  local path
  echo 'Service activation diagnostics:' >&2
  systemctl --no-pager --full status stepanel.service stepanel-worker.service >&2 || true
  for path in / /opt /opt/stepanel /opt/stepanel/stepanel; do
    if [[ -e $path || -L $path ]]; then
      stat -c '  %n mode=%a uid=%u gid=%g type=%F' -- "$path" >&2 || true
    else
      printf '  %s is missing\n' "$path" >&2
    fi
  done
  if command -v namei >/dev/null 2>&1; then
    namei -l -- /opt/stepanel/stepanel >&2 || true
  fi
  if command -v getfacl >/dev/null 2>&1; then
    getfacl -cp -- /opt/stepanel /opt/stepanel/stepanel >&2 || true
  fi
  if command -v ls >/dev/null 2>&1; then
    ls -ldZ -- /opt /opt/stepanel /opt/stepanel/stepanel >&2 || ls -ld -- /opt /opt/stepanel /opt/stepanel/stepanel >&2 || true
  fi
  journalctl -u stepanel.service -u stepanel-worker.service --since '-10 min' --no-pager -o short-iso 2>/dev/null |
    grep -v ' systemd\[1\]: ' | tail -n 120 >&2 || true
}

install_service_activation_check_paths() {
  local app_user=$1 app_dir=$2 app_binary=$3
  if runuser -u "$app_user" -- test -x "$app_dir" &&
     runuser -u "$app_user" -- test -x "$app_binary"; then
    return 0
  fi
  printf 'The %s service account cannot traverse %s and execute %s.\n' \
    "$app_user" "$app_dir" "$app_binary" >&2
  echo 'What failed: the installed panel working directory or binary is inaccessible to its systemd service identity.' >&2
  echo 'What to do next: inspect the path ownership, mode, ACL, and SELinux labels shown below; correct them and rerun the installer.' >&2
  install_service_activation_diagnostics
  return 1
}

install_service_activation_start() {
  local app_user=$1 app_dir=$2 app_binary=$3
  install_service_activation_check_paths "$app_user" "$app_dir" "$app_binary" || return 1
  systemctl enable stepanel.service stepanel-worker.service || {
    echo 'Could not enable the StePanel panel and worker services.' >&2
    return 1
  }
  # --no-block is essential here: the synchronous start job may never finish
  # while systemd retries an inaccessible WorkingDirectory.
  systemctl start --no-block stepanel.service stepanel-worker.service || {
    echo 'Systemd could not queue the StePanel panel and worker services.' >&2
    return 1
  }
}

install_service_activation_wait_ready() {
  local attempts=${1:-120} ready_url=${2:-http://127.0.0.1:8090/readyz} attempt
  [[ $attempts =~ ^[1-9][0-9]*$ ]] || {
    echo 'Invalid StePanel service readiness attempt limit.' >&2
    return 1
  }
  for ((attempt = 0; attempt < attempts; attempt++)); do
    if systemctl is-active --quiet stepanel.service &&
       systemctl is-active --quiet stepanel-worker.service &&
       curl --noproxy '*' --fail --silent --max-time 2 "$ready_url" >/dev/null; then
      return 0
    fi
    sleep 1
  done
  echo 'StePanel services did not become active and ready within the installation deadline.' >&2
  echo 'What failed: systemd service state or the local /readyz health check did not confirm a working panel and worker.' >&2
  echo 'What to do next: resolve the first service error below, then rerun the installer; no successful installation is reported until both services are active and the panel is ready.' >&2
  return 1
}
