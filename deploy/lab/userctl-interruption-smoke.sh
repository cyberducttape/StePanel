#!/usr/bin/env bash
# Real-host fault injection for stepanel-userctl's interrupted account
# creation recovery (STP-1210-017).
#
# Runs the installed helper as root against the host's real account
# database (useradd, groupadd, userdel, passwd, shadow) and checks real
# state after every interruption window:
#
#   window                          expected recovery
#   before useradd                  safe retry
#   after group creation            orphaned group removed, account created
#   after passwd entry creation     incomplete user removed, account created
#   during home directory creation  partial home removed, account created
#   before account locking          locking finished, marker cleared
#   during cleanup itself           still recoverable (both cleanup halves)
#   during deletion                 next ensure or delete finishes it
#   home left after userdel         removed, or reported with marker kept
#   storage mounted in the home     never removed: delete refused (normal or
#                                   interrupted), resumes once unmounted
#   random SIGKILL during ensure    final ensure completes the account
#   random SIGKILL during delete    final delete leaves nothing behind
#                                   (every exit classified; a minimum number
#                                   of confirmed interruptions is required)
#   simultaneous operations         no destructive race; one valid account
#   place beside account-delete     never a site record naming a deleted user
#   group kept by userdel           delete fails, keeps its marker, resumes
#   existing unrelated accounts     never modified or deleted
#
# Destructive to the host's account database: run only on a disposable host.
set -Eeuo pipefail

[[ $EUID -eq 0 ]] || { echo 'userctl interruption smoke must run as root' >&2; exit 1; }
helper=${STEPANEL_USERCTL:-/usr/local/sbin/stepanel-userctl}
[[ -x $helper ]] || { echo "userctl interruption smoke requires $helper" >&2; exit 77; }
for tool in useradd groupadd userdel groupdel getent getfacl passwd flock pgrep stat timeout mount umount mountpoint; do
  command -v "$tool" >/dev/null || { echo "MISSING PREREQUISITE (exit 77): userctl interruption smoke requires $tool" >&2; exit 77; }
done
getent group stepanel-users >/dev/null || { echo 'the stepanel-users group is missing; is StePanel installed?' >&2; exit 77; }

markers=/etc/stepanel/account-creation
home_root=/home
: "${USERCTL_KILL_ROUNDS:=12}"
# Each round makes two kill attempts (ensure, then delete); at least this
# many must actually interrupt the helper for the drill to count.
: "${USERCTL_MIN_INTERRUPTIONS:=$USERCTL_KILL_ROUNDS}"
suffix=$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
names=()
sites=()
registry=/etc/stepanel/sites
work=$(mktemp -d)

fail() {
  echo "FAIL: $*" >&2
  local account
  for account in "${names[@]}"; do
    echo "--- lifecycle evidence: $account ---" >&2
    if [[ -e $markers/$account || -L $markers/$account ]]; then
      stat -c 'marker type=%F mode=%a uid=%u gid=%g size=%s' -- "$markers/$account" >&2 2>/dev/null || :
      od -An -tx1 -- "$markers/$account" >&2 2>/dev/null || :
    else
      echo 'marker absent' >&2
    fi
    cat "$markers/$account" >&2 2>/dev/null || :
    getent passwd "$account" >&2 || :
    getent group "$account" >&2 || :
    id "$account" >&2 || :
    stat -- "$home_root/$account" >&2 2>/dev/null || :
    getfacl -p -- "$home_root/$account" >&2 2>/dev/null || :
  done
  exit 1
}
pass() { echo "ok: $*"; }

