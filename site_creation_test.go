package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/sitelayout"
	siteauthority "github.com/cyberducttape/StePanel/internal/sites"
)

type siteCreationFixture struct {
	app     *App
	root    string
	webRoot string
	log     string
}

type siteCreationActivationObserver struct {
	siteauthority.Manager
	beforeActivate func()
	activated      bool
}

func (m *siteCreationActivationObserver) ActivateStaged(ctx context.Context, name, staging string) (*siteauthority.Site, error) {
	m.activated = true
	if m.beforeActivate != nil {
		m.beforeActivate()
	}
	return m.Manager.ActivateStaged(ctx, name, staging)
}

// newSiteCreationFixture builds an App whose site helper is a script that
// records each call and, like stepanel-sitectl, creates the site root on
// prepare and removes it on delete. failOn names an action that fails.
func newSiteCreationFixture(t *testing.T, failOn string) *siteCreationFixture {
	t.Helper()
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 32))
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites"), 0o750); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "sitectl.log")
	script := `#!/usr/bin/env bash
echo "$@" >> "` + log + `"
[[ "$1" == "` + failOn + `" ]] && exit 1
case "$1" in
  prepare-root) mkdir -p "` + webRoot + `/sites/$2" ;;
  delete) rm -rf "` + webRoot + `/sites/$2" ;;
esac
exit 0
`
	sitectl := filepath.Join(root, "fake-sitectl")
	if err := os.WriteFile(sitectl, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := openControlPlaneDB(filepath.Join(root, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	schedules, err := openBackupSchedules(filepath.Join(root, "backups.json"))
	if err != nil {
		t.Fatal(err)
	}
	app := &App{
		Config: Config{
			WebRoot:      webRoot,
			RecoveryRoot: filepath.Join(root, "recovery"),
			AuditLog:     filepath.Join(root, "audit.jsonl"),
			SiteCtl:      sitectl,
			AppCtl:       filepath.Join(root, "fake-appctl"),
		},
		Auth:      Auth{Username: "admin"},
		Jobs:      newJobsWithDB(db, 1),
		Schedules: schedules,
	}
	appctl := "#!/usr/bin/env bash\necho \"$*\" >> \"" + log + "\"\n[[ \"${STEPANEL_TEST_FAIL_RESOURCE:-}\" != \"1\" || \"$1\" != \"resource-apply\" ]]\n"
	if err := os.WriteFile(app.Config.AppCtl, []byte(appctl), 0o700); err != nil {
		t.Fatal(err)
	}
	return &siteCreationFixture{app: app, root: root, webRoot: webRoot, log: log}
}

func (f *siteCreationFixture) helperCalls(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func (f *siteCreationFixture) run(t *testing.T, site string) ([]byte, error) {
	t.Helper()
	item := Job{ID: "create-" + site, Kind: "site.create", StartedAt: time.Now().UTC()}
	item.Payload, _ = json.Marshal(durableSiteCreationRequest{Site: site, Template: "php", Actor: "admin"})
	return f.app.handleSiteCreation(context.Background(), item)
}

func pendingTransactions(t *testing.T, recoveryRoot string) []string {
	t.Helper()
	entries, err := os.ReadDir(recoveryRoot)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var pending []string
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "quarantine" {
			continue
		}
		txn, err := loadSiteTransaction(filepath.Join(recoveryRoot, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if txn.State != "committed" && txn.State != "rolled-back" {
			pending = append(pending, txn.ID)
		}
	}
	return pending
}

func TestSiteCreationPublishesIsolatedBlankPHPSite(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	output, err := f.run(t, "fresh-site")
	if err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(f.webRoot, "sites", "fresh-site", "public", "index.php"))
	if err != nil {
		t.Fatal("placeholder page was not published: ", err)
	}
	if !strings.Contains(string(index), "PHP_VERSION") || strings.Contains(string(index), "example.") {
		t.Fatalf("unexpected placeholder page:\n%s", index)
	}
	if calls := f.helperCalls(t); calls != "prepare-root fresh-site\nseal fresh-site\n" {
		t.Fatalf("site helper calls = %q, want prepare then seal", calls)
	}
	if pending := pendingTransactions(t, f.app.Config.RecoveryRoot); len(pending) != 0 {
		t.Fatalf("creation left pending recovery transactions: %v", pending)
	}
	var result SiteCreationResult
	if err := json.Unmarshal(output, &result); err != nil || result.Site != "fresh-site" || len(result.NextSteps) == 0 {
		t.Fatalf("result = %s, %v", output, err)
	}
	audit, err := os.ReadFile(f.app.Config.AuditLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{`"site.created.initiated"`, `"site.created"`} {
		if !strings.Contains(string(audit), action) {
			t.Errorf("audit log has no %s event", action)
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(f.webRoot, "sites", ".stepanel-create-*")); len(leftovers) != 0 {
		t.Fatalf("staging left behind: %v", leftovers)
	}
}

func TestWordPressNamesFitManagedDatabaseLimitsAndDoNotCollideOnTruncation(t *testing.T) {
	first := strings.Repeat("a", 32) + "-one"
	second := strings.Repeat("a", 32) + "-two"
	for _, site := range []string{"shop", first, second} {
		if got := wordpressDatabaseName(site); len(got) > 64 || !validManagedDatabaseIdentifier(got, 64) {
			t.Errorf("invalid WordPress database name for %q: %q", site, got)
		}
		if got := wordpressDatabaseUser(site); len(got) > 32 || !validManagedDatabaseIdentifier(got, 32) || got[0] < 'a' || got[0] > 'z' {
			t.Errorf("invalid WordPress database user for %q: %q", site, got)
		}
	}
	if wordpressDatabaseName(first) == wordpressDatabaseName(second) || wordpressDatabaseUser(first) == wordpressDatabaseUser(second) {
		t.Fatal("different site names collided in generated WordPress database identity")
	}
	password, err := randomWordPressDBPassword()
	if err != nil {
		t.Fatal(err)
	}
	if !validDatabasePassword(password) {
		t.Fatalf("generated database password is not accepted by the database helper policy: %q", password)
	}
}

func TestCustomerCanQueueSiteCreationWithinAssignedPlan(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	f.app.Accounts = accounts
	f.app.Auth.Accounts = accounts
	request := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"site":"customer-site","template":"php"}`))
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "customer"))
	response := httptest.NewRecorder()
	f.app.siteCreate(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("customer site creation status = %d, body = %s", response.Code, response.Body.String())
	}
	account, ok := accounts.Get("customer")
	if !ok || len(account.Sites) != 1 || account.Sites[0] != "customer-site" {
		t.Fatalf("customer assignment = %#v, exists=%v", account, ok)
	}
	var queued map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &queued); err != nil || queued["job_id"] == "" {
		t.Fatalf("queue response = %s, %v", response.Body, err)
	}
	job, ok := f.app.Jobs.Get(queued["job_id"])
	if !ok || job.Kind != "site.create" || job.User != "customer-site" {
		t.Fatalf("queued site job = %#v, exists=%v", job, ok)
	}
}

func TestCustomerSiteCreationRetryReturnsExistingJob(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	f.app.Accounts = accounts
	f.app.Auth.Accounts = accounts
	first := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"site":"retry-site","template":"php"}`))
	first.Header.Set("Idempotency-Key", "create-retry-1")
	first = first.WithContext(context.WithValue(first.Context(), apiTokenUsernameKey{}, "customer"))
	firstResponse := httptest.NewRecorder()
	f.app.siteCreate(firstResponse, first)
	if firstResponse.Code != http.StatusAccepted {
		t.Fatalf("first create status = %d, body = %s", firstResponse.Code, firstResponse.Body.String())
	}
	var firstJob map[string]string
	if err := json.Unmarshal(firstResponse.Body.Bytes(), &firstJob); err != nil {
		t.Fatal(err)
	}
	second := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"site":"retry-site","template":"php"}`))
	second.Header.Set("Idempotency-Key", "create-retry-1")
	second = second.WithContext(context.WithValue(second.Context(), apiTokenUsernameKey{}, "customer"))
	secondResponse := httptest.NewRecorder()
	f.app.siteCreate(secondResponse, second)
	if secondResponse.Code != http.StatusAccepted {
		t.Fatalf("retry create status = %d, body = %s", secondResponse.Code, secondResponse.Body.String())
	}
	var secondJob map[string]string
	if err := json.Unmarshal(secondResponse.Body.Bytes(), &secondJob); err != nil {
		t.Fatal(err)
	}
	if firstJob["job_id"] == "" || secondJob["job_id"] != firstJob["job_id"] {
		t.Fatalf("retry jobs = first=%q second=%q, want same job", firstJob["job_id"], secondJob["job_id"])
	}
	if account, ok := accounts.Get("customer"); !ok || len(account.Sites) != 1 || account.Sites[0] != "retry-site" {
		t.Fatalf("retry changed ownership = %#v, exists=%v", account, ok)
	}
}

func TestSiteCreationIdempotencyKeyIsScopedToTenant(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, username := range []string{"tenant-one", "tenant-two"} {
		if _, err := accounts.Create(username, "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
			t.Fatal(err)
		}
	}
	f.app.Accounts, f.app.Auth.Accounts = accounts, accounts
	create := func(username string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"site":"shared-name","template":"php"}`))
		request.Header.Set("Idempotency-Key", "same-client-supplied-key")
		request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, username))
		response := httptest.NewRecorder()
		f.app.siteCreate(response, request)
		return response
	}
	first := create("tenant-one")
	if first.Code != http.StatusAccepted {
		t.Fatalf("first tenant status = %d, body = %s", first.Code, first.Body.String())
	}
	var firstPayload map[string]string
	if err := json.Unmarshal(first.Body.Bytes(), &firstPayload); err != nil {
		t.Fatal(err)
	}
	if firstPayload["job_id"] == "" {
		t.Fatalf("first tenant response lacks a job id: %s", first.Body.String())
	}
	second := create("tenant-two")
	if strings.Contains(second.Body.String(), firstPayload["job_id"]) || strings.Contains(second.Body.String(), "/api/jobs/"+firstPayload["job_id"]) {
		t.Fatalf("second tenant received first tenant's job metadata: %s", second.Body.String())
	}
}

