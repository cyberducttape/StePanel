package stepanel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestValidateSSHLabel(t *testing.T) {
	valid := []string{"laptop", "ci-key_1", "deploy.key"}
	for _, label := range valid {
		if !validateSSHLabel(label) {
			t.Errorf("validateSSHLabel(%q) = false, want true", label)
		}
	}
	invalid := []string{"", "has space", "has/slash", strings.Repeat("a", 65)}
	for _, label := range invalid {
		if validateSSHLabel(label) {
			t.Errorf("validateSSHLabel(%q) = true, want false", label)
		}
	}
}

func TestParseSSHKeyRejectsOptionsAndDSA(t *testing.T) {
	ed25519Key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILGGHud+PeTCPf04AEzm7tsgAAzjEG+0BzCWyJxwtSZ4 test@example.com"
	key, err := parseSSHKey(ed25519Key)
	if err != nil {
		t.Fatalf("parseSSHKey rejected a valid ed25519 key: %v", err)
	}
	if key.PublicKey != ed25519Key || key.Fingerprint == "" {
		t.Fatalf("unexpected parsed key: %#v", key)
	}

	dsaKey := "ssh-dss AAAAB3NzaC1kc3MAAACBALvN4JWa41CSq8IUgIeWpA8B6yDTDMKCFxYrbilroYV8ljvLWu5XOG8gIZORoEW9wmYr9y0aBP/s7pOxuUDQf0THa4TS1iywM1r/VoFCiZmu19qb/Th+LGEodyQ1flJaiozDbYTEbEpwEChNnGXTWUfPidQb8fzif3D9udC9ojTdAAAAFQD3bx9Z9bgESlImFBQmaA+hFqNWHQAAAIBqVmrF2sONtDYAv0E0oEFusZ7aYU+eFCvKBj1KyXs+mvAOaAKxYp9lfehvc+Yjb+GtSwXweleHE7u16W6wjrgLo02X8/uzOE8cL3bue/8keuwA9KXqceBYWOukuf1VsW6oO/zPSU65b2HrUEW7McVF2X6dXIFuY0wRqml96WENxAAAAIANAD46eejr9oexk/+HpkU7e1jJs4zR5its9NbxX3d4Ij3EYK8zqScSwCTk91U0uuersotZ3Z7MJ5/RQkJ8q+w3YkzF1lN6kQ/q/+USPO/V9OZqrgiA5ZXpQte7xkubliXz6zz8v4KU8li/VSw+50dT4msFPFeCwioy70nRaYGmyg== test@example.com"
	if _, err := parseSSHKey(dsaKey); err == nil {
		t.Fatal("parseSSHKey accepted a DSA key")
	}

	withOptions := `command="/bin/echo hi" ` + ed25519Key
	if _, err := parseSSHKey(withOptions); err == nil {
		t.Fatal("parseSSHKey accepted a key carrying its own options")
	}

	if _, err := parseSSHKey("not a key"); err == nil {
		t.Fatal("parseSSHKey accepted garbage input")
	}

	// One entry is one key: a smuggled second key would be authorized but
	// never listed or fingerprinted.
	second := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl hidden"
	for _, raw := range []string{ed25519Key + "\n" + second, ed25519Key + "\n" + `command="/bin/sh" ` + second} {
		if _, err := parseSSHKey(raw); err == nil {
			t.Fatalf("parseSSHKey accepted more than one line: %q", raw)
		}
	}
	// The stored form is canonical: a leading comment line, surrounding
	// whitespace and extra spacing in the submission do not reach
	// authorized_keys.
	if key, err := parseSSHKey("# laptop\n" + ed25519Key); err != nil || key.PublicKey != ed25519Key {
		t.Fatalf("key after a comment line = %q (%v), want %q", key.PublicKey, err, ed25519Key)
	}
	key, err = parseSSHKey("  ssh-ed25519   AAAAC3NzaC1lZDI1NTE5AAAAILGGHud+PeTCPf04AEzm7tsgAAzjEG+0BzCWyJxwtSZ4   test@example.com  \n")
	if err != nil || key.PublicKey != ed25519Key {
		t.Fatalf("canonical key = %q (%v), want %q", key.PublicKey, err, ed25519Key)
	}
}

