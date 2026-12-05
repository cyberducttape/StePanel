package stepanel

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDatabaseResourceDeniesCrossTenantDatabase(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "dbctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf 'bob_db\\tbob-site\\tbob_user\\t4096\\tutf8mb4\\n'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{DBEngine: "mysql", DBCtl: helper}, Auth: Auth{Username: "admin"}}
	app.Accounts = &AccountStore{accounts: map[string]HostingAccount{
		"alice": {Username: "alice", Plan: "starter", Sites: []string{"alice-site"}},
		"bob":   {Username: "bob", Plan: "starter", Sites: []string{"bob-site"}},
	}}
	req := httptest.NewRequest(http.MethodGet, "/api/databases/bob_db", nil)
	req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, "alice"))
	response := httptest.NewRecorder()
	app.databaseResource(response, req)
	if response.Code != http.StatusForbidden {
		t.Fatalf("cross-tenant database access = %d %s, want 403", response.Code, response.Body.String())
	}
}

func TestMySQLCompatibleDatabaseModes(t *testing.T) {
	for engine, want := range map[string]bool{"": true, "mysql": true, "mariadb": true, "postgresql": false} {
		if got := mysqlCompatible(Config{DBEngine: engine}); got != want {
			t.Fatalf("mysqlCompatible(%q) = %t, want %t", engine, got, want)
		}
	}
}

func TestValidDatabasePassword(t *testing.T) {
	if !validDatabasePassword("Long-Datab4se-Passw0rd") {
		t.Fatal("valid generated-style password was rejected")
	}
	for _, password := range []string{"short", "twenty characters'bad", "twenty characters bad", strings.Repeat("😀", 20), strings.Repeat("a", 129)} {
		if validDatabasePassword(password) {
			t.Fatalf("unsafe password %q was accepted", password)
		}
	}
}

func TestManagedDatabaseInventory(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "dbctl")
	script := "#!/bin/sh\nprintf 'site_db\\tsite\\tsite_user\\t4096\\tutf8mb4\\n'\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	items, err := managedDatabaseInventory(Config{DBCtl: helper})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Name != "site_db" || items[0].Bytes != 4096 || items[0].User != "site_user" {
		t.Fatalf("unexpected inventory: %#v", items)
	}
}

func TestCachedManagedDatabaseInventoryCachesEmptySnapshotAndServesStaleOnRefreshFailure(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "dbctl")
	counter := filepath.Join(root, "calls")
	script := "#!/bin/sh\nn=0; [ ! -f '" + counter + "' ] || n=$(cat '" + counter + "'); n=$((n+1)); echo $n > '" + counter + "'\n[ \"$1\" = inventory ] || exit 2\n[ $n -eq 1 ] && exit 0\necho 'inventory temporarily unavailable' >&2; exit 1\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{DBCtl: helper}}
	first, err := app.cachedManagedDatabaseInventorySnapshotContext(context.Background())
	if err != nil || first.Stale || len(first.Items) != 0 {
		t.Fatalf("initial empty snapshot = %+v, %v", first, err)
	}
	// Model a helper returning a nil slice for an empty inventory: freshness
	// is tracked by the timestamp, not by whether the slice is nil.
	app.databaseInventoryMu.Lock()
	app.databaseInventoryCache = nil
	app.databaseInventoryMu.Unlock()
	second, err := app.cachedManagedDatabaseInventorySnapshotContext(context.Background())
	if err != nil || second.Stale || len(second.Items) != 0 {
		t.Fatalf("cached empty snapshot = %+v, %v", second, err)
	}
	if got, _ := os.ReadFile(counter); strings.TrimSpace(string(got)) != "1" {
		t.Fatalf("empty snapshot caused %s inventory calls, want one", strings.TrimSpace(string(got)))
	}
	app.databaseInventoryMu.Lock()
	app.databaseInventoryAt = time.Now().Add(-overviewInventoryMaxAge)
	app.databaseInventoryMu.Unlock()
	stale, err := app.cachedManagedDatabaseInventorySnapshotContext(context.Background())
	if err != nil || !stale.Stale || len(stale.Items) != 0 || stale.RefreshErr == "" {
		t.Fatalf("failed refresh did not return a marked last-known snapshot: %+v, %v", stale, err)
	}
	if got, _ := os.ReadFile(counter); strings.TrimSpace(string(got)) != "2" {
		t.Fatalf("refresh caused %s inventory calls, want two", strings.TrimSpace(string(got)))
	}
}

