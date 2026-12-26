#!/usr/bin/env bash
set -Eeuo pipefail

repo=${1:?usage: package-kvm-source.sh REPOSITORY OUTPUT [EXTRA_FILE ...]}
output=${2:?usage: package-kvm-source.sh REPOSITORY OUTPUT [EXTRA_FILE ...]}
shift 2

git -C "$repo" rev-parse --verify HEAD >/dev/null
output_dir=$(dirname -- "$output")
mkdir -p -- "$output_dir"
stage=$(mktemp -d "$output_dir/.stepanel-kvm-source.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT

# Start from committed files and apply edits to tracked files. Untracked files
# can include host caches, credentials, or other local state and must never be
# copied into the guest as part of a source snapshot.
git -C "$repo" archive --format=tar HEAD | tar -xf - -C "$stage"
if git -C "$repo" diff --quiet HEAD -- .; then
  :
else
  diff_status=$?
  (( diff_status == 1 )) || {
    echo "Could not inspect tracked worktree changes in $repo (git diff exited $diff_status)" >&2
    exit "$diff_status"
  }
  git -C "$repo" diff --binary HEAD -- . | git -C "$stage" apply --binary
fi

for extra in "$@"; do
  [[ -f $extra && ! -L $extra ]] || {
    echo "KVM source bundle input is not a regular file: $extra" >&2
    exit 1
  }
  name=${extra##*/}
  [[ ! -e $stage/$name && ! -L $stage/$name ]] || {
    echo "KVM source bundle input collides with repository path: $name" >&2
    exit 1
  }
  cp -p -- "$extra" "$stage/$name"
done

tar -czf "$output" -C "$stage" .
