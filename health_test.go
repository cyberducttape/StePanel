package stepanel

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLivezOnlyReportsProcessLiveness(t *testing.T) {
	app := &App{}
	response := httptest.NewRecorder()
	app.livez(response, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", response.Code)
	}
}

func TestReadyzFailsWhenRecoveryIsUnresolved(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{
		Config: Config{ImportRoot: filepath.Join(root, "imports"), BackupRoot: filepath.Join(root, "backups"), JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(root, "sites", ".stepanel-recovery"), MinFreeBytes: 1},
		Jobs:   NewJobs(),
	}
	app.recovery.set(errors.New("recovery transaction requires operator action"))
	response := httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "recovery_state") {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestReadyzChecksPersistentCapacity(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{Config: Config{ImportRoot: filepath.Join(root, "imports"), BackupRoot: filepath.Join(root, "backups"), JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(root, "sites", ".stepanel-recovery"), MinFreeBytes: 1}, Jobs: NewJobs()}
	response := httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	app.Config.BackupRoot = filepath.Join(root, "missing")
	response = httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestReadyzFailsWhenDurableCapacityLedgerIsMissing(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	db, err := openControlPlaneDB(filepath.Join(root, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jobs := newJobsWithDB(db)
	if _, err := db.Exec(`DROP TABLE capacity_reservations`); err != nil {
		t.Fatal(err)
	}
	app := &App{
		Config: Config{ImportRoot: filepath.Join(root, "imports"), BackupRoot: filepath.Join(root, "backups"), JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(root, "sites", ".stepanel-recovery"), MinFreeBytes: 1},
		Jobs:   jobs,
	}
	response := httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"capacity_ledger":{"ready":false`) {
		t.Fatalf("readyz status = %d, body = %s", response.Code, response.Body.String())
	}
	if check := operationalChecks(app.Config, jobs)["capacity_ledger"]; check.Ready || !strings.Contains(check.Detail, "schema is incomplete") {
		t.Fatalf("operational capacity ledger check = %#v; want an explicit unavailable state", check)
	}
}

func TestCapacityLedgerReadinessRejectsIncompleteSchema(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DROP TABLE capacity_reservations;
		CREATE TABLE capacity_reservations (reservation_id TEXT PRIMARY KEY, bytes INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	check, err := newJobsWithDB(db).ReadinessStatus()
	if err != nil {
		t.Fatalf("readiness database query failed unexpectedly: %v", err)
	}
	if check.Ready || !strings.Contains(check.Detail, "schema is incomplete") {
		t.Fatalf("capacity ledger readiness = %#v; want incomplete-schema failure", check)
	}
}

func TestReadyzAllowsFreshRequiredOffsiteInstallBeforeFirstBackup(t *testing.T) {
	previousProbe := probeOffsiteRemote
	probeOffsiteRemote = func(string) error { return nil }
	t.Cleanup(func() { probeOffsiteRemote = previousProbe; resetOffsiteProbeCache() })
	resetOffsiteProbeCache()
	root := t.TempDir()
	imports, backups, sites := filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")
	for _, path := range []string{imports, backups, sites} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{Config: Config{
		ImportRoot: imports, BackupRoot: backups, JobState: filepath.Join(root, "jobs.json"),
		RecoveryRoot: filepath.Join(sites, ".stepanel-recovery"), MinFreeBytes: 1,
		RequireOffsiteBackup: true, OffsiteTarget: "s3:bucket/stepanel",
	}, Jobs: NewJobs()}
	var response *httptest.ResponseRecorder
	deadline := time.Now().Add(time.Second)
	for {
		response = httptest.NewRecorder()
		app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if response.Code == http.StatusOK && strings.Contains(response.Body.String(), "remote target write/read/delete verified") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fresh required-offsite readiness status = %d, body = %s", response.Code, response.Body.String())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadyzDoesNotBlockOnOffsiteProbe(t *testing.T) {
	previousProbe := probeOffsiteRemote
	probeStarted := make(chan struct{})
	probeRelease := make(chan struct{})
	probeOffsiteRemote = func(string) error {
		close(probeStarted)
		<-probeRelease
		return nil
	}
	t.Cleanup(func() {
		select {
		case <-probeRelease:
		default:
			close(probeRelease)
		}
		probeOffsiteRemote = previousProbe
		resetOffsiteProbeCache()
	})
	resetOffsiteProbeCache()
	root := t.TempDir()
	imports, backups, sites := filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")
	for _, path := range []string{imports, backups, sites} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{Config: Config{
		ImportRoot: imports, BackupRoot: backups, JobState: filepath.Join(root, "jobs.json"),
		RecoveryRoot: filepath.Join(sites, ".stepanel-recovery"), MinFreeBytes: 1,
		RequireOffsiteBackup: true, OffsiteTarget: "s3:bucket/stepanel",
	}, Jobs: NewJobs()}

	started := time.Now()
	response := httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("readyz blocked for %s on a remote probe", elapsed)
	}
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "probe is in progress") {
		t.Fatalf("pending offsite readiness = %d, body = %s", response.Code, response.Body.String())
	}
	select {
	case <-probeStarted:
	case <-time.After(time.Second):
		t.Fatal("offsite probe did not start asynchronously")
	}
	close(probeRelease)
	deadline := time.Now().Add(time.Second)
	for {
		response = httptest.NewRecorder()
		app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if response.Code == http.StatusOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("offsite readiness did not recover: status=%d body=%s", response.Code, response.Body.String())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadyzIncludesRootBrokerInProduction(t *testing.T) {
	t.Setenv("STEPANEL_ROOT_BROKER_SOCKET", "")
	t.Setenv("STEPANEL_LAB_ROOT_BROKER_SOCKET", "")
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{Config: Config{Production: true, ImportRoot: filepath.Join(root, "imports"), BackupRoot: filepath.Join(root, "backups"), JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(root, "sites", ".stepanel-recovery"), MinFreeBytes: 1}, Jobs: NewJobs()}
	response := httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"root_broker":{"ready":false`) {
		t.Fatalf("production readiness did not fail closed on broker health: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestReadyzRequiresFreshCompatibleExternalWorker(t *testing.T) {
	root := t.TempDir()
	imports, backups, sites := filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")
	for _, path := range []string{imports, backups, sites} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	db, err := openControlPlaneDB(filepath.Join(root, "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jobs := newJobsWithDB(db, 1)
	cfg := Config{WorkerMode: "external", ImportRoot: imports, BackupRoot: backups, JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(sites, ".stepanel-recovery"), MinFreeBytes: 1}
	app := &App{Config: cfg, Jobs: jobs}
	response := httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "durable_worker") {
		t.Fatalf("dead worker readiness status = %d, body = %s", response.Code, response.Body.String())
	}
	if err := jobs.publishWorkerHeartbeat("worker-test", "host-test", 123, time.Now().UTC(), durableWorkerJobKinds, nil); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"durable_worker":{"ready":true`) {
		t.Fatalf("live worker readiness status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestOperationalHealthReportsMissingRequiredOffsiteBackup(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{Config: Config{ImportRoot: filepath.Join(root, "imports"), BackupRoot: filepath.Join(root, "backups"), JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(root, "sites", ".stepanel-recovery"), MinFreeBytes: 1, RequireOffsiteBackup: true}, Jobs: NewJobs()}
	response := httptest.NewRecorder()
	app.operationalHealth(response, httptest.NewRequest(http.MethodGet, "/api/health/operational", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"offsite_backup":{"ready":false,"state":"unavailable"`) || !strings.Contains(response.Body.String(), `"ok":false`) || !strings.Contains(response.Body.String(), `"operational":false`) {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestOffsiteBackupReadinessUsesLifecycleStates(t *testing.T) {
	tests := []struct {
		name       string
		capability Capability
		want       string
	}{
		{name: "ready", capability: Capability{Mode: CapabilityRemote}, want: ReadinessReady},
		{name: "first workload pending", capability: Capability{Mode: CapabilityDegraded, Reason: "remote target verified; no successful backup recorded"}, want: ReadinessPendingFirstWorkload},
		{name: "restore proof pending", capability: Capability{Mode: CapabilityDegraded, Reason: "no offsite restore recorded"}, want: ReadinessDegraded},
		{name: "history unavailable", capability: Capability{Mode: CapabilityDegraded, Reason: "backup recoverability history is unavailable"}, want: ReadinessUnavailable},
		{name: "remote failure", capability: Capability{Mode: CapabilityLocal, Reason: "remote access was not verified: credentials rejected"}, want: ReadinessFailed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := offsiteBackupReadinessState(test.capability); got != test.want {
				t.Fatalf("offsiteBackupReadinessState() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestOperationalHealthDoesNotTreatConfiguredOffsiteTargetAsVerified(t *testing.T) {
	previousProbe := probeOffsiteRemote
	probeOffsiteRemote = func(string) error { return errors.New("remote credentials rejected") }
	t.Cleanup(func() { probeOffsiteRemote = previousProbe })
	resetOffsiteProbeCache()
	t.Cleanup(resetOffsiteProbeCache)
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{Config: Config{ImportRoot: filepath.Join(root, "imports"), BackupRoot: filepath.Join(root, "backups"), JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(root, "sites", ".stepanel-recovery"), MinFreeBytes: 1, RequireOffsiteBackup: true, OffsiteTarget: "s3:bucket/stepanel"}, Jobs: NewJobs()}
	response := httptest.NewRecorder()
	app.operationalHealth(response, httptest.NewRequest(http.MethodGet, "/api/health/operational", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"offsite_backup":{"ready":false`) || !strings.Contains(response.Body.String(), "locally_validated") {
		t.Fatalf("offsite operational state = %d %s", response.Code, response.Body.String())
	}
}

func TestOperationalHealthReportsDurableDeadLetters(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	db, err := openControlPlaneDB(filepath.Join(root, "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jobs := newJobsWithDB(db, 1)
	item := &Job{ID: "dead-letter-test", Kind: "test", State: "dead-letter", User: "site", StartedAt: time.Now().UTC(), Error: "operator review required"}
	jobs.items[item.ID] = item
	if err := jobs.persistLocked(); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{ImportRoot: filepath.Join(root, "imports"), BackupRoot: filepath.Join(root, "backups"), JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(root, "sites", ".stepanel-recovery"), MinFreeBytes: 1}, Jobs: jobs}
	response := httptest.NewRecorder()
	app.operationalHealth(response, httptest.NewRequest(http.MethodGet, "/api/health/operational", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "dead_letter_jobs") || !strings.Contains(response.Body.String(), `"ok":false`) {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestReadyzRemainsAvailableWithDurableDeadLetters(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{filepath.Join(root, "imports"), filepath.Join(root, "backups"), filepath.Join(root, "sites")} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	db, err := openControlPlaneDB(filepath.Join(root, "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jobs := newJobsWithDB(db, 1)
	item := &Job{ID: "readyz-dead-letter-test", Kind: "test", State: "dead-letter", User: "site", StartedAt: time.Now().UTC(), Error: "operator review required"}
	jobs.items[item.ID] = item
	if err := jobs.persistLocked(); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{ImportRoot: filepath.Join(root, "imports"), BackupRoot: filepath.Join(root, "backups"), JobState: filepath.Join(root, "jobs.json"), RecoveryRoot: filepath.Join(root, "sites", ".stepanel-recovery"), MinFreeBytes: 1}, Jobs: jobs}
	response := httptest.NewRecorder()
	app.readyz(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"ready":true`) {
		t.Fatalf("readyz status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestRestoreCapacityChecksDestinationFilesystem(t *testing.T) {
	root := t.TempDir()
	imports := filepath.Join(root, "imports")
	if err := os.MkdirAll(imports, 0750); err != nil {
		t.Fatal(err)
	}
	cfg := Config{ImportRoot: imports, WebRoot: filepath.Join(root, "web"), MinFreeBytes: 1}
	var ledger capacityLedger
	err := ledger.check(cfg, "WPress restore", archiveUploadDemands(cfg, 1))
	if err == nil {
		t.Fatal("missing destination filesystem passed restore capacity check")
	}
}

func TestRestoreCPMoveCapacityAccountsForExpandedCopies(t *testing.T) {
	root := t.TempDir()
	imports := filepath.Join(root, "imports")
	sites := filepath.Join(root, "web", "sites")
	for _, path := range []string{imports, sites} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	overflow := &App{Config: Config{ImportRoot: imports, WebRoot: filepath.Join(root, "web"), MinFreeBytes: ^uint64(0)}}
	if err := overflow.checkCPMoveCapacity(34<<30, 0, false); err == nil || !strings.Contains(err.Error(), "capacity estimate overflow") {
		t.Fatalf("overflow capacity check error = %v", err)
	}
	short := &App{Config: Config{ImportRoot: imports, WebRoot: filepath.Join(root, "web"), MinFreeBytes: 1 << 50}}
	if err := short.checkCPMoveCapacity(34<<30, 0, false); err == nil || !strings.Contains(err.Error(), "required for this cpmove") {
		t.Fatalf("insufficient capacity check error = %v", err)
	}
}

func TestCPMoveCapacityReservesDatabaseGrowthOnlyForLocalRestores(t *testing.T) {
	root := t.TempDir()
	imports := filepath.Join(root, "imports")
	data := filepath.Join(root, "mysql")
	for _, path := range []string{imports, filepath.Join(root, "web", "sites"), data} {
		if err := os.MkdirAll(path, 0750); err != nil {
			t.Fatal(err)
		}
	}
	const dumps = 1 << 55 // twice this exceeds any test filesystem
	app := &App{Config: Config{ImportRoot: imports, WebRoot: filepath.Join(root, "web"), DBDataDir: data}}
	if err := app.checkCPMoveCapacity(0, dumps, false); err != nil {
		t.Fatalf("files-only restore was charged for database growth: %v", err)
	}
	if err := app.checkCPMoveCapacity(0, dumps, true); err == nil || !strings.Contains(err.Error(), "required for this cpmove") {
		t.Fatalf("database restore capacity error = %v", err)
	}
	remote := &App{Config: Config{ImportRoot: imports, WebRoot: filepath.Join(root, "web"), DBHost: "db.internal"}}
	if err := remote.checkCPMoveCapacity(0, dumps, true); err != nil {
		t.Fatalf("a remote database server's disk is not local capacity: %v", err)
	}
	if err := app.checkCPMoveCapacity(0, -1, true); err == nil {
		t.Fatal("negative database estimate was accepted")
	}
}

func TestLoadConfigAppliesCapacityLimits(t *testing.T) {
	t.Setenv("STEPANEL_MAX_UPLOAD_BYTES", "1048576")
	t.Setenv("STEPANEL_MAX_ARCHIVE_ENTRIES", "500")
	t.Setenv("STEPANEL_MAX_CONCURRENT_JOBS", "4")
	cfg := LoadConfig()
	if cfg.MaxUpload != 1048576 || cfg.MaxEntries != 500 || cfg.MaxConcurrentJobs != 4 {
		t.Fatalf("capacity config = upload %d, entries %d, jobs %d", cfg.MaxUpload, cfg.MaxEntries, cfg.MaxConcurrentJobs)
	}
}

// TestRecoveryErrorIsSynchronized exercises concurrent persistence failures
// and readiness reads; run with -race to detect unsynchronized access.
func TestRecoveryErrorIsSynchronized(t *testing.T) {
	app := &App{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			app.LogPersistenceFailure("save_test", errors.New("disk full"), "concurrency test")
		}
	}()
	for i := 0; i < 100; i++ {
		_ = app.recovery.get()
	}
	<-done
	if app.recovery.get() == nil {
		t.Fatal("recovery error was not recorded")
	}
}
