package stepanel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func deletedSiteFixture(t *testing.T) *App {
	t.Helper()
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 32))
	root := t.TempDir()
	app, db := siteStateProcess(t, filepath.Join(root, "control.db"))
	app.Jobs = newJobsWithDB(db, 1)
	app.Auth = Auth{Username: "admin"}
	helpers := terminationHelpers(t, root, filepath.Join(root, "vhosts"))
	app.Config = Config{WebRoot: filepath.Join(root, "www"), VHostRoot: filepath.Join(root, "vhosts"), ProxyRoot: filepath.Join(root, "proxies"), WebServer: "caddy",
		AuditLog: filepath.Join(root, "audit.jsonl"), VHostCtl: helpers["vhostctl"], AppCtl: helpers["appctl"], SiteCtl: helpers["sitectl"]}
	for _, dir := range []string{filepath.Join(app.Config.WebRoot, "sites"), app.Config.VHostRoot, app.Config.ProxyRoot} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	return app
}

func recordDeletion(t *testing.T, app *App, site, state string) {
	t.Helper()
	now := time.Now().UnixNano()
	if _, err := app.Jobs.db.Exec(`INSERT INTO jobs (id, kind, state, owner, started_at, finished_at, payload, updated_at) VALUES (?, 'site.terminate', ?, ?, ?, ?, '{}', ?)`, "delete-"+site, state, site, now, now, now); err != nil {
		t.Fatal(err)
	}
}

func TestStartupRemovesWhatDeletedSitesLeftBehind(t *testing.T) {
	app := deletedSiteFixture(t)
	for _, site := range []string{"gone", "failed", "missing", "reused"} {
		storeSiteSettings(t, app, site)
	}
	recordDeletion(t, app, "gone", "completed")
	recordDeletion(t, app, "failed", "failed")
	// "missing" has no deletion job: its filesystem may just not be mounted.
	recordDeletion(t, app, "reused", "completed")
	if err := os.MkdirAll(filepath.Join(app.Config.WebRoot, "sites", "reused"), 0o750); err != nil {
		t.Fatal(err)
	}
	// A reservation for a new site of the deleted name is not a leftover.
	if _, err := app.Domains.claimFor("gone", "new.example.com", "bob", true); err != nil && err != errSiteNameReserved {
		t.Fatal(err)
	}
	reservation := DomainClaim{Site: "gone", Domain: "new.example.com", Tenant: "bob", State: "pending", ExpiresAt: time.Now().Add(time.Hour).UTC()}
	if err := persistMapKeyChange(app.Domains.values, reservation.Domain, &reservation, app.Domains.persistLocked); err != nil {
		t.Fatal(err)
	}
	if err := app.cleanUpDeletedSites(t.Context()); err != nil {
		t.Fatal(err)
	}
	// DNS records are kept with their zone.
	for store, count := range storedRecords(app) {
		want := map[string]int{"DNSDesired": 4, "Domains": 4}[store]
		if want == 0 {
			want = 3
		}
		if count != want {
			t.Errorf("%s holds %d records, want %d", store, count, want)
		}
	}
	if app.sitesWithStoredState()["gone"] {
		t.Error("the deleted site still has stored state")
	}
	for _, site := range []string{"failed", "missing", "reused"} {
		if len(app.Access.values[site].Keys) != 1 || !app.sitesWithStoredState()[site] {
			t.Errorf("settings of %s were removed without proof that it was deleted", site)
		}
	}
	if _, err := app.Domains.claimFor("other", "gone.example.com", "bob", false); err != nil {
		t.Errorf("the deleted site's domain cannot be used again: %v", err)
	}
	audit, err := os.ReadFile(app.Config.AuditLog)
	if err != nil || !strings.Contains(string(audit), "site.leftovers.removed") {
		t.Errorf("the removal was not audited: %v", err)
	}
}

func TestDeletedSiteCleanupKeepsANameBeingCreatedAgain(t *testing.T) {
	app := deletedSiteFixture(t)
	storeSiteSettings(t, app, "gone")
	recordDeletion(t, app, "gone", "completed")
	accounts, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	app.Accounts = accounts
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"gone"}); err != nil {
		t.Fatal(err)
	}
	if err := app.cleanUpDeletedSites(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(app.Domains.values) != 1 {
		t.Fatal("the new owner's verified domain was removed")
	}
}

func TestDeletedSiteCleanupReportsAFailedStepAndKeepsTheRest(t *testing.T) {
	app := deletedSiteFixture(t)
	storeSiteSettings(t, app, "gone")
	storeSiteSettings(t, app, "also")
	recordDeletion(t, app, "gone", "completed")
	recordDeletion(t, app, "also", "completed")
	if err := os.WriteFile(app.Config.AppCtl, []byte("#!/usr/bin/env bash\n[[ $2 != gone ]]\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := app.cleanUpDeletedSites(t.Context())
	if err == nil || !strings.Contains(err.Error(), "deleted site gone") {
		t.Fatalf("error = %v, want the failed timer removal", err)
	}
	if state := app.sitesWithStoredState(); !state["gone"] || state["also"] {
		t.Fatalf("leftovers after a partial failure = %v, want only gone to be retried", state)
	}
}

// The web-server helpers refuse a route whose document root is missing, so a
// deleted site's route failed at every start and kept the panel unready.
func TestDeletedSiteRouteNoLongerFailsReconciliation(t *testing.T) {
	app := deletedSiteFixture(t)
	if err := os.WriteFile(app.Config.VHostCtl, []byte("#!/usr/bin/env bash\n[[ $1 == delete ]] || { echo 'site document root is unavailable or unsafe' >&2; exit 1; }\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	name := siteVHostConfigName("caddy", "gone", "gone.example.com")
	if err := app.Routes.save(routeState(name, "gone", "gone.example.com", "applied")); err != nil {
		t.Fatal(err)
	}
	recordDeletion(t, app, "gone", "completed")
	routes := []hostReconciler{{"routes", app.reconcileRoutes}}
	if _, errs := runHostReconcilers(routes, time.Minute); len(errs) == 0 {
		t.Fatal("the leftover route was expected to fail before the cleanup")
	}
	if err := app.cleanUpDeletedSites(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, errs := runHostReconcilers(routes, time.Minute); len(errs) != 0 {
		t.Fatalf("routes still fail after the cleanup: %v", errs)
	}
}
