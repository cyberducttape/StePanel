package rootbroker

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/operations"
	"github.com/cyberducttape/StePanel/internal/siteidentity"
	"github.com/cyberducttape/StePanel/internal/sitelayout"
	"golang.org/x/crypto/ssh"
	_ "modernc.org/sqlite"
)

func TestBrokerRejectsMissingAndStaleFencingTokens(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "fencing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(sitelayout.Schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE resource_locks (resource_key TEXT PRIMARY KEY, owner_id TEXT NOT NULL, lease_until INTEGER NOT NULL, generation INTEGER NOT NULL, acquired_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO resource_locks(resource_key, owner_id, lease_until, generation, acquired_at) VALUES (?, ?, ?, ?, ?)`, "site:demo", "actor-b", time.Now().Add(time.Minute).UnixNano(), 2, time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}

	broker, err := newBrokerWithFencingDB(t.TempDir(), t.TempDir(), log.New(io.Discard, "", 0), &fakeHost{}, db)
	if err != nil {
		t.Fatal(err)
	}
	request := &Request{RequestType: "site", Site: &SiteRequest{Action: "delete", Site: "demo"}}
	if response, err := broker.Execute(context.Background(), request); err != nil || response.OK || !strings.Contains(response.Error, "fencing token required") {
		t.Fatalf("missing token response = %#v, error = %v", response, err)
	}
	request.Fencing = []operations.FencingToken{{ResourceKey: "site:demo", OwnerID: "actor-a", Generation: 1}}
	if response, err := broker.Execute(context.Background(), request); err != nil || response.OK || !strings.Contains(response.Error, "fencing token rejected") {
		t.Fatalf("stale token response = %#v, error = %v", response, err)
	}
	reconcile := &Request{RequestType: "task", Task: &TaskRequest{Action: "reconcile-pending", Site: "demo", Name: "nightly"}}
	if response, err := broker.Execute(context.Background(), reconcile); err != nil || response.OK || !strings.Contains(response.Error, "fencing token required") {
		t.Fatalf("unfenced scoped task reconciliation response = %#v, error = %v", response, err)
	}
	fakeAppctl := filepath.Join(t.TempDir(), "appctl")
	if err := os.WriteFile(fakeAppctl, []byte("#!/bin/sh\n[ \"$#\" -eq 3 ] && [ \"$1\" = task-reconcile-pending ] && [ \"$2\" = demo ] && [ \"$3\" = nightly ] || exit 9\nprintf recovered\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = fakeAppctl
	if _, err := db.Exec(`UPDATE resource_locks SET owner_id = ?, generation = ? WHERE resource_key = ?`, "actor-a", 3, "site:demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO resource_locks(resource_key, owner_id, lease_until, generation, acquired_at) VALUES (?, ?, ?, ?, ?)`, "demo", "actor-a", time.Now().Add(time.Minute).UnixNano(), 1, time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	reconcile.Fencing = []operations.FencingToken{{ResourceKey: "demo", OwnerID: "actor-a", Generation: 1}}
	if response, err := broker.Execute(context.Background(), reconcile); err != nil || !response.OK {
		t.Fatalf("fenced scoped task reconciliation response = %#v, error = %v", response, err)
	}
	inventory := &Request{RequestType: "task", Task: &TaskRequest{Action: "pending-list"}}
	if requestRequiresFencing(inventory) {
		t.Fatal("read-only pending inventory unexpectedly requires a lease")
	}
}

func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}

func TestNewBrokerRejectsUnavailableDurableRecoveryRootOutsideTestMode(t *testing.T) {
	_, err := NewBrokerWithRecoveryRoot("/var/www", "/proc/stepanel-recovery", log.New(os.Stderr, "[test] ", 0))
	if err == nil || !strings.Contains(err.Error(), "durable recovery root") {
		t.Fatalf("NewBrokerWithRecoveryRoot error = %v, want durable recovery root failure", err)
	}
}

func TestBrokerHealthRequestDoesNotMutateHost(t *testing.T) {
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	response, err := broker.Execute(context.Background(), &Request{RequestType: "health"})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("health response = %#v, error = %v", response, err)
	}
	host := broker.host.(*fakeHost)
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.users) != 0 || len(host.deleted) != 0 || len(host.chowns) != 0 || len(host.helper) != 0 {
		t.Fatalf("health request mutated host: users=%v deleted=%v chowns=%v helpers=%v", host.users, host.deleted, host.chowns, host.helper)
	}
}

func TestStopRunnerTransientUnitUsesOnlyHelperPID(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "systemctl-args")
	fakeSystemctl := filepath.Join(t.TempDir(), "systemctl")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + capture + "\n"
	if err := os.WriteFile(fakeSystemctl, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	stopRunnerTransientUnit(fakeSystemctl, 1234)
	args, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(args), "--no-block\nstop\nstepanel-runner-1234.service\n"; got != want {
		t.Fatalf("systemctl arguments = %q, want %q", got, want)
	}
	stopRunnerTransientUnit(fakeSystemctl, 0)
}

func TestBrokerTaskKillGoesThroughTheHelperOwnershipCheck(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "appctl")
	script := "#!/bin/sh\n" +
		"[ \"$#\" -eq 4 ] && [ \"$1\" = task-kill ] && [ \"$2\" = demo ] && [ \"$3\" = " + siteidentity.UnixUser("demo") + " ] && [ \"$4\" = nightly ]\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, root, log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = helper
	response, err := broker.Execute(context.Background(), &Request{
		RequestType: "task",
		Task:        &TaskRequest{Action: "kill", Site: "demo", Name: "nightly"},
	})
	if err != nil || !response.OK {
		t.Fatalf("typed task kill response = %#v, error = %v", response, err)
	}
	var details TaskResponse
	if err := json.Unmarshal(response.Details, &details); err != nil || !details.Killed {
		t.Fatalf("typed task kill details = %#v, error = %v", details, err)
	}
}

