#!/usr/bin/env bash

# secure_install_settings_file promotes an operator or setup-generated
# settings file to root:root 0600. Validation and the ownership/permission
# change act on one descriptor opened with O_NOFOLLOW, so the path cannot be
# swapped for a symlink or another file between the check and the change.
# INSTALL_SETTINGS_TARGET_UID exists only so tests can run unprivileged.
secure_install_settings_file() {
  local file=$1 expected_snapshot=${2:-} check_snapshot=0
  (($# < 2)) || check_snapshot=1
  [[ -f $file && ! -L $file ]] || {
    echo "$file must be a regular, non-symlink settings file." >&2
    return 1
  }
  command -v python3 >/dev/null 2>&1 || {
    echo "python3 is required to secure the installer settings file." >&2
    return 1
  }
  python3 -I - "$file" "${SUDO_UID:-0}" "${INSTALL_SETTINGS_TARGET_UID:-0}" "$expected_snapshot" "$check_snapshot" <<'PY'
import base64, os, stat, sys
path, invoking_uid, target_uid, expected_snapshot, check_snapshot = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4], sys.argv[5] == "1"
try:
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC)
except OSError as exc:
    sys.exit(f"{path} must be a regular, non-symlink settings file: {exc.strerror}")
try:
    info = os.fstat(fd)
    if not stat.S_ISREG(info.st_mode):
        sys.exit(f"{path} must be a regular, non-symlink settings file.")
    if info.st_uid not in (0, invoking_uid, target_uid) or info.st_mode & 0o077 or info.st_nlink != 1:
        sys.exit(f"{path} must be owned by root or the sudo user, private (mode 0600), and have one link.")
    if check_snapshot:
        data = bytearray()
        while len(data) <= 65536:
            chunk = os.read(fd, min(65536, 65537 - len(data)))
            if not chunk:
                break
            data.extend(chunk)
        if len(data) > 65536 or base64.b64encode(data).decode("ascii") != expected_snapshot:
            sys.exit(f"{path} changed after it was read; rerun the installer to review the current settings.")
    try:
        os.fchown(fd, target_uid, target_uid)
        os.fchmod(fd, 0o600)
    except OSError as exc:
        sys.exit(f"could not secure {path}: {exc.strerror}")
finally:
    os.close(fd)
PY
}

# Validate a setup file without changing its ownership or mode. The file is
# opened without following symlinks and its metadata is checked on that fd.
validate_settings_file() {
  local file=$1
  read_settings_snapshot "$file" "${SUDO_UID:-0}" >/dev/null
}

# Read a stable, private settings snapshot from one no-follow descriptor and
# return it base64 encoded so shell parsing does not lose trailing newlines.
read_settings_snapshot() {
  local file=$1 invoking_uid=${2:-${SUDO_UID:-0}}
  python3 -I - "$file" "$invoking_uid" <<'PY'
import base64, os, stat, sys
path, invoking_uid = sys.argv[1], int(sys.argv[2])
try:
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC)
except OSError as exc:
    sys.exit(f"{path} must be a regular, non-symlink settings file: {exc.strerror}")
try:
    info = os.fstat(fd)
    if not stat.S_ISREG(info.st_mode):
        sys.exit(f"{path} must be a regular, non-symlink settings file.")
    if info.st_uid not in (0, invoking_uid) or info.st_mode & 0o077 or info.st_nlink != 1:
        sys.exit(f"{path} must be owned by root or the sudo user, private (mode 0600), and have one link.")
    if info.st_size > 65536:
        sys.exit(f"{path} exceeds the 64 KiB installer settings limit.")
    data = bytearray()
    while len(data) <= 65536:
        chunk = os.read(fd, min(65536, 65537 - len(data)))
        if not chunk:
            break
        data.extend(chunk)
    if len(data) > 65536 or b"\0" in data:
        sys.exit(f"{path} is too large or contains a NUL byte.")
    sys.stdout.write(base64.b64encode(data).decode("ascii"))
