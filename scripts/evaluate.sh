#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
binary=${1:-"$ROOT_DIR/stepanel"}
if (( $# > 1 )); then
  echo "usage: $0 [stepanel-binary]" >&2
  exit 64
fi
if (( EUID == 0 )); then
  printf '%s\n' 'Local evaluation must not run as root; run `bash scripts/evaluate-local.sh` as your normal user.' >&2
  exit 1
fi
if [[ ! -x $binary ]]; then
  printf 'StePanel binary is not executable: %s (run `bash scripts/evaluate-local.sh` from the checkout).\n' "$binary" >&2
  exit 1
fi

# Preview-only settings are read before the STEPANEL_* environment is cleared.
preview_port=${STEPANEL_PREVIEW_PORT:-8080}
preview_no_browser=${STEPANEL_PREVIEW_NO_BROWSER:-0}

# Do not let an operator's installed-production environment redirect this
# local demo to production paths, enable integrations, or change its listener.
while IFS= read -r name; do
  [[ $name == STEPANEL_* ]] && unset "$name"
done < <(compgen -e)

state_dir="$ROOT_DIR/data/.evaluation"
if [[ -L "$ROOT_DIR/data" || ( -e "$ROOT_DIR/data" && ! -d "$ROOT_DIR/data" ) ]]; then
  echo "Refusing unsafe evaluation data path: $ROOT_DIR/data" >&2
  exit 1
fi
if [[ -L $state_dir || ( -e $state_dir && ! -d $state_dir ) ]]; then
  echo "Refusing unsafe evaluation state path: $state_dir" >&2
  exit 1
fi
mkdir -p -- "$state_dir"
[[ ! -L $state_dir ]] || { echo "Refusing symlinked evaluation state path: $state_dir" >&2; exit 1; }
chmod 0700 "$state_dir"

# One preview per checkout: a second one would share this control-plane
# database, audit log, job state and website folders. The panel is started
# with exec, so it keeps this script's process ID, recorded below.
pid_file="$state_dir/preview.pid"
if [[ -f $pid_file && ! -L $pid_file ]]; then
  running_pid='' running_url=''
  read -r running_pid running_url <"$pid_file" || true
  if [[ $running_pid =~ ^[0-9]+$ ]] && kill -0 "$running_pid" 2>/dev/null &&
    ps -p "$running_pid" -o args= 2>/dev/null | grep -Fq -- "$binary"; then
    echo "A StePanel preview from this checkout is already running at ${running_url:-the address shown in its terminal} (process $running_pid)." >&2
    echo 'Use that preview, or stop it with Ctrl-C before starting another one.' >&2
    exit 1
  fi
fi
key_file="$state_dir/audit.key"
if [[ -e $key_file || -L $key_file ]]; then
  if [[ ! -f $key_file || -L $key_file || $(stat -c %u "$key_file") != "$EUID" || $(stat -c %a "$key_file") != 600 ]]; then
    echo "Evaluation audit key must be a regular user-owned mode-0600 file: $key_file" >&2
    exit 1
  fi
else
  audit_key=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
  [[ $audit_key =~ ^[[:xdigit:]]{64}$ ]] || { echo 'Could not generate an evaluation audit key.' >&2; exit 1; }
  staged_key=$(mktemp "$state_dir/.audit-key.XXXXXX")
  chmod 0600 "$staged_key"
  printf '%s\n' "$audit_key" > "$staged_key"
  if ! ln "$staged_key" "$key_file" 2>/dev/null && [[ ! -f $key_file ]]; then
    rm -f -- "$staged_key"
    echo "Could not save the evaluation audit key in $state_dir" >&2
    exit 1
  fi
  rm -f -- "$staged_key"
fi
if [[ ! -f $key_file || -L $key_file || $(stat -c %u "$key_file") != "$EUID" || $(stat -c %a "$key_file") != 600 ]]; then
  echo "Evaluation audit key must be a regular user-owned mode-0600 file: $key_file" >&2
  exit 1
fi
audit_key=$(<"$key_file")
[[ $audit_key =~ ^[[:xdigit:]]{64}$ ]] || { echo "Evaluation audit key is malformed: $key_file" >&2; exit 1; }

export STEPANEL_ENV=development
export STEPANEL_DEVELOPMENT_ADMIN=1
# Use 8080 when it is free, otherwise the next free loopback port, so a busy
# development port never blocks a first look.
port_in_use() {
  if command -v ss >/dev/null 2>&1; then
    ss -Hltn "sport = :$1" 2>/dev/null | grep -q .
  else
    (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
  fi
}
port=$preview_port
[[ $port =~ ^[0-9]+$ ]] && (( port >= 1024 && port <= 65535 )) || {
  echo 'STEPANEL_PREVIEW_PORT must be a port number from 1024 to 65535.' >&2
  exit 64
}
for (( attempt = 0; attempt < 20; attempt++ )); do
  port_in_use "$port" || break
  port=$((port + 1))
done
if port_in_use "$port"; then
  echo 'Could not find a free loopback port near 8080; set STEPANEL_PREVIEW_PORT to a free port.' >&2
  exit 1
fi
export STEPANEL_LISTEN=127.0.0.1:$port
url="http://127.0.0.1:$port"
staged_pid=$(mktemp "$state_dir/.preview-pid.XXXXXX")
printf '%s %s\n' "$$" "$url" >"$staged_pid"
mv -f -- "$staged_pid" "$pid_file"
export STEPANEL_AUDIT_KEY="$audit_key"
# Keep every persistence and managed-file root inside the evaluation sandbox.
# The caller may already have a real data/ tree in this checkout; a local
# preview must never reuse its control-plane database, audit log, or websites.
export STEPANEL_AUDIT_LOG="$state_dir/stepanel-audit.jsonl"
export STEPANEL_JOB_STATE="$state_dir/jobs.json"
export STEPANEL_SESSION_STATE="$state_dir/sessions.json"
export STEPANEL_ACCOUNT_STATE="$state_dir/accounts.json"
export STEPANEL_CONTROL_PLANE_DB="$state_dir/stepanel-control.db"
export STEPANEL_ENVIRONMENT_STATE="$state_dir/site-environments.json"
export STEPANEL_REDIS_STATE="$state_dir/redis-allocations.json"
export STEPANEL_IMPORT_ROOT="$state_dir/imports"
export STEPANEL_BACKUP_ROOT="$state_dir/backups"
export STEPANEL_WEB_ROOT="$state_dir/www"
export STEPANEL_HOME_ROOT="$state_dir/home"
export STEPANEL_MAIL_ROOT="$state_dir/mail"
export STEPANEL_NVM_DIR="$state_dir/nvm"
export STEPANEL_PROXY_ROOT="$state_dir/proxy"
export STEPANEL_VHOST_ROOT="$state_dir/vhosts"
export STEPANEL_APP_ROOT="$state_dir/apps"
export STEPANEL_MALWARE_ROOT="$state_dir/quarantine"
export STEPANEL_RECOVERY_ROOT="$state_dir/www/sites/.stepanel-recovery"

# Open the browser once the panel answers, unless asked not to or there is no
# desktop session. The preview keeps running in the foreground either way.
open_browser() {
  [[ $preview_no_browser != 1 ]] || return 0
  [[ -n ${DISPLAY:-}${WAYLAND_DISPLAY:-} || $(uname -s) == Darwin ]] || return 0
  command -v curl >/dev/null 2>&1 || return 0
  local opener
  for opener in xdg-open open; do
    command -v "$opener" >/dev/null 2>&1 || continue
    (
      for (( wait = 0; wait < 60; wait++ )); do
        if curl --silent --fail --max-time 1 "$url/livez" >/dev/null 2>&1; then
          "$opener" "$url" >/dev/null 2>&1 || true # best-effort: the URL is printed in the terminal
          exit 0
        fi
        sleep 0.5
      done
    ) &
    return 0
  done
}
open_browser

cat <<BANNER

  StePanel preview is starting at:  $url

  No sign-in is needed. Nothing here touches a real server, so checks for
  the web server, databases, and WordPress are expected to need attention.
  Do not expose this listener or use customer data.

  Press Ctrl-C to stop. Preview data lives in $state_dir/
  (delete that folder to start over).

BANNER
cd "$ROOT_DIR"
exec "$binary"
