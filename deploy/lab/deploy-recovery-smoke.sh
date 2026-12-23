#!/usr/bin/env bash
# Exercise a real Git deployment across a SIGKILL during activation. Git
# deployments are durable site operations, so the process killed is the one
# running jobs: the worker service in external worker mode, else the panel.
# On hosts without project quotas, verify instead that the deploy is refused.
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'deploy recovery smoke must run as root' >&2; exit 1; }
. /work/deploy/integrations/stepanel-quota-state.sh
command -v curl >/dev/null || { echo 'deploy recovery smoke requires curl' >&2; exit 77; }
command -v python3 >/dev/null || { echo 'deploy recovery smoke requires python3' >&2; exit 77; }
command -v systemctl >/dev/null || { echo 'deploy recovery smoke requires systemd' >&2; exit 77; }

: "${PANEL:=http://127.0.0.1:8090}"
: "${STEPANEL_ADMIN_USERNAME:=admin}"
. "$(dirname -- "${BASH_SOURCE[0]}")/test-credentials.sh"
lab_ensure_admin_test_credentials

: "${DEPLOY_RECOVERY_SMOKE_SITE:=ci-smoke}"
: "${DEPLOY_KILL_AT:=deploy:activate}"

service=stepanel.service
if systemctl is-enabled --quiet stepanel-worker.service 2>/dev/null; then
  service=stepanel-worker.service
fi
dropin_dir=/run/systemd/system/$service.d
dropin="$dropin_dir/recovery-smoke.conf"
mkdir -p "$dropin_dir"
work=$(mktemp -d)
cookies="$work/cookies.txt"
public="/var/www/sites/$DEPLOY_RECOVERY_SMOKE_SITE/public"
journal_root=/var/www/sites/.stepanel-recovery

cleanup() {
  local status=$?
  systemctl stop "$service" >/dev/null 2>&1 || true
  rm -f -- "$dropin"
  systemctl daemon-reload >/dev/null 2>&1 || true
  timeout --foreground 30s systemctl start "$service" >/dev/null 2>&1 || true
  rm -rf -- "$work"
  if (( status != 0 )); then
    echo "deploy recovery smoke failed (status $status)" >&2
  fi
  return "$status"
}
trap cleanup EXIT

[[ -d $public ]] || { echo "deploy smoke site does not exist: $public" >&2; exit 1; }
printf '%s\n' 'original release survives interrupted deployment' > "$public/deploy-recovery-marker.txt"
/usr/local/sbin/stepanel-sitectl seal "$DEPLOY_RECOVERY_SMOKE_SITE"

# The preceding account suspension drill uses the same disposable TOTP
# identity. Wait for the next counter before logging in so replay protection
# does not reject this independent deploy test.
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
[[ -n $session && -n $csrf ]] || { echo 'deploy recovery login did not issue session and CSRF cookies' >&2; exit 1; }
cookie_header="stepanel_session=$session; stepanel_csrf=$csrf"

git_deploy_request() {
  python3 - "$DEPLOY_RECOVERY_SMOKE_SITE" <<'PY'
import json, sys
print(json.dumps({"site": sys.argv[1], "repository": "https://github.com/octocat/Hello-World.git", "ref": "master"}))
PY
}

# Git deployments need project quotas on the staging filesystem and fail
# closed without them. Hosts without project quotas (the Docker install
# matrix) verify that refusal; the quota-enabled host runs the kill drill.
project_quota_error=
if ! project_quota_error=$(stepanel_project_quota_active /var/www 2>&1); then
  if [[ ${STEPANEL_QUOTA_SMOKE:-0} == 1 ]]; then
    echo "the quota-enabled smoke host does not report enforced project quotas on /var/www: $project_quota_error" >&2
    exit 1
  fi
  queued=$(curl --silent --show-error --max-time 120 -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" \
    -H 'Content-Type: application/json' --data "$(git_deploy_request)" "$PANEL/api/sites/git-deploy" || true)
  job_id=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("job_id", ""))' "$queued" 2>/dev/null || true)
  [[ -n $job_id ]] || { echo "Git deploy request did not return a durable job: $queued" >&2; exit 1; }
  state=
  for _ in $(seq 1 120); do
    job=$(curl --silent --max-time 10 -H "Cookie: $cookie_header" "$PANEL/api/jobs/$job_id" || true)
    state=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("state", ""))' "$job" 2>/dev/null || true)
    [[ $state == dead-letter || $state == failed || $state == completed || $state == cancelled ]] && break
    sleep 1
  done
  [[ $state == dead-letter || $state == failed ]] || { echo "Git deploy without project quotas ended as '$state': $job" >&2; exit 1; }
  grep -q 'requires enforceable project quotas' <<< "$job" || { echo "Git deploy without project quotas failed for another reason: $job" >&2; exit 1; }
  grep -Fx 'original release survives interrupted deployment' "$public/deploy-recovery-marker.txt" >/dev/null
  echo 'deploy recovery smoke passed (no project quotas: Git deployment was refused and the live site is unchanged)'
  exit 0
