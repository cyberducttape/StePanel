package rootbroker

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunnerArtifactCleanupAcceptsOnlySite(t *testing.T) {
	v := NewValidator("/var/www")
	for _, tc := range []struct {
		req   RunnerRequest
		valid bool
	}{
		{RunnerRequest{Action: "artifact-cleanup", Site: "demo"}, true},
		{RunnerRequest{Action: "artifact-cleanup", Site: "../demo"}, false},
		{RunnerRequest{Action: "artifact-cleanup", Site: "demo", Root: "/tmp"}, false},
		{RunnerRequest{Action: "artifact-cleanup", Site: "demo", SiteUser: "root"}, false},
		{RunnerRequest{Action: "artifact-cleanup", Site: "demo", Script: "anything"}, false},
	} {
		if err := v.validateRunnerRequest(&tc.req); (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc.req, err)
		}
	}
}

func TestValidateProxyCacheClearRequiresCaddy(t *testing.T) {
	v := NewValidator("/var/www")
	for _, tc := range []struct {
		webServer string
		valid     bool
	}{
		{webServer: "caddy", valid: true},
		{webServer: "apache", valid: false},
	} {
		req := ProxyRequest{Action: "cache-clear", WebServer: tc.webServer}
		if err := v.validateProxyRequest(&req); (err == nil) != tc.valid {
			t.Errorf("cache clear with web server %q: %v", tc.webServer, err)
		}
	}
}

func TestValidateProxySiteCacheClear(t *testing.T) {
	v := NewValidator("/var/www")
	tests := []struct {
		name string
		req  ProxyRequest
		ok   bool
	}{
		{"valid domains", ProxyRequest{Action: "cache-clear-site", Site: "demo", Domains: []string{"example.com", "www.example.com"}, WebServer: "caddy"}, true},
		{"wrong server", ProxyRequest{Action: "cache-clear-site", Site: "demo", Domains: []string{"example.com"}, WebServer: "apache"}, false},
		{"missing site", ProxyRequest{Action: "cache-clear-site", Domains: []string{"example.com"}, WebServer: "caddy"}, false},
		{"missing domains", ProxyRequest{Action: "cache-clear-site", Site: "demo", WebServer: "caddy"}, false},
		{"invalid domain", ProxyRequest{Action: "cache-clear-site", Site: "demo", Domains: []string{"example.com/.*"}, WebServer: "caddy"}, false},
		{"duplicate domains", ProxyRequest{Action: "cache-clear-site", Site: "demo", Domains: []string{"example.com", "example.com"}, WebServer: "caddy"}, false},
		{"too many domains", ProxyRequest{Action: "cache-clear-site", Site: "demo", Domains: make([]string, 51), WebServer: "caddy"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := v.validateProxyRequest(&tc.req)
			if (err == nil) != tc.ok {
				t.Fatalf("validateProxyRequest() error = %v, want valid=%v", err, tc.ok)
			}
		})
	}
}

func TestValidateSiteName(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		site    string
		wantErr bool
	}{
		{"valid lowercase", "mysite", false},
		{"valid with dash", "my-site", false},
		{"valid with underscore", "my_site", false},
		{"valid mixed", "site-name_123", false},
		{"empty", "", true},
		{"too long", "a" + string(make([]byte, 32)), true},
		{"uppercase not allowed", "MySite", true},
		{"special chars not allowed", "site@home", true},
		{"space not allowed", "my site", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateSiteName(tt.site)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateSiteName(%q) error = %v, wantErr %v", tt.site, err, tt.wantErr)
			}
		})
	}
}

func TestValidateDomain(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		domain  string
		wantErr bool
	}{
		{"valid domain", "example.com", false},
		{"valid subdomain", "www.example.com", false},
		{"valid long domain", "very.long.subdomain.example.org", false},
		{"empty", "", true},
		{"no dot", "localhost", true},
		{"leading dash", "-example.com", true},
		{"trailing dash", "example.com-", true},
		{"too long", "a." + string(make([]byte, 300)), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateDomain(tt.domain)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateDomain(%q) error = %v, wantErr %v", tt.domain, err, tt.wantErr)
			}
		})
	}
}

