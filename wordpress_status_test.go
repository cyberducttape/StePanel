package stepanel

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestWordPressStatusDistinguishesInspectionFailureFromMissingInstall(t *testing.T) {
	webRoot := filepath.Join(t.TempDir(), "web")
	app := &App{Config: Config{WebRoot: webRoot}, Auth: Auth{Username: "admin", DevelopmentAdmin: true}}
	request := func() map[string]any {
		t.Helper()
		response := httptest.NewRecorder()
		app.wordpressStatus(response, httptest.NewRequest("GET", "/api/wordpress/status/demo", nil))
		if response.Code != 200 {
			t.Fatalf("status endpoint returned %d: %s", response.Code, response.Body.String())
		}
		var result map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	unavailable := request()
	if unavailable["state"] != "unavailable" || unavailable["installed"] != nil {
		t.Fatalf("missing site root was reported as absence: %#v", unavailable)
	}

	publicRoot := filepath.Join(webRoot, "sites", "demo", "public")
	if err := os.MkdirAll(publicRoot, 0700); err != nil {
		t.Fatal(err)
	}
	notInstalled := request()
	if notInstalled["state"] != "not_installed" || notInstalled["installed"] != false {
		t.Fatalf("confirmed missing wp-config.php has wrong state: %#v", notInstalled)
	}
}

func TestWordPressStatusReturnsCanonicalHomeURLFromWPCLI(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "web")
	publicRoot := filepath.Join(webRoot, "sites", "demo", "public")
	if err := os.MkdirAll(publicRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publicRoot, "wp-config.php"), []byte("<?php // test fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	wpcli := filepath.Join(root, "wp")
	if err := os.WriteFile(wpcli, []byte("#!/bin/sh\ncase \"$*\" in *home) printf '%s\\n' 'https://canonical.example.test' ;; *siteurl) printf '%s\\n' 'https://canonical.example.test/wordpress' ;; esac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{WebRoot: webRoot, WPCLI: wpcli}, Auth: Auth{Username: "admin", DevelopmentAdmin: true}}
	response := httptest.NewRecorder()
	app.wordpressStatus(response, httptest.NewRequest("GET", "/api/wordpress/status/demo", nil))
	if response.Code != 200 {
		t.Fatalf("status endpoint returned %d: %s", response.Code, response.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["state"] != "installed" || result["canonical_url"] != "https://canonical.example.test" || result["site_url"] != "https://canonical.example.test/wordpress" {
		t.Fatalf("canonical WordPress URL was not returned: %#v", result)
	}
}

func TestParseWordPressOptionURLRejectsTraversalAndNormalizesInstallationPath(t *testing.T) {
	parsed, ok := parseWordPressOptionURL("https://canonical.example.test/wordpress/")
	if !ok || parsed.Hostname() != "canonical.example.test" || parsed.Path != "/wordpress/" {
		t.Fatalf("parsed siteurl = %#v, valid=%v", parsed, ok)
	}
	for _, raw := range []string{
		"https://canonical.example.test/../other",
		"https://canonical.example.test/%2e%2e/other",
		"https://canonical.example.test/wordpress/?redirect=evil",
		"https://user@canonical.example.test/wordpress",
	} {
		if parsed, ok := parseWordPressOptionURL(raw); ok {
			t.Errorf("unsafe WordPress URL accepted: %q -> %s", raw, parsed)
		}
	}
}
