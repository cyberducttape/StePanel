#!/usr/bin/env bash
# Create a site from the node and git templates through the panel API and
# follow each creation job to the deployment it queues: the Node starter must
# be deployed and answering on its port, and the Git site must be activated
# from its repository (or, on a host without project quotas, the deployment
# must be refused for that reason while the created site stays in place).
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'site template smoke must run as root' >&2; exit 1; }
command -v curl >/dev/null || { echo 'site template smoke requires curl' >&2; exit 77; }
command -v python3 >/dev/null || { echo 'site template smoke requires python3' >&2; exit 77; }
command -v systemctl >/dev/null || { echo 'site template smoke requires systemd' >&2; exit 77; }

: "${PANEL:=http://127.0.0.1:8090}"
: "${STEPANEL_ADMIN_USERNAME:=admin}"
lab_dir=$(dirname -- "${BASH_SOURCE[0]}")
. "$lab_dir/test-credentials.sh"
lab_ensure_admin_test_credentials
# shellcheck source=deploy/integrations/stepanel-quota-state.sh
. "$lab_dir/../integrations/stepanel-quota-state.sh"

: "${SITE_TEMPLATE_SMOKE_NODE_SITE:=ci-node-template}"
: "${SITE_TEMPLATE_SMOKE_GIT_SITE:=ci-git-template}"
: "${SITE_TEMPLATE_SMOKE_PORT:=38133}"
: "${SITE_TEMPLATE_SMOKE_REPOSITORY:=https://github.com/octocat/Hello-World.git}"
: "${SITE_TEMPLATE_SMOKE_REF:=master}"
# A file the repository's tree holds, proving the release came from it.
: "${SITE_TEMPLATE_SMOKE_REPOSITORY_FILE:=README}"

node_site=$SITE_TEMPLATE_SMOKE_NODE_SITE
git_site=$SITE_TEMPLATE_SMOKE_GIT_SITE
port=$SITE_TEMPLATE_SMOKE_PORT
appctl=/usr/local/sbin/stepanel-appctl
nvm_dir=/opt/stepanel/.nvm
work=$(mktemp -d)
cookies="$work/cookies.txt"
stub_runtime=0
created_sites=()

# site_location SITE prints "USER DOCROOT" for a created site: a site placed
# in a hosting account (ADR-0007) names both in its root-owned location
# record; a legacy site lives under /var/www/sites with a derived user.
site_location() {
  local site=$1 location="/etc/stepanel/sites/$1/location" user
  if [[ -f $location ]]; then
    user=$(sed -n 's/^user=//p' "$location")
    printf '%s %s\n' "$user" "/home/$user/$(sed -n 's/^directory=//p' "$location")"
  else
    user=$(getent passwd | awk -F: -v home="/var/www/sites/$site" '$6 == home { print $1; exit }')
    printf '%s %s\n' "$user" "/var/www/sites/$site/public"
  fi
}

cleanup() {
  local status=$? site user placed
  for site in "${created_sites[@]}"; do
    read -r user _ < <(site_location "$site") || true
    placed=0
    [[ -f /etc/stepanel/sites/$site/location ]] && placed=1
    if [[ -n $user ]]; then
      "$appctl" delete "$site" "$user" >/dev/null 2>&1 || true
    fi
    /usr/local/sbin/stepanel-sitectl delete "$site" >/dev/null 2>&1 || true
    if (( placed )) && [[ -n $user ]]; then
      /usr/local/sbin/stepanel-userctl unplace "$site" "$user" >/dev/null 2>&1 || true
      /usr/local/sbin/stepanel-userctl account-delete "$user" >/dev/null 2>&1 || true
    fi
  done
  if (( stub_runtime )); then rm -rf -- "$nvm_dir"; fi
  rm -rf -- "$work"
  if (( status != 0 )); then echo "site template smoke failed (status $status)" >&2; fi
  return "$status"
}
diagnose() {
  local status=$?
  systemctl status "stepanel-app-$node_site.service" --no-pager >&2 2>/dev/null || true
  journalctl -u "stepanel-app-$node_site.service" --no-pager -n 60 >&2 2>/dev/null || true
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
[[ -n $session && -n $csrf ]] || { echo 'site template smoke login did not issue session and CSRF cookies' >&2; exit 1; }
cookie_header="stepanel_session=$session; stepanel_csrf=$csrf"

# json_field FILE KEY... prints a nested field of a JSON document, or "".
json_field() {
  python3 - "$@" <<'PY'
import json, sys
try:
    value = json.load(open(sys.argv[1]))
    for key in sys.argv[2:]:
        value = value.get(key, "") if isinstance(value, dict) else ""
except (OSError, ValueError):
    value = ""
print(value if isinstance(value, (str, int)) else "")
PY
}

# wait_job ID LABEL [SECONDS] waits for a durable job to finish, leaves its
# JSON in $work/job.json, and prints its final state.
wait_job() {
  local id=$1 label=$2 limit=${3:-300} state=
  for _ in $(seq 1 "$limit"); do
    curl --silent --show-error --max-time 10 -o "$work/job.json" \
      -H "Cookie: $cookie_header" "$PANEL/api/jobs/$id" || true
    state=$(json_field "$work/job.json" state)
    case $state in
      completed|failed|dead-letter|cancelled) printf '%s\n' "$state"; return 0 ;;
    esac
    sleep 1
  done
  echo "$label job $id did not finish within $limit seconds: $(cat "$work/job.json" 2>/dev/null)" >&2
  return 1
}

