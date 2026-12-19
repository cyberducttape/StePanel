#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=../deploy/lib/install-ssh-access-migration.sh
. "$root/deploy/lib/install-ssh-access-migration.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
uid=$(id -u)
gid=$(id -g)
fail() { echo "SSH authorized-keys migration: $*" >&2; exit 1; }

# A missing directory remains absent on fresh installs.
missing="$work/missing"
install_migrate_ssh_authorized_keys_directory "$missing" "$uid" "$gid"
[[ ! -e $missing && ! -L $missing ]] || fail 'created an SSH key directory on a fresh install'

# A v0.7-style root-only directory with valid root-owned public keys is made
# traversable, while the key itself is left byte-for-byte and mode unchanged.
valid="$work/authorized_keys"
mkdir -m 0700 -- "$valid"
printf '%s\n' 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleKeyForMigrationTest test' > "$valid/sp-test-site"
chmod 0640 -- "$valid/sp-test-site"
before=$(sha256sum -- "$valid/sp-test-site")
install_migrate_ssh_authorized_keys_directory "$valid" "$uid" "$gid"
[[ $(stat -c '%u:%g:%a' -- "$valid") == "$uid:$gid:755" ]] || fail 'directory mode was not migrated to 0755'
[[ $(stat -c '%a' -- "$valid/sp-test-site") == 640 ]] || fail 'authorized-key mode changed'
[[ $(sha256sum -- "$valid/sp-test-site") == "$before" ]] || fail 'authorized-key contents changed'
install_migrate_ssh_authorized_keys_directory "$valid" "$uid" "$gid"

# Reject an unexpected directory owner and preserve its permissions.
before=$(stat -c '%a' -- "$valid")
if install_migrate_ssh_authorized_keys_directory "$valid" "$((uid + 1))" "$gid" 2>/dev/null; then
  fail 'accepted a directory with an unexpected owner'
fi
[[ $(stat -c '%a' -- "$valid") == "$before" ]] || fail 'changed a directory after owner validation failed'

# Reject directory symlinks, linked entries, and writable key files closed.
ln -s -- "$valid" "$work/directory-link"
if install_migrate_ssh_authorized_keys_directory "$work/directory-link" "$uid" "$gid" 2>/dev/null; then
  fail 'accepted a symlinked authorized-keys directory'
fi

unsafe_link="$work/unsafe-link"
mkdir -m 0700 -- "$unsafe_link"
ln -s -- "$valid/sp-test-site" "$unsafe_link/sp-linked"
if install_migrate_ssh_authorized_keys_directory "$unsafe_link" "$uid" "$gid" 2>/dev/null; then
  fail 'accepted a symlinked authorization entry'
fi
[[ $(stat -c '%a' -- "$unsafe_link") == 700 ]] || fail 'changed directory mode after rejecting a linked entry'

unsafe_mode="$work/unsafe-mode"
mkdir -m 0700 -- "$unsafe_mode"
printf '%s\n' 'public key fixture' > "$unsafe_mode/sp-writable"
chmod 0666 -- "$unsafe_mode/sp-writable"
if install_migrate_ssh_authorized_keys_directory "$unsafe_mode" "$uid" "$gid" 2>/dev/null; then
  fail 'accepted a group/world-writable authorization entry'
fi
[[ $(stat -c '%a' -- "$unsafe_mode") == 700 ]] || fail 'changed directory mode after rejecting writable entry'

unsafe_directory="$work/unsafe-directory"
mkdir -m 0777 -- "$unsafe_directory"
if install_migrate_ssh_authorized_keys_directory "$unsafe_directory" "$uid" "$gid" 2>/dev/null; then
  fail 'accepted a group/world-writable authorized-keys directory'
fi
[[ $(stat -c '%a' -- "$unsafe_directory") == 777 ]] || fail 'changed an unsafe directory mode'

echo 'legacy SSH authorized-keys directory migration validates ownership and entries before changing mode'