func TestValidatePort(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		port    int
		wantErr bool
	}{
		{"valid low port", 1024, false},
		{"valid high port", 65535, false},
		{"valid mid port", 8080, false},
		{"too low", 1023, true},
		{"negative", -1, true},
		{"too high", 65536, true},
		{"zero", 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidatePort(tt.port)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidatePort(%d) error = %v, wantErr %v", tt.port, err, tt.wantErr)
			}
		})
	}
}

func TestValidateSSHKey(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		key     string
		wantErr bool
	}{
		{"valid ed25519", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG1wI", false},
		{"valid ecdsa256", "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAI", false},
		{"valid ecdsa384", "ecdsa-sha2-nistp384 AAAAE2VjZHNhLXNoYTItbmlzdHAzODQAAAAI", false},
		{"valid rsa", "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAB", false},
		{"with comment", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG1wI user@host", false},
		{"empty", "", true},
		{"too long", "ssh-ed25519 " + string(make([]byte, 9000)), true},
		{"cr character", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG1wI\r", true},
		{"invalid format", "not-a-key", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateSSHKey(tt.key)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateSSHKey(%q) error = %v, wantErr %v", tt.key, err, tt.wantErr)
			}
		})
	}
}

func TestValidateBcryptHash(t *testing.T) {
	v := NewValidator("/var/www")

	// Valid bcrypt hash (exactly 60 chars, starts with $2a$, $2b$, or $2y$)
	validHash := "$2b$12$8qkqvzKeDXmNyWd8KKAkCeVHVWKrq47aT8DwqMKtgTUzWv0Em5eSm"

	tests := []struct {
		name    string
		hash    string
		wantErr bool
	}{
		{"valid $2a$", "$2a$12$8qkqvzKeDXmNyWd8KKAkCeVHVWKrq47aT8DwqMKtgTUzWv0Em5eSm", false},
		{"valid $2b$", validHash, false},
		{"empty", "", true},
		{"too short", "$2b$12$short", true},
		{"too long", validHash + "extra", true},
		{"wrong prefix", "$1$12$8qkqvzKeDXmNyWd8KKAkCeVHVWKrq47aT8DwqMKtgTUzWv0Em5eSm", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateBcryptHash(tt.hash)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateBcryptHash(%q) error = %v, wantErr %v", tt.hash, err, tt.wantErr)
			}
		})
	}
}

func TestValidateUsername(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		user    string
		wantErr bool
	}{
		{"valid", "user123", false},
		{"with dash", "user-name", false},
		{"with underscore", "user_name", false},
		{"empty", "", true},
		{"too long", "a" + string(make([]byte, 32)), true},
		{"uppercase", "UserName", true},
		{"special chars", "user@host", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateUsername(tt.user)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateUsername(%q) error = %v, wantErr %v", tt.user, err, tt.wantErr)
			}
		})
	}
}

func TestValidateDatabaseName(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		db      string
		wantErr bool
	}{
		{"valid", "mydb", false},
		{"with underscore", "my_db", false},
		{"with numbers", "db123", false},
		{"empty", "", true},
		{"too long", "a" + string(make([]byte, 64)), true},
		{"with dash", "my-db", true},
		{"uppercase", "MyDB", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateDatabaseName(tt.db)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateDatabaseName(%q) error = %v, wantErr %v", tt.db, err, tt.wantErr)
			}
		})
	}
}

func TestValidateGitRepository(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		repo    string
		wantErr bool
	}{
		{"valid ssh", "git@github.com:user/repo.git", false},
		{"valid https", "https://github.com/user/repo.git", false},
		{"valid ssh with path", "ssh://git@github.com/user/repo.git", false},
		{"empty", "", true},
		{"no protocol", "github.com:user/repo", true},
		{"with traversal", "git@github.com:../../../etc/passwd", true},
		{"with newline", "git@github.com:user/repo\n", true},
		{"too long", "https://" + string(make([]byte, 2100)), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateGitRepository(tt.repo)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateGitRepository(%q) error = %v, wantErr %v", tt.repo, err, tt.wantErr)
			}
		})
	}
}

func TestValidateGitRef(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		ref     string
		wantErr bool
	}{
		{"valid branch", "main", false},
		{"valid tag", "v1.0.0", false},
		{"valid commit", "abc123def456", false},
		{"with slash", "release/1.0", false},
		{"empty", "", true},
		{"too long", "a" + string(make([]byte, 256)), true},
		{"invalid chars", "ref@test", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateGitRef(tt.ref)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateGitRef(%q) error = %v, wantErr %v", tt.ref, err, tt.wantErr)
			}
		})
	}
}

