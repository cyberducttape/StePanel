package stepanel

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/cyberducttape/StePanel/internal/secretbox"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/operations"
)

func TestGitStageCleanupContextRetainsFenceAfterCancellation(t *testing.T) {
	token := operations.FencingToken{ResourceKey: "site:alpha", OwnerID: "owner", Generation: 7}
	parent, cancelParent := context.WithCancel(operations.WithFencingTokens(context.Background(), token))
	cancelParent()

	cleanup, cancelCleanup := gitStageCleanupContext(parent)
	defer cancelCleanup()
	if err := cleanup.Err(); err != nil {
		t.Fatalf("cleanup context inherited request cancellation: %v", err)
	}
	got := operations.FencingTokens(cleanup)
	if len(got) != 1 || got[0] != token {
		t.Fatalf("cleanup fencing tokens = %#v, want %#v", got, []operations.FencingToken{token})
	}
}

func TestGitCloneStageLimitCoversAggregateCloneFootprint(t *testing.T) {
	limit, err := gitCloneStageLimit(2 << 30)
	if err != nil || limit != 6<<30 {
		t.Fatalf("gitCloneStageLimit = %d, %v; want %d", limit, err, 6<<30)
	}
	for _, invalid := range []int64{0, gitCloneMaxStageBytes/int64(gitCloneStageMultiplier) + 1} {
		if _, err := gitCloneStageLimit(invalid); err == nil {
			t.Errorf("gitCloneStageLimit(%d) unexpectedly succeeded", invalid)
		}
	}
}

func TestGitCloneFileSizeLimitIsEnforcedByKernel(t *testing.T) {
	prlimit, err := exec.LookPath("prlimit")
	if err != nil {
		t.Skip("prlimit is unavailable")
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX shell is unavailable")
	}

	path := filepath.Join(t.TempDir(), "limited-file")
	cmd := exec.Command(prlimit, "--fsize=4096", "--", shell, "-c", `head -c 8192 /dev/zero > "$1"`, "sh", path)
	if output, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("write larger than RLIMIT_FSIZE unexpectedly succeeded; output=%q", output)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat limited file: %v", err)
	}
	if info.Size() > 4096 {
		t.Fatalf("kernel file-size limit was not enforced: got %d bytes, want at most 4096", info.Size())
	}
	if info.Size() == 8192 {
		t.Fatalf("oversized write completed despite RLIMIT_FSIZE: %d bytes", info.Size())
	}
}

func TestParseCgroupMemoryRemaining(t *testing.T) {
	tests := []struct {
		name        string
		limit       string
		current     string
		v2          bool
		want        uint64
		wantLimited bool
		wantErr     bool
	}{
		{name: "v2 finite", limit: "1073741824", current: "268435456", v2: true, want: 805306368, wantLimited: true},
		{name: "v2 unlimited", limit: "max", current: "268435456", v2: true},
		{name: "v1 unlimited sentinel", limit: "9223372036854771712", current: "268435456", wantLimited: false},
		{name: "usage over limit", limit: "1024", current: "2048", v2: true, wantErr: true},
		{name: "invalid value", limit: "unlimited", current: "1", v2: true, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, limited, err := parseCgroupMemoryRemaining(test.limit, test.current, test.v2)
			if (err != nil) != test.wantErr || got != test.want || limited != test.wantLimited {
				t.Fatalf("parseCgroupMemoryRemaining() = (%d, %v, %v), want (%d, %v, err=%v)", got, limited, err, test.want, test.wantLimited, test.wantErr)
			}
		})
	}
}

func TestReadCgroupMemoryAncestorsUsesTightestParentLimit(t *testing.T) {
	base := t.TempDir()
	writeCgroup := func(dir, limit, usage string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte(limit), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "memory.current"), []byte(usage), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeCgroup(base, "4096", "1024")
	writeCgroup(filepath.Join(base, "slice"), "1024", "900")
	writeCgroup(filepath.Join(base, "slice", "service"), "2048", "1024")
	got, limited, err := readCgroupMemoryAncestors(base, "/slice/service", "memory.max", "memory.current", true)
	if err != nil || !limited || got != 124 {
		t.Fatalf("remaining = %d, limited=%v, err=%v; want 124, true, nil", got, limited, err)
	}
	if _, _, err := readCgroupMemoryAncestors(base, "/../../outside", "memory.max", "memory.current", true); err == nil {
		t.Fatal("path escaping cgroup mount was accepted")
	}
}

func TestWebhookSignatureBindsReplayMetadata(t *testing.T) {
	body := []byte(`{"ref":"refs/heads/main"}`)
	secret := "webhook-secret"
	timestamp := "2026-09-30T12:00:00Z"
	deliveryID := "delivery-123"
	digest := hmac.New(sha256.New, []byte(secret))
	_, _ = digest.Write(webhookSignatureMessage(timestamp, deliveryID, body))
	signature := "sha256=" + hex.EncodeToString(digest.Sum(nil))

	if !verifyWebhookSignature(body, timestamp, deliveryID, signature, secret) {
		t.Fatal("valid canonical webhook signature was rejected")
	}
	if verifyWebhookSignature(body, timestamp, "delivery-456", signature, secret) {
		t.Fatal("signature remained valid after changing delivery ID")
	}
	if verifyWebhookSignature(body, "2026-09-30T12:01:00Z", deliveryID, signature, secret) {
		t.Fatal("signature remained valid after changing timestamp")
	}
}

func TestWebhookDeliveryIDFormat(t *testing.T) {
	valid := []string{"delivery-123", "a", "proxy:2026.09.30"}
	for _, value := range valid {
		if !webhookDeliveryIDPattern.MatchString(value) {
			t.Errorf("valid delivery ID rejected: %q", value)
		}
	}
	invalid := []string{"", " delivery", "delivery/123", strings.Repeat("a", 129)}
	for _, value := range invalid {
		if webhookDeliveryIDPattern.MatchString(value) {
			t.Errorf("invalid delivery ID accepted: %q", value)
		}
	}
}

func TestDurableWebhookReplayProtectionIsAtomicAndPersistent(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first := NewDurableWebhookReplayCache(db, 5*time.Minute)
	ts := time.Now().UTC()
	accepted, err := first.Accept("site-a", "delivery-1", ts)
	if err != nil || !accepted {
		t.Fatalf("first delivery accepted = %v, error = %v", accepted, err)
	}
	if accepted, err := first.Accept("site-a", "delivery-1", ts); err != nil || accepted {
		t.Fatalf("duplicate delivery accepted = %v, error = %v", accepted, err)
	}
	if accepted, err := first.Accept("site-b", "delivery-1", ts); err != nil || !accepted {
		t.Fatalf("same ID for another site accepted = %v, error = %v", accepted, err)
	}
	second := NewDurableWebhookReplayCache(db, 5*time.Minute)
	if accepted, err := second.Accept("site-a", "delivery-1", ts); err != nil || accepted {
		t.Fatalf("delivery survived restart = %v, error = %v", accepted, err)
	}
	if accepted, err := second.Accept("site-a", "future", ts.Add(6*time.Minute)); err == nil || accepted {
		t.Fatalf("future delivery accepted = %v, error = %v", accepted, err)
	}
}

