package stepanel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runControlPlaneTxn sources deploy/lib/control-plane-txn.sh and runs script
// with DB, TXN, and audit paths set, as install.sh does.
func runControlPlaneTxn(t *testing.T, db, txn, script string) (string, error) {
	t.Helper()
	lib, err := filepath.Abs("deploy/lib/control-plane-txn.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", "set -Eeuo pipefail\n. \"$LIB\"\n"+script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LIB=" + lib, "DB=" + db, "TXN=" + txn, "DIR=" + filepath.Dir(db), "AUDIT=" + filepath.Join(filepath.Dir(db), "audit.jsonl")}
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func readOrMissing(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "<missing>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func failedUpgradeCopies(t *testing.T, db string) []string {
	t.Helper()
	matches, err := filepath.Glob(db + ".failed-upgrade-*")
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// The candidate migrates the database, then fails its health check: rollback
// must restore the exact database file set the previous release left, and
// keep the candidate's files aside for diagnosis.
func TestInstallRollbackRestoresMigratedControlPlaneDatabase(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "stepanel-control.db")
	if err := os.WriteFile(db, []byte("schema v10"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db+"-wal", []byte("v10 wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := runControlPlaneTxn(t, db, t.TempDir(), `
control_plane_txn_begin "$DB" "$TXN"
printf 'schema v11' > "$DB"
printf 'v11 wal' > "$DB-wal"
printf 'v11 shm' > "$DB-shm"
control_plane_txn_rollback
`)
	if err != nil {
		t.Fatalf("rollback failed: %v\n%s", err, output)
	}
	if got := readOrMissing(t, db); got != "schema v10" {
		t.Fatalf("database = %q, want the pre-upgrade copy", got)
	}
	if got := readOrMissing(t, db+"-wal"); got != "v10 wal" {
		t.Fatalf("WAL = %q, want the pre-upgrade copy", got)
	}
	if got := readOrMissing(t, db+"-shm"); got != "<missing>" {
		t.Fatalf("candidate SHM file survived rollback: %q", got)
	}
	if info, err := os.Stat(db); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("restored database mode = %v, %v", info, err)
	}
	copies := failedUpgradeCopies(t, db)
	if len(copies) != 3 {
		t.Fatalf("candidate files kept aside = %v, want database, WAL and SHM", copies)
	}
	if !strings.Contains(output, "Restored the control-plane database") {
		t.Fatalf("rollback did not report the restore:\n%s", output)
	}
}

// A first install that fails leaves no database behind, as before it ran.
func TestInstallRollbackRemovesDatabaseCreatedByFailedFirstInstall(t *testing.T) {
	db := filepath.Join(t.TempDir(), "stepanel-control.db")
	if output, err := runControlPlaneTxn(t, db, t.TempDir(), `
control_plane_txn_begin "$DB" "$TXN"
printf 'fresh' > "$DB"
control_plane_txn_rollback
`); err != nil {
		t.Fatalf("rollback failed: %v\n%s", err, output)
	}
	if got := readOrMissing(t, db); got != "<missing>" {
		t.Fatalf("database created by the failed install remained: %q", got)
	}
}

// A failure before the candidate ever started leaves the database alone and
// makes no secret-bearing copy of it.
func TestInstallRollbackLeavesUntouchedDatabaseAlone(t *testing.T) {
	db := filepath.Join(t.TempDir(), "stepanel-control.db")
	if err := os.WriteFile(db, []byte("schema v10"), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := runControlPlaneTxn(t, db, t.TempDir(), `
control_plane_txn_begin "$DB" "$TXN"
control_plane_txn_rollback
`); err != nil {
		t.Fatalf("rollback failed: %v\n%s", err, output)
	}
	if got := readOrMissing(t, db); got != "schema v10" {
		t.Fatalf("database = %q", got)
	}
	if copies := failedUpgradeCopies(t, db); len(copies) != 0 {
		t.Fatalf("unchanged database was copied aside: %v", copies)
	}
}

func TestInstallCommitKeepsCandidateDatabase(t *testing.T) {
	db := filepath.Join(t.TempDir(), "stepanel-control.db")
	if err := os.WriteFile(db, []byte("schema v10"), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := runControlPlaneTxn(t, db, t.TempDir(), `
control_plane_txn_begin "$DB" "$TXN"
printf 'schema v11' > "$DB"
control_plane_txn_commit
control_plane_txn_rollback
`); err != nil {
		t.Fatalf("commit failed: %v\n%s", err, output)
	}
	if got := readOrMissing(t, db); got != "schema v11" {
		t.Fatalf("committed database = %q, want the candidate's", got)
	}
}

// A candidate can append signed audit events while its control-plane database
// still contains the pre-upgrade audit outbox. Rollback must restore the log
// and continuity state with SQLite, while retaining the candidate pair for
// diagnosis instead of making the old outbox append into the newer chain.
func TestInstallRollbackRestoresAuditLogAndContinuityStateTogether(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "stepanel-control.db")
	auditLog := filepath.Join(dir, "audit.jsonl")
	if err := os.WriteFile(db, []byte("schema v10 with pending audit outbox"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditLog, []byte("previous signed event\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditLog+".state", []byte("previous signed state\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := runControlPlaneTxn(t, db, t.TempDir(), `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'schema v11 and old outbox restored later' > "$DB"
printf 'candidate event whose sequence follows the pre-upgrade chain\n' >> "$AUDIT"
printf 'candidate continuity state\n' > "$AUDIT.state"
control_plane_txn_rollback
`)
	if err != nil {
		t.Fatalf("rollback failed: %v\n%s", err, output)
	}
	if got := readOrMissing(t, auditLog); got != "previous signed event\n" {
		t.Fatalf("restored audit log = %q, want pre-upgrade chain", got)
	}
	if got := readOrMissing(t, auditLog+".state"); got != "previous signed state\n" {
		t.Fatalf("restored audit state = %q, want pre-upgrade continuity state", got)
	}
	if got := readOrMissing(t, db); got != "schema v10 with pending audit outbox" {
		t.Fatalf("database = %q, want pre-upgrade outbox snapshot", got)
	}
	archives, err := filepath.Glob(auditLog + ".failed-upgrade-*")
	if err != nil {
		t.Fatal(err)
	}
	var archivedLog string
	for _, path := range archives {
		if strings.HasSuffix(path, ".state") {
			continue
		}
		if got := readOrMissing(t, path); strings.Contains(got, "candidate event") {
			archivedLog = path
			break
		}
	}
	if archivedLog == "" || readOrMissing(t, archivedLog+".state") != "candidate continuity state\n" {
		t.Fatalf("candidate audit evidence was not retained as a log/state pair: %v", archives)
	}
	if !strings.Contains(output, "Restored the audit log and continuity state") {
		t.Fatalf("rollback did not report audit restoration:\n%s", output)
	}
}

func TestInstallRollbackStagesAuditPairBeforePublishingAndCanRetry(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "stepanel-control.db")
	auditLog := filepath.Join(dir, "audit.jsonl")
	if err := os.WriteFile(db, []byte("previous database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditLog, []byte("previous log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditLog+".state", []byte("previous state\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := runControlPlaneTxn(t, db, t.TempDir(), `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'candidate database' > "$DB"
printf 'candidate log\n' > "$AUDIT"
printf 'candidate state\n' > "$AUDIT.state"
cp() {
  if [[ ${3:-} == "$TXN/control-plane/audit.state" ]]; then return 42; fi
  command cp "$@"
}
if control_plane_txn_rollback; then
  echo 'injected second audit snapshot staging failure unexpectedly succeeded' >&2
  exit 1
fi
[[ $(cat "$AUDIT") == 'candidate log' ]]
[[ $(cat "$AUDIT.state") == 'candidate state' ]]
unset -f cp
control_plane_txn_rollback
`)
	if err != nil {
		t.Fatalf("rollback did not preserve and then restore the pair: %v\n%s", err, output)
	}
	if got := readOrMissing(t, auditLog); got != "previous log\n" {
		t.Fatalf("audit log after retry = %q", got)
	}
	if got := readOrMissing(t, auditLog+".state"); got != "previous state\n" {
		t.Fatalf("audit state after retry = %q", got)
	}
}

func TestInstallRollbackCompletesAuditPairAfterSecondPublishFailure(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "stepanel-control.db")
	auditLog := filepath.Join(dir, "audit.jsonl")
	for path, body := range map[string]string{db: "previous database", auditLog: "previous log\n", auditLog + ".state": "previous state\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output, err := runControlPlaneTxn(t, db, t.TempDir(), `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'candidate database' > "$DB"
printf 'candidate log\n' > "$AUDIT"
printf 'candidate state\n' > "$AUDIT.state"
mv() {
  if [[ ${4:-} == "$AUDIT.state" && ${3:-} == *'.stepanel-audit-rollback.'* ]]; then return 42; fi
  command mv "$@"
}
if control_plane_txn_rollback; then
  echo 'injected second audit publication failure unexpectedly succeeded' >&2
  exit 1
fi
[[ $(cat "$AUDIT") == 'candidate log' ]]
[[ $(cat "$AUDIT.state") == 'candidate state' ]]
unset -f mv
control_plane_txn_rollback
`)
	if err != nil {
		t.Fatalf("rollback did not complete after publication failure: %v\n%s", err, output)
	}
	if got := readOrMissing(t, auditLog); got != "previous log\n" {
		t.Fatalf("audit log after retry = %q", got)
	}
	if got := readOrMissing(t, auditLog+".state"); got != "previous state\n" {
		t.Fatalf("audit state after retry = %q", got)
	}
}

func TestInstallRollbackRemovesAuditFilesCreatedByFailedFirstInstall(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "stepanel-control.db")
	auditLog := filepath.Join(dir, "audit.jsonl")
	output, err := runControlPlaneTxn(t, db, t.TempDir(), `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'fresh database' > "$DB"
printf 'candidate event\n' > "$AUDIT"
printf 'candidate state\n' > "$AUDIT.state"
control_plane_txn_rollback
`)
	if err != nil {
		t.Fatalf("rollback failed: %v\n%s", err, output)
	}
	if got := readOrMissing(t, auditLog); got != "<missing>" {
		t.Fatalf("audit log created by failed first install remained: %q", got)
	}
	if got := readOrMissing(t, auditLog+".state"); got != "<missing>" {
		t.Fatalf("audit state created by failed first install remained: %q", got)
	}
}

func TestInstallRollbackRefusesSymlinkedAuditFileAndRetainsSnapshot(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "stepanel-control.db")
	auditLog := filepath.Join(dir, "audit.jsonl")
	foreign := filepath.Join(dir, "foreign-audit.jsonl")
	txn := t.TempDir()
	if err := os.WriteFile(db, []byte("previous database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditLog, []byte("previous audit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditLog+".state", []byte("previous state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(foreign, []byte("operator-owned audit destination"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := runControlPlaneTxn(t, db, txn, `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'candidate database' > "$DB"
rm -f -- "$AUDIT"
ln -s "$DIR/foreign-audit.jsonl" "$AUDIT"
control_plane_txn_rollback
`)
	if err == nil {
		t.Fatalf("rollback accepted a replacement symlink:\n%s", output)
	}
	if got := readOrMissing(t, db); got != "previous database" {
		t.Fatalf("database = %q, want restored pre-upgrade value", got)
	}
	if info, statErr := os.Lstat(auditLog); statErr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("replacement audit symlink was unexpectedly changed: info=%v err=%v", info, statErr)
	}
	if got := readOrMissing(t, foreign); got != "operator-owned audit destination" {
		t.Fatalf("foreign audit target = %q, want untouched", got)
	}
	if got := readOrMissing(t, filepath.Join(txn, "control-plane", "audit")); got != "previous audit" {
		t.Fatalf("retained audit snapshot = %q, want previous audit", got)
	}
}

func TestInstallTransactionRefusesSymlinkedDatabase(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "stepanel-control.db")
	if err := os.Symlink(filepath.Join(dir, "elsewhere.db"), db); err != nil {
		t.Fatal(err)
	}
	if output, err := runControlPlaneTxn(t, db, t.TempDir(), `control_plane_txn_begin "$DB" "$TXN"`); err == nil {
		t.Fatalf("snapshot of a symlinked database accepted:\n%s", output)
	}
}

// install.sh takes the snapshot after stopping every StePanel process and
// rolls it back after stopping the candidate.
func TestInstallScriptWiresControlPlaneTransaction(t *testing.T) {
	script, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	stop := strings.Index(text, "install_stop_services_quiescent stepanel.service stepanel-worker.service stepanel-root-broker.service")
	begin := strings.Index(text, `control_plane_txn_begin "$DATA_DIR/stepanel-control.db" "$INSTALL_TXN"`)
	auditSnapshot := -1
	if begin >= 0 {
		auditSnapshot = strings.Index(text[begin:], `"$DATA_DIR/audit.jsonl"`)
	}
	start := strings.Index(text, `install_service_activation_start "$APP_USER" "$APP_DIR" "$APP_DIR/stepanel"`)
	if stop < 0 || begin < 0 || auditSnapshot < 0 || start < 0 || !(stop < begin && begin+auditSnapshot < start) {
		t.Fatal("install.sh must snapshot the control-plane database and audit pair after stopping services and before starting the candidate")
	}
	appDirSetup := strings.Index(text, `install -d -m 0755 "$APP_DIR"`)
	appCtlPreflight := strings.Index(text, "install_preflight_appctl_task_inventory \\")
	appCtlCandidate := -1
	if appCtlPreflight >= 0 {
		candidateOffset := strings.Index(text[appCtlPreflight:], `"$ROOT_DIR/deploy/integrations/stepanel-appctl"`)
		if candidateOffset >= 0 {
			appCtlCandidate = appCtlPreflight + candidateOffset
		}
	}
	if appDirSetup < 0 || appCtlPreflight < 0 || appCtlCandidate < appCtlPreflight || appDirSetup >= appCtlPreflight {
		t.Fatal("install.sh must keep the panel WorkingDirectory traversable before an early preflight can trigger rollback")
	}
	// rollback_install lives in deploy/lib/install-rollback.sh; install.sh
	// must source it before installing it as the ERR and EXIT trap.
	sourced := strings.Index(text, `. "$ROOT_DIR/deploy/lib/install-rollback.sh"`)
	trap := strings.Index(text, "trap rollback_install ERR EXIT")
	if sourced < 0 || trap < 0 || sourced > trap {
		t.Fatal("install.sh must source deploy/lib/install-rollback.sh before trapping rollback_install")
	}
	library, err := os.ReadFile("deploy/lib/install-rollback.sh")
	if err != nil {
		t.Fatal(err)
	}
	rollback := string(library)
	rollback = rollback[strings.Index(rollback, "rollback_install() {"):]
	rollback = rollback[:strings.Index(rollback, "\n}\n")]
	stopCandidate := strings.Index(rollback, "for unit in stepanel.service stepanel-worker.service stepanel-root-broker.service")
	restore := strings.Index(rollback, "control_plane_txn_rollback")
	startBroker := strings.Index(rollback, "systemctl start stepanel-root-broker.service")
	startPanel := strings.Index(rollback, "systemctl start stepanel.service")
	startWorker := strings.Index(rollback, "systemctl start stepanel-worker.service")
	if stopCandidate < 0 || restore < 0 || startBroker < 0 || startPanel < 0 || startWorker < 0 || !(stopCandidate < restore && restore < startBroker && startBroker < startPanel && startPanel < startWorker) {
		t.Fatal("rollback_install must stop all database users, restore the database, then start the broker, panel and worker in order")
	}
	for _, assertion := range []string{"load_state == not-found", "systemctl stop \"$unit\"", "systemctl is-active \"$unit\"", "refusing to replace the control-plane database", "INSTALL_TXN_PRESERVE=1"} {
		if !strings.Contains(rollback, assertion) {
			t.Errorf("rollback_install does not enforce %q before restoring the control-plane database", assertion)
		}
	}
	if strings.Contains(rollback, "systemctl restart stepanel.service") || strings.Contains(rollback, "systemctl restart stepanel-worker.service") {
		t.Fatal("rollback_install must not restart the worker while the panel's Wants= activation may still be pending")
	}
	if !strings.Contains(rollback, "rollback_ready != 1") {
		t.Fatal("rollback_install must verify readiness after restoring active StePanel services")
	}
	if !strings.Contains(text, "control_plane_txn_commit") {
		t.Fatal("install.sh never commits the control-plane transaction")
	}
}

func TestInstallerRollbackRestoresCapturedWebServiceState(t *testing.T) {
	lib, err := filepath.Abs("deploy/lib/install-service-state.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := `
set -Eeuo pipefail
declare -A mock_active mock_enabled
mock_active[apache2]=active
mock_enabled[apache2]=enabled
mock_active[caddy]=inactive
mock_enabled[caddy]=disabled
mock_active[dovecot]=inactive
mock_enabled[dovecot]=enabled
mock_active[exim4]=inactive
mock_enabled[exim4]=not-found
systemctl() {
  local action=$1 service=$2
  case $action in
    is-active) printf '%s\n' "${mock_active[$service]:-inactive}" ;;
    is-enabled) printf '%s\n' "${mock_enabled[$service]:-not-found}" ;;
    enable) mock_enabled[$service]=enabled ;;
    disable) mock_enabled[$service]=disabled ;;
    start) mock_active[$service]=active ;;
    stop) mock_active[$service]=inactive ;;
    *) return 64 ;;
  esac
}
. "$LIB"
install_capture_service_state apache2
install_capture_service_state caddy
install_capture_service_state dovecot
install_capture_service_state exim4
# Model takeover plus package post-install activation of the selected server.
mock_active[apache2]=inactive
mock_enabled[apache2]=disabled
mock_active[caddy]=active
mock_enabled[caddy]=enabled
mock_active[dovecot]=active
mock_active[exim4]=active
mock_enabled[exim4]=enabled
install_restore_service_state apache2
install_restore_service_state caddy
install_restore_service_state dovecot
install_restore_service_state exim4
[[ ${mock_active[apache2]} == active && ${mock_enabled[apache2]} == enabled ]] || { declare -p mock_active mock_enabled; exit 1; }
[[ ${mock_active[caddy]} == inactive && ${mock_enabled[caddy]} == disabled ]] || { declare -p mock_active mock_enabled; exit 1; }
[[ ${mock_active[dovecot]} == inactive && ${mock_enabled[dovecot]} == enabled ]] || { declare -p mock_active mock_enabled; exit 1; }
[[ ${mock_active[exim4]} == inactive && ${mock_enabled[exim4]} == disabled ]] || { declare -p mock_active mock_enabled; exit 1; }
`
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "LIB="+lib)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restore previous service states: %v\n%s", err, output)
	}

	installer, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(installer)
	library, err := os.ReadFile("deploy/lib/install-rollback.sh")
	if err != nil {
		t.Fatal(err)
	}
	rollbackSource := string(library)
	rollbackStart := strings.Index(rollbackSource, "rollback_install() {")
	if rollbackStart < 0 {
		t.Fatal("could not locate installer rollback function")
	}
	rollbackEnd := strings.Index(rollbackSource[rollbackStart:], "\n}\n")
	if rollbackEnd < 0 {
		t.Fatal("could not locate installer rollback function")
	}
	rollback := rollbackSource[rollbackStart : rollbackStart+rollbackEnd]
	if !strings.Contains(text, `install_capture_service_state "$web_service"`) || !strings.Contains(rollback, `install_restore_service_state "$host_service"`) {
		t.Fatal("installer must capture host service state before mutation and restore it on pre-commit failure")
	}
	if !strings.Contains(rollback, "HOST_SERVICE_RESTORE_FAILURES") || !strings.Contains(rollback, "pre-install web/mail/core service active-enabled state restored") {
		t.Fatal("rollback journal must make web-service restoration failures visible")
	}
	caddyMigration := strings.Index(rollback, `migrate-legacy --defer-stopped`)
	serviceRestore := strings.Index(rollback, `install_restore_service_state "$host_service"`)
	caddyVerify := strings.Index(rollback, `stepanel-caddy-vhostctl" verify-views`)
	if caddyMigration < 0 || serviceRestore < 0 || caddyVerify < 0 || !(caddyMigration < serviceRestore && serviceRestore < caddyVerify) {
		t.Fatal("Caddy rollback must stage legacy migration while stopped, restore host service state, then verify live managed views")
	}
}

