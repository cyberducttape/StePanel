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
)

func TestPythonDeployRejectsUnassignedCustomerSite(t *testing.T) {
	dir := t.TempDir()
	webRoot := filepath.Join(dir, "www")
	appRoot := filepath.Join(dir, "apps")
	// The target site's document root does exist, matching a real cross-
	// tenant attempt: the site is real, it just isn't assigned to this
	// customer's account.
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "victim", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	a := &App{Config: Config{WebRoot: webRoot, AppRoot: appRoot}}
	a.Accounts = &AccountStore{accounts: map[string]HostingAccount{
		"customer": {Username: "customer", Plan: "starter", Sites: []string{"owned"}},
	}}
	a.Auth = Auth{Username: "admin"}
	body, err := json.Marshal(PythonApp{Site: "victim", Version: "3.13", EntryPoint: "app:app", Port: 8000, Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/python/deploy", bytes.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), apiTokenUsernameKey{}, "customer"))
	w := httptest.NewRecorder()
	a.pythonDeploy(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant Python deploy = %d, want %d", w.Code, http.StatusForbidden)
	}
	victimManifest, err := pythonManifestPath(appRoot, "victim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(victimManifest); !os.IsNotExist(err) {
		t.Fatalf("rejected deploy should not have written desired state, stat err = %v", err)
	}
}

func TestReconcilePythonAppsRetainsPendingStateWhenHelperFails(t *testing.T) {
	dir := t.TempDir()
	appRoot := filepath.Join(dir, "apps")
	app := PythonApp{Site: "demo", Version: "3.13", EntryPoint: "app:app", Port: 8000, Workers: 2, Root: "/var/www/sites/demo/public", State: "pending"}
	data, err := json.Marshal(app)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := pythonManifestPath(appRoot, app.Site)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(dir, "helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	webRoot := filepath.Join(dir, "www")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "demo", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	service := &App{Config: Config{AppRoot: appRoot, AppCtl: helper, WebRoot: webRoot}}
	_, failed := service.reconcilePythonApps(context.Background())
	if failed[app.Site] == "" {
		t.Fatalf("failed applications = %#v", failed)
	}
	updated, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), `"state": "pending"`) || !strings.Contains(string(updated), "exit status") {
		t.Fatalf("pending Python manifest = %q", updated)
	}
}

func TestReconcilePythonAppsReportsCorruptManifest(t *testing.T) {
	appRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(appRoot, pythonManifestDir), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appRoot, pythonManifestDir, "broken.json"), []byte("not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	service := &App{Config: Config{AppRoot: appRoot}}
	_, failed := service.reconcilePythonApps(context.Background())
	if failed["broken"] == "" {
		t.Fatalf("failed applications = %#v, want corrupt manifest failure", failed)
	}
}

func TestReconcilePythonAppsRejectsOversizedManifest(t *testing.T) {
	appRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(appRoot, pythonManifestDir), 0750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(appRoot, pythonManifestDir, "large.json")
	file, err := os.Create(path)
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
	_, failed := (&App{Config: Config{AppRoot: appRoot}}).reconcilePythonApps(context.Background())
	if failed["large"] == "" {
		t.Fatalf("oversized Python manifest was not reported: %#v", failed)
	}
}

// TestReconcilePythonAppsRevalidatesBeforeApplying: a pending manifest is
// recovered only if it is still valid now, not merely when it was written.
func TestReconcilePythonAppsRevalidatesBeforeApplying(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, cfg Config)
		want    string
	}{
		{"port now claimed by another application", func(t *testing.T, cfg Config) {
			writeTestAppManifest(t, cfg, "other", ".json", 8000)
		}, "port 8000"},
		{"site no longer exists", func(t *testing.T, cfg Config) {
			if err := os.RemoveAll(filepath.Join(cfg.WebRoot, "sites", "demo")); err != nil {
				t.Fatal(err)
			}
		}, "document root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := Config{AppRoot: filepath.Join(dir, "apps"), WebRoot: filepath.Join(dir, "www")}
			if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites", "demo", "public"), 0750); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(dir, "helper-ran")
			cfg.AppCtl = filepath.Join(dir, "helper")
			if err := os.WriteFile(cfg.AppCtl, []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := savePythonApp(cfg.AppRoot, PythonApp{Site: "demo", Version: "3.13", EntryPoint: "app:app", Port: 8000, Workers: 1, Root: filepath.Join(cfg.WebRoot, "sites", "demo", "public"), State: "pending"}); err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, cfg)
			reconciled, failed := (&App{Config: cfg}).reconcilePythonApps(context.Background())
			if len(reconciled) != 0 || !strings.Contains(failed["demo"], tc.want) {
				t.Fatalf("reconciled %v, failed %#v; want demo refused for %q", reconciled, failed, tc.want)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the helper ran for a refused recovery: %v", err)
			}
			path, err := pythonManifestPath(cfg.AppRoot, "demo")
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), `"state": "pending"`) {
				t.Fatalf("refused manifest = %s (%v), want it still pending", data, err)
			}
		})
	}
}