func TestWebhookConfigStorePersistsPerSiteAuthorization(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewWebhookConfigStore(db)
	if err := store.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWebhookConfig("site-a", "a-secret-with-at-least-32-characters", []string{"https://github.com/example/site-a.git"}, []string{"refs/heads/main"}); err != nil {
		t.Fatal(err)
	}
	config, err := store.GetWebhookConfig("site-a")
	if err != nil {
		t.Fatal(err)
	}
	if config == nil || config.WebhookSecret != "a-secret-with-at-least-32-characters" || len(config.Repositories) != 1 || len(config.AllowedRefs) != 1 {
		t.Fatalf("stored webhook config = %#v", config)
	}
	if err := store.DisableWebhookConfig("site-a"); err != nil {
		t.Fatal(err)
	}
	config, err = store.GetWebhookConfig("site-a")
	if err != nil {
		t.Fatal(err)
	}
	if config != nil {
		t.Fatalf("disabled webhook remained active: %#v", config)
	}
}

func TestWebhookConfigSchemaInitializationSerializesConcurrentOpeners(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control-plane.db")
	firstDB, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer firstDB.Close()
	secondDB, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer secondDB.Close()

	start := make(chan struct{})
	errs := make(chan error, 2)
	for _, db := range []*sql.DB{firstDB, secondDB} {
		go func(db *sql.DB) {
			<-start
			errs <- NewWebhookConfigStore(db).InitializeSchema()
		}(db)
	}
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent webhook schema initialization: %v", err)
		}
	}

	for _, column := range []string{"secret_generation", "secret_sealed", "secret_fingerprint"} {
		var count int
		if err := firstDB.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('webhook_configs') WHERE name = ?`, column).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("webhook_configs column %q count = %d, want 1", column, count)
		}
	}
	var caseSensitive int
	if err := firstDB.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('webhook_allowed_repos') WHERE name = 'case_sensitive'`).Scan(&caseSensitive); err != nil {
		t.Fatal(err)
	}
	if caseSensitive != 1 {
		t.Fatalf("webhook_allowed_repos.case_sensitive count = %d, want 1", caseSensitive)
	}
}

func TestWebhookConfigEndpointGeneratesPerSiteSecret(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewWebhookConfigStore(db)
	if err := store.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEPANEL_SESSION_SECRET", strings.Repeat("s", 32))
	webRoot := t.TempDir()
	app := &App{
		Auth:     Auth{Username: "admin"},
		Config:   Config{AuditLog: filepath.Join(t.TempDir(), "audit.jsonl"), GitAllowedHosts: "github.com", WebRoot: webRoot},
		Webhooks: store,
	}
	// Deploy authority is issued only for a site that exists.
	missing := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks/site-a", strings.NewReader(`{"repositories":["https://github.com/example/site-a.git"],"allowed_refs":["refs/heads/main"]}`))
	missing = missing.WithContext(context.WithValue(missing.Context(), apiTokenUsernameKey{}, "admin"))
	missingResponse := httptest.NewRecorder()
	app.webhookConfig(missingResponse, missing)
	if missingResponse.Code != http.StatusNotFound {
		t.Fatalf("webhook for an unallocated site = %d %s", missingResponse.Code, missingResponse.Body.String())
	}
	if config, err := store.GetWebhookConfig("site-a"); err != nil || config != nil {
		t.Fatalf("unallocated site received webhook %+v, %v", config, err)
	}
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "site-a"), 0o750); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/admin/webhooks/site-a", strings.NewReader(`{"repositories":["https://github.com/example/site-a.git"],"allowed_refs":["refs/heads/main"]}`))
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
	response := httptest.NewRecorder()
	app.webhookConfig(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("webhook config status = %d, body = %s", response.Code, response.Body.String())
	}
	config, err := store.GetWebhookConfig("site-a")
	if err != nil || config == nil || len(config.WebhookSecret) < 32 {
		t.Fatalf("generated webhook config = %#v, error = %v", config, err)
	}
}

func TestGitAllowedHostsRejectsUnsafeValues(t *testing.T) {
	for _, value := range []string{"", "localhost", "127.0.0.1", "github.com:443", "github.com/evil"} {
		if err := validateGitAllowedHosts(value); err == nil {
			t.Fatalf("allowed unsafe Git host list %q", value)
		}
	}
	if err := validateGitAllowedHosts("github.com,git.example.net"); err != nil {
		t.Fatalf("rejected valid Git hosts: %v", err)
	}
	if !gitHostAllowed("github.com,git.example.net", "GIT.EXAMPLE.NET") || gitHostAllowed("github.com", "evil.github.com") {
		t.Fatal("Git host allowlist did not use exact case-insensitive matching")
	}
}

func TestGitCommandEnvDoesNotInheritDeploymentControls(t *testing.T) {
	t.Setenv("PATH", "/test/bin")
	t.Setenv("GIT_DIR", "/attacker/repository")
	t.Setenv("GIT_SSH_COMMAND", "ssh -o ProxyCommand=evil")
	t.Setenv("HTTPS_PROXY", "http://attacker.invalid:8080")

	env := gitCommandEnv()
	values := make(map[string]string, len(env))
	for _, item := range env {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			t.Fatalf("malformed environment entry %q", item)
		}
		values[key] = value
	}
	if values["PATH"] != "/test/bin" || values["LANG"] != "C" {
		t.Fatalf("stable Git environment = %#v", values)
	}
	for _, key := range []string{"GIT_DIR", "GIT_SSH_COMMAND", "HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "SSH_AUTH_SOCK"} {
		if _, ok := values[key]; ok {
			t.Fatalf("inherited deployment control %s in Git environment: %#v", key, values)
		}
	}
	if values["GIT_TERMINAL_PROMPT"] != "0" || values["GIT_ASKPASS"] != "/bin/false" || values["GIT_CONFIG_NOSYSTEM"] != "1" {
		t.Fatalf("Git interaction controls are not explicit: %#v", values)
	}
}