// A failure after the helper prepared the site removes everything this job
// created: the published tree, the account and site root (through the
// helper's delete), and the staging tree.
func TestSiteCreationFailureRemovesPreparedSite(t *testing.T) {
	f := newSiteCreationFixture(t, "seal")
	if _, err := f.run(t, "fresh-site"); err == nil {
		t.Fatal("creation succeeded although sealing failed")
	}
	if calls := f.helperCalls(t); calls != "prepare-root fresh-site\nseal fresh-site\ndelete fresh-site\n" {
		t.Fatalf("site helper calls = %q, want prepare, seal, then delete", calls)
	}
	if _, err := os.Lstat(filepath.Join(f.webRoot, "sites", "fresh-site")); !os.IsNotExist(err) {
		t.Fatalf("partially created site remains: %v", err)
	}
	if pending := pendingTransactions(t, f.app.Config.RecoveryRoot); len(pending) != 0 {
		t.Fatalf("failed creation left pending recovery transactions: %v", pending)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(f.webRoot, "sites", ".stepanel-create-*")); len(leftovers) != 0 {
		t.Fatalf("staging left behind: %v", leftovers)
	}
	audit, _ := os.ReadFile(f.app.Config.AuditLog)
	if !strings.Contains(string(audit), `"site.created.failed"`) {
		t.Fatal("failed creation has no site.created.failed audit event")
	}
}

