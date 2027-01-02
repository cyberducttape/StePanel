package stepanel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManagedAppsRejectsOversizedManifest(t *testing.T) {
	root := t.TempDir()
	file, err := os.Create(filepath.Join(root, "example.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxAppStateFileBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := managedAppsWithError(root); !errors.Is(err, errStateFileTooLarge) {
		t.Fatalf("oversized app manifest error = %v, want errStateFileTooLarge", err)
	}
}

func TestSiteDeployUsesValidatedVHostHelper(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "account", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "vhosts"), 0750); err != nil {
		t.Fatal(err)
	}
	argsPath := filepath.Join(root, "args")
	helper := filepath.Join(root, "vhostctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$TEST_VHOST_ARGS\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_VHOST_ARGS", argsPath)
	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: filepath.Join(root, "vhosts"), VHostCtl: helper}}
	requestBody := `{"site":"account","domain":"WWW.Example.com"}`
	previewResponse := httptest.NewRecorder()
	app.siteDeploy(previewResponse, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(requestBody)))
	if previewResponse.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", previewResponse.Code, previewResponse.Body.String())
	}
	var preview ChangePreview
	if err := json.Unmarshal(previewResponse.Body.Bytes(), &preview); err != nil || preview.PreviewToken == "" {
		t.Fatalf("invalid route preview %#v: %v", preview, err)
	}
	applyResponse := httptest.NewRecorder()
	app.siteDeploy(applyResponse, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(`{"site":"account","domain":"www.example.com","preview_token":"`+preview.PreviewToken+`"}`)))
	if applyResponse.Code != http.StatusAccepted {
		t.Fatalf("apply status = %d, body = %s", applyResponse.Code, applyResponse.Body.String())
	}
	assertTestFile(t, argsPath, "apply account www.example.com\n")
}

func TestSiteDeployBatchUsesOneHelperActivationAndCommitsRoutesTogether(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "account", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	vhostRoot := filepath.Join(root, "vhosts")
	if err := os.MkdirAll(vhostRoot, 0750); err != nil {
		t.Fatal(err)
	}
	inputPath := filepath.Join(root, "domains")
	callsPath := filepath.Join(root, "calls")
	helper := filepath.Join(root, "vhostctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n[ \"$1\" = apply-batch ] || exit 1\nprintf 'apply-batch %s\\n' \"$2\" >> \"$TEST_VHOST_BATCH_CALLS\"\ncat > \"$TEST_VHOST_BATCH_INPUT\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_VHOST_BATCH_CALLS", callsPath)
	t.Setenv("TEST_VHOST_BATCH_INPUT", inputPath)
	routes, err := OpenRouteStore(filepath.Join(root, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot, VHostCtl: helper, WebServer: "caddy"}, Routes: routes}
	request := `{"site":"account","domains":["one.example.com","two.example.com"]}`
	previewResponse := httptest.NewRecorder()
	app.siteDeploy(previewResponse, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(request)))
	if previewResponse.Code != http.StatusOK {
		t.Fatalf("batch preview status = %d, body = %s", previewResponse.Code, previewResponse.Body.String())
	}
	var preview ChangePreview
	if err := json.Unmarshal(previewResponse.Body.Bytes(), &preview); err != nil || preview.PreviewToken == "" {
		t.Fatalf("invalid batch preview %#v: %v", preview, err)
	}
	applyResponse := httptest.NewRecorder()
	applyBody := `{"site":"account","domains":["one.example.com","two.example.com"],"preview_token":"` + preview.PreviewToken + `"}`
	app.siteDeploy(applyResponse, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(applyBody)))
	if applyResponse.Code != http.StatusAccepted {
		t.Fatalf("batch apply status = %d, body = %s", applyResponse.Code, applyResponse.Body.String())
	}
	assertTestFile(t, callsPath, "apply-batch account\n")
	assertTestFile(t, inputPath, "one.example.com\ntwo.example.com\n")
	for _, name := range []string{"site-account-one_example_com.caddy", "site-account-two_example_com.caddy"} {
		route, ok := routes.get(name)
		if !ok || route.State != "applied" || route.BatchID != "" || route.BatchSize != 0 {
			t.Fatalf("batch route %q = %#v, present=%t", name, route, ok)
		}
	}
}

