#!/usr/bin/env bash
# Exercise the customer path of hosting accounts (ADR-0007) on an installed
# host with user quotas on /home: an administrator provisions a customer, the
# customer signs in with MFA and creates a site, which must land in the
# customer's own account at /home/USER/public_html, owned by the account
# user, under the plan's account quota. The customer then lists the account
# and writes a file through the file manager, which runs as the account user.
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'customer site smoke must run as root' >&2; exit 1; }
command -v curl >/dev/null || { echo 'customer site smoke requires curl' >&2; exit 77; }
command -v python3 >/dev/null || { echo 'customer site smoke requires python3' >&2; exit 77; }
command -v quota >/dev/null || { echo 'customer site smoke requires quota tools' >&2; exit 77; }

: "${PANEL:=http://127.0.0.1:8090}"
: "${STEPANEL_ADMIN_USERNAME:=admin}"
. "$(dirname -- "${BASH_SOURCE[0]}")/test-credentials.sh"
lab_ensure_admin_test_credentials

customer=cismokecust
customer_password=$(lab_new_test_password)
customer_secret=$(lab_new_test_totp_secret)
site=ci-cust-main
work=$(mktemp -d)
inode_probe_dir="/home/$customer/.stepanel-inode-quota-probe"
inode_probe_created=0
inode_quota_override=0
cleanup() {
  set +e
  if (( inode_probe_created )); then rm -rf -- "$inode_probe_dir"; fi
  if (( inode_quota_override )); then
    /usr/local/sbin/stepanel-userctl account-quota "$customer" 10240 200000 >/dev/null 2>&1
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
fail() { echo "customer site smoke: $*" >&2; cat "$work/response" >&2 2>/dev/null || true; exit 1; }

totp() {
  python3 - "$1" <<'PY'
import base64, hashlib, hmac, struct, sys, time
secret = sys.argv[1].strip().upper()
secret += "=" * ((8 - len(secret) % 8) % 8)
key = base64.b32decode(secret)
digest = hmac.new(key, struct.pack(">Q", int(time.time()) // 30), hashlib.sha1).digest()
offset = digest[-1] & 0x0f
print(f"{(struct.unpack('>I', digest[offset:offset + 4])[0] & 0x7fffffff) % 1000000:06d}")
PY
}

# login USER PASSWORD SECRET JAR prints "session; csrf" cookie header and csrf.
login() {
  local jar=$4
  curl --fail --silent --show-error --max-time 10 -c "$jar" "$PANEL/login" >/dev/null
  curl --fail --silent --show-error --max-time 10 -L -b "$jar" -c "$jar" \
    --data-urlencode "username=$1" --data-urlencode "password=$2" \
    --data-urlencode "totp=$(totp "$3")" "$PANEL/login" >/dev/null
  awk '$6 == "stepanel_session" {s=$7} $6 == "stepanel_csrf" {c=$7} END {if (s && c) print "stepanel_session=" s "; stepanel_csrf=" c "\t" c}' "$jar"
}

# api COOKIE CSRF METHOD PATH [BODY] prints the status; the body is in $work/response.
api() {
  local args=(--silent --show-error --max-time 60 -o "$work/response" -w '%{http_code}' -H "Cookie: $1" -H "X-CSRF-Token: $2" -X "$3")
  if [[ $# -ge 5 ]]; then args+=(-H 'Content-Type: application/json' --data "$5"); fi
  curl "${args[@]}" "$PANEL$4"
}
# json KEY... prints a value from the last response, indexing lists by number.
json() {
  python3 - "$work/response" "$@" <<'PY'
import json, sys
value = json.load(open(sys.argv[1]))
for key in sys.argv[2:]:
    value = value[int(key)] if isinstance(value, list) else value[key]
print(value)
PY
}

# Earlier drills log in as the administrator; wait for an unused TOTP counter.
sleep $((31 - $(date +%s) % 30))
IFS=$'\t' read -r admin_cookie admin_csrf < <(login "$STEPANEL_ADMIN_USERNAME" "$STEPANEL_ADMIN_PASSWORD" "$STEPANEL_ADMIN_TOTP_SECRET" "$work/admin.jar")
[[ -n ${admin_cookie:-} ]] || fail 'administrator login did not issue session cookies'

status=$(api "$admin_cookie" "$admin_csrf" POST /api/accounts "{\"username\":\"$customer\",\"password\":\"$customer_password\",\"totp_secret\":\"$customer_secret\",\"plan\":\"starter\",\"sites\":[]}")
[[ $status == 201 ]] || fail "customer provisioning returned HTTP $status"

IFS=$'\t' read -r cookie csrf < <(login "$customer" "$customer_password" "$customer_secret" "$work/customer.jar")
[[ -n ${cookie:-} ]] || fail 'customer login did not issue session cookies'

status=$(api "$cookie" "$csrf" POST /api/sites "{\"site\":\"$site\",\"template\":\"php\"}")
[[ $status == 202 ]] || fail "customer site creation returned HTTP $status"
job=$(json job_id)
state=
for _ in $(seq 1 180); do
  status=$(api "$cookie" "$csrf" GET "/api/jobs/$job")
  [[ $status == 200 ]] && state=$(json state)
  case $state in
    completed) break ;;
    failed|dead-letter|cancelled) fail "customer site creation ended in $state" ;;
  esac
  sleep 1
done
if [[ $state != completed ]]; then
  # The customer cannot read the job until the site is assigned to them, so
  # report what the administrator sees.
  api "$admin_cookie" "$admin_csrf" GET "/api/jobs/$job" >/dev/null || true
  echo "customer site creation job $job as seen by the administrator: $(head -c 2000 "$work/response" 2>/dev/null)" >&2
  fail "customer site creation did not complete (last customer state '${state:-none}', HTTP $status)"
fi

# The site is the main site of the customer's own account.
location="/etc/stepanel/sites/$site/location"
[[ -f $location ]] || fail 'customer site has no root-owned location record'
[[ $(sed -n 's/^user=//p' "$location") == "$customer" && $(sed -n 's/^directory=//p' "$location") == public_html ]] || fail "customer site is placed elsewhere: $(tr '\n' ' ' < "$location")"
docroot="/home/$customer/public_html"
[[ -d $docroot && $(stat -c %U "$docroot") == "$customer" ]] || fail "$docroot is missing or not owned by $customer"
[[ ! -e /var/www/sites/$site ]] || fail 'customer site was also created in the legacy layout'

# The starter plan's disk limit is the account's user quota on /home.
want_blocks=$(( 10240 * 1024 ))
quota -w -u "$customer" 2>/dev/null | grep -q " $want_blocks " || fail "account quota is not the starter plan limit: $(quota -w -u "$customer" 2>&1)"
quota_state=$(/usr/local/sbin/stepanel-userctl account-quota-usage "$customer") || fail 'could not inspect the customer filesystem quota'
IFS=$'\t' read -r quota_record quota_mount _ _ _ inode_limit <<<"$quota_state"
[[ $quota_record == quota_usage && -n $quota_mount && $inode_limit == 200000 ]] || fail "customer inode quota is not the Starter plan limit: $quota_state"

# Exercise actual inode enforcement without allocating file contents. Lower
# only this disposable customer to a small inode limit, require the kernel's
# EDQUOT result, then remove the fixture and restore the plan's configured
# quota before the rest of the customer smoke continues.
[[ ! -e $inode_probe_dir && ! -L $inode_probe_dir ]] || fail 'inode quota fixture path already exists'
/usr/local/sbin/stepanel-userctl account-quota "$customer" 10240 1000 >/dev/null || fail 'could not apply the temporary inode quota'
inode_quota_override=1
mkdir -m 0700 -- "$inode_probe_dir" || fail 'could not create the inode quota fixture directory'
inode_probe_created=1
chown -- "$customer:$customer" "$inode_probe_dir" || fail 'could not assign the inode quota fixture to the customer'
if ! runuser -u "$customer" -- python3 - "$inode_probe_dir" <<'PY'
import errno
import os
import sys

root = sys.argv[1]
for index in range(2000):
    path = os.path.join(root, f"inode-{index:04d}")
    try:
        fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    except OSError as error:
        if error.errno == errno.EDQUOT:
            if index == 0:
                print("inode quota was already exhausted before the fixture created a file", file=sys.stderr)
                raise SystemExit(3)
            print(f"inode quota rejected file creation with EDQUOT after {index} files")
            raise SystemExit(0)
        print(f"inode creation failed for a reason other than EDQUOT: errno={error.errno}: {error}", file=sys.stderr)
        raise SystemExit(2)
    os.close(fd)
print("inode quota allowed 2,000 files under a 1,000-inode limit", file=sys.stderr)
raise SystemExit(1)
PY
then
  fail 'account inode quota did not enforce the 1,000-inode limit with EDQUOT'
fi
quota_state=$(/usr/local/sbin/stepanel-userctl account-quota-usage "$customer") || fail 'could not inspect inode quota after rejection'
IFS=$'\t' read -r quota_record quota_mount _ _ inodes_used inode_limit <<<"$quota_state"
[[ $quota_record == quota_usage && $inode_limit == 1000 && $inodes_used -le 1000 ]] || fail "inode quota usage did not match the enforced limit: $quota_state"
rm -rf -- "$inode_probe_dir"
inode_probe_created=0
/usr/local/sbin/stepanel-userctl account-quota "$customer" 10240 200000 >/dev/null || fail 'could not restore the Starter plan inode quota'
inode_quota_override=0
quota_state=$(/usr/local/sbin/stepanel-userctl account-quota-usage "$customer") || fail 'could not verify restored inode quota'
[[ ${quota_state##*$'\t'} == 200000 ]] || fail "Starter plan inode limit was not restored: $quota_state"

status=$(api "$cookie" "$csrf" GET /api/account/hosting)
[[ $status == 200 && $(json unix_user) == "$customer" && $(json sites 0 doc_root) == "$docroot" ]] || fail 'account summary does not report the placed site'

broker_pid=$(systemctl show --property=MainPID --value stepanel-root-broker.service 2>/dev/null || true)
if [[ $broker_pid =~ ^[1-9][0-9]*$ && -r /proc/$broker_pid/status ]]; then
  cap_eff=$(awk '$1 == "CapEff:" { print $2 }' "/proc/$broker_pid/status")
  [[ $cap_eff =~ ^[[:xdigit:]]+$ ]] || fail 'could not inspect root-broker effective capabilities'
  (( (16#$cap_eff & (1 << 7)) != 0 )) || fail 'root broker lacks effective CAP_SETUID required for customer file operations'
else
  fail 'could not inspect root-broker process capabilities'
fi

status=$(curl --silent --show-error --max-time 30 -o "$work/response" -w '%{http_code}' -X PUT \
  -H "Cookie: $cookie" -H "X-CSRF-Token: $csrf" -H 'If-None-Match: *' --data-binary 'customer smoke' \
  "$PANEL/api/sites/files/$site/content?path=smoke.txt")
if [[ $status != 200 ]]; then
  echo 'customer file-manager broker diagnostics:' >&2
  getent passwd "$customer" >&2 || true
  id "$customer" >&2 || true
  broker_pid=$(systemctl show --property=MainPID --value stepanel-root-broker.service 2>/dev/null || true)
  systemctl show stepanel-root-broker.service \
    --property=User --property=Group --property=CapabilityBoundingSet \
    --property=NoNewPrivileges --property=RestrictNamespaces \
    --property=SystemCallFilter >&2 || true
  if [[ $broker_pid =~ ^[1-9][0-9]*$ && -r /proc/$broker_pid/status ]]; then
    grep -E '^(Uid|Gid|Cap(Inh|Prm|Eff|Bnd)|NoNewPrivs|Seccomp):' \
      "/proc/$broker_pid/status" >&2 || true
  fi
  echo 'direct root runuser probe:' >&2
  runuser -u "$customer" -- id >&2 || true
  fail "file manager write returned HTTP $status"
fi
[[ $(cat "$docroot/smoke.txt") == 'customer smoke' && $(stat -c %U "$docroot/smoke.txt") == "$customer" ]] || fail 'file manager write did not run as the account user'

echo "customer site smoke passed (site $site in /home/$customer, starter quota enforced)"