func TestValidateGitDestination(t *testing.T) {
	v := NewValidator("/var/www")
	for _, destination := range []string{"sites/demo", "sites/demo/releases/current"} {
		if err := v.ValidateGitDestination(destination); err != nil {
			t.Errorf("valid destination %q rejected: %v", destination, err)
		}
	}
	for _, destination := range []string{"", "/etc", "/var/www/../etc", "../etc", "sites/../etc"} {
		if err := v.ValidateGitDestination(destination); err == nil {
			t.Errorf("unsafe destination %q accepted", destination)
		}
	}
}

func TestValidatePHPVersion(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		version string
		wantErr bool
	}{
		{"valid 7.4", "7.4", false},
		{"valid 8.0", "8.0", false},
		{"valid 8.2.1", "8.2.1", false},
		{"empty", "", true},
		{"invalid prefix", "9.0", false}, // 9.x is valid
		{"no minor", "8", true},
		{"too many parts", "8.2.1.1", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidatePHPVersion(tt.version)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidatePHPVersion(%q) error = %v, wantErr %v", tt.version, err, tt.wantErr)
			}
		})
	}
}

func TestValidateNodeVersion(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		version string
		wantErr bool
	}{
		{"valid", "14.0.0", false},
		{"with v prefix", "v16.13.2", false},
		{"valid", "18.0.0", false},
		{"empty", "", true},
		{"no patch", "16.13", true},
		{"letters", "16.x.0", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateNodeVersion(tt.version)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateNodeVersion(%q) error = %v, wantErr %v", tt.version, err, tt.wantErr)
			}
		})
	}
}

func TestValidateWebServer(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		ws      string
		wantErr bool
	}{
		{"caddy", "caddy", false},
		{"apache", "apache", false},
		{"nginx", "nginx", false},
		{"ols", "ols", false},
		{"unknown", "lighttpd", true},
		{"empty", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateWebServer(tt.ws)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateWebServer(%q) error = %v, wantErr %v", tt.ws, err, tt.wantErr)
			}
		})
	}
}

func TestValidateEncoding(t *testing.T) {
	v := NewValidator("/var/www")

	tests := []struct {
		name    string
		enc     string
		wantErr bool
	}{
		{"utf8mb4", "utf8mb4", false},
		{"utf8", "utf8", false},
		{"UTF8", "UTF8", false},
		{"latin1", "latin1", false},
		{"ascii", "ascii", true},
		{"empty", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.ValidateEncoding(tt.enc)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateEncoding(%q) error = %v, wantErr %v", tt.enc, err, tt.wantErr)
			}
		})
	}
}

func TestGenericHelperRequestIsNoLongerAccepted(t *testing.T) {
	v := NewValidator("/var/www")
	if err := v.ValidateRequest(&Request{RequestType: "helper"}); err == nil {
		t.Fatal("generic helper request type remains accepted")
	}
	if err := v.ValidateRequest(&Request{RequestType: "git", Git: &GitRequest{Action: "generate", Site: "demo"}}); err != nil {
		t.Fatalf("typed Git deploy-key generation rejected: %v", err)
	}
	if err := v.ValidateRequest(&Request{RequestType: "git", Git: &GitRequest{Action: "generate", Site: "../outside"}}); err == nil {
		t.Fatal("typed Git deploy-key generation accepted an invalid site name")
	}
}

func TestValidateTypedTaskKillRequest(t *testing.T) {
	v := NewValidator("/var/www")
	valid := &Request{RequestType: "task", Task: &TaskRequest{Action: "kill", Site: "demo", Name: "nightly"}}
	if err := v.ValidateRequest(valid); err != nil {
		t.Fatalf("valid typed task request rejected: %v", err)
	}
	for _, req := range []*Request{
		{RequestType: "task", Task: &TaskRequest{Action: "kill", Site: "../demo", Name: "nightly"}},
		{RequestType: "task", Task: &TaskRequest{Action: "kill", Site: "demo", Name: "../nightly"}},
		{RequestType: "task", Task: &TaskRequest{Action: "kill", Site: "demo", Name: strings.Repeat("a", 33)}},
	} {
		if err := v.ValidateRequest(req); err == nil {
			t.Errorf("invalid typed task request accepted: %#v", req.Task)
		}
	}
}

