package stepanel

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cyberducttape/StePanel/internal/audit"
	_ "modernc.org/sqlite"
)

// manifestFixture is an upgrade whose candidate changed every member of the
// control-plane file set (database, -wal, -shm, audit log and state).
type manifestFixture struct {
	dir, db, audit, txn string
}

var manifestOriginal = map[string]string{
	"stepanel-control.db":     "old db",
	"stepanel-control.db-wal": "old wal",
	"stepanel-control.db-shm": "old shm",
	"audit.jsonl":             "old log\n",
	"audit.jsonl.state":       "old state\n",
}

func newManifestFixture(t *testing.T) manifestFixture {
	t.Helper()
	dir := t.TempDir()
	f := manifestFixture{dir: dir, db: filepath.Join(dir, "stepanel-control.db"), audit: filepath.Join(dir, "audit.jsonl"), txn: t.TempDir()}
	for name, content := range manifestOriginal {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

const manifestCandidate = `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'new db' > "$DB"
printf 'new wal' > "$DB-wal"
printf 'new shm' > "$DB-shm"
printf 'new log\n' > "$AUDIT"
printf 'new state\n' > "$AUDIT.state"
`

// state captures every file in the data directory, so a refused recovery can
// be shown to have changed nothing.
func (f manifestFixture) state(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, entry := range entries {
		out[entry.Name()] = readOrMissing(t, filepath.Join(f.dir, entry.Name()))
	}
	return out
}

func (f manifestFixture) assertState(t *testing.T, want map[string]string) {
	t.Helper()
	got := f.state(t)
	if len(got) != len(want) {
		t.Fatalf("data directory = %v, want %v", keys(got), keys(want))
	}
	for name, content := range want {
		if got[name] != content {
			t.Fatalf("%s = %q, want %q", name, got[name], content)
		}
	}
}

func (f manifestFixture) assertOriginal(t *testing.T) {
	t.Helper()
	for name, want := range manifestOriginal {
		if got := readOrMissing(t, filepath.Join(f.dir, name)); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
}

// candidateDatabaseEvidence returns the single preserved candidate database
// set and fails unless it is the candidate's complete, unmixed file set.
func (f manifestFixture) assertCandidateDatabaseEvidence(t *testing.T) {
	t.Helper()
	matches, err := filepath.Glob(f.db + ".failed-upgrade-*")
	if err != nil {
		t.Fatal(err)
	}
	var mains []string
	for _, path := range matches {
		if !strings.HasSuffix(path, "-wal") && !strings.HasSuffix(path, "-shm") {
			mains = append(mains, path)
		}
	}
	if len(mains) != 1 {
		t.Fatalf("want one preserved candidate database set, got %v", matches)
	}
	for suffix, want := range map[string]string{"": "new db", "-wal": "new wal", "-shm": "new shm"} {
		if got := readOrMissing(t, mains[0]+suffix); got != want {
			t.Fatalf("preserved candidate database%s = %q, want %q", suffix, got, want)
		}
	}
}

func (f manifestFixture) resume(t *testing.T) string {
	t.Helper()
	output, err := runControlPlaneTxn(t, f.db, f.txn, `control_plane_txn_resume "$TXN"`)
	if err != nil {
		t.Fatalf("resumed recovery failed: %v\n%s", err, output)
	}
	for _, record := range []string{"db-restore", "audit-restore"} {
		if _, err := os.Stat(filepath.Join(f.txn, "control-plane", record)); !os.IsNotExist(err) {
			t.Fatalf("%s progress record survived a completed recovery: %v", record, err)
		}
	}
	return output
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

const rollbackStatus = `
status=0
control_plane_txn_rollback || status=$?
printf 'status=%s active=%s\n' "$status" "$CONTROL_PLANE_TXN_ACTIVE"
`

// A snapshot member lost or damaged after begin must be refused by both the
// direct rollback and a fresh-shell resume before any active file changes.
// Previously a missing member read as "absent before the upgrade": the
// candidate database was moved aside and nothing restored, or the active
// continuity state was deleted, and recovery reported success.
func TestInstallRollbackRefusesIncompleteSnapshot(t *testing.T) {
	cases := map[string]struct {
		damage string // shell run after the candidate, against $TXN/control-plane
		member string
	}{
		"missing database":      {damage: `rm "$TXN/control-plane/db"`, member: "member db"},
		"missing audit state":   {damage: `rm "$TXN/control-plane/audit.state"`, member: "member audit.state"},
		"missing WAL":           {damage: `rm "$TXN/control-plane/db-wal"`, member: "member db-wal"},
		"truncated database":    {damage: `: > "$TXN/control-plane/db"`, member: "member db has 0 size"},
		"altered audit log":     {damage: `printf 'odd log\n' > "$TXN/control-plane/audit"`, member: "member audit does not match"},
		"symlinked database":    {damage: `mv "$TXN/control-plane/db" "$TXN/real" && ln -s "$TXN/real" "$TXN/control-plane/db"`, member: "member db is missing or not a readable regular file"},
		"missing manifest":      {damage: `rm "$TXN/control-plane/meta"`, member: "manifest"},
		"unrecorded WAL member": {damage: `sed -i 's/^member.db-wal=.*/member.db-wal=absent/' "$TXN/control-plane/meta"`, member: "member db-wal was absent before the upgrade but a snapshot file exists"},
		"database flag":         {damage: `sed -i 's/^existed=1/existed=0/' "$TXN/control-plane/meta"`, member: "the database flag disagrees"},
	}
	for name, tc := range cases {
		for _, mode := range []string{"direct", "resume"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				f := newManifestFixture(t)
				// Unrelated evidence from an earlier failed upgrade stays untouched.
				if err := os.WriteFile(f.db+".failed-upgrade-20260101T000000.1", []byte("earlier"), 0o600); err != nil {
					t.Fatal(err)
				}
				setup := manifestCandidate + tc.damage + "\n"
				var output string
				var err error
				if mode == "direct" {
					output, err = runControlPlaneTxn(t, f.db, f.txn, setup+rollbackStatus)
					if !strings.Contains(output, "active=1") || strings.Contains(output, "status=0") {
						t.Fatalf("rollback accepted a damaged snapshot: %v\n%s", err, output)
					}
				} else {
					if output, err = runControlPlaneTxn(t, f.db, f.txn, setup); err != nil {
						t.Fatalf("setup failed: %v\n%s", err, output)
					}
					output, err = runControlPlaneTxn(t, f.db, f.txn, `control_plane_txn_resume "$TXN"`)
					if err == nil {
						t.Fatalf("resume accepted a damaged snapshot:\n%s", output)
					}
				}
				if !strings.Contains(output, tc.member) || !strings.Contains(output, "No active file was changed") {
					t.Fatalf("diagnostic does not name %q:\n%s", tc.member, output)
				}
				f.assertState(t, map[string]string{
					"stepanel-control.db": "new db", "stepanel-control.db-wal": "new wal", "stepanel-control.db-shm": "new shm",
					"audit.jsonl": "new log\n", "audit.jsonl.state": "new state\n",
					"stepanel-control.db.failed-upgrade-20260101T000000.1": "earlier",
				})
			})
		}
	}
}

// A transaction recorded before the manifest existed cannot prove its
// snapshot complete, so automatic recovery is refused with guidance.
func TestInstallResumeRefusesLegacyTransactionWithoutManifest(t *testing.T) {
	f := newManifestFixture(t)
	if output, err := runControlPlaneTxn(t, f.db, f.txn, manifestCandidate+`
printf 'db=%s\nexisted=1\naudit_log=%s\n' "$DB" "$AUDIT" > "$TXN/control-plane/meta"
`); err != nil {
		t.Fatalf("setup failed: %v\n%s", err, output)
	}
	output, err := runControlPlaneTxn(t, f.db, f.txn, `control_plane_txn_resume "$TXN"`)
	if err == nil || !strings.Contains(output, "automatic recovery is refused") || !strings.Contains(output, "restore the files by hand") {
		t.Fatalf("legacy transaction was not refused with guidance: %v\n%s", err, output)
	}
	if readOrMissing(t, f.db) != "new db" || readOrMissing(t, f.audit+".state") != "new state\n" {
		t.Fatal("refused legacy recovery changed active files")
	}
}

// Legitimate edge cases still recover: a zero-byte member, a member absent
// before the upgrade, and a stray sidecar without a database is refused at
// begin rather than recorded ambiguously.
func TestInstallRollbackManifestEdgeCases(t *testing.T) {
	t.Run("zero-byte state and absent WAL", func(t *testing.T) {
		f := newManifestFixture(t)
		if err := os.WriteFile(f.audit+".state", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.db + "-wal"); err != nil {
			t.Fatal(err)
		}
		if output, err := runControlPlaneTxn(t, f.db, f.txn, manifestCandidate); err != nil {
			t.Fatalf("setup failed: %v\n%s", err, output)
		}
		f.resume(t)
		if readOrMissing(t, f.audit+".state") != "" || readOrMissing(t, f.db+"-wal") != "<missing>" || readOrMissing(t, f.db) != "old db" {
			t.Fatalf("zero-byte or absent member was not restored exactly: state=%q wal=%q", readOrMissing(t, f.audit+".state"), readOrMissing(t, f.db+"-wal"))
		}
		f.resume(t) // repeated recovery is a no-op
		if readOrMissing(t, f.db) != "old db" {
			t.Fatal("repeated recovery changed the restored database")
		}
	})
	t.Run("first install through resume", func(t *testing.T) {
		dir := t.TempDir()
		f := manifestFixture{dir: dir, db: filepath.Join(dir, "stepanel-control.db"), audit: filepath.Join(dir, "audit.jsonl"), txn: t.TempDir()}
		if output, err := runControlPlaneTxn(t, f.db, f.txn, manifestCandidate); err != nil {
			t.Fatalf("setup failed: %v\n%s", err, output)
		}
		output := f.resume(t)
		for _, path := range []string{f.db, f.db + "-wal", f.db + "-shm", f.audit, f.audit + ".state"} {
			if readOrMissing(t, path) != "<missing>" {
				t.Fatalf("%s survived rollback of a first install:\n%s", filepath.Base(path), output)
			}
		}
		f.assertCandidateDatabaseEvidence(t)
	})
	t.Run("stray sidecar without database", func(t *testing.T) {
		dir := t.TempDir()
		db := filepath.Join(dir, "stepanel-control.db")
		if err := os.WriteFile(db+"-wal", []byte("stray"), 0o600); err != nil {
			t.Fatal(err)
		}
		output, err := runControlPlaneTxn(t, db, t.TempDir(), `control_plane_txn_begin "$DB" "$TXN"`)
		if err == nil || !strings.Contains(output, "without its database") {
			t.Fatalf("begin recorded a stray sidecar: %v\n%s", err, output)
		}
	})
}

// Every database durability failure must fail the rollback, keep the
// db-restore progress record and fail again on retry, even though the
// restored bytes already match; working storage then completes recovery with
// one coherent candidate evidence set. Previously a resume after a failed
// database sync returned success without calling sync at all.
func TestInstallRollbackDatabaseDurabilityFailuresAreRetried(t *testing.T) {
	cases := map[string]string{
		"restored database sync":  `sync() { if [[ ${2:-} == "$DB" ]]; then return 1; fi; command sync "$@"; }`,
		"restored WAL sync":       `sync() { if [[ ${2:-} == "$DB-wal" ]]; then return 1; fi; command sync "$@"; }`,
		"database directory sync": `sync() { if [[ ${2:-} == "$DIR" && -e "$TXN/control-plane/db-restore" ]] && grep -q phase=restoring "$TXN/control-plane/db-restore"; then return 1; fi; command sync "$@"; }`,
		"evidence directory sync": `sync() { if [[ ${2:-} == "$DIR" ]]; then return 1; fi; command sync "$@"; }`,
		"staged copy sync":        `sync() { if [[ ${2:-} == "$DIR"/.stepanel-db-rollback.* ]]; then return 1; fi; command sync "$@"; }`,
	}
	for name, inject := range cases {
		t.Run(name, func(t *testing.T) {
			f := newManifestFixture(t)
			output, _ := runControlPlaneTxn(t, f.db, f.txn, manifestCandidate+inject+rollbackStatus)
			if !strings.Contains(output, "active=1") || strings.Contains(output, "status=0") {
				t.Fatalf("rollback ignored a failed durability step:\n%s", output)
			}
			if _, err := os.Stat(filepath.Join(f.txn, "control-plane", "db-restore")); err != nil {
				t.Fatalf("db-restore progress record was not retained: %v\n%s", err, output)
			}
			// A second attempt with storage still failing must fail too.
			output, err := runControlPlaneTxn(t, f.db, f.txn, inject+`
control_plane_txn_resume "$TXN"`)
			if err == nil {
				t.Fatalf("retry succeeded while durability still fails:\n%s", output)
			}
			if strings.Contains(output, "Restored the control-plane database from before") {
				t.Fatalf("retry certified the database without durability:\n%s", output)
			}
			f.resume(t)
			f.assertOriginal(t)
			f.assertCandidateDatabaseEvidence(t)
			f.resume(t)
			f.assertOriginal(t)
			f.assertCandidateDatabaseEvidence(t)
		})
	}
}

// An interruption between the sidecar moves or during the restore copies
// resumes to the original bytes with a single, complete candidate evidence set;
// restored bytes are never preserved as candidate evidence.
func TestInstallRollbackDatabaseInterruptionsResume(t *testing.T) {
	cases := map[string]string{
		"between sidecar moves":    `mv() { if [[ ${4:-} == *.failed-upgrade-*-wal ]]; then exit 137; fi; command mv "$@"; }`,
		"after the last move":      `mv() { if [[ ${4:-} == *.failed-upgrade-*-shm ]]; then command mv "$@"; exit 137; fi; command mv "$@"; }`,
		"between restore renames":  `mv() { if [[ ${4:-} == "$DB-wal" ]]; then exit 137; fi; command mv "$@"; }`,
		"failed staging copy":      `cp() { if [[ ${3:-} == "$TXN/control-plane/db-shm" ]]; then return 1; fi; command cp "$@"; }`,
		"before the audit restore": `control_plane_txn_restore_audit_pair() { exit 137; }`,
	}
	for name, inject := range cases {
		t.Run(name, func(t *testing.T) {
			f := newManifestFixture(t)
			output, err := runControlPlaneTxn(t, f.db, f.txn, manifestCandidate+inject+rollbackStatus)
			if err == nil && !strings.Contains(output, "active=1") {
				t.Fatalf("interrupted rollback reported completion:\n%s", output)
			}
			f.resume(t)
			f.assertOriginal(t)
			f.assertCandidateDatabaseEvidence(t)
			f.resume(t)
			f.assertOriginal(t)
		})
	}
}

// A real SQLite database with committed data only in its WAL, and a real
// signed audit chain, come back readable and verifiable after the candidate
// migrated the database and appended audit events.
func TestInstallRollbackRestoresRealSQLiteWALAndAuditChain(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "stepanel-control.db")
	auditLog := filepath.Join(dir, "audit.jsonl")

	// Build a WAL file set whose last commit has not been checkpointed: copy
	// the files while the writer still holds them, as after an unclean stop.
	build := filepath.Join(t.TempDir(), "build.db")
	writer, err := sql.Open("sqlite", build)
	if err != nil {
		t.Fatal(err)
	}
	writer.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`PRAGMA journal_mode=WAL`, `PRAGMA wal_autocheckpoint=0`,
		`CREATE TABLE sites (name TEXT PRIMARY KEY)`, `INSERT INTO sites VALUES ('kept-in-wal')`,
	} {
		if _, err := writer.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(build + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(db+suffix, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(db + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("fixture has no committed WAL data: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	audit.TestSetKeyPath(filepath.Join(t.TempDir(), "absent.key"))
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	t.Setenv("STEPANEL_AUDIT_PREVIOUS_KEYS", "")
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 40))
	audit.TestResetPersistenceError()
	logger := audit.New(auditLog)
	for _, action := range []string{"before.one", "before.two"} {
		if err := logger.LogAs(context.Background(), "admin", action, "site-a", "pre-upgrade"); err != nil {
			t.Fatal(err)
		}
	}
	originalLog := readOrMissing(t, auditLog)

	txn := t.TempDir()
	if output, err := runControlPlaneTxn(t, db, txn, `control_plane_txn_begin "$DB" "$TXN" "$AUDIT"`); err != nil {
		t.Fatalf("begin failed: %v\n%s", err, output)
	}
	// The candidate migrates (checkpointing and removing the WAL) and audits.
	candidate, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := candidate.Exec(`CREATE TABLE candidate_schema (v INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := candidate.Close(); err != nil {
		t.Fatal(err)
	}
	if err := logger.LogAs(context.Background(), "admin", "candidate.event", "site-a", "post-upgrade"); err != nil {
		t.Fatal(err)
	}

	if output, err := runControlPlaneTxn(t, db, txn, `control_plane_txn_resume "$TXN"`); err != nil {
		t.Fatalf("recovery failed: %v\n%s", err, output)
	}
	restored, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var name string
	if err := restored.QueryRow(`SELECT name FROM sites`).Scan(&name); err != nil || name != "kept-in-wal" {
		t.Fatalf("committed WAL row after recovery = %q, %v", name, err)
	}
	var candidateTables int
	if err := restored.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'candidate_schema'`).Scan(&candidateTables); err != nil || candidateTables != 0 {
		t.Fatalf("candidate schema survived recovery: %d, %v", candidateTables, err)
	}
	if got := readOrMissing(t, auditLog); got != originalLog {
		t.Fatal("audit log was not restored to its pre-upgrade bytes")
	}
	if err := audit.Verify(auditLog); err != nil {
		t.Fatalf("restored audit chain does not verify: %v", err)
	}
}
