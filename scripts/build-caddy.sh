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
souin_module=github.com/darkweak/souin@v1.7.9
otter_module=github.com/darkweak/storages/otter/caddy@v0.0.20
lz4_module=github.com/pierrec/lz4/v4@v4.1.34

go_bin=${GO:-go}
command -v -- "$go_bin" >/dev/null 2>&1 || { echo 'Go is required to build the release Caddy binary.' >&2; exit 1; }
go_bin=$(command -v -- "$go_bin")
go_bin_dir=$(dirname "$go_bin")
PATH="$go_bin_dir:$PATH"
export PATH
tool_dir=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-caddy-tools.XXXXXX")
patch_workspace=
cleanup_build_workspaces() {
  if [[ -n $patch_workspace ]]; then
    chmod -R u+w -- "$patch_workspace" 2>/dev/null || true
    rm -rf -- "$patch_workspace"
  fi
  rm -rf -- "$tool_dir"
}
trap cleanup_build_workspaces EXIT
GOBIN="$tool_dir" "$go_bin" install "github.com/caddyserver/xcaddy/cmd/xcaddy@$xcaddy_version"
xcaddy_bin="$tool_dir/xcaddy"
[[ -x $xcaddy_bin ]] || { echo 'pinned xcaddy build tool is unavailable' >&2; exit 1; }

# Souin v1.7.9 (used by cache-handler v0.17.0) creates a signal.NotifyContext
# for every cache middleware during provisioning, but discards the cancel
# function. Caddy reprovisions every middleware on each config reload, so
# managed host changes accumulate uncancelled signal-watcher goroutines. The
# mapping-eviction worker is already deduplicated per storage for the lifetime
# of the process; give it a process-lifetime context instead of registering one
# signal watcher per middleware instance.
patch_workspace=$(mktemp -d "${TMPDIR:-/tmp}/stepanel-caddy-cache-patch.XXXXXX")
cat > "$patch_workspace/go.mod" <<'EOF'
module stepanel-caddy-cache-patch

go 1.26.12
EOF
souin_source_dir=$(cd "$patch_workspace" && "$go_bin" mod download -json "$souin_module" | python3 -c 'import json,sys; print(json.load(sys.stdin)["Dir"])')
souin_patch_dir="$patch_workspace/souin"
install -d -m 0755 "$souin_patch_dir"
cp -a "$souin_source_dir"/. "$souin_patch_dir"/
chmod -R u+w -- "$souin_patch_dir"
python3 - "$souin_patch_dir/pkg/middleware/middleware.go" <<'PY'
from pathlib import Path
import sys

path = Path(sys.argv[1])
source = path.read_text()
old = "\tevictionCtx, _ := signal.NotifyContext(baseCtx.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGINT)\n"
new = (
    "\t// Caddy reprovisions handlers on config reload. The eviction registry\n"
    "\t// starts one worker per storage, so use a process-lifetime context\n"
    "\t// instead of leaking an uncancelled signal watcher per handler.\n"
    "\tevictionCtx := baseCtx.Background()\n"
)
if source.count(old) != 1:
    raise SystemExit("pinned Souin source did not match the expected signal-context call")
source = source.replace(old, new, 1)
for line in ('\t"os"\n', '\t"os/signal"\n', '\t"syscall"\n'):
    if source.count(line) != 1:
        raise SystemExit(f"pinned Souin source did not match expected import: {line.strip()}")
    source = source.replace(line, "", 1)
path.write_text(source)
PY

read -r -a caddy_targets <<< "${STEPANEL_CADDY_TARGETS:-amd64 arm64}"
(( ${#caddy_targets[@]} > 0 )) || { echo 'STEPANEL_CADDY_TARGETS must name at least one architecture.' >&2; exit 64; }
declare -A seen_caddy_targets=()
for target_arch in "${caddy_targets[@]}"; do
  [[ $target_arch == amd64 || $target_arch == arm64 ]] || {
    echo "unsupported Caddy target architecture: $target_arch (expected amd64 or arm64)" >&2
    exit 64
  }
  [[ -z ${seen_caddy_targets[$target_arch]:-} ]] || { echo "duplicate Caddy target architecture: $target_arch" >&2; exit 64; }
  seen_caddy_targets[$target_arch]=1
  echo "Building Caddy $caddy_version with patched $cache_module for linux/$target_arch"
  env CGO_ENABLED=0 GOOS=linux GOARCH="$target_arch" \
    "$xcaddy_bin" build "$caddy_version" \
      --with "$cache_module" \
      --replace "$souin_module=$souin_patch_dir" \
      --with "$otter_module" \
      --with "$lz4_module" \
      --output "$output_dir/caddy_linux_$target_arch"
  chmod 0755 "$output_dir/caddy_linux_$target_arch"
done