func TestValidateScopedTaskReconciliationAndPendingInventory(t *testing.T) {
	v := NewValidator("/var/www")
	if err := v.ValidateRequest(&Request{RequestType: "task", Task: &TaskRequest{Action: "pending-list"}}); err != nil {
		t.Fatalf("read-only task inventory rejected: %v", err)
	}
	if err := v.ValidateRequest(&Request{RequestType: "task", Task: &TaskRequest{Action: "reconcile-pending", Site: "demo", Name: "nightly"}}); err != nil {
		t.Fatalf("scoped task reconciliation rejected: %v", err)
	}
	for _, task := range []*TaskRequest{{Action: "reconcile-pending"}, {Action: "reconcile-pending", Site: "demo"}, {Action: "reconcile-pending", Name: "nightly"}} {
		if err := v.ValidateRequest(&Request{RequestType: "task", Task: task}); err == nil {
			t.Errorf("invalid task reconciliation scope accepted: %#v", task)
		}
	}
}

func TestValidateTypedTaskApplyRequest(t *testing.T) {
	v := NewValidator("/var/www")
	valid := &Request{RequestType: "task", Task: &TaskRequest{Action: "apply", Site: "demo", Name: "nightly", Runtime: "shell", Command: "echo ok", OnCalendar: "daily", TimeoutSec: 300, MinIntervalSeconds: 60, MissedRunPolicy: "run_once", CPUPercent: 100, MemoryMB: 1024, TasksMax: 256, NotifyWebhook: "https://example.com/hook"}}
	if err := v.ValidateRequest(valid); err != nil {
		t.Fatalf("valid typed task apply rejected: %v", err)
	}
	invalid := *valid
	badTask := *valid.Task
	invalid.Task = &badTask
	for _, mutate := range []func(*TaskRequest){
		func(r *TaskRequest) { r.Runtime = "ruby" },
		func(r *TaskRequest) { r.Command = "echo\nunsafe" },
		func(r *TaskRequest) { r.TimeoutSec = 0 },
		func(r *TaskRequest) { r.MinIntervalSeconds = 1 },
		func(r *TaskRequest) { r.NotifyWebhook = "http://example.com/hook" },
		func(r *TaskRequest) { r.NotifyWebhook = "https://127.0.0.1/hook" },
		func(r *TaskRequest) { r.NotifyWebhook = "https://169.254.169.254/latest/meta-data/" },
		func(r *TaskRequest) { r.NotifyWebhook = "https://[fd00::1]/hook" },
	} {
		candidate := *valid.Task
		mutate(&candidate)
		invalid.Task = &candidate
		if err := v.ValidateRequest(&invalid); err == nil {
			t.Errorf("invalid typed task apply accepted: %+v", candidate)
		}
	}
}

func TestValidateTypedAppRequest(t *testing.T) {
	v := NewValidator("/var/www")
	for _, req := range []*AppRequest{
		{Action: "ports-check"},
		{Action: "apply", Site: "demo", Version: "18.0.0", Port: 3000, Root: "/var/www/sites/demo/public"},
		{Action: "apply", Site: "demo", Version: "v18.0.0", Port: 3000, Root: "/var/www/sites/demo/public/"},
		{Action: "delete", Site: "demo"},
		{Action: "start", Site: "demo"},
		{Action: "stop", Site: "demo"},
		{Action: "restart", Site: "demo"},
	} {
		if err := v.ValidateRequest(&Request{RequestType: "app", App: req}); err != nil {
			t.Errorf("valid typed app request %+v rejected: %v", req, err)
		}
	}
	for _, req := range []*AppRequest{
		{Action: "ports-check", Site: "demo"},
		{Action: "ports-check", Port: 3000},
		{Action: "shell", Site: "demo"},
		{Action: "start", Site: "../demo"},
		{Action: "apply", Site: "demo", Version: "18", Port: 3000, Root: "/var/www/sites/demo/public"},
		{Action: "apply", Site: "demo", Version: "18.0.0", Port: 80, Root: "/var/www/sites/demo/public"},
		{Action: "apply", Site: "demo", Version: "18.0.0", Port: 3000},
		{Action: "apply", Site: "demo", Version: "18.0.0", Port: 3000, Root: "/var/www/sites/other/public"},
		{Action: "apply", Site: "demo", Version: "18.0.0", Port: 3000, Root: "/var/www/sites/demo/public/../../other/public"},
	} {
		if err := v.ValidateRequest(&Request{RequestType: "app", App: req}); err == nil {
			t.Errorf("invalid typed app request accepted: %+v", req)
		}
	}
}

