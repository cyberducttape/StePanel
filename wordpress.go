package stepanel

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

// wordpressAction is intentionally a closed set. Repository-provided or
// user-supplied shell commands must run in a separately sandboxed runner.
type wordpressAction struct {
	Action   string `json:"action"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// wordpressActions maps the public action names to broker WordPress
// operations, which run wp-cli as the site's isolated user.
var wordpressActions = map[string]string{
	"status":               "status",
	"reset_admin_password": "admin-password-reset",
	"update_core":          "core-update",
	"update_plugins":       "plugin-update-all",
	"update_themes":        "theme-update-all",
	"maintenance_on":       "maintenance-activate",
	"maintenance_off":      "maintenance-deactivate",
	"cron":                 "cron-run-due",
}

func parseWordPressOptionURL(raw string) (*url.URL, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !parsed.IsAbs() || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, false
	}
	// WordPress admin links are resolved relative to siteurl. Reject path
	// traversal (including percent-encoded segments) so a malformed setting
	// cannot silently point the customer outside the installation directory.
	for _, segment := range strings.Split(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return nil, false
		}
	}
	if strings.Contains(parsed.Path, `\`) {
		return nil, false
	}
	return parsed, true
}

func (a *App) wordpressAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	site := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/wordpress/"), "/")
	if site == "" || strings.Contains(site, "/") || safeUser(site) == "" {
		http.Error(w, "invalid site", 422)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, site, "site is not assigned to this account", 403); !ok {
		return
	}
	if !a.requireCustomerScope(w, r, "site:deploy") {
		return
	}
	var input wordpressAction
	if err := decodeJSON(w, r, 2048, &input); err != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	operation, ok := wordpressActions[input.Action]
	if !ok {
		http.Error(w, "unsupported WordPress action", 422)
		return
	}
	if !commandAvailable(a.Config.WPCLI) {
		http.Error(w, "wp-cli is not installed", 503)
		return
	}
	if _, err := existingManagedDocRoot(a.Config, site); err != nil {
		http.Error(w, "invalid site root", 422)
		return
	}
	installed, err := managedSiteFileExists(a.Config, site, "", "wp-config.php")
	if err != nil || !installed {
		http.Error(w, "WordPress is not installed for this site", 422)
		return
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
	if lockErr != nil {
		http.Error(w, "WordPress operation is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "WordPress operation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if input.Action == "reset_admin_password" && (input.Username == "" || input.Password == "") {
		http.Error(w, "WordPress administrator username and new password are required", http.StatusUnprocessableEntity)
		return
	}
	result, err := runWordPress(operationCtx, a.Config, rootbroker.WordPressRequest{Action: operation, Site: site, AdminUser: input.Username, Secret: input.Password})
	if err != nil {
		http.Error(w, "WordPress action failed: "+err.Error(), 502)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "WordPress operation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "wordpress."+input.Action, site, "WP-CLI action completed")
	writeJSON(w, http.StatusOK, map[string]any{"site": site, "action": input.Action, "output": strings.TrimSpace(result.Output)})
}

func (a *App) wordpressStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	site := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/wordpress/status/"), "/")
	if site == "" || strings.Contains(site, "/") || safeUser(site) == "" {
		http.Error(w, "invalid site", 422)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, site, "site is not assigned to this account", 403); !ok {
		return
	}
	if !a.requireCustomerScope(w, r, "site:read") {
		return
	}
	installed, err := managedSiteFileExists(a.Config, site, "", "wp-config.php")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"site": site, "state": "unavailable", "installed": nil, "wp_cli": commandAvailable(a.Config.WPCLI), "detail": "WordPress files could not be safely inspected. Ask your hosting provider to check this website's file access."})
		return
	}
	if !installed {
		writeJSON(w, http.StatusOK, map[string]any{"site": site, "state": "not_installed", "installed": false, "wp_cli": commandAvailable(a.Config.WPCLI)})
		return
	}
	response := map[string]any{"site": site, "state": "installed", "installed": true, "wp_cli": commandAvailable(a.Config.WPCLI)}
	if response["wp_cli"] == true {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		for _, option := range []struct{ name, field string }{{"home", "canonical_url"}, {"siteurl", "site_url"}} {
			value, urlErr := runWordPress(ctx, a.Config, rootbroker.WordPressRequest{Action: "option-get", Site: site, Name: option.name})
			if urlErr != nil {
				response[option.field+"_state"] = "unavailable"
				continue
			}
			parsed, valid := parseWordPressOptionURL(value.Output)
			if !valid {
				response[option.field+"_state"] = "unavailable"
				continue
			}
			response[option.field] = parsed.String()
		}
	} else {
		response["canonical_url_state"] = "wp_cli_unavailable"
		response["site_url_state"] = "wp_cli_unavailable"
	}
	writeJSON(w, http.StatusOK, response)
}
