#!/usr/bin/env bash
# Generate throwaway administrator credentials for disposable lab processes.
# Values are inherited by child smoke scripts so an installation and all of
# its follow-up probes use the same identity. Callers may pass explicit
# credentials when a multi-process/restart scenario needs a stable identity.

lab_new_test_password() {
  python3 -c 'import secrets; print(secrets.token_urlsafe(32))'
}

lab_new_test_totp_secret() {
  python3 -c 'import base64, secrets; print(base64.b32encode(secrets.token_bytes(20)).decode().rstrip("="))'
}

lab_ensure_admin_test_credentials() {
  if [[ -z ${STEPANEL_ADMIN_PASSWORD:-} ]]; then
    STEPANEL_ADMIN_PASSWORD=$(lab_new_test_password) || return
  fi
  if [[ -z ${STEPANEL_ADMIN_TOTP_SECRET:-} ]]; then
    STEPANEL_ADMIN_TOTP_SECRET=$(lab_new_test_totp_secret) || return
  fi
  export STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET
}
