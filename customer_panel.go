package stepanel

import (
	"log"
	"net/http"
	"time"
)

// customerPanel renders the customer panel (web/panel.html): the hosting
// account's websites, files, domains, databases, backups, runtime and
// account settings. The operator dashboard stays at "/".
func (a *App) customerPanel(w http.ResponseWriter, r *http.Request) {
	if a.Auth.IsAdministrator(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	// Never redirect a customer back to "/", which sends customers here.
	if a.Accounts == nil || a.PanelView == nil {
		http.Error(w, "the customer panel is unavailable", http.StatusServiceUnavailable)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	account, ok := a.Accounts.Get(username)
	if !ok {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	csrf := a.Auth.CSRFToken(r)
	var jobs []Job
	jobsUnavailable := false
	sites, err := a.Accounts.GetSitesWithError(username)
	assignmentsAvailable := err == nil
	if err != nil {
		jobsUnavailable = true
		log.Printf("customer panel site assignments unavailable: %v", err)
	} else if jobs, err = a.Jobs.ListForOwnersSummaries(8, sites); err != nil {
		jobsUnavailable = true
		log.Printf("customer panel job history unavailable: %v", err)
		jobs = nil
	}
	siteCreationState, siteLimit := customerSiteCreationState(account)
	if !assignmentsAvailable {
		siteCreationState = "unavailable"
	}
	data := map[string]any{
		"Title": "StePanel", "Config": a.Config, "AssetVersion": a.AssetVersion, "CSRF": csrf,
		"AuthEnabled": a.Auth.Enabled, "Username": username, "Now": time.Now(), "Jobs": jobs,
		"JobsUnavailable": jobsUnavailable, "CaddyCacheStatus": a.caddyCacheStatus(),
		"Account": account, "AccountSiteCount": len(sites),
		"CanCreateSite":     siteCreationState == "available",
		"SiteCreationState": siteCreationState, "SiteLimit": siteLimit,
		"Capabilities": a.Capabilities(),
	}
	if err := a.PanelView.Execute(w, data); err != nil {
		log.Printf("customer panel render failed: %v", err)
	}
}

// customerSiteCreationState gives the panel an honest initial capability
// state. Site assignment remains enforced transactionally by AccountStore.
func customerSiteCreationState(account HostingAccount) (string, int) {
	plan, ok := hostingPlans[account.Plan]
	// Members never create sites, so a member record whose copied plan is
	// stale or empty must not surface an "eligibility unavailable" error.
	if accountRole(account) != "owner" {
		return "member", plan.SiteLimit
	}
	if !ok {
		return "unavailable", 0
	}
	if account.Suspended {
		return "suspended", plan.SiteLimit
	}
	if len(account.Sites) >= plan.SiteLimit {
		return "limit", plan.SiteLimit
	}
	return "available", plan.SiteLimit
}
