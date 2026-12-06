#!/usr/bin/env bash
set -Eeuo pipefail

# Build the pre-built binary bundle the guided installer downloads for one
# exact main commit, so a small VPS does not have to install Go and compile
# StePanel and Caddy. The bundle matches release builds: static binaries,
# -trimpath, the pinned compiler (CI uses the go-version pinned in the
# workflow) and the pinned Caddy modules from build-caddy.sh.
#
# usage: scripts/package-edge-binaries.sh amd64|arm64 OUTPUT_DIR
# Writes stepanel-edge-<commit>-linux-<arch>.tar.gz and its .sha256 file.
arch=${1:-}
output_dir=${2:-}
case $arch in
  amd64|arm64) ;;
  *) echo 'usage: package-edge-binaries.sh amd64|arm64 OUTPUT_DIR' >&2; exit 64 ;;
esac
[[ -n $output_dir && -d $output_dir ]] || { echo 'OUTPUT_DIR must be an existing directory.' >&2; exit 64; }
output_dir=$(cd "$output_dir" && pwd)

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$repo_root"
commit=$(git rev-parse --verify 'HEAD^{commit}')
# The installer checks that the binaries record this commit and no local
# changes. Go counts untracked files as changes too, so refuse anything
# git reports rather than publish bundles every installer would reject.
if [[ -n $(git status --porcelain) ]]; then
  echo 'The checkout has uncommitted or untracked files; edge bundles are built only from a clean commit (write OUTPUT_DIR outside the checkout).' >&2
  exit 1
fi

stage=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-edge-bundle.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
mkdir -- "$stage/bundle"
for binary in stepanel stepanel-root stepanelctl; do
  ldflags='-s -w'
  [[ $binary != stepanel ]] || ldflags+=" -X github.com/cyberducttape/StePanel.Commit=$commit"
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -buildvcs=true -ldflags "$ldflags" -o "$stage/bundle/$binary" "./cmd/$binary"
done
STEPANEL_CADDY_TARGETS=$arch STEPANEL_CADDY_BUILD_DIR="$stage/caddy-build" bash scripts/build-caddy.sh
install -m 0755 -- "$stage/caddy-build/caddy_linux_$arch" "$stage/bundle/caddy"

name="stepanel-edge-$commit-linux-$arch.tar.gz"
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 --mode='u=rwx,go=rx' \
  -C "$stage/bundle" -czf "$output_dir/$name" stepanel stepanel-root stepanelctl caddy
(cd "$output_dir" && sha256sum -- "$name" > "$name.sha256")
echo "Wrote $output_dir/$name"
