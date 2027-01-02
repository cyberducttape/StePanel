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

# Caddy's automatic HTTP->HTTPS redirect route matches every managed hostname
# with one MatchHost, and builds it without the Provision step that sorts it.
# MatchHost binary-searches lists of more than 100 names, so past that size
# most lookups miss: plain HTTP falls through to any port-80 catch-all (such as
# the distribution's default page) instead of redirecting. Sort the list the
# way MatchHost.Provision does. Still unfixed upstream as of v2.11.9; when
# raising caddy_version, drop this once scripts/test-caddy-redirect-scale.sh
# passes without it.
caddy_module=github.com/caddyserver/caddy/v2@$caddy_version
caddy_source_dir=$(cd "$patch_workspace" && "$go_bin" mod download -json "$caddy_module" | python3 -c 'import json,sys; print(json.load(sys.stdin)["Dir"])')
caddy_patch_dir="$patch_workspace/caddy"
install -d -m 0755 "$caddy_patch_dir"
cp -a "$caddy_source_dir"/. "$caddy_patch_dir"/
chmod -R u+w -- "$caddy_patch_dir"
python3 - "$caddy_patch_dir/modules/caddyhttp/autohttps.go" <<'PY'
from pathlib import Path
import sys

path = Path(sys.argv[1])
source = path.read_text()
old = "\t\t\tmatcherSet = append(matcherSet, MatchHost(domains))\n"
new = (
    "\t\t\t// StePanel patch: MatchHost binary-searches large lists, so they must\n"
    "\t\t\t// be ordered as MatchHost.Provision orders them (fuzzy names first).\n"
    "\t\t\tredirHosts := MatchHost(domains)\n"
    "\t\t\tslices.SortFunc(redirHosts, func(a, b string) int {\n"
    "\t\t\t\tif fuzzyA, fuzzyB := redirHosts.fuzzy(a), redirHosts.fuzzy(b); fuzzyA != fuzzyB {\n"
    "\t\t\t\t\tif fuzzyA {\n"
    "\t\t\t\t\t\treturn -1\n"
    "\t\t\t\t\t}\n"
    "\t\t\t\t\treturn 1\n"
    "\t\t\t\t}\n"
    "\t\t\t\treturn strings.Compare(a, b)\n"
    "\t\t\t})\n"
    "\t\t\tmatcherSet = append(matcherSet, redirHosts)\n"
)
if source.count(old) != 1:
    raise SystemExit("pinned Caddy source did not match the expected redirect host matcher")
path.write_text(source.replace(old, new, 1))
PY

# A reload starts the new servers and then shuts the old ones down. Go's
# http.Server closes a connection without an answer when it finds itself
# shutting down after reading a request, so every connection that was still in
# its TLS handshake or sending its first request got an empty reply, on every
# site of the host. Stop accepting first, give those connections a bounded time
# to get their first answer, and only then shut down.
#
# Caddy also opened a new SO_REUSEPORT socket per reload and closed the old one,
# and the kernel reset whatever waited in the closed socket's queue. A reload
# now takes over the socket it already has, as Caddy does for Unix sockets.
# scripts/test-caddy-reload-continuity.sh fails without these two patches.
cat > "$caddy_patch_dir/stepanel_listen.go" <<'GO'
//go:build unix && !solaris

package caddy

import (
	"net"
	"os"
	"strings"
	"sync"
)

// stepanelTCPSocket is a listening socket shared by every configuration that
// listens on the same address. It closes with its last user.
type stepanelTCPSocket struct {
	file  *os.File
	users int
}

var (
	stepanelTCPSocketsMu sync.Mutex
	stepanelTCPSockets   = make(map[string]*stepanelTCPSocket)
)

// stepanelListen returns a listener on the socket already open for key, or
// opens one with listen. Each listener owns a duplicate descriptor, so closing
// one neither closes the socket nor disturbs connections waiting in its queue.
func stepanelListen(key, network, address string, keepAlive net.KeepAliveConfig, listen func() (net.Listener, error)) (net.Listener, error) {
	// Port 0 asks for a new port every time.
	if !strings.HasPrefix(network, "tcp") || strings.HasSuffix(address, ":0") {
		return listen()
	}
	stepanelTCPSocketsMu.Lock()
	defer stepanelTCPSocketsMu.Unlock()
	socket, shared := stepanelTCPSockets[key]
	var ln net.Listener
	var err error
	if shared {
		ln, err = net.FileListener(socket.file)
		if err != nil {
			return nil, err
		}
	} else {
		ln, err = listen()
		if err != nil {
			return nil, err
		}
		tcp, ok := ln.(*net.TCPListener)
		if !ok {
			return ln, nil
		}
		file, err := tcp.File()
		if err != nil {
			_ = ln.Close()
			return nil, err
		}
		socket = &stepanelTCPSocket{file: file}
		stepanelTCPSockets[key] = socket
	}
	socket.users++
	return &stepanelTCPListener{Listener: ln, key: key, socket: socket, keepAlive: keepAlive}, nil
}

type stepanelTCPListener struct {
	net.Listener
	key       string
	socket    *stepanelTCPSocket
	keepAlive net.KeepAliveConfig
	once      sync.Once
	err       error
}

