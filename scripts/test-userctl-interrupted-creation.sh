#!/usr/bin/env bash
# Contract for stepanel-userctl's recovery from an interrupted account-ensure.
# A root broker killed inside useradd can leave the account's user (without
# its home or managed-group membership) or only its group. The helper must
# remove exactly that leftover, proven by its own creation marker, and must
# keep refusing every other existing user or group.
set -Eeuo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "userctl interrupted-creation contract: $*" >&2; exit 1; }
helper=deploy/integrations/stepanel-userctl

awk '/^account_sites\(\) \{/,/^\}/
     /^site_registry_unpublished_dir\(\) \{/,/^\}/
     /^site_registry_unpublished_legacy_dir\(\) \{/,/^\}/
     /^publish_site_record\(\) \{/,/^\}/
     /^ensure_registry\(\) \{/,/^\}/
     /^account_creation_marker\(\) \{/,/^\}/
     /^begin_account_creation\(\) \{/,/^\}/
     /^advance_account_creation\(\) \{/,/^\}/
     /^account_deletion_marker\(\) \{/,/^\}/
     /^account_snapshot_contains\(\) \{/,/^\}/
     /^account_journal_identity_valid\(\) \{/,/^\}/
     /^finish_account_creation\(\) \{/,/^\}/
     /^login_defs_min\(\) \{/,/^\}/
     /^verify_account_provisioned\(\) \{/,/^\}/
     /^account_select_private_gid\(\) \{/,/^\}/
     /^account_passwd_inventory\(\) \{/,/^\}/
     /^account_group_inventory\(\) \{/,/^\}/
     /^partial_account_removable\(\) \{/,/^\}/
     /^partial_group_removable\(\) \{/,/^\}/
     /^account_primary_gid_exists\(\) \{/,/^\}/
     /^home_mounts\(\) \{/,/^\}/
     /^refuse_mounted\(\) \{/,/^\}/
     /^stepanel_root_account_home_remove\(\) \{/,/^\}/
     /^remove_journaled_home\(\) \{/,/^\}/
     /^remove_partial_account\(\) \{/,/^\}/
     /^repair_interrupted_creation\(\) \{/,/^\}/
     /^remove_deleted_home\(\) \{/,/^\}/
     /^account_deletion_remains\(\) \{/,/^\}/
     /^account_quota_device_for_path\(\) \{/,/^\}/
     /^retire_deleted_account_quota\(\) \{/,/^\}/
     /^complete_account_deletion\(\) \{/,/^\}/' "$helper" > "$work/functions.sh"
for name in account_sites account_creation_marker begin_account_creation advance_account_creation account_deletion_marker account_snapshot_contains account_journal_identity_valid finish_account_creation login_defs_min verify_account_provisioned account_select_private_gid account_passwd_inventory account_group_inventory \
  partial_account_removable partial_group_removable account_primary_gid_exists home_mounts refuse_mounted remove_partial_account repair_interrupted_creation \
  stepanel_root_account_home_remove remove_journaled_home remove_deleted_home account_deletion_remains account_quota_device_for_path retire_deleted_account_quota complete_account_deletion; do
  grep -q "^$name()" "$work/functions.sh" || fail "$name was not found in stepanel-userctl"
done
# shellcheck source=/dev/null
. "$work/functions.sh"