func TestPanelServicesStartAfterRootBroker(t *testing.T) {
	for _, path := range []string{"deploy/stepanel.service", "deploy/stepanel-worker.service"} {
		unit, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(unit), "After=") || !strings.Contains(string(unit), "stepanel-root-broker.service") {
			t.Errorf("%s must order startup after the root broker", path)
		}
		if !strings.Contains(string(unit), "ExecStartPre=/usr/local/sbin/stepanel-root health") {
			t.Errorf("%s must verify the root broker socket before starting", path)
		}
	}
	script, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	brokerStart := strings.Index(text, "systemctl enable --now stepanel-root-broker.service")
	brokerProbe := strings.Index(text, "/usr/local/sbin/stepanel-root health")
	panelStart := strings.Index(text, `install_service_activation_start "$APP_USER" "$APP_DIR" "$APP_DIR/stepanel"`)
	if brokerStart < 0 || brokerProbe < 0 || panelStart < 0 || !(brokerStart < brokerProbe && brokerProbe < panelStart) {
		t.Fatal("installer must wait for an accepting root-broker socket before starting panel and worker")
	}
	if !strings.Contains(text, "root broker did not become ready; the panel and worker were not started") {
		t.Fatal("broker readiness failure must explain that panel startup was withheld")
	}
	if !strings.Contains(text, "did not start on its first attempt; waiting briefly for systemd recovery") {
		t.Fatal("installer must allow a bounded systemd restart before failing the broker readiness gate")
	}
}