func TestOpenSiteAccessStoreNormalizesLegacyEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.json")
	if err := os.WriteFile(path, []byte(`{"demo":{"site":"","sftp_enabled":true,"keys":[]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSiteAccessStore(path)
	if err != nil {
		t.Fatal(err)
	}
	access := store.values["demo"]
	if access.Site != "demo" || access.State != "applied" {
		t.Fatalf("normalized access = %#v", access)
	}
}

func TestApplySiteAccessSendsOnlyValidatedPolicyAndKeysToHelper(t *testing.T) {
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "input")
	helper := filepath.Join(dir, "helper")
	script := "#!/bin/sh\nprintf '%s %s %s\\n' \"$2\" \"$3\" \"$4\" > \"" + inputPath + "\"\ncat >> \"" + inputPath + "\"\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{SiteCtl: helper}}
	access := SiteAccess{Site: "demo", SFTPEnabled: true, ShellEnabled: false, Keys: []SSHKey{{PublicKey: "ssh-ed25519 AAAA"}}}
	if err := app.applySiteAccess(context.Background(), access); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "demo 1 0") || !strings.Contains(string(data), "ssh-ed25519 AAAA") {
		t.Fatalf("helper input = %q", data)
	}
}

// Reconciliation must not reinstall a key the customer revoked after the
// pending snapshot was taken: it re-reads the access state under the site lock.
func TestReconcileSiteAccessDoesNotReapplyAccessChangedWhileWaiting(t *testing.T) {
	dir := t.TempDir()
	invoked := filepath.Join(dir, "invoked")
	helper := filepath.Join(dir, "helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat > \""+invoked+"\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSiteAccessStore(filepath.Join(dir, "access.json"))
	if err != nil {
		t.Fatal(err)
	}
	store.values["demo"] = SiteAccess{Site: "demo", SFTPEnabled: true, Keys: []SSHKey{{PublicKey: "ssh-ed25519 AAAA revoked"}}, State: "pending"}
	app := &App{Config: Config{SiteCtl: helper}, Access: store}

	release := app.siteOperations.Acquire("demo")
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.reconcileSiteAccess(context.Background())
	}()
	// Let reconciliation take its snapshot and block on the site lock, then
	// revoke the key the way the handler does, under the lock.
	time.Sleep(50 * time.Millisecond)
	store.mu.Lock()
	store.values["demo"] = SiteAccess{Site: "demo", SFTPEnabled: true, Keys: []SSHKey{}, State: "applied"}
	store.mu.Unlock()
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation did not finish")
	}
	if _, err := os.Stat(invoked); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reconciliation reapplied a stale access snapshot (helper invoked: %v)", err)
	}
	if got := store.values["demo"]; len(got.Keys) != 0 || got.State != "applied" {
		t.Fatalf("access after reconciliation = %#v", got)
	}
}

// A request that waited for a revocation must not save the key list it saw
// before waiting: that would authorize the revoked key again.
func TestSiteAccessChangeKeepsKeyRevokedWhileWaiting(t *testing.T) {
	added := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl new"
	for name, request := range map[string]*http.Request{
		"add key":       httptest.NewRequest(http.MethodPost, "/api/sites/access/demo", strings.NewReader(`{"label":"new","public_key":"`+added+`"}`)),
		"change policy": httptest.NewRequest(http.MethodPatch, "/api/sites/access/demo", strings.NewReader(`{"shell_enabled":true}`)),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			helper := filepath.Join(dir, "helper")
			installed := filepath.Join(dir, "installed")
			if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat > \""+installed+"\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			store, err := OpenSiteAccessStore(filepath.Join(dir, "access.json"))
			if err != nil {
				t.Fatal(err)
			}
			store.values["demo"] = SiteAccess{Site: "demo", SFTPEnabled: true, Keys: []SSHKey{{Label: "old", PublicKey: "ssh-ed25519 AAAA revoked", Fingerprint: "old"}}, State: "applied"}
			app := &App{Config: Config{SiteCtl: helper, WebRoot: siteWebRoot(t, "demo"), AuditLog: filepath.Join(dir, "audit.jsonl")}, Access: store}

			release := app.siteOperations.Acquire("demo")
			response := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				app.siteAccess(response, request)
			}()
			time.Sleep(50 * time.Millisecond)
			store.mu.Lock()
			store.values["demo"] = SiteAccess{Site: "demo", SFTPEnabled: true, Keys: []SSHKey{}, State: "applied"}
			store.mu.Unlock()
			release()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("request did not finish")
			}
			if response.Code >= 300 {
				t.Fatalf("status %d: %s", response.Code, response.Body)
			}
			for _, key := range store.values["demo"].Keys {
				if key.Label == "old" {
					t.Fatal("the revoked key was stored again")
				}
			}
			data, err := os.ReadFile(installed)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "revoked") {
				t.Fatalf("the revoked key was installed again: %q", data)
			}
		})
	}
}

func TestParseSSHKeyRejectsCertificates(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &ssh.Certificate{Key: key, CertType: ssh.UserCert, ValidPrincipals: []string{"demo"}, ValidBefore: ssh.CertTimeInfinity}
	if err := certificate.SignCert(rand.Reader, signer); err != nil {
		t.Fatal(err)
	}
	if _, err := parseSSHKey(string(ssh.MarshalAuthorizedKey(key))); err != nil {
		t.Fatalf("plain key was refused: %v", err)
	}
	if _, err := parseSSHKey(string(ssh.MarshalAuthorizedKey(certificate))); err == nil {
		t.Fatal("an SSH certificate was accepted although the host refuses it")
	}
}