# create_from_template BODY LABEL creates a site, waits for its creation job,
# and prints the deployment job the creation queued.
create_from_template() {
  local body=$1 label=$2 status job state deployment
  status=$(curl --silent --show-error --max-time 30 -o "$work/response" -w '%{http_code}' \
    -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" \
    -H 'Content-Type: application/json' --data "$body" "$PANEL/api/sites")
  [[ $status == 202 ]] || { echo "$label site creation returned HTTP $status: $(cat "$work/response")" >&2; return 1; }
  job=$(json_field "$work/response" job_id)
  [[ -n $job ]] || { echo "$label site creation did not return a durable job" >&2; return 1; }
  state=$(wait_job "$job" "$label creation" 300)
  [[ $state == completed ]] || { echo "$label creation job ended as $state: $(cat "$work/job.json")" >&2; return 1; }
  deployment=$(json_field "$work/job.json" output deployment_job_id)
  [[ -n $deployment ]] || { echo "$label creation result names no deployment job: $(cat "$work/job.json")" >&2; return 1; }
  printf '%s\n' "$deployment"
}

# --- Node template ---------------------------------------------------------
# Use the installed Node runtime when the lab has one; otherwise provide a
# stand-in in nvm's layout whose "node" serves the release directory, so the
# deployment is exercised even with STEPANEL_INSTALL_NODE=0.
if [[ -f $nvm_dir/nvm.sh ]]; then
  version=$(find "$nvm_dir/versions/node" -mindepth 1 -maxdepth 1 -type d -name 'v*' -printf '%f\n' 2>/dev/null | sort -V | tail -n 1)
  version=${version#v}
  [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "no installed Node version under $nvm_dir" >&2; exit 1; }
else
  stub_runtime=1
  version=22.0.0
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

node_body=$(python3 - "$node_site" "$version" "$port" <<'PY'
import json, sys
print(json.dumps({"site": sys.argv[1], "template": "node", "domain": sys.argv[1] + ".example.test",
                  "node_version": sys.argv[2], "port": int(sys.argv[3]),
                  "backend": "http://127.0.0.1:" + sys.argv[3]}))
PY
)
created_sites+=("$node_site")
node_deployment=$(create_from_template "$node_body" node)
read -r node_user node_docroot < <(site_location "$node_site")
[[ -n $node_user && -d $node_docroot ]] || { echo "node site has no account or document root: '$node_user' '$node_docroot'" >&2; exit 1; }
for file in package.json server.js; do
  [[ -f $node_docroot/$file ]] || { echo "node site was created without the starter $file" >&2; exit 1; }
done
state=$(wait_job "$node_deployment" 'node deployment' 300)
[[ $state == completed ]] || { echo "node deployment ended as $state: $(cat "$work/job.json")" >&2; exit 1; }
unit="stepanel-app-$node_site.service"
[[ $(systemctl is-active "$unit" || true) == active ]] || { echo "$unit is not active after the template deployment" >&2; exit 1; }
[[ $(systemctl is-enabled "$unit" || true) == enabled ]] || { echo "$unit is not enabled after the template deployment" >&2; exit 1; }
answer=
for _ in $(seq 1 30); do
  answer=$(curl --fail --silent --max-time 2 "http://127.0.0.1:$port/" || true)
  [[ -n $answer ]] && break
  sleep 1
done
[[ -n $answer ]] || { echo "the node template application did not answer on port $port" >&2; exit 1; }
if (( ! stub_runtime )); then
  [[ $answer == 'This application is running.' ]] || { echo "the node starter answered unexpectedly: $answer" >&2; exit 1; }
fi
echo "node template passed: starter deployed and answering on port $port (job $node_deployment)"

# --- Git template ----------------------------------------------------------
# Git deployments need project quotas on the staging filesystem and fail
# closed without them, so only a quota-enabled host can activate the
# release; elsewhere the queued deployment must be refused for that reason.
git_body=$(python3 - "$git_site" "$SITE_TEMPLATE_SMOKE_REPOSITORY" "$SITE_TEMPLATE_SMOKE_REF" <<'PY'
import json, sys
print(json.dumps({"site": sys.argv[1], "template": "git", "repository": sys.argv[2], "ref": sys.argv[3]}))
PY
)
created_sites+=("$git_site")
git_deployment=$(create_from_template "$git_body" git)
read -r _ git_docroot < <(site_location "$git_site")
state=$(wait_job "$git_deployment" 'git deployment' 600)
if stepanel_project_quota_active /var/www >/dev/null 2>&1; then
  [[ $state == completed ]] || { echo "git deployment ended as $state: $(cat "$work/job.json")" >&2; exit 1; }
  [[ -f $git_docroot/$SITE_TEMPLATE_SMOKE_REPOSITORY_FILE ]] || {
    echo "the git template release does not hold the repository's $SITE_TEMPLATE_SMOKE_REPOSITORY_FILE" >&2
    ls -la -- "$git_docroot" >&2 || true
    exit 1
  }
  echo "git template passed: release activated from the repository (job $git_deployment)"
else
  if [[ ${STEPANEL_QUOTA_SMOKE:-0} == 1 ]]; then
    echo 'the quota-enabled smoke host does not report enforced project quotas on /var/www' >&2
    exit 1
  fi
  [[ $state == failed || $state == dead-letter ]] || { echo "git deployment without project quotas ended as $state: $(cat "$work/job.json")" >&2; exit 1; }
  grep -q 'requires enforceable project quotas' "$work/job.json" || { echo "git deployment without project quotas failed for another reason: $(cat "$work/job.json")" >&2; exit 1; }
  [[ -d $git_docroot ]] || { echo 'the git site did not survive its refused deployment' >&2; exit 1; }
  echo "git template passed: created, and its deployment refused without project quotas (job $git_deployment)"
fi
echo 'site template smoke passed'
