package stepanel

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCaddyCacheEnabledAtUsesDisabledMarker(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "stepanel-cache-disabled")
	if !caddyCacheEnabledAt(marker) {
		t.Fatal("cache should be enabled when the opt-out marker is absent")
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if caddyCacheEnabledAt(marker) {
		t.Fatal("cache should be disabled when the opt-out marker exists")
	}
}

func TestCaddyCacheEnabledRequiresCaddy(t *testing.T) {
	app := &App{Config: Config{WebServer: "apache"}}
	if app.caddyCacheEnabled() {
		t.Fatal("Caddy cache should not be reported for Apache")
	}
}
