package stepanel

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

func (a *App) clearSiteCaddyCache(w http.ResponseWriter, r *http.Request) {
	if !a.requireCustomerScope(w, r, "site:deploy") {
		return
	}
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var input struct {
		Site string `json:"site"`
	}
	if err := decodeJSON(w, r, 4<<10, &input); err != nil {
		http.Error(w, "invalid site cache request", http.StatusBadRequest)
		return
	}
	if err := rootbroker.NewValidator(a.Config.WebRoot).ValidateSiteName(input.Site); err != nil {
		http.Error(w, "invalid site", http.StatusUnprocessableEntity)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, input.Site, "site is not assigned to this account", http.StatusForbidden); !ok {
		return
	}
	if a.Config.WebServer != "caddy" || a.caddyCacheStatus() != caddyCacheEnabled {
		http.Error(w, "website caching is not enabled", http.StatusConflict)
		return
	}
	routes, err := siteRoutesForWithError(a.Config.VHostRoot, input.Site)
	if err != nil {
		http.Error(w, "website domains could not be checked", http.StatusServiceUnavailable)
		return
	}
	if len(routes) == 0 || len(routes) > 50 {
		http.Error(w, "website has no supported connected domains", http.StatusConflict)
		return
	}
	domains := make([]string, 0, len(routes))
	for _, route := range routes {
		domains = append(domains, strings.ToLower(route.Domain))
	}
	sort.Strings(domains)
	for i := 1; i < len(domains); i++ {
		if domains[i] == domains[i-1] {
			http.Error(w, "website domain configuration is ambiguous", http.StatusConflict)
			return
		}
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.cache.cleared", input.Site, strings.Join(domains, ","))
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	err = runTypedProxyOperation(ctx, a.Config, rootbroker.ProxyRequest{
		Action: "cache-clear-site", Site: input.Site, Domains: domains, WebServer: "caddy",
	})
	if err != nil {
		intent.Failed(err.Error())
		http.Error(w, "website cache could not be cleared", http.StatusServiceUnavailable)
		return
	}
	intent.Completed("Caddy response cache cleared for the website domains")
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}
