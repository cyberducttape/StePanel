package stepanel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func newCustomerPanelApp(t *testing.T) *App {
	t.Helper()
	a, _ := newSiteFilesApp(t)
	dashboard, panel, err := loadViews()
	if err != nil {
		t.Fatal(err)
	}
	a.View, a.PanelView = dashboard, panel
	a.Jobs = &Jobs{}
	a.Accounts.SetCachedAccount(HostingAccount{
		Username: "alice", Plan: "agency", Sites: []string{"alice", "shop", "legacy"},
	})
	return a
}

func asCustomer(r *http.Request, user string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), apiTokenUsernameKey{}, user))
}

func TestCustomerPanelExplainsSitePlanLimit(t *testing.T) {
	a := newCustomerPanelApp(t)
	a.Accounts.SetCachedAccount(HostingAccount{
		Username: "alice", Plan: "starter", Sites: []string{"alice"},
	})
	w := httptest.NewRecorder()
	a.customerPanel(w, asCustomer(httptest.NewRequest(http.MethodGet, "/panel", nil), "alice"))
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("customer panel = %d %s", w.Code, body)
	}
	for _, want := range []string{
		`data-site-creation-state="limit"`,
		`data-site-limit="1"`,
		`id="siteCreationLimitNotice"`,
		"Your plan includes 1 website, and all 1 slots are in use.",
		"Contact your hosting provider to review plan capacity",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("site-limit panel is missing %q", want)
		}
	}
	if strings.Contains(body, `id="siteCreateForm"`) {
		t.Fatal("site creation form is shown after the account reached its site limit")
	}
}

func TestCustomerPanelShowsConfiguredSupportLinks(t *testing.T) {
	a := newCustomerPanelApp(t)
	a.Config.SupportURL = "https://hosting.example.net/help"
	a.Config.SupportEmail = "support@hosting.example.net"
	a.Config.PublicIPv4 = "8.8.8.8"
	w := httptest.NewRecorder()
	a.customerPanel(w, asCustomer(httptest.NewRequest(http.MethodGet, "/panel", nil), "alice"))
	if w.Code != http.StatusOK {
		t.Fatalf("customer panel = %d %s", w.Code, w.Body)
	}
	for _, want := range []string{
		`aria-label="Hosting support"`,
		`href="https://hosting.example.net/help"`,
		`href="mailto:support@hosting.example.net"`,
		"Support center",
		"Email support",
		`data-public-ipv4="8.8.8.8"`,
		`id="panelPublicIPv4"`,
		"Use this IPv4 address as the value for your domain’s A record",
		"Copy IPv4 address",
	} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("customer panel is missing configured support link %q", want)
		}
	}
}

