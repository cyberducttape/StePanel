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
# The audit pair is restored with a resumable protocol: candidate evidence is
# preserved and synced first, both desired files are staged and verified next,
# and only then are the active files replaced. A durable progress record in the
# transaction directory pins the evidence location, so rerunning recovery after
# an interruption between the two publications never preserves a mixed pair as
# evidence and finishes idempotently. A mixed pair is never reported restored.

CONTROL_PLANE_TXN_DB=
CONTROL_PLANE_TXN_DIR=
CONTROL_PLANE_TXN_EXISTED=0
CONTROL_PLANE_TXN_AUDIT_LOG=
CONTROL_PLANE_TXN_ACTIVE=0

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

control_plane_txn_begin() {
  local db=$1 txn=$2 audit_log=${3:-} suffix db_bytes=0 audit_bytes=0 available audit_path device size
  local -A CONTROL_PLANE_TXN_SPACE_NEEDED=() CONTROL_PLANE_TXN_SPACE_DIR=()
  [[ -n $db && -n $txn ]] || { echo 'control_plane_txn_begin requires DB and TXN_DIR' >&2; return 1; }
  [[ $db != *$'\n'* && $db != *$'\r'* ]] || { echo 'The control-plane database path must contain no newlines.' >&2; return 1; }
  CONTROL_PLANE_TXN_DB=$db
  CONTROL_PLANE_TXN_DIR=$txn/control-plane
  CONTROL_PLANE_TXN_AUDIT_LOG=$audit_log
  CONTROL_PLANE_TXN_EXISTED=0
  if [[ -e $db || -L $db ]]; then
    [[ -f $db && ! -L $db ]] || { echo "Refusing unexpected control-plane database at $db." >&2; return 1; }
    CONTROL_PLANE_TXN_EXISTED=1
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
  if (( CONTROL_PLANE_TXN_EXISTED )); then
    for suffix in '' -wal -shm; do
      [[ -e $db$suffix ]] || continue
      [[ -f $db$suffix && ! -L $db$suffix ]] || { echo "Refusing unexpected file at $db$suffix." >&2; return 1; }
      cp -a -- "$db$suffix" "$CONTROL_PLANE_TXN_DIR/db$suffix" || { echo "Could not snapshot $db$suffix." >&2; return 1; }
    done
    sync -f "$CONTROL_PLANE_TXN_DIR/db" 2>/dev/null || sync
  fi
  # The audit event log and its signed continuity state are a single
  # consistency unit. Candidate startup can append events after the database
  # snapshot; restoring only SQLite would then replay its older audit outbox
  # against a newer chain. Snapshot both files while all StePanel writers are
  # stopped, and restore/preserve them as a pair during rollback.
  if [[ -n $audit_log ]]; then
    if [[ -e $audit_log ]]; then
      cp -a -- "$audit_log" "$CONTROL_PLANE_TXN_DIR/audit" || {
        echo "Could not snapshot the audit log $audit_log." >&2
        return 1
      }
    fi
    if [[ -e $audit_log.state ]]; then
      cp -a -- "$audit_log.state" "$CONTROL_PLANE_TXN_DIR/audit.state" || {
        echo "Could not snapshot audit continuity state $audit_log.state." >&2
        return 1
      }
    fi
    if [[ -e $CONTROL_PLANE_TXN_DIR/audit || -e $CONTROL_PLANE_TXN_DIR/audit.state ]]; then
      sync -f "$CONTROL_PLANE_TXN_DIR/audit" 2>/dev/null || sync || {
        echo "Could not make the audit rollback snapshot durable for $audit_log." >&2
        return 1
      }
    fi
  fi
  # Record what the snapshot covers so control_plane_txn_resume can finish a
  # retained rollback from a fresh shell.
  control_plane_txn_write_record "$CONTROL_PLANE_TXN_DIR/meta" \
    "db=$db" "existed=$CONTROL_PLANE_TXN_EXISTED" "audit_log=$audit_log" || {
    echo "Could not record the control-plane transaction description in $CONTROL_PLANE_TXN_DIR." >&2
    return 1
  }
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

# control_plane_txn_unchanged reports whether the database file set is
# byte-identical to the snapshot (the candidate never touched it).
control_plane_txn_unchanged() {
  local db=$CONTROL_PLANE_TXN_DB suffix audit_log=$CONTROL_PLANE_TXN_AUDIT_LOG source target
  for suffix in '' -wal -shm; do
    if [[ -e $CONTROL_PLANE_TXN_DIR/db$suffix ]]; then
      cmp -s -- "$CONTROL_PLANE_TXN_DIR/db$suffix" "$db$suffix" || return 1
    elif [[ -e $db$suffix || -L $db$suffix ]]; then
      return 1
    fi
  done
  if [[ -n $audit_log ]]; then
    for suffix in '' .state; do
      source=$CONTROL_PLANE_TXN_DIR/audit$suffix
      target=$audit_log$suffix
      [[ ! -L $target ]] || return 1
      if [[ -e $source ]]; then
        cmp -s -- "$source" "$target" || return 1
      elif [[ -e $target || -L $target ]]; then
        return 1
      fi
    done
  fi
}

control_plane_txn_db_changed() {
  local db=$CONTROL_PLANE_TXN_DB suffix
  for suffix in '' -wal -shm; do
    if [[ -e $CONTROL_PLANE_TXN_DIR/db$suffix ]]; then
      [[ ! -L $db$suffix ]] || return 0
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
      cmp -s -- "$CONTROL_PLANE_TXN_DIR/audit$suffix" "$audit_log$suffix" || return 0
    elif [[ -e $audit_log$suffix ]]; then
      return 0
    fi
  done
  return 1
}

control_plane_txn_rollback() {
  (( CONTROL_PLANE_TXN_ACTIVE )) || return 0
  local db=$CONTROL_PLANE_TXN_DB suffix aside moved=0 parent audit_log=$CONTROL_PLANE_TXN_AUDIT_LOG
  # A progress record means an earlier attempt stopped inside the audit
  # restore: matching bytes alone do not prove the pair was made durable.
  if [[ ! -e $CONTROL_PLANE_TXN_DIR/audit-restore ]] && control_plane_txn_unchanged; then
    CONTROL_PLANE_TXN_ACTIVE=0
    return 0
  fi
  # On a resumed recovery the database may already be restored; renaming it
  # aside again would mislabel the restored snapshot as candidate evidence.
  if control_plane_txn_db_changed; then
    aside="$db.failed-upgrade-$(date -u +%Y%m%dT%H%M%S.%N)"
    for suffix in '' -wal -shm; do
      if [[ -e $db$suffix || -L $db$suffix ]]; then
        mv -f -- "$db$suffix" "$aside$suffix" || {
          echo "Could not preserve failed control-plane database file $db$suffix" >&2
          return 1
        }
        moved=1
      fi
    done
    if (( CONTROL_PLANE_TXN_EXISTED )); then
      for suffix in '' -wal -shm; do
        [[ -e $CONTROL_PLANE_TXN_DIR/db$suffix ]] || continue
        cp -a -- "$CONTROL_PLANE_TXN_DIR/db$suffix" "$db$suffix" || {
          echo "Could not restore pre-upgrade control-plane database file $db$suffix" >&2
          return 1
        }
      done
      sync -f "$db" 2>/dev/null || sync || {
        echo "Could not sync restored control-plane database $db" >&2
        return 1
      }
      parent=$(dirname -- "$db") || return 1
      sync -f "$parent" 2>/dev/null || sync || {
        echo "Could not sync restored control-plane database directory $parent" >&2
        return 1
      }
      echo "Restored the control-plane database from before the upgrade." >&2
    fi
    if (( moved )); then
      echo "The failed candidate's control-plane database was kept at $aside for diagnosis." >&2
    fi
  fi
  if [[ -n $audit_log ]] && { [[ -e $CONTROL_PLANE_TXN_DIR/audit-restore ]] || control_plane_txn_audit_changed; }; then
    control_plane_txn_restore_audit_pair || return 1
  fi
  if [[ -e $CONTROL_PLANE_TXN_DIR/audit-restore ]]; then
    rm -f -- "$CONTROL_PLANE_TXN_DIR/audit-restore" || { echo "Could not clear the audit restore progress record; rerunning recovery is safe." >&2; return 1; }
  fi
  CONTROL_PLANE_TXN_ACTIVE=0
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
    aside=$(control_plane_txn_record_value "$progress" aside) && [[ $aside == "$audit_log.failed-upgrade-"* && $aside != */../* ]] || {
      echo "The audit restore progress record $progress is unreadable; refusing to continue." >&2
      return 1
    }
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
  [[ -f $meta && ! -L $meta ]] || { echo "No control-plane transaction description at $meta." >&2; return 1; }
  CONTROL_PLANE_TXN_DIR=$txn/control-plane
  CONTROL_PLANE_TXN_DB=$(control_plane_txn_record_value "$meta" db) && [[ -n $CONTROL_PLANE_TXN_DB ]] || { echo "Unreadable database path in $meta." >&2; return 1; }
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