# name N sets REPLY to a fresh account name and registers it for cleanup.
name() { REPLY="ui$1-$suffix"; names+=("$REPLY"); }
marker() { install -d -m 0700 -o root -g root "$markers"; : > "$markers/$1"; }
stage_creation_journal() {
  local user=$1 phase=${2:-group-pending} gid_min gid_max candidate passwd_entries group_entries status
  gid_min=$(awk '$1 == "GID_MIN" && $2 ~ /^[0-9]+$/ { print $2; exit }' /etc/login.defs)
  gid_max=$(awk '$1 == "GID_MAX" && $2 ~ /^[0-9]+$/ { print $2; exit }' /etc/login.defs)
  gid_min=${gid_min:-1000}; gid_max=${gid_max:-60000}
  passwd_entries=$(getent passwd) || fail 'could not enumerate passwd entries for the interrupted-creation fixture'
  group_entries=$(getent group) || fail 'could not enumerate group entries for the interrupted-creation fixture'
  staged_gid=
  for (( candidate = gid_min; candidate <= gid_max; candidate++ )); do
    if awk -F: -v gid="$candidate" '$3 == gid { found=1 } END { exit found ? 0 : 1 }' <<<"$group_entries"; then
      continue
    else
      status=$?
      (( status == 1 )) || fail 'could not inspect group entries for the interrupted-creation fixture'
    fi
    if awk -F: -v gid="$candidate" '$4 == gid { found=1 } END { exit found ? 0 : 1 }' <<<"$passwd_entries"; then
      continue
    else
      status=$?
      (( status == 1 )) || fail 'could not inspect passwd entries for the interrupted-creation fixture'
    fi
    staged_gid=$candidate
    break
  done
  [[ $staged_gid =~ ^[0-9]+$ ]] || fail 'could not select an unused GID for the interrupted-creation fixture'
  staged_token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
  [[ $staged_token =~ ^[0-9a-f]{32}$ ]] || fail 'could not create the fixture account token'
  install -d -m 0700 -o root -g root "$markers"
  printf 'create %s %s %s\n' "$phase" "$staged_gid" "$staged_token" > "$markers/$user"
  sync -- "$markers/$user" "$markers"
}
stage_account_phase() {
  local user=$1 phase=$2 home="$home_root/$1"
  stage_creation_journal "$user" "$phase"
  case $phase in
    reserved|group-pending) return 0 ;;
  esac
  groupadd --gid "$staged_gid" "$user"
  case $phase in
    group-created|user-pending) return 0 ;;
  esac
  useradd --no-user-group --gid "$staged_gid" --create-home --home-dir "$home" \
    --shell /usr/sbin/nologin --comment "StePanel hosting account $staged_token" \
    --groups stepanel-users -K UMASK=0077 "$user"
  case $phase in
    user-created) return 0 ;;
  esac
  usermod --lock "$user"
  case $phase in
    locked|provisioning) return 0 ;;
    verified)
      chown "$user:$user" "$home"
      chmod 0711 "$home"
      setfacl -P -m u:stepanel:rwx "$home"
      install -d -m 0711 -o "$user" -g "$user" "$home/.stepanel" "$home/.stepanel/sites"
      return 0
      ;;
  esac
  fail "unknown account lifecycle phase $phase"
}
deletion_marker() {
  local user=$1 entry group home_metadata home_identity home_owner home_device home_inode home_uid home_gid
  entry=$(getent passwd "$user") || fail "cannot snapshot $user before staging interrupted deletion"
  if group=$(getent group "$user"); then
    :
  else
    group=missing
  fi
  if [[ -d $home_root/$user && ! -L $home_root/$user ]]; then
    home_metadata=$(stat -c '%d:%i:%u:%g' -- "$home_root/$user") || fail "cannot snapshot $user home"
    IFS=: read -r home_device home_inode home_uid home_gid <<<"$home_metadata"
    home_identity="$home_device:$home_inode"
    home_owner="$home_uid:$home_gid"
  else
    home_identity=absent
    home_owner=absent
  fi
  install -d -m 0700 -o root -g root "$markers"
  printf 'delete\n%s\n%s\n%s\n%s\n' "$entry" "$group" "$home_identity" "$home_owner" > "$markers/$user"
}
# password_state USER prints L (locked) or P (usable); EL prints LK and PS.
password_state() { passwd -S "$1" | awk '{ print substr($2, 1, 1) }'; }
uid_min() { awk '$1 == "UID_MIN" { print $2; exit }' /etc/login.defs 2>/dev/null || echo 1000; }

# A complete hosting account: the passwd entry, its own group, the managed
# group, a 0711 home it owns, a locked password and no creation marker.
assert_complete() {
  local user=$1 entry home acl
  entry=$(getent passwd "$user") || fail "$user does not exist"
  home=$(cut -d: -f6 <<<"$entry")
  [[ $home == "$home_root/$user" && -d $home && ! -L $home ]] || fail "$user has home '$home'"
  # 0711 plus the panel's ACL entry; with an ACL, stat's group digit is the
  # ACL mask, so read the entries themselves.
  [[ $(stat -c %U -- "$home") == "$user" ]] || fail "$user's home is owned by $(stat -c %U -- "$home")"
  acl=$(getfacl --omit-header --absolute-names -- "$home")
  grep -qx 'user::rwx' <<<"$acl" && grep -qx 'group::--x' <<<"$acl" && grep -qx 'other::--x' <<<"$acl" &&
    grep -qx 'user:stepanel:rwx' <<<"$acl" || fail "$user's home permissions are: $(tr '\n' ' ' <<<"$acl")"
  [[ " $(id -nG "$user") " == *" stepanel-users "* ]] || fail "$user is not in stepanel-users"
  [[ $(cut -d: -f7 <<<"$entry") == /usr/sbin/nologin ]] || fail "$user has a login shell"
  [[ $(password_state "$user") == L ]] || fail "$user's password is not locked"
  [[ ! -e $markers/$user ]] || fail "$user's creation marker remains"
}
assert_absent() {
  local user=$1
  ! getent passwd "$user" >/dev/null || fail "user $user remains"
  ! getent group "$user" >/dev/null || fail "group $user remains"
  [[ ! -e $home_root/$user ]] || fail "home of $user remains"
  [[ ! -e $markers/$user ]] || fail "creation marker of $user remains"
}
ensure() { "$helper" account-ensure "$1" >"$work/out" 2>&1 || { cat "$work/out" >&2; fail "account-ensure $1 failed"; }; }
delete() { "$helper" account-delete "$1" >"$work/out" 2>&1 || { cat "$work/out" >&2; fail "account-delete $1 failed"; }; }

# fingerprint USER records everything ensure/delete could change about an
# account that is not theirs.
fingerprint() {
  local user=$1
  {
    getent passwd "$user" || echo 'no passwd entry'
    getent group "$user" || echo 'no group'
    getent shadow "$user" | cut -d: -f1,2 || echo 'no shadow entry'
    stat -c '%i %U %G %a' -- "$home_root/$user" 2>/dev/null || echo 'no home'
    id -nG "$user" 2>/dev/null || true
  } | sha256sum
}

# unmount_under DIR unmounts everything mounted at DIR or below it, deepest
# first, so cleanup never removes mounted storage.
unmount_under() {
  local mount
  awk -v dir="$1" '$5 == dir || index($5, dir "/") == 1 { print $5 }' /proc/self/mountinfo | sort -r | while read -r mount; do
    umount "$mount" || umount -l "$mount"
  done
}

