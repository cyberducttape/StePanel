#!/usr/bin/env bash

# Shared by evaluate-local.sh and evaluate.sh. FD 9 remains open through exec,
# so the source build and the preview server hold one advisory lock for the
# entire lifetime of a preview.
stepanel_evaluation_lock() {
  local root=$1 data_dir state_dir lock_file lock_identity fd_identity
  data_dir="$root/data"
  state_dir="$data_dir/.evaluation"
  lock_file="$state_dir/preview.lock"
  command -v flock >/dev/null 2>&1 || { echo 'The local preview requires flock (util-linux).' >&2; return 1; }

  if [[ -L $data_dir || ( -e $data_dir && ! -d $data_dir ) ]]; then
    echo "Refusing unsafe evaluation data path: $data_dir" >&2
    return 1
  fi
  if [[ -L $state_dir || ( -e $state_dir && ! -d $state_dir ) ]]; then
    echo "Refusing unsafe evaluation state path: $state_dir" >&2
    return 1
  fi
  mkdir -p -- "$state_dir"
  [[ ! -L $state_dir ]] || { echo "Refusing symlinked evaluation state path: $state_dir" >&2; return 1; }
  chmod 0700 "$state_dir"
  [[ ! -L $lock_file && ( ! -e $lock_file || -f $lock_file ) ]] || {
    echo "Refusing unsafe evaluation lock path: $lock_file" >&2
    return 1
  }

  # evaluate-local.sh already holds this descriptor while it runs evaluate.sh.
  # Reuse that same open-file-description lock instead of reopening the file
  # and blocking the child against its own parent.
  if [[ -e /proc/$$/fd/9 && -f $lock_file ]]; then
    fd_identity=$(stat -Lc '%d:%i' "/proc/$$/fd/9" 2>/dev/null || true)
    lock_identity=$(stat -Lc '%d:%i' "$lock_file" 2>/dev/null || true)
    if [[ -n $fd_identity && $fd_identity == "$lock_identity" ]]; then
      flock -n 9 || { echo 'A StePanel preview is already running for this checkout.' >&2; return 1; }
      return 0
    fi
  fi

  local old_umask
  old_umask=$(umask)
  umask 077
  exec 9>"$lock_file" || { umask "$old_umask"; echo "Could not open preview lock: $lock_file" >&2; return 1; }
  umask "$old_umask"
  chmod 0600 "$lock_file"
  flock -n 9 || {
    echo 'A StePanel preview is already running for this checkout.' >&2
    echo 'Use that preview, or stop it with Ctrl-C before starting another one.' >&2
    return 1
  }
}
