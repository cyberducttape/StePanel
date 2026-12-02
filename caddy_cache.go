package stepanel

import (
	"context"
	"net/http"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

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