func TestUpgradeSmokeWaitsForReadinessAfterRollback(t *testing.T) {
	script, err := os.ReadFile("deploy/lab/upgrade-smoke.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	rollbackCheck := strings.Index(text, "ready_after_rollback=0")
	if rollbackCheck < 0 {
		t.Fatal("upgrade smoke does not track post-rollback readiness")
	}
	deadline := strings.Index(text[rollbackCheck:], "for _ in {1..30}; do")
	if deadline < 0 || !strings.Contains(text[rollbackCheck:], "The previous release did not become ready after installer rollback.") {
		t.Fatal("upgrade smoke must wait for bounded readiness convergence after the rollback before declaring failure")
	}
}

func TestUpgradeSmokeReviewsFailedCandidateBeforeLegacyReinstall(t *testing.T) {
	data, err := os.ReadFile("deploy/lab/upgrade-smoke.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	start := strings.Index(text, `if [[ -n "$broken_root" ]]; then`)
	end := strings.Index(text[start:], "# Undo the committed upgrade")
	if start < 0 || end < 0 {
		t.Fatal("rollback exercise missing")
	}
	block := text[start : start+end]
	integrity := strings.Index(block, `restore-control-plane "$control_db" --dry-run`)
	review := strings.Index(block, `install acknowledge-recovery`)
	for _, assertion := range []string{`assert_populated_upgrade_fixture`, `ready_after_rollback != 1`, `broken candidate never reached the database`, `failed candidate did not record its recovery requirement`, `broken candidate incorrectly committed`} {
		pos := strings.Index(block, assertion)
		if pos < 0 || review < pos {
			t.Fatalf("recovery acknowledgement must follow %q", assertion)
		}
	}
	if integrity < 0 || review < integrity {
		t.Fatal("recovery acknowledged before integrity verification")
	}
}
