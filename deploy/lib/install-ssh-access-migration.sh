#!/usr/bin/env bash

# install_migrate_ssh_authorized_keys_directory [DIRECTORY [UID GID]]
# Older StePanel releases created the managed AuthorizedKeysFile directory
# with mode 0700. sshd must be able to traverse it as the target account, so
# the managed directory is now 0755. Public keys remain root-owned and
# non-writable by group or other users.
install_migrate_ssh_authorized_keys_directory() {
  local directory=${1:-/etc/stepanel/ssh/authorized_keys}
  local expected_uid=${2:-0} expected_gid=${3:-0}
  local metadata uid gid mode directory_mode entry had_nullglob=0 had_dotglob=0
  local -a entries=()

  [[ ! -e $directory && ! -L $directory ]] && return 0
  [[ -d $directory && ! -L $directory ]] || {
    echo "Refusing unsafe StePanel SSH authorized-keys directory: $directory" >&2
    return 1
  }
  metadata=$(stat -c '%u:%g:%a' -- "$directory") || {
    echo "Could not inspect StePanel SSH authorized-keys directory: $directory" >&2
    return 1
  }
  IFS=: read -r uid gid mode <<< "$metadata"
  directory_mode=$mode
  [[ $uid == "$expected_uid" && $gid == "$expected_gid" ]] || {
    echo "StePanel SSH authorized-keys directory must be owned by $expected_uid:$expected_gid: $directory" >&2
    return 1
  }
  [[ $mode =~ ^[0-7]{3,4}$ ]] || {
    echo "Could not parse StePanel SSH authorized-keys directory mode: $directory" >&2
    return 1
  }
  if (( (8#$mode & 0022) != 0 || (8#$mode & 07000) != 0 )); then
    echo "Refusing writable or special-mode StePanel SSH authorized-keys directory: $directory" >&2
    return 1
  fi

  shopt -q nullglob && had_nullglob=1 || true
  shopt -q dotglob && had_dotglob=1 || true
  shopt -s nullglob dotglob
  entries=("$directory"/*)
  (( had_nullglob )) || shopt -u nullglob
  (( had_dotglob )) || shopt -u dotglob

  for entry in "${entries[@]}"; do
    [[ -f $entry && ! -L $entry ]] || {
      echo "Refusing non-regular or linked StePanel SSH authorization entry: $entry" >&2
      return 1
    }
    metadata=$(stat -c '%u:%g:%a' -- "$entry") || {
      echo "Could not inspect StePanel SSH authorization entry: $entry" >&2
      return 1
    }
    IFS=: read -r uid gid mode <<< "$metadata"
    [[ $uid == "$expected_uid" && $gid == "$expected_gid" && $mode =~ ^[0-7]{3,4}$ ]] || {
      echo "StePanel SSH authorization entry must be root-owned with a valid mode: $entry" >&2
      return 1
    }
    if (( (8#$mode & 0022) != 0 || (8#$mode & 07000) != 0 || (8#$mode & 0400) == 0 )); then
      echo "Refusing unsafe permissions on StePanel SSH authorization entry: $entry" >&2
      return 1
    fi
  done

  if [[ $directory_mode != 755 ]]; then
    if ! chmod 0755 -- "$directory"; then
      echo "Could not make StePanel SSH authorized-keys directory traversable by sshd: $directory" >&2
      return 1
    fi
    if ! sync -- "$directory"; then
      echo "StePanel SSH authorized-keys directory permissions changed, but durability is unconfirmed: $directory" >&2
      return 1
    fi
  fi

  metadata=$(stat -c '%u:%g:%a' -- "$directory") || {
    echo "Could not verify StePanel SSH authorized-keys directory after migration: $directory" >&2
    return 1
  }
  [[ $metadata == "$expected_uid:$expected_gid:755" ]] || {
    echo "StePanel SSH authorized-keys directory has unexpected permissions after migration: $directory" >&2
    return 1
  }
}