func TestSiteDeployBatchRefusesToActivateWithoutDurableRouteStore(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "www", "sites", "account", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "vhosts"), 0750); err != nil {
		t.Fatal(err)
	}
	calledPath := filepath.Join(root, "helper-called")
	helper := filepath.Join(root, "vhostctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf called > \"$TEST_BATCH_HELPER_CALLED\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_BATCH_HELPER_CALLED", calledPath)
	app := &App{Config: Config{WebRoot: filepath.Join(root, "www"), VHostRoot: filepath.Join(root, "vhosts"), VHostCtl: helper, WebServer: "caddy"}}
	response := httptest.NewRecorder()
	app.siteDeployBatch(response, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", nil), siteRoute{
		Site: "account", Domains: []string{"one.example.com", "two.example.com"},
	})
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("batch without durable route store status = %d, body = %s; want service unavailable", response.Code, response.Body.String())
	}
	if _, err := os.Stat(calledPath); !os.IsNotExist(err) {
		t.Fatalf("web-server helper ran without durable grouped recovery state; stat error = %v", err)
	}
}

func TestSiteDeployRefusesToDetachPendingBatchMember(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "account", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	vhostRoot := filepath.Join(root, "vhosts")
	if err := os.MkdirAll(vhostRoot, 0750); err != nil {
		t.Fatal(err)
	}
	routes, err := OpenRouteStore(filepath.Join(root, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	transitions := []routeTransition{
		{name: "site-account-one_example_com.caddy", site: "account", domain: "one.example.com", state: "pending", batchID: "batch-detach-test", batchSize: 2},
		{name: "site-account-two_example_com.caddy", site: "account", domain: "two.example.com", state: "pending", batchID: "batch-detach-test", batchSize: 2},
	}
	if _, err := routes.transitionMany(context.Background(), transitions); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot, WebServer: "caddy"}, Routes: routes}
	response := httptest.NewRecorder()
	app.siteDeploy(response, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(`{"site":"account","domain":"one.example.com"}`)))
	if response.Code != http.StatusConflict {
		t.Fatalf("single route deployment detached a pending batch member: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, transition := range transitions {
		route, ok := routes.get(transition.name)
		if !ok || route.BatchID != "batch-detach-test" || route.State != "pending" {
			t.Fatalf("single route deployment changed pending batch member: %+v, present=%t", route, ok)
		}
	}
}

func TestSiteDeployBatchRejectsDuplicateAndExistingRoutesBeforeMutation(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "account", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	vhostRoot := filepath.Join(root, "vhosts")
	if err := os.MkdirAll(vhostRoot, 0750); err != nil {
		t.Fatal(err)
	}
	callsPath := filepath.Join(root, "calls")
	helper := filepath.Join(root, "vhostctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho called >> \"$TEST_VHOST_BATCH_CALLS\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_VHOST_BATCH_CALLS", callsPath)
	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot, VHostCtl: helper, WebServer: "caddy"}}
	for _, body := range []string{
		`{"site":"account","domains":["one.example.com","ONE.example.com"]}`,
		`{"site":"account","domains":["one.example.com","two.example.com"],"domain":"other.example.com"}`,
	} {
		response := httptest.NewRecorder()
		app.siteDeploy(response, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(body)))
		if response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid batch %s status = %d, body = %s", body, response.Code, response.Body.String())
		}
	}
	writeTestFile(t, filepath.Join(vhostRoot, "site-account-two_example_com.caddy"), "managed-by-other-state")
	response := httptest.NewRecorder()
	app.siteDeploy(response, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(`{"site":"account","domains":["one.example.com","two.example.com"]}`)))
	if response.Code != http.StatusConflict {
		t.Fatalf("existing route batch status = %d, body = %s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(callsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("helper was called before rejecting existing route: stat error = %v", err)
	}
}