cleanup() {
  local status=$? user i site
  set +e
  if [[ -n ${registry_saved:-} && -d $registry_saved ]]; then mv -- "$registry_saved" "$registry"; fi
  # Newest first: a fixture user goes before the group it uses.
  for (( i = ${#names[@]} - 1; i >= 0; i-- )); do
    user=${names[i]}
    unmount_under "$home_root/$user"
    pkill -KILL -u "$user" 2>/dev/null
    getent passwd "$user" >/dev/null && userdel -r "$user" >/dev/null 2>&1
    getent group "$user" >/dev/null && groupdel "$user" >/dev/null 2>&1
    rm -rf --one-file-system -- "${home_root:?}/$user" "${markers:?}/$user"
  done
  for site in "${sites[@]}"; do
    rm -rf -- "${registry:?}/$site"
  done
  [[ -n ${shared:-} ]] && rm -rf --one-file-system -- "$shared"
  rm -rf -- "$work"
  (( status == 0 )) || echo "userctl interruption smoke failed (status $status)" >&2
  return "$status"
}
trap cleanup EXIT

# 1. Interrupted with the durable reserved phase before groupadd.
name 1; u=$REPLY; stage_creation_journal "$u" reserved
ensure "$u"; assert_complete "$u"; delete "$u"; assert_absent "$u"
pass 'reserved phase: retry created the account and cleared the journal'

# 2. Interrupted after groupadd wrote the journaled group but not the user.
name 2; u=$REPLY; stage_creation_journal "$u"; groupadd --gid "$staged_gid" "$u"
ensure "$u"; assert_complete "$u"; delete "$u"; assert_absent "$u"
pass 'after group creation: orphaned group removed and the account created'

# Every persisted creation phase has a deterministic recovery fixture. The
# verified phase is finalized in place; earlier phases are safely replayed.
phase_index=30
for phase in group-pending group-created user-pending user-created locked provisioning verified; do
  name "$phase_index"; u=$REPLY; phase_index=$((phase_index + 1))
  stage_account_phase "$u" "$phase"
  before_uid=$(getent passwd "$u" | cut -d: -f3 || true)
  ensure "$u"; assert_complete "$u"
  if [[ $phase == verified ]]; then
    [[ $(getent passwd "$u" | cut -d: -f3) == "$before_uid" ]] || fail 'verified lifecycle recovery replaced a complete account'
  fi
  delete "$u"; assert_absent "$u"
done
pass 'all persisted account creation phases recovered deterministically'

# 3. Interrupted after the passwd entry, before home and managed group.
name 3; u=$REPLY; marker "$u"
useradd --no-create-home --home-dir "$home_root/$u" --shell /usr/sbin/nologin --user-group "$u"
ensure "$u"; assert_complete "$u"
pass 'after passwd entry creation: incomplete user replaced by a complete account'
delete "$u"; assert_absent "$u"

# 4. Interrupted while useradd created the home (still root-owned, partial).
name 4; u=$REPLY; marker "$u"
useradd --no-create-home --home-dir "$home_root/$u" --shell /usr/sbin/nologin --user-group "$u"
install -d -m 0700 -o root -g root "$home_root/$u"; printf 'partial\n' > "$home_root/$u/.partial-skel"
ensure "$u"; assert_complete "$u"
[[ ! -e $home_root/$u/.partial-skel ]] || fail 'the partial home content survived recovery'
pass 'during home directory creation: partial home removed and recreated'
delete "$u"; assert_absent "$u"

# 5. Interrupted after useradd completed, before usermod --lock.
name 5; u=$REPLY; marker "$u"
useradd --create-home --home-dir "$home_root/$u" --shell /usr/sbin/nologin --user-group --groups stepanel-users -K UMASK=0077 "$u"
usermod -p '$6$stepanel$smokeplaceholderhashthatisnotarealpassword' "$u"
[[ $(password_state "$u") == P ]] || fail 'could not stage an unlocked account'
ensure "$u"; assert_complete "$u"
pass 'before account locking: lock finished and marker cleared'
delete "$u"; assert_absent "$u"

# 6. Interrupted during cleanup: after the home was removed but before
# userdel, and after userdel but before groupdel.
name 6; u=$REPLY; marker "$u"
useradd --no-create-home --home-dir "$home_root/$u" --shell /usr/sbin/nologin --user-group "$u"
ensure "$u"; assert_complete "$u"; delete "$u"; assert_absent "$u"
name 7; u=$REPLY; stage_creation_journal "$u"; groupadd --gid "$staged_gid" "$u"
delete "$u"; assert_absent "$u"
pass 'during cleanup: both partial cleanup states recover (ensure and delete)'

# 7. Interrupted deletion: the deletion marker is recorded and the home
# partly or fully removed, but userdel never ran. The next delete, or the
# next ensure, finishes the deletion instead of refusing a user without a
# home.
name 14; u=$REPLY
ensure "$u"; assert_complete "$u"
deletion_marker "$u"; rm -rf --one-file-system -- "${home_root:?}/$u/.stepanel"
delete "$u"; assert_absent "$u"
ensure "$u"; assert_complete "$u"
deletion_marker "$u"; rm -rf --one-file-system -- "${home_root:?}/$u"
ensure "$u"; assert_complete "$u"
[[ ! -e $markers/$u ]] || fail "ensure after an interrupted deletion left the marker for $u"
delete "$u"; assert_absent "$u"
# An old marker without the original identity snapshot is ambiguous. It must
# not authorize cleanup of a recreated group; an operator verifies and clears
# this legacy state before a new account is created.
groupadd "$u"; printf 'delete\n' > "$markers/$u"
if "$helper" account-ensure "$u" >"$work/out" 2>&1; then fail 'ensure adopted an ambiguous legacy deletion marker'; fi
grep -q 'operator verification is required' "$work/out" || fail "legacy group journal did not request operator verification: $(cat "$work/out")"
rm -f -- "$markers/$u"; groupdel "$u"
ensure "$u"; assert_complete "$u"; delete "$u"; assert_absent "$u"
# Killed after userdel with the home still there (STP-1211-010): the next
# delete removes a home whose owner no longer has an account before it
# clears the marker. A home that is a link stays, the marker stays and the
# deletion is reported unfinished until an operator removes it.
ensure "$u"; deletion_marker "$u"; userdel "$u" 2>/dev/null || true
[[ -d $home_root/$u ]] || fail "userdel removed the home of $u, so the residual-home case was not staged"
delete "$u"; assert_absent "$u"
install -d -m 0700 "$work/target"; : > "$work/target/keep"
printf 'delete\n' > "$markers/$u"; ln -s "$work/target" "$home_root/$u"
if "$helper" account-delete "$u" >"$work/out" 2>&1; then fail "account-delete reported success with $home_root/$u still a link"; fi
grep -q 'operator verification is required' "$work/out" || fail "account-delete did not request operator review for an ambiguous legacy marker: $(cat "$work/out")"
[[ -L $home_root/$u && -e $work/target/keep && -f $markers/$u ]] || fail "account-delete removed the linked home, followed it or cleared the marker of $u"
rm -f -- "${home_root:?}/$u"
rm -f -- "$markers/$u"
delete "$u"; assert_absent "$u"
pass 'during deletion: the next delete or ensure finished it; a residual home is removed or reported, never left behind with the marker cleared'

# 7b. Storage mounted in a home (STP-1211-021). rm --one-file-system does
# not protect a home that is itself a mount point, or a bind mount of the
# home's own filesystem, so account-delete must refuse while anything is
# mounted there, before it commits to the deletion, and an interrupted
# deletion must keep the residual home and its marker. Mounted data
# survives every refusal, and the deletion finishes once it is unmounted.
shared="$home_root/.ui-shared-$suffix"
install -d -m 0700 "$shared"; : > "$shared/keep"
refused_delete() {
  local user=$1 what=$2 data=$3
  if "$helper" account-delete "$user" >"$work/out" 2>&1; then fail "account-delete of $user succeeded with $what"; fi
  grep -q 'storage is mounted\|storage is still mounted' "$work/out" || fail "account-delete of $user did not name the mount ($what): $(cat "$work/out")"
  [[ -e $data ]] || fail "account-delete of $user removed data on $what"
}
name 17; u=$REPLY
for what in 'a tmpfs mounted at the home' 'a tmpfs mounted inside the home' 'a same-filesystem bind mount inside the home'; do
  ensure "$u"
  case $what in
    *'at the home') mount -t tmpfs -o size=1m tmpfs "$home_root/$u"; : > "$home_root/$u/keep"; data=$home_root/$u/keep ;;
    *tmpfs*) install -d "$home_root/$u/public_html/data"; mount -t tmpfs -o size=1m tmpfs "$home_root/$u/public_html/data"
      : > "$home_root/$u/public_html/data/keep"; data=$home_root/$u/public_html/data/keep ;;
    *bind*) install -d "$home_root/$u/data"; mount --bind "$shared" "$home_root/$u/data"; data=$home_root/$u/data/keep
      [[ $(stat -c %d -- "$shared") == $(stat -c %d -- "$home_root/$u") ]] || fail 'the bind-mount source is not on the home filesystem' ;;
  esac
  refused_delete "$u" "$what" "$data"
  getent passwd "$u" >/dev/null && [[ ! -e $markers/$u ]] || fail "a refused delete of $u ($what) removed the user or committed the deletion"
  unmount_under "$home_root/$u"
  delete "$u"; assert_absent "$u"
