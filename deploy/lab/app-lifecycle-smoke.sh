#!/usr/bin/env bash
# Exercise Node application deploy/stop/start/restart through the panel API,
# the typed root broker and stepanel-appctl, checking systemd state, HTTP
# reachability and the persisted manifest state after every step.
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'app lifecycle smoke must run as root' >&2; exit 1; }
command -v curl >/dev/null || { echo 'app lifecycle smoke requires curl' >&2; exit 77; }
command -v python3 >/dev/null || { echo 'app lifecycle smoke requires python3' >&2; exit 77; }
command -v systemctl >/dev/null || { echo 'app lifecycle smoke requires systemd' >&2; exit 77; }

: "${PANEL:=http://127.0.0.1:8090}"
: "${STEPANEL_ADMIN_USERNAME:=admin}"
. "$(dirname -- "${BASH_SOURCE[0]}")/test-credentials.sh"
lab_ensure_admin_test_credentials

: "${APP_LIFECYCLE_SMOKE_SITE:=ci-smoke}"
: "${APP_LIFECYCLE_SMOKE_PORT:=38123}"
: "${STEPANEL_DATA_DIR:=/var/lib/ste-panel}"

site=$APP_LIFECYCLE_SMOKE_SITE
port=$APP_LIFECYCLE_SMOKE_PORT
appctl=/usr/local/sbin/stepanel-appctl
unit="stepanel-app-$site.service"
public="/var/www/sites/$site/public"
nvm_dir=/opt/stepanel/.nvm
manifest="$STEPANEL_DATA_DIR/apps/$site.json"
work=$(mktemp -d)
cookies="$work/cookies.txt"
stub_runtime=0
site_created=0
python_unit_created=0
python_limit_override_created=0
python_limit_override=
site_user=
placed_user=
loopback_probe_pid=
collision_listener_pid=

cleanup() {
  local status=$?
  if [[ -n $collision_listener_pid ]]; then
    kill "$collision_listener_pid" 2>/dev/null || true
    wait "$collision_listener_pid" 2>/dev/null || true
  fi
  if [[ -n $loopback_probe_pid ]]; then
    kill "$loopback_probe_pid" 2>/dev/null || true
    wait "$loopback_probe_pid" 2>/dev/null || true
  fi
  if (( python_unit_created )); then
    systemctl disable --now "stepanel-app-$site-python.service" >/dev/null 2>&1 || true
    rm -f -- "/etc/systemd/system/stepanel-app-$site-python.service"
    systemctl daemon-reload >/dev/null 2>&1 || true
  fi
  if (( python_limit_override_created )); then
    rm -f -- "$python_limit_override"
    rmdir -- "${python_limit_dir:?}" 2>/dev/null || true
    systemctl daemon-reload >/dev/null 2>&1 || true
  fi
  if [[ -n $site_user ]]; then
    "$appctl" delete "$site" "$site_user" >/dev/null 2>&1 || true
  fi
  if (( site_created )); then
    /usr/local/sbin/stepanel-sitectl delete "$site" >/dev/null 2>&1 || true
    if [[ -n $placed_user ]]; then
      /usr/local/sbin/stepanel-userctl unplace "$site" "$placed_user" >/dev/null 2>&1 || true
      /usr/local/sbin/stepanel-userctl account-delete "$placed_user" >/dev/null 2>&1 || true
    fi
  fi
  rm -f -- "$manifest" "$manifest.bak" "$public/package.json" "$public/server.js"
  if (( stub_runtime )); then rm -rf -- "$nvm_dir"; fi
  rm -rf -- "$work"
  if (( status != 0 )); then echo "app lifecycle smoke failed (status $status)" >&2; fi
  return "$status"
}
diagnose() {
  local status=$?
  systemctl status "$unit" --no-pager >&2 || true
  journalctl -u "$unit" --no-pager -n 100 >&2 || true
  cat "$work/response" >&2 2>/dev/null || true
  return "$status"
}
trap cleanup EXIT
trap diagnose ERR

# Earlier lab drills log in with the same TOTP identity. Wait for the next
# counter so replay protection does not reject this login.
sleep $((31 - $(date +%s) % 30))
totp=$(python3 - "$STEPANEL_ADMIN_TOTP_SECRET" <<'PY'
import base64, hashlib, hmac, struct, sys, time

secret = sys.argv[1].strip().upper()
secret += "=" * ((8 - len(secret) % 8) % 8)
key = base64.b32decode(secret)
counter = int(time.time()) // 30
digest = hmac.new(key, struct.pack(">Q", counter), hashlib.sha1).digest()
offset = digest[-1] & 0x0f
code = (struct.unpack(">I", digest[offset:offset + 4])[0] & 0x7fffffff) % 1000000
print(f"{code:06d}")
PY
)
curl --fail --silent --show-error --max-time 10 -c "$cookies" "$PANEL/login" >/dev/null
curl --fail --silent --show-error --max-time 10 -L \
  -b "$cookies" -c "$cookies" \
  --data-urlencode "username=$STEPANEL_ADMIN_USERNAME" \
  --data-urlencode "password=$STEPANEL_ADMIN_PASSWORD" \
  --data-urlencode "totp=$totp" \
  "$PANEL/login" >/dev/null