func TestSiteDeployBatchFailureKeepsEveryRoutePendingWithDiagnostics(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "account", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	vhostRoot := filepath.Join(root, "vhosts")
	if err := os.MkdirAll(vhostRoot, 0750); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(root, "vhostctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho 'combined activation failed' >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	routes, err := OpenRouteStore(filepath.Join(root, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot, VHostCtl: helper, WebServer: "apache"}, Routes: routes}
	body := `{"site":"account","domains":["one.example.com","two.example.com"]}`
	previewResponse := httptest.NewRecorder()
	app.siteDeploy(previewResponse, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(body)))
	var preview ChangePreview
	if previewResponse.Code != http.StatusOK || json.Unmarshal(previewResponse.Body.Bytes(), &preview) != nil {
		t.Fatalf("batch preview status = %d, body = %s", previewResponse.Code, previewResponse.Body.String())
	}
	applyResponse := httptest.NewRecorder()
	applyBody := `{"site":"account","domains":["one.example.com","two.example.com"],"preview_token":"` + preview.PreviewToken + `"}`
	app.siteDeploy(applyResponse, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(applyBody)))
	if applyResponse.Code != http.StatusServiceUnavailable || !strings.Contains(applyResponse.Body.String(), "pending reconciliation") {
		t.Fatalf("batch activation failure status = %d, body = %s", applyResponse.Code, applyResponse.Body.String())
	}
	for _, name := range []string{"site-account-one_example_com.conf", "site-account-two_example_com.conf"} {
		route, ok := routes.get(name)
		if !ok || route.State != "pending" || !strings.Contains(route.LastError, "combined activation failed") {
			t.Fatalf("failed batch route %q = %#v, present=%t", name, route, ok)
		}
	}
}

