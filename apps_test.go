package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAppDeployPersistsRunningManifest(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "web")
	publicRoot := filepath.Join(webRoot, "sites", "demo", "public")
	if err := os.MkdirAll(publicRoot, 0750); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(root, "appctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	appRoot := filepath.Join(root, "apps")
	a := &App{Config: Config{WebRoot: webRoot, AppRoot: appRoot, AppCtl: helper}, Auth: Auth{Username: "admin"}}
	body := `{"site":"demo","domain":"demo.example.test","node_version":"v22.1.0","port":3000}`
	request := appDeployTestRequest(body)
	response := httptest.NewRecorder()
	a.appDeploy(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(appRoot, "demo.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest AppManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.State != "running" || manifest.Root != publicRoot {
		t.Fatalf("manifest = %#v", manifest)
	}
}

func TestAppDeployRestoresManifestWhenHelperFails(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "web")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "demo", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(root, "appctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n[ \"$1\" = apply ] && [ \"$3\" = 22.1.0 ] && exit 1\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	appRoot := filepath.Join(root, "apps")
	if err := os.MkdirAll(appRoot, 0750); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(appRoot, "demo.json")
	previous := AppManifest{Site: "demo", Domain: "old.example.test", Version: "22.0.0", Port: 3000, Root: filepath.Join(webRoot, "sites", "demo", "public"), State: "running"}
	originalJSON, err := json.MarshalIndent(previous, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	original := append(originalJSON, '\n')
	if err := os.WriteFile(manifestPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	oldRollback := []byte(`{"site":"demo","domain":"older.example.test","port":2999}`)
	if err := os.WriteFile(manifestPath+".bak", oldRollback, 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{Config: Config{WebRoot: webRoot, AppRoot: appRoot, AppCtl: helper}, Auth: Auth{Username: "admin"}}
	body := `{"site":"demo","domain":"demo.example.test","node_version":"v22.1.0","port":3000}`
	request := appDeployTestRequest(body)
	response := httptest.NewRecorder()
	a.appDeploy(response, request)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil || string(data) != string(original) {
		t.Fatalf("manifest = %q, error = %v", data, err)
	}
	if data, err := os.ReadFile(manifestPath + ".bak"); err != nil || string(data) != string(oldRollback) {
		t.Fatalf("rollback manifest = %q, error = %v", data, err)
	}
	entries, err := os.ReadDir(appRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".activation-") {
			t.Fatalf("successful compensation left journal %q", entry.Name())
		}
	}
}

func TestAppDeployRefusesCorruptExistingManifest(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "web")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites", "demo", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "helper-ran")
	helper := filepath.Join(root, "appctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	appRoot := filepath.Join(root, "apps")
	if err := os.MkdirAll(appRoot, 0750); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(appRoot, "demo.json")
	corrupt := []byte("not a valid app manifest\n")
	if err := os.WriteFile(manifestPath, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{Config: Config{WebRoot: webRoot, AppRoot: appRoot, AppCtl: helper}, Auth: Auth{Username: "admin"}}
	body := `{"site":"demo","domain":"demo.example.test","node_version":"v22.1.0","port":3000}`
	response := httptest.NewRecorder()
	a.appDeploy(response, appDeployTestRequest(body))
	if response.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s; want refusal to overwrite corrupt state", response.Code, response.Body.String())
	}
	if data, err := os.ReadFile(manifestPath); err != nil || string(data) != string(corrupt) {
		t.Fatalf("corrupt manifest changed: %q, error = %v", data, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("app helper ran while rejecting corrupt state (stat error %v)", err)
	}
}

func appDeployTestRequest(body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/api/apps/deploy", strings.NewReader(body))
	return request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
}

func TestValidAppManifestRejectsUnexpectedRoot(t *testing.T) {
	cfg := Config{WebRoot: t.TempDir()}
	manifest := AppManifest{Site: "demo", Domain: "demo.example.test", Version: "v22.1.0", Port: 3000, Root: "/tmp/unmanaged"}
	if validAppManifest(cfg, manifest, "demo") {
		t.Fatal("manifest outside the managed site root was accepted")
	}
}

func TestAppListReportsManifestDirectoryReadFailure(t *testing.T) {
	root := t.TempDir()
	appRoot := filepath.Join(root, "apps")
	if err := os.WriteFile(appRoot, []byte("not-a-directory"), 0600); err != nil {
		t.Fatal(err)
	}

	app := &App{Config: Config{AppRoot: appRoot}}
	response := httptest.NewRecorder()
	app.appList(response, httptest.NewRequest(http.MethodGet, "/api/apps", nil))
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want manifest read failure", response.Code, response.Body.String())
	}
}

func TestAppListReportsCorruptManifest(t *testing.T) {
	appRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(appRoot, "broken.json"), []byte("not-json"), 0600); err != nil {
		t.Fatal(err)
	}

	app := &App{Config: Config{AppRoot: appRoot}}
	response := httptest.NewRecorder()
	app.appList(response, httptest.NewRequest(http.MethodGet, "/api/apps", nil))
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s; want corrupt manifest failure", response.Code, response.Body.String())
	}
}

func TestValidAppManifestRejectsSymlinkedSiteRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	webRoot := filepath.Join(root, "web")
	if err := os.MkdirAll(filepath.Join(webRoot, "sites"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(webRoot, "sites", "demo")); err != nil {
		t.Fatal(err)
	}
	manifest := AppManifest{Site: "demo", Domain: "demo.example.test", Version: "v22.1.0", Port: 3000, Root: filepath.Join(webRoot, "sites", "demo", "public")}
	if validAppManifest(Config{WebRoot: webRoot}, manifest, "demo") {
		t.Fatal("manifest under a symlinked site root was accepted")
	}
}

// newAppStateFixture writes a valid running manifest for site demo and a fake
// appctl that records its arguments and exits with exitCode.
func newAppStateFixture(t *testing.T, exitCode int) (*App, string, string) {
	t.Helper()
	root := t.TempDir()
	webRoot := filepath.Join(root, "web")
	publicRoot := filepath.Join(webRoot, "sites", "demo", "public")
	if err := os.MkdirAll(publicRoot, 0750); err != nil {
		t.Fatal(err)
	}
	argsLog := filepath.Join(root, "args")
	helper := filepath.Join(root, "appctl")
	script := "#!/bin/sh\necho \"$@\" > '" + argsLog + "'\nexit " + strconv.Itoa(exitCode) + "\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	appRoot := filepath.Join(root, "apps")
	if err := os.MkdirAll(appRoot, 0750); err != nil {
		t.Fatal(err)
	}
	manifest := AppManifest{Site: "demo", Domain: "demo.example.test", Version: "22.1.0", Port: 3000, Root: publicRoot, State: "running"}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(appRoot, "demo.json")
	if err := os.WriteFile(manifestPath, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	return &App{Config: Config{WebRoot: webRoot, AppRoot: appRoot, AppCtl: helper}}, manifestPath, argsLog
}

func readAppState(t *testing.T, manifestPath string) string {
	t.Helper()
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest AppManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest.State
}

func TestAppStateActionPersistsState(t *testing.T) {
	a, manifestPath, argsLog := newAppStateFixture(t, 0)
	for _, step := range []struct{ action, state string }{{"stop", "stopped"}, {"start", "running"}, {"stop", "stopped"}, {"restart", "running"}} {
		if status, message, err := a.runAppStateAction(context.Background(), "demo", step.action); err != nil {
			t.Fatalf("%s: status = %d, message = %q, err = %v", step.action, status, message, err)
		}
		if got := readAppState(t, manifestPath); got != step.state {
			t.Fatalf("after %s state = %q, want %q", step.action, got, step.state)
		}
		if args, err := os.ReadFile(argsLog); err != nil || strings.TrimSpace(string(args)) != step.action+" demo" {
			t.Fatalf("after %s helper args = %q, err = %v", step.action, args, err)
		}
	}
}

func TestAppStateActionRestoresManifestWhenHelperFails(t *testing.T) {
	a, manifestPath, _ := newAppStateFixture(t, 1)
	original, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	status, _, err := a.runAppStateAction(context.Background(), "demo", "stop")
	if err == nil || status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, err = %v, want 503 while recovery remains pending", status, err)
	}
	if data, err := os.ReadFile(manifestPath); err != nil || string(data) != string(original) {
		t.Fatalf("manifest = %q, error = %v, want original", data, err)
	}
}

func TestAppStateActionFailureCompensatesAndCleansJournal(t *testing.T) {
	a, manifestPath, _ := newAppStateFixture(t, 0)
	original, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Config.AppCtl, []byte("#!/bin/sh\n[ \"$1\" = stop ] && exit 1\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	status, _, err := a.runAppStateAction(context.Background(), "demo", "stop")
	if err == nil || status != http.StatusBadGateway {
		t.Fatalf("status = %d, err = %v, want compensated 502", status, err)
	}
	if got, err := os.ReadFile(manifestPath); err != nil || string(got) != string(original) {
		t.Fatalf("manifest after compensation = %q, error = %v", got, err)
	}
	entries, err := os.ReadDir(a.Config.AppRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".activation-") {
			t.Fatalf("successful compensation left journal %q", entry.Name())
		}
	}
}

func TestAppStateActionRequiresDeployedApp(t *testing.T) {
	a, manifestPath, argsLog := newAppStateFixture(t, 0)
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	status, _, err := a.runAppStateAction(context.Background(), "demo", "start")
	if err == nil || status != http.StatusConflict {
		t.Fatalf("status = %d, err = %v, want 409 failure", status, err)
	}
	if _, err := os.Stat(argsLog); !os.IsNotExist(err) {
		t.Fatalf("helper ran for an undeployed app (stat err = %v)", err)
	}
}

func TestMetadataCacheInvalidateApps(t *testing.T) {
	cache := NewMetadataCache(time.Minute)
	cache.SetApps([]AppManifest{{Site: "demo", State: "running"}})
	if _, ok := cache.GetApps(); !ok {
		t.Fatal("apps were not cached")
	}
	cache.InvalidateApps()
	if _, ok := cache.GetApps(); ok {
		t.Fatal("apps remained cached after invalidation")
	}
}

func TestApplyAppDeploymentRefusesSymlinkedDocumentRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	webRoot := filepath.Join(root, "web")
	siteRoot := filepath.Join(webRoot, "sites", "demo")
	if err := os.MkdirAll(siteRoot, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(siteRoot, "public")); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(root, "appctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	appRoot := filepath.Join(root, "apps")
	a := &App{Config: Config{WebRoot: webRoot, AppRoot: appRoot, AppCtl: helper}, Auth: Auth{Username: "admin"}}
	principal := siteOperationPrincipal{Actor: "admin"}
	_, status, _, err := a.applyAppDeployment(context.Background(), principal, AppManifest{Site: "demo", Domain: "demo.example.test", Version: "v22.1.0", Port: 3000})
	if err == nil || status != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, err = %v; want 422 refusal", status, err)
	}
	if _, statErr := os.Stat(filepath.Join(appRoot, "demo.json")); !os.IsNotExist(statErr) {
		t.Fatalf("manifest written for a symlinked document root: %v", statErr)
	}
}