finally:
    os.close(fd)
PY
}

# Load a previously validated base64 snapshot while preserving the existing
# environment-over-file precedence.
load_env_snapshot() {
  local snapshot=$1 source_name=${2:-settings file} key encoded value character closed
  while IFS='=' read -r key encoded || [[ -n ${key:-}${encoded:-} ]]; do
    [[ -n $key && $key != \#* ]] || continue
    [[ ( $key =~ ^STEPANEL_[A-Z0-9_]+$ || $key == RCLONE_CONFIG ) && $encoded == \"* ]] || { echo "$source_name contains an unsupported entry." >&2; exit 1; }
    encoded=${encoded:1}
    value=
    closed=0
    while [[ -n $encoded ]]; do
      character=${encoded:0:1}
      encoded=${encoded:1}
      if [[ $character == '"' ]]; then
        [[ -z $encoded ]] || { echo "$source_name contains trailing characters after a quoted value." >&2; exit 1; }
        closed=1
        break
      fi
      if [[ $character == '\\' ]]; then
        [[ -n $encoded ]] || { echo "$source_name contains an invalid escape." >&2; exit 1; }
        character=${encoded:0:1}
        [[ $character == '\\' || $character == '"' ]] || { echo "$source_name contains an unsupported escape." >&2; exit 1; }
        encoded=${encoded:1}
      fi
      value+=$character
    done
    (( closed == 1 )) || { echo "$source_name contains an unterminated quoted value." >&2; exit 1; }
    [[ -v $key ]] && continue
    printf -v "$key" '%s' "$value"
    export "${key?}"
  done < <(python3 - "$snapshot" <<'PY'
import base64, sys
sys.stdout.buffer.write(base64.b64decode(sys.argv[1], validate=True))
PY
)
}

print_install_settings_reuse_command() {
  local config_file=$1 installer=${2:-./install.sh}
  printf 'install later with: sudo %q --config %q\n' "$installer" "$config_file"
}

print_install_failed_attempt_recovery() {
  local config_file=${1:-} installer=${2:-./install.sh}
  printf '  This attempt will stop before commit. Review the recovery journal and repair any host changes as described in docs/INSTALLER_RECOVERY.md.\n' >&2
  printf '  Then acknowledge that review before retrying:\n' >&2
  printf '    sudo stepanelctl install acknowledge-recovery\n' >&2
  if [[ -n $config_file ]]; then
    printf '  Reuse the saved answers to retry without repeating the setup questions:\n' >&2
    print_install_settings_reuse_command "$config_file" "$installer" >&2
  else
    printf '  Rerun the installer with the corrected settings:\n' >&2
    printf '    sudo %q\n' "$installer" >&2
  fi
}

# load_env_file reads KEY="value" settings (only \\ and \" escapes) from a
# root-owned file that is not group/world-writable. Variables already set in
# the environment win, so explicit overrides keep working. With "private",
# the file must also not be group/world-readable, as it holds secrets.
load_env_file() {
  local file=$1 visibility=${2:-} owner mode key encoded value character closed
  [[ -f $file && ! -L $file ]] || { echo "$file must be a regular file." >&2; exit 1; }
  owner=$(stat -c %u "$file")
  mode=$(stat -c %a "$file")
  [[ $owner == 0 && $mode =~ ^[0-7]{3,4}$ && $(( 8#$mode & 022 )) == 0 ]] || { echo "$file must be root-owned and not group/world-writable." >&2; exit 1; }
  if [[ $visibility == private ]] && (( 8#$mode & 077 )); then
    echo "$file holds secrets and must not be readable by other users (chmod 600 $file)." >&2; exit 1
  fi
  while IFS='=' read -r key encoded || [[ -n ${key:-}${encoded:-} ]]; do
    [[ -n $key && $key != \#* ]] || continue
    [[ ( $key =~ ^STEPANEL_[A-Z0-9_]+$ || $key == RCLONE_CONFIG ) && $encoded == \"* ]] || { echo "$file contains an unsupported entry." >&2; exit 1; }
    encoded=${encoded:1}
    value=
    closed=0
    while [[ -n $encoded ]]; do
      character=${encoded:0:1}
      encoded=${encoded:1}
      if [[ $character == '"' ]]; then
        [[ -z $encoded ]] || { echo "$file contains trailing characters after a quoted value." >&2; exit 1; }
        closed=1
        break
      fi
      if [[ $character == '\' ]]; then
        [[ -n $encoded ]] || { echo "$file contains an invalid escape." >&2; exit 1; }
        character=${encoded:0:1}
        [[ $character == '\' || $character == '"' ]] || { echo "$file contains an unsupported escape." >&2; exit 1; }
        encoded=${encoded:1}
      fi
      value+=$character
    done
    (( closed == 1 )) || { echo "$file contains an unterminated quoted value." >&2; exit 1; }
    [[ -v $key ]] && continue
    printf -v "$key" '%s' "$value"
    export "${key?}"
  done < "$file"
}

# install_env_ensure_runtime_key FILE NAME VALUE [EXPECTED_UID] adds one
# generated runtime key to a historical installation before a candidate
# binary can replace the running release. The caller must have snapshotted
# FILE in the installer transaction before calling this.
install_env_ensure_runtime_key() {
  local file=$1 name=$2 key=$3 expected_uid=${4:-0} owner mode count escaped temp parent
  [[ $name =~ ^STEPANEL_[A-Z0-9_]+$ ]] || { echo "Invalid runtime key name: $name" >&2; return 1; }
  [[ -f $file && ! -L $file ]] || { echo "$file must be a regular file before runtime-key migration." >&2; return 1; }
  owner=$(stat -c %u -- "$file") && mode=$(stat -c %a -- "$file") || {
    echo "Could not inspect $file before runtime-key migration." >&2
    return 1
  }
  [[ $owner == "$expected_uid" && $mode =~ ^[0-7]{3,4}$ && $(( 8#$mode & 077 )) == 0 ]] || {
    echo "$file must be owned by uid $expected_uid and private before runtime-key migration." >&2
    return 1
  }
  [[ ${#key} -ge 32 && $key != *$'\n'* && $key != *$'\r'* ]] || {
    echo "$name is invalid for early upgrade persistence." >&2
    return 1
  }
  count=$(awk -F= -v name="$name" '$1 == name { n++ } END { print n+0 }' "$file") || {
    echo "Could not inspect $name in $file." >&2
    return 1
  }
  if (( count == 1 )); then
    return 0
  elif (( count > 1 )); then
    echo "$file has duplicate $name entries; refusing upgrade." >&2
    return 1
  fi

  escaped=${key//\\/\\\\}
  escaped=${escaped//\"/\\\"}
  parent=$(dirname -- "$file") || return 1
  temp=$(mktemp "${file}.upgrade-key.XXXXXX") || {
    echo "Could not stage runtime-key migration beside $file." >&2
    return 1
  }
  if ! cp --preserve=all -- "$file" "$temp"; then
    echo "Could not preserve $file while staging runtime-key migration." >&2
    rm -f -- "$temp" || true
    return 1
  fi
  if ! printf '\n%s="%s"\n' "$name" "$escaped" >> "$temp"; then
    echo "Could not write $name migration to $file." >&2
    rm -f -- "$temp" || true
    return 1
  fi
  if ! chown --reference="$file" -- "$temp" || ! chmod --reference="$file" -- "$temp"; then
    echo "Could not preserve ownership and permissions for $file." >&2
    rm -f -- "$temp" || true
    return 1
  fi
  if ! sync -- "$temp" || ! mv -fT -- "$temp" "$file"; then
    echo "Could not atomically persist $name in $file." >&2
    rm -f -- "$temp" || true
    return 1
  fi
  if ! sync -- "$parent"; then
    echo "$name was persisted in $file, but directory durability is unconfirmed." >&2
    return 1
  fi
}
