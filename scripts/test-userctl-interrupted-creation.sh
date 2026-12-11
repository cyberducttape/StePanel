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
     /^account_creation_marker\(\) \{/,/^\}/
     /^begin_account_creation\(\) \{/,/^\}/
     /^account_deletion_marker\(\) \{/,/^\}/
     /^finish_account_creation\(\) \{/,/^\}/
     /^login_defs_min\(\) \{/,/^\}/
     /^partial_account_removable\(\) \{/,/^\}/
     /^partial_group_removable\(\) \{/,/^\}/
     /^remove_partial_account\(\) \{/,/^\}/
     /^repair_interrupted_creation\(\) \{/,/^\}/' "$helper" > "$work/functions.sh"
for name in account_sites account_creation_marker begin_account_creation account_deletion_marker finish_account_creation login_defs_min \
  partial_account_removable partial_group_removable remove_partial_account repair_interrupted_creation; do
  grep -q "^$name()" "$work/functions.sh" || fail "$name was not found in stepanel-userctl"
done
# shellcheck source=/dev/null
. "$work/functions.sh"

uid=$(id -u)
stepanel_home_root=$work/home
stepanel_site_registry=$work/registry
account_creation_markers=$work/markers
login_defs_file=$work/login.defs
passwd_db=$work/passwd
group_db=$work/group
calls=$work/calls

# Stubs for the account database and the privileged commands.
getent() {
  local database=$1 key=${2:-} file
  case $database in passwd) file=$passwd_db ;; group) file=$group_db ;; *) return 2 ;; esac
  if [[ -z $key ]]; then cat "$file"; return 0; fi
  awk -F: -v key="$key" '$1 == key || $3 == key { print; found = 1; exit } END { exit !found }' "$file"
}
userdel() { echo "userdel $1" >> "$calls"; awk -F: -v u="$1" '$1 != u' "$passwd_db" > "$passwd_db.new" && mv "$passwd_db.new" "$passwd_db"; }
groupdel() { echo "groupdel $1" >> "$calls"; awk -F: -v g="$1" '$1 != g' "$group_db" > "$group_db.new" && mv "$group_db.new" "$group_db"; }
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
  valid_account=''
}
# partial USER: what useradd --user-group writes before a SIGKILL.
partial() {
  printf '%s:x:%s:%s::%s:/usr/sbin/nologin\n' "$1" "$uid" "$uid" "$stepanel_home_root/$1" >> "$passwd_db"
  printf '%s:x:%s:\n' "$1" "$uid" >> "$group_db"
}
marker() { mkdir -p "$account_creation_markers"; : > "$account_creation_markers/$1"; }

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
reset; partial acct; marker acct; mkdir -p "$stepanel_site_registry/shop"; printf 'user=acct\n' > "$stepanel_site_registry/shop/location"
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
stat() { echo 4242; }
! partial_account_removable acct || fail 'a user whose home belongs to another user was removable'
unset -f stat

# A marker that is a link proves nothing.
reset; partial acct; mkdir -p "$account_creation_markers"; ln -s "$work/passwd" "$account_creation_markers/acct"
! partial_account_removable acct || fail 'a symlinked marker was accepted'

# Group written, user not: the orphan group is removed only when it has no
# members, a regular GID and is nobody's primary group.
reset; printf 'acct:x:%s:\n' "$uid" > "$group_db"; marker acct
repair_interrupted_creation acct 2>/dev/null
[[ $(cat "$calls") == 'groupdel acct' ]] || fail "orphan group repair ran: $(cat "$calls")"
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

