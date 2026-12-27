#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
source_file=$(mktemp)
work=$(mktemp -d)
trap 'rm -f -- "$source_file"; rm -rf -- "$work"' EXIT
sed -n '/^admin_login_jar() {$/,/^upgrade_backup_schedule_cookies=/p' \
  "$root/deploy/lab/upgrade-smoke.sh" | sed '$d' > "$source_file"
[[ -s $source_file ]] || { echo 'could not extract admin login helper' >&2; exit 1; }
# shellcheck disable=SC1090
source "$source_file"

export STEPANEL_ADMIN_USERNAME=admin
export STEPANEL_ADMIN_PASSWORD='test-password-must-not-be-logged'
export STEPANEL_ADMIN_TOTP_SECRET=JBSWY3DPEHPK3PXP
CURL_STATUS=503
CURL_RESPONSE_BODY='{"error_code":"security_audit_unavailable","error":"Sign in is temporarily unavailable.","request_id":"support-123","retry_after_seconds":60}'
wait_ready() { :; }
sleep() { :; }
curl() {
  if [[ " $* " == *' -L '* ]]; then
    printf '%s\nSTEPANEL_HTTP_STATUS=%s' "$CURL_RESPONSE_BODY" "$CURL_STATUS"
  fi
}

fail() { echo "FAIL: $*" >&2; exit 1; }

if output=$(admin_login_jar "$work/cookies" 2>&1); then
  fail 'HTTP 503 login was accepted'
fi
grep -Fq 'HTTP 503' <<<"$output" || fail 'login failure omitted HTTP status'
grep -Fq 'security_audit_unavailable' <<<"$output" || fail 'login failure omitted the structured error code'
grep -Fq 'support-123' <<<"$output" || fail 'login failure omitted its support reference'
if grep -Fq 'test-password-must-not-be-logged' <<<"$output"; then
  fail 'login diagnostics exposed the submitted password'
fi
echo 'ok: structured login 503 diagnostics identify the failure without credentials'

CURL_RESPONSE_BODY='<html>private response body</html>'
if output=$(admin_login_jar "$work/cookies" 2>&1); then
  fail 'unstructured HTTP 503 login was accepted'
fi
grep -Fq 'HTTP 503' <<<"$output" || fail 'unstructured login failure omitted HTTP status'
if grep -Fq 'private response body' <<<"$output"; then
  fail 'unstructured login response body was dumped into diagnostics'
fi
echo 'ok: unstructured login failures report status without dumping response bodies'