done
[[ -e $shared/keep ]] || fail 'the bind-mount source lost its data'
# Interrupted after userdel, with storage mounted in the residual home.
ensure "$u"; deletion_marker "$u"; userdel "$u" 2>/dev/null || true
install -d "$home_root/$u/data"; mount --bind "$shared" "$home_root/$u/data"
refused_delete "$u" 'a bind mount in a residual home' "$home_root/$u/data/keep"
[[ -f $markers/$u && -d $home_root/$u ]] || fail "an interrupted deletion of $u with a mount in its home cleared the marker or removed the home"
unmount_under "$home_root/$u"
delete "$u"; assert_absent "$u"
[[ -e $shared/keep ]] || fail 'the bind-mount source lost its data during recovery'
pass 'storage mounted in a home: delete refused at the home, inside it and for a same-filesystem bind mount, normal and interrupted; mounted data kept; deletion finished once unmounted'

# A kill inside shadow-utils can remove the account's private group while
# leaving its passwd entry. The creation token must still prove the identity
# after the home is gone; a simple group-membership check cannot recover it.
name 18; u=$REPLY
ensure "$u"; assert_complete "$u"
comment=$(getent passwd "$u" | cut -d: -f5)
[[ $comment =~ ^StePanel\ hosting\ account\ ([0-9a-f]{32})$ ]] || fail 'new account has no creation identity token'
printf 'create %s\n' "${BASH_REMATCH[1]}" > "$markers/$u"
groupdel -f "$u"
[[ -z $(getent group "$u" || true) ]] || fail 'could not stage a missing private group'
[[ $home_root == /home && $u =~ ^ui[0-9]+-[a-zA-Z0-9]+$ ]] || fail 'refusing cleanup outside a generated disposable account home'
rm -rf --one-file-system -- "${home_root:?}/${u:?}"
delete "$u"; assert_absent "$u"
pass 'journaled creation recovered a passwd entry after its private group and home disappeared'

