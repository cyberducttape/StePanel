package stepanel

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

const caddyCacheDisabledMarker = "/etc/caddy/stepanel-cache-disabled"

const (
	caddyCacheEnabled  = "enabled"
	caddyCacheDisabled = "disabled"
	caddyCacheUnknown  = "unknown"
	caddyCacheNoServer = "unavailable"
)

// caddyCacheStatus reflects the marker used by the Caddy vhost helper. Any
// existing marker disables per-site caching there; an unreadable or missing
// Caddy configuration directory is unknown rather than a false status.
func (a *App) caddyCacheStatus() string {
	return caddyCacheStatusAt(a.Config.WebServer, caddyCacheDisabledMarker)
}

func caddyCacheStatusAt(webServer, disabledMarker string) string {
	if webServer != "caddy" {
		return caddyCacheNoServer
	}
	dir, err := os.Stat(filepath.Dir(disabledMarker))
	if err != nil || !dir.IsDir() {
		return caddyCacheUnknown
	}
	marker, err := os.Stat(disabledMarker)
	switch {
	case err == nil && marker.Mode().IsRegular():
		return caddyCacheDisabled
	case errors.Is(err, fs.ErrNotExist):
		return caddyCacheEnabled
	case err == nil:
		// stepanel-caddy-vhostctl tests the marker with -e, so a directory or
		// symlink to an existing target disables caching just like a regular
		// opt-out file.
		return caddyCacheDisabled
	default:
		return caddyCacheUnknown
	}
}

func (a *App) clearCaddyCache(w http.ResponseWriter, r *http.Request) {
	if a.Config.WebServer != "caddy" {
		http.Error(w, "Caddy is not the configured web server", http.StatusConflict)
		return
	}
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "caddy.cache.cleared", "server", "administrator cleared the Caddy response cache")
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	err = runTypedProxyOperation(ctx, a.Config, rootbroker.ProxyRequest{Action: "cache-clear", WebServer: "caddy"})
	if err != nil {
		intent.Failed(err.Error())
		http.Error(w, "Caddy cache could not be cleared", http.StatusServiceUnavailable)
		return
	}
	intent.Completed("Caddy response cache cleared")
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}