// The app-<action>:runtime-applied kill point (start, stop, restart) sits after the runtime changed
// and before the manifest did. A process that dies there leaves the journal
// at runtime_applied with the previous manifest, and startup recovery puts
// the previous generation back (the abrupt-loss app-stop drill kills the
// whole guest at this point).
func TestAppStateActionKillPointIsRecoveredToThePreviousGeneration(t *testing.T) {
	a, manifestPath, argsLog := newAppStateFixture(t, 0)
	original, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	type died struct{}
	var journalState string
	previous := pauseForever
	pauseForever = func() {
		entries, err := os.ReadDir(a.Config.AppRoot)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".activation-") {
				data, err := os.ReadFile(filepath.Join(a.Config.AppRoot, entry.Name()))
				if err != nil {
					t.Fatal(err)
				}
				var journal appActivationJournal
				if err := json.Unmarshal(data, &journal); err != nil {
					t.Fatal(err)
				}
				journalState = journal.State
			}
		}
		panic(died{})
	}
	t.Cleanup(func() { pauseForever = previous })
	t.Setenv("STEPANEL_UNSAFE_LAB", "1")
	t.Setenv("STEPANEL_PAUSE_MARKER_DIR", filepath.Join(t.TempDir(), "markers"))
	t.Setenv("STEPANEL_PAUSE_AT", "app-stop:runtime-applied")
	t.Setenv("STEPANEL_KILL_AT", "")
	func() {
		defer func() {
			if _, ok := recover().(died); !ok {
				t.Fatal("the stop never reached app-stop:runtime-applied")
			}
		}()
		_, _, _ = a.runAppStateAction(context.Background(), "demo", "stop")
	}()
	if journalState != "runtime_applied" {
		t.Fatalf("journal state at the kill point = %q, want runtime_applied", journalState)
	}
	if got, err := os.ReadFile(manifestPath); err != nil || string(got) != string(original) {
		t.Fatalf("manifest at the kill point = %q, %v; want the running generation", got, err)
	}
	if args, err := os.ReadFile(argsLog); err != nil || !strings.HasPrefix(string(args), "stop ") {
		t.Fatalf("helper call before the kill point = %q, %v; want stop", args, err)
	}
	t.Setenv("STEPANEL_PAUSE_AT", "")
	recovered, err := recoverAppActivationJournals(a.Config, nil, 0)
	if err != nil || len(recovered) != 1 {
		t.Fatalf("startup recovery = %v, %v; want one journal recovered", recovered, err)
	}
	if got := readAppState(t, manifestPath); got != "running" {
		t.Fatalf("manifest state after recovery = %q, want running", got)
	}
	if args, err := os.ReadFile(argsLog); err != nil || strings.HasPrefix(string(args), "stop ") {
		t.Fatalf("last helper call after recovery = %q, %v; want the running generation re-applied", args, err)
	}
	entries, err := os.ReadDir(a.Config.AppRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".activation-") {
			t.Fatalf("recovery left journal %q", entry.Name())
		}
	}
}