# 8. Random SIGKILL of the real helper during ensure, then during delete.
# Kill delays are drawn from the measured duration of an uninterrupted run,
# and every attempt's exit status is classified: completed (0), killed
# (124/137) or an unexpected failure, which fails the drill.
now_ms() { echo $(( $(date +%s%N) / 1000000 )); }
name 8; u=$REPLY
started=$(now_ms); ensure "$u"; ensure_ms=$(( $(now_ms) - started ))
started=$(now_ms); delete "$u"; delete_ms=$(( $(now_ms) - started ))
assert_absent "$u"
interrupted=0 completed=0
# attempt ACTION MAX_MS: run ACTION under a SIGKILL timer drawn from
# [5 ms, MAX_MS) and classify the outcome.
attempt() {
  local action=$1 max_ms=$2 delay status=0 marker_state user_state group_state home_state
  random_state() {
    marker_state=absent
    if [[ -f $markers/$u && ! -L $markers/$u ]]; then
      marker_state=creation
      [[ $(head -c 7 -- "$markers/$u") != delete ]] || marker_state=deletion
    fi
    user_state=absent; getent passwd "$u" >/dev/null && user_state=present
    group_state=absent; getent group "$u" >/dev/null && group_state=present
    home_state=absent; [[ ! -e $home_root/$u && ! -L $home_root/$u ]] || home_state=present
    printf 'marker=%s user=%s group=%s home=%s' "$marker_state" "$user_state" "$group_state" "$home_state"
  }
  (( max_ms > 10 )) || max_ms=10
  delay=$(awk -v r="$RANDOM" -v m="$max_ms" 'BEGIN { printf "%.3f", (5 + (r % (m - 5))) / 1000 }')
  printf 'random before account-%s %s\n' "$action" "$(random_state)"
  timeout -s KILL "$delay" "$helper" "account-$action" "$u" >"$work/attempt.out" 2>&1 || status=$?
  printf 'random after account-%s delay=%ss status=%s %s\n' "$action" "$delay" "$status" "$(random_state)"
  case $status in
    0) completed=$(( completed + 1 )) ;;
    124|137) interrupted=$(( interrupted + 1 )) ;;
    *) fail "account-$action $u failed unexpectedly (status $status) after an earlier interruption: $(tr '\n' ' ' < "$work/attempt.out")" ;;
  esac
}
for (( round = 1; round <= USERCTL_KILL_ROUNDS; round++ )); do
  attempt ensure "$ensure_ms"
  attempt delete "$delete_ms"
done
(( interrupted >= USERCTL_MIN_INTERRUPTIONS )) ||
  fail "only $interrupted of $(( 2 * USERCTL_KILL_ROUNDS )) kill attempts interrupted the helper (minimum $USERCTL_MIN_INTERRUPTIONS; ensure took ${ensure_ms} ms, delete ${delete_ms} ms)"
ensure "$u"; assert_complete "$u"
delete "$u"; assert_absent "$u"
pass "random SIGKILL: $interrupted confirmed interruptions and $completed completed runs in $(( 2 * USERCTL_KILL_ROUNDS )) attempts (ensure ${ensure_ms} ms, delete ${delete_ms} ms); the next ensure completed the account and the next delete left nothing behind"

