# shellcheck shell=bash
# Control-plane database and audit continuity transaction for install.sh.
#
# An upgrade replaces the binary and then starts it; the new binary migrates
# the control-plane schema (and re-seals secrets) before its health check
# runs. If that check fails, restoring only the binary leaves the previous
# release facing a database it refuses or cannot read. These functions make
# the rollback cover the database and audit continuity pair too:
#
#   control_plane_txn_begin DB TXN_DIR [AUDIT_LOG] while every StePanel process is stopped
#   control_plane_txn_rollback           after stopping the candidate's processes
#   control_plane_txn_resume TXN_DIR     operator recovery after a retained rollback
#
# Snapshots are taken while nothing has the files open, so rollback needs no
# StePanel binary and runs no migration. The SQLite file set (database, -wal,
# -shm) and audit log/state pair are restored together. Candidate database and
# audit evidence are retained instead of deleted for diagnosis.
#
# Recovery contract:
#
#  * begin records a versioned manifest (meta, format=4) saying, for each of
#    the five members, whether it existed and, if so, its size, SHA-256 and
#    access metadata (owner, group, mode, extended ACL and extended attributes
#    when getfattr is available). format=3 manifests lack the extended-attribute
#    fingerprint; format=2 manifests have no access metadata. Their snapshots'
#    own owner, group and mode are used instead, and unavailable metadata tools
#    are recorded as unchecked rather than guessed.
#    Rollback and resume validate the whole retained snapshot against it
#    before touching any active file, so a missing, extra, truncated or
#    altered member is refused instead of being read as "originally absent".
#  * The database file set and the audit pair are each restored under a
#    durable progress record (db-restore, audit-restore) written before their
#    first mutation. It pins where candidate evidence went and is cleared only
#    after the restored files and their directory are synced and verified, so
#    a retry can never skip a failed durability step because the bytes
#    already match, and never preserves restored bytes as candidate evidence.
#  * A record that is visible may still be unpublished: its directory sync may
#    have failed. Every attempt re-syncs the record and the transaction
#    directory before acting on either, including on a record's absence.
#  * Success also requires the original access metadata, repaired in place, and
#    a sync of every active file and directory, whichever path led there.
#  * A mixed or unverified state is never reported restored.

CONTROL_PLANE_TXN_DB=
CONTROL_PLANE_TXN_DIR=
CONTROL_PLANE_TXN_EXISTED=0
CONTROL_PLANE_TXN_AUDIT_LOG=
CONTROL_PLANE_TXN_ACTIVE=0
CONTROL_PLANE_TXN_MEMBERS=(db db-wal db-shm audit audit.state)

# control_plane_txn_space_need DIR BYTES accumulates BYTES against the
# filesystem holding DIR, so separate transaction, data and audit volumes are
# each checked against their own free space.
control_plane_txn_space_need() {
  local directory=$1 bytes=$2 device
  (( bytes > 0 )) || return 0
  device=$(stat -c %d -- "$directory") || { echo "Could not inspect the filesystem of $directory." >&2; return 1; }
  CONTROL_PLANE_TXN_SPACE_NEEDED[$device]=$(( ${CONTROL_PLANE_TXN_SPACE_NEEDED[$device]:-0} + bytes ))
  CONTROL_PLANE_TXN_SPACE_DIR[$device]=$directory
}

control_plane_txn_file_size() {
  if [[ -f $1 && ! -L $1 ]]; then stat -c %s -- "$1"; else echo 0; fi
}

# control_plane_txn_member_source MEMBER prints the active path a manifest
# member is snapshotted from.
control_plane_txn_member_source() {
  case $1 in
    db) printf '%s\n' "$CONTROL_PLANE_TXN_DB" ;;
    db-wal|db-shm) printf '%s\n' "$CONTROL_PLANE_TXN_DB-${1#db-}" ;;
    audit) printf '%s\n' "$CONTROL_PLANE_TXN_AUDIT_LOG" ;;
    audit.state) printf '%s\n' "$CONTROL_PLANE_TXN_AUDIT_LOG.state" ;;
    *) return 1 ;;
  esac
}

control_plane_txn_digest() {
  local output
  output=$(sha256sum -- "$1") || return 1
  printf '%s\n' "${output%% *}"
}

# control_plane_txn_acl FILE prints "none", the SHA-256 of the extended ACL, or
# "unchecked" when this host has no ACL tools.
control_plane_txn_acl() {
  local acl
  command -v getfacl >/dev/null 2>&1 && command -v setfacl >/dev/null 2>&1 || { echo unchecked; return 0; }
  acl=$(getfacl --absolute-names --omit-header --numeric --skip-base -- "$1") || return 1
  [[ -n $acl ]] || { echo none; return 0; }
  acl=$(sha256sum <<< "$acl") || return 1
  printf '%s\n' "${acl%% *}"
}

