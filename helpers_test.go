package stepanel

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestHelperCommandDirect(t *testing.T) {
	command := helperCommandContext(context.Background(), Config{}, "/helper", "one", "two")
	if want := []string{"/helper", "one", "two"}; !reflect.DeepEqual(command.Args, want) {
		t.Fatalf("command args = %q, want %q", command.Args, want)
	}
}

func TestRunBoundedCommandHonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	_, err := runBoundedCommand(ctx, exec.CommandContext(ctx, "sh", "-c", "sleep 1"))
	if err == nil {
		t.Fatal("expected cancelled helper command to fail")
	}
}

func TestHelperCommandUsesNonInteractiveSudo(t *testing.T) {
	config := Config{Sudo: "/usr/bin/sudo"}
	command := helperCommandContext(context.Background(), config, "/helper", "argument")
	if want := []string{"/usr/bin/sudo", "--non-interactive", "/helper", "argument"}; !reflect.DeepEqual(command.Args, want) {
		t.Fatalf("command args = %q, want %q", command.Args, want)
	}
}

func TestProductionHelperDispatchRequiresTypedBrokerOperation(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "unrouted-helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 91\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Production: true}

	if err := runHelperCommand(context.Background(), cfg, helper, "mutate"); err == nil || !strings.Contains(err.Error(), "typed root-broker") {
		t.Fatalf("runHelperCommand error = %v, want fail-closed typed-operation error", err)
	}
	if err := runHelperCommandWithTimeout(context.Background(), cfg, time.Second, helper, "mutate"); err == nil || !strings.Contains(err.Error(), "typed root-broker") {
		t.Fatalf("runHelperCommandWithTimeout error = %v, want fail-closed typed-operation error", err)
	}
	output, err, handled := runAllowlistedHelperOutput(context.Background(), cfg, nil, helper, "mutate")
	if !handled || err == nil || !strings.Contains(err.Error(), "typed root-broker") || len(output) != 0 {
		t.Fatalf("runAllowlistedHelperOutput = (%q, %v, %t), want fail-closed typed-operation error", output, err, handled)
	}
}

func TestOpenRegularNoFollowRejectsReplacedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "site-file")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	expected, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	if err := os.WriteFile(replacement, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	file, _, err := openRegularNoFollow(path, expected)
	if file != nil {
		_ = file.Close()
	}
	if err == nil {
		t.Fatal("replaced file was accepted")
	}
}

func TestSafePathRejectsTraversalAndSymlinkParents(t *testing.T) {
	root := t.TempDir()
	if _, err := safePath(root, "..", "outside"); err == nil {
		t.Fatal("path traversal was accepted")
	}
	if err := os.Mkdir(filepath.Join(root, "real"), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "real"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := safePath(root, "link", "file"); err == nil {
		t.Fatal("symlinked parent was accepted")
	}
}

func TestSafePathRejectsFinalSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(target, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "file")); err != nil {
		t.Fatal(err)
	}
	if _, err := safePath(root, "file"); err == nil {
		t.Fatal("final symlink was accepted")
	}
}

func TestExistingManagedSiteRootsUseTrustedDirectoryEntries(t *testing.T) {
	webRoot := t.TempDir()
	sitesRoot := filepath.Join(webRoot, "sites")
	if err := os.MkdirAll(filepath.Join(sitesRoot, "demo", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	root, err := existingManagedSiteRoot(webRoot, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if root != filepath.Join(sitesRoot, "demo") {
		t.Fatalf("managed root = %q", root)
	}
	if _, err := existingManagedSitePublicRoot(webRoot, "missing"); !os.IsNotExist(err) {
		t.Fatalf("missing site error = %v, want not-exist", err)
	}
	if err := os.Symlink(filepath.Join(webRoot, "outside"), filepath.Join(sitesRoot, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := existingManagedSiteRoot(webRoot, "linked"); err == nil {
		t.Fatal("symlinked site root was accepted")
	}
}

func TestManagedSiteFileExistsRejectsSymlink(t *testing.T) {
	webRoot := t.TempDir()
	public := filepath.Join(webRoot, "sites", "demo", "public")
	if err := os.MkdirAll(public, 0750); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "wp-config.php")
	if err := os.WriteFile(target, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(public, "wp-config.php")); err != nil {
		t.Fatal(err)
	}
	installed, err := managedSiteFileExists(Config{WebRoot: webRoot}, "demo", "", "wp-config.php")
	if err != nil {
		t.Fatal(err)
	}
	if installed {
		t.Fatal("symlinked managed site file was accepted")
	}
}

func TestExistingRegularEntryRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside.conf")
	if err := os.WriteFile(target, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "proxy.conf")); err != nil {
		t.Fatal(err)
	}
	if _, err := existingRegularEntry(root, "proxy.conf"); err == nil {
		t.Fatal("symlinked proxy entry was accepted")
	}
}

// The single-scan resolver used by the site overview list must accept and
// reject exactly what the per-site resolver does.
func TestExistingManagedSiteRootsMatchesPerSiteResolution(t *testing.T) {
	webRoot := t.TempDir()
	sites := filepath.Join(webRoot, "sites")
	for _, dir := range []string{"alpha", "beta"} {
		if err := os.MkdirAll(filepath.Join(sites, dir, "public"), 0750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sites, "file-entry"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sites, "alpha"), filepath.Join(sites, "linked")); err != nil {
		t.Fatal(err)
	}
	roots, problems, err := existingManagedSiteRoots(webRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range []string{"alpha", "beta", "file-entry", "linked", "missing"} {
		want, wantErr := existingManagedSiteRoot(webRoot, site)
		got, gotErr := roots[site], problems[site]
		if got != want || (wantErr == nil) != (gotErr == nil && got != "") {
			t.Errorf("%s: single scan = %q, %v; per site = %q, %v", site, got, gotErr, want, wantErr)
		}
	}
}