# Keep the account-registry fixture writable by this unprivileged test while
# preserving the production helper's root-owned/mode checks through stat.
ensure_registry() { mkdir -p -- "$stepanel_site_registry" && chmod 0755 -- "$stepanel_site_registry"; }
chown() { [[ $1 == root:root && $2 == "$stepanel_site_registry"/* ]]; }

# The account-home implementation is tested in Go. This test exercises the
# journal-to-helper arguments while keeping every deletion inside its temp
# fixture.
stepanel_root_account_home_remove() {
  local user=$1 owner_uid=$2 owner_gid=$3 device=$4 inode=$5
  [[ $stepanel_home_root == "$work/home" && $user =~ ^[a-z_][a-z0-9_-]{0,31}$ &&
     $owner_uid =~ ^[0-9]+$ &&
     $owner_gid =~ ^[0-9]+$ && $device =~ ^[0-9]+$ && $inode =~ ^[0-9]+$ ]] || return 1
  rm -rf -- "${stepanel_home_root:?}/${user:?}"
}

# Model trusted root-owned registry metadata while keeping these tests
# unprivileged. Real content, type, link and mode checks still run.
install_registry_stat() {
  stat() {
    if [[ ${2:-} == '%u:%a' && ${*: -1} == "$stepanel_site_registry"* ]]; then
      printf '0:%s\n' "$(command stat -c %a -- "${*: -1}")"
    else command stat "$@"; fi
  }
}
install_registry_stat
stub_stat() {
  local owner=$1; shift
  if [[ ${2:-} == '%u:%a' && ${*: -1} == "$stepanel_site_registry"* ]]; then
    printf '0:%s\n' "$(command stat -c %a -- "${*: -1}")"
  elif [[ ${1:-} == -c && ${2:-} == '%u' ]]; then
    printf '%s\n' "$owner"
  elif [[ ${1:-} == -c && ${2:-} == '%u:%g' ]]; then
    printf '%s:%s\n' "$owner" "$owner"
  elif [[ ${1:-} == -c && ${2:-} == '%d:%i:%u:%g' ]]; then
    local device_inode
    device_inode=$(command stat -c '%d:%i' -- "${*: -1}") || return 1
    printf '%s:%s:%s:%s\n' "${device_inode%%:*}" "${device_inode#*:}" "$owner" "$owner"
  else
    command stat "$@"
  fi
}
uid=$(id -u)
stepanel_home_root=$work/home
stepanel_site_registry=$work/registry
account_creation_markers=$work/markers
login_defs_file=$work/login.defs
passwd_db=$work/passwd
group_db=$work/group
calls=$work/calls
stepanel_mountinfo=$work/mountinfo
: > "$stepanel_mountinfo"
# mount_at DIR [ROOT] adds a mountinfo line for a mount at DIR (ROOT is the
# mounted filesystem's own path: "/" for a whole filesystem, a directory for
# a bind mount).
mount_at() {
  local dir=${1// /\\040}
  printf '99 1 8:1 %s %s rw,relatime shared:1 - ext4 /dev/sda1 rw\n' "${2:-/}" "$dir" >> "$stepanel_mountinfo"
}

# Stubs for the account database and the privileged commands.
getent() {
  local database=$1 key=${2:-} file
  case $database in passwd) file=$passwd_db ;; group) file=$group_db ;; *) return 2 ;; esac
  if [[ -z $key && ( ( $database == passwd && ${getent_passwd_inventory_fails:-0} == 1 ) || ( $database == group && ${getent_group_inventory_fails:-0} == 1 ) ) ]]; then
    return 1
  fi
  if [[ -z $key ]]; then
    cat "$file"
    if [[ $database == passwd ]] && ! awk -F: '$1 == "root" && $3 == 0 { found=1 } END { exit !found }' "$file"; then printf 'root:x:0:0:root:/root:/bin/bash\n'; fi
    if [[ $database == group ]] && ! awk -F: '$1 == "root" && $3 == 0 { found=1 } END { exit !found }' "$file"; then printf 'root:x:0:\n'; fi
    return 0
  fi
  awk -F: -v key="$key" '$1 == key || $3 == key { print; found = 1; exit } END { exit !found }' "$file"
}
userdel() {
  echo "userdel $1" >> "$calls"
  if [[ ${interrupt_userdel:-0} == 1 ]]; then
    # A real SIGKILL can land after shadow-utils removed the private group
    # while its passwd entry still exists (Rocky KVM recovery drill).
    awk -F: -v u="$1" '$1 != u' "$group_db" > "$group_db.new" && mv "$group_db.new" "$group_db"
    return 137
  fi
  awk -F: -v u="$1" '$1 != u' "$passwd_db" > "$passwd_db.new" && mv "$passwd_db.new" "$passwd_db"
}
groupdel() { echo "groupdel $1" >> "$calls"; awk -F: -v g="$1" '$1 != g' "$group_db" > "$group_db.new" && mv "$group_db.new" "$group_db"; }
findmnt() {
  case " $* " in
    *' OPTIONS '*) printf '%s\n' "${quota_mount_options:-}" ;;
    *) return 2 ;;
  esac
}
stepanel_user_quota_active() { [[ ${quota_active:-0} == 1 && $1 == "$stepanel_home_root" ]]; }
account_quota_device_for_path() {
  [[ $1 == "$stepanel_home_root" ]] || return 1
  printf '/dev/mock-quota'
}
setquota() { printf 'setquota %s\n' "$*" >> "$calls"; return "${setquota_status:-0}"; }
pkill() { :; }
sync() { :; }
install() { local directory=${*: -1}; mkdir -p -- "$directory" && chmod 0700 -- "$directory"; }
valid_account=''
stepanel_account_user_valid() { [[ $1 == "$valid_account" ]]; }

reset() {
  rm -rf -- "$stepanel_home_root" "$stepanel_site_registry" "$account_creation_markers"
  mkdir -p "$stepanel_home_root" "$stepanel_site_registry"
  printf 'UID_MIN %s\nGID_MIN %s\n' "$uid" "$uid" > "$login_defs_file"
  : > "$passwd_db"; : > "$group_db"; : > "$calls"
  getent_passwd_inventory_fails=0 getent_group_inventory_fails=0
  quota_mount_options=''; quota_active=0; setquota_status=0
  valid_account=''
}
# partial USER: what useradd --user-group writes before a SIGKILL.
partial() {
  printf '%s:x:%s:%s::%s:/usr/sbin/nologin\n' "$1" "$uid" "$uid" "$stepanel_home_root/$1" >> "$passwd_db"
  printf '%s:x:%s:\n' "$1" "$uid" >> "$group_db"
}
marker() { mkdir -p "$account_creation_markers"; : > "$account_creation_markers/$1"; }
stage_legacy_delete_marker() { mkdir -p "$account_creation_markers"; printf 'delete\n' > "$account_creation_markers/$1"; }

# A root-owned empty final directory was the crash window in the former
# placement publisher. It is not a published placement and must not strand
# recovery. Arbitrary contents remain an error.
reset
mkdir -m 0755 "$stepanel_site_registry/orphan"
[[ -z $(account_sites acct) ]] || fail 'an empty interrupted placement directory was treated as a site'
mkdir -m 0755 "$stepanel_site_registry/ambiguous"
printf 'operator data\n' > "$stepanel_site_registry/ambiguous/notes"
if account_sites acct >/dev/null 2>&1; then fail 'an arbitrary incomplete registry directory was ignored'; fi
rm -rf -- "$stepanel_site_registry/ambiguous"

# Placement publication is an atomic directory rename. Killing immediately
# before it leaves only an ignored root-owned staging directory; a retry
# removes that exact transaction residue and publishes one complete record.
reset
registry_content=$'user=acct\ndirectory=public_html'

# Recover the exact temporary-file shape left by the former publisher when
# it was killed after creating its site directory but before the final mv.
legacy_content=$'user=other\ndirectory=public_html'
mkdir -m 0755 "$stepanel_site_registry/legacy"
printf '%s\n' "$legacy_content" > "$stepanel_site_registry/legacy/.location.A1b2C3"
chmod 0644 "$stepanel_site_registry/legacy/.location.A1b2C3"
[[ -z $(account_sites acct) ]] || fail 'an unpublished legacy temporary file appeared as a placement'
publish_site_record legacy "$legacy_content" || fail 'legacy interrupted placement did not recover'
[[ $(<"$stepanel_site_registry/legacy/location") == "$legacy_content" ]] || fail 'legacy placement recovery changed its requested record'

# A root broker can be killed after writing the location file but before its
# explicit chmod. Under the broker's 0007 umask this leaves a root-owned 0660
# file inside a private 0700 staging directory. It is safe to inventory and
# remove on retry, just like the normalized 0644 form.
staged_mode_dir="$stepanel_site_registry/.stepanel-place-crash-mode.A1b2C3"
staged_mode_content=$'user=other\ndirectory=public_html'
mkdir -m 0700 "$staged_mode_dir"
printf '%s\n' "$staged_mode_content" > "$staged_mode_dir/location"
chmod 0660 "$staged_mode_dir/location"
[[ -z $(account_sites acct) ]] || fail 'an unpublished 0660 placement stage appeared in account inventory'
publish_site_record crash-mode "$staged_mode_content" || fail 'placement did not recover after interruption before mode normalization'
[[ $(<"$stepanel_site_registry/crash-mode/location") == "$staged_mode_content" ]] || fail 'mode-normalized placement recovery changed its request'

killbin=$work/kill-mv-before
mkdir -p "$killbin"
cat > "$killbin/mv" <<'SH'
#!/usr/bin/env bash
target=${*: -1}
if [[ ${STEPANEL_TEST_KILL_PHASE:-} == before && $target == "$STEPANEL_SITE_REGISTRY/$STEPANEL_TEST_SITE" ]]; then
  kill -KILL "$PPID"
  sleep 0.1
  exit 137
fi
exec /bin/mv "$@"
SH
chmod 0755 "$killbin/mv"
if (PATH="$killbin:$PATH" STEPANEL_SITE_REGISTRY="$stepanel_site_registry" STEPANEL_TEST_SITE=crash-before STEPANEL_TEST_KILL_PHASE=before publish_site_record crash-before "$registry_content") 2>/dev/null; then
  fail 'pre-publication broker interruption unexpectedly completed'
else
  status=$?
  [[ $status == 137 || $status == 9 ]] || fail "pre-publication interruption returned $status"
fi
[[ -z $(account_sites acct) ]] || fail 'an unpublished staged placement appeared in account inventory'
publish_site_record crash-before "$registry_content" || fail 'placement did not recover after interruption before rename'
[[ $(<"$stepanel_site_registry/crash-before/location") == "$registry_content" ]] || fail 'recovered placement record differs from its request'

# Killing immediately after the atomic rename leaves a complete published
# record. The next place call is idempotent and does not create another state.
registry_content_after=$'user=other\ndirectory=public_html'
cat > "$killbin/mv" <<'SH'
#!/usr/bin/env bash
target=${*: -1}
if [[ ${STEPANEL_TEST_KILL_PHASE:-} == after && $target == "$STEPANEL_SITE_REGISTRY/$STEPANEL_TEST_SITE" ]]; then
  /bin/mv "$@"
  kill -KILL "$PPID"
  sleep 0.1
  exit 137
fi
exec /bin/mv "$@"
SH
chmod 0755 "$killbin/mv"
if (PATH="$killbin:$PATH" STEPANEL_SITE_REGISTRY="$stepanel_site_registry" STEPANEL_TEST_SITE=crash-after STEPANEL_TEST_KILL_PHASE=after publish_site_record crash-after "$registry_content_after") 2>/dev/null; then
  fail 'post-publication broker interruption unexpectedly completed'
else
  status=$?
  [[ $status == 137 || $status == 9 ]] || fail "post-publication interruption returned $status"
fi
[[ $(account_sites acct) == crash-before ]] || fail 'complete placements were not visible after post-rename interruption'
publish_site_record crash-after "$registry_content_after" || fail 'placement retry was not idempotent after rename'

# The interrupted-creation case from the recovery cohort: user and group
# written, no home, marker present. Both are removed.
reset; partial acct; marker acct
partial_account_removable acct || fail 'a marked half-created user was not removable'
repair_interrupted_creation acct 2>/dev/null
[[ $(cat "$calls") == $'userdel acct\ngroupdel acct' ]] || fail "repair ran: $(cat "$calls")"

# A partly created home (root- or user-owned real directory) goes with it.
reset; partial acct; marker acct; mkdir "$stepanel_home_root/acct"; touch "$stepanel_home_root/acct/.profile"
repair_interrupted_creation acct 2>/dev/null
[[ ! -e $stepanel_home_root/acct ]] || fail 'the partial home was kept'
grep -qx 'userdel acct' "$calls" || fail 'the user with a partial home was kept'

# Kill during cleanup of a partially created account, after userdel removes
# its private group but before it removes the passwd entry. The recovery
# journal must retain the exact identity and permit a second, safe cleanup.
reset; partial acct; marker acct; interrupt_userdel=1
if (repair_interrupted_creation acct 2>/dev/null); then fail 'interrupted userdel was reported as recovered'; fi
unset interrupt_userdel
[[ -s $passwd_db && ! -s $group_db ]] || fail 'interrupted userdel did not leave the intended partial identity'
account_deletion_marker acct || fail 'cleanup did not persist the deletion phase before userdel'
grep -Fxq "$(cat "$passwd_db")" "$account_creation_markers/acct" || fail 'deletion journal lost the Unix identity'
partial_account_removable acct || fail 'journaled cleanup cannot resume after its private group vanished'
repair_interrupted_creation acct 2>/dev/null
[[ ! -s $passwd_db && ! -s $group_db ]] || fail 'resumed cleanup left Unix identity behind'
! account_creation_marker acct || fail 'resumed cleanup left its journal'

# A missing private group alone is never permission to delete a foreign user.
reset; partial acct; marker acct; : > "$group_db"
! partial_account_removable acct || fail 'creation marker adopted a user with no private group'
begin_account_creation acct delete
printf 'delete\nacct:x:99999:99999::/home/foreign:/bin/bash\n' > "$account_creation_markers/acct"
! partial_account_removable acct || fail 'mismatched deletion snapshot adopted a foreign user'

# An unavailable or malformed NSS enumeration is unknown, not an empty
# account inventory. In particular, it must never authorize orphan-group
# cleanup through a negated pipeline.
reset; marker acct; printf 'acct:x:%s:\n' "$uid" > "$group_db"
getent_passwd_inventory_fails=1
! partial_group_removable acct || fail 'passwd enumeration failure authorized group cleanup'
getent_passwd_inventory_fails=0
printf 'malformed passwd row\n' > "$passwd_db"
! partial_group_removable acct || fail 'malformed passwd enumeration authorized group cleanup'

# Even with a previously validated snapshot, an inspection command error is
# not evidence that the private group is unused.
awk_failure_bin=$work/awk-failure
mkdir -p "$awk_failure_bin"
cat > "$awk_failure_bin/awk" <<'SH'
#!/bin/sh
exit 2
SH
chmod 0755 "$awk_failure_bin/awk"
if PATH="$awk_failure_bin:$PATH" account_primary_gid_exists "$uid" 'acct:x:1:1:acct:/home/acct:/usr/sbin/nologin'; then
  fail 'failed account ownership inspection reported a safe-to-delete state'
else
  status=$?
  [[ $status == 2 ]] || fail "failed account ownership inspection returned $status instead of unknown"
fi

# A durable deletion snapshot binds cleanup to the original group and home
# inode. Recreated objects with the same names are left for operator review.
reset; partial acct; marker acct; mkdir "$stepanel_home_root/acct"
begin_account_creation acct delete
: > "$passwd_db"
printf 'acct:x:%s:\n' "$((uid + 1))" > "$group_db"
! account_journal_identity_valid acct || fail 'deletion recovery accepted a replacement group with a different GID'
[[ -d $stepanel_home_root/acct ]] || fail 'group mismatch changed the home'
reset; partial acct; marker acct; mkdir "$stepanel_home_root/acct"
begin_account_creation acct delete
: > "$passwd_db"; : > "$group_db"
mv "$stepanel_home_root/acct" "$stepanel_home_root/original-acct"
mkdir "$stepanel_home_root/acct"
! account_journal_identity_valid acct || fail 'deletion recovery accepted a replacement home inode'
! remove_deleted_home acct 2>/dev/null || fail 'residual cleanup removed a replacement home'
[[ -d $stepanel_home_root/acct && -d $stepanel_home_root/original-acct ]] || fail 'replacement-home recovery changed customer storage'

# The current creation journal carries a random token also written into the
# Unix account comment. If useradd or userdel leaves a passwd entry without
# its private group, that exact pair proves which account this helper began.
reset; begin_account_creation acct
token=$(sed -n 's/^create [a-z-]* [0-9][0-9]* \([0-9a-f]\{32\}\)$/\1/p' "$account_creation_markers/acct")
creation_gid=$(sed -n 's/^create [a-z-]* \([0-9][0-9]*\) [0-9a-f]\{32\}$/\1/p' "$account_creation_markers/acct")
[[ $token =~ ^[0-9a-f]{32}$ ]] || fail 'creation journal has no identity token'
[[ $creation_gid =~ ^[0-9]+$ ]] || fail 'creation journal has no private GID'
begin_account_creation acct
[[ $(sed -n 's/^create [a-z-]* [0-9][0-9]* //p' "$account_creation_markers/acct") == "$token" ]] || fail 'retry changed a live creation token'
for phase in group-pending group-created user-pending user-created locked provisioning; do
  advance_account_creation acct "$phase" || fail "creation journal could not advance to $phase"
  [[ $(awk '{ print $2 }' "$account_creation_markers/acct") == "$phase" ]] || fail "creation journal did not persist $phase"
done
if advance_account_creation acct locked 2>/dev/null; then fail 'creation journal accepted a backward phase transition'; fi
printf 'acct:x:%s:%s:StePanel hosting account %s:%s/acct:/usr/sbin/nologin\n' \
  "$uid" "$creation_gid" "$token" "$stepanel_home_root" > "$passwd_db"
partial_account_removable acct || fail 'tokened creation cannot recover after its private group vanished'
repair_interrupted_creation acct 2>/dev/null
[[ ! -s $passwd_db && ! -e $account_creation_markers/acct ]] || fail 'tokened partial account was not removed'
reset; begin_account_creation acct; advance_account_creation acct group-pending
repair_interrupted_creation acct
[[ ! -e $account_creation_markers/acct && ! -s $group_db && ! -s $passwd_db &&
   ! -e $stepanel_home_root/acct ]] || fail 'empty group-pending recovery did not retire the journal safely'
reset; marker acct
printf 'create %s\n' 11111111111111111111111111111111 > "$account_creation_markers/acct"
begin_account_creation acct
[[ $(cat "$account_creation_markers/acct") =~ ^create\ reserved\ [0-9]+\ 11111111111111111111111111111111$ ]] || fail 'token-only legacy journal was not upgraded to a reserved phase'
reset; begin_account_creation acct
printf 'acct:x:%s:%s:StePanel hosting account %s:%s/acct:/usr/sbin/nologin\n' \
  "$uid" "$uid" 00000000000000000000000000000000 "$stepanel_home_root" > "$passwd_db"
! partial_account_removable acct || fail 'creation journal adopted a mismatched account comment'
! account_journal_identity_valid acct || fail 'creation journal accepted a different complete Unix identity'
reset; partial acct; mkdir "$stepanel_home_root/acct"; begin_account_creation acct delete
printf 'acct:x:%s:%s::%s/acct:/bin/bash\n' "$uid" "$uid" "$stepanel_home_root" > "$passwd_db"
! account_journal_identity_valid acct || fail 'deletion journal accepted a substituted Unix identity'

# Without the marker nothing is touched: existing users are never adopted.
reset; partial acct
! partial_account_removable acct || fail 'an unmarked user was removable'
repair_interrupted_creation acct
[[ ! -s $calls ]] || fail "an unmarked user was changed: $(cat "$calls")"

# A complete account is never removed, even with a stale marker.
reset; partial acct; marker acct; valid_account=acct
repair_interrupted_creation acct
[[ ! -s $calls ]] || fail "a valid account was changed: $(cat "$calls")"

# A site record naming the user keeps it.
reset; partial acct; marker acct; mkdir -p "$stepanel_site_registry/shop"; printf 'user=acct\ndirectory=public_html\n' > "$stepanel_site_registry/shop/location"
! partial_account_removable acct || fail 'a user named by a site record was removable'

# The entry must be exactly what account-ensure's useradd writes.
reset; marker acct
printf 'acct:x:%s:%s::%s:/bin/bash\n' "$uid" "$uid" "$stepanel_home_root/acct" > "$passwd_db"; printf 'acct:x:%s:\n' "$uid" > "$group_db"
! partial_account_removable acct || fail 'a user with a login shell was removable'
printf 'acct:x:%s:%s::/srv/acct:/usr/sbin/nologin\n' "$uid" "$uid" > "$passwd_db"
! partial_account_removable acct || fail 'a user with another home was removable'
printf 'acct:x:%s:%s::%s:/usr/sbin/nologin\n' "$uid" "$uid" "$stepanel_home_root/acct" > "$passwd_db"; printf 'other:x:%s:\n' "$uid" > "$group_db"
! partial_account_removable acct || fail 'a user whose primary group is not its own was removable'
reset; partial acct; marker acct; printf 'UID_MIN %s\nGID_MIN %s\n' "$((uid + 1))" "$((uid + 1))" > "$login_defs_file"
! partial_account_removable acct || fail 'a system-range user was removable'

# A home that is a link, or owned by someone else, keeps the user.
reset; partial acct; marker acct; mkdir "$work/elsewhere"; ln -s "$work/elsewhere" "$stepanel_home_root/acct"
! partial_account_removable acct || fail 'a user whose home is a link was removable'
reset; partial acct; marker acct; mkdir "$stepanel_home_root/acct"
stat() { stub_stat 4242 "$@"; }
! partial_account_removable acct || fail 'a user whose home belongs to another user was removable'
unset -f stat
install_registry_stat

# A marker that is a link proves nothing.
reset; partial acct; mkdir -p "$account_creation_markers"; ln -s "$work/passwd" "$account_creation_markers/acct"
! partial_account_removable acct || fail 'a symlinked marker was accepted'

# Group written, user not: cleanup requires the exact GID durably reserved
# by this creation journal, no members, and no passwd primary-GID references.
reset; begin_account_creation acct; advance_account_creation acct group-pending
creation_gid=$(sed -n 's/^create [a-z-]* \([0-9][0-9]*\) [0-9a-f]\{32\}$/\1/p' "$account_creation_markers/acct")
[[ $creation_gid =~ ^[0-9]+$ ]] || fail 'creation journal did not reserve a private GID'
printf 'acct:x:%s:\n' "$creation_gid" > "$group_db"
repair_interrupted_creation acct 2>/dev/null
[[ $(cat "$calls") == 'groupdel acct' ]] || fail "orphan group repair ran: $(cat "$calls")"
reset; begin_account_creation acct; advance_account_creation acct group-pending
creation_gid=$(sed -n 's/^create [a-z-]* \([0-9][0-9]*\) [0-9a-f]\{32\}$/\1/p' "$account_creation_markers/acct")
printf 'acct:x:%s:\n' "$((creation_gid + 1))" > "$group_db"
! partial_group_removable acct || fail 'a same-name replacement group with another GID was removable'
repair_interrupted_creation acct 2>/dev/null || :
grep -q '^acct:' "$group_db" || fail 'recovery deleted a replacement group with a different GID'
reset; printf 'acct:x:%s:\n' "$uid" > "$group_db"
repair_interrupted_creation acct
[[ ! -s $calls ]] || fail 'an unmarked group was removed'
reset; printf 'acct:x:%s:someone\n' "$uid" > "$group_db"; marker acct
! partial_group_removable acct || fail 'a group with members was removable'
reset; printf 'acct:x:%s:\n' "$uid" > "$group_db"; printf 'someone:x:%s:%s::/x:/bin/sh\n' "$((uid + 5))" "$uid" > "$passwd_db"; marker acct
! partial_group_removable acct || fail 'a group that is another user'"'"'s primary group was removable'

# Markers: created private, removed on finish, refused through a link.
reset
begin_account_creation acct
account_creation_marker acct || fail 'begin did not record a marker'
[[ $(command stat -c %a "$account_creation_markers") == 700 ]] || fail 'the marker directory is not private'
finish_account_creation acct
! account_creation_marker acct || fail 'finish left the marker'
finish_account_creation acct || fail 'finishing without a marker failed'
reset; mkdir -p "$account_creation_markers"; ln -s "$work/passwd" "$account_creation_markers/acct"
if (begin_account_creation acct) 2>/dev/null; then fail 'begin wrote through a symlinked marker'; fi
reset
if begin_account_creation acct delete 2>/dev/null; then fail 'deletion began without an identity to snapshot'; fi
[[ ! -e $account_creation_markers/acct ]] || fail 'failed deletion snapshot left an ownership journal'

# Interrupted deletion: account-delete records a "delete" marker before it
# removes anything. The next run completes the deletion even while the
# account still looks valid, and after userdel it clears the marker.
reset; partial acct; mkdir "$stepanel_home_root/acct"; begin_account_creation acct delete; valid_account=acct
account_deletion_marker acct || fail 'begin ... delete did not record a deletion marker'
repair_interrupted_creation acct
! grep -q '^acct:' "$passwd_db" || fail 'an interrupted deletion of a still-valid account was not completed'
! grep -q '^acct:' "$group_db" || fail 'an interrupted deletion left the group'
[[ ! -e $stepanel_home_root/acct ]] || fail 'an interrupted deletion left the home'
! account_creation_marker acct || fail 'a completed deletion left its marker'
valid_account=
# Killed between removing the home and userdel: user without a home.
reset; partial acct; mkdir "$stepanel_home_root/acct"; begin_account_creation acct delete
repair_interrupted_creation acct
! grep -q '^acct:' "$passwd_db" || fail 'a user left without its home by an interrupted deletion was kept'
! account_creation_marker acct || fail 'the deletion marker survived its completion'
# An older deletion journal without a home-owner field remains recoverable
# when its snapshotted home is already absent; no residual path is adopted.
reset; partial acct; mkdir "$stepanel_home_root/acct"; begin_account_creation acct delete
head -n 4 "$account_creation_markers/acct" > "$work/legacy-marker"
mv "$work/legacy-marker" "$account_creation_markers/acct"
rm -rf -- "$stepanel_home_root/acct"
repair_interrupted_creation acct
! grep -q '^acct:' "$passwd_db" || fail 'an old journal with an absent home left the Unix user behind'
! account_creation_marker acct || fail 'an old journal with an absent home was not retired'
# Killed inside userdel, after the passwd entry went and before the group
# did (seen on a real host): an ambiguous legacy journal is retained for
# operator review instead of deleting a same-name replacement group.
reset; printf 'acct:x:%s:\n' "$uid" > "$group_db"; stage_legacy_delete_marker acct
(repair_interrupted_creation acct) 2>/dev/null || :
grep -q '^acct:' "$group_db" || fail 'legacy recovery removed an unverified group'
account_creation_marker acct || fail 'legacy recovery cleared an ambiguous group marker'
# Killed after userdel: only the marker remains.
reset; stage_legacy_delete_marker acct
repair_interrupted_creation acct
! account_creation_marker acct || fail 'a deletion marker with nothing left was kept'
# A legacy deletion marker cannot establish which home inode belonged to the
# account. Root-owned and otherwise unassigned homes are still left for an
# operator to verify.
for owner in 4242 0; do
  reset; stage_legacy_delete_marker acct; mkdir -p "$stepanel_home_root/acct/public_html"
  stub_owner=$owner
  stat() { stub_stat "$stub_owner" "$@"; }
  (repair_interrupted_creation acct) 2>/dev/null || : # Pending deletion may report failure; verify preserved state below.
  unset -f stat
  install_registry_stat
  [[ -d $stepanel_home_root/acct ]] || fail "legacy recovery removed an ambiguous home (owner $owner)"
  account_creation_marker acct || fail "legacy recovery cleared an ambiguous home marker (owner $owner)"
done
# A current snapshot permits removal only of the same original inode after
# the UID has become unassigned.
reset; partial acct; mkdir -p "$stepanel_home_root/acct/public_html"; marker acct
begin_account_creation acct delete
: > "$passwd_db"; : > "$group_db"
stat() { stub_stat "$uid" "$@"; }
remove_deleted_home acct
unset -f stat
install_registry_stat
[[ ! -e $stepanel_home_root/acct ]] || fail 'journaled original residual home was not removed'
# A partially provisioned root-owned home is removable only when that exact
# owner, device, and inode were recorded before deletion began.
reset; partial acct; mkdir -p "$stepanel_home_root/acct/public_html"; marker acct
stat() { stub_stat 0 "$@"; }
begin_account_creation acct delete
[[ $(sed -n '5p' "$account_creation_markers/acct") == '0:0' ]] || fail 'deletion journal did not retain the root-owned home identity'
: > "$passwd_db"; : > "$group_db"
remove_deleted_home acct
unset -f stat
install_registry_stat
[[ ! -e $stepanel_home_root/acct ]] || fail 'the journaled root-owned partial home was not removed'
# A home that is a link, a file, or a directory a live user owns stays, and
# so does the marker: the deletion is reported unfinished, never complete.
reset; stage_legacy_delete_marker acct; mkdir "$work/target"; ln -s "$work/target" "$stepanel_home_root/acct"
(repair_interrupted_creation acct 2>/dev/null) || :
[[ -L $stepanel_home_root/acct && -d $work/target ]] || fail 'repair removed a home that is a link, or followed it'
account_deletion_marker acct || fail 'the deletion marker was cleared while a linked home remained'
if message=$(complete_account_deletion acct 2>&1); then fail 'a deletion with a linked home left reported completion'; fi
[[ $message == *'is not a directory'* ]] || fail "the linked-home message does not say what remains: $message"
account_deletion_marker acct || fail 'complete_account_deletion cleared the marker while the home remained'
reset; stage_legacy_delete_marker acct; : > "$stepanel_home_root/acct"
(repair_interrupted_creation acct 2>/dev/null) || :
[[ -f $stepanel_home_root/acct ]] && account_deletion_marker acct || fail 'a home that is a file was removed or its marker cleared'
reset; stage_legacy_delete_marker acct; mkdir "$stepanel_home_root/acct"
printf 'other:x:4242:4242::/home/other:/bin/sh\n' > "$passwd_db"
stat() { stub_stat 4242 "$@"; }
(repair_interrupted_creation acct 2>/dev/null) || :
unset -f stat
install_registry_stat
[[ -d $stepanel_home_root/acct ]] || fail 'repair removed a home that a live user owns'
account_deletion_marker acct || fail 'the deletion marker was cleared while a home a live user owns remained'
if message=$(complete_account_deletion acct 2>&1); then fail 'a deletion with a remaining home reported completion'; fi
[[ $message == *"its home $stepanel_home_root/acct is still there"* ]] || fail "the remaining-home message does not name the home: $message"
# Each piece left is reported; with nothing left the marker is cleared.
reset; stage_legacy_delete_marker acct; partial acct
[[ $(account_deletion_remains acct) == *'Unix user acct still exists'* ]] || fail 'a remaining user was not reported'
reset; stage_legacy_delete_marker acct; printf 'acct:x:%s:\n' "$uid" > "$group_db"
[[ $(account_deletion_remains acct) == *'group acct is still in use'* ]] || fail 'a remaining group was not reported'
reset; stage_legacy_delete_marker acct
[[ -z $(account_deletion_remains acct) ]] || fail 'a finished deletion reported something left'
complete_account_deletion acct && ! account_creation_marker acct || fail 'a finished deletion kept its marker'

# A completed deletion retires its UID quota from the original home
# filesystem. The durable marker makes the operation replayable; a reused UID
# or unverifiable quota state retains the marker and cannot mutate the new
# owner's quota.
reset; partial acct; mkdir "$stepanel_home_root/acct"; begin_account_creation acct delete
deleted_uid=$uid
rm -rf -- "$stepanel_home_root/acct"
: > "$passwd_db"; : > "$group_db"
quota_mount_options=usrquota; quota_active=1
# Recovery must retain the original snapshot after the home has gone. This is
# what prevents a retry from rebinding quota cleanup to replacement storage.
original_journal=$(cat -- "$account_creation_markers/acct")
begin_account_creation acct delete || fail 'deletion retry rejected its existing journal'
[[ $(cat -- "$account_creation_markers/acct") == "$original_journal" ]] || fail 'deletion retry replaced its original identity snapshot'
complete_account_deletion acct || fail 'a verified deletion could not retire its user quota'
grep -Fxq "setquota -u $deleted_uid 0 0 0 0 /dev/mock-quota" "$calls" || fail 'deleted UID quota was not cleared on the verified home filesystem'
! account_creation_marker acct || fail 'quota retirement left a completed deletion journal'

reset; partial acct; mkdir "$stepanel_home_root/acct"; begin_account_creation acct delete
rm -rf -- "$stepanel_home_root/acct"
printf 'replacement:x:%s:%s::/home/replacement:/usr/sbin/nologin\n' "$uid" "$uid" > "$passwd_db"
: > "$group_db"; quota_mount_options=usrquota; quota_active=1
if complete_account_deletion acct 2>/dev/null; then fail 'quota retirement accepted a reassigned UID'; fi
account_creation_marker acct || fail 'UID collision cleared the deletion journal'
! grep -q '^setquota ' "$calls" || fail 'UID collision changed the replacement account quota'

reset; partial acct; mkdir "$stepanel_home_root/acct"; begin_account_creation acct delete
rm -rf -- "$stepanel_home_root/acct"
: > "$passwd_db"; : > "$group_db"; quota_mount_options=usrquota; quota_active=0
if complete_account_deletion acct 2>/dev/null; then fail 'quota retirement accepted inactive quota enforcement'; fi
account_creation_marker acct || fail 'quota inspection failure cleared the deletion journal'
! grep -q '^setquota ' "$calls" || fail 'quota inspection failure ran setquota'

reset; partial acct; mkdir "$stepanel_home_root/acct"; begin_account_creation acct delete
rm -rf -- "$stepanel_home_root/acct"
: > "$passwd_db"; : > "$group_db"; quota_mount_options=usrquota; quota_active=1; setquota_status=1
if complete_account_deletion acct 2>/dev/null; then fail 'quota retirement ignored setquota failure'; fi
account_creation_marker acct || fail 'failed setquota cleared the deletion journal'

# An account whose home was already absent may still have a UID quota. Its
# UID snapshot and the configured home filesystem are sufficient to clear it
# once NSS confirms that the UID was not reassigned.
reset; partial acct; begin_account_creation acct delete
: > "$passwd_db"; : > "$group_db"; quota_mount_options=usrquota; quota_active=1
complete_account_deletion acct || fail 'quota retirement skipped an absent-home UID quota'
grep -Fxq "setquota -u $uid 0 0 0 0 /dev/mock-quota" "$calls" || fail 'absent-home UID quota was not cleared'

# STP-1211-021: nothing is removed recursively while storage is mounted in
# the home: neither a residual home of an interrupted deletion, nor the
# home of an interrupted creation. --one-file-system would not protect a
# home that is itself a mount point, or a same-filesystem bind mount.
for case in home nested bind; do
  reset; : > "$stepanel_mountinfo"
  stage_legacy_delete_marker acct; mkdir -p "$stepanel_home_root/acct/public_html/data"; : > "$stepanel_home_root/acct/public_html/data/keep"
  case $case in
    home) mount_at "$stepanel_home_root/acct" ;;
    nested) mount_at "$stepanel_home_root/acct/public_html/data" ;;
    bind) mount_at "$stepanel_home_root/acct/public_html/data" /srv/shared ;;
  esac
  stat() { stub_stat 0 "$@"; }
  (repair_interrupted_creation acct) 2>/dev/null || : # Pending deletion may report failure; verify preserved state below.
  unset -f stat
install_registry_stat
  [[ -e $stepanel_home_root/acct/public_html/data/keep ]] || fail "a residual home with a $case mount was removed"
  account_deletion_marker acct || fail "the deletion marker was cleared with a $case mount in the home"
  if message=$(complete_account_deletion acct 2>&1); then fail "a deletion with a $case mount in the home reported completion"; fi
  [[ $message == *'storage is still mounted in its home'* ]] || fail "the $case-mount message does not say what remains: $message"
done
# A sibling whose name extends the home's is not a mount in it.
reset; : > "$stepanel_mountinfo"; mount_at "$stepanel_home_root/acct2"
[[ -z $(home_mounts "$stepanel_home_root/acct") ]] || fail "a mount at a sibling directory counted as inside the home"
# Escaped mount points match their directory.
spaced="$work/with space"; mkdir -p "$spaced"; mount_at "$spaced/inner"
[[ -n $(home_mounts "$spaced") ]] || fail 'a mount point with an escaped space was missed'
# An unreadable mount table refuses, rather than guessing.
saved_mountinfo=$stepanel_mountinfo; stepanel_mountinfo=$work/missing
refuse_mounted "$stepanel_home_root/acct" 2>/dev/null && fail 'an unreadable mount table allowed a removal'
stepanel_mountinfo=$saved_mountinfo
# An interrupted creation with a mount in its home: the user and home stay,
# and repair fails rather than removing them.
reset; : > "$stepanel_mountinfo"; partial acct; marker acct; mkdir -p "$stepanel_home_root/acct"
mount_at "$stepanel_home_root/acct"
stat() { stub_stat 0 "$@"; }
if (repair_interrupted_creation acct) 2>/dev/null; then fail 'repair reported success with a mount in an interrupted creation'"'"'s home'; fi
unset -f stat
install_registry_stat
grep -q '^acct:' "$passwd_db" && [[ -d $stepanel_home_root/acct ]] || fail 'repair removed an interrupted creation with a mount in its home'
: > "$stepanel_mountinfo"

# A creation marker never deletes a complete account.
reset; partial acct; marker acct; valid_account=acct
! account_deletion_marker acct || fail 'a creation marker read as a deletion'
repair_interrupted_creation acct
grep -q '^acct:' "$passwd_db" || fail 'a creation marker removed a complete account'
valid_account=
# A deletion marker still never removes an account with sites.
reset; partial acct; begin_account_creation acct delete; valid_account=acct
mkdir -p "$stepanel_site_registry/shop"; printf 'user=acct\ndirectory=public_html\n' > "$stepanel_site_registry/shop/location"
repair_interrupted_creation acct
grep -q '^acct:' "$passwd_db" || fail 'a deletion marker removed an account that has sites'
valid_account=

# Wiring: account-ensure repairs before it inspects the user, records the
# marker before useradd and clears it once the account is locked;
# account-delete repairs before refusing an invalid user.
ensure=$(awk '/^  account-ensure\)/,/^    ;;/' "$helper")
grep -n 'repair_interrupted_creation\|begin_account_creation\|advance_account_creation\|groupadd --gid\|useradd --no-user-group\|usermod --lock\|verify_account_provisioned\|finish_account_creation\|getent passwd "\$user" >/dev/null; then' <<<"$ensure" | cut -d: -f2- | sed 's/^ *//' > "$work/order"
first() { grep -n -m1 -F -- "$1" "$work/order" | cut -d: -f1; }
last() { grep -n -F -- "$1" "$work/order" | tail -n 1 | cut -d: -f1; }
(( $(first repair_interrupted_creation) < $(first 'if getent passwd') )) || fail 'account-ensure inspects the user before repairing an interrupted creation'
(( $(first begin_account_creation) < $(first 'groupadd --gid') )) || fail 'account-ensure runs groupadd before recording its GID'
(( $(first 'groupadd --gid') < $(first 'useradd --no-user-group') )) || fail 'account-ensure runs useradd before creating the journaled group'
(( $(first 'advance_account_creation "$user" group-pending') < $(first 'groupadd --gid') )) || fail 'account-ensure does not persist group-pending before groupadd'
(( $(first 'groupadd --gid') < $(first 'advance_account_creation "$user" group-created') )) || fail 'account-ensure does not persist group-created after groupadd'
(( $(first 'advance_account_creation "$user" group-created') < $(first 'advance_account_creation "$user" user-pending') )) || fail 'account-ensure does not persist user-pending after group creation'
(( $(first 'advance_account_creation "$user" user-pending') < $(first 'useradd --no-user-group') )) || fail 'account-ensure does not persist user-pending before useradd'
(( $(first 'useradd --no-user-group') < $(first 'advance_account_creation "$user" user-created') )) || fail 'account-ensure does not persist user-created after useradd'
(( $(first 'advance_account_creation "$user" user-created') < $(last 'usermod --lock') )) || fail 'account-ensure does not persist user-created before locking'
(( $(last 'usermod --lock') < $(first 'advance_account_creation "$user" locked') )) || fail 'account-ensure does not persist locked after locking'
(( $(first 'advance_account_creation "$user" locked') < $(first 'advance_account_creation "$user" provisioning') )) || fail 'account-ensure does not persist provisioning before filesystem setup'
[[ $(tail -n 1 "$work/order") == 'finish_account_creation "$user"' ]] || fail 'account-ensure does not clear its marker after locking the new account'
verify_line=$(grep -n -m1 'verify_account_provisioned "$user"' "$work/order" | cut -d: -f1)
finish_line=$(grep -n 'finish_account_creation "$user"' "$work/order" | tail -n 1 | cut -d: -f1)
[[ -n $verify_line && -n $finish_line ]] && (( verify_line < finish_line )) || fail 'account-ensure clears its creation marker before full provisioning verification'
(( $(first 'verify_account_provisioned "$user"') < $(first 'advance_account_creation "$user" verified') )) || fail 'account-ensure does not persist verified after full provisioning verification'
(( $(first 'advance_account_creation "$user" verified') < finish_line )) || fail 'account-ensure clears its marker before recording verified'
delete=$(awk '/^  account-delete\)/,/^    ;;/' "$helper")
(( $(grep -n -m1 repair_interrupted_creation <<<"$delete" | cut -d: -f1) < $(grep -n -m1 'refusing to delete' <<<"$delete" | cut -d: -f1) )) || fail 'account-delete refuses before repairing an interrupted creation'
# Both actions hold the host-wide account lock before they inspect or repair
# anything, so a concurrent run never sees another run's half-made user.
for action in ensure delete; do
  body=$ensure; [[ $action == delete ]] && body=$delete
  lock_line=$(grep -n -m1 '^    account_lock$' <<<"$body" | cut -d: -f1)
  repair_line=$(grep -n -m1 'repair_interrupted_creation' <<<"$body" | cut -d: -f1)
  [[ -n $lock_line ]] && (( lock_line < repair_line )) || fail "account-$action repairs before taking the account lock"
done
grep -q 'flock -E 75 -w "$wait_seconds" 9' "$helper" || fail 'the account lock does not reserve a retryable contention status'
grep -q 'ACCOUNT_LOCK_CONTENTION action=%s wait_ms=%s' "$helper" || fail 'the account lock does not report contention timing'
# place and unplace hold the same lock before they touch the site registry,
# so a placement can never land between account-delete's site check and its
# removal of the account (STP-1211-006).
place=$(awk '/^  place\)/,/^    ;;/' "$helper")
unplace=$(awk '/^  unplace\)/,/^    ;;/' "$helper")
(( $(grep -n -m1 'account_lock "$account_placement_lock_wait"' <<<"$place" | cut -d: -f1) < $(grep -n -m1 'ensure_registry' <<<"$place" | cut -d: -f1) )) || fail 'place writes the site registry without the account lock'
(( $(grep -n -m1 'account_lock "$account_placement_lock_wait"' <<<"$place" | cut -d: -f1) < $(grep -n -m1 '! account_creation_marker "$user"' <<<"$place" | cut -d: -f1) )) || fail 'place does not re-check the account under the lock'
(( $(grep -n -m1 'account_lock "$account_placement_lock_wait"' <<<"$unplace" | cut -d: -f1) < $(grep -n -m1 'rm -f -- "$record"' <<<"$unplace" | cut -d: -f1) )) || fail 'unplace changes the site registry without the account lock'
# account-delete clears its marker only after verifying that the user, its
# group and its home are gone (STP-1211-005).
userdel_line=$(grep -n -m1 '^    if ! userdel "$user"; then' <<<"$delete" | cut -d: -f1 || true)
groupdel_line=$(grep -n 'groupdel "$user"' <<<"$delete" | tail -n 1 | cut -d: -f1 || true)
complete_line=$(grep -n -F 'complete_account_deletion "$user" || exit 1' <<<"$delete" | tail -n 1 | cut -d: -f1 || true)
[[ -n $userdel_line && -n $groupdel_line && -n $complete_line ]] && (( userdel_line < groupdel_line && groupdel_line < complete_line )) || fail 'account-delete clears its marker without verifying the user, group and home are gone'
grep -q 'partial_group_removable "$user"' <<<"$delete" || fail 'account-delete removes a leftover group without the ownership and membership checks'
# Every path that ends a deletion goes through complete_account_deletion
# (STP-1211-010): account-delete for a user already gone, account-ensure
# before it recreates the name, and the recovery path.
grep -qF 'account_deletion_marker "$user"' <<<"$(grep -A3 -F 'if ! getent passwd "$user" >/dev/null; then' <<<"$delete")" || fail 'account-delete of a missing user does not check for an unfinished deletion'
grep -qF '! account_deletion_marker "$user" || complete_account_deletion "$user" || exit 1' <<<"$ensure" || fail 'account-ensure recreates a name whose deletion is unfinished'
repair=$(awk '/^repair_interrupted_creation\(\) \{/,/^\}/' "$helper")
grep -q 'complete_account_deletion "$user"' <<<"$repair" || fail 'the recovery path clears a deletion marker without complete_account_deletion'
for body in "$delete" "$repair"; do
  if grep -q 'account_deletion_marker' <<<"$(grep -B2 'finish_account_creation "$user"' <<<"$body")"; then
    fail 'a deletion marker is cleared without complete_account_deletion'
  fi
done
# account-delete refuses a home with mounted storage before it commits to
# the deletion, and checks again right before removing it (STP-1211-021).
(( $(grep -n -m1 'refuse_mounted "$home" || exit 1' <<<"$delete" | cut -d: -f1) < $(grep -n -m1 'begin_account_creation "$user" delete' <<<"$delete" | cut -d: -f1) )) || fail 'account-delete commits to deleting a home before checking it for mounts'
grep -q 'refuse_mounted "$home" || exit 1' <<<"$(grep -B1 'remove_journaled_home "$user" || exit 1' <<<"$delete")" || fail 'account-delete removes the home without checking it for mounts right before'
grep -q '^stepanel_mountinfo=/proc/self/mountinfo$' "$helper" || fail 'the mount table is not read from the kernel'
# account-delete commits to the deletion before it removes anything.
(( $(grep -n -m1 'begin_account_creation "$user" delete' <<<"$delete" | cut -d: -f1) < $(grep -n -m1 'remove_journaled_home "$user"' <<<"$delete" | cut -d: -f1) )) || fail 'account-delete removes the home before recording its deletion marker'


echo 'userctl interrupted-creation contract passed'

# A committed deletion records the identity even when shell access is enabled.
reset; partial acct
sed -i 's@/usr/sbin/nologin@/bin/bash@' "$passwd_db"
begin_account_creation acct delete
partial_account_removable acct || fail 'journaled shell-enabled account cannot recover'
sed -i 's@/bin/bash@/bin/sh@' "$passwd_db"
! partial_account_removable acct || fail 'journal accepted a changed identity'

# Mount inspection errors must never be treated as an empty mount list.
home_mounts() { return 1; }
if refuse_mounted "$stepanel_home_root/acct" 2>/dev/null; then fail 'mount inspection failed open'; fi

# Inventory uncertainty must stop recovery before any Unix or home mutation.
for broken in missing linked malformed duplicate unsafe unreadable; do
  reset; partial acct; marker acct; mkdir -p "$stepanel_home_root/acct"
  printf keep > "$stepanel_home_root/acct/customer-data"
  mkdir -p "$stepanel_site_registry/shop"
  printf 'user=acct\ndirectory=public_html\n' > "$stepanel_site_registry/shop/location"
  case $broken in
    missing) mv "$stepanel_site_registry" "$work/registry-away" ;;
    linked) mv "$stepanel_site_registry/shop/location" "$work/location"; ln -s "$work/location" "$stepanel_site_registry/shop/location" ;;
    malformed) printf 'user=acct\nforeign=data\n' > "$stepanel_site_registry/shop/location" ;;
    duplicate) printf 'user=acct\nuser=foreign\ndirectory=public_html\n' > "$stepanel_site_registry/shop/location" ;;
    unsafe) chmod 777 "$stepanel_site_registry/shop" ;;
    unreadable) chmod 000 "$stepanel_site_registry/shop/location" ;;
  esac
  if repair_interrupted_creation acct 2>/dev/null; then fail "$broken inventory accepted by recovery"; fi
  [[ ! -s $calls && $(cat "$stepanel_home_root/acct/customer-data") == keep ]] || fail "$broken inventory caused destructive changes"
  getent passwd acct >/dev/null || fail "$broken inventory removed Unix identity"
  rm -rf "$work/registry-away" "$work/location"
