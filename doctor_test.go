package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/doctor"
)

func TestMigrationAnalysisStatusPayloadUsesDurableJobStates(t *testing.T) {
	output, err := json.Marshal(migrationAnalysisResponse{Analysis: doctor.MigrationAnalysis{Mode: "real", ReadyForMigration: true}})
	if err != nil {
		t.Fatal(err)
	}
	completed := migrationAnalysisStatusPayload("job-completed", Job{Kind: "migration.analysis", State: "completed", Output: output})
	analysis, ok := completed["analysis"].(doctor.MigrationAnalysis)
	if !ok || !analysis.ReadyForMigration {
		t.Fatalf("completed payload = %#v, want decoded analysis", completed)
	}

	failed := migrationAnalysisStatusPayload("job-failed", Job{Kind: "migration.analysis", State: "failed", Error: "source unavailable"})
	if got, ok := failed["error"].(string); !ok || !strings.Contains(got, "source unavailable") {
		t.Fatalf("failed payload = %#v, want durable job error", failed)
	}
}

func TestControlPlaneDoctorUsesCachedIntegrityEvidence(t *testing.T) {
	jobs, err := OpenDurableJobs(filepath.Join(t.TempDir(), "control.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jobs.Close() })
	app := &App{Jobs: jobs}

	controlPlane := app.checkControlPlaneReadiness()
	if controlPlane.Status != "pass" {
		t.Fatalf("bounded control-plane check = %+v", controlPlane)
	}
	if checkedAt, integrityErr, checked := jobs.IntegrityStatus(); checked || !checkedAt.IsZero() || integrityErr != nil {
		t.Fatalf("doctor unexpectedly ran full integrity check: checkedAt=%v err=%v checked=%v", checkedAt, integrityErr, checked)
	}
	if integrity := app.checkControlPlaneIntegrityReadiness(); integrity.Status != "warning" || !strings.Contains(integrity.Message, "has not completed") || integrity.Remediation == "" {
		t.Fatalf("missing integrity evidence = %+v", integrity)
	}

	if err := jobs.VerifyIntegrity(context.Background()); err != nil {
		t.Fatal(err)
	}
	if integrity := app.checkControlPlaneIntegrityReadiness(); integrity.Status != "pass" || !strings.Contains(integrity.Message, "succeeded at") {
		t.Fatalf("successful integrity evidence = %+v", integrity)
	}

	jobs.integrityMu.Lock()
	jobs.integrityAt = time.Now().Add(-controlPlaneIntegrityFreshness - time.Minute)
	jobs.integrityErr = nil
	jobs.integrityMu.Unlock()
	if integrity := app.checkControlPlaneIntegrityReadiness(); integrity.Status != "warning" || !strings.Contains(integrity.Message, "evidence is stale") || integrity.Remediation == "" {
		t.Fatalf("stale integrity evidence = %+v", integrity)
	}

	jobs.integrityMu.Lock()
	jobs.integrityErr = errors.New("injected quick_check failure")
	jobs.integrityMu.Unlock()
	integrity := app.checkControlPlaneIntegrityReadiness()
	if integrity.Status != "fail" || !strings.Contains(integrity.Message, "injected quick_check failure") || integrity.Remediation == "" {
		t.Fatalf("failed integrity evidence = %+v", integrity)
	}
}

func TestDeploymentModeReadinessDistinguishesContainerPackaging(t *testing.T) {
	previous := containerMarkers
	t.Cleanup(func() { containerMarkers = previous })
	root := t.TempDir()
	marker := filepath.Join(root, ".dockerenv")
	containerMarkers = []string{marker}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")

	if check := checkDeploymentModeReadiness(); check.Status != "pass" || !strings.Contains(check.Message, "native host") {
		t.Fatalf("native deployment check = %+v", check)
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check := checkDeploymentModeReadiness()
	if check.Status != "warning" || !strings.HasPrefix(check.Message, "container deployment") || !strings.Contains(check.Message, "root broker") || !strings.Contains(check.Remediation, "install.sh") {
		t.Fatalf("container deployment check = %+v", check)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	if check := checkDeploymentModeReadiness(); !strings.HasPrefix(check.Message, "Kubernetes deployment") {
		t.Fatalf("Kubernetes deployment check = %+v", check)
	}
}

func TestMigrationDoctorQueuesDurableJobForAdministratorAndSupportsRetry(t *testing.T) {
	jobs, err := OpenDurableJobs(filepath.Join(t.TempDir(), "control.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jobs.Close() })
	app := &App{Jobs: jobs, Auth: Auth{Username: "admin"}}
	call := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/admin/migration-doctor", strings.NewReader(`{"source_ssh_host":"source.example.com"}`))
		request.Header.Set("Idempotency-Key", "source-scan-one")
		request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
		response := httptest.NewRecorder()
		app.migrationDoctor(response, request)
		return response
	}
	first := call()
	if first.Code != http.StatusAccepted {
		t.Fatalf("migration analysis enqueue = %d: %s", first.Code, first.Body.String())
	}
	var accepted struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &accepted); err != nil || accepted.JobID == "" {
		t.Fatalf("accepted job response = %s (%v)", first.Body.String(), err)
	}
	job, ok, err := jobs.GetWithError(accepted.JobID)
	if err != nil || !ok || job.User != "admin" || job.Kind != "migration.analysis" {
		t.Fatalf("queued migration job = %+v, found=%v, err=%v", job, ok, err)
	}
	second := call()
	var replay struct {
		JobID string `json:"job_id"`
	}
	if second.Code != http.StatusAccepted || json.Unmarshal(second.Body.Bytes(), &replay) != nil || replay.JobID != accepted.JobID {
		t.Fatalf("idempotent retry = %d %s, want original job %s", second.Code, second.Body.String(), accepted.JobID)
	}
}