// The previous typed validator only required a dot and no leading or trailing
// hyphen; each of these passed it.
func TestValidateDomainRejectsMalformedNames(t *testing.T) {
	v := NewValidator("/var/www")
	for _, domain := range []string{"a..b.com", "exa_mple.com", "evil.com\nServerAlias x", "x.com;id", "a b.com", "-.com.", "example.com/../etc", "1.2.3.4", "bücher.example"} {
		if err := v.ValidateDomain(domain); err == nil {
			t.Errorf("ValidateDomain(%q) accepted a malformed name", domain)
		}
	}
	if err := v.ValidateDomain("www.example.com"); err != nil {
		t.Fatalf("valid domain rejected: %v", err)
	}
}

// TestBrokerRejectsUnauthorizedFilesystemMutation covers the path checks
// every privileged filesystem operation relies on: a path must stay inside
// its approved root, and no component may be a symlink that the kernel would
// follow out of that root.
func TestBrokerRejectsUnauthorizedFilesystemMutation(t *testing.T) {
	webRoot := t.TempDir()
	outside := t.TempDir()
	v := NewValidator(webRoot)
	site := filepath.Join(webRoot, "sites", "demo")
	if err := os.MkdirAll(filepath.Join(site, "public"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(site, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/etc/passwd", "../outside", "sites/../../outside", "sites/demo/escape/file", "sites/demo/escape"} {
		if err := v.ValidateFilePath(webRoot, path); err == nil {
			t.Errorf("ValidateFilePath accepted %q", path)
		}
	}
	if err := v.ValidateFilePath(webRoot, "sites/demo/public/index.php"); err != nil {
		t.Errorf("ValidateFilePath rejected an ordinary site path: %v", err)
	}

	dump := filepath.Join(site, "dump.sql")
	if err := os.WriteFile(dump, []byte("SELECT 1;"), 0600); err != nil {
		t.Fatal(err)
	}
	outsideDump := filepath.Join(outside, "dump.sql")
	if err := os.WriteFile(outsideDump, []byte("SELECT 1;"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDump, filepath.Join(site, "link.sql")); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"relative":         "sites/demo/dump.sql",
		"outside roots":    outsideDump,
		"traversal":        filepath.Join(webRoot, "..", filepath.Base(outside), "dump.sql"),
		"symlinked parent": filepath.Join(site, "escape", "dump.sql"),
		"final symlink":    filepath.Join(site, "link.sql"),
		"directory":        filepath.Join(site, "public"),
		"missing":          filepath.Join(site, "absent.sql"),
		"system file":      "/etc/shadow",
	} {
		if err := v.validateDumpPath(path); err == nil {
			t.Errorf("validateDumpPath accepted %s path %q", name, path)
		}
	}
	if err := v.validateDumpPath(dump); err != nil {
		t.Errorf("validateDumpPath rejected a regular staged dump: %v", err)
	}
}

func TestValidateSiteResourcesAcceptsPanelPHPWorkerRange(t *testing.T) {
	v := NewValidator(t.TempDir())
	for _, workers := range []int{1, 300, 512} {
		if err := v.validateSiteRequest(&SiteRequest{Action: "resources", Site: "example", PHPWorkers: workers}); err != nil {
			t.Errorf("php_workers=%d rejected: %v", workers, err)
		}
	}
	if err := v.validateSiteRequest(&SiteRequest{Action: "resources", Site: "example", PHPWorkers: 513}); err == nil {
		t.Error("php_workers=513 accepted")
	}
}

// Public HTTPS repositories are cloned by the same unprivileged helper as
// private ones; the broker admits only a strict HTTPS form on an allowed host.
func TestGitCloneAcceptsOnlyStrictPublicHTTPSOnAllowedHosts(t *testing.T) {
	v := NewValidator("/var/www")
	base := func(repository string) *GitRequest {
		return &GitRequest{Action: "clone", Site: "shop", Repository: repository, Ref: "main", Destination: "/var/www/sites/.stepanel-manager-staging/.stepanel-release-shop-1", MaxFileBytes: 4096, ProjectID: 1000000001, AllowedHosts: []string{"github.com"}}
	}
	for _, repository := range []string{
		"https://evil.example/acme/shop.git",
		"https://user:pass@github.com/acme/shop.git",
		"https://github.com:8443/acme/shop.git",
		"https://github.com/acme/../shop.git",
		"https://github.com/acme/shop.git?x=1",
		"http://github.com/acme/shop.git",
		"https://github.com/acme/shop",
	} {
		if err := v.validateGitRequest(base(repository)); err == nil || strings.Contains(err.Error(), "destination") {
			t.Errorf("public clone of %q = %v, want a repository refusal", repository, err)
		}
	}
	for _, repository := range []string{"https://github.com/acme/shop.git", "https://GitHub.com/acme/shop.git", "git@github.com:acme/shop.git"} {
		if err := v.validateGitRequest(base(repository)); err != nil {
			t.Errorf("clone of %q refused: %v", repository, err)
		}
	}
}

func TestValidateDBLoginSuspensionRequiresOnlyDatabaseAndSite(t *testing.T) {
	v := NewValidator(t.TempDir())
	for _, action := range []string{"suspend-logins", "resume-logins"} {
		if err := v.validateDBRequest(&DBRequest{Action: action, Database: "shop_db", Site: "shop"}); err != nil {
			t.Fatalf("%s: valid request rejected: %v", action, err)
		}
		for name, req := range map[string]*DBRequest{
			"missing site":   {Action: action, Database: "shop_db"},
			"bad database":   {Action: action, Database: "shop-db;", Site: "shop"},
			"caller account": {Action: action, Database: "shop_db", Site: "shop", Username: "intruder"},
		} {
			if err := v.validateDBRequest(req); err == nil {
				t.Fatalf("%s: %s accepted", action, name)
			}
		}
	}
}

func TestSiteResourcesCarryThePHPIsolationMode(t *testing.T) {
	v := NewValidator(t.TempDir())
	for _, mode := range []string{"", "shared", "dedicated"} {
		if err := v.validateSiteRequest(&SiteRequest{Action: "resources", Site: "example", PHPWorkers: 4, PHPIsolation: mode}); err != nil {
			t.Errorf("php_isolation=%q rejected: %v", mode, err)
		}
	}
	if err := v.validateSiteRequest(&SiteRequest{Action: "resources", Site: "example", PHPWorkers: 4, PHPIsolation: "root"}); err == nil {
		t.Error("an unknown php_isolation mode was accepted")
	}
	for _, mode := range []string{"", "dedicated"} {
		host := &fakeHost{}
		broker, err := newBroker(t.TempDir(), t.TempDir(), log.New(io.Discard, "", 0), host)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := broker.Execute(context.Background(), &Request{RequestType: "site", Site: &SiteRequest{Action: "resources", Site: "demo", PHPWorkers: 4, PHPIsolation: mode}}); err != nil {
			t.Fatal(err)
		}
		if len(host.helper) != 1 {
			t.Fatalf("helper calls = %v", host.helper)
		}
		got := strings.Join(host.helper[0], " ")
		want := "resources demo"
		if !strings.HasPrefix(got, want) || (mode == "" && strings.HasSuffix(got, "dedicated")) || (mode != "" && !strings.HasSuffix(got, " 4 "+mode)) {
			t.Fatalf("mode %q: helper called with %q", mode, got)
		}
	}
}

func TestEnvironmentRequestRefusesReservedNames(t *testing.T) {
	v := NewValidator(t.TempDir())
	ok := &EnvironmentRequest{Action: "apply", Site: "demo", Content: "APP_KEY=\"x\"\nDATABASE_URL=\"y\"\n"}
	if err := v.validateEnvironmentRequest(ok); err != nil {
		t.Fatalf("ordinary environment refused: %v", err)
	}
	for _, content := range []string{"LD_PRELOAD=\"/tmp/x.so\"\n", "GLIBC_TUNABLES=\"x\"\n", "APP=\"1\"\nSTEPANEL_X=\"2\"\n", "not a line\n", "A=\"1\"\r\n"} {
		if err := v.validateEnvironmentRequest(&EnvironmentRequest{Action: "apply", Site: "demo", Content: content}); err == nil {
			t.Errorf("environment content %q was accepted", content)
		}
	}
}
