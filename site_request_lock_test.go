package stepanel

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// siteRequestApp has customer "alice" owning the existing site "shop".
func siteRequestApp(t *testing.T) *App {
	t.Helper()
	root := t.TempDir()
	helper := filepath.Join(root, "helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat >/dev/null\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "www", "sites", "shop", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	access, err := OpenSiteAccessStore(filepath.Join(root, "access.json"))
	if err != nil {
		t.Fatal(err)
	}
	workers, err := OpenWorkerStore(filepath.Join(root, "workers.json"))
	if err != nil {
		t.Fatal(err)
	}
	environments, err := OpenEnvironmentStore(filepath.Join(root, "environment.json"), "environment-secret-at-least-32-bytes-long")
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := OpenAccountStore(filepath.Join(root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	seedInterruptionAccount(t, accounts, "alice", "starter", []string{"shop"})
	return &App{
		Auth:         Auth{Username: "admin", Secret: "site-request-secret-at-least-32-bytes"},
		Accounts:     accounts,
		Access:       access,
		Workers:      workers,
		Environments: environments,
		Config:       Config{SiteCtl: helper, AppCtl: helper, WebRoot: filepath.Join(root, "www"), AuditLog: filepath.Join(root, "audit.jsonl")},
	}
}

type siteRequestCase struct {
	method, path, body string
	handler            func(*App) http.HandlerFunc
	stored             func(*App, string) bool
}

func siteRequestCases(site string) map[string]siteRequestCase {
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl planted"
	return map[string]siteRequestCase{
		"ssh key": {http.MethodPost, "/api/sites/access/" + site, `{"label":"planted","public_key":"` + key + `"}`,
			func(a *App) http.HandlerFunc { return a.siteAccess },
			func(a *App, site string) bool { _, ok := a.Access.values[site]; return ok }},
		"worker": {http.MethodPut, "/api/workers/" + site + "/queue", `{"type":"node","processes":1,"memory_mb":128}`,
			func(a *App) http.HandlerFunc { return a.workers },
			func(a *App, site string) bool { _, ok := a.Workers.values[site+"/queue"]; return ok }},
		"environment": {http.MethodPut, "/api/sites/environment/" + site, `{"NODE_OPTIONS":{"value":"--require=/tmp/x"}}`,
			func(a *App) http.HandlerFunc { return a.siteEnvironment },
			func(a *App, site string) bool { _, ok := a.Environments.values[site]; return ok }},
	}
}

func (c siteRequestCase) send(app *App, user string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, user))
	response := httptest.NewRecorder()
	c.handler(app)(response, request)
	return response
}

// A change that waited while its site was deleted must store nothing: the
// state would outlive the site and reach whoever uses its name next.
func TestSiteChangeStoresNothingForSiteDeletedWhileWaiting(t *testing.T) {
	for name, c := range siteRequestCases("shop") {
		t.Run(name, func(t *testing.T) {
			app := siteRequestApp(t)
			if response := c.send(app, "alice"); response.Code >= 300 || !c.stored(app, "shop") {
				t.Fatalf("change to a live site: status %d: %s", response.Code, response.Body)
			}
			app = siteRequestApp(t)
			release := app.siteOperations.Acquire("shop")
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- c.send(app, "alice") }()
			time.Sleep(50 * time.Millisecond)
			if _, err := app.Accounts.Update("alice", "starter", []string{}); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(app.Config.WebRoot, "sites", "shop")); err != nil {
				t.Fatal(err)
			}
			release()
			select {
			case response := <-done:
				if response.Code != http.StatusNotFound {
					t.Errorf("status %d, want 404: %s", response.Code, response.Body)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("request did not finish")
			}
			if c.stored(app, "shop") {
				t.Fatal("the change was stored for a deleted site")
			}
		})
	}
}

// An administrator may reach any site name, but not store state for a site
// that does not exist: it could never be applied.
func TestAdministratorChangeStoresNothingForMissingSite(t *testing.T) {
	for name, c := range siteRequestCases("typo") {
		t.Run(name, func(t *testing.T) {
			app := siteRequestApp(t)
			if response := c.send(app, "admin"); response.Code != http.StatusNotFound || c.stored(app, "typo") {
				t.Fatalf("status %d stored=%v: %s", response.Code, c.stored(app, "typo"), response.Body)
			}
		})
	}
}

func TestRequestSiteLockIsReleasedOnRefusal(t *testing.T) {
	app := siteRequestApp(t)
	request := httptest.NewRequest(http.MethodPut, "/", nil)
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
	if _, _, err := app.acquireRequestSiteLock(request.Context(), request, "typo", "vhost:typo"); !errors.Is(err, errSiteUnavailable) {
		t.Fatalf("error = %v, want errSiteUnavailable", err)
	}
	if held := app.siteOperations.Len(); held != 0 {
		t.Fatalf("%d locks are still held after a refusal", held)
	}
}

// siteWebRoot returns a web root holding the named sites.
func siteWebRoot(t *testing.T, sites ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, site := range sites {
		if err := os.MkdirAll(filepath.Join(root, "sites", site, "public"), 0750); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