# control_plane_txn_xattrs FILE prints "none", the SHA-256 of all extended
# attributes (including security.selinux), or "unchecked" when getfattr is not
# installed. A read failure is an error, not evidence that there are no attrs.
control_plane_txn_xattrs() {
  local attrs
  if ! command -v getfattr >/dev/null 2>&1; then
    echo unchecked
    return 0
  fi
  attrs=$(getfattr --absolute-names --dump --match=- --encoding=hex -- "$1") || return 1
  attrs=${attrs#*$'\n'} # omit the filename header; hash only attribute names/values
  [[ $attrs == *'='* ]] || { echo none; return 0; }
  attrs=$(LC_ALL=C sort <<< "$attrs") || return 1
  attrs=$(sha256sum <<< "$attrs") || return 1
  printf '%s\n' "${attrs%% *}"
}

# control_plane_txn_access FILE prints "UID:GID:MODE ACL XATTRS".
control_plane_txn_access() {
  local owner acl xattrs
  owner=$(stat -c '%u:%g:%a' -- "$1") && acl=$(control_plane_txn_acl "$1") &&
    xattrs=$(control_plane_txn_xattrs "$1") || return 1
  printf '%s %s %s\n' "$owner" "$acl" "$xattrs"
}

# control_plane_txn_access_matches WANT GOT compares two access descriptions.
# An ACL that was never recorded is not compared; a recorded one that cannot be
# read now does not match.
control_plane_txn_access_matches() {
  local wanted_owner wanted_acl wanted_xattrs actual_owner actual_acl actual_xattrs
  read -r wanted_owner wanted_acl wanted_xattrs <<< "$1"
  read -r actual_owner actual_acl actual_xattrs <<< "$2"
  [[ $wanted_owner == "$actual_owner" ]] || return 1
  [[ $wanted_acl == unchecked || $wanted_acl == "$actual_acl" || ( $wanted_acl == none && $actual_acl == unchecked ) ]] || return 1
  [[ -z $wanted_xattrs || $wanted_xattrs == unchecked || $wanted_xattrs == "$actual_xattrs" || ( $wanted_xattrs == none && $actual_xattrs == unchecked ) ]]
}

# Restore only changed extended attributes from SNAPSHOT. Copying all metadata
# can fail on filesystems that expose security.selinux but deny relabelling in
# the current namespace; avoid touching unchanged labels while still refusing
# to certify an attribute that actually could not be restored.
control_plane_txn_restore_xattrs() {
  local snapshot=$1 active=$2 attrs line name value
  local -A wanted=() current=()
  if ! command -v getfattr >/dev/null 2>&1 || ! command -v setfattr >/dev/null 2>&1; then
    echo "Extended attributes changed on $active, but getfattr/setfattr are unavailable." >&2
    return 1
  fi
  attrs=$(getfattr --absolute-names --dump --match=- --encoding=hex -- "$snapshot") || return 1
  while IFS= read -r line; do
    [[ $line == *=* ]] || continue
    name=${line%%=*}; value=${line#*=}; wanted[$name]=$value
  done <<< "${attrs#*$'\n'}"
  attrs=$(getfattr --absolute-names --dump --match=- --encoding=hex -- "$active") || return 1
  while IFS= read -r line; do
    [[ $line == *=* ]] || continue
    name=${line%%=*}; value=${line#*=}; current[$name]=$value
  done <<< "${attrs#*$'\n'}"
  for name in "${!current[@]}"; do
    [[ -n ${wanted[$name]+x} ]] || setfattr -x "$name" -- "$active" || return 1
  done
  for name in "${!wanted[@]}"; do
    [[ ${current[$name]:-} == "${wanted[$name]}" ]] || setfattr -n "$name" -v "${wanted[$name]}" -- "$active" || return 1
  done
}

# control_plane_txn_wanted_access MEMBER prints the access metadata the active
# file must have. Only meaningful after control_plane_txn_validate_snapshot.
control_plane_txn_wanted_access() {
  local meta=$CONTROL_PLANE_TXN_DIR/meta format owner access
  format=$(control_plane_txn_record_value "$meta" format) || return 1
  if [[ $format == 2 ]]; then
    owner=$(stat -c '%u:%g:%a' -- "$CONTROL_PLANE_TXN_DIR/$1") || return 1
    printf '%s unchecked unchecked\n' "$owner"
  elif [[ $format == 3 ]]; then
    access=$(control_plane_txn_record_value "$meta" "access.$1") || return 1
    # Format 3 recorded ACLs but did not fingerprint other extended attributes.
    printf '%s unchecked\n' "$access"
  else
    control_plane_txn_record_value "$meta" "access.$1"
  fi
}

control_plane_txn_begin() {
  local db=$1 txn=$2 audit_log=${3:-} suffix db_bytes=0 audit_bytes=0 available audit_path device size
  local member source snapshot digest access snapshot_access
  local -a manifest=()
  local -A CONTROL_PLANE_TXN_SPACE_NEEDED=() CONTROL_PLANE_TXN_SPACE_DIR=()
  [[ -n $db && -n $txn ]] || { echo 'control_plane_txn_begin requires DB and TXN_DIR' >&2; return 1; }
  [[ $db == /* && $db != *$'\n'* && $db != *$'\r'* ]] || { echo 'The control-plane database path must be absolute and contain no newlines.' >&2; return 1; }
  CONTROL_PLANE_TXN_DB=$db
  CONTROL_PLANE_TXN_DIR=$txn/control-plane
  CONTROL_PLANE_TXN_AUDIT_LOG=$audit_log
  CONTROL_PLANE_TXN_EXISTED=0
  if [[ -e $db || -L $db ]]; then
    [[ -f $db && ! -L $db ]] || { echo "Refusing unexpected control-plane database at $db." >&2; return 1; }
    CONTROL_PLANE_TXN_EXISTED=1
  else
    # Without a database, a -wal or -shm file is not part of any recoverable
    # state; recording it would make "originally absent" ambiguous.
    for suffix in -wal -shm; do
      if [[ -e $db$suffix || -L $db$suffix ]]; then
        echo "Refusing to snapshot $db$suffix without its database $db; remove the stray SQLite file first." >&2
        return 1
      fi
    done
  fi
  if [[ -n $audit_log ]]; then
    [[ $audit_log == /* && $audit_log != *$'\n'* && $audit_log != *$'\r'* ]] || {
      echo 'The audit log path for installer rollback must be absolute and contain no newlines.' >&2
      return 1
    }
    for suffix in '' .state; do
      audit_path=$audit_log$suffix
      if [[ -e $audit_path || -L $audit_path ]]; then
        [[ -f $audit_path && ! -L $audit_path ]] || { echo "Refusing unexpected audit continuity file at $audit_path." >&2; return 1; }
      fi
    done
  fi
  install -d -m 0700 "$CONTROL_PLANE_TXN_DIR" || { echo "Could not create the control-plane transaction directory $CONTROL_PLANE_TXN_DIR." >&2; return 1; }
  for member in "${CONTROL_PLANE_TXN_MEMBERS[@]}" meta db-restore audit-restore; do
    if [[ -e $CONTROL_PLANE_TXN_DIR/$member || -L $CONTROL_PLANE_TXN_DIR/$member ]]; then
      echo "Refusing to reuse $CONTROL_PLANE_TXN_DIR: it already holds $member from another transaction." >&2
      return 1
    fi
  done
  # Space: the transaction volume holds the SQLite and audit snapshots; the
  # database volume needs room to copy the snapshot back (the candidate is
  # renamed aside); the audit volume needs room for the preserved candidate
  # pair (estimated from the current pair) plus the staged restoration.
  if (( CONTROL_PLANE_TXN_EXISTED )); then
    for suffix in '' -wal -shm; do
      size=$(control_plane_txn_file_size "$db$suffix") || return 1
      db_bytes=$(( db_bytes + size ))
    done
  fi
  if [[ -n $audit_log ]]; then
    for suffix in '' .state; do
      size=$(control_plane_txn_file_size "$audit_log$suffix") || return 1
      audit_bytes=$(( audit_bytes + size ))
    done
  fi
  control_plane_txn_space_need "$CONTROL_PLANE_TXN_DIR" $(( db_bytes + audit_bytes )) || return 1
  if (( db_bytes > 0 )); then
    control_plane_txn_space_need "$(dirname -- "$db")" "$db_bytes" || return 1
  fi
  if (( audit_bytes > 0 )); then
    control_plane_txn_space_need "$(dirname -- "$audit_log")" $(( audit_bytes * 2 )) || return 1
  fi
  for device in "${!CONTROL_PLANE_TXN_SPACE_NEEDED[@]}"; do
    available=$(stat -f -c '%a * %S' -- "${CONTROL_PLANE_TXN_SPACE_DIR[$device]}") || {
      echo "Could not inspect free space for ${CONTROL_PLANE_TXN_SPACE_DIR[$device]}." >&2
      return 1
    }
    available=$(( available ))
    if (( available < CONTROL_PLANE_TXN_SPACE_NEEDED[$device] )); then
      echo "Not enough space on the filesystem holding ${CONTROL_PLANE_TXN_SPACE_DIR[$device]} for the control-plane rollback (${CONTROL_PLANE_TXN_SPACE_NEEDED[$device]} bytes needed, $available available)." >&2
      return 1
    fi
  done
  # Snapshot every member that exists while all StePanel writers are stopped.
  # The audit event log and its signed continuity state are a single
  # consistency unit with the database: candidate startup can append events
  # after the database snapshot, so both are restored/preserved together.
  # Each copy is compared with its source and made durable, then described in
  # the manifest; rollback trusts only the manifest, never which snapshot files
  # happen to be present later.
  for member in "${CONTROL_PLANE_TXN_MEMBERS[@]}"; do
    if [[ $member == audit* && -z $audit_log ]]; then
      manifest+=("member.$member=absent")
      continue
    fi
    source=$(control_plane_txn_member_source "$member") || return 1
    snapshot=$CONTROL_PLANE_TXN_DIR/$member
    if [[ ! -e $source && ! -L $source ]]; then
      manifest+=("member.$member=absent")
      continue
    fi
    [[ -f $source && ! -L $source ]] || { echo "Refusing unexpected file at $source." >&2; return 1; }
    if ! cp -a -- "$source" "$snapshot" || ! cmp -s -- "$source" "$snapshot" || ! sync -- "$snapshot"; then
      echo "Could not make a verified, durable snapshot of $source." >&2
      return 1
    fi
    size=$(stat -c %s -- "$snapshot") && digest=$(control_plane_txn_digest "$snapshot") || {
      echo "Could not describe the snapshot of $source." >&2
      return 1
    }
    access=$(control_plane_txn_access "$source") && snapshot_access=$(control_plane_txn_access "$snapshot") || {
      echo "Could not read the access metadata of $source." >&2
      return 1
    }
    [[ $access == "$snapshot_access" ]] || {
      echo "The snapshot of $source did not keep its owner, mode and ACL ($access, snapshot $snapshot_access)." >&2
      return 1
    }
    manifest+=("member.$member=present $size $digest" "access.$member=$access")
  done
  sync -- "$CONTROL_PLANE_TXN_DIR" || { echo "Could not make the control-plane snapshot directory $CONTROL_PLANE_TXN_DIR durable." >&2; return 1; }
  control_plane_txn_write_record "$CONTROL_PLANE_TXN_DIR/meta" \
    format=4 "db=$db" "existed=$CONTROL_PLANE_TXN_EXISTED" "audit_log=$audit_log" "${manifest[@]}" || {
    echo "Could not record the control-plane snapshot manifest in $CONTROL_PLANE_TXN_DIR." >&2
    return 1
  }
  # The snapshot is useless after a crash if its directories were never
  # published, so confirm them before the upgrade may change anything.
  if ! sync -- "$txn" || ! sync -- "$(dirname -- "$txn")"; then
    echo "Could not make the installer transaction directory $txn durable." >&2
    return 1
  fi
  CONTROL_PLANE_TXN_ACTIVE=1
}

# control_plane_txn_write_record PATH LINE... atomically and durably writes a
# small key=value record inside the transaction directory.
control_plane_txn_write_record() {
  local path=$1 temporary
  shift
  temporary=$(mktemp "$path.XXXXXX") || return 1
  if ! printf '%s\n' "$@" > "$temporary" || ! sync -- "$temporary" || ! mv -fT -- "$temporary" "$path" || ! sync -- "$(dirname -- "$path")"; then
    rm -f -- "$temporary" # best-effort: the record was not published
    return 1
  fi
}

control_plane_txn_record_value() {
  local path=$1 key=$2 line
  while IFS= read -r line; do
    if [[ $line == "$key="* ]]; then
      printf '%s\n' "${line#*=}"
      return 0
    fi
  done < "$path"
  return 1
}

control_plane_txn_exists() { [[ -e $1 || -L $1 ]]; }

# control_plane_txn_read_progress NAME EVIDENCE_BASE KEY... validates a progress
# record completely: a regular file holding exactly the named keys in order,
# with evidence pinned beside EVIDENCE_BASE. It sets control_plane_txn_aside and
# control_plane_txn_phase.
control_plane_txn_read_progress() {
  local path=$CONTROL_PLANE_TXN_DIR/$1 base=$2 index=0 key stamp
  local -a lines=()
  shift 2
  control_plane_txn_aside='' control_plane_txn_phase=''
  [[ -f $path && ! -L $path ]] && mapfile -t lines < "$path" && (( ${#lines[@]} == $# )) || return 1
  for key in "$@"; do
    [[ ${lines[$index]} == "$key="* ]] || return 1
    printf -v "control_plane_txn_$key" '%s' "${lines[$index]#*=}"
    index=$((index + 1))
  done
  stamp=${control_plane_txn_aside#"$base.failed-upgrade-"}
  [[ $control_plane_txn_aside == "$base.failed-upgrade-$stamp" && $stamp =~ ^[0-9]{8}T[0-9]{6}\.[0-9]{9}$ ]]
}

# control_plane_txn_confirm_progress makes the visible transaction state the
# durable one before anything relies on it. It covers a record whose
# publication sync failed and one whose removal sync failed.
control_plane_txn_confirm_progress() {
  local progress=$CONTROL_PLANE_TXN_DIR/db-restore
  if control_plane_txn_exists "$progress"; then
    control_plane_txn_read_progress db-restore "$CONTROL_PLANE_TXN_DB" aside phase &&
      [[ $control_plane_txn_phase == moving || $control_plane_txn_phase == restoring ]] || {
      echo "The database restore progress record $progress is unreadable; refusing to continue." >&2
      return 1
    }
    sync -- "$progress" || { echo "Could not make $progress durable; no active file was changed by this attempt." >&2; return 1; }
  fi
  progress=$CONTROL_PLANE_TXN_DIR/audit-restore
  if control_plane_txn_exists "$progress"; then
    [[ -n $CONTROL_PLANE_TXN_AUDIT_LOG ]] && control_plane_txn_read_progress audit-restore "$CONTROL_PLANE_TXN_AUDIT_LOG" aside || {
      echo "The audit restore progress record $progress is unreadable; refusing to continue." >&2
      return 1
    }
    sync -- "$progress" || { echo "Could not make $progress durable; no active file was changed by this attempt." >&2; return 1; }
  fi
  sync -- "$CONTROL_PLANE_TXN_DIR" || {
    echo "Could not make the rollback progress in $CONTROL_PLANE_TXN_DIR durable; no active file was changed by this attempt." >&2
    return 1
  }
}

# control_plane_txn_clear_progress NAME removes a finished record durably. If
# only the directory sync fails, the next attempt's confirm step repeats it.
control_plane_txn_clear_progress() {
  if ! rm -f -- "$CONTROL_PLANE_TXN_DIR/$1" || ! sync -- "$CONTROL_PLANE_TXN_DIR"; then
    echo "Could not durably clear the $1 progress record; rerunning recovery is safe." >&2
    return 1
  fi
}

# control_plane_txn_validate_snapshot proves the retained snapshot is exactly
# the one begin recorded: every member the manifest lists as present is a
# regular file of the recorded size and digest, every member recorded absent
# has no snapshot file, and the database flag agrees with the main file. It
# runs before any active file is renamed, copied or removed.
control_plane_txn_validate_snapshot() {
  local meta=$CONTROL_PLANE_TXN_DIR/meta member value state size digest extra snapshot actual format
  local refuse="The control-plane rollback snapshot in $CONTROL_PLANE_TXN_DIR is not the one recorded at the start of the upgrade"
  [[ -f $meta && ! -L $meta ]] || { echo "$refuse: its manifest $meta is missing. No active file was changed." >&2; return 1; }
  format=$(control_plane_txn_record_value "$meta" format) && [[ $format == 2 || $format == 3 || $format == 4 ]] || {
    echo "$refuse: $meta has no supported manifest. No active file was changed." >&2
    return 1
  }
  value=$(control_plane_txn_record_value "$meta" db) && [[ $value == "$CONTROL_PLANE_TXN_DB" ]] || { echo "$refuse: the recorded database path differs. No active file was changed." >&2; return 1; }
  value=$(control_plane_txn_record_value "$meta" audit_log) && [[ $value == "$CONTROL_PLANE_TXN_AUDIT_LOG" ]] || { echo "$refuse: the recorded audit path differs. No active file was changed." >&2; return 1; }
  value=$(control_plane_txn_record_value "$meta" existed) && [[ $value == "$CONTROL_PLANE_TXN_EXISTED" ]] || { echo "$refuse: the database flag disagrees with this transaction. No active file was changed." >&2; return 1; }
  for member in "${CONTROL_PLANE_TXN_MEMBERS[@]}"; do
    snapshot=$CONTROL_PLANE_TXN_DIR/$member
    value=$(control_plane_txn_record_value "$meta" "member.$member") || { echo "$refuse: member $member is not described. No active file was changed." >&2; return 1; }
    read -r state size digest extra <<< "$value"
    case $state in
      absent)
        [[ -z ${size:-} ]] || { echo "$refuse: member $member is described incorrectly. No active file was changed." >&2; return 1; }
        if [[ -e $snapshot || -L $snapshot ]]; then
          echo "$refuse: member $member was absent before the upgrade but a snapshot file exists. No active file was changed." >&2
          return 1
        fi
        ;;
      present)
        [[ $size =~ ^[0-9]+$ && $digest =~ ^[0-9a-f]{64}$ && -z ${extra:-} ]] || { echo "$refuse: member $member is described incorrectly. No active file was changed." >&2; return 1; }
        [[ -f $snapshot && ! -L $snapshot && -r $snapshot ]] || { echo "$refuse: member $member is missing or not a readable regular file. No active file was changed." >&2; return 1; }
        actual=$(stat -c %s -- "$snapshot") && [[ $actual == "$size" ]] || { echo "$refuse: member $member has ${actual:-an unreadable} size, expected $size bytes. No active file was changed." >&2; return 1; }
        actual=$(control_plane_txn_digest "$snapshot") && [[ $actual == "$digest" ]] || { echo "$refuse: member $member does not match its recorded SHA-256. No active file was changed." >&2; return 1; }
        if [[ $format == 3 || $format == 4 ]]; then
          value=$(control_plane_txn_record_value "$meta" "access.$member") || {
            echo "$refuse: the access metadata of member $member is not described. No active file was changed." >&2
            return 1
          }
          if [[ $format == 3 ]]; then
            [[ $value =~ ^[0-9]+:[0-9]+:[0-7]{1,4}\ (none|unchecked|[0-9a-f]{64})$ ]] || {
              echo "$refuse: the format 3 access metadata of member $member is malformed. No active file was changed." >&2
              return 1
            }
          else
            [[ $value =~ ^[0-9]+:[0-9]+:[0-7]{1,4}\ (none|unchecked|[0-9a-f]{64})\ (none|unchecked|[0-9a-f]{64})$ ]] || {
              echo "$refuse: the format 4 access metadata of member $member is malformed. No active file was changed." >&2
              return 1
            }
          fi
          actual=$(control_plane_txn_access "$snapshot") && control_plane_txn_access_matches "$value" "$actual" ||
            { echo "$refuse: member $member has access metadata ${actual:-that cannot be read}, expected $value. No active file was changed." >&2; return 1; }
        fi
        ;;
      *)
        echo "$refuse: member $member is described incorrectly. No active file was changed." >&2
        return 1
        ;;
    esac
    case $member in
      db) [[ ($state == present && $CONTROL_PLANE_TXN_EXISTED == 1) || ($state == absent && $CONTROL_PLANE_TXN_EXISTED == 0) ]] ||
            { echo "$refuse: the database flag disagrees with the database member. No active file was changed." >&2; return 1; } ;;
      db-*) [[ $state == absent || $CONTROL_PLANE_TXN_EXISTED == 1 ]] ||
            { echo "$refuse: member $member is recorded without its database. No active file was changed." >&2; return 1; } ;;
      audit*) [[ $state == absent || -n $CONTROL_PLANE_TXN_AUDIT_LOG ]] ||
            { echo "$refuse: member $member is recorded without an audit path. No active file was changed." >&2; return 1; } ;;
    esac
  done
}

# control_plane_txn_restore_access gives every restored or untouched active file
# its original owner, group, mode and ACL. A candidate can change these without
# changing a byte, and the previous release may then be unable to write. The
# files already hold the original bytes, so they are repaired in place and no
# candidate evidence is involved; repeating it is harmless.
control_plane_txn_restore_access() {
  local member active wanted actual snapshot owner mode wanted_acl wanted_xattrs actual_owner actual_acl actual_xattrs
  for member in "${CONTROL_PLANE_TXN_MEMBERS[@]}"; do
    [[ -e $CONTROL_PLANE_TXN_DIR/$member ]] || continue
    active=$(control_plane_txn_member_source "$member") || return 1
    [[ -f $active && ! -L $active ]] || { echo "Restored file $active is missing or not a regular file." >&2; return 1; }
    wanted=$(control_plane_txn_wanted_access "$member") && actual=$(control_plane_txn_access "$active") || {
      echo "Could not read the access metadata of $active." >&2
      return 1
    }
    control_plane_txn_access_matches "$wanted" "$actual" && continue
    echo "Restoring the access metadata of $active (was $actual, before the upgrade $wanted)." >&2
    read -r owner wanted_acl wanted_xattrs <<< "$wanted"
    mode=${owner##*:}
    owner=${owner%:*}
    read -r actual_owner actual_acl actual_xattrs <<< "$actual"
    if [[ $actual_owner != "$owner" ]]; then
      chown -- "$owner" "$active" || { echo "Could not restore the owner of $active." >&2; return 1; }
    fi
    if [[ $wanted_acl != unchecked && $wanted_acl != "$actual_acl" && $actual_acl != unchecked ]]; then
      setfacl --remove-all -- "$active" && getfacl --absolute-names --omit-header --numeric -- "$snapshot" | setfacl --set-file=- -- "$active" || {
        echo "Could not restore the ACL of $active." >&2
        return 1
      }
    fi
    chmod -- "$mode" "$active" || { echo "Could not restore the mode of $active." >&2; return 1; }
    actual=$(control_plane_txn_access "$active") || { echo "Could not re-read access metadata of $active." >&2; return 1; }
    read -r actual_owner actual_acl actual_xattrs <<< "$actual"
    if [[ -n $wanted_xattrs && $wanted_xattrs != unchecked && $wanted_xattrs != "$actual_xattrs" ]]; then
      control_plane_txn_restore_xattrs "$snapshot" "$active" || {
        echo "Could not restore extended attributes of $active." >&2
        return 1
      }
    fi
    actual=$(control_plane_txn_access "$active") && control_plane_txn_access_matches "$wanted" "$actual" || {
      echo "$active still has access metadata ${actual:-that cannot be read}, expected $wanted." >&2
      return 1
    }
  done
}

# control_plane_txn_confirm_active syncs every active member and its directory.
# It runs on every path to success, so a retry cannot skip a sync that failed
# earlier merely because the files already look right.
control_plane_txn_confirm_active() {
  local member active
  for member in "${CONTROL_PLANE_TXN_MEMBERS[@]}"; do
    [[ -e $CONTROL_PLANE_TXN_DIR/$member ]] || continue
    active=$(control_plane_txn_member_source "$member") || return 1
    sync -- "$active" || { echo "The durability of $active is unconfirmed." >&2; return 1; }
  done
  sync -- "$(dirname -- "$CONTROL_PLANE_TXN_DB")" || { echo "The durability of $(dirname -- "$CONTROL_PLANE_TXN_DB") is unconfirmed." >&2; return 1; }
  if [[ -n $CONTROL_PLANE_TXN_AUDIT_LOG ]]; then
    sync -- "$(dirname -- "$CONTROL_PLANE_TXN_AUDIT_LOG")" || { echo "The durability of $(dirname -- "$CONTROL_PLANE_TXN_AUDIT_LOG") is unconfirmed." >&2; return 1; }
  fi
}

control_plane_txn_db_changed() {
  local db=$CONTROL_PLANE_TXN_DB suffix
  for suffix in '' -wal -shm; do
    if [[ -e $CONTROL_PLANE_TXN_DIR/db$suffix ]]; then
      [[ -f $db$suffix && ! -L $db$suffix ]] || return 0
      cmp -s -- "$CONTROL_PLANE_TXN_DIR/db$suffix" "$db$suffix" || return 0
    elif [[ -e $db$suffix || -L $db$suffix ]]; then
      return 0
    fi
  done
  return 1
}

control_plane_txn_audit_changed() {
  local audit_log=$CONTROL_PLANE_TXN_AUDIT_LOG suffix
  for suffix in '' .state; do
    if [[ -L $audit_log$suffix ]]; then
      return 0
    elif [[ -e $CONTROL_PLANE_TXN_DIR/audit$suffix ]]; then
      [[ -f $audit_log$suffix ]] || return 0
      cmp -s -- "$CONTROL_PLANE_TXN_DIR/audit$suffix" "$audit_log$suffix" || return 0
    elif [[ -e $audit_log$suffix ]]; then
      return 0
    fi
  done
  return 1
}

control_plane_txn_rollback() {
  (( CONTROL_PLANE_TXN_ACTIVE )) || return 0
  local audit_log=$CONTROL_PLANE_TXN_AUDIT_LOG
  control_plane_txn_validate_snapshot || return 1
  control_plane_txn_confirm_progress || return 1
  # A progress record means an earlier attempt stopped inside a restore:
  # matching bytes alone do not prove the files were made durable.
  if [[ -e $CONTROL_PLANE_TXN_DIR/db-restore ]] || control_plane_txn_db_changed; then
    control_plane_txn_restore_db || return 1
  fi
  if [[ -n $audit_log ]] && { [[ -e $CONTROL_PLANE_TXN_DIR/audit-restore ]] || control_plane_txn_audit_changed; }; then
    control_plane_txn_restore_audit_pair || return 1
  fi
  if [[ -e $CONTROL_PLANE_TXN_DIR/audit-restore ]]; then
    control_plane_txn_clear_progress audit-restore || return 1
  fi
  control_plane_txn_restore_access && control_plane_txn_confirm_active || return 1
  CONTROL_PLANE_TXN_ACTIVE=0
}

control_plane_txn_db_recovery_hint() {
  echo "The control-plane database needs recovery; candidate evidence is at $1 (and its -wal/-shm files, if any). Rerun recovery with: source deploy/lib/control-plane-txn.sh && control_plane_txn_resume $(dirname -- "$CONTROL_PLANE_TXN_DIR")" >&2
}

# control_plane_txn_restore_db restores the SQLite file set under the
# db-restore progress record:
#   phase=moving     every candidate file still active is renamed to the
#                    pinned evidence name; a resumed run finishes the moves
#                    and never moves a file onto existing evidence
#   phase=restoring  active files are restoration output only; each snapshot
#                    member is staged, verified and renamed in, members the
#                    manifest records absent are removed, and every file and
#                    the directory are synced before the set is verified
# The record is removed only after verification, so every retry repeats the
# durability and verification steps even when the bytes already match.
control_plane_txn_restore_db() {
  local db=$CONTROL_PLANE_TXN_DB progress=$CONTROL_PLANE_TXN_DIR/db-restore
  local parent aside phase suffix active snapshot stage
  parent=$(dirname -- "$db") || return 1
  if [[ -e $progress ]]; then
    control_plane_txn_read_progress db-restore "$db" aside phase || { echo "The database restore progress record $progress is unreadable; refusing to continue." >&2; return 1; }
    aside=$control_plane_txn_aside
    phase=$control_plane_txn_phase
    echo "Resuming control-plane database restoration; candidate evidence is at $aside." >&2
  else
    aside="$db.failed-upgrade-$(date -u +%Y%m%dT%H%M%S.%N)"
    phase=moving
    control_plane_txn_write_record "$progress" "aside=$aside" phase=moving || {
      echo "Could not record database restore progress in $progress; no active database file was changed." >&2
      return 1
    }
  fi
  if [[ $phase == moving ]]; then
    for suffix in '' -wal -shm; do
      active=$db$suffix
      [[ -e $active || -L $active ]] || continue
      [[ -f $active && ! -L $active ]] || { echo "Refusing unexpected candidate database file $active during rollback." >&2; control_plane_txn_db_recovery_hint "$aside"; return 1; }
      if [[ -e $aside$suffix || -L $aside$suffix ]]; then
        echo "Both $active and its preserved candidate copy $aside$suffix exist; inspect them before continuing." >&2
        return 1
      fi
      mv -fT -- "$active" "$aside$suffix" || {
        echo "Could not preserve failed control-plane database file $active." >&2
        control_plane_txn_db_recovery_hint "$aside"
        return 1
      }
    done
    if ! sync -- "$parent" || ! control_plane_txn_write_record "$progress" "aside=$aside" phase=restoring; then
      echo "Could not make the preserved candidate database durable in $parent." >&2
      control_plane_txn_db_recovery_hint "$aside"
      return 1
    fi
  fi
  for suffix in '' -wal -shm; do
    active=$db$suffix
    snapshot=$CONTROL_PLANE_TXN_DIR/db$suffix
    if [[ -e $snapshot ]]; then
      if [[ -f $active && ! -L $active ]] && cmp -s -- "$snapshot" "$active"; then
        continue
      fi
      if [[ -e $active || -L $active ]] && [[ ! -f $active || -L $active ]]; then
        echo "Refusing unexpected file $active while restoring the control-plane database." >&2
        control_plane_txn_db_recovery_hint "$aside"
        return 1
      fi
      stage=
      if ! stage=$(mktemp "$parent/.stepanel-db-rollback.XXXXXX") || ! cp -a -- "$snapshot" "$stage" ||
         ! cmp -s -- "$snapshot" "$stage" || ! sync -- "$stage" || ! mv -fT -- "$stage" "$active"; then
        [[ -z $stage ]] || rm -f -- "$stage" # best-effort: unpublished staging file
        echo "Could not restore pre-upgrade control-plane database file $active." >&2
        control_plane_txn_db_recovery_hint "$aside"
        return 1
      fi
    elif [[ -e $active || -L $active ]]; then
      rm -f -- "$active" || {
        echo "Could not remove $active, which did not exist before the upgrade." >&2
        control_plane_txn_db_recovery_hint "$aside"
        return 1
      }
    fi
  done
  for suffix in '' -wal -shm; do
    [[ -e $db$suffix ]] || continue
    sync -- "$db$suffix" || {
      echo "Restored control-plane database file $db$suffix, but its durability is unconfirmed." >&2
      control_plane_txn_db_recovery_hint "$aside"
      return 1
    }
  done
  sync -- "$parent" || {
    echo "Restored the control-plane database, but the durability of $parent is unconfirmed." >&2
    control_plane_txn_db_recovery_hint "$aside"
    return 1
  }
  if control_plane_txn_db_changed; then
    echo "The restored control-plane database does not match the pre-upgrade snapshot." >&2
    control_plane_txn_db_recovery_hint "$aside"
    return 1
  fi
  control_plane_txn_clear_progress db-restore || return 1
  if (( CONTROL_PLANE_TXN_EXISTED )); then
    echo "Restored the control-plane database from before the upgrade." >&2
  else
    echo "Removed the control-plane database created by the failed first install." >&2
  fi
  if [[ -e $aside || -e $aside-wal || -e $aside-shm ]]; then
    echo "The failed candidate's control-plane database was kept at $aside for diagnosis." >&2
  fi
}

control_plane_txn_recovery_hint() {
  echo "The audit pair needs recovery; candidate evidence is at $1 (and its .state file). Rerun recovery with: source deploy/lib/control-plane-txn.sh && control_plane_txn_resume $(dirname -- "$CONTROL_PLANE_TXN_DIR")" >&2
}

control_plane_txn_restore_audit_pair() {
  local audit_log=$CONTROL_PLANE_TXN_AUDIT_LOG progress=$CONTROL_PLANE_TXN_DIR/audit-restore
  local parent aside suffix stage_log='' stage_state='' stage path
  parent=$(dirname -- "$audit_log") || return 1
  for suffix in '' .state; do
    path=$audit_log$suffix
    [[ -e $path || -L $path ]] || continue
    [[ -f $path && ! -L $path ]] || {
      echo "Refusing unexpected candidate audit file $path during rollback." >&2
      return 1
    }
  done
  # 1. Candidate evidence. A progress record means an earlier attempt already
  #    preserved and synced it; the active files may now be a mixed pair and
  #    must not be preserved again.
  if [[ -e $progress ]]; then
    control_plane_txn_read_progress audit-restore "$audit_log" aside || { echo "The audit restore progress record $progress is unreadable; refusing to continue." >&2; return 1; }
    aside=$control_plane_txn_aside
    echo "Resuming audit pair restoration; candidate evidence was preserved at $aside." >&2
  else
    aside="$audit_log.failed-upgrade-$(date -u +%Y%m%dT%H%M%S.%N)"
    for suffix in '' .state; do
      [[ -e $audit_log$suffix ]] || continue
      if ! cp -a -- "$audit_log$suffix" "$aside$suffix" || ! sync -- "$aside$suffix"; then
        echo "Could not preserve the candidate audit evidence at $aside$suffix; active audit files were not replaced." >&2
        return 1
      fi
    done
    sync -- "$parent" || {
      echo "Could not make the candidate audit evidence durable in $parent; active audit files were not replaced." >&2
      return 1
    }
    control_plane_txn_write_record "$progress" "aside=$aside" || {
      echo "Could not record audit restore progress in $progress; active audit files were not replaced." >&2
      return 1
    }
  fi
  # 2. Stage and verify both desired files before replacing either.
  for suffix in '' .state; do
    [[ -e $CONTROL_PLANE_TXN_DIR/audit$suffix ]] || continue
    if ! stage=$(mktemp "$parent/.stepanel-audit-rollback.XXXXXX"); then
      [[ -z $stage_log ]] || rm -f -- "$stage_log" # best-effort: unpublished staging file
      echo "Could not stage restoration of audit file $audit_log$suffix; active audit files were not replaced." >&2
      return 1
    fi
    if [[ -z $suffix ]]; then stage_log=$stage; else stage_state=$stage; fi
    if ! cp -a -- "$CONTROL_PLANE_TXN_DIR/audit$suffix" "$stage" || ! cmp -s -- "$CONTROL_PLANE_TXN_DIR/audit$suffix" "$stage" || ! sync -- "$stage"; then
      rm -f -- "$stage_log" "$stage_state" # best-effort: unpublished staging files
      echo "Could not stage restoration of audit file $audit_log$suffix; active audit files were not replaced." >&2
      [[ ! -e $progress ]] || control_plane_txn_recovery_hint "$aside"
      return 1
    fi
  done
  # 3. Publish. A missing original is an explicit removal. Between the two
  #    publications the progress record keeps the evidence pinned.
  for suffix in '' .state; do
    if [[ -z $suffix ]]; then stage=$stage_log; else stage=$stage_state; fi
    if [[ -n $stage ]]; then
      if ! mv -fT -- "$stage" "$audit_log$suffix"; then
        rm -f -- "$stage_log" "$stage_state" # best-effort: unpublished staging files
        echo "Could not restore audit file $audit_log$suffix; the audit pair may be mixed and is not certified." >&2
        control_plane_txn_recovery_hint "$aside"
        return 1
      fi
    elif [[ -e $audit_log$suffix ]]; then
      if ! rm -f -- "$audit_log$suffix"; then
        rm -f -- "$stage_log" "$stage_state" # best-effort: unpublished staging files
        echo "Could not remove candidate-created audit file $audit_log$suffix; the audit pair may be mixed and is not certified." >&2
        control_plane_txn_recovery_hint "$aside"
        return 1
      fi
    fi
  done
  # 4. Durability and verification before the pair is reported restored.
  for suffix in '' .state; do
    [[ -e $audit_log$suffix ]] || continue
    sync -- "$audit_log$suffix" || {
      echo "Restored the previous audit pair, but durability is unconfirmed." >&2
      control_plane_txn_recovery_hint "$aside"
      return 1
    }
  done
  sync -- "$parent" || {
    echo "Restored the previous audit pair, but directory durability is unconfirmed." >&2
    control_plane_txn_recovery_hint "$aside"
    return 1
  }
  if control_plane_txn_audit_changed; then
    echo "The restored audit pair does not match the pre-upgrade snapshot." >&2
    control_plane_txn_recovery_hint "$aside"
    return 1
  fi
  echo "Restored the audit log and continuity state from before the upgrade." >&2
  echo "The failed candidate's audit evidence was kept at $aside (and its .state file)." >&2
}

# control_plane_txn_resume TXN_DIR finishes a rollback that an earlier run
# retained. It needs no StePanel binary and is safe to repeat.
control_plane_txn_resume() {
  local txn=$1 meta value
  meta=$txn/control-plane/meta
  [[ -f $meta && ! -L $meta ]] || { echo "No control-plane transaction manifest at $meta. No active file was changed." >&2; return 1; }
  value=$(control_plane_txn_record_value "$meta" format) || value=
  if [[ $value != 2 && $value != 3 && $value != 4 ]]; then
    echo "$meta was written without a snapshot manifest (an older installer), so the retained snapshot cannot be proven complete and automatic recovery is refused." >&2
    echo "With every StePanel service stopped, compare $txn/control-plane (db, db-wal, db-shm, audit, audit.state) with the previous release's data, restore the files by hand, and keep $txn until the database and audit chain are verified." >&2
    return 1
  fi
  CONTROL_PLANE_TXN_DIR=$txn/control-plane
  CONTROL_PLANE_TXN_DB=$(control_plane_txn_record_value "$meta" db) && [[ $CONTROL_PLANE_TXN_DB == /* ]] || { echo "Unreadable database path in $meta." >&2; return 1; }
  value=$(control_plane_txn_record_value "$meta" existed) && [[ $value == 0 || $value == 1 ]] || { echo "Unreadable snapshot state in $meta." >&2; return 1; }
  CONTROL_PLANE_TXN_EXISTED=$value
  CONTROL_PLANE_TXN_AUDIT_LOG=$(control_plane_txn_record_value "$meta" audit_log) || { echo "Unreadable audit path in $meta." >&2; return 1; }
  if [[ -n $CONTROL_PLANE_TXN_AUDIT_LOG && $CONTROL_PLANE_TXN_AUDIT_LOG != /* ]]; then
    echo "Unreadable audit path in $meta." >&2
    return 1
  fi
  CONTROL_PLANE_TXN_ACTIVE=1
  control_plane_txn_rollback
}

control_plane_txn_commit() {
  CONTROL_PLANE_TXN_ACTIVE=0
}