done
reset
mkdir -p "$stepanel_home_root/acct"
[[ -n $(account_deletion_remains acct) ]] || fail 'unjournaled residual home reported complete'
rmdir "$stepanel_home_root/acct"
printf 'acct:x:%s:\n' "$uid" > "$group_db"
[[ -n $(account_deletion_remains acct) ]] || fail 'unjournaled orphan group reported complete'
echo 'account inventory fail-closed and residual-artifact tests passed'

# The creation journal remains until the complete home ACL and private
# directory layout has been verified. Mock ownership names so this contract
# remains runnable by unprivileged CI users.
reset
home="$stepanel_home_root/acct"
mkdir -p "$home/.stepanel/sites"
mkdir -p "$account_creation_markers"
token=0123456789abcdef0123456789abcdef
printf 'acct:x:%s:%s:StePanel hosting account %s:%s:/usr/sbin/nologin\n' "$uid" "$uid" "$token" "$home" > "$passwd_db"
printf 'acct:x:%s:\n' "$uid" > "$group_db"
printf 'create verified %s %s\n' "$uid" "$token" > "$account_creation_markers/acct"
stepanel_account_user_valid() { return 0; }
stat() {
  local target=${*: -1}
  if [[ ${1:-} == -c && ${2:-} == '%U:%G:%a' ]]; then
    case $target in
      "$home") printf 'acct:acct:771\n' ;;
      "$home/.stepanel"|"$home/.stepanel/sites") printf 'acct:acct:711\n' ;;
      *) return 1 ;;
    esac
  else
    command stat "$@"
  fi
}
getfacl() {
  if [[ ${getfacl_fails:-0} == 1 ]]; then return 1; fi
  cat <<'ACL'
user::rwx
user:stepanel:rwx
group::--x
mask::rwx
other::--x
ACL
}
verify_account_provisioned acct || fail 'complete account provisioning was rejected'
[[ -f $account_creation_markers/acct ]] || fail 'provisioning verifier removed the journal itself'
getfacl_fails=1
if verify_account_provisioned acct 2>/dev/null; then fail 'provisioning verifier accepted an unreadable ACL'; fi
[[ -f $account_creation_markers/acct ]] || fail 'failed provisioning verification lost the creation journal'
getfacl_fails=0
repair_interrupted_creation acct || fail 'verified lifecycle recovery rejected a complete account'
[[ ! -e $account_creation_markers/acct && -n $(getent passwd acct) ]] || fail 'verified lifecycle recovery did not retain the complete account and clear its journal'
echo 'account provisioning verification and journal retention tests passed'