fi

printf '%s\n' '[Service]' "Environment=STEPANEL_KILL_AT=$DEPLOY_KILL_AT" > "$dropin"
systemctl daemon-reload
systemctl restart "$service"
for _ in $(seq 1 60); do
  if systemctl is-active --quiet "$service" && \
     curl --fail --silent --max-time 2 "$PANEL/readyz" >/dev/null; then
    break
  fi
  sleep 1
done
curl --fail --silent --show-error --max-time 10 "$PANEL/readyz" >/dev/null
before=$(systemctl show "$service" -p MainPID --value)
[[ "$before" =~ ^[1-9][0-9]*$ ]] || { echo "could not determine $service PID: $before" >&2; exit 1; }

set +e
queued=$(curl --silent --show-error --max-time 120 \
  -H "Cookie: $cookie_header" \
  -H "X-CSRF-Token: $csrf" \
  -H 'Content-Type: application/json' \
  --data "$(git_deploy_request)" \
  "$PANEL/api/sites/git-deploy")
set -e
job_id=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("job_id", ""))' "$queued" 2>/dev/null || true)
[[ -n $job_id ]] || { echo "Git deploy request did not return a durable job: $queued" >&2; exit 1; }

killed=0
job_status=
for _ in $(seq 1 120); do
  current=$(systemctl show "$service" -p MainPID --value)
  if [[ "$current" =~ ^[1-9][0-9]*$ && "$current" != "$before" ]]; then
    killed=1
    break
  fi
  job_status=$(curl --silent --max-time 10 -H "Cookie: $cookie_header" "$PANEL/api/jobs/$job_id" || true)
  job_state=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("state", ""))' "$job_status" 2>/dev/null || true)
  case $job_state in
    failed|dead-letter|completed|cancelled)
      echo "Git deploy job $job_id reached terminal state '$job_state' before the injected activation kill: $job_status" >&2
      if grep -q 'insufficient capacity' <<< "$job_status"; then
        echo 'capacity diagnostics:' >&2
        df -B1 /var/www /var/lib/ste-panel >&2 || true
        python3 -I - /var/lib/ste-panel/stepanel-control.db >&2 <<'PY' || true
import sqlite3, sys
db = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
for row in db.execute("SELECT workflow, device, bytes, staging_path, owner_pid, created_at FROM capacity_reservations"):
    print("reservation:", row)
PY
        journalctl -u stepanel -u stepanel-worker --since '-15 min' --no-pager -q | grep -E 'admission refused|insufficient free space' | tail -5 >&2 || true
      fi
      exit 1
      ;;
  esac
  sleep 1
done
(( killed )) || { echo "$service PID never changed; deploy activation kill boundary was not observed (job $job_id: ${job_status:-status unavailable})" >&2; exit 1; }

systemctl stop "$service" || true
rm -f -- "$dropin"
systemctl daemon-reload
systemctl start "$service"
for _ in $(seq 1 120); do
  if systemctl is-active --quiet "$service" && \
     curl --fail --silent --max-time 2 "$PANEL/readyz" >/dev/null; then
    break
  fi
  sleep 1
done
curl --fail --silent --show-error --max-time 10 "$PANEL/readyz" >/dev/null
# The interrupted job is reclaimed once its lease expires; the worker repairs
# the site and reports the operation as interrupted instead of repeating it.
if [[ -n $job_id ]]; then
  state=
  for _ in $(seq 1 300); do
    job=$(curl --silent --max-time 10 -H "Cookie: $cookie_header" "$PANEL/api/jobs/$job_id" || true)
    state=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("state", ""))' "$job" 2>/dev/null || true)
    [[ $state == dead-letter || $state == failed || $state == completed || $state == cancelled ]] && break
    sleep 1
  done
  [[ $state == dead-letter || $state == failed ]] || { echo "interrupted deployment job ended as '$state': $job" >&2; exit 1; }
  grep -q 'interrupted' <<< "$job" || { echo "interrupted deployment job does not say so: $job" >&2; exit 1; }
fi
grep -Fx 'original release survives interrupted deployment' "$public/deploy-recovery-marker.txt" >/dev/null
if find "$journal_root" -maxdepth 1 -type f -name 'release-activation-*.json' -print -quit 2>/dev/null | grep -q .; then
  echo 'release activation journal remains after startup recovery' >&2
  exit 1
fi

echo "interrupted deploy recovery passed ($service was killed at $DEPLOY_KILL_AT and original site content was restored)"