func TestCustomerActivityShowsJobReferenceForSupport(t *testing.T) {
	a := newCustomerPanelApp(t)
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a.Jobs = newJobsWithDB(db, 8)
	job, err := a.Jobs.Enqueue("site.create", "alice", "", nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.customerPanel(w, asCustomer(httptest.NewRequest(http.MethodGet, "/panel", nil), "alice"))
	if w.Code != http.StatusOK {
		t.Fatalf("customer panel = %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), `Reference: <code>`+job.ID+`</code>`) {
		t.Fatalf("customer activity does not show job reference %q", job.ID)
	}
}

func TestViewerCannotCancelAssignedSiteJob(t *testing.T) {
	a, _ := newSiteFilesApp(t)
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a.Jobs = newJobsWithDB(db, 8)
	job, err := a.Jobs.Enqueue("site.operation", "shop", "", nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	viewer := cachedAccount(t, a.Accounts, "alice")
	viewer.Role = "viewer"
	a.Accounts.SetCachedAccount(viewer)
	a.Auth.Accounts = a.Accounts
	r := httptest.NewRequest(http.MethodPost, "/api/jobs/"+job.ID, nil)
	r = r.WithContext(context.WithValue(r.Context(), apiTokenUsernameKey{}, "alice"))
	w := httptest.NewRecorder()
	a.jobStatus(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("viewer cancellation = %d %s, want forbidden", w.Code, w.Body)
	}
	if current, ok := a.Jobs.Get(job.ID); !ok || current.State != "queued" || current.Cancel {
		t.Fatalf("viewer cancellation changed job state: found=%t job=%+v", ok, current)
	}
}

func TestCustomerSiteCreationStateTreatsMembersAsMembersBeforePlanLookup(t *testing.T) {
	for _, plan := range []string{"", "retired-plan", "starter"} {
		state, _ := customerSiteCreationState(HostingAccount{Username: "alice-dev", TenantID: "alice", Role: "developer", Plan: plan})
		if state != "member" {
			t.Errorf("member with plan %q state = %q, want member", plan, state)
		}
	}
	if state, limit := customerSiteCreationState(HostingAccount{Username: "bob", Plan: "retired-plan"}); state != "unavailable" || limit != 0 {
		t.Errorf("owner with unknown plan = %q/%d, want unavailable/0", state, limit)
	}
	if state, limit := customerSiteCreationState(HostingAccount{Username: "carol", Plan: "starter", Suspended: true}); state != "suspended" || limit != 1 {
		t.Errorf("suspended owner = %q/%d, want suspended/1", state, limit)
	}
	if state, _ := customerSiteCreationState(HostingAccount{Username: "dave", Plan: "professional", Sites: []string{"dave"}}); state != "available" {
		t.Errorf("owner under limit = %q, want available", state)
	}
}

func TestCustomersGetTheirOwnPanel(t *testing.T) {
	a := newCustomerPanelApp(t)
	w := httptest.NewRecorder()
	a.dashboard(w, asCustomer(httptest.NewRequest(http.MethodGet, "/", nil), "alice"))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/panel" {
		t.Fatalf("customer dashboard = %d %q, want a redirect to /panel", w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	a.customerPanel(w, asCustomer(httptest.NewRequest(http.MethodGet, "/panel", nil), "alice"))
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("customer panel = %d %s", w.Code, body)
	}
	if !strings.Contains(body, "Recent activity is temporarily unavailable") || strings.Contains(body, "No recent operations for your websites.") {
		t.Fatal("customer panel presents unavailable durable job history as an empty history")
	}
	for _, want := range []string{`id="fileManager"`, `id="siteCreateForm"`, `name="kind"`, `id="accountTokenForm"`, "/static/panel.js", "appearanceDialog", `id="jobCenter"`} {
		if !strings.Contains(body, want) {
			t.Errorf("customer panel is missing %s", want)
		}
	}
	for _, operatorOnly := range []string{`href="#migrations"`, `id="accounts"`, "Customers</a>", "/static/admin-accounts.js", `name="account"`} {
		if strings.Contains(body, operatorOnly) {
			t.Errorf("customer panel shows operator content %s", operatorOnly)
		}
	}
	// Without the account store the panel fails closed instead of bouncing
	// the customer between "/" and "/panel".
	a.Accounts, w = nil, httptest.NewRecorder()
	a.customerPanel(w, asCustomer(httptest.NewRequest(http.MethodGet, "/panel", nil), "alice"))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("panel without accounts = %d %q", w.Code, w.Header().Get("Location"))
	}
	// The administrator keeps the operator dashboard.
	w = httptest.NewRecorder()
	a.customerPanel(w, asCustomer(httptest.NewRequest(http.MethodGet, "/panel", nil), "admin"))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("administrator panel = %d %q, want a redirect to /", w.Code, w.Header().Get("Location"))
	}
}

func TestAccountHostingListsPlacedSitesMainFirst(t *testing.T) {
	a := newCustomerPanelApp(t)
	w := httptest.NewRecorder()
	a.accountHosting(w, asCustomer(httptest.NewRequest(http.MethodGet, "/api/account/hosting", nil), "alice"))
	var view HostingAccountView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
		t.Fatalf("hosting = %d %s", w.Code, w.Body)
	}
	if view.Account != "alice" || view.UnixUser != "alice" || !strings.HasSuffix(view.Home, "/alice") || len(view.Sites) != 3 {
		t.Fatalf("hosting view = %+v", view)
	}
	if view.Sites[0].Site != "alice" || view.Sites[0].Kind != "main" || !strings.HasSuffix(view.Sites[0].DocRoot, "/alice/public_html") ||
		view.Sites[1].Site != "shop" || view.Sites[1].Directory != "shop.example.org" || view.Sites[2].Site != "legacy" || view.Sites[2].Placed {
		t.Fatalf("hosting sites = %+v", view.Sites)
	}
	w = httptest.NewRecorder()
	a.accountHosting(w, asCustomer(httptest.NewRequest(http.MethodGet, "/api/account/hosting", nil), "admin"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("administrator hosting = %d", w.Code)
	}
	// bob's view never includes alice's sites.
	w = httptest.NewRecorder()
	a.accountHosting(w, asCustomer(httptest.NewRequest(http.MethodGet, "/api/account/hosting", nil), "bob"))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "public_html") || strings.Contains(w.Body.String(), "shop") {
		t.Fatalf("bob's hosting = %d %s", w.Code, w.Body)
	}
}