// Startup recovery of an app journal must run under the site's mutation
// lock and use the lock's context for the runtime calls: in broker mode that
// context carries the fencing token, and without it the root broker refuses
// the restore (the first app-stop KVM drill stayed unready on "fencing token
// required for mutating request").
func TestAppActivationRecoveryRunsUnderTheSiteLock(t *testing.T) {
	interrupted := func(t *testing.T) *App {
		t.Helper()
		a, _, _ := newAppStateFixture(t, 0)
		previous := pauseForever
		pauseForever = func() { panic("died") }
		t.Cleanup(func() { pauseForever = previous })
		t.Setenv("STEPANEL_UNSAFE_LAB", "1")
		t.Setenv("STEPANEL_PAUSE_MARKER_DIR", filepath.Join(t.TempDir(), "markers"))
		t.Setenv("STEPANEL_PAUSE_AT", "app-stop:runtime-applied")
		func() {
			defer func() { _ = recover() }()
			_, _, _ = a.runAppStateAction(context.Background(), "demo", "stop")
		}()
		t.Setenv("STEPANEL_PAUSE_AT", "")
		return a
	}
	journals := func(t *testing.T, a *App) int {
		t.Helper()
		entries, err := os.ReadDir(a.Config.AppRoot)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".activation-") {
				n++
			}
		}
		return n
	}

	t.Run("locks and releases the journal's site", func(t *testing.T) {
		a := interrupted(t)
		var locked []string
		released := 0
		lock := func(ctx context.Context, site string) (context.Context, func(), error) {
			locked = append(locked, site)
			return ctx, func() { released++ }, nil
		}
		if _, err := recoverAppActivationJournals(a.Config, lock, time.Second); err != nil {
			t.Fatal(err)
		}
		if len(locked) != 1 || locked[0] != "demo" || released != 1 {
			t.Fatalf("locked %v, released %d times; want demo locked and released once", locked, released)
		}
		if n := journals(t, a); n != 0 {
			t.Fatalf("%d journal(s) left after recovery", n)
		}
	})

	t.Run("keeps the journal when the lock is unavailable", func(t *testing.T) {
		a := interrupted(t)
		lock := func(context.Context, string) (context.Context, func(), error) {
			return nil, nil, errSiteMutationBusy
		}
		if _, err := recoverAppActivationJournals(a.Config, lock, time.Second); !errors.Is(err, errSiteMutationBusy) {
			t.Fatalf("recovery without the lock = %v, want the lock error", err)
		}
		if n := journals(t, a); n != 1 {
			t.Fatalf("%d journal(s) after a refused lock, want the journal kept", n)
		}
	})

	t.Run("runs the restore in the lock's context", func(t *testing.T) {
		a := interrupted(t)
		lock := func(ctx context.Context, _ string) (context.Context, func(), error) {
			done, cancel := context.WithCancel(ctx)
			cancel()
			return done, func() {}, nil
		}
		if _, err := recoverAppActivationJournals(a.Config, lock, time.Second); err == nil {
			t.Fatal("the restore ignored the lock's (cancelled) context")
		}
		if n := journals(t, a); n != 1 {
			t.Fatalf("%d journal(s) after a failed restore, want the journal kept", n)
		}
	})
}

