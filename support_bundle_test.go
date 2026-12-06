package stepanel

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestSupportBundleIsRedactedAndContainsOperationalEvidence(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "administrator-password-secret")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "authenticator-enrollment-secret")
	app := &App{
		Config: Config{
			WebServer: "caddy", DBEngine: "sqlite", DBVersion: "default", WorkerMode: "panel",
			DBPassword: "database-password", AccountKey: "account-key-secret", BackupSigningKey: "backup-signing-secret",
			EnvironmentKey: "environment-key-secret", GitWebhookSecret: "webhook-secret", Production: false,
		},
		Metrics: NewMetrics(),
	}
	app.Metrics.ObserveHTTP(200, 10)

	var output bytes.Buffer
	if err := writeSupportBundle(&output, app); err != nil {
		t.Fatalf("write support bundle: %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		t.Fatalf("read support bundle: %v", err)
	}
	want := map[string]bool{"README.txt": false, "metadata.json": false, "configuration.json": false, "readiness.json": false, "operational-readiness.json": false, "production-readiness.json": false, "metrics.txt": false, "jobs.json": false, "job-list-status.json": false}
	for _, entry := range archive.File {
		if _, ok := want[entry.Name]; !ok {
			t.Errorf("unexpected support bundle entry %q", entry.Name)
			continue
		}
		want[entry.Name] = true
		reader, openErr := entry.Open()
		if openErr != nil {
			t.Fatalf("open %s: %v", entry.Name, openErr)
		}
		data, readErr := io.ReadAll(reader)
		_ = reader.Close()
		if readErr != nil {
			t.Fatalf("read %s: %v", entry.Name, readErr)
		}
		for _, secret := range []string{"database-password", "account-key-secret", "backup-signing-secret", "environment-key-secret", "webhook-secret", "administrator-password-secret", "authenticator-enrollment-secret"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("support bundle entry %s contains a configured secret", entry.Name)
			}
		}
		if entry.Name == "metrics.txt" && !strings.Contains(string(data), "stepanel_http_requests_total") {
			t.Error("metrics evidence is missing from support bundle")
		}
	}
	for name, present := range want {
		if !present {
			t.Errorf("support bundle is missing %s", name)
		}
	}
}

func TestSupportBundleMarksDurableJobHistoryUnavailable(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	jobs := newJobsWithDB(db, 1)
	if _, err := jobs.Enqueue("support.test", "site", "", nil, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.ListWithError(10); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	if err := writeSupportBundle(&output, &App{Jobs: jobs}); err != nil {
		t.Fatalf("write support bundle: %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range archive.File {
		if entry.Name != "job-list-status.json" {
			continue
		}
		reader, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		var status struct {
			Available bool `json:"available"`
		}
		decodeErr := json.NewDecoder(reader).Decode(&status)
		_ = reader.Close()
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if status.Available {
			t.Fatal("support bundle reported stale cached jobs as authoritative")
		}
		return
	}
	t.Fatal("support bundle omitted job-list-status.json")
}

func TestSupportBundleAllowsOneGenerationAtATime(t *testing.T) {
	app := &App{Auth: Auth{Username: "admin"}, Metrics: NewMetrics()}
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/admin/support-bundle", nil)
		r = r.WithContext(context.WithValue(r.Context(), apiTokenUsernameKey{}, "admin"))
		w := httptest.NewRecorder()
		app.supportBundle(w, r)
		return w
	}
	supportBundleInFlight.Store(true)
	busy := request()
	supportBundleInFlight.Store(false)
	if busy.Code != http.StatusTooManyRequests || busy.Header().Get("Retry-After") == "" {
		t.Fatalf("concurrent support bundle = %d (Retry-After %q), want 429", busy.Code, busy.Header().Get("Retry-After"))
	}
	if done := request(); done.Code != http.StatusOK {
		t.Fatalf("support bundle after the previous one finished = %d %s", done.Code, done.Body.String())
	}
	if supportBundleInFlight.Load() {
		t.Fatal("the support bundle slot was not released")
	}
}