# Prove a normal Git activation works after recovery as well. On SELinux hosts,
# this exercises the label transition from the service-created staging tree to
# the live document root instead of relabeling the test fixture ourselves.
set +e
followup_queued=$(curl --silent --show-error --max-time 120 \
  -H "Cookie: $cookie_header" \
  -H "X-CSRF-Token: $csrf" \
  -H 'Content-Type: application/json' \
  --data "$(git_deploy_request)" \
  "$PANEL/api/sites/git-deploy")
followup_request_status=$?
set -e
(( followup_request_status == 0 )) || {
  echo "follow-up Git deployment request failed (curl status $followup_request_status)" >&2
  exit 1
}
followup_job_id=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("job_id", ""))' \
  "$followup_queued" 2>/dev/null || true)
[[ -n $followup_job_id ]] || {
  echo "follow-up Git deployment did not return a durable job: $followup_queued" >&2
  exit 1
}
followup_state=
followup_job=
for _ in $(seq 1 300); do
  followup_job=$(curl --silent --max-time 10 -H "Cookie: $cookie_header" \
    "$PANEL/api/jobs/$followup_job_id" || true)
  followup_state=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("state", ""))' \
    "$followup_job" 2>/dev/null || true)
  case $followup_state in
    completed) break ;;
    failed|dead-letter|cancelled)
      echo "follow-up Git deployment ended as '$followup_state': $followup_job" >&2
      exit 1
      ;;
  esac
  sleep 1
done
[[ $followup_state == completed ]] || {
  echo "follow-up Git deployment did not complete within 300 seconds: ${followup_job:-status unavailable}" >&2
  exit 1
}
[[ ! -e $public/deploy-recovery-marker.txt ]] || {
  echo 'follow-up Git deployment completed without replacing the recovered release' >&2
  exit 1
}
deployed_file=$(find "$public" -maxdepth 3 -type f -print -quit)
[[ -n $deployed_file ]] || { echo 'successful Git deployment published no regular files' >&2; exit 1; }
if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled; then
  command -v getenforce >/dev/null 2>&1 || { echo 'Git deployment SELinux smoke requires getenforce' >&2; exit 77; }
  [[ $(getenforce) == Enforcing ]] || { echo 'Git deployment SELinux smoke requires SELinux enforcing mode' >&2; exit 1; }
  command -v matchpathcon >/dev/null 2>&1 || { echo 'Git deployment SELinux smoke requires matchpathcon' >&2; exit 77; }
  inspected=0
  while IFS= read -r -d '' deployed_file; do
    matchpathcon -V "$deployed_file" >/dev/null || {
      echo "Git-deployed file has an invalid SELinux label: $deployed_file" >&2
      exit 1
    }
    inspected=$((inspected + 1))
  done < <(find "$public" -type f -print0)
  (( inspected > 0 )) || { echo 'Git deployment SELinux smoke inspected no files' >&2; exit 1; }
  echo "Git deployment SELinux labels passed in enforcing mode ($inspected files)"
else
  echo 'Git deployment SELinux label check not applicable: SELinux is not enabled'
fi
echo "follow-up Git deployment passed after recovery (job $followup_job_id)"

# Deploy again. The follow-up release was sealed after activation, and the
# panel must still be able to move a sealed document root aside: sealing used
# to reset the panel's ACL mask, so every second activation of a site failed
# with "permission denied". The document root must be a different directory
# afterwards, proving the new release was swapped in.
public_inode_before=$(stat -c %i -- "$public")
second_queued=$(curl --silent --show-error --max-time 120 -H "Cookie: $cookie_header" -H "X-CSRF-Token: $csrf" \
  -H 'Content-Type: application/json' --data "$(git_deploy_request)" "$PANEL/api/sites/git-deploy" || true)
second_job_id=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("job_id", ""))' "$second_queued" 2>/dev/null || true)
[[ -n $second_job_id ]] || { echo "second consecutive Git deployment did not return a durable job: $second_queued" >&2; exit 1; }
second_state=
for _ in $(seq 1 300); do
  second_job=$(curl --silent --max-time 10 -H "Cookie: $cookie_header" "$PANEL/api/jobs/$second_job_id" || true)
  second_state=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1]).get("state", ""))' "$second_job" 2>/dev/null || true)
  case $second_state in
    completed) break ;;
    failed|dead-letter|cancelled)
      echo "second consecutive Git deployment ended as '$second_state': $second_job" >&2
      getfacl -cp -- "$public" >&2 || true
      exit 1
      ;;
  esac
  sleep 1
done
[[ $second_state == completed ]] || { echo "second consecutive Git deployment did not complete within 300 seconds: ${second_job:-status unavailable}" >&2; exit 1; }
[[ $(stat -c %i -- "$public") != "$public_inode_before" ]] || { echo 'second consecutive Git deployment did not activate a new release' >&2; exit 1; }
echo "second consecutive Git deployment passed (job $second_job_id)"