// A dashboard poll during the job caches the half-created site; a rolled-back
// creation must not keep offering it.
func TestSiteCreationFailureForgetsCachedSiteList(t *testing.T) {
	f := newSiteCreationFixture(t, "seal")
	f.app.MetadataCache = NewMetadataCache(time.Hour)
	f.app.MetadataCache.SetSites([]string{"fresh-site"})
	if _, err := f.run(t, "fresh-site"); err == nil {
		t.Fatal("creation succeeded although sealing failed")
	}
	if cached, ok := f.app.MetadataCache.GetSites(); ok {
		t.Fatalf("rolled-back creation left the cached site list %v", cached)
	}
}

func TestTerminalCustomerSiteCreationFailureReleasesAssignment(t *testing.T) {
	f := newSiteCreationFixture(t, "seal")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"fresh-site"}); err != nil {
		t.Fatal(err)
	}
	f.app.Accounts = accounts
	f.app.Auth.Accounts = accounts
	item := Job{ID: "create-fresh-site", Kind: "site.create", MaxAttempts: 1, StartedAt: time.Now().UTC()}
	item.Payload, _ = json.Marshal(durableSiteCreationRequest{Site: "fresh-site", Template: "php", Actor: "customer", CustomerProvisioning: true, TenantID: "customer", TenantBound: true})
	if _, err := f.app.handleSiteCreation(context.Background(), item); err == nil {
		t.Fatal("terminal site creation unexpectedly succeeded")
	}
	if account, ok := accounts.Get("customer"); !ok || len(account.Sites) != 0 {
		t.Fatalf("customer assignment after terminal failure = %#v, exists=%v", account, ok)
	}
}