# Interrupted deletion: account-delete records a "delete" marker before it
# removes anything. The next run completes the deletion even while the
# account still looks valid, and after userdel it clears the marker.
reset; partial acct; begin_account_creation acct delete; valid_account=acct; mkdir "$stepanel_home_root/acct"
account_deletion_marker acct || fail 'begin ... delete did not record a deletion marker'
repair_interrupted_creation acct
! grep -q '^acct:' "$passwd_db" || fail 'an interrupted deletion of a still-valid account was not completed'
! grep -q '^acct:' "$group_db" || fail 'an interrupted deletion left the group'
[[ ! -e $stepanel_home_root/acct ]] || fail 'an interrupted deletion left the home'
! account_creation_marker acct || fail 'a completed deletion left its marker'
valid_account=
# Killed between removing the home and userdel: user without a home.
reset; partial acct; begin_account_creation acct delete
repair_interrupted_creation acct
! grep -q '^acct:' "$passwd_db" || fail 'a user left without its home by an interrupted deletion was kept'
! account_creation_marker acct || fail 'the deletion marker survived its completion'
# Killed inside userdel, after the passwd entry went and before the group
# did (seen on a real host): the group is removed and the marker cleared.
reset; printf 'acct:x:%s:\n' "$uid" > "$group_db"; begin_account_creation acct delete
repair_interrupted_creation acct
! grep -q '^acct:' "$group_db" || fail 'a group left inside an interrupted userdel was kept'
! account_creation_marker acct || fail 'the deletion marker survived removing the leftover group'
# Killed after userdel: only the marker remains.
reset; begin_account_creation acct delete
repair_interrupted_creation acct
! account_creation_marker acct || fail 'a deletion marker with nothing left was kept'
# A creation marker never deletes a complete account.
reset; partial acct; marker acct; valid_account=acct
! account_deletion_marker acct || fail 'a creation marker read as a deletion'
repair_interrupted_creation acct
grep -q '^acct:' "$passwd_db" || fail 'a creation marker removed a complete account'
valid_account=
# A deletion marker still never removes an account with sites.
reset; partial acct; begin_account_creation acct delete; valid_account=acct
mkdir -p "$stepanel_site_registry/shop"; printf 'user=acct\n' > "$stepanel_site_registry/shop/location"
repair_interrupted_creation acct
grep -q '^acct:' "$passwd_db" || fail 'a deletion marker removed an account that has sites'
valid_account=

# Wiring: account-ensure repairs before it inspects the user, records the
# marker before useradd and clears it once the account is locked;
# account-delete repairs before refusing an invalid user.
ensure=$(awk '/^  account-ensure\)/,/^    ;;/' "$helper")
grep -n 'repair_interrupted_creation\|begin_account_creation\|useradd --create-home\|usermod --lock\|finish_account_creation\|getent passwd "\$user" >/dev/null; then' <<<"$ensure" | cut -d: -f2- | sed 's/^ *//' > "$work/order"
first() { grep -n -m1 -F -- "$1" "$work/order" | cut -d: -f1; }
(( $(first repair_interrupted_creation) < $(first 'if getent passwd') )) || fail 'account-ensure inspects the user before repairing an interrupted creation'
(( $(first begin_account_creation) < $(first 'useradd --create-home') )) || fail 'account-ensure runs useradd before recording its marker'
[[ $(tail -n 1 "$work/order") == 'finish_account_creation "$user"' ]] || fail 'account-ensure does not clear its marker after locking the new account'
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
grep -q 'flock -w "${1:-$account_lock_wait}" 9' "$helper" || fail 'the account lock does not use flock'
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
verify_line=$(grep -n -m1 -F 'if getent passwd "$user" >/dev/null || [[ -e $home || -L $home ]]; then' <<<"$delete" | cut -d: -f1 || true)
finish_line=$(grep -n 'finish_account_creation "$user"' <<<"$delete" | tail -n 1 | cut -d: -f1 || true)
[[ -n $groupdel_line && -n $verify_line ]] && (( userdel_line < groupdel_line && groupdel_line < verify_line && verify_line < finish_line )) || fail 'account-delete clears its marker without verifying the group and home are gone'
grep -q 'partial_group_removable "$user"' <<<"$delete" || fail 'account-delete removes a leftover group without the ownership and membership checks'
# account-delete commits to the deletion before it removes anything.
(( $(grep -n -m1 'begin_account_creation "$user" delete' <<<"$delete" | cut -d: -f1) < $(grep -n -m1 'rm -rf' <<<"$delete" | cut -d: -f1) )) || fail 'account-delete removes the home before recording its deletion marker'


echo 'userctl interrupted-creation contract passed'
