#!/usr/bin/env bash
# Generate throwaway administrator credentials for disposable lab processes.
# Values are inherited by child smoke scripts so an installation and all of
# its follow-up probes use the same identity. Callers may pass explicit
# credentials when a multi-process/restart scenario needs a stable identity.
#
# Separate processes that target one disposable host (for example several
# SSH sessions into one VM) cannot inherit the environment. Point each of
# them at the same STEPANEL_LAB_CREDENTIALS_FILE on that host: the first
# process records its identity there (mode 0600, created atomically) and
# later processes reuse it. The secrets never appear on a command line, so
# they stay out of process listings and sudo's journal entries.

lab_new_test_password() {
  python3 -c 'import secrets; print(secrets.token_urlsafe(32))'
}

lab_new_test_totp_secret() {
  python3 -c 'import base64, secrets; print(base64.b32encode(secrets.token_bytes(20)).decode().rstrip("="))'
}

# Reads a credentials file written by lab_write_test_credentials_file. The
# file is parsed, never sourced, and must be a private regular file owned by
# the caller.
lab_read_test_credentials_file() {
  local file=$1 key value password='' totp=''
  if [[ -L $file || ! -f $file ]]; then
    echo "lab credentials file $file is not a regular file" >&2
    return 1
  fi
  if [[ $(stat -c '%u %a' -- "$file") != "$(id -u) 600" ]]; then
    echo "lab credentials file $file must be owned by uid $(id -u) with mode 0600" >&2
    return 1
  fi
  while IFS='=' read -r key value; do
    case $key in
      STEPANEL_ADMIN_PASSWORD) password=$value ;;
      STEPANEL_ADMIN_TOTP_SECRET) totp=$value ;;
      '') ;;
      *) echo "lab credentials file $file has an unexpected entry" >&2; return 1 ;;
    esac
  done < "$file"
  if [[ -z $password || ! $totp =~ ^[A-Z2-7]+$ ]]; then
    echo "lab credentials file $file is incomplete" >&2
    return 1
  fi
  STEPANEL_ADMIN_PASSWORD=$password
  STEPANEL_ADMIN_TOTP_SECRET=$totp
}

# Records the current identity unless the file already exists. Creation is
# atomic: the content is written to a private temporary file and hard-linked
# into place, so a concurrent writer can never leave a partial file and the
# first identity recorded wins.
lab_write_test_credentials_file() {
  local file=$1 dir temp
  if [[ $STEPANEL_ADMIN_PASSWORD == *$'\n'* || $STEPANEL_ADMIN_TOTP_SECRET == *$'\n'* ]]; then
    echo 'lab credentials cannot contain newlines' >&2
    return 1
  fi
  dir=$(dirname -- "$file")
  temp=$(umask 077 && mktemp "$dir/.stepanel-lab-credentials.XXXXXX") || return
  if ! printf 'STEPANEL_ADMIN_PASSWORD=%s\nSTEPANEL_ADMIN_TOTP_SECRET=%s\n' \
      "$STEPANEL_ADMIN_PASSWORD" "$STEPANEL_ADMIN_TOTP_SECRET" > "$temp"; then
    rm -f -- "$temp" # best-effort: the write already failed
    return 1
  fi
  if ! ln -- "$temp" "$file" 2>/dev/null; then
    rm -f -- "$temp"
    [[ -e $file ]] || { echo "could not record lab credentials in $file" >&2; return 1; }
    # Another process recorded an identity first; use that one.
    lab_read_test_credentials_file "$file"
    return
  fi
  rm -f -- "$temp"
}

lab_ensure_admin_test_credentials() {
  local file=${STEPANEL_LAB_CREDENTIALS_FILE:-}
  if [[ -n $file && -z ${STEPANEL_ADMIN_PASSWORD:-} && -z ${STEPANEL_ADMIN_TOTP_SECRET:-} && -e $file ]]; then
    lab_read_test_credentials_file "$file" || return
  fi
  if [[ -z ${STEPANEL_ADMIN_PASSWORD:-} ]]; then
    STEPANEL_ADMIN_PASSWORD=$(lab_new_test_password) || return
  fi
  if [[ -z ${STEPANEL_ADMIN_TOTP_SECRET:-} ]]; then
    STEPANEL_ADMIN_TOTP_SECRET=$(lab_new_test_totp_secret) || return
  fi
  if [[ -n $file && ! -e $file ]]; then
    lab_write_test_credentials_file "$file" || return
  fi
  export STEPANEL_ADMIN_PASSWORD STEPANEL_ADMIN_TOTP_SECRET
}