func TestCustomerSiteCreationEnforcesPlanResourcesBeforeActivation(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"limited-site"}); err != nil {
		t.Fatal(err)
	}
	resources, err := OpenResourceStore(filepath.Join(f.root, "resources.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.app.Accounts, f.app.Resources = accounts, resources
	manager, err := siteauthority.NewDefaultManager(f.webRoot)
	if err != nil {
		t.Fatal(err)
	}
	observer := &siteCreationActivationObserver{Manager: manager, beforeActivate: func() {
		profile, ok := resources.values["limited-site"]
		if !ok || profile.State != "applied" {
			t.Errorf("site activation began before limits were applied: %#v, exists=%v", profile, ok)
		}
	}}
	f.app.siteManager = observer
	item := Job{ID: "create-limited-site", Kind: "site.create", MaxAttempts: 1, StartedAt: time.Now().UTC()}
	item.Payload, _ = json.Marshal(durableSiteCreationRequest{Site: "limited-site", Template: "php", Actor: "customer", CustomerProvisioning: true, TenantID: "customer", TenantBound: true})
	if _, err := f.app.handleSiteCreation(context.Background(), item); err != nil {
		t.Fatal(err)
	}
	profile, ok := resources.values["limited-site"]
	if !ok || profile.State != "applied" || profile.Account != "customer" {
		t.Fatalf("provisioned resource profile = %#v, exists=%v", profile, ok)
	}
	calls := f.helperCalls(t)
	resourceApply, seal := strings.Index(calls, "resource-apply limited-site"), strings.Index(calls, "seal limited-site")
	if resourceApply < 0 || seal < 0 || resourceApply > seal {
		t.Fatalf("resource ceilings were not applied before site sealing: %q", calls)
	}
	if !observer.activated {
		t.Fatal("site activation was never reached")
	}
}

func TestCustomerSiteCreationDoesNotActivateWhenPlanEnforcementFails(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"limited-site"}); err != nil {
		t.Fatal(err)
	}
	resources, err := OpenResourceStore(filepath.Join(f.root, "resources.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.app.Accounts, f.app.Resources = accounts, resources
	manager, err := siteauthority.NewDefaultManager(f.webRoot)
	if err != nil {
		t.Fatal(err)
	}
	observer := &siteCreationActivationObserver{Manager: manager}
	f.app.siteManager = observer
	t.Setenv("STEPANEL_TEST_FAIL_RESOURCE", "1")
	item := Job{ID: "create-limited-site", Kind: "site.create", MaxAttempts: 1, StartedAt: time.Now().UTC()}
	item.Payload, _ = json.Marshal(durableSiteCreationRequest{Site: "limited-site", Template: "php", Actor: "customer", CustomerProvisioning: true, TenantID: "customer", TenantBound: true})
	if _, err := f.app.handleSiteCreation(context.Background(), item); err == nil {
		t.Fatal("creation succeeded despite resource enforcement failure")
	}
	if observer.activated {
		t.Fatal("site activated before resource enforcement succeeded")
	}
	if _, err := os.Lstat(filepath.Join(f.webRoot, "sites", "limited-site")); !os.IsNotExist(err) {
		t.Fatalf("site tree was activated despite failed resource enforcement: %v", err)
	}
	if _, ok := resources.values["limited-site"]; ok {
		t.Fatal("failed provisioning left its newly-created resource profile behind")
	}
}

// A second creation job for a site that another job already created fails,
// but must not release the reservation that now belongs to the live site.
func TestDuplicateCustomerSiteCreationKeepsAssignmentOfExistingSite(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"live-site"}); err != nil {
		t.Fatal(err)
	}
	f.app.Accounts = accounts
	f.app.Auth.Accounts = accounts
	if err := os.MkdirAll(filepath.Join(f.webRoot, "sites", "live-site", "public"), 0o750); err != nil {
		t.Fatal(err)
	}
	item := Job{ID: "create-live-site-again", Kind: "site.create", MaxAttempts: 1, StartedAt: time.Now().UTC()}
	item.Payload, _ = json.Marshal(durableSiteCreationRequest{Site: "live-site", Template: "php", Actor: "customer", CustomerProvisioning: true, TenantID: "customer", TenantBound: true})
	if _, err := f.app.handleSiteCreation(context.Background(), item); err == nil {
		t.Fatal("duplicate site creation unexpectedly succeeded")
	}
	if account, ok := accounts.Get("customer"); !ok || len(account.Sites) != 1 || account.Sites[0] != "live-site" {
		t.Fatalf("customer assignment after duplicate creation failure = %#v, exists=%v", account, ok)
	}
}