func TestIdentifyGitCommitIgnoresInheritedGitDirectory(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	repository := t.TempDir()
	for _, args := range [][]string{{"init", "--quiet", repository}, {"-C", repository, "config", "user.name", "StePanel test"}, {"-C", repository, "config", "user.email", "test@example.invalid"}} {
		if output, err := exec.Command(gitPath, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(repository, "README.md"), []byte("commit identity test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repository, "add", "README.md"}, {"-C", repository, "commit", "--quiet", "-m", "test"}} {
		if output, err := exec.Command(gitPath, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	other := t.TempDir()
	t.Setenv("GIT_DIR", filepath.Join(other, "not-a-repository"))
	contaminated := exec.Command(gitPath, "-C", repository, "rev-parse", "HEAD")
	if output, err := contaminated.CombinedOutput(); err == nil {
		t.Fatalf("unsanitized git command unexpectedly ignored inherited GIT_DIR, output=%s", output)
	}
	got, err := identifyGitCommit(context.Background(), gitPath, repository)
	if err != nil {
		t.Fatalf("identifyGitCommit failed with hostile inherited GIT_DIR: %v", err)
	}
	if !gitCommitPattern.MatchString(got) {
		t.Fatalf("identifyGitCommit returned invalid commit %q", got)
	}
}

func TestGitCommitInspectionAllowsOnlyExactCheckoutOwnership(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	repository := t.TempDir()
	for _, args := range [][]string{{"init", "--quiet", repository}, {"-C", repository, "config", "user.name", "StePanel test"}, {"-C", repository, "config", "user.email", "test@example.invalid"}, {"-C", repository, "commit", "--quiet", "--allow-empty", "-m", "test"}} {
		if output, err := exec.Command(gitPath, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}

	// Git exposes this test-only switch to simulate a checkout owned by a
	// different user without requiring root or changing filesystem ownership.
	testEnv := append(gitCommandEnv(), "GIT_TEST_ASSUME_DIFFERENT_OWNER=1")
	baseline := exec.Command(gitPath, "-C", repository, "rev-parse", "HEAD")
	baseline.Env = testEnv
	if output, err := baseline.CombinedOutput(); err == nil || !strings.Contains(string(output), "dubious ownership") {
		t.Fatalf("ownership simulation did not trigger Git's safe-directory check: err=%v output=%s", err, output)
	}

	args, err := gitCommitInspectionArgs(repository)
	if err != nil {
		t.Fatal(err)
	}
	inspection := exec.Command(gitPath, args...)
	inspection.Env = testEnv
	output, err := inspection.CombinedOutput()
	if err != nil {
		t.Fatalf("exact-checkout safe.directory did not permit inspection: %v: %s", err, output)
	}
	if !gitCommitPattern.MatchString(strings.TrimSpace(string(output))) {
		t.Fatalf("inspection returned invalid commit identifier %q", strings.TrimSpace(string(output)))
	}
}

func TestGitRollbackAtomicallySwapsPreviousRelease(t *testing.T) {
	webRoot := filepath.Join(t.TempDir(), "www")
	siteRoot := filepath.Join(webRoot, "sites", "example")
	publicRoot := filepath.Join(siteRoot, "public")
	previousRoot := filepath.Join(siteRoot, ".stepanel-previous-old")
	if err := os.MkdirAll(publicRoot, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(previousRoot, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publicRoot, "version"), []byte("current"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(previousRoot, "version"), []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{WebRoot: webRoot, MaxEntries: 100}}
	preview, err := app.buildGitRollbackPreview(context.Background(), "example", true)
	if err != nil {
		t.Fatalf("build rollback preview: %v", err)
	}
	if preview.CurrentRelease != "public" || preview.TargetRelease != ".stepanel-previous-old" || preview.CurrentFiles != 1 || preview.TargetFiles != 1 || preview.CurrentBytes != int64(len("current")) || preview.TargetBytes != int64(len("previous")) {
		t.Fatalf("unexpected rollback preview: %+v", preview)
	}
	if preview.ChangePlan.Proposed == nil || len(preview.ChangePlan.ValidationCommands) == 0 || len(preview.ChangePlan.InterruptionPoints) == 0 || len(preview.ChangePlan.DesiredStateProof) == 0 {
		t.Fatalf("rollback review plan is incomplete: %+v", preview.ChangePlan)
	}
	// No digest was recorded, so the release is activated only on the
	// operator's explicit override.
	if code, body := postRollback(t, app, preview, false); code != http.StatusConflict {
		t.Fatalf("rollback of an unrecorded release without override: %d %s", code, body)
	}
	body, _ := json.Marshal(gitRollbackRequest{Site: "example", Confirm: "ROLLBACK example", PreviewToken: preview.PreviewToken, AcceptUnverified: true})
	request := httptest.NewRequest(http.MethodPost, "/api/sites/git-rollback", bytes.NewReader(body))
	response := httptest.NewRecorder()
	app.gitRollback(response, request)
	data, err := os.ReadFile(filepath.Join(publicRoot, "version"))
	if response.Code != http.StatusOK || err != nil || string(data) != "previous" {
		t.Fatalf("status = %d, active = %q, error = %v, body = %s", response.Code, data, err, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"outcome":"activated"`) {
		t.Fatalf("rollback response does not report the committed outcome: %s", response.Body.String())
	}
	entries, err := os.ReadDir(siteRoot)
	if err != nil {
		t.Fatal(err)
	}
	foundCurrent := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".stepanel-previous-") {
			body, readErr := os.ReadFile(filepath.Join(siteRoot, entry.Name(), "version"))
			foundCurrent = foundCurrent || readErr == nil && string(body) == "current"
		}
	}
	if !foundCurrent {
		t.Fatal("rollback did not preserve the replaced active release")
	}
}

func TestGitRollbackRejectsStalePreview(t *testing.T) {
	webRoot := filepath.Join(t.TempDir(), "www")
	siteRoot := filepath.Join(webRoot, "sites", "example")
	publicRoot := filepath.Join(siteRoot, "public")
	previousRoot := filepath.Join(siteRoot, ".stepanel-previous-old")
	for _, root := range []string{publicRoot, previousRoot} {
		if err := os.MkdirAll(root, 0750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(publicRoot, "version"), []byte("current"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(previousRoot, "version"), []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{WebRoot: webRoot, MaxEntries: 100}}
	preview, err := app.buildGitRollbackPreview(context.Background(), "example", true)
	if err != nil {
		t.Fatal(err)
	}
	version := filepath.Join(previousRoot, "version")
	if err := os.WriteFile(version, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	requestBody, _ := json.Marshal(gitRollbackRequest{Site: "example", Confirm: "ROLLBACK example", PreviewToken: preview.PreviewToken})
	request := httptest.NewRequest(http.MethodPost, "/api/sites/git-rollback", bytes.NewReader(requestBody))
	response := httptest.NewRecorder()
	app.gitRollback(response, request)
	active, readErr := os.ReadFile(filepath.Join(publicRoot, "version"))
	if response.Code != http.StatusConflict || readErr != nil || string(active) != "current" {
		t.Fatalf("stale preview result status=%d active=%q readErr=%v body=%s", response.Code, active, readErr, response.Body.String())
	}
}

func TestGitRollbackPreviewToleratesLiveWritesToActiveRelease(t *testing.T) {
	webRoot := filepath.Join(t.TempDir(), "www")
	siteRoot := filepath.Join(webRoot, "sites", "example")
	publicRoot := filepath.Join(siteRoot, "public")
	previousRoot := filepath.Join(siteRoot, ".stepanel-previous-old")
	for _, root := range []string{publicRoot, previousRoot} {
		if err := os.MkdirAll(root, 0750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(previousRoot, "version"), []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{WebRoot: webRoot, MaxEntries: 100}}
	preview, err := app.buildGitRollbackPreview(context.Background(), "example", true)
	if err != nil {
		t.Fatal(err)
	}
	// A running application writes a cache file into its active release.
	if err := os.WriteFile(filepath.Join(publicRoot, "cache.tmp"), []byte("live"), 0600); err != nil {
		t.Fatal(err)
	}
	again, err := app.buildGitRollbackPreview(context.Background(), "example", true)
	if err != nil {
		t.Fatal(err)
	}
	if again.PreviewToken != preview.PreviewToken {
		t.Fatal("a live write to the active release invalidated the rollback preview")
	}
	// Replacing the active release directory (a deploy) must invalidate it.
	if err := os.Rename(publicRoot, filepath.Join(siteRoot, ".stepanel-previous-new")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(publicRoot, 0750); err != nil {
		t.Fatal(err)
	}
	replaced, err := app.buildGitRollbackPreview(context.Background(), "example", true)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.PreviewToken == preview.PreviewToken {
		t.Fatal("replacing the active release kept the rollback preview valid")
	}
}

func TestValidateGitReleaseRejectsSymlinksAndEntryFloods(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateGitRelease(root, 2); err != nil {
		t.Fatalf("safe release rejected: %v", err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "secret")); err != nil {
		t.Fatal(err)
	}
	if err := validateGitRelease(root, 10); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("symlink release result = %v", err)
	}
	if err := validateGitRelease(root, 1); err == nil || !strings.Contains(err.Error(), "entry limit") {
		t.Fatalf("entry-limit result = %v", err)
	}
}

func TestValidateGitReleaseSizeExcludesGitMetadataAndEnforcesLimit(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "objects"), make([]byte, 4096), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "app.php"), []byte("12345"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateGitReleaseSize(root, 5); err != nil {
		t.Fatalf("size at limit rejected: %v", err)
	}
	if err := validateGitReleaseSize(root, 4); err == nil {
		t.Fatal("oversized release accepted")
	}
}

// TestGitDeployWebhookRejectsCrossSiteBody is the regression test for the
// webhook cross-site vulnerability: a valid signature for site-a must not be
// usable to trigger a deploy on site-b by putting site-b in the request body.
// The trusted target lives in the gitWebhookSiteKey context value, which is
// what verifyWebhookSignature actually authorized.
func TestGitDeployWebhookRejectsCrossSiteBody(t *testing.T) {
	app := &App{Config: Config{AuditLog: filepath.Join(t.TempDir(), "audit.jsonl")}}
	body := strings.NewReader(`{"site":"site-b","repository":"https://github.com/x/x.git","ref":"main"}`)
	r := httptest.NewRequest(http.MethodPost, "/api/sites/git-deploy", body)
	// Simulate what gitWebhook does after signature verification: injects the
	// authenticated site into context. site-a is the URL/HMAC-authenticated
	// target; the body claims site-b.
	r = r.WithContext(context.WithValue(r.Context(), gitWebhookSiteKey{}, authenticatedWebhook{Site: "site-a"}))
	w := httptest.NewRecorder()
	app.gitDeploy(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-site webhook was not refused: status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "different site") {
		t.Errorf("refusal message does not mention the mismatch: %s", w.Body.String())
	}
}

func TestGitWebhookRejectsLegacyGlobalSecretWithoutSiteConfig(t *testing.T) {
	app := &App{Config: Config{
		AuditLog:         filepath.Join(t.TempDir(), "audit.jsonl"),
		GitWebhookSecret: "legacy-shared-secret",
	}}
	r := httptest.NewRequest(http.MethodPost, "/api/sites/git-webhook/site-a", strings.NewReader(`{"site":"site-a"}`))
	w := httptest.NewRecorder()
	app.gitWebhook(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("legacy shared-secret webhook status = %d, want 404", w.Code)
	}
	if !strings.Contains(w.Body.String(), "per-site") {
		t.Fatalf("legacy shared-secret response = %q", w.Body.String())
	}
}

// TestGitDeployWebhookAcceptsMatchingSite ensures the site-mismatch fix does
// not break the normal case (body site matches URL site) or the elided-site
// case (body has no "site" — we substitute the authenticated one). We stop
// short of a full deploy by making the request fail on repository parsing,
// which happens *after* the site-binding check and so proves that check
// passed.
func TestGitDeployWebhookAcceptsMatchingSite(t *testing.T) {
	for _, bodyPayload := range []string{
		`{"site":"site-a","repository":"","ref":"main"}`,
		`{"repository":"","ref":"main"}`,
	} {
		app := &App{Config: Config{AuditLog: filepath.Join(t.TempDir(), "audit.jsonl"), GitAllowedHosts: "github.com"}}
		r := httptest.NewRequest(http.MethodPost, "/api/sites/git-deploy", strings.NewReader(bodyPayload))
		r = r.WithContext(context.WithValue(r.Context(), gitWebhookSiteKey{}, authenticatedWebhook{Site: "site-a"}))
		w := httptest.NewRecorder()
		app.gitDeploy(w, r)
		// The site-binding check has passed — we should get further, and fail
		// on repository parsing (empty URL) rather than on site-mismatch.
		if w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "different site") {
			t.Fatalf("matching webhook was refused as cross-site: body=%q response=%s", bodyPayload, w.Body.String())
		}
	}
}

// TestGitDeployWebhookSanitizedBodyFallsThroughToAuthSite documents the
// second-order defense: a body site that fails safeUser normalization (e.g.
// uppercase, invalid characters) is treated as "no site given" — the
// authenticated context site wins. This prevents an attacker from smuggling
// a cross-site attempt through casing/escaping tricks that make our
// equality check see two "different" strings that both fail sanitization.
func TestGitDeployWebhookSanitizedBodyFallsThroughToAuthSite(t *testing.T) {
	app := &App{Config: Config{AuditLog: filepath.Join(t.TempDir(), "audit.jsonl")}}
	// "SITE-B" fails safeUser (uppercase); it becomes "" and the authenticated
	// "site-a" wins. This is safe because the attacker cannot cause a deploy
	// on any site other than site-a, which is what the signature authorized.
	body := strings.NewReader(`{"site":"SITE-B","repository":"","ref":"main"}`)
	r := httptest.NewRequest(http.MethodPost, "/api/sites/git-deploy", body)
	r = r.WithContext(context.WithValue(r.Context(), gitWebhookSiteKey{}, authenticatedWebhook{Site: "site-a"}))
	w := httptest.NewRecorder()
	app.gitDeploy(w, r)
	if w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "different site") {
		t.Fatalf("sanitized-body request should not be rejected as cross-site: %s", w.Body.String())
	}
}

func TestMatchRefPatternRejectsNearMatches(t *testing.T) {
	// The old matchGlobPattern stripped '*' and did a substring match, so
	// "refs/heads/release/*" authorized every ref containing the substring
	// "refs/heads/release/" — including unrelated branches. Lock the fix in.
	patterns := []string{"refs/heads/release/*"}
	if !matchRefPattern("refs/heads/release/v1", patterns) {
		t.Error("release/v1 should match refs/heads/release/*")
	}
	// Path.Match's '*' does not cross '/', so a nested branch does NOT match a
	// single-star pattern — users must opt into '**' for recursion.
	if matchRefPattern("refs/heads/release/v1/hotfix", patterns) {
		t.Error("nested ref should not match single-star pattern")
	}
	// The old-bug near-match: 'other-release/main' contains the substring
	// 'release/' but is not authorized.
	if matchRefPattern("refs/heads/other-release/main", patterns) {
		t.Error("substring-only near-match must not be authorized (regression)")
	}
	// Adjacent-branch escape: prefix collision must not match.
	if matchRefPattern("refs/heads/release-secret/main", patterns) {
		t.Error("prefix-collision ref must not match")
	}
}

func TestMatchRefPatternRecursiveGlob(t *testing.T) {
	patterns := []string{"refs/heads/release/**"}
	for _, ref := range []string{"refs/heads/release", "refs/heads/release/v1", "refs/heads/release/v1/hotfix"} {
		if !matchRefPattern(ref, patterns) {
			t.Errorf("recursive pattern should match %q", ref)
		}
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/other-release/x", "refs/heads/release-secret/x"} {
		if matchRefPattern(ref, patterns) {
			t.Errorf("recursive pattern must not match %q", ref)
		}
	}
}

func TestMatchRefPatternIsCaseSensitive(t *testing.T) {
	// Git refs on case-sensitive filesystems are case-sensitive. A pattern
	// configured as lowercase "refs/heads/main" must not authorize a ref
	// spelled "refs/heads/Main", which would be a distinct ref in Git.
	if matchRefPattern("refs/heads/Main", []string{"refs/heads/main"}) {
		t.Error("ref matching must be case-sensitive")
	}
	if !matchRefPattern("refs/heads/Main", []string{"refs/heads/Main"}) {
		t.Error("exact-case match should succeed")
	}
}

func TestMatchRefPatternBareBranchShorthand(t *testing.T) {
	// Backward compat: a bare-branch pattern authorizes the corresponding
	// refs/heads/ ref. This documents the shortcut so future contributors
	// don't remove it thinking it's dead code.
	if !matchRefPattern("refs/heads/main", []string{"main"}) {
		t.Error("bare 'main' should authorize refs/heads/main")
	}
	if !matchRefPattern("refs/tags/v1.0", []string{"v1.0"}) {
		t.Error("bare 'v1.0' should authorize refs/tags/v1.0")
	}
	// A pattern that is already in refs/... form is anchored — no shortcut.
	// The bare-shorthand path only applies when the pattern doesn't start
	// with "refs/".
	if matchRefPattern("refs/heads/main", []string{"refs/tags/main"}) {
		t.Error("full-ref pattern should not fall back to short-name match")
	}
}

func TestMatchRefPatternExactAndEmpty(t *testing.T) {
	if !matchRefPattern("refs/heads/main", []string{"refs/heads/main"}) {
		t.Error("exact match failed")
	}
	if matchRefPattern("", []string{"refs/heads/main"}) {
		t.Error("empty ref must never match")
	}
	if matchRefPattern("refs/heads/main", nil) {
		t.Error("nil pattern list must never match")
	}
	if matchRefPattern("refs/heads/main", []string{""}) {
		t.Error("empty pattern must never match")
	}
}

// Webhook deploys bypass Auth.Require, so they must audit the accepted deploy
// themselves before changing anything, and refuse when that is impossible.
func TestGitDeployWebhookAuditsBeforeMutating(t *testing.T) {
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 32))
	auditLog := filepath.Join(t.TempDir(), "audit.jsonl")
	app := &App{Config: Config{AuditLog: auditLog, GitAllowedHosts: "github.com"}}
	r := httptest.NewRequest(http.MethodPost, "/api/sites/git-deploy", strings.NewReader(`{"repository":"https://github.com/x/x.git","ref":"main"}`))
	r = r.WithContext(context.WithValue(r.Context(), gitWebhookSiteKey{}, authenticatedWebhook{Site: "site-a", Repositories: []string{"https://github.com/x/x.git"}, AllowedRefs: []string{"main"}}))
	app.gitDeploy(httptest.NewRecorder(), r)
	data, err := os.ReadFile(auditLog)
	if err != nil || !strings.Contains(string(data), "site.git-deployed.initiated") || !strings.Contains(string(data), `"actor":"webhook"`) {
		t.Fatalf("accepted webhook deploy was not audited: %v %s", err, data)
	}
}

func TestGitDeployWebhookRefusesWhenAuditUnavailable(t *testing.T) {
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 32))
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{AuditLog: filepath.Join(blocker, "audit.jsonl"), GitAllowedHosts: "github.com"}}
	r := httptest.NewRequest(http.MethodPost, "/api/sites/git-deploy", strings.NewReader(`{"repository":"https://github.com/x/x.git","ref":"main"}`))
	r = r.WithContext(context.WithValue(r.Context(), gitWebhookSiteKey{}, authenticatedWebhook{Site: "site-a", Repositories: []string{"https://github.com/x/x.git"}, AllowedRefs: []string{"main"}}))
	w := httptest.NewRecorder()
	app.gitDeploy(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "audit") {
		t.Fatalf("webhook deploy without audit = %d %s, want 503", w.Code, w.Body.String())
	}
}

// gitDeploy must enforce the allowlists that authenticated the webhook
// without consulting the configuration store again. Previously a failed
// second lookup (here: no store at all) silently skipped both checks.
func TestGitDeployWebhookEnforcesAuthenticatedPolicyWithoutStore(t *testing.T) {
	auth := authenticatedWebhook{
		Site:         "site-a",
		Repositories: []string{"https://github.com/allowed/repo.git"},
		AllowedRefs:  []string{"main"},
	}
	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"repository": {`{"repository":"https://github.com/other/repo.git","ref":"main"}`, "repository is not authorized"},
		"ref":        {`{"repository":"https://github.com/allowed/repo.git","ref":"evil"}`, "ref is not authorized"},
	} {
		t.Run(name, func(t *testing.T) {
			app := &App{Config: Config{AuditLog: filepath.Join(t.TempDir(), "audit.jsonl"), GitAllowedHosts: "github.com"}}
			r := httptest.NewRequest(http.MethodPost, "/api/sites/git-deploy", strings.NewReader(tc.body))
			r = r.WithContext(context.WithValue(r.Context(), gitWebhookSiteKey{}, auth))
			w := httptest.NewRecorder()
			app.gitDeploy(w, r)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("unauthorized webhook deploy = %d %s, want 403 %q", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

func TestGitDeployWebhookFailsClosedForEmptyAllowlist(t *testing.T) {
	app := &App{Config: Config{AuditLog: filepath.Join(t.TempDir(), "audit.jsonl"), GitAllowedHosts: "github.com"}}
	auth := authenticatedWebhook{Site: "site-a"}
	r := httptest.NewRequest(http.MethodPost, "/api/sites/git-deploy", strings.NewReader(`{"repository":"https://github.com/example/repo.git","ref":"main"}`))
	r = r.WithContext(context.WithValue(r.Context(), gitWebhookSiteKey{}, auth))
	w := httptest.NewRecorder()
	app.gitDeploy(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "repository is not authorized") {
		t.Fatalf("empty webhook policy was accepted: %d %s", w.Code, w.Body.String())
	}
}

func TestAuthenticatedWebhookCopiesPolicy(t *testing.T) {
	config := &GitWebhookConfig{Site: "site-a", Repositories: []string{"a"}, AllowedRefs: []string{"main"}}
	auth := newAuthenticatedWebhook(config)
	config.Repositories[0] = "changed"
	config.AllowedRefs[0] = "changed"
	if auth.Repositories[0] != "a" || auth.AllowedRefs[0] != "main" {
		t.Fatalf("authorization aliases mutable config: %+v", auth)
	}
}

func TestCommittedReleaseIsNeverReportedAsCancelled(t *testing.T) {
	for _, test := range []struct {
		name    string
		cancel  bool
		outcome string
	}{
		{name: "lock held", outcome: releaseOutcomeActivated},
		{name: "lock lost after activation", cancel: true, outcome: releaseOutcomeReconciliationPending},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			deployments, err := OpenDeploymentStore(filepath.Join(root, "deployments.json"))
			if err != nil {
				t.Fatal(err)
			}
			app := &App{Config: Config{GitReleaseRetention: 3}, Deployments: deployments}
			ctx, cancel := context.WithCancel(context.Background())
			if test.cancel {
				cancel()
			} else {
				defer cancel()
			}
			release := filepath.Join(root, "sites", "example", ".stepanel-release-abc")
			result := gitDeployResult{DeploymentID: "deployment-1", Site: "example", Commit: "abc"}
			app.finishCommittedRelease(ctx, "activation", "activated", release, "", &result, true)
			if result.Outcome != test.outcome || result.Activated != ".stepanel-release-abc" || result.HistoryError != "" {
				t.Fatalf("result = %#v, want outcome %q for the live release", result, test.outcome)
			}
			records := deployments.list("example")
			if len(records) != 1 || records[0].State != "completed" || records[0].Artifact != release {
				t.Fatalf("history = %#v, want one completed activation of the live release", records)
			}
		})
	}
}

func TestGitStageQuotaIsSkippedOnlyInDevelopment(t *testing.T) {
	t.Setenv("STEPANEL_LAB_DIRECT_ROOT_BROKER", "")
	// Make the production failure assertion independent of a developer's
	// configured broker socket. Otherwise this test can issue a real RPC and
	// block on host state instead of proving that a missing broker fails closed.
	t.Setenv("STEPANEL_ENV", "production")
	// Point at a deliberately absent production socket. An empty setting could
	// let a non-production environment fall through to the legacy sudo client,
	// which can hang this assertion waiting for a privileged helper response.
	missingBrokerSocket := filepath.Join(t.TempDir(), "missing-root-broker.sock")
	t.Setenv("STEPANEL_ROOT_BROKER_SOCKET", missingBrokerSocket)
	dev := &App{Config: Config{WebRoot: t.TempDir()}}
	projectID, err := dev.enableGitStageQuota(context.Background(), "site", "/unused", 1<<20)
	if err != nil || projectID != 0 {
		t.Fatalf("development quota = %d, %v; want no broker call", projectID, err)
	}
	if err := dev.disableGitStageQuota(context.Background(), "site", "/unused", 0); err != nil {
		t.Fatalf("development quota cleanup = %v", err)
	}
	// Production must reach the broker and fail closed when it is absent.
	prod := &App{Config: Config{Production: true, WebRoot: t.TempDir()}}
	if _, err := prod.enableGitStageQuota(context.Background(), "site", "/unused", 1<<20); err == nil {
		t.Fatal("production Git staging quota succeeded without the root broker")
	}
	if err := prod.disableGitStageQuota(context.Background(), "site", "/unused", 0); err == nil {
		t.Fatal("production Git staging quota cleanup succeeded without the root broker")
	}
}

// F-04: a same-size edit with the original modification time restored must
// change the rollback fingerprint.
func TestGitReleaseFingerprintDetectsMtimePreservingEdit(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "index.php")
	if err := os.WriteFile(file, []byte("<?php echo 'reviewed';"), 0644); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	_, _, before, err := gitReleaseFingerprint(root, 1<<20, 100, false)
	if err != nil {
		t.Fatal(err)
	}
	// File timestamps use a coarse clock; make the edit land in a later tick.
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(file, []byte("<?php echo 'tampered';"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, original.ModTime(), original.ModTime()); err != nil {
		t.Fatal(err)
	}
	edited, err := os.Stat(file)
	if err != nil || edited.Size() != original.Size() || !edited.ModTime().Equal(original.ModTime()) {
		t.Fatalf("test setup: size/mtime not preserved: %v", err)
	}
	_, _, after, err := gitReleaseFingerprint(root, 1<<20, 100, false)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("rollback fingerprint did not change after a same-size, mtime-preserving edit")
	}
}

// F-05: repository paths keep their case; only scheme and host fold.
func TestWebhookRepositoryAllowlistKeepsPathCase(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewWebhookConfigStore(db)
	if err := store.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWebhookConfig("shop", "per-site-webhook-secret-0123456789", []string{"https://Git.Example.ORG/acme/Shop.git"}, []string{"main"}); err != nil {
		t.Fatal(err)
	}
	config, err := store.GetWebhookConfig("shop")
	if err != nil {
		t.Fatal(err)
	}
	auth := newAuthenticatedWebhook(config)
	for repository, want := range map[string]bool{
		"https://git.example.org/acme/Shop.git": true,
		"HTTPS://GIT.EXAMPLE.ORG/acme/Shop.git": true,
		"https://git.example.org/acme/shop.git": false,
		"https://git.example.org/ACME/SHOP.git": false,
	} {
		if got := webhookRepositoryAllowed(auth, repository); got != want {
			t.Errorf("allowed(%q) = %v, want %v", repository, got, want)
		}
	}
	if got := canonicalGitRepositoryURL("git@GitHub.com:Acme/Shop.git"); got != "git@github.com:Acme/Shop.git" {
		t.Errorf("SSH canonical form = %q", got)
	}
}

// Allowlist rows written lowercased by earlier releases keep matching
// case-insensitively after the schema migration, until the webhook is saved.
func TestLegacyLowercasedWebhookRepositoriesStillMatch(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{
		`CREATE TABLE webhook_configs (id INTEGER PRIMARY KEY AUTOINCREMENT, site TEXT NOT NULL UNIQUE, webhook_secret TEXT NOT NULL, enabled BOOLEAN DEFAULT 1, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, secret_generation INTEGER NOT NULL DEFAULT 1)`,
		`CREATE TABLE webhook_allowed_repos (id INTEGER PRIMARY KEY AUTOINCREMENT, webhook_id INTEGER NOT NULL, repository_url TEXT NOT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, UNIQUE(webhook_id, repository_url))`,
		`INSERT INTO webhook_configs (id, site, webhook_secret) VALUES (1, 'shop', 'per-site-webhook-secret-0123456789')`,
		`INSERT INTO webhook_allowed_repos (webhook_id, repository_url) VALUES (1, 'https://github.com/acme/shop.git')`,
		`INSERT INTO webhook_allowed_repos (webhook_id, repository_url) VALUES (1, 'https://git.example.net/acme/shop.git')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	store := NewWebhookConfigStore(db)
	if err := store.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	config, err := store.GetWebhookConfig("shop")
	if err != nil || config == nil {
		t.Fatalf("load legacy webhook: %v", err)
	}
	auth := newAuthenticatedWebhook(config)
	// GitHub resolves repository paths case-insensitively, so matching the
	// lowercased entry that way authorizes nothing more.
	if !webhookRepositoryAllowed(auth, "https://github.com/Acme/Shop.git") {
		t.Fatal("a legacy lowercased allowlist entry stopped matching after the migration")
	}
	// On a host that may be case-sensitive, the original case is unknown:
	// the entry matches only exactly, and startup names the site.
	if webhookRepositoryAllowed(auth, "https://git.example.net/Acme/Shop.git") {
		t.Fatal("a legacy entry on a case-sensitive host matched a different-case repository")
	}
	if !webhookRepositoryAllowed(auth, "https://git.example.net/acme/shop.git") {
		t.Fatal("a legacy entry stopped matching its exact repository")
	}
	if sites, err := store.SitesWithUnrevalidatedRepositories(); err != nil || strings.Join(sites, ",") != "shop" {
		t.Fatalf("unrevalidated allowlists = %v, %v; want [shop]", sites, err)
	}
	// Saving the webhook again revalidates the entries.
	if err := store.SetWebhookConfig("shop", "per-site-webhook-secret-0123456789", []string{"https://git.example.net/Acme/Shop.git"}, []string{"main"}); err != nil {
		t.Fatal(err)
	}
	if sites, err := store.SitesWithUnrevalidatedRepositories(); err != nil || len(sites) != 0 {
		t.Fatalf("unrevalidated allowlists after re-saving = %v, %v", sites, err)
	}
}

// An HTTPS URL with an uppercase scheme or host is accepted in the form the
// clone helper requires, and a URL the helper would refuse is refused here.
func TestParseGitRepositoryReturnsHelperForm(t *testing.T) {
	repository, err := parseGitRepository("HTTPS://GitHub.com/Acme/Shop.git", "github.com")
	if err != nil || repository.URL != "https://github.com/Acme/Shop.git" {
		t.Fatalf("uppercase scheme: %+v, %v", repository, err)
	}
	if !gitHTTPSRepositoryPattern.MatchString(repository.URL) {
		t.Fatalf("parsed URL %q would be refused by the clone helper", repository.URL)
	}
	ssh, err := parseGitRepository("git@GitHub.com:Acme/Shop.git", "github.com")
	if err != nil || ssh.URL != "git@github.com:Acme/Shop.git" {
		t.Fatalf("uppercase SSH host: %+v, %v", ssh, err)
	}
	for _, refused := range []string{"https://github.com/acme/shop.GIT", "https://github.com/acme/sh%20op.git", "https://github.com/acme/shop.git?", "https://github.com/acme/../shop.git"} {
		if _, err := parseGitRepository(refused, "github.com"); err == nil {
			t.Errorf("parseGitRepository(%q) accepted a URL the clone helper refuses", refused)
		}
	}
}

// F-06: webhook signing secrets are sealed at rest, bound to their site.
func TestWebhookSecretsAreSealedAtRest(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const key = "environment-key-for-tests-0123456789abcdef"
	const shopSecret = "per-site-webhook-secret-0123456789"
	plain := NewWebhookConfigStore(db)
	if err := plain.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	// A secret written before encryption was configured is migrated.
	if err := plain.SetWebhookConfig("shop", shopSecret, []string{"https://github.com/acme/shop.git"}, []string{"main"}); err != nil {
		t.Fatal(err)
	}
	store := NewWebhookConfigStore(db)
	if err := store.UseEncryptionKey(key); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWebhookConfig("blog", "blog-webhook-secret-0123456789abcd", []string{"https://github.com/acme/blog.git"}, []string{"main"}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT site, webhook_secret FROM webhook_configs`)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]string{}
	for rows.Next() {
		var site, value string
		if err := rows.Scan(&site, &value); err != nil {
			t.Fatal(err)
		}
		stored[site] = value
	}
	rows.Close()
	for site, value := range stored {
		if !strings.HasPrefix(value, webhookSecretSealedPrefix) || strings.Contains(value, "secret-0123456789") {
			t.Fatalf("%s webhook secret is stored in plaintext: %q", site, value)
		}
	}
	config, err := store.GetWebhookConfig("shop")
	if err != nil || config == nil || config.WebhookSecret != shopSecret {
		t.Fatalf("migrated secret did not round-trip: %+v, %v", config, err)
	}
	// Re-saving the same secret is a policy update, not a rotation.
	change, err := store.ConfigureWebhook("shop", shopSecret, []string{"https://github.com/acme/shop.git"}, []string{"main"})
	if err != nil || change != WebhookPolicyUpdated {
		t.Fatalf("re-saving the same sealed secret reported %q, %v", change, err)
	}
	// A ciphertext moved to another site's row does not open there.
	if _, err := db.Exec(`UPDATE webhook_configs SET webhook_secret = (SELECT webhook_secret FROM webhook_configs WHERE site = 'shop') WHERE site = 'blog'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetWebhookConfig("blog"); err == nil {
		t.Fatal("a secret sealed for shop opened as blog's")
	}
	// Without the key a sealed secret fails closed.
	if _, err := plain.GetWebhookConfig("shop"); err == nil {
		t.Fatal("a sealed secret was returned without the encryption key")
	}
}

// F-08: the signature does not cover the target site, so one secret must not
// authorize two sites.
func TestWebhookSecretCannotBeReusedAcrossSites(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewWebhookConfigStore(db)
	if err := store.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	if err := store.UseEncryptionKey("environment-key-for-tests-0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	const shared = "shared-webhook-secret-0123456789abcd"
	repos, refs := []string{"https://github.com/acme/app.git"}, []string{"main"}
	if err := store.SetWebhookConfig("shop", shared, repos, refs); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWebhookConfig("blog", shared, repos, refs); !errors.Is(err, ErrWebhookSecretReused) {
		t.Fatalf("reusing shop's secret for blog: %v, want ErrWebhookSecretReused", err)
	}
	if config, err := store.GetWebhookConfig("blog"); err != nil || config != nil {
		t.Fatalf("a refused configuration was stored: %+v, %v", config, err)
	}
	// Re-saving a site's own secret is not reuse.
	if err := store.SetWebhookConfig("shop", shared, repos, refs); err != nil {
		t.Fatalf("re-saving shop's own secret: %v", err)
	}
	// A pair shared before reuse was refused (an older release wrote the
	// plaintext row) is found at startup and refused until rotated.
	if _, err := db.Exec(`INSERT INTO webhook_configs (site, webhook_secret) VALUES ('legacy', ?)`, shared); err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareSecrets("environment-key-for-tests-0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if groups, err := store.SitesSharingSecrets(); err != nil || len(groups) != 1 || strings.Join(groups[0], ",") != "legacy,shop" {
		t.Fatalf("shared-secret report = %v, %v; want [legacy shop]", groups, err)
	}
	for _, site := range []string{"shop", "legacy"} {
		config, err := store.GetWebhookConfig(site)
		if err != nil || config == nil || !config.SecretShared {
			t.Fatalf("%s with a shared secret: %+v, %v; want SecretShared", site, config, err)
		}
	}
	// Rotating one of them clears it for both.
	if err := store.SetWebhookConfig("legacy", "legacy-unique-secret-0123456789abcd", repos, refs); err != nil {
		t.Fatal(err)
	}
	for _, site := range []string{"shop", "legacy"} {
		if config, err := store.GetWebhookConfig(site); err != nil || config == nil || config.SecretShared {
			t.Fatalf("%s after rotation: %+v, %v; want unshared", site, config, err)
		}
	}
}

// A delivery for a site whose secret another site also holds is refused,
// even with a valid signature.
func TestWebhookDeliveryRefusedWhileSecretIsShared(t *testing.T) {
	app := newWebhookDeliveryFixture(t)
	if _, err := app.Webhooks.db.Exec(`INSERT INTO webhook_configs (site, webhook_secret) VALUES ('legacy', ?)`, webhookTestSecret); err != nil {
		t.Fatal(err)
	}
	if err := app.Webhooks.PrepareSecrets(""); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	app.gitWebhook(response, signedWebhookAt(t, "shop", webhookTestBody, "delivery-shared", time.Now()))
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "shared") {
		t.Fatalf("delivery with a shared secret: %d %s, want 403", response.Code, response.Body.String())
	}
	if n := countSiteOperationJobs(t, app); n != 0 {
		t.Fatalf("a delivery with a shared secret queued %d jobs", n)
	}
}

// A plaintext secret that happens to start with the sealed prefix is not
// mistaken for ciphertext: it is sealed like any other and keeps working.
func TestPlaintextSecretWithSealedPrefixMigrates(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewWebhookConfigStore(db)
	if err := store.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	const odd = "secretbox:operator-chosen-plaintext-secret"
	if _, err := db.Exec(`INSERT INTO webhook_configs (site, webhook_secret) VALUES ('shop', ?)`, odd); err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareSecrets("environment-key-for-tests-0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	var stored string
	var sealed bool
	if err := db.QueryRow(`SELECT webhook_secret, secret_sealed FROM webhook_configs WHERE site = 'shop'`).Scan(&stored, &sealed); err != nil {
		t.Fatal(err)
	}
	if !sealed || stored == odd {
		t.Fatalf("plaintext secret with the sealed prefix was not sealed: %q sealed=%v", stored, sealed)
	}
	if config, err := store.GetWebhookConfig("shop"); err != nil || config == nil || config.WebhookSecret != odd {
		t.Fatalf("migrated secret = %+v, %v; want %q", config, err, odd)
	}
	// An operator may also configure such a secret now.
	if err := store.SetWebhookConfig("blog", "secretbox:another-plaintext-secret-value", []string{"https://github.com/acme/blog.git"}, []string{"main"}); err != nil {
		t.Fatalf("configuring a secret with the sealed prefix: %v", err)
	}
}

// Secrets sealed by the release before secret_sealed existed are recognized
// by authenticating them, not by their prefix.
func TestPrefixOnlySealedSecretIsRecognized(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const key = "environment-key-for-tests-0123456789abcdef"
	store := NewWebhookConfigStore(db)
	if err := store.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New([]byte(key), "webhook-secret")
	if err != nil {
		t.Fatal(err)
	}
	value, _, err := sealWebhookSecret(box, "shop", webhookTestSecret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO webhook_configs (site, webhook_secret) VALUES ('shop', ?)`, value); err != nil {
		t.Fatal(err)
	}
	// Under a different key it is unreadable, not plaintext.
	var unreadable *UnreadableWebhookSecretsError
	if err := NewWebhookConfigStore(db).PrepareSecrets("some-other-environment-key-0123456789"); !errors.As(err, &unreadable) {
		t.Fatalf("prefix-sealed secret under another key: %v, want unreadable", err)
	}
	if err := store.PrepareSecrets(key); err != nil {
		t.Fatal(err)
	}
	if config, err := store.GetWebhookConfig("shop"); err != nil || config == nil || config.WebhookSecret != webhookTestSecret {
		t.Fatalf("prefix-sealed secret = %+v, %v", config, err)
	}
}

// Startup refuses to continue when a sealed secret does not open, and the
// recovery command disables exactly the unreadable webhooks.
func TestUnreadableWebhookSecretsStopStartupUntilRecovered(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewWebhookConfigStore(db)
	if err := store.InitializeSchema(); err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareSecrets("original-environment-key-0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetWebhookConfig("shop", webhookTestSecret, []string{"https://github.com/acme/shop.git"}, []string{"main"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"replacement-environment-key-0123456789ab", ""} {
		var unreadable *UnreadableWebhookSecretsError
		if err := NewWebhookConfigStore(db).PrepareSecrets(key); !errors.As(err, &unreadable) || strings.Join(unreadable.Sites, ",") != "shop" {
			t.Fatalf("preparing with key %q: %v, want shop unreadable", key, err)
		}
	}
	disabled, err := NewWebhookConfigStore(db).DisableUnreadableSecrets("replacement-environment-key-0123456789ab")
	if err != nil || strings.Join(disabled, ",") != "shop" {
		t.Fatalf("disable unreadable = %v, %v", disabled, err)
	}
	recovered := NewWebhookConfigStore(db)
	if err := recovered.PrepareSecrets("replacement-environment-key-0123456789ab"); err != nil {
		t.Fatalf("startup after recovery: %v", err)
	}
	if config, err := recovered.GetWebhookConfig("shop"); err != nil || config != nil {
		t.Fatalf("recovered webhook is still enabled: %+v, %v", config, err)
	}
	if change, err := recovered.ConfigureWebhook("shop", "new-shop-secret-0123456789abcdefgh", []string{"https://github.com/acme/shop.git"}, []string{"main"}); err != nil || change != WebhookConfigReenabled {
		t.Fatalf("reconfiguring after recovery: %q, %v", change, err)
	}
}
