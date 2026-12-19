#!/usr/bin/env bash

# upgrade_verify_interrupted_control_plane FILE EXISTED_BEFORE VALIDATOR
# The v0.6.0 layout predates the control-plane database. During a candidate
# interruption, that database may not yet exist; validate it before recovery
# only when it existed before the candidate began. The resumed upgrade smoke
# always verifies the resulting database after installation completes.
upgrade_verify_interrupted_control_plane() {
  local database=$1 existed=$2 validator=$3
  [[ $existed == 0 || $existed == 1 ]] || {
    echo "invalid recorded control-plane database state: $existed" >&2
    return 1
  }
  if [[ ! -e $database && ! -L $database ]]; then
    if [[ $existed == 1 ]]; then
      echo "pre-upgrade control-plane database disappeared during interruption: $database" >&2
      return 1
    fi
    echo 'No control-plane database existed before this upgrade; it will be verified after recovery.'
    return 0
  fi
  [[ -f $database && ! -L $database ]] || {
    echo "unsafe interrupted control-plane database path: $database" >&2
    return 1
  }
  [[ -x $validator ]] || {
    echo "control-plane database validator is missing or not executable: $validator" >&2
    return 1
  }
  # Historical upgrade fixtures deliberately retain relative paths and lab
  # safety bypasses from their original environment. Keep the validator in
  # explicit lab mode so configuration policy does not prevent the
  # configuration-independent backup integrity check from running.
  STEPANEL_UNSAFE_LAB=1 "$validator" "$database" --dry-run
}