func TestSiteCreationRefusesExistingSite(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	existing := filepath.Join(f.webRoot, "sites", "taken", "public")
	if err := os.MkdirAll(existing, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(existing, "index.html"), []byte("live"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(t, "taken"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("creation over an existing site err = %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(existing, "index.html")); string(data) != "live" {
		t.Fatal("existing site was modified")
	}
	if calls := f.helperCalls(t); calls != "" {
		t.Fatalf("site helper ran for an existing site: %q", calls)
	}
}

// A worker killed after activation leaves a journal; startup recovery rolls
// the creation back completely, including the prepared account.
func TestStartupRecoveryRemovesInterruptedSiteCreation(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	resources, err := OpenResourceStore(filepath.Join(f.root, "resources.json"))
	if err != nil {
		t.Fatal(err)
	}
	profile := resourceProfileForPlan("customer", "half-made", hostingPlans["starter"])
	if err := persistMapKeyChange(resources.values, "half-made", &profile, resources.persistLocked); err != nil {
		t.Fatal(err)
	}
	f.app.Resources = resources
	routes, err := OpenRouteStore(filepath.Join(f.root, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	routeName := siteVHostConfigName("caddy", "half-made", "half.example.test")
	if err := routes.save(routeState(routeName, "half-made", "half.example.test", "applied")); err != nil {
		t.Fatal(err)
	}
	f.app.Routes = routes
	canonical := filepath.Join(f.webRoot, "sites", "half-made", "public")
	txn, err := BeginSiteTransaction(f.app.Config.RecoveryRoot, canonical, siteCreationTransactionKind, AuthorizedSite{site: "half-made"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(canonical, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := txn.persist(); err != nil {
		t.Fatal(err)
	}
	manager, err := siteauthority.NewDefaultManager(f.webRoot)
	if err != nil {
		t.Fatal(err)
	}
	if failures := recoverUncleanShutdownWithRoutes(f.app.Config, manager, f.app.acquireSiteMutationLockContext, routes, resources); len(failures) != 0 {
		t.Fatalf("recovery failures: %v", failures)
	}
	if len(routes.list()) != 0 {
		t.Fatalf("interrupted site creation left desired route state: %#v", routes.list())
	}
	if _, exists := resources.values["half-made"]; exists {
		t.Fatal("interrupted site creation left a stale resource profile")
	}
	if _, err := os.Lstat(filepath.Join(f.webRoot, "sites", "half-made")); !os.IsNotExist(err) {
		t.Fatalf("interrupted site creation remains after recovery: %v", err)
	}
	if calls := f.helperCalls(t); !strings.Contains(calls, "delete half-made") {
		t.Fatalf("recovery did not remove the prepared site account: %q", calls)
	}
}

func postSiteCreate(t *testing.T, app *App, body, user string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(body))
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, user))
	response := httptest.NewRecorder()
	app.sites(response, request)
	return response
}

func TestSiteCreateEndpointValidatesAndQueues(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	if err := os.MkdirAll(filepath.Join(f.webRoot, "sites", "taken"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"invalid name":         {`{"site":"../etc"}`, http.StatusUnprocessableEntity},
		"uppercase name":       {`{"site":"Site"}`, http.StatusUnprocessableEntity},
		"unsupported template": {`{"site":"new-site","template":"cobol"}`, http.StatusUnprocessableEntity},
		"existing site":        {`{"site":"taken"}`, http.StatusConflict},
		"malformed":            {`{`, http.StatusBadRequest},
	} {
		if got := postSiteCreate(t, f.app, tc.body, "admin").Code; got != tc.want {
			t.Errorf("%s: status %d, want %d", name, got, tc.want)
		}
	}
	if got := postSiteCreate(t, f.app, `{"site":"new-site"}`, "customer").Code; got != http.StatusForbidden {
		t.Errorf("non-administrator: status %d, want 403", got)
	}
	response := postSiteCreate(t, f.app, `{"site":"new-site"}`, "admin")
	if response.Code != http.StatusAccepted {
		t.Fatalf("create status %d: %s", response.Code, response.Body.String())
	}
	var queued map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &queued); err != nil {
		t.Fatal(err)
	}
	item, ok := f.app.Jobs.Get(queued["job_id"])
	if !ok || item.Kind != "site.create" || item.User != "new-site" {
		t.Fatalf("queued job = %#v, %v", item, ok)
	}
	var payload durableSiteCreationRequest
	if err := json.Unmarshal(item.Payload, &payload); err != nil || payload.Template != "php" || payload.Actor != "admin" {
		t.Fatalf("queued payload = %s, %v", item.Payload, err)
	}
}

// placedSiteCreationFixture extends the creation fixture with a hosting-account
// home root and a registered placement database (ADR-0007).
func placedSiteCreationFixture(t *testing.T, failOn string) (*siteCreationFixture, string) {
	t.Helper()
	f := newSiteCreationFixture(t, failOn)
	f.app.Config.HomeRoot = filepath.Join(f.root, "home")
	registerSitePlacementDB(f.app.Jobs.db)
	t.Cleanup(func() { registerSitePlacementDB(nil) })
	return f, f.app.Config.HomeRoot
}

func (f *siteCreationFixture) runPlaced(t *testing.T, site string, placement sitelayout.Placement) ([]byte, error) {
	t.Helper()
	item := Job{ID: "create-" + site, Kind: "site.create", StartedAt: time.Now().UTC()}
	item.Payload, _ = json.Marshal(durableSiteCreationRequest{Site: site, Template: "php", Actor: "admin",
		Account: placement.Account, Kind: string(placement.Kind), Directory: placement.Directory})
	return f.app.handleSiteCreation(context.Background(), item)
}

func TestPlacedSiteCreationPublishesIntoTheAccountHome(t *testing.T) {
	f, homeRoot := placedSiteCreationFixture(t, "")
	main := sitelayout.Placement{Site: "alice", Account: "alice", UnixUser: "alice", Kind: sitelayout.KindMain, Directory: sitelayout.MainDirectory}
	output, err := f.runPlaced(t, "alice", main)
	if err != nil {
		t.Fatal(err)
	}
	var result SiteCreationResult
	if err := json.Unmarshal(output, &result); err != nil || result.PublicRoot != filepath.Join(homeRoot, "alice", "public_html") {
		t.Fatalf("result = %s, %v", output, err)
	}
	if _, err := os.Stat(filepath.Join(homeRoot, "alice", "public_html", "index.php")); err != nil {
		t.Fatalf("main site page was not published in public_html: %v", err)
	}
	addon := sitelayout.Placement{Site: "shop", Account: "alice", UnixUser: "alice", Kind: sitelayout.KindAddon, Directory: "shop.example.org"}
	if _, err := f.runPlaced(t, "shop", addon); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(homeRoot, "alice", "shop.example.org", "index.php")); err != nil {
		t.Fatalf("addon site page was not published beside public_html: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.webRoot, "sites", "alice", "public")); !os.IsNotExist(err) {
		t.Fatalf("a placed site was also published in the legacy tree: %v", err)
	}
	if _, err := f.runPlaced(t, "alice2", sitelayout.Placement{Site: "alice2", Account: "alice", UnixUser: "alice", Kind: sitelayout.KindMain, Directory: sitelayout.MainDirectory}); err == nil {
		t.Fatal("an account received a second main site")
	}
	if leftovers, _ := filepath.Glob(filepath.Join(homeRoot, ".stepanel-manager-staging", ".stepanel-create-*")); len(leftovers) != 0 {
		t.Fatalf("staging left behind: %v", leftovers)
	}
}

func TestFailedPlacedSiteCreationForgetsItsPlacement(t *testing.T) {
	f, homeRoot := placedSiteCreationFixture(t, "seal")
	placement := sitelayout.Placement{Site: "alice", Account: "alice", UnixUser: "alice", Kind: sitelayout.KindMain, Directory: sitelayout.MainDirectory}
	if _, err := f.runPlaced(t, "alice", placement); err == nil {
		t.Fatal("creation succeeded although sealing failed")
	}
	if _, err := sitelayout.Get(f.app.Jobs.db, "alice"); !errors.Is(err, sitelayout.ErrNotPlaced) {
		t.Fatalf("failed creation kept its placement: %v", err)
	}
	if _, err := os.Stat(filepath.Join(homeRoot, "alice", "public_html")); !os.IsNotExist(err) {
		t.Fatalf("failed creation left its document root: %v", err)
	}
	// The account and its home stay for the account's other or later sites.
	if _, ok, err := sitelayout.AccountUser(f.app.Jobs.db, "alice"); err != nil || !ok {
		t.Fatalf("account identity after failure = %v, %v", ok, err)
	}
}

func TestSiteCreateEndpointPlacesSitesInAccounts(t *testing.T) {
	f, homeRoot := placedSiteCreationFixture(t, "")
	request := func(body string) *httptest.ResponseRecorder { return postSiteCreate(t, f.app, body, "admin") }
	rec := request(`{"site":"alice"}`)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"document_root":"`+filepath.Join(homeRoot, "alice", "public_html")+`"`) {
		t.Fatalf("site without an account = %d %s; want account alice with public_html", rec.Code, rec.Body.String())
	}
	if rec := request(`{"site":"9lives"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("site name that is not a valid account = %d", rec.Code)
	}
	if rec := request(`{"site":"shop","account":"alice","kind":"addon"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("addon site without a domain = %d", rec.Code)
	}
}

func TestWordPressProvisioningCapabilityExplainsUnsupportedHost(t *testing.T) {
	app := &App{Config: Config{Production: true, DBEngine: "postgresql", WebServer: "openlitespeed"}}
	capability := app.wordpressProvisioningCapability()
	if capability.Available || len(capability.Reasons) < 9 {
		t.Fatalf("unsupported host capability = %+v", capability)
	}
	joined := strings.Join(capability.Reasons, "\n")
	for _, reason := range []string{"MySQL or MariaDB", "OpenLiteSpeed", "site web root", "managed database helper", "WP-CLI", "backup root", "backup scheduler", "capacity ledger", "Durable route state"} {
		if !strings.Contains(joined, reason) {
			t.Errorf("capability reasons do not explain %q: %s", reason, joined)
		}
	}
	response := httptest.NewRecorder()
	app.siteCapabilities(response, httptest.NewRequest(http.MethodGet, "/api/site-capabilities", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"wordpress_provisioning":{"available":false,"reasons":[`) || !strings.Contains(response.Body.String(), "selected database engine is PostgreSQL") {
		t.Fatalf("site capabilities response = %d %s", response.Code, response.Body.String())
	}
}

func TestWordPressProvisioningCapabilityRequiresDurableCapacityLedgerInProduction(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"dbctl", "wp"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{
		Config: Config{Production: true, DBEngine: "mariadb", WebServer: "caddy", WebRoot: root, DBCtl: filepath.Join(root, "dbctl"), WPCLI: filepath.Join(root, "wp"), BackupRoot: filepath.Join(root, "backups")},
		Routes: &RouteStore{}, Schedules: &backupSchedules{items: map[string]BackupSchedule{}},
	}
	capability := app.wordpressProvisioningCapability()
	if capability.Available || !strings.Contains(strings.Join(capability.Reasons, "\n"), "durable backup capacity ledger") {
		t.Fatalf("production capability without ledger = %+v; want actionable capacity-ledger blocker", capability)
	}
}

func TestWordPressProvisioningCapabilityAvailableWithRequiredHostFeatures(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"dbctl", "wp"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{Config: Config{
		DBEngine: "mariadb", WebServer: "caddy", DBCtl: filepath.Join(root, "dbctl"),
		WPCLI: filepath.Join(root, "wp"), BackupRoot: filepath.Join(root, "backups"), WebRoot: filepath.Join(root, "www"),
	}, Routes: &RouteStore{}, Schedules: &backupSchedules{items: map[string]BackupSchedule{}}}
	capability := app.wordpressProvisioningCapability()
	if !capability.Available || len(capability.Reasons) != 0 {
		t.Fatalf("supported host capability = %+v", capability)
	}
}

func TestSiteCreationRefusesOptionLikeNames(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	f.app.Accounts = accounts
	f.app.Auth.Accounts = accounts
	for _, name := range []string{"-x", "--help", "-rf"} {
		request := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"site":"`+name+`","template":"php"}`))
		request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "customer"))
		response := httptest.NewRecorder()
		f.app.siteCreate(response, request)
		if response.Code != http.StatusUnprocessableEntity {
			t.Errorf("site %q: status = %d, body = %s; want 422", name, response.Code, response.Body.String())
		}
	}
}