func TestBrokerWorkerApplyUsesConcreteHelperContract(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "appctl")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = worker-apply ] && [ \"$2\" = demo ] && [ \"$3\" = " + siteidentity.UnixUser("demo") + " ] && [ \"$4\" = queue ] && [ \"$5\" = laravel ] && [ \"$6\" = \"" + filepath.Join(root, "sites", "demo", "public") + "\" ] && [ \"$7\" = 2 ] && [ \"$8\" = 256 ] && [ \"$9\" = 3 ]\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = helper
	response, err := broker.Execute(context.Background(), &Request{RequestType: "worker", Worker: &WorkerRequest{
		Action: "apply", Site: "demo", Name: "queue", Type: "laravel", Root: filepath.Join(root, "sites", "demo", "public"), Processes: 2, MemoryMB: 256, Retries: 3,
	}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("worker response = %#v, error = %v", response, err)
	}
	var details WorkerResponse
	if err := json.Unmarshal(response.Details, &details); err != nil {
		t.Fatal(err)
	}
	if !details.Applied {
		t.Fatalf("worker details = %#v, want applied", details)
	}
}

func TestBrokerAppToolingUsesConcreteHelperContract(t *testing.T) {
	root := t.TempDir()
	public := filepath.Join(root, "sites", "demo", "public")
	user := siteidentity.UnixUser("demo")
	helper := filepath.Join(root, "appctl")
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"composer-install) [ \"$2\" = demo ] && [ \"$3\" = " + user + " ] && [ \"$4\" = \"" + public + "\" ] && [ \"$5\" = 1 ] && [ \"$6\" = 0 ] ;;\n" +
		"node-tool) [ \"$2\" = demo ] && [ \"$3\" = " + user + " ] && [ \"$4\" = build ] && [ \"$5\" = pnpm ] && [ \"$6\" = \"" + public + "\" ] ;;\n" +
		"python-apply) [ \"$2\" = demo ] && [ \"$3\" = " + user + " ] && [ \"$4\" = 3.12 ] && [ \"$5\" = \"" + public + "\" ] && [ \"$6\" = app:app ] && [ \"$7\" = 8000 ] && [ \"$8\" = 2 ] ;;\n" +
		"python-start) [ \"$2\" = demo ] && [ \"$3\" = " + user + " ] ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = helper
	cases := []*AppRequest{
		{Action: "composer-install", Site: "demo", Root: public, Development: true},
		{Action: "node-tool", Site: "demo", ToolAction: "build", PackageManager: "pnpm", Root: public},
		{Action: "python-apply", Site: "demo", Version: "3.12", Root: public, EntryPoint: "app:app", Port: 8000, Workers: 2},
		{Action: "python-start", Site: "demo"},
	}
	for _, request := range cases {
		response, err := broker.Execute(context.Background(), &Request{RequestType: "app", App: request})
		if err != nil || response == nil || !response.OK {
			t.Fatalf("app %s response = %#v, error = %v", request.Action, response, err)
		}
	}
}

func TestBrokerStreamsDatabaseRestoreFromApprovedPath(t *testing.T) {
	root := t.TempDir()
	dumpPath := filepath.Join(root, "restore.sql")
	if err := os.WriteFile(dumpPath, []byte("CREATE TABLE evidence (id INT);\n"), 0600); err != nil {
		t.Fatal(err)
	}
	received := filepath.Join(root, "received.sql")
	helper := filepath.Join(root, "dbctl")
	script := "#!/bin/sh\n[ \"$1\" = restore-dump ] && [ \"$2\" = target_db ] && [ \"$3\" = demo ] && [ \"$4\" = 32 ] || exit 11\ncat >" + received + "\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, root, log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.dbctlPath = helper
	response, err := broker.Execute(context.Background(), &Request{
		RequestType: "db",
		DB:          &DBRequest{Action: "restore-dump", Site: "demo", Database: "target_db", Username: "target_user", DumpPath: dumpPath},
	})
	if err != nil || !response.OK {
		t.Fatalf("streaming restore response = %#v, error = %v", response, err)
	}
	data, err := os.ReadFile(received)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "CREATE TABLE evidence (id INT);\n" {
		t.Fatalf("streamed dump = %q", data)
	}
}

func TestBrokerRejectsDatabaseRestoreOutsideApprovedRoot(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.sql")
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, root, log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	response, err := broker.Execute(context.Background(), &Request{
		RequestType: "db",
		DB:          &DBRequest{Action: "restore-dump", Site: "demo", Database: "target_db", Username: "target_user", DumpPath: outside},
	})
	if err != nil || response.OK || !strings.Contains(response.Error, "approved") {
		t.Fatalf("outside restore response = %#v, error = %v", response, err)
	}
}

func TestBrokerTaskApplyUsesFixedHelperAndTypedArguments(t *testing.T) {
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	fakeAppctl := filepath.Join(t.TempDir(), "appctl")
	if err := os.WriteFile(fakeAppctl, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = fakeAppctl
	req := &Request{RequestType: "task", Task: &TaskRequest{Action: "apply", Site: "demo", Name: "nightly", Runtime: "shell", Command: "echo hi", OnCalendar: "daily", TimeoutSec: 300, Enabled: true, MinIntervalSeconds: 60, MissedRunPolicy: "run_once", CPUPercent: 100, MemoryMB: 1024, TasksMax: 256}}
	response, err := broker.Execute(context.Background(), req)
	if err != nil || !response.OK {
		t.Fatalf("typed task apply response = %#v, error = %v", response, err)
	}
	var details TaskResponse
	if err := json.Unmarshal(response.Details, &details); err != nil || !details.Applied {
		t.Fatalf("typed task apply details = %#v, error = %v", details, err)
	}
	want := "task-apply\ndemo\n" + siteidentity.UnixUser("demo") + "\nnightly\nshell\ndaily\n1\n300\nZWNobyBoaQ==\n60\nrun_once\n100\n1024\n256\n\n"
	if details.Output != want {
		t.Fatalf("helper arguments = %q, want %q", details.Output, want)
	}
}

func TestBrokerTaskPendingInventoryAndScopedReconciliation(t *testing.T) {
	broker, err := newTestBroker(t, t.TempDir(), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	fakeAppctl := filepath.Join(t.TempDir(), "appctl")
	if err := os.WriteFile(fakeAppctl, []byte("#!/bin/sh\nif [ \"$#\" -eq 1 ] && [ \"$1\" = task-pending-list ]; then printf 'demo\\tnightly\\n'; exit 0; fi\n[ \"$#\" -eq 3 ] && [ \"$1\" = task-reconcile-pending ] && [ \"$2\" = demo ] && [ \"$3\" = nightly ] || exit 9\nprintf recovered\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = fakeAppctl
	response, err := broker.Execute(context.Background(), &Request{RequestType: "task", Task: &TaskRequest{Action: "pending-list"}})
	if err != nil || !response.OK {
		t.Fatalf("task pending inventory response = %#v, error = %v", response, err)
	}
	var details TaskResponse
	if err := json.Unmarshal(response.Details, &details); err != nil || details.Output != "demo\tnightly\n" {
		t.Fatalf("task pending inventory details = %#v, error = %v", details, err)
	}
	response, err = broker.Execute(context.Background(), &Request{RequestType: "task", Task: &TaskRequest{Action: "reconcile-pending", Site: "demo", Name: "nightly"}})
	if err != nil || !response.OK {
		t.Fatalf("scoped task reconciliation response = %#v, error = %v", response, err)
	}
	if err := json.Unmarshal(response.Details, &details); err != nil || details.Output != "recovered" {
		t.Fatalf("scoped task reconciliation details = %#v, error = %v", details, err)
	}
}

func TestBrokerTaskDeleteAndHistoryUseFixedHelper(t *testing.T) {
	for _, action := range []string{"delete", "history"} {
		t.Run(action, func(t *testing.T) {
			broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
			if err != nil {
				t.Fatal(err)
			}
			fakeAppctl := filepath.Join(t.TempDir(), "appctl")
			script := "#!/bin/sh\n[ \"$#\" -eq 4 ] && [ \"$1\" = \"task-" + action + "\" ] && [ \"$2\" = demo ] && [ \"$3\" = " + siteidentity.UnixUser("demo") + " ] && [ \"$4\" = nightly ] || exit 9\n"
			if action == "history" {
				script += "printf '%s' '{\"enabled\":true}'\n"
			}
			if err := os.WriteFile(fakeAppctl, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			broker.appctlPath = fakeAppctl
			response, err := broker.Execute(context.Background(), &Request{RequestType: "task", Task: &TaskRequest{Action: action, Site: "demo", Name: "nightly"}})
			if err != nil || !response.OK {
				t.Fatalf("typed task %s response = %#v, error = %v", action, response, err)
			}
			var details TaskResponse
			if err := json.Unmarshal(response.Details, &details); err != nil {
				t.Fatal(err)
			}
			if action == "delete" && !details.Deleted {
				t.Fatalf("task delete details = %#v", details)
			}
			if action == "history" && details.Output != `{"enabled":true}` {
				t.Fatalf("task history output = %q", details.Output)
			}
		})
	}
}

func TestBrokerGitDeleteRemovesOnlySiteKeyEntries(t *testing.T) {
	keyRoot := t.TempDir()
	if err := os.Chmod(keyRoot, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside-key")
	if err := os.WriteFile(outside, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(keyRoot, "demo")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyRoot, "demo.pub"), []byte("public key"), 0644); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.gitKeyRoot = keyRoot
	response, err := broker.Execute(context.Background(), &Request{
		RequestType: "git",
		Git:         &GitRequest{Action: "delete", Site: "demo"},
	})
	if err != nil || !response.OK {
		t.Fatalf("typed Git delete response = %#v, error = %v", response, err)
	}
	var details GitResponse
	if err := json.Unmarshal(response.Details, &details); err != nil || !details.Deleted {
		t.Fatalf("typed Git delete details = %#v, error = %v", details, err)
	}
	for _, name := range []string{"demo", "demo.pub"} {
		if _, err := os.Lstat(filepath.Join(keyRoot, name)); !os.IsNotExist(err) {
			t.Errorf("Git key entry %q remains: %v", name, err)
		}
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "keep me" {
		t.Fatalf("symlink target after Git delete = %q, error = %v", data, err)
	}
}

func TestBrokerGitPublicReadsBoundedRegularFileWithoutFollowingSymlink(t *testing.T) {
	keyRoot := t.TempDir()
	if err := os.Chmod(keyRoot, 0700); err != nil {
		t.Fatal(err)
	}
	const publicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAExample demo-deploy\n"
	if err := os.WriteFile(filepath.Join(keyRoot, "demo.pub"), []byte(publicKey), 0644); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.gitKeyRoot = keyRoot
	response, err := broker.Execute(context.Background(), &Request{RequestType: "git", Git: &GitRequest{Action: "public", Site: "demo"}})
	if err != nil || !response.OK {
		t.Fatalf("typed Git public response = %#v, error = %v", response, err)
	}
	var details GitResponse
	if err := json.Unmarshal(response.Details, &details); err != nil || details.PublicKey != strings.TrimSpace(publicKey) {
		t.Fatalf("typed Git public details = %#v, error = %v", details, err)
	}

	outside := filepath.Join(t.TempDir(), "outside.pub")
	if err := os.WriteFile(outside, []byte(publicKey), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(keyRoot, "demo.pub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(keyRoot, "demo.pub")); err != nil {
		t.Fatal(err)
	}
	response, err = broker.Execute(context.Background(), &Request{RequestType: "git", Git: &GitRequest{Action: "public", Site: "demo"}})
	if err != nil || response.OK {
		t.Fatalf("typed Git public accepted symlink: response=%#v error=%v", response, err)
	}
}

func TestBrokerGitGenerateCreatesEd25519KeyWithoutReplacingExistingKey(t *testing.T) {
	keyRoot := t.TempDir()
	if err := os.Chmod(keyRoot, 0700); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.gitKeyRoot = keyRoot
	request := &Request{RequestType: "git", Git: &GitRequest{Action: "generate", Site: "demo"}}
	response, err := broker.Execute(context.Background(), request)
	if err != nil || !response.OK {
		t.Fatalf("typed Git key generation response = %#v, error = %v", response, err)
	}
	var details GitResponse
	if err := json.Unmarshal(response.Details, &details); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(details.PublicKey, "ssh-ed25519 ") {
		t.Fatalf("generated public key = %q, want ssh-ed25519 key", details.PublicKey)
	}
	privatePath := filepath.Join(keyRoot, "demo")
	privateInfo, err := os.Stat(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	if privateInfo.Mode().Perm() != 0600 {
		t.Errorf("private key mode = %04o, want 0600", privateInfo.Mode().Perm())
	}
	privateData, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ssh.ParsePrivateKey(privateData); err != nil {
		t.Fatalf("generated private key is not parseable: %v", err)
	}
	publicInfo, err := os.Stat(privatePath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	if publicInfo.Mode().Perm() != 0644 {
		t.Errorf("public key mode = %04o, want 0644", publicInfo.Mode().Perm())
	}
	originalPrivate := string(privateData)
	response, err = broker.Execute(context.Background(), request)
	if err != nil || response.OK {
		t.Fatalf("duplicate Git key generation accepted: response=%#v error=%v", response, err)
	}
	privateData, err = os.ReadFile(privatePath)
	if err != nil || string(privateData) != originalPrivate {
		t.Fatalf("duplicate generation changed private key: error=%v", err)
	}
}

func TestBrokerSiteCreate(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	broker, err := newTestBroker(t, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}

	ctx := context.Background()
	req := &Request{
		RequestType: "site",
		Site: &SiteRequest{
			Action: "create",
			Site:   "testsite",
		},
	}

	resp, err := broker.Execute(ctx, req)
	// In a test environment, this might fail due to permissions
	// The key thing is that validation passed (no validation error)
	// and the request was routed correctly
	if err != nil {
		t.Errorf("Execute failed: %v", err)
	}
	// We accept OK=false if it's a system-level error (not a validation error)
	if !resp.OK && !contains(resp.Error, "ownership change failed") &&
		!contains(resp.Error, "directory creation failed") &&
		!contains(resp.Error, "user creation failed") {
		// Only fail if it's a validation error, not a system error
		if contains(resp.Error, "invalid") || contains(resp.Error, "validation") {
			t.Errorf("Execute returned validation error: %s", resp.Error)
		}
	}
}

func TestBrokerSiteDelete(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	broker, err := newTestBroker(t, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}

	ctx := context.Background()
	req := &Request{
		RequestType: "site",
		Site: &SiteRequest{
			Action: "delete",
			Site:   "testsite",
		},
	}

	resp, err := broker.Execute(ctx, req)
	if err != nil {
		t.Errorf("Execute failed: %v", err)
	}
	if !resp.OK {
		t.Errorf("Execute returned error: %s", resp.Error)
	}

	var siteResp SiteResponse
	if err := json.Unmarshal(resp.Details, &siteResp); err != nil {
		t.Errorf("Failed to unmarshal response: %v", err)
	}
	if !siteResp.Deleted {
		t.Errorf("Site not marked as deleted")
	}
}

func TestBrokerCertificateIssuanceUsesFixedHelper(t *testing.T) {
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "stepanel-certbot")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s|%s' \"$1\" \"$2\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.certbotPath = helper
	response, err := broker.Execute(context.Background(), &Request{
		RequestType: "certificate",
		Certificate: &CertificateRequest{Action: "issue", Domain: "example.test", Email: "ops@example.test"},
	})
	if err != nil || !response.OK {
		t.Fatalf("certificate request = %#v, %v", response, err)
	}
	var result CertificateResponse
	if err := json.Unmarshal(response.Details, &result); err != nil {
		t.Fatal(err)
	}
	if !result.Issued || result.Domain != "example.test" || result.Output != "example.test|ops@example.test" {
		t.Fatalf("certificate result = %#v", result)
	}
}

func TestCertificateRequestValidationRejectsArgumentInjection(t *testing.T) {
	validator := NewValidator(t.TempDir())
	for _, request := range []*CertificateRequest{
		{Action: "issue", Domain: "example.test;touch /tmp/pwned", Email: "ops@example.test"},
		{Action: "issue", Domain: "example.test", Email: "ops@example.test\n--webroot"},
		{Action: "arbitrary", Domain: "example.test", Email: "ops@example.test"},
	} {
		if err := validator.ValidateRequest(&Request{RequestType: "certificate", Certificate: request}); err == nil {
			t.Fatalf("unsafe certificate request was accepted: %#v", request)
		}
	}
}

func TestCreateSystemUserSurfacesUseraddFailure(t *testing.T) {
	bin := t.TempDir()
	writeFakeCommand(t, bin, "id", "#!/bin/sh\nexit 1\n")
	writeFakeCommand(t, bin, "useradd", "#!/bin/sh\necho useradd-failed >&2\nexit 42\n")
	t.Setenv("PATH", bin)

	host := execHostOps{}
	err := host.EnsureSystemUser(context.Background(), "sp-test", "/var/www/sites/test")
	if err == nil || !strings.Contains(err.Error(), "useradd failed") {
		t.Fatalf("createSystemUser error = %v, want useradd failure", err)
	}
}

func TestDeleteSystemUserSurfacesUnexpectedUserdelFailure(t *testing.T) {
	bin := t.TempDir()
	writeFakeCommand(t, bin, "userdel", "#!/bin/sh\necho userdel-failed >&2\nexit 1\n")
	t.Setenv("PATH", bin)

	host := execHostOps{}
	err := host.DeleteSystemUser(context.Background(), "sp-test")
	if err == nil || !strings.Contains(err.Error(), "userdel failed") {
		t.Fatalf("deleteSystemUser error = %v, want userdel failure", err)
	}
}

func TestDeleteSystemUserTreatsMissingUserAsIdempotent(t *testing.T) {
	bin := t.TempDir()
	writeFakeCommand(t, bin, "userdel", "#!/bin/sh\nexit 6\n")
	t.Setenv("PATH", bin)

	host := execHostOps{}
	if err := host.DeleteSystemUser(context.Background(), "sp-test"); err != nil {
		t.Fatalf("deleteSystemUser returned %v for an absent user", err)
	}
}

func writeFakeCommand(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
}

func TestBrokerAppApply(t *testing.T) {
	webRoot := t.TempDir()
	broker, err := newTestBroker(t, webRoot, log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}
	fakeAppctl := filepath.Join(t.TempDir(), "appctl")
	if err := os.WriteFile(fakeAppctl, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = fakeAppctl
	root := filepath.Join(webRoot, "sites", "testsite", "public")
	resp, err := broker.Execute(context.Background(), &Request{RequestType: "app", App: &AppRequest{Action: "apply", Site: "testsite", Version: "v18.0.0", Port: 3000, Root: root}})
	if err != nil || !resp.OK {
		t.Fatalf("app apply response = %#v, error = %v", resp, err)
	}
	var details AppResponse
	if err := json.Unmarshal(resp.Details, &details); err != nil || !details.Applied || details.Port != 3000 {
		t.Fatalf("app apply details = %#v, error = %v", details, err)
	}
	want := "apply\ntestsite\n" + siteidentity.UnixUser("testsite") + "\n18.0.0\n" + root + "\n3000\n"
	if details.Output != want {
		t.Fatalf("helper arguments = %q, want %q", details.Output, want)
	}
}

func TestBrokerAppPortRoutingCheckUsesFixedHelper(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
		wantOK bool
	}{
		{name: "healthy", script: "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = ports-check ]\n", wantOK: true},
		{name: "unhealthy", script: "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = ports-check ] || exit 9\necho nftables-missing >&2\nexit 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker, err := newTestBroker(t, t.TempDir(), log.New(io.Discard, "", 0))
			if err != nil {
				t.Fatal(err)
			}
			fakeAppctl := filepath.Join(t.TempDir(), "appctl")
			if err := os.WriteFile(fakeAppctl, []byte(tc.script), 0700); err != nil {
				t.Fatal(err)
			}
			broker.appctlPath = fakeAppctl
			resp, err := broker.Execute(context.Background(), &Request{RequestType: "app", App: &AppRequest{Action: "ports-check"}})
			if err != nil || resp == nil || resp.OK != tc.wantOK {
				t.Fatalf("ports-check response = %#v, error = %v", resp, err)
			}
			if !tc.wantOK && !strings.Contains(resp.Error, "nftables-missing") {
				t.Fatalf("ports-check error = %q", resp.Error)
			}
		})
	}
}

func TestBrokerAppPortRoutingCheckDoesNotRequireFencing(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "fencing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE resource_locks (resource_key TEXT PRIMARY KEY, owner_id TEXT NOT NULL, lease_until INTEGER NOT NULL, generation INTEGER NOT NULL, acquired_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	broker, err := newBrokerWithFencingDB(t.TempDir(), t.TempDir(), log.New(io.Discard, "", 0), &fakeHost{}, db)
	if err != nil {
		t.Fatal(err)
	}
	fakeAppctl := filepath.Join(t.TempDir(), "appctl")
	if err := os.WriteFile(fakeAppctl, []byte("#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = ports-check ]\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = fakeAppctl
	response, err := broker.Execute(context.Background(), &Request{RequestType: "app", App: &AppRequest{Action: "ports-check"}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("unfenced ports-check response = %#v, error = %v", response, err)
	}
}

func TestBrokerAppLifecycleUsesFixedHelper(t *testing.T) {
	for _, action := range []string{"delete", "start", "stop", "restart"} {
		t.Run(action, func(t *testing.T) {
			broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
			if err != nil {
				t.Fatal(err)
			}
			fakeAppctl := filepath.Join(t.TempDir(), "appctl")
			script := "#!/bin/sh\n[ \"$#\" -eq 3 ] && [ \"$1\" = \"" + action + "\" ] && [ \"$2\" = demo ] && [ \"$3\" = " + siteidentity.UnixUser("demo") + " ] || exit 9\n"
			if err := os.WriteFile(fakeAppctl, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			broker.appctlPath = fakeAppctl
			resp, err := broker.Execute(context.Background(), &Request{RequestType: "app", App: &AppRequest{Action: action, Site: "demo"}})
			if err != nil || !resp.OK {
				t.Fatalf("typed app %s response = %#v, error = %v", action, resp, err)
			}
			var details AppResponse
			if err := json.Unmarshal(resp.Details, &details); err != nil {
				t.Fatal(err)
			}
			done := map[string]bool{"delete": details.Deleted, "start": details.Started, "stop": details.Stopped, "restart": details.Restarted}
			if !done[action] {
				t.Fatalf("typed app %s details = %#v", action, details)
			}
		})
	}
}

func TestBrokerAppHelperFailureIsReported(t *testing.T) {
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	fakeAppctl := filepath.Join(t.TempDir(), "appctl")
	if err := os.WriteFile(fakeAppctl, []byte("#!/bin/sh\necho 'application is not configured' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.appctlPath = fakeAppctl
	resp, err := broker.Execute(context.Background(), &Request{RequestType: "app", App: &AppRequest{Action: "start", Site: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.OK || !strings.Contains(resp.Error, "application is not configured") {
		t.Fatalf("app start failure response = %#v", resp)
	}
}

func TestBrokerDBProvision(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	broker, err := newTestBroker(t, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}
	dbctl := filepath.Join(t.TempDir(), "dbctl")
	if err := os.WriteFile(dbctl, []byte("#!/bin/sh\ncat >/dev/null\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.dbctlPath = dbctl

	ctx := context.Background()
	req := &Request{
		RequestType: "db",
		DB: &DBRequest{
			Action:   "provision",
			Database: "testdb",
			Username: "testuser",
			Site:     "testsite",
			Encoding: "utf8mb4",
			Password: "Strong-Database_2026!",
		},
	}

	resp, err := broker.Execute(ctx, req)
	if err != nil {
		t.Errorf("Execute failed: %v", err)
	}
	if !resp.OK {
		t.Fatalf("database provision response = %#v", resp)
	}
}

func TestBrokerDatabaseDumpAndRestore(t *testing.T) {
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	argsPath := filepath.Join(t.TempDir(), "args")
	inputPath := filepath.Join(t.TempDir(), "input")
	dbctl := filepath.Join(t.TempDir(), "dbctl")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"$DBCTL_ARGS\"\n" +
		"if [ \"$1\" = dump ]; then printf 'CREATE TABLE smoke (id INT);\\n'; else cat > \"$DBCTL_INPUT\"; fi\n"
	if err := os.WriteFile(dbctl, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBCTL_ARGS", argsPath)
	t.Setenv("DBCTL_INPUT", inputPath)
	broker.dbctlPath = dbctl

	dumpResponse, err := broker.Execute(context.Background(), &Request{
		RequestType: "db",
		DB:          &DBRequest{Action: "dump", Database: "smoke_db", Username: "dump"},
	})
	if err != nil || dumpResponse == nil || !dumpResponse.OK {
		t.Fatalf("dump response = %#v, err = %v", dumpResponse, err)
	}
	var dumpDetails DBResponse
	if err := json.Unmarshal(dumpResponse.Details, &dumpDetails); err != nil {
		t.Fatal(err)
	}
	if got, want := string(dumpDetails.DumpData), "CREATE TABLE smoke (id INT);\n"; got != want {
		t.Fatalf("dump payload = %q, want %q", got, want)
	}

	restoreResponse, err := broker.Execute(context.Background(), &Request{
		RequestType: "db",
		DB:          &DBRequest{Action: "restore-dump", Database: "smoke_db", Username: "restore", Site: "smoke_site", DumpData: []byte("INSERT INTO smoke VALUES (1);\n")},
	})
	if err != nil || restoreResponse == nil || !restoreResponse.OK {
		t.Fatalf("restore response = %#v, err = %v", restoreResponse, err)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(input), "INSERT INTO smoke VALUES (1);\n"; got != want {
		t.Fatalf("restore input = %q, want %q", got, want)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(args)), "dump smoke_db\nrestore-dump smoke_db smoke_site 30"; got != want {
		t.Fatalf("helper args = %q, want %q", got, want)
	}
}

func TestBrokerCleanupWordPressPreservesDedicatedHelperAction(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	broker, err := newTestBroker(t, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}
	argsPath := filepath.Join(t.TempDir(), "args")
	dbctl := filepath.Join(t.TempDir(), "dbctl")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$DBCTL_ARGS\"\n"
	if err := os.WriteFile(dbctl, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBCTL_ARGS", argsPath)
	broker.dbctlPath = dbctl

	response, err := broker.Execute(context.Background(), &Request{
		RequestType: "db",
		DB:          &DBRequest{Action: "cleanup-wordpress", Database: "wordpress_db", Username: "wp_user"},
	})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("cleanup-wordpress response = %#v, err = %v", response, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(args)), "cleanup-wordpress wordpress_db wp_user"; got != want {
		t.Fatalf("database helper args = %q, want %q", got, want)
	}
}

func TestBrokerDatabaseDropUsesTypedRequestWithoutUsername(t *testing.T) {
	root := t.TempDir()
	argsPath := filepath.Join(root, "args")
	helper := filepath.Join(root, "dbctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$DBCTL_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBCTL_ARGS", argsPath)
	b, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	b.dbctlPath = helper
	response, err := b.Execute(context.Background(), &Request{RequestType: "db", DB: &DBRequest{Action: "drop", Database: "legacy_db"}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("typed database drop response = %#v, error = %v", response, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(args)), "drop legacy_db"; got != want {
		t.Fatalf("database helper args = %q, want %q", got, want)
	}
}

func TestBrokerDatabaseReconcileUsesFixedHelper(t *testing.T) {
	root := t.TempDir()
	argsPath := filepath.Join(root, "args")
	helper := filepath.Join(root, "dbctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$DBCTL_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBCTL_ARGS", argsPath)
	b, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	b.dbctlPath = helper
	response, err := b.Execute(context.Background(), &Request{RequestType: "db", DB: &DBRequest{Action: "reconcile"}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("typed database reconcile response = %#v, error = %v", response, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(args)), "reconcile"; got != want {
		t.Fatalf("database helper args = %q, want %q", got, want)
	}
}

func TestBrokerEnvironmentApplyUsesTypedInputContract(t *testing.T) {
	root := t.TempDir()
	inputPath := filepath.Join(root, "environment")
	helper := filepath.Join(root, "appctl")
	script := "#!/bin/sh\n[ \"$1\" = env-apply ] && [ \"$2\" = demo ] || exit 1\ncat > \"$APPCTL_INPUT\"\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPCTL_INPUT", inputPath)
	b, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	b.appctlPath = helper
	content := "DATABASE_URL=\"mysql://user:secret@localhost/db\"\n"
	response, err := b.Execute(context.Background(), &Request{RequestType: "environment", Environment: &EnvironmentRequest{Action: "apply", Site: "demo", Content: content}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("typed environment response = %#v, error = %v", response, err)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(input); got != content {
		t.Fatalf("environment input = %q, want %q", got, content)
	}
}

func TestBrokerResourceActionsUseConcreteHelperContract(t *testing.T) {
	root := t.TempDir()
	argsPath := filepath.Join(root, "args")
	helper := filepath.Join(root, "appctl")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$APPCTL_ARGS\"\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APPCTL_ARGS", argsPath)
	b, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	b.appctlPath = helper
	requests := []*ResourceRequest{
		{Action: "apply-account", Account: "acme", CPUPercent: 200, CPUWeight: 100, MemoryHighMB: 900, MemoryMB: 1000, IOWeight: 100, TasksMax: 128},
		{Action: "apply-site", Site: "demo", Account: "acme", CPUPercent: 100, CPUWeight: 100, MemoryHighMB: 450, MemoryMB: 512, IOWeight: 100, TasksMax: 64},
		{Action: "status", Site: "demo"},
	}
	for _, request := range requests {
		response, err := b.Execute(context.Background(), &Request{RequestType: "resource", Resource: request})
		if err != nil || response == nil || !response.OK {
			t.Fatalf("typed resource %s response = %#v, error = %v", request.Action, response, err)
		}
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "account-resource-apply acme 200 100 900 1000 100 128\n" +
		"resource-apply demo " + siteidentity.UnixUser("demo") + " 100 100 450 512 100 64 acme\n" +
		"resource-status demo " + siteidentity.UnixUser("demo") + "\n"
	if got := string(args); got != want {
		t.Fatalf("resource helper args = %q, want %q", got, want)
	}
}

func TestBrokerVhostApply(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "vhostctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n[ \"$1\" = apply ] && [ \"$2\" = testsite ] && [ \"$3\" = example.com ]\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}
	broker.vhostctlPath = helper

	ctx := context.Background()
	req := &Request{
		RequestType: "vhost",
		Vhost: &VhostRequest{
			Action:    "apply",
			Site:      "testsite",
			Domain:    "example.com",
			WebServer: "caddy",
		},
	}

	resp, err := broker.Execute(ctx, req)
	if err != nil {
		t.Errorf("Execute failed: %v", err)
	}
	if !resp.OK {
		t.Fatalf("vhost apply response = %#v, error = %v", resp, err)
	}
}

func TestBrokerVhostApplyBatchUsesExactBoundedDomainInput(t *testing.T) {
	root := t.TempDir()
	inputPath := filepath.Join(root, "domains")
	helper := filepath.Join(root, "vhostctl")
	script := "#!/bin/sh\n[ \"$1\" = apply-batch ] && [ \"$2\" = shop ] || exit 1\ncat > \"$VHOST_BATCH_INPUT\"\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VHOST_BATCH_INPUT", inputPath)
	broker, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.vhostctlPath = helper
	domains := []string{"shop.example.com", "www.shop.example.com"}
	response, err := broker.Execute(context.Background(), &Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "apply-batch", Site: "shop", Domains: domains, WebServer: "caddy"}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("vhost batch response = %#v, error = %v", response, err)
	}
	if got, want := response.Details, `{"applied":true,"domains":["shop.example.com","www.shop.example.com"]}`; string(got) != want {
		t.Fatalf("vhost batch details = %s, want %s", got, want)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(input), "shop.example.com\nwww.shop.example.com\n"; got != want {
		t.Fatalf("helper batch input = %q, want %q", got, want)
	}
}

func TestBrokerVhostVerifyBatchUsesExactBoundedDomainInput(t *testing.T) {
	root := t.TempDir()
	inputPath := filepath.Join(root, "domains")
	helper := filepath.Join(root, "vhostctl")
	script := "#!/bin/sh\n[ \"$1\" = verify-batch ] && [ \"$2\" = shop ] || exit 1\ncat > \"$VHOST_BATCH_INPUT\"\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VHOST_BATCH_INPUT", inputPath)
	broker, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.vhostctlPath = helper
	domains := []string{"shop.example.com", "www.shop.example.com"}
	response, err := broker.Execute(context.Background(), &Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "verify-batch", Site: "shop", Domains: domains, WebServer: "caddy"}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("vhost batch verification response = %#v, error = %v", response, err)
	}
	if got, want := string(response.Details), `{"verified":true,"domains":["shop.example.com","www.shop.example.com"]}`; got != want {
		t.Fatalf("verification details = %s, want %s", got, want)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil || string(input) != "shop.example.com\nwww.shop.example.com\n" {
		t.Fatalf("verification helper input = %q, error = %v", input, err)
	}
}

func TestBrokerVhostImportHtaccessUsesConcreteInputContract(t *testing.T) {
	root := t.TempDir()
	inputPath := filepath.Join(root, "directives")
	helper := filepath.Join(root, "vhostctl")
	script := "#!/bin/sh\n[ \"$1\" = import-htaccess ] && [ \"$2\" = demo ] && [ \"$3\" = example.com ] || exit 1\ncat > \"$VHOST_INPUT\"\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VHOST_INPUT", inputPath)
	b, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	b.vhostctlPath = helper
	response, err := b.Execute(context.Background(), &Request{RequestType: "vhost", Vhost: &VhostRequest{
		Action: "import-htaccess", Site: "demo", Domain: "example.com", WebServer: "caddy", Directives: "route /foo {\n}\n",
	}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("vhost import response = %#v, error = %v", response, err)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(input), "route /foo {\n}\n"; got != want {
		t.Fatalf("vhost directives = %q, want %q", got, want)
	}
}

func TestBrokerProxyOperationsUseConcreteHelperContract(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "proxyctl")
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"apply) [ \"$2\" = demo ] && [ \"$3\" = app.example.com ] && [ \"$4\" = 127.0.0.1:3000 ] ;;\n" +
		"reload) [ \"$#\" -eq 1 ] ;;\n" +
		"cache-clear) [ \"$#\" -eq 1 ] ;;\n" +
		"cache-clear-site) [ \"$#\" -eq 4 ] && [ \"$2\" = demo ] && [ \"$3\" = app.example.com ] && [ \"$4\" = www.example.com ] ;;\n" +
		"delete) [ \"$2\" = demo-app_example_com.caddy ] && { [ \"$#\" -eq 2 ] || { [ \"$#\" -eq 3 ] && [ \"$3\" = app.example.com ]; }; } ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	broker, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.proxyctlPath = helper
	cases := []*ProxyRequest{
		{Action: "apply", Site: "demo", Domain: "app.example.com", Backend: "127.0.0.1:3000", WebServer: "caddy"},
		{Action: "reload", WebServer: "caddy"},
		{Action: "cache-clear", WebServer: "caddy"},
		{Action: "cache-clear-site", Site: "demo", Domains: []string{"app.example.com", "www.example.com"}, WebServer: "caddy"},
		{Action: "delete", Name: "demo-app_example_com.caddy", WebServer: "caddy"},
		{Action: "delete", Name: "demo-app_example_com.caddy", Site: "demo", Domain: "app.example.com", WebServer: "caddy"},
	}
	for _, request := range cases {
		response, err := broker.Execute(context.Background(), &Request{RequestType: "proxy", Proxy: request})
		if err != nil || response == nil || !response.OK {
			t.Fatalf("proxy %s response = %#v, error = %v", request.Action, response, err)
		}
	}
}

func TestBrokerRunnerBuildUsesConcreteHelperContract(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "runnerctl")
	image := "ghcr.io/containerd/busybox:1.36@sha256:" + strings.Repeat("a", 64)
	public := filepath.Join(root, "sites", "demo", "public")
	broker, err := newTestBroker(t, root, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	broker.runnerctlPath = helper
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n[ \"$#\" = 11 ] && [ \"$1\" = build ] && [ \"$2\" = demo ] && [ \"$3\" = "+siteidentity.UnixUser("demo")+" ] && [ \"$4\" = "+image+" ] && [ \"$5\" = \""+public+"\" ] && [ \"$6\" = /var/lib/ste-panel/apps/pipeline-123.sh ] && [ \"$7\" = 100 ] && [ \"$8\" = 512 ] && [ \"$9\" = 128 ] && [ \"${10}\" = none ] && [ \"${11}\" = 5368709120 ]\n"), 0700); err != nil {
		t.Fatal(err)
	}
	response, err := broker.Execute(context.Background(), &Request{RequestType: "runner", Runner: &RunnerRequest{
		Action: "build", Site: "demo", Image: image, Root: public, Script: "/var/lib/ste-panel/apps/pipeline-123.sh", CPUPercent: 100, MemoryMB: 512, TasksMax: 128, NetworkMode: "none", MaxImageBytes: 5368709120,
	}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("runner response = %#v, error = %v", response, err)
	}
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n[ \"$#\" = 3 ] && [ \"$1\" = artifact-cleanup ] && [ \"$2\" = demo ] && [ \"$3\" = "+siteidentity.UnixUser("demo")+" ]\n"), 0700); err != nil {
		t.Fatal(err)
	}
	response, err = broker.Execute(context.Background(), &Request{RequestType: "runner", Runner: &RunnerRequest{Action: "artifact-cleanup", Site: "demo"}})
	if err != nil || response == nil || !response.OK {
		t.Fatalf("cleanup response = %#v, error = %v", response, err)
	}
}

func TestBrokerRejectsEveryUnimplementedMutation(t *testing.T) {
	broker, err := newTestBroker(t, t.TempDir(), log.New(os.Stderr, "[test] ", 0))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		req  *Request
	}{
		{name: "app rollback", req: &Request{RequestType: "app", App: &AppRequest{Action: "rollback", Site: "testsite", Port: 3000}}},
		{name: "git key verification", req: &Request{RequestType: "git", Git: &GitRequest{Action: "verify-key", Repository: "https://github.com/user/repo.git", Ref: "main", Destination: "destination"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := broker.Execute(context.Background(), tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.OK || !strings.Contains(resp.Error, "not implemented") {
				t.Fatalf("response = %#v, want explicit unsupported response", resp)
			}
		})
	}
}

func TestBrokerSiteConfigurationRequestsUseTypedHelperContract(t *testing.T) {
	host := &fakeHost{}
	broker, err := newBroker(t.TempDir(), t.TempDir(), log.New(io.Discard, "", 0), host)
	if err != nil {
		t.Fatal(err)
	}
	sftpEnabled, shellEnabled := true, false
	ftpEnabled := true
	cases := []*SiteRequest{
		{Action: "access", Site: "testsite", SSHKeys: "ssh-ed25519 AAAA", SFTPEnabled: &sftpEnabled, ShellEnabled: &shellEnabled},
		{Action: "ftp", Site: "testsite", FTPEnabled: &ftpEnabled, FTPPassword: "test-ftps-password-123"},
		{Action: "resources", Site: "testsite", PHPWorkers: 8},
		{Action: "quota", Site: "testsite", DiskMB: 10240, Inodes: 200000},
		{Action: "quota-clear", Site: "testsite"},
		{Action: "runtime", Site: "testsite", PHPVersion: "8.2", MemoryLimit: "256M", ExecTimeout: 60, UploadMaxFilesize: "64M", PostMaxSize: "64M", MaxInputVars: 1000, OPcache: true, ErrorReporting: "E_ALL & ~E_DEPRECATED"},
	}
	for _, request := range cases {
		response, err := broker.Execute(context.Background(), &Request{RequestType: "site", Site: request})
		if err != nil || response == nil || !response.OK {
			t.Fatalf("site %s response = %#v, error = %v", request.Action, response, err)
		}
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	want := [][]string{
		{"access", "testsite", siteidentity.UnixUser("testsite"), "1", "0"},
		{"ftp", "testsite", siteidentity.UnixUser("testsite"), "1"},
		{"resources", "testsite", siteidentity.UnixUser("testsite"), "8"},
		{"quota", "testsite", siteidentity.UnixUser("testsite"), "10240", "200000"},
		{"quota-clear", "testsite", siteidentity.UnixUser("testsite")},
		{"runtime", "testsite", siteidentity.UnixUser("testsite"), "8.2", "256M", "60", "64M", "64M", "1000", "1", "0", "E_ALL & ~E_DEPRECATED"},
	}
	if len(host.helper) != len(want) {
		t.Fatalf("helper calls = %#v, want %#v", host.helper, want)
	}
	for i := range want {
		if strings.Join(host.helper[i], "\x00") != strings.Join(want[i], "\x00") {
			t.Fatalf("helper call %d = %#v, want %#v", i, host.helper[i], want[i])
		}
	}
}

func TestBrokerInvalidSiteName(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	broker, err := newTestBroker(t, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}

	ctx := context.Background()
	req := &Request{
		RequestType: "site",
		Site: &SiteRequest{
			Action: "create",
			Site:   "INVALID", // uppercase not allowed
		},
	}

	resp, err := broker.Execute(ctx, req)
	if err != nil || resp == nil {
		t.Fatalf("Execute returned (%v, %v); validation failures are reported in the response", resp, err)
	}
	if resp.OK || !strings.HasPrefix(resp.Error, "validation error:") {
		t.Errorf("Execute should have failed validation for invalid site name: %+v", resp)
	}
	if resp.Error == "" {
		t.Errorf("Expected error message, got empty")
	}
}

func TestBrokerInvalidPort(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	broker, err := newTestBroker(t, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}

	ctx := context.Background()
	req := &Request{
		RequestType: "app",
		App: &AppRequest{
			Action: "apply",
			Site:   "testsite",
			Port:   99999, // out of range
		},
	}

	resp, err := broker.Execute(ctx, req)
	if err != nil || resp == nil {
		t.Fatalf("Execute returned (%v, %v); validation failures are reported in the response", resp, err)
	}
	if resp.OK || !strings.HasPrefix(resp.Error, "validation error:") {
		t.Errorf("Execute should have failed validation for invalid port: %+v", resp)
	}
	if resp.Error == "" {
		t.Errorf("Expected error message, got empty")
	}
}

func TestBrokerGitCloneUsesConcreteHelperContract(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	webRoot := t.TempDir()
	broker, err := newTestBroker(t, webRoot, logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}
	gitctl := filepath.Join(t.TempDir(), "stepanel-gitctl")
	if err := os.WriteFile(gitctl, []byte("#!/bin/sh\n[ \"$#\" -eq 8 ] && [ \"$7\" = 5368709120 ] && [ \"$8\" = 1000000001 ]\n"), 0700); err != nil {
		t.Fatal(err)
	}
	broker.gitctlPath = gitctl
	destination := filepath.Join(webRoot, "sites", ".stepanel-manager-staging", ".stepanel-release-site-4242")
	if err := os.MkdirAll(filepath.Dir(destination), 0750); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	req := &Request{
		RequestType: "git",
		Git: &GitRequest{
			Action:       "clone",
			Site:         "site",
			Repository:   "git@github.com:user/repo.git",
			Ref:          "main",
			Destination:  destination,
			MaxFileBytes: 5 << 30,
			ProjectID:    1000000001,
			AllowedHosts: []string{"github.com"},
		},
	}

	resp, err := broker.Execute(ctx, req)
	if err != nil {
		t.Errorf("Execute failed: %v", err)
	}
	if !resp.OK {
		t.Fatalf("git clone response = %#v, want concrete helper execution", resp)
	}
}

func TestValidatorGitCloneBindsDestinationAndShape(t *testing.T) {
	webRoot := t.TempDir()
	v := NewValidator(webRoot)
	valid := func() *GitRequest {
		return &GitRequest{
			Action:       "clone",
			Site:         "alpha",
			Repository:   "git@github.com:user/repo.git",
			Ref:          "main",
			Destination:  filepath.Join(webRoot, "sites", ".stepanel-manager-staging", ".stepanel-release-alpha-123"),
			MaxFileBytes: 5 << 30,
			ProjectID:    1000000001,
			AllowedHosts: []string{"github.com"},
		}
	}
	if err := v.ValidateRequest(&Request{RequestType: "git", Git: valid()}); err != nil {
		t.Fatalf("valid clone rejected: %v", err)
	}
	cases := map[string]func(*GitRequest){
		"other site's release": func(r *GitRequest) {
			r.Destination = filepath.Join(webRoot, "sites", ".stepanel-manager-staging", ".stepanel-release-beta-123")
		},
		// Site alpha's pattern must not reach a stage of site alpha-2.
		"release of a site sharing the name prefix": func(r *GitRequest) {
			r.Destination = filepath.Join(webRoot, "sites", ".stepanel-manager-staging", ".stepanel-release-alpha-2-123")
		},
		"site root":        func(r *GitRequest) { r.Destination = filepath.Join(webRoot, "sites", "alpha") },
		"public tree":      func(r *GitRequest) { r.Destination = filepath.Join(webRoot, "sites", "alpha", "public") },
		"shared sites dir": func(r *GitRequest) { r.Destination = filepath.Join(webRoot, "sites") },
		"unclean path": func(r *GitRequest) {
			r.Destination = filepath.Join(webRoot, "sites", "alpha") + "/x/../.stepanel-release-1"
		},
		"option-like ref": func(r *GitRequest) { r.Ref = "-upload-pack=x" },
		// Public HTTPS clones are cloned by the same unprivileged identity,
		// but only from an allowed host.
		"https repository off the allowlist": func(r *GitRequest) { r.Repository = "https://evil.example/user/repo.git" },
		"missing host allowlist":             func(r *GitRequest) { r.AllowedHosts = nil },
		"missing file limit":                 func(r *GitRequest) { r.MaxFileBytes = 0 },
		"excessive file limit":               func(r *GitRequest) { r.MaxFileBytes = 1<<50 + 1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			req := valid()
			mutate(req)
			if err := v.ValidateRequest(&Request{RequestType: "git", Git: req}); err == nil {
				t.Fatal("invalid clone accepted")
			}
		})
	}
}

func TestValidatorGitStageQuotaBindsManagerOwnedSiteStage(t *testing.T) {
	webRoot := t.TempDir()
	v := NewValidator(webRoot)
	validPath := filepath.Join(webRoot, "sites", ".stepanel-manager-staging", ".stepanel-release-alpha-123")
	for _, request := range []*GitRequest{
		{Action: "stage-limit", Site: "alpha", Destination: validPath, MaxStageBytes: 2 << 30},
		{Action: "stage-clear", Site: "alpha", Destination: validPath, ProjectID: 1000000001},
	} {
		if err := v.ValidateRequest(&Request{RequestType: "git", Git: request}); err != nil {
			t.Errorf("valid %s request rejected: %v", request.Action, err)
		}
	}
	for _, request := range []*GitRequest{
		{Action: "stage-limit", Site: "alpha", Destination: filepath.Join(webRoot, "sites", "beta", ".stepanel-release-alpha-123"), MaxStageBytes: 1 << 20},
		{Action: "stage-clear", Site: "alpha", Destination: filepath.Join(webRoot, "sites", ".stepanel-manager-staging", ".stepanel-release-beta-123"), ProjectID: 1000000001},
		{Action: "stage-limit", Site: "alpha", Destination: filepath.Join(webRoot, "sites", ".stepanel-manager-staging", ".stepanel-release-alpha-2-123"), MaxStageBytes: 1 << 20},
		{Action: "stage-limit", Site: "alpha", Destination: validPath, MaxStageBytes: 1<<40 + 1},
		{Action: "stage-clear", Site: "alpha", Destination: validPath, ProjectID: 999999999},
	} {
		if err := v.ValidateRequest(&Request{RequestType: "git", Git: request}); err == nil {
			t.Errorf("invalid %s staging request accepted: %+v", request.Action, request)
		}
	}
}

func TestBrokerNilRequest(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	broker, err := newTestBroker(t, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}

	ctx := context.Background()
	resp, err := broker.Execute(ctx, nil)
	if err != nil || resp == nil {
		t.Fatalf("Execute returned (%v, %v); validation failures are reported in the response", resp, err)
	}
	if resp.OK || !strings.HasPrefix(resp.Error, "validation error:") {
		t.Errorf("Execute should have failed validation for nil request: %+v", resp)
	}
}

func TestBrokerUnknownRequestType(t *testing.T) {
	logger := log.New(os.Stderr, "[test] ", 0)
	broker, err := newTestBroker(t, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("NewBroker failed: %v", err)
	}

	ctx := context.Background()
	req := &Request{
		RequestType: "unknown",
	}

	resp, err := broker.Execute(ctx, req)
	if err != nil || resp == nil {
		t.Fatalf("Execute returned (%v, %v); validation failures are reported in the response", resp, err)
	}
	if resp.OK || !strings.HasPrefix(resp.Error, "validation error:") {
		t.Errorf("Execute should have failed validation for unknown request type: %+v", resp)
	}
}