session=$(awk '$6 == "stepanel_session" {print $7}' "$cookies")
csrf=$(awk '$6 == "stepanel_csrf" {print $7}' "$cookies")
[[ -n $session && -n $csrf ]] || { echo 'app lifecycle login did not issue session and CSRF cookies' >&2; exit 1; }
cookie_header="stepanel_session=$session; stepanel_csrf=$csrf"

# Create the disposable site through the durable site-creation workflow. This
# is important: the workflow persists the immutable Unix identity that the
# root broker requires for application service mutations. Preparing a
# filesystem tree directly would test an unsupported legacy state.
create_status=$(curl --silent --show-error --max-time 30 -o "$work/response" -w '%{http_code}' \
  -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" \
  -H 'Content-Type: application/json' \
  --data "{\"site\":\"$site\",\"template\":\"php\"}" \
  "$PANEL/api/sites")
[[ $create_status == 202 ]] || { echo "site creation returned HTTP $create_status" >&2; exit 1; }
create_job=$(python3 - "$work/response" <<'PY'
import json, sys
print(json.load(open(sys.argv[1])).get("job_id", ""))
PY
)
[[ -n $create_job ]] || { echo 'site creation did not return a durable job' >&2; exit 1; }
create_state=
for _ in $(seq 1 180); do
  job_response=$(curl --silent --show-error --max-time 10 \
    -H "Cookie: $cookie_header" "$PANEL/api/jobs/$create_job" || true)
  create_state=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1]).get("state", ""))' \
    "$job_response" 2>/dev/null || true)
  case $create_state in
    completed) break ;;
    failed|dead-letter|cancelled)
      echo "site creation job ended in $create_state: $job_response" >&2
      exit 1
      ;;
  esac
  sleep 1
done
[[ $create_state == completed ]] || { echo "site creation job did not complete: $job_response" >&2; exit 1; }
site_created=1
# New sites live in a hosting account (ADR-0007): /home/USER/DIRECTORY, run
# as the account user named in the root-owned location record. A host whose
# control plane predates placements still creates legacy sites.
location="/etc/stepanel/sites/$site/location"
if [[ -f $location ]]; then
  placed_user=$(sed -n 's/^user=//p' "$location")
  public="/home/$placed_user/$(sed -n 's/^directory=//p' "$location")"
  site_user=$placed_user
  id -nG "$site_user" | tr ' ' '\n' | grep -Fxq stepanel-users || { echo 'site creation did not provision a hosting-account user' >&2; exit 1; }
else
  site_user=$(getent passwd | awk -F: -v home="/var/www/sites/$site" '$6 == home { print $1; exit }')
  [[ $site_user =~ ^sp-[a-z0-9][a-z0-9-]{1,28}$ ]] || { echo 'site creation did not provision its persisted Unix account' >&2; exit 1; }
fi
[[ -d $public ]] || { echo "created site document root does not exist: $public" >&2; exit 1; }

