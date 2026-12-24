package stepanel

import (
	"bytes"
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