func TestLocalPreviewDashboardExplainsMissingHostIntegrations(t *testing.T) {
	a := newCustomerPanelApp(t)
	render := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		a.dashboard(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("dashboard = %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	a.Auth = Auth{Username: "admin", DevelopmentAdmin: true}
	body := render()
	for _, want := range []string{`data-local-preview="true"`, `id="localPreviewBanner"`, "You are looking at a local preview"} {
		if !strings.Contains(body, want) {
			t.Errorf("local preview dashboard is missing %q", want)
		}
	}
	// Without the explicit loopback development principal the notice must
	// not appear: an unauthenticated dashboard is not a sanctioned preview.
	a.Auth = Auth{Username: "admin"}
	if a.localPreview() {
		t.Error("dashboard without the development principal claims to be a local preview")
	}
	a.Auth = Auth{Username: "admin", Enabled: true, DevelopmentAdmin: true}
	if a.localPreview() {
		t.Error("an authenticated panel is treated as a local preview")
	}
}

func TestStagingOnlyWarningIsVisibleToOperatorsAndCustomers(t *testing.T) {
	a := newCustomerPanelApp(t)
	a.Config.InstallProfile = "staging-only"
	a.Auth = Auth{Username: "admin", Enabled: true}
	operator := httptest.NewRecorder()
	a.dashboard(operator, asCustomer(httptest.NewRequest(http.MethodGet, "/", nil), "admin"))
	if operator.Code != http.StatusOK || !strings.Contains(operator.Body.String(), `id="stagingOnlyBanner"`) {
		t.Fatalf("operator dashboard omitted staging warning: %d %s", operator.Code, operator.Body)
	}
	customer := httptest.NewRecorder()
	a.customerPanel(customer, asCustomer(httptest.NewRequest(http.MethodGet, "/panel", nil), "alice"))
	if customer.Code != http.StatusOK || !strings.Contains(customer.Body.String(), `id="stagingOnlyBanner"`) {
		t.Fatalf("customer dashboard omitted staging warning: %d %s", customer.Code, customer.Body)
	}
}

// The loopback preview queues jobs under the development audit actor; the
// worker must accept it as the administrator, or the first site a new user
// creates in the preview dead-letters.
func TestDurableSiteJobsAcceptLocalPreviewAdministrator(t *testing.T) {
	a := newCustomerPanelApp(t)
	a.Auth = Auth{Username: "admin", DevelopmentAdmin: true}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	if _, err := a.authorizeDurableSiteJobForTenant("demo", a.Auth.AuditActor(r), "", true, false); err != nil {
		t.Fatalf("preview administrator job rejected: %v", err)
	}
	a.Auth.Enabled = true
	if _, err := a.authorizeDurableSiteJobForTenant("demo", developmentAdminActor, "", true, false); err == nil {
		t.Fatal("authenticated panel accepted the development actor as administrator")
	}
}

// Installation progress reports server-wide totals (every site, restore
// rehearsals, alert tests). A customer owner's role grants every customer
// scope, admin:read included, so only an administrator check keeps it out.
func TestCustomerCannotReadServerInstallationProgress(t *testing.T) {
	a := newCustomerPanelApp(t)
	request := func() *http.Request {
		return asCustomer(httptest.NewRequest(http.MethodGet, "/api/install/progress", nil), "alice")
	}
	reached := false
	probe := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	})
	// The customer request authenticates, so the old any-user route let it in.
	old := httptest.NewRecorder()
	a.Auth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.requireCustomerScope(w, r, "admin:read") {
			probe.ServeHTTP(w, r)
		}
	})).ServeHTTP(old, request())
	if !reached {
		t.Fatalf("test setup: the customer request did not authenticate (status %d)", old.Code)
	}
	w := httptest.NewRecorder()
	a.registerRoutes(fstest.MapFS{}).ServeHTTP(w, request())
	if w.Code != http.StatusForbidden {
		t.Fatalf("customer installation progress = %d %s, want 403", w.Code, w.Body.String())
	}
}