func TestCachedManagedDatabaseInventoryWaitCanBeCancelled(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "dbctl")
	started := filepath.Join(root, "started")
	script := "#!/bin/sh\n[ \"$1\" = inventory ] || exit 2\necho started > '" + started + "'\nsleep 0.5\nexit 0\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{DBCtl: helper}}
	leader := make(chan error, 1)
	go func() {
		_, err := app.cachedManagedDatabaseInventorySnapshotContext(context.Background())
		leader <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inventory refresh did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := app.cachedManagedDatabaseInventorySnapshotContext(waitCtx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled cache wait error = %v", err)
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatalf("cancelled cache wait took %s despite request deadline", time.Since(start))
	}
	if err := <-leader; err != nil {
		t.Fatalf("refresh leader failed: %v", err)
	}
}

func TestLabDirectRootBrokerRequiresExplicitLabSignal(t *testing.T) {
	t.Setenv("STEPANEL_LAB_DIRECT_ROOT_BROKER", "1")
	t.Setenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE", "1")
	if !labDirectRootBrokerEnabled() {
		t.Fatal("explicit lab broker mode was not recognized")
	}

	t.Setenv("STEPANEL_LAB_DIRECT_ROOT_BROKER", "0")
	t.Setenv("STEPANEL_KILL_AT", "terminate:site-state")
	if !labDirectRootBrokerEnabled() {
		t.Fatal("explicit termination lab signal was not recognized")
	}
}

func TestDatabaseResourceReturnsReadOnlyDetailWithoutCSRF(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "dbctl")
	script := "#!/bin/sh\nprintf 'site_db\\tsite\\tsite_user\\t4096\\tutf8mb4\\n'\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{DBEngine: "mysql", DBCtl: helper}}
	response := httptest.NewRecorder()
	app.databaseResource(response, httptest.NewRequest(http.MethodGet, "/api/databases/site_db", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"name":"site_db"`) || strings.Contains(response.Body.String(), "password") {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestDatabaseDeletionPreviewDescribesEffectsAndBindsInventory(t *testing.T) {
	item := DatabaseResource{Name: "site_db", Site: "site", User: "site_user", Bytes: 4096, Encoding: "utf8mb4"}
	preview := makeDatabaseDeletionPreview(item, "mysql")
	if preview.PreviewToken == "" || !strings.Contains(preview.DatabaseEffect, "site_user") || !strings.Contains(preview.BackupEffect, "verify") || !strings.Contains(preview.ServiceEffect, "other databases") {
		t.Fatalf("incomplete database deletion preview: %+v", preview)
	}
	changed := item
	changed.Bytes++
	if preview.PreviewToken != makeDatabaseDeletionPreview(changed, "mysql").PreviewToken {
		t.Fatal("live database growth invalidated the deletion preview")
	}
	changed = item
	changed.User = "other_user"
	if preview.PreviewToken == makeDatabaseDeletionPreview(changed, "mysql").PreviewToken {
		t.Fatal("database user change did not invalidate deletion preview")
	}
	if preview.PreviewToken == makeDatabaseDeletionPreview(item, "postgresql").PreviewToken {
		t.Fatal("database engine change did not invalidate deletion preview")
	}
	changed = item
	changed.Encoding = "latin1"
	if preview.PreviewToken == makeDatabaseDeletionPreview(changed, "mysql").PreviewToken {
		t.Fatal("database encoding change did not invalidate deletion preview")
	}
}

func TestDatabaseResourceServesDeletionPreview(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "dbctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf 'site_db\\tsite\\tsite_user\\t4096\\tutf8mb4\\n'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{DBEngine: "mysql", DBCtl: helper}}
	response := httptest.NewRecorder()
	app.databaseResource(response, httptest.NewRequest(http.MethodGet, "/api/databases/site_db/deletion-preview", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"database_effect"`) || !strings.Contains(response.Body.String(), `"preview_token"`) {
		t.Fatalf("deletion preview status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestDatabaseDeleteRejectsInventoryChangedAfterPreview(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "dbctl")
	counter := filepath.Join(root, "inventory-count")
	calls := filepath.Join(root, "helper-calls")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = inventory ]; then\n" +
		"  n=0; [ ! -f \"$TEST_DB_COUNT\" ] || read -r n < \"$TEST_DB_COUNT\"; n=$((n+1)); echo \"$n\" > \"$TEST_DB_COUNT\"\n" +
		"  printf 'site_db\\tsite\\tsite_user\\t8192\\tlatin1\\n'\n" +
		"else printf '%s\\n' \"$*\" >> \"$TEST_DB_CALLS\"; fi\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_DB_COUNT", counter)
	t.Setenv("TEST_DB_CALLS", calls)
	preview := makeDatabaseDeletionPreview(DatabaseResource{Name: "site_db", Site: "site", User: "site_user", Bytes: 4096, Encoding: "utf8mb4"}, "mysql")
	app := &App{Config: Config{DBEngine: "mysql", DBCtl: helper, WebRoot: root}, Auth: Auth{Username: "admin"}}
	body := `{"user":"site_user","confirm":"DROP site_db","preview_token":"` + preview.PreviewToken + `"}`
	response := httptest.NewRecorder()
	app.databaseResource(response, httptest.NewRequest(http.MethodDelete, "/api/databases/site_db", strings.NewReader(body)))
	if response.Code != http.StatusConflict {
		t.Fatalf("changed database inventory deletion status=%d body=%s", response.Code, response.Body.String())
	}
	if helperCalls, _ := os.ReadFile(calls); len(helperCalls) != 0 {
		t.Fatalf("destructive helper was invoked after preview became stale: %s", helperCalls)
	}
}