func TestSiteDeployRejectsMissingDocumentRoot(t *testing.T) {
	app := &App{Config: Config{WebRoot: t.TempDir(), VHostCtl: "/not-run"}}
	req := httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(`{"site":"missing","domain":"example.com"}`))
	response := httptest.NewRecorder()
	app.siteDeploy(response, req)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "document root") {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestSiteVHostConfigNameMatchesWebserverRouteConvention(t *testing.T) {
	if got := siteVHostConfigName("caddy", "my-site", "WWW.Example.com"); got != "site-my-site-www_example_com.caddy" {
		t.Fatalf("Caddy route name = %q", got)
	}
	if got := siteVHostConfigName("apache", "my-site", "WWW.Example.com"); got != "site-my-site-www_example_com.conf" {
		t.Fatalf("Apache route name = %q", got)
	}
}

func TestSiteListFiltersUnmanagedFiles(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "site-account-example_com.conf"), "ServerName example.com\n")
	writeTestFile(t, filepath.Join(root, "site-caddy-caddy_example_com.caddy"), "managed")
	writeTestFile(t, filepath.Join(root, "unmanaged.conf"), "unmanaged")
	app := &App{Config: Config{VHostRoot: root}}
	response := httptest.NewRecorder()
	app.siteList(response, httptest.NewRequest(http.MethodGet, "/api/sites", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "site-account-example_com.conf") || !strings.Contains(response.Body.String(), "site-caddy-caddy_example_com.caddy") || strings.Contains(response.Body.String(), "unmanaged.conf") {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestSiteOverviewGroupsManagedResources(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "account", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	vhostRoot := filepath.Join(root, "vhosts")
	writeTestFile(t, filepath.Join(vhostRoot, "site-account-example_com.conf"), "ServerName example.com\n")
	writeTestFile(t, filepath.Join(vhostRoot, "site-account-caddy_example_com.caddy"), "caddy.example.com {\n}\n")
	appRoot := filepath.Join(root, "apps")
	writeTestFile(t, filepath.Join(appRoot, "account.json"), `{"site":"account","domain":"app.example.com","node_version":"v20.1.0","port":3000,"state":"running"}`)
	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot, AppRoot: appRoot}}
	response := httptest.NewRecorder()
	app.siteOverviewList(response, httptest.NewRequest(http.MethodGet, "/api/sites/overview", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"site":"account"`) || !strings.Contains(response.Body.String(), "example.com") || !strings.Contains(response.Body.String(), "caddy.example.com") || !strings.Contains(response.Body.String(), `"wordpress_provisioning":{"available":false,"reasons":[`) {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestSiteOverviewReportsSiteInventoryReadFailure(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(webRoot, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webRoot, "sites"), []byte("not-a-directory"), 0600); err != nil {
		t.Fatal(err)
	}

	app := &App{Config: Config{WebRoot: webRoot}}
	response := httptest.NewRecorder()
	app.siteOverviewList(response, httptest.NewRequest(http.MethodGet, "/api/sites/overview", nil))
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want inventory read failure", response.Code, response.Body.String())
	}
}

func TestSiteOverviewReportsManagedRouteReadFailure(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "account"), 0750); err != nil {
		t.Fatal(err)
	}
	vhostRoot := filepath.Join(root, "vhosts")
	if err := os.WriteFile(vhostRoot, []byte("not-a-directory"), 0600); err != nil {
		t.Fatal(err)
	}

	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot}}
	response := httptest.NewRecorder()
	app.siteOverviewList(response, httptest.NewRequest(http.MethodGet, "/api/sites/overview", nil))
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want route read failure", response.Code, response.Body.String())
	}
}

func TestSiteOverviewResourceIncludesHyphenatedSiteResources(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "my-site", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	vhostRoot := filepath.Join(root, "vhosts")
	proxyRoot := filepath.Join(root, "proxies")
	appRoot := filepath.Join(root, "apps")
	writeTestFile(t, filepath.Join(vhostRoot, "site-my-site-www_example_com.conf"), "ServerName www.example.com\n")
	writeTestFile(t, filepath.Join(proxyRoot, "my-site-api_example_com.conf"), "ServerName api.example.com\n")
	writeTestFile(t, filepath.Join(appRoot, "my-site.json"), `{"site":"my-site","domain":"api.example.com","node_version":"v20.1.0","port":3000,"state":"running"}`)
	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot, ProxyRoot: proxyRoot, AppRoot: appRoot}}
	response := httptest.NewRecorder()
	app.siteOverviewResource(response, httptest.NewRequest(http.MethodGet, "/api/sites/overview/my-site", nil))
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "www.example.com") || !strings.Contains(body, "api_example_com") || !strings.Contains(body, `"applications":[{`) {
		t.Fatalf("status = %d, body = %s", response.Code, body)
	}
}

func TestSiteAccessFilterMatchesCanAccessSite(t *testing.T) {
	db := openTestControlPlane(t)
	store, err := OpenAccountStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", testTOTPSecret, "agency", []string{"alice-one", "alice-two"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateMember("alice", "alice-dev", "a sufficiently long customer password", testTOTPSecret, "developer"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("bob", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"bob-one"}); err != nil {
		t.Fatal(err)
	}
	app := &App{Accounts: store, Auth: Auth{Username: "admin"}}
	as := func(username string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/sites/overview", nil)
		return r.WithContext(context.WithValue(r.Context(), apiTokenUsernameKey{}, username))
	}
	sites := []string{"alice-one", "alice-two", "bob-one", "unassigned"}
	for _, username := range []string{"admin", "alice", "alice-dev", "bob", "nobody"} {
		r := as(username)
		allowed, err := app.siteAccessFilter(r)
		if err != nil {
			t.Fatalf("%s: %v", username, err)
		}
		for _, site := range sites {
			if got, want := allowed(site), app.canAccessSite(r, site); got != want {
				t.Fatalf("%s on %s: filter = %v, canAccessSite = %v", username, site, got, want)
			}
		}
	}

	withoutAccounts := &App{Auth: Auth{Username: "admin"}}
	allowed, err := withoutAccounts.siteAccessFilter(as("alice"))
	if err != nil || allowed("alice-one") {
		t.Fatalf("without an account store a customer must see nothing (err %v)", err)
	}

	// An unreadable assignment table is an error, never an empty inventory.
	if _, err := db.Exec(`ALTER TABLE tenant_sites RENAME TO tenant_sites_unreadable`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.siteAccessFilter(as("alice")); err == nil {
		t.Fatal("an unreadable assignment table must fail the filter")
	}
	recorder := httptest.NewRecorder()
	app.MetadataCache = NewMetadataCache(time.Minute)
	app.Config.WebRoot = t.TempDir()
	app.siteOverviewList(recorder, as("alice"))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("overview with unreadable assignments = %d, want 500", recorder.Code)
	}
}

// A batch that was not published must be audited as one failure, never as a
// completed deployment and never as two conflicting outcomes.
func TestSiteDeployBatchFailureRecordsOneFailedAuditOutcome(t *testing.T) {
	for _, test := range []struct {
		name       string
		breakStore bool
		wantDetail string
	}{
		{name: "helper failure", wantDetail: "combined web-server route activation failed"},
		{name: "pending state not persisted", breakStore: true, wantDetail: "route batch was not published"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			webRoot, vhostRoot := filepath.Join(root, "www"), filepath.Join(root, "vhosts")
			for _, dir := range []string{filepath.Join(webRoot, "sites", "account", "public"), vhostRoot} {
				if err := os.MkdirAll(dir, 0750); err != nil {
					t.Fatal(err)
				}
			}
			helper := filepath.Join(root, "vhostctl")
			if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
				t.Fatal(err)
			}
			auditDB, err := sql.Open("sqlite", "file:"+filepath.Join(root, "audit.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer auditDB.Close()
			outbox, err := newAuditOutboxStore(auditDB)
			if err != nil {
				t.Fatal(err)
			}
			previous := defaultAuditOutbox
			defaultAuditOutbox = outbox
			t.Cleanup(func() { defaultAuditOutbox = previous })
			storeDir := filepath.Join(root, "state")
			if err := os.Mkdir(storeDir, 0750); err != nil {
				t.Fatal(err)
			}
			routes, err := OpenRouteStore(filepath.Join(storeDir, "routes.json"))
			if err != nil {
				t.Fatal(err)
			}
			app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot, VHostCtl: helper, WebServer: "caddy"}, Routes: routes}
			input := siteRoute{Site: "account", Domains: []string{"one.example.com", "two.example.com"}}
			previewResponse := httptest.NewRecorder()
			app.siteDeployBatch(previewResponse, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", nil), input)
			var preview ChangePreview
			if err := json.Unmarshal(previewResponse.Body.Bytes(), &preview); err != nil || preview.PreviewToken == "" {
				t.Fatalf("batch preview status = %d, body = %s", previewResponse.Code, previewResponse.Body.String())
			}
			if test.breakStore {
				// Replace the state directory with a file so the store cannot write.
				if err := os.RemoveAll(storeDir); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(storeDir, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			input.PreviewToken = preview.PreviewToken
			response := httptest.NewRecorder()
			app.siteDeployBatch(response, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", nil), input)
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("failed batch status = %d, body = %s", response.Code, response.Body.String())
			}
			var state, action, detail string
			if err := auditDB.QueryRow(`SELECT state, outcome_action, outcome_detail FROM security_audit_operations`).Scan(&state, &action, &detail); err != nil {
				t.Fatal(err)
			}
			if state != "completed" || action != "site.routes.batch-deployed.failed" || detail != test.wantDetail {
				t.Fatalf("audit outcome = %q %q %q; want one failure with detail %q", state, action, detail, test.wantDetail)
			}
			outbox.failedMu.Lock()
			unrecorded := len(outbox.failedOutcomes)
			outbox.failedMu.Unlock()
			if unrecorded != 0 {
				t.Fatalf("%d outcome writes conflicted with the recorded outcome", unrecorded)
			}
		})
	}
}

func TestSiteDeployBatchRecordsFailureAfterRequestDeadline(t *testing.T) {
	root := t.TempDir()
	webRoot, vhostRoot := filepath.Join(root, "www"), filepath.Join(root, "vhosts")
	for _, dir := range []string{filepath.Join(webRoot, "sites", "account", "public"), vhostRoot} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			t.Fatal(err)
		}
	}
	started := filepath.Join(root, "started")
	helper := filepath.Join(root, "vhostctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n: > '"+started+"'\nexec sleep 30\n"), 0755); err != nil {
		t.Fatal(err)
	}
	routes, err := OpenRouteStore(filepath.Join(root, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{WebRoot: webRoot, VHostRoot: vhostRoot, VHostCtl: helper, WebServer: "caddy"}, Routes: routes}
	previewResponse := httptest.NewRecorder()
	app.siteDeploy(previewResponse, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(`{"site":"account","domains":["one.example.com","two.example.com"]}`)))
	var preview ChangePreview
	if err := json.Unmarshal(previewResponse.Body.Bytes(), &preview); err != nil || preview.PreviewToken == "" {
		t.Fatalf("batch preview = %s: %v", previewResponse.Body.String(), err)
	}
	// End the request while the helper runs, as its deadline would.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	response := httptest.NewRecorder()
	body := `{"site":"account","domains":["one.example.com","two.example.com"],"preview_token":"` + preview.PreviewToken + `"}`
	app.siteDeploy(response, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewBufferString(body)).WithContext(ctx))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("batch status = %d, body = %s", response.Code, response.Body.String())
	}
	for _, name := range []string{"site-account-one_example_com.caddy", "site-account-two_example_com.caddy"} {
		route, ok := routes.get(name)
		if !ok || route.State != "pending" || route.BatchSize != 2 || route.LastError == "" {
			t.Fatalf("route %q after the deadline = %#v, present=%t; want pending with the error", name, route, ok)
		}
	}
}
