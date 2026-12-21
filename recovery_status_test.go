package stepanel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/metadata"
	"github.com/cyberducttape/StePanel/internal/recovery"
)

type recoveryFixture struct {
	app    *App
	db     *sql.DB
	backup string
	dir    string
}

// newRecoveryFixture creates one real backup of site "account" and an App
// whose recovery store lives in a migrated control-plane database.
func newRecoveryFixture(t *testing.T) recoveryFixture {
	t.Helper()
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")
	const signingKey = "recovery-test-backup-signing-key-0123456789"
	created, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot, BackupSigningKey: signingKey}, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openControlPlaneDB(filepath.Join(root, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := recovery.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{
		Auth:     Auth{Username: "admin"},
		Jobs:     newJobsWithDB(db, 1),
		Recovery: store,
		Config:   Config{WebRoot: webRoot, BackupRoot: backupRoot, BackupSigningKey: signingKey, ImportRoot: filepath.Join(root, "imports"), RehearsalIntervalHours: 24},
	}
	return recoveryFixture{app: app, db: db, backup: filepath.Base(created.Path), dir: created.Path}
}

func (f recoveryFixture) rehearse(t *testing.T, ctx context.Context, request durableBackupRehearsalRequest) error {
	t.Helper()
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var item Job
	for _, candidate := range f.app.Jobs.List(100) {
		if candidate.Kind == "backup.rehearsal" && candidate.User == request.Site && string(candidate.Payload) == string(payload) {
			item = candidate
			break
		}
	}
	if item.ID == "" {
		item, err = f.app.Jobs.Enqueue("backup.rehearsal", request.Site, "", payload, 1)
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = f.app.handleBackupRehearsalJob(ctx, item)
	return err
}

func (f recoveryFixture) status(t *testing.T) siteRecoveryResponse {
	t.Helper()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sites/recovery/account", nil)
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
	f.app.siteRecovery(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status code = %d, body = %s", response.Code, response.Body.String())
	}
	var status siteRecoveryResponse
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestRecoveryStatusBeforeAnyRehearsal(t *testing.T) {
	f := newRecoveryFixture(t)
	status := f.status(t)
	if status.Confidence != recovery.ConfidenceUnverified || status.LastBackup == nil || status.LastBackup.Name != f.backup || status.LastRehearsal != nil {
		t.Fatalf("status = %+v", status.Status)
	}
	if !status.AutomaticRehearsalsEnabled || status.RehearsalIntervalHours != 24 {
		t.Fatalf("policy fields = %+v", status)
	}
}

func TestRecoveryStatusShowsExactBackupAndOffsiteRestoreEvidence(t *testing.T) {
	f := newRecoveryFixture(t)
	index, err := metadata.NewBackupIndex(f.db)
	if err != nil {
		t.Fatal(err)
	}
	f.app.BackupIndex = index
	f.app.Config.OffsiteTarget = "s3:bucket/backups"
	created := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	uploaded := created.Add(time.Minute)
	remoteRestore := created.Add(2 * time.Minute)
	if err := index.TrackOffsiteBackup(f.app.Config.OffsiteTarget, "account", f.backup, created); err != nil {
		t.Fatal(err)
	}
	if err := index.MarkOffsiteUploaded(f.app.Config.OffsiteTarget, "account", f.backup, uploaded); err != nil {
		t.Fatal(err)
	}
	if err := index.MarkOffsiteRestoreVerified(f.app.Config.OffsiteTarget, "account", f.backup, remoteRestore); err != nil {
		t.Fatal(err)
	}
	status := f.status(t)
	if status.Offsite.State != "verified" || status.Offsite.UploadedAt == nil || !status.Offsite.UploadedAt.Equal(uploaded) {
		t.Fatalf("offsite upload evidence = %+v", status.Offsite)
	}
	if status.Offsite.RestoreVerifiedAt == nil || !status.Offsite.RestoreVerifiedAt.Equal(remoteRestore) {
		t.Fatalf("offsite restore evidence = %+v", status.Offsite)
	}
	if status.LastBackup == nil || status.LastBackup.VerifiedAt.IsZero() {
		t.Fatalf("last successful backup lacks validation time: %+v", status.LastBackup)
	}
}

func TestRecoveryStatusWithoutBackups(t *testing.T) {
	f := newRecoveryFixture(t)
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	if status := f.status(t); status.Confidence != recovery.ConfidenceNoBackup {
		t.Fatalf("confidence = %s", status.Confidence)
	}
}

func TestPassingRehearsalIsRecordedAndVerifiesRecovery(t *testing.T) {
	f := newRecoveryFixture(t)
	if err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	status := f.status(t)
	if status.Confidence != recovery.ConfidenceUnverified || status.ConfidenceLevel != recovery.EvidenceArchive {
		t.Fatalf("confidence = %s, reasons = %v", status.Confidence, status.Reasons)
	}
	passed := status.LastPassed
	if passed == nil || passed.Backup != f.backup || passed.Trigger != recovery.TriggerManual || passed.Level != recovery.LevelArchive || passed.Outcome != recovery.OutcomePassed {
		t.Fatalf("last passed = %+v", passed)
	}
	if !strings.Contains(passed.LevelDescription, "not yet rehearsed") {
		t.Fatalf("level description overclaims: %q", passed.LevelDescription)
	}
	if len(status.Checks) != 7 || status.Checks[5].Status != "not_tested" || status.Checks[6].Status != "not_tested" || status.Checks[0].Status != "pass" || status.Checks[1].Status != "not_tested" || status.Checks[2].Status != "not_tested" || status.Checks[3].Status != "not_tested" {
		t.Fatalf("archive rehearsal overstates recovery evidence: %+v", status.Checks)
	}
	if len(status.History) != 1 {
		t.Fatalf("history = %d", len(status.History))
	}
	phases := map[string]bool{}
	for _, phase := range status.History[0].Phases {
		phases[phase.Name] = true
	}
	if !phases["verify"] || !phases["extract"] || !phases["validate"] || status.History[0].FilesRestored != 1 {
		t.Fatalf("recorded rehearsal = %+v", status.History[0])
	}
	// The backup is not encrypted, so the current key is not proven.
	if status.EncryptionKey != "unproven" {
		t.Fatalf("encryption key = %s", status.EncryptionKey)
	}
}

func TestApplicationRecoveryProofRaisesRehearsalLevel(t *testing.T) {
	f := newRecoveryFixture(t)
	proof := filepath.Join(recoveryProofDir(t), "recovery-proof")
	if err := os.WriteFile(proof, []byte("#!/bin/sh\n[ -d \"$2/site/public\" ] && [ -f \"$2/site/public/index.html\" ]\n"), 0700); err != nil {
		t.Fatal(err)
	}
	f.app.Config.RecoveryProofCommand = proof
	if err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	status := f.status(t)
	if status.LastPassed == nil || status.LastPassed.Level != recovery.LevelApplication || !strings.Contains(status.LastPassed.LevelDescription, "database import") {
		t.Fatalf("application proof status = %+v", status.LastPassed)
	}
	if status.Confidence != recovery.ConfidenceDegraded || status.ConfidenceLevel != recovery.EvidenceApplication || status.Checks[1].Status != "pass" || status.Checks[2].Status != "pass" || status.Checks[3].Status != "not_tested" {
		t.Fatalf("application proof without synthetic transaction overstates confidence: %+v", status.Status)
	}
	phases := map[string]bool{}
	for _, phase := range status.History[0].Phases {
		phases[phase.Name] = true
	}
	if !phases["application-proof"] {
		t.Fatalf("application proof phase missing: %+v", status.History[0].Phases)
	}
}

func TestRecoveryProofCommandGetsMinimalEnvironmentAndDoesNotPersistOutput(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("recovery proof commands must be run as the unprivileged service identity")
	}
	t.Setenv("STEPANEL_SESSION_SECRET", "parent-session-secret-test-value")
	t.Setenv("STEPANEL_BACKUP_ENCRYPTION_KEY", "parent-backup-secret-test-value")
	t.Setenv("STEPANEL_AUDIT_KEY", "parent-audit-secret-test-value")
	stage := t.TempDir()
	proof := filepath.Join(recoveryProofDir(t), "proof")
	script := "#!/bin/sh\nprintf '%s\\n%s\\n%s\\n%s\\n%s\\n' \\\n  \"${STEPANEL_SESSION_SECRET-unset}\" \\\n  \"${STEPANEL_BACKUP_ENCRYPTION_KEY-unset}\" \\\n  \"${STEPANEL_AUDIT_KEY-unset}\" \\\n  \"$STEPANEL_RECOVERY_PROOF_SITE\" \\\n  \"$STEPANEL_RECOVERY_PROOF_STAGE\" > \"$2/proof-env\"\nprintf 'child-private-output-marker\\n' >&2\nexit 1\n"
	if err := os.WriteFile(proof, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	err := runRecoveryProofCommand(context.Background(), proof, "shop", stage)
	if err == nil {
		t.Fatal("failing proof command succeeded")
	}
	if strings.Contains(err.Error(), "child-private-output-marker") || strings.Contains(err.Error(), "parent-") {
		t.Fatalf("proof output or parent secret leaked through error: %v", err)
	}
	data, readErr := os.ReadFile(filepath.Join(stage, "proof-env"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	want := "unset\nunset\nunset\nshop\n" + stage + "\n"
	if string(data) != want {
		t.Fatalf("proof environment = %q, want %q", data, want)
	}
}

func TestRecoveryProofCommandRefusesRootExecution(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to verify proof execution is refused")
	}
	err := runRecoveryProofCommand(context.Background(), "/bin/true", "shop", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "unprivileged StePanel service account") {
		t.Fatalf("root proof execution error = %v", err)
	}
}

func TestFailedApplicationProofIsRecordedAsAttemptWithoutOverclaimingLevel(t *testing.T) {
	f := newRecoveryFixture(t)
	proof := filepath.Join(recoveryProofDir(t), "recovery-proof-fail")
	if err := os.WriteFile(proof, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	f.app.Config.RecoveryProofCommand = proof
	if err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"}); err == nil {
		t.Fatal("failing application proof passed")
	}
	latest, err := f.app.Recovery.Latest(context.Background(), "account")
	if err != nil || latest == nil {
		t.Fatalf("latest rehearsal = %+v, %v", latest, err)
	}
	if !latest.ApplicationProofAttempted || latest.Level != recovery.LevelArchive || latest.Outcome != recovery.OutcomeFailed {
		t.Fatalf("failed proof evidence overclaims or omits attempt: %+v", latest)
	}
	proofs, err := f.app.Recovery.LatestApplicationProofs(context.Background())
	if err != nil || len(proofs) != 0 {
		t.Fatalf("failed proof remains advertised as passing: %v, %v", proofs, err)
	}
}

func TestUnsignedBackupDoesNotClaimApplicationRecovery(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")
	created, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}
	f := newRecoveryFixture(t)
	f.app.Config.BackupRoot, f.app.Config.BackupSigningKey, f.backup = backupRoot, "", filepath.Base(created.Path)
	if err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	status := f.status(t)
	if status.Confidence != recovery.ConfidenceUnverified || status.ConfidenceLevel != recovery.EvidenceArchive || status.LastBackup.Integrity != "unsigned" || !strings.Contains(strings.Join(status.Reasons, " "), "not signed") {
		t.Fatalf("status = %+v", status.Status)
	}
}

func TestFailingRehearsalIsRecordedAndReported(t *testing.T) {
	f := newRecoveryFixture(t)
	// Corrupt the archive after it was signed: the rehearsal must fail and
	// the failure must reach the recovery status, not only the job log.
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	corrupted := false
	for _, entry := range entries {
		if strings.Contains(entry.Name(), "manifest") || entry.IsDir() {
			continue
		}
		if err := os.WriteFile(filepath.Join(f.dir, entry.Name()), []byte("not the archive"), 0600); err != nil {
			t.Fatal(err)
		}
		corrupted = true
	}
	if !corrupted {
		t.Fatal("no archive file found to corrupt")
	}
	if err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"}); err == nil {
		t.Fatal("rehearsal of a corrupted archive passed")
	}
	latest, err := f.app.Recovery.Latest(context.Background(), "account")
	if err != nil || latest == nil || latest.Outcome != recovery.OutcomeFailed || latest.Error == "" {
		t.Fatalf("latest = %+v, %v", latest, err)
	}
	if latest.DurationMS < 0 || latest.FinishedAt.Before(latest.StartedAt) {
		t.Fatalf("timing = %+v", latest)
	}
}

func TestFailedRehearsalOverridesEarlierPass(t *testing.T) {
	f := newRecoveryFixture(t)
	if err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Recovery.Record(context.Background(), recovery.Rehearsal{Site: "account", Backup: f.backup, Trigger: recovery.TriggerScheduled, Level: recovery.LevelArchive, Outcome: recovery.OutcomeFailed, StartedAt: time.Now().Add(time.Second), FinishedAt: time.Now().Add(2 * time.Second), Error: "extract verified backup: unexpected EOF"}); err != nil {
		t.Fatal(err)
	}
	status := f.status(t)
	if status.Confidence != recovery.ConfidenceFailing || !strings.Contains(strings.Join(status.Reasons, " "), "unexpected EOF") {
		t.Fatalf("status = %+v", status.Status)
	}
	if status.LastPassed == nil {
		t.Fatal("earlier pass should still be reported for context")
	}
}

func TestCancelledRehearsalIsNotRecordedAsRecoveryFailure(t *testing.T) {
	f := newRecoveryFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := f.rehearse(t, ctx, durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if latest, err := f.app.Recovery.Latest(context.Background(), "account"); err != nil || latest != nil {
		t.Fatalf("cancelled rehearsal was recorded: %+v %v", latest, err)
	}
}

func TestRehearsalThatCannotBeRecordedFails(t *testing.T) {
	f := newRecoveryFixture(t)
	if _, err := f.db.Exec(`DROP TABLE recovery_rehearsals`); err != nil {
		t.Fatal(err)
	}
	err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"})
	if err == nil || !strings.Contains(err.Error(), "could not be recorded") {
		t.Fatalf("err = %v, want recording failure", err)
	}
}

func TestScheduledBackupEnqueuesRehearsalOncePerInterval(t *testing.T) {
	f := newRecoveryFixture(t)
	ctx := context.Background()
	f.app.maybeEnqueueScheduledRehearsal(ctx, "account", f.backup)
	jobs := f.app.Jobs.List(10)
	if len(jobs) != 1 || jobs[0].Kind != "backup.rehearsal" {
		t.Fatalf("jobs = %+v", jobs)
	}
	var request durableBackupRehearsalRequest
	if err := json.Unmarshal(jobs[0].Payload, &request); err != nil {
		t.Fatal(err)
	}
	if !request.Scheduled || request.Actor != "scheduler" || request.Backup != f.backup {
		t.Fatalf("scheduled request = %+v", request)
	}

	// The scheduler actor has no account; scheduled rehearsals must still be
	// authorized and are recorded as scheduled.
	if err := f.rehearse(t, ctx, request); err != nil {
		t.Fatal(err)
	}
	latest, _ := f.app.Recovery.Latest(ctx, "account")
	if latest == nil || latest.Trigger != recovery.TriggerScheduled {
		t.Fatalf("latest = %+v", latest)
	}

	// A second scheduled backup within the interval does not queue another.
	f.app.maybeEnqueueScheduledRehearsal(ctx, "account", "a-newer-backup")
	if jobs := f.app.Jobs.List(10); len(jobs) != 1 {
		t.Fatalf("rehearsal re-queued within interval: %d jobs", len(jobs))
	}
}

func TestAutomaticRehearsalsCanBeDisabled(t *testing.T) {
	f := newRecoveryFixture(t)
	f.app.Config.RehearsalIntervalHours = 0
	f.app.maybeEnqueueScheduledRehearsal(context.Background(), "account", f.backup)
	if jobs := f.app.Jobs.List(10); len(jobs) != 0 {
		t.Fatalf("rehearsal queued while disabled: %+v", jobs)
	}
	if status := f.status(t); status.AutomaticRehearsalsEnabled {
		t.Fatal("status reports automatic rehearsals while disabled")
	}
}

func TestRehearsalIntervalConfig(t *testing.T) {
	t.Setenv("STEPANEL_REHEARSAL_INTERVAL_HOURS", "0")
	if got := LoadConfig().RehearsalIntervalHours; got != 0 {
		t.Fatalf("interval = %d, want 0 (disabled)", got)
	}
	t.Setenv("STEPANEL_REHEARSAL_INTERVAL_HOURS", "not-a-number")
	if got := LoadConfig().RehearsalIntervalHours; got != 24 {
		t.Fatalf("interval = %d, want default 24", got)
	}
}

// A request naming another site's backup is refused from the unverified
// manifest, with the same answer as a failed verification, before the
// expensive strict verification runs.
func TestBackupVerifyRefusesAnotherSitesBackupLikeAFailedVerification(t *testing.T) {
	f := newRecoveryFixture(t)
	if got := claimedBackupSite(f.dir); got != "account" {
		t.Fatalf("claimed backup site = %q, want account", got)
	}
	if got := claimedBackupSite(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Fatalf("claimed site of a missing backup = %q, want empty", got)
	}
	for _, site := range []string{"other", "account"} {
		body := strings.NewReader(`{"backup":"` + f.backup + `","site":"` + site + `"}`)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/backups/verify", body)
		request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
		f.app.backupVerify(recorder, request)
		want := http.StatusOK
		if site == "other" {
			want = http.StatusUnprocessableEntity
		}
		if recorder.Code != want {
			t.Fatalf("verify %s backup as site %s = %d %q, want %d", f.backup, site, recorder.Code, recorder.Body.String(), want)
		}
	}
}

// A committed offsite restore must not be reported as a retryable failure when
// only its evidence write fails: a retry would restore production again.
func TestOffsiteRestoreEvidenceFailureIsAWarningNotAFailure(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	index, err := metadata.NewBackupIndex(db)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{OffsiteTarget: "s3:bucket/backups"}, BackupIndex: index}
	var ok BackupRestoreResult
	if err := index.TrackOffsiteBackup(app.Config.OffsiteTarget, "site", "backup.tar.gz", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	app.recordOffsiteRestoreEvidence("site", "backup.tar.gz", &ok)
	if len(ok.Warnings) != 0 {
		t.Fatalf("successful evidence write produced warnings: %v", ok.Warnings)
	}
	db.Close()
	var failed BackupRestoreResult
	app.recordOffsiteRestoreEvidence("site", "backup.tar.gz", &failed)
	if len(failed.Warnings) != 1 || !strings.Contains(failed.Warnings[0], "Restore completed") {
		t.Fatalf("evidence write failure not reported as a warning: %+v", failed)
	}
}

// Installation progress distinguishes a full application restore test from
// an archive-only check, so fleet readiness cannot count the latter as a
// proven restore.
func TestInstallationProgressCountsOnlyApplicationRestoreTests(t *testing.T) {
	f := newRecoveryFixture(t)
	progress := func() installationProgressResponse {
		t.Helper()
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/install/progress", nil)
		request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
		f.app.installationProgress(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("progress = %d %s", response.Code, response.Body.String())
		}
		var decoded installationProgressResponse
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	if err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	if got := progress(); got.SiteCount != 1 || got.RehearsedSiteCount != 1 || got.ApplicationTestedSiteCount != 0 {
		t.Fatalf("after an archive-only rehearsal: %+v, want 1 site, 1 rehearsed, 0 application-tested", got)
	}
	proof := filepath.Join(recoveryProofDir(t), "recovery-proof")
	if err := os.WriteFile(proof, []byte("#!/bin/sh\n[ -f \"$2/site/public/index.html\" ]\n"), 0700); err != nil {
		t.Fatal(err)
	}
	f.app.Config.RecoveryProofCommand = proof
	if err := f.rehearse(t, context.Background(), durableBackupRehearsalRequest{Site: "account", Backup: f.backup, Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	if got := progress(); got.ApplicationTestedSiteCount != 1 {
		t.Fatalf("after an application restore test: %+v, want 1 application-tested", got)
	}
	// A backup created after the successful restore must not inherit that
	// restore evidence, even though each individual result is valid.
	writeTestFile(t, filepath.Join(f.app.Config.WebRoot, "sites", "account", "public", "index.html"), "newer backup")
	newest, err := CreateSiteBackup(f.app.Config, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}
	got := progress()
	if got.SiteCount != 1 || len(got.RecoverySites) != 1 || got.RecoverySites[0].LatestBackup != filepath.Base(newest.Path) || got.RecoverySites[0].ApplicationRestoreBackup != f.backup || got.RecoverySites[0].LatestBackupRestorePassed {
		t.Fatalf("recovery snapshot attributed an older restore to the newest backup: %+v", got)
	}
}

// The first-run checklist reads administrator MFA from installation
// progress; it must follow the configured sign-in, not a default.
func TestInstallationProgressReportsAdministratorMFA(t *testing.T) {
	f := newRecoveryFixture(t)
	for _, enabled := range []bool{false, true} {
		f.app.Auth.Enabled, f.app.Auth.TOTPEnabled = true, enabled
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/install/progress", nil)
		request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
		f.app.installationProgress(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("progress = %d %s", response.Code, response.Body.String())
		}
		var decoded installationProgressResponse
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.AdministratorMFAEnabled != enabled {
			t.Fatalf("administrator_mfa_enabled = %v, want %v", decoded.AdministratorMFAEnabled, enabled)
		}
	}
}
