#!/usr/bin/env bash
set -Eeuo pipefail

# Package the exact-source bootstrap separately from the Edge application
# binaries. The Edge workflow checksums and attests this archive so operators
# can verify the initial script before executing it.
#
# usage: scripts/package-edge-bootstrap.sh OUTPUT_DIR
# Writes stepanel-bootstrap-<commit>.tar.gz and its .sha256 file.
output_dir=${1:-}
[[ -n $output_dir && -d $output_dir ]] || {
  echo 'OUTPUT_DIR must be an existing directory.' >&2
  exit 64
}
output_dir=$(cd "$output_dir" && pwd)

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$repo_root"
commit=$(git rev-parse --verify 'HEAD^{commit}')
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo 'Could not identify the bootstrap source commit.' >&2; exit 1; }
if [[ -n $(git status --porcelain) ]]; then
  echo 'The checkout has uncommitted or untracked files; bootstrap archives are built only from a clean commit.' >&2
  exit 1
fi

stage=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-bootstrap.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
install -d -m 0755 "$stage/scripts"
install -m 0755 scripts/get-stepanel.sh "$stage/scripts/get-stepanel.sh"
printf 'commit=%s\n' "$commit" > "$stage/commit.txt"
chmod 0644 "$stage/commit.txt"

name="stepanel-bootstrap-$commit.tar.gz"
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 \
  -C "$stage" -czf "$output_dir/$name" commit.txt scripts/get-stepanel.sh
(cd "$output_dir" && sha256sum -- "$name" > "$name.sha256")
echo "Wrote $output_dir/$name"
