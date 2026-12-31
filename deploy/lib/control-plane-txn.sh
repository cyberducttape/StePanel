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
#
# Snapshots are taken while nothing has the files open, so rollback needs no
# StePanel binary and runs no migration. The SQLite file set (database, -wal,
# -shm) and audit log/state pair are restored together. Candidate database and
# audit evidence are retained instead of deleted for diagnosis.

CONTROL_PLANE_TXN_DB=
CONTROL_PLANE_TXN_DIR=
CONTROL_PLANE_TXN_EXISTED=0
CONTROL_PLANE_TXN_AUDIT_LOG=
CONTROL_PLANE_TXN_ACTIVE=0

control_plane_txn_begin() {
  local db=$1 txn=$2 audit_log=${3:-} suffix needed available audit_path
  [[ -n $db && -n $txn ]] || { echo 'control_plane_txn_begin requires DB and TXN_DIR' >&2; return 1; }
  CONTROL_PLANE_TXN_DB=$db
  CONTROL_PLANE_TXN_DIR=$txn/control-plane
  CONTROL_PLANE_TXN_AUDIT_LOG=$audit_log
  CONTROL_PLANE_TXN_EXISTED=0
  if [[ -e $db || -L $db ]]; then
    [[ -f $db && ! -L $db ]] || { echo "Refusing unexpected control-plane database at $db." >&2; return 1; }
    CONTROL_PLANE_TXN_EXISTED=1
  fi
  install -d -m 0700 "$CONTROL_PLANE_TXN_DIR"
  if (( CONTROL_PLANE_TXN_EXISTED )); then
    needed=0
    for suffix in '' -wal -shm; do
      if [[ -e $db$suffix ]]; then needed=$(( needed + $(stat -c %s "$db$suffix") )); fi
    done
    available=$(( $(stat -f -c '%a * %S' "$CONTROL_PLANE_TXN_DIR") ))
    if (( available < needed * 2 )); then
      echo "Not enough space in $txn to snapshot the control-plane database ($needed bytes)." >&2
      return 1
    fi
    for suffix in '' -wal -shm; do
      [[ -e $db$suffix ]] || continue
      [[ -f $db$suffix && ! -L $db$suffix ]] || { echo "Refusing unexpected file at $db$suffix." >&2; return 1; }
      cp -a -- "$db$suffix" "$CONTROL_PLANE_TXN_DIR/db$suffix"
    done
    sync -f "$CONTROL_PLANE_TXN_DIR/db" 2>/dev/null || sync
  fi
  # The audit event log and its signed continuity state are a single
  # consistency unit. Candidate startup can append events after the database
  # snapshot; restoring only SQLite would then replay its older audit outbox
  # against a newer chain. Snapshot both files while all StePanel writers are
  # stopped, and restore/preserve them as a pair during rollback.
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
  CONTROL_PLANE_TXN_ACTIVE=1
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

control_plane_txn_rollback() {
  (( CONTROL_PLANE_TXN_ACTIVE )) || return 0
  local db=$CONTROL_PLANE_TXN_DB suffix aside moved=0 parent audit_log=$CONTROL_PLANE_TXN_AUDIT_LOG audit_aside stage index rollback_index restore_stage restore_failed
  local -a audit_stages=() audit_targets=()
  if control_plane_txn_unchanged; then
    CONTROL_PLANE_TXN_ACTIVE=0
    return 0
  fi
  aside="$db.failed-upgrade-$(date -u +%Y%m%dT%H%M%SZ)"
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
  if [[ -n $audit_log ]]; then
    local audit_changed=0
    for suffix in '' .state; do
      if [[ -L $audit_log$suffix ]]; then
        audit_changed=1
      elif [[ -e $CONTROL_PLANE_TXN_DIR/audit$suffix ]]; then
        cmp -s -- "$CONTROL_PLANE_TXN_DIR/audit$suffix" "$audit_log$suffix" || audit_changed=1
      elif [[ -e $audit_log$suffix || -L $audit_log$suffix ]]; then
        audit_changed=1
      fi
    done
    if (( audit_changed )); then
      audit_aside="$audit_log.failed-upgrade-$(date -u +%Y%m%dT%H%M%S.%N)"
      # Keep a verifiable candidate log/state pair for diagnosis before
      # replacing either active file. If preservation fails, leave the active
      # chain untouched and retain the installer transaction.
      for suffix in '' .state; do
        [[ -e $audit_log$suffix || -L $audit_log$suffix ]] || continue
        [[ -f $audit_log$suffix && ! -L $audit_log$suffix ]] || {
          echo "Refusing unexpected candidate audit file $audit_log$suffix during rollback." >&2
          return 1
        }
        cp -a -- "$audit_log$suffix" "$audit_aside$suffix" || {
          echo "Could not preserve the candidate audit evidence at $audit_aside$suffix; active audit files were not replaced." >&2
          return 1
        }
      done
      # Stage the complete old pair before publishing either member. A failed
      # second copy leaves both candidate files intact. The filesystem cannot
      # atomically replace two independent paths; if publication is interrupted,
      # the retained transaction makes a retry idempotently finish the pair.
      for suffix in '' .state; do
        index=${#audit_stages[@]}
        audit_targets[index]=$audit_log$suffix
        audit_stages[index]=
        if [[ -e $CONTROL_PLANE_TXN_DIR/audit$suffix ]]; then
          stage=$(mktemp "$(dirname -- "$audit_log")/.stepanel-audit-rollback.XXXXXX") || {
            for stage in "${audit_stages[@]}"; do [[ -z $stage ]] || rm -f -- "$stage"; done
            return 1
          }
          audit_stages[index]=$stage
          if ! cp -a -- "$CONTROL_PLANE_TXN_DIR/audit$suffix" "$stage" || ! sync -f "$stage" 2>/dev/null; then
            for stage in "${audit_stages[@]}"; do [[ -z $stage ]] || rm -f -- "$stage"; done
            echo "Could not stage durable restoration of audit file $audit_log$suffix; active audit files were not replaced." >&2
            return 1
          fi
        fi
      done
      for index in 0 1; do
        suffix=
        if (( index == 1 )); then suffix=.state; fi
        if [[ -n ${audit_stages[index]} ]]; then
          if ! mv -fT -- "${audit_stages[index]}" "${audit_targets[index]}"; then
            for stage in "${audit_stages[@]}"; do [[ -z $stage ]] || rm -f -- "$stage"; done
            # Keep the active candidate pair coherent when a later member
            # cannot be published. Only earlier members were replaced; put
            # those back from the preserved candidate evidence before
            # returning. The old pair remains in the transaction snapshot for
            # an idempotent retry.
            restore_failed=0
            for ((rollback_index = 0; rollback_index < index; rollback_index++)); do
              suffix=
              if (( rollback_index == 1 )); then suffix=.state; fi
              if [[ -e $audit_aside$suffix ]]; then
                restore_stage=$(mktemp "$(dirname -- "$audit_log")/.stepanel-audit-candidate.XXXXXX") || { restore_failed=1; break; }
                if ! cp -a -- "$audit_aside$suffix" "$restore_stage" || ! mv -fT -- "$restore_stage" "${audit_targets[rollback_index]}"; then
                  rm -f -- "$restore_stage"
                  restore_failed=1
                  break
                fi
              elif ! rm -f -- "${audit_targets[rollback_index]}"; then
                restore_failed=1
                break
              fi
            done
            if (( restore_failed )); then
              echo "Could not restore the candidate audit pair after partial rollback publication; candidate evidence is at $audit_aside and the installer transaction is retained." >&2
            fi
            echo "Could not restore audit file ${audit_targets[index]}; candidate evidence and installer transaction are retained for retry." >&2
            return 1
          fi
          audit_stages[index]=
        else
          if ! rm -f -- "${audit_targets[index]}"; then
            for stage in "${audit_stages[@]}"; do [[ -z $stage ]] || rm -f -- "$stage"; done
            echo "Could not remove candidate-created audit file ${audit_targets[index]} during rollback; transaction is retained for retry." >&2
            return 1
          fi
        fi
      done
      sync -f "$audit_log" 2>/dev/null || sync || {
        echo "Restored the previous audit pair, but durability is unconfirmed; candidate evidence is at $audit_aside." >&2
        return 1
      }
      parent=$(dirname -- "$audit_log") || return 1
      sync -f "$parent" 2>/dev/null || sync || {
        echo "Restored the previous audit pair, but directory durability is unconfirmed; candidate evidence is at $audit_aside." >&2
        return 1
      }
      echo "Restored the audit log and continuity state from before the upgrade." >&2
      echo "The failed candidate's audit evidence was kept at $audit_aside (and its .state file)." >&2
    fi
  fi
  CONTROL_PLANE_TXN_ACTIVE=0
}

control_plane_txn_commit() {
  CONTROL_PLANE_TXN_ACTIVE=0
}