func TestDatabaseProvisionDoesNotReturnPassword(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "dbctl")
	logPath := filepath.Join(root, "calls")
	script := "#!/bin/sh\nread password\nprintf '%s|%s\\n' \"$*\" \"$password\" > \"$TEST_DB_LOG\"\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_DB_LOG", logPath)
	if err := os.MkdirAll(filepath.Join(root, "sites", "site", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{DBEngine: "mysql", DBCtl: helper, WebRoot: root}, Auth: Auth{Username: "admin"}}
	body := `{"name":"site_db","user":"site_user","site":"site","password":"Long-Datab4se-Passw0rd","encoding":"utf8mb4"}`
	response := httptest.NewRecorder()
	app.databaseCollection(response, httptest.NewRequest(http.MethodPost, "/api/databases", strings.NewReader(body)))
	if response.Code != http.StatusCreated || strings.Contains(response.Body.String(), "Passw0rd") ||
		!strings.Contains(response.Body.String(), `"connection_engine":"mysql"`) ||
		!strings.Contains(response.Body.String(), `"connection_host":"localhost"`) {
		t.Fatalf("unexpected provision response: %d %s", response.Code, response.Body.String())
	}
	call, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(call), "provision site_db site_user site utf8mb4|Long-Datab4se-Passw0rd") {
		t.Fatalf("helper did not receive expected protected input: %q, %v", call, err)
	}
}

func TestDatabaseDeleteRequiresExactConfirmation(t *testing.T) {
	app := &App{Config: Config{DBCtl: "/does/not/run"}, Auth: Auth{}}
	response := httptest.NewRecorder()
	body := `{"user":"site_user","confirm":"DROP wrong"}`
	app.databaseResource(response, httptest.NewRequest(http.MethodDelete, "/api/databases/site_db", strings.NewReader(body)))
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", response.Code, response.Body.String())
	}
}

func TestDatabaseHostDescribesLocalConnections(t *testing.T) {
	for _, host := range []string{"", "localhost", "127.0.0.1"} {
		if got := databaseHost(Config{DBHost: host}); got != "local socket" {
			t.Fatalf("databaseHost(%q) = %q", host, got)
		}
	}
	if got := databaseHost(Config{DBHost: "db.internal"}); got != "db.internal" {
		t.Fatalf("remote database host = %q", got)
	}
}

// drop-managed treats an unregistered database as already gone, so a
// deletion the inventory cannot confirm must be refused rather than recorded
// as completed.
func TestDatabaseDeleteRefusesWhenTheInventoryIsUnavailable(t *testing.T) {
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 32))
	root := t.TempDir()
	helper := filepath.Join(root, "dbctl")
	logPath := filepath.Join(root, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TEST_DB_LOG\"\n[ \"$1\" = inventory ] && exit 1\nexit 0\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_DB_LOG", logPath)
	app := &App{Config: Config{DBEngine: "mysql", DBCtl: helper, WebRoot: root, AuditLog: filepath.Join(root, "audit.jsonl"), BackupRoot: filepath.Join(root, "backups")}, Auth: Auth{Username: "admin"}}
	response := httptest.NewRecorder()
	body := `{"user":"site_user","confirm":"DROP site_db"}`
	app.databaseResource(response, httptest.NewRequest(http.MethodDelete, "/api/databases/site_db", strings.NewReader(body)))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", response.Code, response.Body.String())
	}
	if calls, _ := os.ReadFile(logPath); strings.Contains(string(calls), "drop-managed") {
		t.Fatalf("helper was asked to drop an unconfirmed database: %q", calls)
	}
}