# The application must answer on $PORT. Use the installed Node runtime when the
# lab has one; otherwise provide a stand-in nvm whose npm serves the site root,
# so the lifecycle is exercised even with STEPANEL_INSTALL_NODE=0.
cat > "$public/package.json" <<'EOF'
{"private": true, "scripts": {"start": "node server.js"}}
EOF
cat > "$public/server.js" <<'EOF'
require('http').createServer((req, res) => res.end('ok\n')).listen(Number(process.env.PORT), '127.0.0.1');
EOF
if [[ -f $nvm_dir/nvm.sh ]]; then
  version=$(find "$nvm_dir/versions/node" -mindepth 1 -maxdepth 1 -type d -name 'v*' -printf '%f\n' 2>/dev/null | sort -V | tail -n 1)
  version=${version#v}
  [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "no installed Node version under $nvm_dir" >&2; exit 1; }
else
  stub_runtime=1
  version=22.0.0
  # A stand-in runtime in nvm's layout. stepanel-appctl resolves
  # versions/node/vVERSION, checks that node reports that version, and runs
  # "node npm-cli.js start"; this node serves the site instead.
  stub_dir="$nvm_dir/versions/node/v$version"
  install -d -m 0755 "$nvm_dir" "$stub_dir/bin" "$stub_dir/lib/node_modules/npm/bin"
  cat > "$stub_dir/bin/node" <<STUB
#!/bin/sh
if [ "\$1" = --version ]; then echo v$version; exit 0; fi
exec python3 -m http.server "\$PORT" --bind 127.0.0.1 --directory "\$PWD"
STUB
  printf '// stand-in npm\n' > "$stub_dir/lib/node_modules/npm/bin/npm-cli.js"
  chmod 0755 "$stub_dir/bin/node"
  chmod 0644 "$stub_dir/lib/node_modules/npm/bin/npm-cli.js"
fi
# The durable site-creation workflow already sealed this tree with its
# persisted collision-safe Unix identity. Do not call the legacy two-argument
# helper shape here: in unsafe lab mode it derives the retired truncated name
# and would reassign ownership away from the account used by the app unit.

# api METHOD PATH [JSON] prints the HTTP status; the body lands in $work/response.
api() {
  local args=(--silent --show-error --max-time 120 -o "$work/response" -w '%{http_code}'
    -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" -X "$1")
  if [[ $# -ge 3 ]]; then args+=(-H 'Content-Type: application/json' --data "$3"); fi
  curl "${args[@]}" "$PANEL$2"
}
expect_status() {
  local want=$1 method=$2 path=$3 got
  shift
  got=$(api "$@")
  [[ $got == "$want" ]] || {
    echo "$method $path returned HTTP $got, want $want" >&2
    cat "$work/response" >&2 2>/dev/null || true
    if [[ $got == 503 ]]; then
      journalctl -u stepanel.service -u stepanel-root-broker.service --no-pager -n 100 >&2 || true
    fi
    exit 1
  }
}
manifest_state() {
  expect_status 200 GET /api/apps
  python3 - "$site" "$work/response" <<'PY'
import json, sys
apps = json.load(open(sys.argv[2]))["apps"] or []
print(next((app["state"] for app in apps if app["site"] == sys.argv[1]), "missing"))
PY
}
serving() { curl --fail --silent --max-time 2 "http://127.0.0.1:$port/" >/dev/null; }
wait_serving() {
  for _ in $(seq 1 30); do serving && return 0; sleep 1; done
  echo "application did not answer on port $port" >&2
  return 1
}
# expect_app ACTIVE ENABLED STATE checks systemd, reachability and the manifest.
expect_app() {
  local active enabled state
  active=$(systemctl is-active "$unit" || true)
  enabled=$(systemctl is-enabled "$unit" || true)
  state=$(manifest_state)
  [[ $active == "$1" && $enabled == "$2" && $state == "$3" ]] || {
    echo "unit is $active/$enabled with manifest state $state; want $1/$2/$3" >&2
    exit 1
  }
  if [[ $1 == active ]]; then
    wait_serving
  elif serving; then
    echo "stopped application still answers on port $port" >&2
    exit 1
  fi
}

deploy_body=$(python3 - "$site" "$version" "$port" <<'PY'
import json, sys
print(json.dumps({"site": sys.argv[1], "domain": sys.argv[1] + ".example.test", "node_version": sys.argv[2], "port": int(sys.argv[3])}))
PY
)
if command -v nft >/dev/null 2>&1 && ! systemd-detect-virt --container --quiet 2>/dev/null; then
  "$appctl" ports-check || {
    systemctl status stepanel-app-ports.service --no-pager >&2 || true
    nft list chain inet stepanel_app_ports input >&2 || true
    exit 1
  }
fi
expect_status 202 POST /api/apps/deploy "$deploy_body"
expect_app active enabled running
if command -v nft >/dev/null 2>&1 && ! systemd-detect-virt --container --quiet 2>/dev/null; then
  "$appctl" ports-check || { echo 'application owner-port readiness check failed on a native host' >&2; exit 1; }
fi

# The site's environment reaches the application process, through
# stepanel-env-exec as the site user, and never the unit: a unit with
# EnvironmentFile= would hand it to the root-run hooks too. Loader variables
# are refused outright.
printf 'SMOKE_ENV="two words and \\"quotes\\""\n' | "$appctl" env-apply "$site" "$site_user"
for _ in {1..30}; do
  env_pid=$(systemctl show "$unit" --property=MainPID --value)
  [[ $env_pid =~ ^[1-9][0-9]*$ ]] && tr '\0' '\n' < "/proc/$env_pid/environ" 2>/dev/null | grep -qx 'SMOKE_ENV=two words and "quotes"' && break
  sleep 1
done
tr '\0' '\n' < "/proc/$env_pid/environ" | grep -qx 'SMOKE_ENV=two words and "quotes"' || { echo 'the site environment did not reach the application' >&2; exit 1; }
[[ -z $(systemctl show "$unit" --property=EnvironmentFiles --value) ]] || { echo "the application unit loads an environment file: $(systemctl show "$unit" --property=EnvironmentFiles --value)" >&2; exit 1; }
if printf 'LD_PRELOAD="/tmp/x.so"\n' | "$appctl" env-apply "$site" "$site_user" 2>/dev/null; then
  echo 'a loader variable was accepted into the site environment' >&2
  exit 1
fi
expect_app active enabled running

# The tenant sandbox is in force, not only accepted by systemd. Inside the
# application's mount namespace /var/www/sites holds only this site; a process
# in its cgroup running as the site user may not listen on another port, but
# can still connect out (an implicit, kernel-chosen bind).
main_pid=$(systemctl show "$unit" --property=MainPID --value)
[[ $main_pid =~ ^[1-9][0-9]*$ ]] || { echo "application has no main process: $main_pid" >&2; exit 1; }
visible=$(ls -A "/proc/$main_pid/root/var/www/sites" | tr '\n' ' ')
if [[ -z $placed_user ]]; then
  [[ $visible == "$site " ]] || { echo "the application sees other sites under /var/www/sites: $visible" >&2; exit 1; }
else
  [[ -z $visible ]] || { echo "a placed application sees /var/www/sites entries: $visible" >&2; exit 1; }
fi
app_cgroup=/sys/fs/cgroup$(systemctl show "$unit" --property=ControlGroup --value)
[[ -w $app_cgroup/cgroup.procs ]] || { echo "application cgroup is unavailable: $app_cgroup" >&2; exit 1; }
other_port=$((port + 1))
# SocketBindAllow/SocketBindDeny need systemd's BPF framework. Neither the
# RHEL-family nor the Ubuntu 24.04 systemd is built with it, so the limit is
# checked only on a host whose systemd has it.
if ! systemctl --version | grep -q '+BPF_FRAMEWORK'; then
  echo "listening limit not enforced on this host: systemd lacks +BPF_FRAMEWORK"
elif ( echo "$BASHPID" > "$app_cgroup/cgroup.procs"
     exec setpriv --reuid="$site_user" --regid="$site_user" --clear-groups \
       python3 -c 'import socket, sys; s = socket.socket(); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen()' "$other_port" ) 2>/dev/null; then
  echo "a process in the application's cgroup could listen on port $other_port" >&2
  exit 1
fi
# Check the app's loopback egress against a separate, unmanaged listener.
# Connecting to the app's own port here conflates systemd's IP egress policy
# with the nftables rule that intentionally filters traffic for managed app
# ports by listener cgroup.
loopback_port=$((port + 2))
python3 - "$loopback_port" "$work/loopback-probe.ready" <<'PY' &
import socket, sys

listener = socket.socket()
listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
listener.bind(("127.0.0.1", int(sys.argv[1])))
listener.listen()
with open(sys.argv[2], "w") as ready:
    ready.write("ready\n")
while True:
    connection, _ = listener.accept()
    connection.close()
PY
loopback_probe_pid=$!
for _ in {1..50}; do
  [[ -s $work/loopback-probe.ready ]] && break
  kill -0 "$loopback_probe_pid" 2>/dev/null || { echo 'loopback probe listener failed to start' >&2; exit 1; }
  sleep 0.1
done
[[ -s $work/loopback-probe.ready ]] || { echo 'loopback probe listener did not become ready' >&2; exit 1; }
( echo "$BASHPID" > "$app_cgroup/cgroup.procs"
  exec setpriv --reuid="$site_user" --regid="$site_user" --clear-groups \
    python3 -c 'import socket, sys; socket.create_connection(("127.0.0.1", int(sys.argv[1])), timeout=5).close()' "$loopback_port" ) || {
  echo 'a process in the application cgroup could not connect out' >&2
  exit 1
}

# The application's port reaches only its own unit (ports-sync): with the
# application stopped, tenant code listening on the port receives nothing,
# and once the application starts again the port serves it.
if command -v nft >/dev/null 2>&1 && ! systemd-detect-virt --container --quiet 2>/dev/null; then
  nft list table inet stepanel_app_ports | grep -q "tcp dport $port socket cgroupv2" || { nft list table inet stepanel_app_ports >&2 || true; echo "no owner route for port $port" >&2; exit 1; }
  expect_status 202 POST "/api/apps/$site/stop"
  expect_app inactive disabled stopped
  setpriv --reuid="$site_user" --regid="$site_user" --clear-groups python3 -c '
import socket, sys
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(); s.settimeout(30)
try:
    c, _ = s.accept(); c.sendall(b"HTTP/1.0 200 OK\r\n\r\nSQUATTER"); c.close()
except OSError:
    pass' "$port" &
  squatter=$!
  for _ in {1..20}; do ss -ltn "sport = :$port" | grep -q LISTEN && break; sleep 0.2; done
  # The routes survive a reboot without the application starting: the boot
  # service rebuilds them, including the stopped application's port.
  nft delete table inet stepanel_app_ports
  systemctl restart stepanel-app-ports.service
  if ! nft list table inet stepanel_app_ports | grep -q "tcp dport $port reject"; then
    echo "the boot service did not protect stopped port $port" >&2
    echo 'Application port routing service state:' >&2
    systemctl status stepanel-app-ports.service --no-pager >&2 || true
    journalctl -u stepanel-app-ports.service --no-pager -n 100 >&2 || true
    echo "Application unit $unit:" >&2
    systemctl show "$unit" --property=LoadState --property=ActiveState --property=FragmentPath --property=Description --no-pager >&2 || true
    sed -n '/^Description=/p;/^Environment=PORT=/p' "/etc/systemd/system/$unit" >&2 || true
    echo "Application manifest $manifest:" >&2
    cat "$manifest" >&2 2>/dev/null || true
    echo 'Current application port routing table:' >&2
    nft list table inet stepanel_app_ports >&2 || true
    exit 1
  fi
  if curl --silent --max-time 3 "http://127.0.0.1:$port/" | grep -q SQUATTER; then
    kill "$squatter" 2>/dev/null || true
    echo "a process outside the application received traffic for port $port" >&2
    exit 1
  fi
  kill "$squatter" 2>/dev/null || true
  wait "$squatter" 2>/dev/null || true
  expect_status 202 POST "/api/apps/$site/start"
  expect_app active enabled running
else
  echo 'application port routing not checked: nftables is unavailable or this is a container'
fi

# Stop must also disable the unit so the application stays down after a reboot.
expect_status 202 POST "/api/apps/$site/stop"
expect_app inactive disabled stopped

expect_status 202 POST "/api/apps/$site/start"
expect_app active enabled running

# Restarting a stopped application re-enables it as well.
expect_status 202 POST "/api/apps/$site/stop"
expect_app inactive disabled stopped
expect_status 202 POST "/api/apps/$site/restart"
expect_app active enabled running

# Redeploying a stopped application brings it back enabled and running.
expect_status 202 POST "/api/apps/$site/stop"
expect_app inactive disabled stopped
expect_status 202 POST /api/apps/deploy "$deploy_body"
expect_app active enabled running

# A resource profile that names an account moves the running application
# into that account's slice (named below the account's slice, with '-'
# escaped), and removing the account moves it back; it keeps serving.
escaped_site=${site//-/\\x2d}
"$appctl" account-resource-apply lifecycle-acct 200 100 256 1024 100 512
"$appctl" resource-apply "$site" "$site_user" 100 100 128 512 100 256 lifecycle-acct
account_slice="stepanel-account-lifecycle\x2dacct-site-$escaped_site.slice"
[[ $(systemctl show "$unit" --property=Slice --value) == "$account_slice" ]] || {
  echo "running application is in $(systemctl show "$unit" --property=Slice --value), want $account_slice" >&2
  exit 1
}
expect_app active enabled running
"$appctl" resource-apply "$site" "$site_user" 100 100 128 512 100 256
[[ $(systemctl show "$unit" --property=Slice --value) == "stepanel-site-$escaped_site.slice" ]] || {
  echo "application did not return to its site slice: $(systemctl show "$unit" --property=Slice --value)" >&2
  exit 1
}
expect_app active enabled running

# A Python application has the same persistent start/stop contract as Node:
# stop disables it so boot cannot restart it, and an explicit start or restart
# enables it again. Use a bounded stand-in service so the lifecycle itself is
# tested independently of Python package installation.
python_unit="stepanel-app-$site-python.service"
python_unit_file="/etc/systemd/system/$python_unit"
[[ ! -e $python_unit_file && ! -L $python_unit_file ]] || { echo "Python lifecycle test unit already exists: $python_unit" >&2; exit 1; }
python_unit_created=1
cat > "$python_unit_file" <<EOF
[Unit]
Description=StePanel Python app $site
[Service]
Type=simple
User=$site_user
Group=$site_user
ExecStart=/usr/bin/sleep infinity
Restart=no
[Install]
WantedBy=multi-user.target
EOF
chmod 0644 "$python_unit_file"
systemctl daemon-reload
systemctl enable --now "$python_unit"
[[ $(systemctl is-active "$python_unit") == active && $(systemctl is-enabled "$python_unit") == enabled ]] || { echo 'Python test unit did not start enabled' >&2; exit 1; }
"$appctl" python-stop "$site" "$site_user"
[[ $(systemctl is-active "$python_unit" || true) == inactive && $(systemctl is-enabled "$python_unit" || true) == disabled ]] || { echo 'python-stop did not stop and disable its unit' >&2; exit 1; }
"$appctl" python-start "$site" "$site_user"
[[ $(systemctl is-active "$python_unit") == active && $(systemctl is-enabled "$python_unit") == enabled ]] || { echo 'python-start did not start and enable its unit' >&2; exit 1; }
"$appctl" python-stop "$site" "$site_user"
"$appctl" python-restart "$site" "$site_user"
[[ $(systemctl is-active "$python_unit") == active && $(systemctl is-enabled "$python_unit") == enabled ]] || { echo 'python-restart did not start and enable its unit' >&2; exit 1; }
"$appctl" python-stop "$site" "$site_user"
rm -f -- "$python_unit_file"
systemctl daemon-reload
python_unit_created=0

# A configured Python runtime change must replace the virtualenv instead of
# silently starting the requested app with the previous interpreter. Use the
# installed Ubuntu runtime when available; some supported EL hosts provide
# only their distribution Python and skip this version-switch-specific check.
python_runtime=
for candidate in 3.12 3.13; do
  if command -v "python$candidate" >/dev/null 2>&1; then python_runtime=$candidate; break; fi
done
if [[ -n $python_runtime ]]; then
  # shellcheck source=../integrations/stepanel-site-location.sh
  . /usr/local/lib/stepanel/site-location.sh
  stepanel_site_location "$site"
  python_venv="$site_private/.venv"
  python_port=$((port + 3))
  wait_python_serving() {
    local response response_status response_file="$work/python-response"
    response_status=
    for _ in $(seq 1 30); do
      response_status=$(curl --silent --show-error --max-time 2 -o "$response_file" -w '%{http_code}' "http://127.0.0.1:$python_port/" 2>/dev/null || true)
      response=$(cat "$response_file" 2>/dev/null || true)
      [[ $response_status == 200 && $response == python-runtime-ok ]] && return 0
      sleep 1
    done
    printf 'Python application final response status=%s body=%q\n' "${response_status:-unavailable}" "${response:-}" >&2
    echo 'Python application connection probe:' >&2
    curl --verbose --max-time 5 -o "$work/python-connection-probe.body" "http://127.0.0.1:$python_port/" >&2 || true
    cat "$work/python-connection-probe.body" >&2 2>/dev/null || true
    if command -v nft >/dev/null 2>&1 && command -v timeout >/dev/null 2>&1; then
      trace_log="$work/python-nft-trace.log"
      if nft insert rule inet stepanel_app_ports input iifname lo tcp dport "$python_port" meta nftrace set 1 comment stepanel-python-smoke-trace; then
        echo 'Python application nftables packet trace:' >&2
        timeout --foreground 5s nft monitor trace >"$trace_log" 2>&1 &
        trace_pid=$!
        sleep 0.2
        curl --silent --show-error --max-time 2 -o /dev/null "http://127.0.0.1:$python_port/" || true
        wait "$trace_pid" || true
        cat "$trace_log" >&2 2>/dev/null || true
      fi
    fi
    systemctl status "$python_unit" --no-pager >&2 || true
    systemctl show "$python_unit" --property=ActiveState,SubState,MainPID,ControlGroup,ActiveEnterTimestamp,NRestarts,MemoryCurrent,MemoryPeak --no-pager >&2 || true
    journalctl -u "$python_unit" -n 80 --no-pager >&2 || true
    python_cgroup=$(systemctl show "$python_unit" --property=ControlGroup --value 2>/dev/null || true)
    if [[ $python_cgroup == /* && -d /sys/fs/cgroup$python_cgroup ]]; then
      echo 'Python application cgroup memory events:' >&2
      cat "/sys/fs/cgroup$python_cgroup/memory.events" >&2 2>/dev/null || true
      python_worker=$(systemctl show "$python_unit" --property=MainPID --value 2>/dev/null || true)
      if [[ $python_worker =~ ^[1-9][0-9]*$ ]]; then
        python_children=$(pgrep -P "$python_worker" | paste -sd, - || true)
        if [[ -n $python_children ]]; then
          ps -o pid,ppid,stat,wchan:32,cmd -p "$python_worker,$python_children" >&2 || true
        fi
      fi
    fi
    echo 'Python application port routing diagnostics:' >&2
    "$appctl" ports-check >&2 || true
    nft -a list chain inet stepanel_app_ports input >&2 || true
    ss -ltnp "sport = :$python_port" >&2 || true
    echo 'Python application did not serve its test response' >&2
    return 1
  }
  python_wsgi="$public/stepanel_smoke.py"
  cat > "$python_wsgi" <<'PY'
def app(environ, start_response):
    start_response("200 OK", [("Content-Type", "text/plain")])
    return [b"python-runtime-ok"]
PY
  chown "$site_user:$site_user" "$python_wsgi"
  chmod 0644 "$python_wsgi"
  "$appctl" python-apply "$site" "$site_user" "$python_runtime" "$public" stepanel_smoke:app "$python_port" 1
  [[ $(systemctl is-active "stepanel-app-$site-python.service") == active ]] || { echo 'Python application did not start' >&2; exit 1; }
  wait_python_serving

  # Successful starts count toward systemd's StartLimitBurst too. Seed a
  # one-start window, then prove an explicit restart and deployment clear the
  # stale counter before applying their intentional operation.
  python_unit="stepanel-app-$site-python.service"
  python_limit_dir="/etc/systemd/system/$python_unit.d"
  python_limit_override="$python_limit_dir/99-stepanel-start-limit-smoke.conf"
  [[ ! -e $python_limit_override && ! -L $python_limit_override ]] || {
    echo "start-limit regression fixture already exists: $python_limit_override" >&2
    exit 1
  }
  install -d -m 0755 -o root -g root -- "$python_limit_dir"
  python_limit_override_created=1
  cat > "$python_limit_override" <<'EOF'
[Unit]
StartLimitIntervalSec=60s
StartLimitBurst=1
EOF
  chmod 0644 "$python_limit_override"
  systemctl daemon-reload
  systemctl stop "$python_unit"
  systemctl reset-failed "$python_unit"
  systemctl start "$python_unit"
  systemctl stop "$python_unit"
  "$appctl" python-start "$site" "$site_user"
  "$appctl" python-restart "$site" "$site_user"
  "$appctl" python-apply "$site" "$site_user" "$python_runtime" "$public" stepanel_smoke:app "$python_port" 1
  [[ $(systemctl is-active "$python_unit") == active ]] || {
    echo 'Python app start-limit recovery did not leave the unit active' >&2
    exit 1
  }
  wait_python_serving || { echo 'Python app did not serve after start-limit recovery' >&2; exit 1; }
  rm -f -- "$python_limit_override"
  python_limit_override_created=0
  rmdir -- "$python_limit_dir" 2>/dev/null || true
  systemctl daemon-reload
  echo 'Python explicit start, restart, and deployment clear exhausted start-limit counters'

  # Occupy a different requested port after the working Python release is
  # serving. The real helper must report the bind failure, restore the prior
  # unit, and leave the old release answering on its original port.
  collision_ready="$work/python-collision.ready"
  python3 - "$collision_ready" <<'PY' &
import socket, sys

listener = socket.socket()
listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
listener.bind(("127.0.0.1", 0))
listener.listen()
with open(sys.argv[1], "w", encoding="ascii") as ready:
    ready.write(str(listener.getsockname()[1]) + "\n")
while True:
    connection, _ = listener.accept()
    connection.close()
PY
  collision_listener_pid=$!
  for _ in {1..50}; do
    [[ -s $collision_ready ]] && break
    kill -0 "$collision_listener_pid" 2>/dev/null || { echo 'occupied-port fixture failed to bind' >&2; exit 1; }
    sleep 0.1
  done
  [[ -s $collision_ready ]] || { echo 'occupied-port fixture did not become ready' >&2; exit 1; }
  collision_port=$(cat "$collision_ready")
  [[ $collision_port =~ ^[0-9]+$ && $collision_port != "$python_port" ]] || { echo "occupied-port fixture selected invalid port $collision_port" >&2; exit 1; }
  if collision_output=$("$appctl" python-apply "$site" "$site_user" "$python_runtime" "$public" stepanel_smoke:app "$collision_port" 1 2>&1); then
    echo 'Python replacement succeeded while its requested port was occupied' >&2
    exit 1
  fi
  [[ $collision_output == *'previous release was restored.'* ]] || {
    printf 'occupied-port deployment did not report rollback: %s\n' "$collision_output" >&2
    exit 1
  }
  [[ $collision_output == *"journalctl -u stepanel-app-$site-python.service"* ||
     $collision_output == *'check for an occupied port'* ]] || {
    printf 'occupied-port deployment did not provide actionable diagnostics: %s\n' "$collision_output" >&2
    exit 1
  }
  [[ $(systemctl is-active "stepanel-app-$site-python.service") == active ]] || { echo 'Python occupied-port failure did not restore an active previous release' >&2; exit 1; }
  grep -Fq "127.0.0.1:$python_port" "/etc/systemd/system/stepanel-app-$site-python.service" || { echo 'Python occupied-port failure left the replacement unit installed' >&2; exit 1; }
  wait_python_serving || { echo 'Python occupied-port failure did not preserve the previous working release' >&2; exit 1; }

  # Repeat from an intentionally stopped, disabled prior unit. A failed first
  # start must restore both its previous unit contents and disabled state.
  "$appctl" python-stop "$site" "$site_user"
  [[ $(systemctl is-active "stepanel-app-$site-python.service" || true) == inactive &&
     $(systemctl is-enabled "stepanel-app-$site-python.service" || true) == disabled ]] || {
    echo 'could not prepare disabled Python unit rollback fixture' >&2
    exit 1
  }
  if disabled_collision_output=$("$appctl" python-apply "$site" "$site_user" "$python_runtime" "$public" stepanel_smoke:app "$collision_port" 1 2>&1); then
    echo 'Python deployment from a disabled unit succeeded on an occupied port' >&2
    exit 1
  fi
  [[ $disabled_collision_output == *'previous release state was restored.'* ]] || {
    printf 'disabled-unit collision did not report restored state: %s\n' "$disabled_collision_output" >&2
    exit 1
  }
  disabled_active_state=$(systemctl is-active "stepanel-app-$site-python.service" || true)
  disabled_enable_state=$(systemctl is-enabled "stepanel-app-$site-python.service" || true)
  [[ $disabled_active_state == inactive && $disabled_enable_state == disabled ]] || {
    printf 'Python rollback changed the previous disabled unit state (active=%s enabled=%s)\n' \
      "$disabled_active_state" "$disabled_enable_state" >&2
    exit 1
  }
  grep -Fq "127.0.0.1:$python_port" "/etc/systemd/system/stepanel-app-$site-python.service" || {
    echo 'disabled-unit rollback left the replacement unit installed' >&2
    exit 1
  }
  if ! python_start_output=$("$appctl" python-start "$site" "$site_user" 2>&1); then
    printf 'python-start could not recover the previous release after an occupied-port rollback:\n%s\n' \
      "$python_start_output" >&2
    exit 1
  fi
  [[ $(systemctl is-active "stepanel-app-$site-python.service") == active ]] || {
    echo 'previous Python release did not start after disabled-state rollback' >&2
    exit 1
  }
  wait_python_serving || { echo 'disabled-state rollback did not preserve the previous working release' >&2; exit 1; }

  # Concurrent replacements of one site must serialize across unit and
  # service operations; both requests should complete with one healthy unit.
  read -r concurrent_port_a concurrent_port_b < <(python3 - <<'PY'
import socket
ports = []
while len(ports) < 2:
    listener = socket.socket()
    listener.bind(("127.0.0.1", 0))
    port = listener.getsockname()[1]
    listener.close()
    if port not in ports:
        ports.append(port)
print(*ports)
PY
  )
  [[ $concurrent_port_a != "$concurrent_port_b" &&
     $concurrent_port_a != "$python_port" &&
     $concurrent_port_b != "$python_port" &&
     $concurrent_port_a != "$collision_port" &&
     $concurrent_port_b != "$collision_port" ]] || {
    echo 'concurrent Python deployment fixture selected duplicate or occupied ports' >&2
    exit 1
  }
  concurrent_log_a="$work/python-concurrent-a.log"
  concurrent_log_b="$work/python-concurrent-b.log"
  "$appctl" python-apply "$site" "$site_user" "$python_runtime" "$public" stepanel_smoke:app "$concurrent_port_a" 1 >"$concurrent_log_a" 2>&1 &
  concurrent_pid_a=$!
  "$appctl" python-apply "$site" "$site_user" "$python_runtime" "$public" stepanel_smoke:app "$concurrent_port_b" 1 >"$concurrent_log_b" 2>&1 &
  concurrent_pid_b=$!
  concurrent_status_a=0
  concurrent_status_b=0
  wait "$concurrent_pid_a" || concurrent_status_a=$?
  wait "$concurrent_pid_b" || concurrent_status_b=$?
  if (( concurrent_status_a != 0 || concurrent_status_b != 0 )); then
    printf 'concurrent Python deployment A (status %s):\n' "$concurrent_status_a" >&2
    cat "$concurrent_log_a" >&2
    printf 'concurrent Python deployment B (status %s):\n' "$concurrent_status_b" >&2
    cat "$concurrent_log_b" >&2
    exit 1
  fi
  unit_path="/etc/systemd/system/stepanel-app-$site-python.service"
  unit_port=$(sed -n 's/^ExecStart=.*--bind 127\.0\.0\.1:\([0-9][0-9]*\) .*/\1/p' "$unit_path" | head -n 1)
  [[ $unit_port == "$concurrent_port_a" || $unit_port == "$concurrent_port_b" ]] || {
    echo "concurrent Python deployments left an unexpected unit port: $unit_port" >&2
    exit 1
  }
  python_port=$unit_port
  [[ $(systemctl is-active "stepanel-app-$site-python.service") == active ]] || {
    echo 'concurrent Python deployments left the application inactive' >&2
    exit 1
  }
  wait_python_serving || { echo 'concurrent Python deployments did not leave one complete release serving' >&2; exit 1; }

  # Overlap a replacement deployment with an operator restart on the same
  # site. Both operations must serialize across the unit publication and
  # service transition, leaving the requested replacement active and serving.
  restart_overlap_port=$(python3 - <<'PY'
import socket
listener = socket.socket()
listener.bind(("127.0.0.1", 0))
print(listener.getsockname()[1])
listener.close()
PY
  )
  [[ $restart_overlap_port =~ ^[0-9]+$ &&
     $restart_overlap_port != "$python_port" &&
     $restart_overlap_port != "$collision_port" ]] || {
    echo "deployment/restart overlap selected an invalid port: $restart_overlap_port" >&2
    exit 1
  }
  overlap_deploy_log="$work/python-overlap-deploy.log"
  overlap_restart_log="$work/python-overlap-restart.log"
  "$appctl" python-apply "$site" "$site_user" "$python_runtime" "$public" stepanel_smoke:app "$restart_overlap_port" 1 >"$overlap_deploy_log" 2>&1 &
  overlap_deploy_pid=$!
  # python-restart requires the account identity just like python-start. Keep
  # the ownership precondition in this concurrent lifecycle test; omitting it
  # only tests the helper's rejection path and makes the overlap result look
  # like a restart race.
  "$appctl" python-restart "$site" "$site_user" >"$overlap_restart_log" 2>&1 &
  overlap_restart_pid=$!
  overlap_deploy_status=0
  overlap_restart_status=0
  wait "$overlap_deploy_pid" || overlap_deploy_status=$?
  wait "$overlap_restart_pid" || overlap_restart_status=$?
  if (( overlap_deploy_status != 0 || overlap_restart_status != 0 )); then
    printf 'deployment/restart overlap deployment (status %s):\n' "$overlap_deploy_status" >&2
    cat "$overlap_deploy_log" >&2
    printf 'deployment/restart overlap restart (status %s):\n' "$overlap_restart_status" >&2
    cat "$overlap_restart_log" >&2
    exit 1
  fi
  unit_port=$(sed -n 's/^ExecStart=.*--bind 127\.0\.0\.1:\([0-9][0-9]*\) .*/\1/p' "$unit_path" | head -n 1)
  [[ $unit_port == "$restart_overlap_port" ]] || {
    echo "deployment/restart overlap left unexpected unit port: $unit_port" >&2
    exit 1
  }
  python_port=$unit_port
  [[ $(systemctl is-active "stepanel-app-$site-python.service") == active ]] || {
    echo 'overlapping Python deployment and restart left the service inactive' >&2
    exit 1
  }
  wait_python_serving || {
    echo 'overlapping Python deployment and restart did not leave the replacement serving' >&2
    exit 1
  }
  echo 'concurrent Python deployment and restart serialized with the replacement serving'

  kill "$collision_listener_pid" 2>/dev/null || true
  wait "$collision_listener_pid" 2>/dev/null || true
  collision_listener_pid=
  echo 'Python occupied-port replacement failed with diagnostics and preserved the previous working release'

  python_cfg="$python_venv/pyvenv.cfg"
  fake_runtime=3.12; [[ $python_runtime == 3.12 ]] && fake_runtime=3.13
  runuser -u "$site_user" -- python3 - "$python_cfg" "$fake_runtime" <<'PY'
from pathlib import Path
import sys

path = Path(sys.argv[1])
text = path.read_text()
lines = [f"version = {sys.argv[2]}.0" if line.startswith("version = ") else line for line in text.splitlines()]
if not any(line.startswith("version = ") for line in text.splitlines()):
    raise SystemExit("virtualenv configuration has no version field")
path.write_text("\n".join(lines) + "\n")
PY
  "$appctl" python-apply "$site" "$site_user" "$python_runtime" "$public" stepanel_smoke:app "$python_port" 1
  python_runtime_pattern=${python_runtime//./\\.}
  grep -Eq "^version[[:space:]]*=[[:space:]]*${python_runtime_pattern}\\." "$python_cfg" || { echo "Python virtualenv was not rebuilt for $python_runtime" >&2; exit 1; }
  [[ $(systemctl is-active "stepanel-app-$site-python.service") == active ]] || { echo 'Python application did not restart after the runtime change' >&2; exit 1; }
  wait_python_serving || { echo 'Python application did not serve after the runtime change' >&2; exit 1; }
  echo "Python runtime-change smoke passed for $python_runtime"
else
  echo 'Python runtime-change smoke skipped: Python 3.12 and 3.13 are unavailable'
fi

# Once the unit is gone the helper must refuse lifecycle actions.
"$appctl" delete "$site" "$site_user"
[[ ! -e /etc/systemd/system/$unit ]] || { echo "application unit survived delete" >&2; exit 1; }
if output=$("$appctl" start "$site" "$site_user" 2>&1); then
  echo 'start succeeded for an application without a unit' >&2
  exit 1
fi
[[ $output == *'application is not configured'* || $output == *'isolated site user does not exist'* ]] || {
  echo "unexpected start failure: $output" >&2
  exit 1
}

echo 'app lifecycle smoke passed'