func TestAppRollbackKillPointsRecoverToOneWholeGeneration(t *testing.T) {
	for _, tc := range []struct {
		point    string
		state    string
		keepsNew bool
	}{
		{point: "runtime-applied", state: "runtime_applied"},
		{point: "manifest-written", state: "runtime_applied"},
		{point: "committed", state: "committed", keepsNew: true},
	} {
		t.Run(tc.point, func(t *testing.T) {
			a, manifestPath, argsLog := newAppStateFixture(t, 0)
			current, err := os.ReadFile(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			var currentManifest AppManifest
			if err := json.Unmarshal(current, &currentManifest); err != nil {
				t.Fatal(err)
			}
			previous := currentManifest
			previous.Port = 3001
			backupJSON, err := json.MarshalIndent(previous, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			backup := append(backupJSON, '\n')
			if err := os.WriteFile(manifestPath+".bak", backup, 0600); err != nil {
				t.Fatal(err)
			}
			type died struct{}
			var journalState string
			restorePause := pauseForever
			pauseForever = func() {
				entries, err := os.ReadDir(a.Config.AppRoot)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), ".activation-") {
						data, err := os.ReadFile(filepath.Join(a.Config.AppRoot, entry.Name()))
						if err != nil {
							t.Fatal(err)
						}
						var journal appActivationJournal
						if err := json.Unmarshal(data, &journal); err != nil {
							t.Fatal(err)
						}
						journalState = journal.State
					}
				}
				panic(died{})
			}
			t.Cleanup(func() { pauseForever = restorePause })
			t.Setenv("STEPANEL_UNSAFE_LAB", "1")
			t.Setenv("STEPANEL_PAUSE_MARKER_DIR", filepath.Join(t.TempDir(), "markers"))
			t.Setenv("STEPANEL_PAUSE_AT", "app-rollback:"+tc.point)
			t.Setenv("STEPANEL_KILL_AT", "")
			func() {
				defer func() {
					if _, ok := recover().(died); !ok {
						t.Fatalf("the rollback never reached app-rollback:%s", tc.point)
					}
				}()
				_, _ = activateAppManifest(context.Background(), a.Config, "app-rollback", previous, current, &currentManifest, backup, true)
			}()
			if journalState != tc.state {
				t.Fatalf("journal state at the kill point = %q, want %q", journalState, tc.state)
			}
			if args, err := os.ReadFile(argsLog); err != nil || !strings.HasSuffix(strings.TrimSpace(string(args)), " 3001") {
				t.Fatalf("helper call before the kill point = %q, %v; want the previous release applied", args, err)
			}
			t.Setenv("STEPANEL_PAUSE_AT", "")
			if _, err := recoverAppActivationJournals(a.Config, nil, 0); err != nil {
				t.Fatalf("startup recovery: %v", err)
			}
			wantManifest, wantBackup, wantPort := current, backup, " 3000"
			if tc.keepsNew {
				wantManifest, wantBackup, wantPort = backup, current, " 3001"
			}
			if got, err := os.ReadFile(manifestPath); err != nil || string(got) != string(wantManifest) {
				t.Fatalf("manifest after recovery = %q, %v; want %q", got, err, wantManifest)
			}
			if got, err := os.ReadFile(manifestPath + ".bak"); err != nil || string(got) != string(wantBackup) {
				t.Fatalf("rollback manifest after recovery = %q, %v; want %q", got, err, wantBackup)
			}
			if args, err := os.ReadFile(argsLog); err != nil || !strings.HasSuffix(strings.TrimSpace(string(args)), wantPort) {
				t.Fatalf("last helper call after recovery = %q, %v; want the runtime on port%s", args, err, wantPort)
			}
			entries, err := os.ReadDir(a.Config.AppRoot)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".activation-") {
					t.Fatalf("recovery left journal %q", entry.Name())
				}
			}
		})
	}
}
