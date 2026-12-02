#!/usr/bin/env bash
set -Eeuo pipefail

# Build the Caddy binary shipped in each StePanel release archive. The
# cache-handler module is pinned here so installers never build from an
# unpinned plugin or download a compiler on the production host.
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$repo_root"
output_dir=${STEPANEL_CADDY_BUILD_DIR:-$repo_root/.stepanel-caddy-build}
mkdir -p "$output_dir"

xcaddy_version=v0.4.7
caddy_version=v2.11.4
cache_module=github.com/caddyserver/cache-handler@v0.17.0
otter_module=github.com/darkweak/storages/otter/caddy@v0.0.20
lz4_module=github.com/pierrec/lz4/v4@v4.1.34

go_bin=${GO:-go}
command -v -- "$go_bin" >/dev/null 2>&1 || { echo 'Go is required to build the release Caddy binary.' >&2; exit 1; }
go_bin=$(command -v -- "$go_bin")
export PATH="$(dirname "$go_bin"):$PATH"
"$go_bin" install "github.com/caddyserver/xcaddy/cmd/xcaddy@$xcaddy_version"
xcaddy_bin="$("$go_bin" env GOPATH)/bin/xcaddy"
[[ -x $xcaddy_bin ]] || { echo 'pinned xcaddy build tool is unavailable' >&2; exit 1; }

for target_arch in amd64 arm64; do
  echo "Building Caddy $caddy_version with $cache_module for linux/$target_arch"
  env CGO_ENABLED=0 GOOS=linux GOARCH="$target_arch" \
    "$xcaddy_bin" build "$caddy_version" \
      --with "$cache_module" \
      --with "$otter_module" \
      --with "$lz4_module" \
      --output "$output_dir/caddy_linux_$target_arch"
  chmod 0755 "$output_dir/caddy_linux_$target_arch"
done
