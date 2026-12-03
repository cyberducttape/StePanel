package stepanel

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCaddyCacheStatusAtReflectsInstallerMarker(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "stepanel-cache-disabled")
	if got := caddyCacheStatusAt("caddy", marker); got != caddyCacheEnabled {
		t.Fatalf("cache status without opt-out marker = %q, want enabled", got)
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := caddyCacheStatusAt("caddy", marker); got != caddyCacheDisabled {
		t.Fatalf("cache status with opt-out marker = %q, want disabled", got)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(marker, 0700); err != nil {
		t.Fatal(err)
	}
	if got := caddyCacheStatusAt("caddy", marker); got != caddyCacheDisabled {
		t.Fatalf("cache status with directory marker = %q, want disabled", got)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	targetDir := filepath.Join(root, "existing-marker-target")
	if err := os.Mkdir(targetDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetDir, marker); err != nil {
		t.Fatal(err)
	}
	if got := caddyCacheStatusAt("caddy", marker); got != caddyCacheDisabled {
		t.Fatalf("cache status with symlink to existing directory = %q, want disabled", got)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(root, "dangling-marker-target")
	if err := os.Symlink(dangling, marker); err != nil {
		t.Fatal(err)
	}
	if got := caddyCacheStatusAt("caddy", marker); got != caddyCacheEnabled {
		t.Fatalf("cache status with dangling marker = %q, want enabled", got)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if got := caddyCacheStatusAt("caddy", filepath.Join(root, "missing", "marker")); got != caddyCacheUnknown {
		t.Fatalf("cache status without Caddy config directory = %q, want unknown", got)
	}
	if got := caddyCacheStatusAt("apache", marker); got != caddyCacheNoServer {
		t.Fatalf("cache status for Apache = %q, want unavailable", got)
	}
}