# 9. Simultaneous operations on one account and on different accounts.
name 9; u=$REPLY; name 10; v=$REPLY
concurrent_dir=$(mktemp -d "$work/concurrent.XXXXXX")
run_concurrent_ensure() {
  local user=$1 label=$2 attempt=0 started_ms finished_ms status=1
  local output="$concurrent_dir/$label.log" summary="$concurrent_dir/$label.summary"
  started_ms=$(date +%s%3N)
  while (( attempt < 3 )); do
    attempt=$((attempt + 1))
    if STEPANEL_USERCTL_TRACE_LOCK=1 "$helper" account-ensure "$user" >>"$output" 2>&1; then
      status=0
      break
    else
      status=$?
      if (( status != 75 || attempt == 3 )); then break; fi
      printf 'ACCOUNT_LOCK_RETRY action=account-ensure attempt=%s\n' "$attempt" >>"$output"
      sleep "0.$((attempt * 2))"
    fi
  done
  finished_ms=$(date +%s%3N)
  printf 'status=%s elapsed_ms=%s attempts=%s\n' "$status" "$((finished_ms - started_ms))" "$attempt" >"$summary"
  return "$status"
}
run_concurrent_delete() {
  local user=$1 attempt=0 started_ms finished_ms status=1
  started_ms=$(date +%s%3N)
  while (( attempt < 3 )); do
    attempt=$((attempt + 1))
    if STEPANEL_USERCTL_TRACE_LOCK=1 "$helper" account-delete "$user" >>"$concurrent_dir/delete.log" 2>&1; then
      status=0
      break
    else
      status=$?
      if (( status != 75 || attempt == 3 )); then break; fi
      printf 'ACCOUNT_LOCK_RETRY action=account-delete attempt=%s\n' "$attempt" >>"$concurrent_dir/delete.log"
      sleep "0.$((attempt * 2))"
    fi
  done
  finished_ms=$(date +%s%3N)
  printf 'status=%s elapsed_ms=%s attempts=%s\n' "$status" "$((finished_ms - started_ms))" "$attempt" >"$concurrent_dir/delete.summary"
  return "$status"
}
pids=()
for i in 1 2 3 4; do run_concurrent_ensure "$u" "same-$i" & pids+=($!); done
run_concurrent_ensure "$v" different & pids+=($!)
concurrent_failed=0
for pid in "${pids[@]}"; do wait "$pid" || concurrent_failed=1; done
for summary in "$concurrent_dir"/*.summary; do
  printf 'concurrent account invocation: %s ' "$(basename "$summary" .summary)"
  cat "$summary"
  cat "${summary%.summary}.log"
done
(( concurrent_failed == 0 )) || fail 'a concurrent account-ensure failed; see per-invocation status, elapsed time, and lock diagnostics above'
assert_complete "$u"; assert_complete "$v"
before=$(fingerprint "$u")
run_concurrent_ensure "$u" beside-delete & ensure_pid=$!
run_concurrent_delete "$v" & delete_pid=$!
if wait "$ensure_pid"; then ensure_status=0; else ensure_status=$?; fi
if wait "$delete_pid"; then delete_status=0; else delete_status=$?; fi
printf 'ensure beside delete: '; cat "$concurrent_dir/beside-delete.summary"
printf 'delete beside ensure: '; cat "$concurrent_dir/delete.summary"
cat "$concurrent_dir/beside-delete.log" "$concurrent_dir/delete.log"
[[ $ensure_status == 0 && $delete_status == 0 ]] || fail 'account-ensure beside a deletion failed; see helper output and timing above'
[[ $(fingerprint "$u") == "$before" ]] || fail 'a concurrent run changed a complete account'
assert_absent "$v"
pass 'simultaneous operations: one valid account, no destructive race'
delete "$u"; assert_absent "$u"

# 10. Site placement beside account deletion (STP-1211-006). Both take the
# account lock, so either the placement lands first and the deletion
# refuses the account, or the deletion finishes first and the placement
# refuses the missing account. Never a site record naming a deleted user.
#
# Left to the scheduler, the deletion always won (installation smoke
# 48767483490), so the order is chosen: the smoke holds the account lock,
# starts the operation that should win, waits until it is blocked in flock,
# then releases the lock and starts the other one. The first is then the
# only waiter and takes the lock first; the second usually arrives while it
# still holds the lock and has to wait (counted as contended).
account_lock_file=/run/stepanel-userctl.lock
# blocked_in_flock PID waits up to 10 s until PID has a flock child.
blocked_in_flock() {
  local i
  for (( i = 0; i < 200; i++ )); do
    pgrep -P "$1" -x flock >/dev/null && return 0
    kill -0 "$1" 2>/dev/null || return 1
    sleep 0.05
  done
  return 1
}
# Inventory disappearance must preserve an account and its site data.
name 14; u=$REPLY; ensure "$u"
site="uiinventory-$suffix"; sites+=("$site")
"$helper" place "$site" "$u" main public_html >/dev/null
printf 'keep\n' > "$home_root/$u/customer-data"
before=$(fingerprint "$u")
registry_saved="$registry.unavailable-$suffix"
mv -- "$registry" "$registry_saved"
status=0
"$helper" account-delete "$u" >"$work/inventory.out" 2>&1 || status=$?
mv -- "$registry_saved" "$registry"; registry_saved=
(( status != 0 )) || fail 'missing registry allowed account deletion'
[[ $(fingerprint "$u") == "$before" && $(cat "$home_root/$u/customer-data") == keep ]] || fail 'missing registry changed the account or customer data'
"$helper" unplace "$site" "$u" >/dev/null
delete "$u"; assert_absent "$u"
pass 'missing site inventory fails closed without changing identity, home or data'

# A failed NSS enumeration is unknown, never proof that the account is absent.
# Keep the user's group and home intact when getent cannot enumerate passwd.
name 16; u=$REPLY; ensure "$u"
before=$(fingerprint "$u")
getent_wrapper="$work/getent-fail-enumeration"
install -d -m 0700 "$getent_wrapper"
cat > "$getent_wrapper/getent" <<'EOF'
#!/bin/sh
if [ "$#" -eq 1 ] && [ "$1" = "$STEPANEL_TEST_FAIL_GETENT" ]; then
  echo 'mocked NSS enumeration outage' >&2
  exit 2
fi
exec /usr/bin/getent "$@"
EOF
chmod 0700 "$getent_wrapper/getent"
for database in passwd group; do
  status=0
  STEPANEL_TEST_FAIL_GETENT="$database" PATH="$getent_wrapper:$PATH" \
    "$helper" account-delete "$u" >"$work/nss.out" 2>&1 || status=$?
  (( status != 0 )) || fail "$database enumeration failure allowed account deletion"
  grep -q "$database enumeration failed" "$work/nss.out" || fail "$database NSS failure was not identified: $(cat "$work/nss.out")"
  [[ $(fingerprint "$u") == "$before" ]] || fail "$database enumeration failure changed identity or home"
done
delete "$u"; assert_absent "$u"
pass 'incomplete passwd and group NSS inventories fail closed without changing identity or home'

# A bind mount created while deletion waits must be visible once its lock
# is acquired. This exercises the real kernel and installed helper.
name 15; u=$REPLY; ensure "$u"
mkdir -p "$work/late-mount-source" "$home_root/$u/late-mount"
printf 'keep\n' > "$work/late-mount-source/keep"
exec 8>>"$account_lock_file"; flock -w 30 8 || fail 'could not lock for late-mount drill'
"$helper" account-delete "$u" >"$work/late-mount.out" 2>&1 8>&- & late_pid=$!
blocked_in_flock "$late_pid" || fail 'late-mount deletion did not wait for lifecycle lock'
mount --bind "$work/late-mount-source" "$home_root/$u/late-mount"
exec 8>&-
status=0; wait "$late_pid" || status=$?
(( status != 0 )) || fail 'deletion succeeded with a host-visible late bind mount'
getent passwd "$u" >/dev/null || fail 'late bind mount did not preserve Unix identity'
[[ $(cat "$work/late-mount-source/keep") == keep ]] || fail 'late bind mount lost source data'
mountpoint -q "$home_root/$u/late-mount" || fail 'late bind mount disappeared from host topology'
umount "$home_root/$u/late-mount"
delete "$u"; assert_absent "$u"
pass 'mount created while waiting is preserved and deletion is refused'

placed=0 refused=0 contended=0
for (( round = 1; round <= 6; round++ )); do
  name "$(( 20 + round ))"; u=$REPLY
  site="uip${round}-$suffix"; sites+=("$site")
  ensure "$u"
  if (( round % 2 )); then first=place; else first=delete; fi
  exec 8>>"$account_lock_file"
  flock -w 30 8 || fail "round $round: could not take the account lock"
  # The helpers must not inherit fd 8: it shares the smoke's lock.
  if [[ $first == place ]]; then
    "$helper" place "$site" "$u" main public_html >/dev/null 2>&1 8>&- & place_pid=$!
    blocked_in_flock "$place_pid" || fail "round $round: place never waited for the account lock"
    exec 8>&-
    "$helper" account-delete "$u" >/dev/null 2>&1 & delete_pid=$!
    blocked_in_flock "$delete_pid" && contended=$(( contended + 1 ))
  else
    "$helper" account-delete "$u" >/dev/null 2>&1 8>&- & delete_pid=$!
    blocked_in_flock "$delete_pid" || fail "round $round: account-delete never waited for the account lock"
    exec 8>&-
    "$helper" place "$site" "$u" main public_html >/dev/null 2>&1 & place_pid=$!
    blocked_in_flock "$place_pid" && contended=$(( contended + 1 ))
  fi
  place_status=0 delete_status=0
  wait "$place_pid" || place_status=$?
  wait "$delete_pid" || delete_status=$?
  if [[ -e $registry/$site/location ]]; then
    getent passwd "$u" >/dev/null || fail "round $round: site $site is recorded in $u, which was deleted"
    [[ $first == place ]] || fail "round $round: placement recorded although account-delete took the lock first"
    (( place_status == 0 && delete_status != 0 )) || fail "round $round: placement recorded with place=$place_status delete=$delete_status"
    placed=$(( placed + 1 ))
    "$helper" unplace "$site" "$u" >/dev/null 2>&1 || fail "round $round: could not unplace $site"
    delete "$u"
  else
    [[ $first == delete ]] || fail "round $round: no placement although place took the lock first (place=$place_status delete=$delete_status)"
    (( place_status != 0 && delete_status == 0 )) || fail "round $round: no placement with place=$place_status delete=$delete_status"
    refused=$(( refused + 1 ))
  fi
  assert_absent "$u"
done
(( placed == 3 && refused == 3 )) || fail "place beside account-delete: expected 3 rounds of each order, got $placed placements first and $refused deletions first"
pass "place beside account-delete: $placed placements first (deletion refused), $refused deletions first (placement refused), $contended of 6 with the second operation waiting on the lock; no record ever named a deleted user"

# 11. userdel keeps the private group because another user has it as its
# primary group (STP-1211-005): the deletion reports it, keeps its marker,
# and the next delete finishes once that use is gone.
name 27; u=$REPLY; ensure "$u"
useradd --no-create-home --gid "$u" --shell /usr/sbin/nologin "${u}g"; names+=("${u}g")
if "$helper" account-delete "$u" >"$work/out" 2>&1; then fail "account-delete $u succeeded while its group was in use"; fi
grep -q 'still in use' "$work/out" || fail "account-delete did not report the group in use: $(tr '\n' ' ' < "$work/out")"
! getent passwd "$u" >/dev/null || fail "account-delete left user $u"
getent group "$u" >/dev/null || fail "account-delete removed a group still in use"
[[ -e $markers/$u ]] || fail "account-delete cleared its marker with group $u left behind"
if "$helper" account-ensure "$u" >/dev/null 2>&1; then fail "account-ensure adopted a group left by an unfinished deletion"; fi
userdel "${u}g"
delete "$u"; assert_absent "$u"
pass 'group kept by userdel: the deletion was reported, kept its marker and finished on the next run'

# 12. Existing unrelated accounts are never modified or deleted, even with a
# stale marker naming them.
name 11; u=$REPLY
useradd --create-home --home-dir "$home_root/$u" --shell /bin/bash --user-group "$u"
before=$(fingerprint "$u")
if "$helper" account-ensure "$u" >/dev/null 2>&1; then fail 'ensure adopted an unrelated user'; fi
if "$helper" account-delete "$u" >/dev/null 2>&1; then fail 'delete accepted an unrelated user'; fi
marker "$u"
if "$helper" account-ensure "$u" >/dev/null 2>&1; then fail 'ensure adopted an unrelated user with a stale marker'; fi
if "$helper" account-delete "$u" >/dev/null 2>&1; then fail 'delete removed an unrelated user with a stale marker'; fi
[[ $(fingerprint "$u") == "$before" ]] || fail 'an unrelated user was modified'
name 12; w=$REPLY
useradd --system --no-create-home --home-dir "$home_root/$w" --shell /usr/sbin/nologin --user-group "$w"
(( $(id -u "$w") < $(uid_min) )) || fail 'could not stage a system-range account'
before=$(fingerprint "$w"); marker "$w"
if "$helper" account-ensure "$w" >/dev/null 2>&1; then fail 'ensure adopted a system account'; fi
if "$helper" account-delete "$w" >/dev/null 2>&1; then fail 'delete removed a system account'; fi
[[ $(fingerprint "$w") == "$before" ]] || fail 'a system account was modified'
name 13; x=$REPLY; groupadd "$x"; useradd --no-create-home --gid "$x" --shell /bin/sh "${x}m"; names+=("${x}m"); marker "$x"
if "$helper" account-ensure "$x" >/dev/null 2>&1; then fail 'ensure took over a group that is another user'"'"'s primary group'; fi
getent group "$x" >/dev/null || fail 'a group in use as a primary group was deleted'
name 28; u=$REPLY; stage_creation_journal "$u"
replacement_gid=$((staged_gid + 1))
replacement_passwd_entries=$(getent passwd) || fail 'could not enumerate passwd entries for the replacement-group fixture'
replacement_group_entries=$(getent group) || fail 'could not enumerate group entries for the replacement-group fixture'
replacement_gid_in_use() {
  local gid=$1 used=0 status
  if awk -F: -v gid="$gid" '$3 == gid { found=1 } END { exit found ? 0 : 1 }' <<<"$replacement_group_entries"; then
    used=1
  else
    status=$?
    (( status == 1 )) || fail 'could not inspect group entries for the replacement-group fixture'
  fi
  if awk -F: -v gid="$gid" '$4 == gid { found=1 } END { exit found ? 0 : 1 }' <<<"$replacement_passwd_entries"; then
    used=1
  else
    status=$?
    (( status == 1 )) || fail 'could not inspect passwd entries for the replacement-group fixture'
  fi
  (( used == 1 ))
}
while replacement_gid_in_use "$replacement_gid"; do
  replacement_gid=$((replacement_gid + 1))
done
groupadd --gid "$replacement_gid" "$u"
if "$helper" account-ensure "$u" >"$work/out" 2>&1; then fail 'ensure deleted or adopted a replacement group with another GID'; fi
[[ $(getent group "$u" | cut -d: -f3) == "$replacement_gid" ]] || fail 'replacement group identity changed during recovery'
! getent passwd "$u" >/dev/null || fail 'replacement group recovery created a Unix account'
[[ ! -e $home_root/$u && -f $markers/$u ]] || fail 'replacement group recovery removed storage or cleared its journal'
groupdel "$u"; rm -f -- "$markers/$u"
pass 'existing unrelated accounts, system accounts and groups in use were left unchanged; replaced private GIDs were preserved'

# 13. A deletion journal must not authorize cleanup of a same-name group or
# home directory recreated by an administrator after the original account
# disappeared. Keep the original identity and home metadata in the durable
# record, then independently replace each artifact and verify recovery fails
# without touching the replacement.
stage_deletion_snapshot() {
  local user=$1 passwd_entry group_entry metadata device inode uid gid
  passwd_entry=$(getent passwd "$user") || fail "could not snapshot $user passwd entry"
  group_entry=$(getent group "$user" || true)
  metadata=$(stat -c '%d:%i:%u:%g' -- "$home_root/$user") || fail "could not snapshot $user home identity"
  IFS=: read -r device inode uid gid <<<"$metadata"
  printf 'delete\n%s\n%s\n%s:%s\n%s:%s\n' \
    "$passwd_entry" "${group_entry:-missing}" "$device" "$inode" "$uid" "$gid" \
    > "$markers/$user"
  sync -- "$markers/$user" || fail "could not persist $user deletion fixture"
}

name 29; u=$REPLY; ensure "$u"; stage_deletion_snapshot "$u"
original_gid=$(getent group "$u" | cut -d: -f3)
userdel "$u" || fail 'could not stage a missing user with a deletion journal'
groupdel "$u" 2>/dev/null || true
replacement_gid=$((original_gid + 1))
replacement_group_entries=$(getent group) || fail 'could not enumerate groups for replacement identity test'
while awk -F: -v gid="$replacement_gid" '$3 == gid { found=1 } END { exit found ? 0 : 1 }' <<<"$replacement_group_entries"; do
  replacement_gid=$((replacement_gid + 1))
done
groupadd --gid "$replacement_gid" "$u"
if "$helper" account-delete "$u" >"$work/replacement-group.out" 2>&1; then
  fail 'deletion recovery accepted a replacement same-name group'
fi
[[ $(getent group "$u" | cut -d: -f3) == "$replacement_gid" && -d $home_root/$u && -f $markers/$u ]] || \
  fail 'replacement group recovery changed its group, original home or journal'
groupdel "$u" || fail 'could not remove the replacement group fixture'
rm -rf --one-file-system -- "${home_root:?}/${u:?}"
rm -f -- "$markers/$u"

name 30; u=$REPLY; ensure "$u"; stage_deletion_snapshot "$u"
userdel "$u" || fail 'could not stage home replacement fixture'
groupdel "$u" 2>/dev/null || true
saved_home="$work/original-home-$u"
mv -- "$home_root/$u" "$saved_home"
install -d -o root -g root -m 0711 "$home_root/$u"
printf 'administrator replacement\n' > "$home_root/$u/keep"
if "$helper" account-delete "$u" >"$work/replacement-home.out" 2>&1; then
  fail 'deletion recovery accepted a replacement residual home'
fi
[[ -f $home_root/$u/keep && -d $saved_home && -f $markers/$u ]] || \
  fail 'replacement home recovery changed either home or cleared its journal'
rm -rf --one-file-system -- "${home_root:?}/${u:?}" "$saved_home"
rm -f -- "$markers/$u"
pass 'deletion recovery preserved replacement same-name groups and replacement homes for operator review'

echo 'userctl interruption smoke passed'