// Accept applies this configuration's keep-alive settings: a listener made
// from a descriptor only knows Go's defaults.
func (l *stepanelTCPListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if tcp, ok := conn.(*net.TCPConn); ok && err == nil && l.keepAlive.Enable {
		_ = tcp.SetKeepAliveConfig(l.keepAlive)
	}
	return conn, err
}

func (l *stepanelTCPListener) Close() error {
	l.once.Do(func() {
		stepanelTCPSocketsMu.Lock()
		defer stepanelTCPSocketsMu.Unlock()
		l.err = l.Listener.Close()
		if l.socket.users--; l.socket.users == 0 {
			delete(stepanelTCPSockets, l.key)
			if err := l.socket.file.Close(); l.err == nil {
				l.err = err
			}
		}
	})
	return l.err
}
GO
cat > "$caddy_patch_dir/modules/caddyhttp/stepanel_drain.go" <<'GO'
package caddyhttp

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// stepanelDrainTimeout matches the age at which http.Server.Shutdown treats a
// connection that never sent a request as idle.
const stepanelDrainTimeout = 5 * time.Second

// stepanelDrain tracks the connections of one server that were accepted but
// whose first request was not read yet.
type stepanelDrain struct {
	mu    sync.Mutex
	fresh map[net.Conn]struct{}
}

func (d *stepanelDrain) connState(conn net.Conn, state http.ConnState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if state != http.StateNew {
		delete(d.fresh, conn)
		return
	}
	if d.fresh == nil {
		d.fresh = make(map[net.Conn]struct{})
	}
	d.fresh[conn] = struct{}{}
}

func (d *stepanelDrain) pending() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.fresh) > 0
}

// wait returns once no fresh connection is left or the timeout passed. The
// server checks for shutdown just after reporting a connection active, so it
// must look settled twice in a row.
func (d *stepanelDrain) wait() {
	const interval = 20 * time.Millisecond
	settled := 0
	for deadline := time.Now().Add(stepanelDrainTimeout); settled < 2 && time.Now().Before(deadline); {
		time.Sleep(interval)
		if d.pending() {
			settled = 0
		} else {
			settled++
		}
	}
}

// stepanelListener can be closed before http.Server closes it again: Caddy
// counts listener users on every Close.
type stepanelListener struct {
	net.Listener
	once sync.Once
	err  error
}

func (l *stepanelListener) Close() error {
	l.once.Do(func() { l.err = l.Listener.Close() })
	return l.err
}
GO
python3 - "$caddy_patch_dir" <<'PY'
from pathlib import Path
import sys

root = Path(sys.argv[1])
def replace(name, old, new):
    path = root / name
    source = path.read_text()
    if source.count(old) != 1:
        raise SystemExit(f"pinned Caddy source did not match the expected reload code in {name}")
    path.write_text(source.replace(old, new, 1))

replace("listen_unix.go", "\t\t\tln, err = config.Listen(ctx, network, address)\n",
        "\t\t\tln, err = stepanelListen(lnKey, network, address, config.KeepAliveConfig, func() (net.Listener, error) {\n"
        "\t\t\t\treturn config.Listen(ctx, network, address)\n\t\t\t})\n")
replace("modules/caddyhttp/server.go", "\tshutdownAt atomic.Pointer[time.Time]\n",
        "\tshutdownAt atomic.Pointer[time.Time]\n\n\tstepanelDrain stepanelDrain\n")
replace("modules/caddyhttp/app.go", "\t\tsrv.configureServer(srv.server)\n",
        "\t\tsrv.server.ConnState = srv.stepanelDrain.connState\n\t\tsrv.configureServer(srv.server)\n")
replace("modules/caddyhttp/app.go", "\t\t\t\t\tsrv.listeners = append(srv.listeners, ln)\n",
        "\t\t\t\t\tln = &stepanelListener{Listener: ln}\n\t\t\t\t\tsrv.listeners = append(srv.listeners, ln)\n")
replace("modules/caddyhttp/app.go",
        "\t\tdefer finishedShutdown.Done()\n\t\tstartedShutdown.Done()\n\n\t\t// possible if server failed to Start\n\t\tif server.server == nil {\n\t\t\treturn\n\t\t}\n",
        "\t\tdefer finishedShutdown.Done()\n\n\t\t// StePanel patch: stop accepting before returning to the caller, then\n\t\t// let fresh connections get their first answer. A process that exits\n\t\t// does not wait.\n\t\tfor _, ln := range server.listeners {\n\t\t\tif err := ln.Close(); err != nil {\n\t\t\t\tapp.logger.Error(\"listener close\", zap.Error(err))\n\t\t\t}\n\t\t}\n\t\tstartedShutdown.Done()\n\n\t\t// possible if server failed to Start\n\t\tif server.server == nil {\n\t\t\treturn\n\t\t}\n\t\tif !caddy.Exiting() {\n\t\t\tserver.stepanelDrain.wait()\n\t\t}\n")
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
      --replace "${caddy_module%@*}=$caddy_patch_dir" \
      --with "$cache_module" \
      --replace "$souin_module=$souin_patch_dir" \
      --with "$otter_module" \
      --with "$lz4_module" \
      --output "$output_dir/caddy_linux_$target_arch"
  chmod 0755 "$output_dir/caddy_linux_$target_arch"
done
