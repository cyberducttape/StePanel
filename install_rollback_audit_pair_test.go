package stepanel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// auditPairFixture is an upgrade whose candidate changed the database and both
// audit continuity files before failing.
type auditPairFixture struct {
	dir, db, audit, txn string
}

func newAuditPairFixture(t *testing.T) auditPairFixture {
	t.Helper()
	dir := t.TempDir()
	f := auditPairFixture{dir: dir, db: filepath.Join(dir, "stepanel-control.db"), audit: filepath.Join(dir, "audit.jsonl"), txn: t.TempDir()}
	for path, content := range map[string]string{f.db: "old db", f.audit: "old log\n", f.audit + ".state": "old state\n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

const auditPairCandidate = `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'new db' > "$DB"
printf 'new log\n' > "$AUDIT"
printf 'new state\n' > "$AUDIT.state"
`

func (f auditPairFixture) assertOriginal(t *testing.T) {
	t.Helper()
	for path, want := range map[string]string{f.db: "old db", f.audit: "old log\n", f.audit + ".state": "old state\n"} {
		if got := readOrMissing(t, path); got != want {
			t.Fatalf("%s = %q, want %q", filepath.Base(path), got, want)
		}
	}
}

// assertCandidateEvidence requires exactly one preserved audit pair and that it
// is the candidate's, never a mixed pair captured on a resumed run.
func (f auditPairFixture) assertCandidateEvidence(t *testing.T) {
	t.Helper()
	matches, err := filepath.Glob(f.audit + ".failed-upgrade-*")
	if err != nil {
		t.Fatal(err)
	}
	var logs []string
	for _, path := range matches {
		if !strings.HasSuffix(path, ".state") {
			logs = append(logs, path)
		}
	}
	if len(logs) != 1 {
		t.Fatalf("want one preserved candidate audit pair, got %v", matches)
	}
	if got := readOrMissing(t, logs[0]); got != "new log\n" {
		t.Fatalf("preserved candidate log = %q", got)
	}
	if got := readOrMissing(t, logs[0]+".state"); got != "new state\n" {
		t.Fatalf("preserved candidate state = %q", got)
	}
}

func (f auditPairFixture) resume(t *testing.T) string {
	t.Helper()
	output, err := runControlPlaneTxn(t, f.db, f.txn, `control_plane_txn_resume "$TXN"`)
	if err != nil {
		t.Fatalf("resumed recovery failed: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(f.txn, "control-plane", "audit-restore")); !os.IsNotExist(err) {
		t.Fatalf("audit restore progress record survived a completed recovery: %v", err)
	}
	return output
}

// Each injected failure must leave the transaction active and must never
// report the pair restored; a resumed recovery from a fresh shell then
// restores every original byte and keeps the candidate pair intact.
func TestInstallRollbackAuditPairFailuresResumeToOriginalBytes(t *testing.T) {
	cases := map[string]struct {
		inject     string
		activeMix  bool // whether the active pair may be mixed after the failure
		activeKept bool // whether the active pair must still be the candidate's
	}{
		"second staging copy": {
			inject:     `cp() { if [[ ${3:-} == "$TXN/control-plane/audit.state" && ${4:-} == */.stepanel-audit-rollback.* ]]; then return 1; fi; command cp "$@"; }`,
			activeKept: true,
		},
		"second rename": {
			inject:    `mv() { if [[ ${4:-} == "$AUDIT.state" ]]; then return 1; fi; command mv "$@"; }`,
			activeMix: true,
		},
		"interrupted between publications": {
			inject:    `mv() { if [[ ${4:-} == "$AUDIT.state" ]]; then exit 137; fi; command mv "$@"; }`,
			activeMix: true,
		},
		"audit state sync": {
			inject: `sync() { if [[ ${2:-} == "$AUDIT.state" ]]; then return 1; fi; command sync "$@"; }`,
		},
		"evidence sync": {
			inject:     `sync() { if [[ ${2:-} == "$AUDIT".failed-upgrade-*.state ]]; then return 1; fi; command sync "$@"; }`,
			activeKept: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newAuditPairFixture(t)
			output, err := runControlPlaneTxn(t, f.db, f.txn, auditPairCandidate+tc.inject+`
status=0
control_plane_txn_rollback || status=$?
printf 'status=%s active=%s\n' "$status" "$CONTROL_PLANE_TXN_ACTIVE"
`)
			if strings.Contains(output, "status=0") || (err == nil && !strings.Contains(output, "active=1")) {
				t.Fatalf("rollback did not fail and retain the transaction: %v\n%s", err, output)
			}
			if strings.Contains(output, "Restored the audit log and continuity state") {
				t.Fatalf("rollback certified the audit pair after a failure:\n%s", output)
			}
			if got := readOrMissing(t, f.db); got != "old db" {
				t.Fatalf("database = %q, want restored before the audit pair", got)
			}
			if tc.activeKept {
				if readOrMissing(t, f.audit) != "new log\n" || readOrMissing(t, f.audit+".state") != "new state\n" {
					t.Fatalf("active audit pair was changed before both files were staged")
				}
			}
			if tc.activeMix && readOrMissing(t, f.audit+".state") != "new state\n" {
				t.Fatalf("fault injection did not stop before the second publication")
			}
			f.resume(t)
			f.assertOriginal(t)
			if name != "evidence sync" {
				f.assertCandidateEvidence(t)
			}
			// A second resume is a no-op.
			f.resume(t)
			f.assertOriginal(t)
		})
	}
}

// A candidate-created audit state (absent before the upgrade) is an explicit
// removal; a failed removal is resumable like a failed rename.
func TestInstallRollbackAuditPairFailedRemovalResumes(t *testing.T) {
	f := newAuditPairFixture(t)
	if err := os.Remove(f.audit + ".state"); err != nil {
		t.Fatal(err)
	}
	output, err := runControlPlaneTxn(t, f.db, f.txn, auditPairCandidate+`
rm() { if [[ ${3:-} == "$AUDIT.state" ]]; then return 1; fi; command rm "$@"; }
control_plane_txn_rollback
`)
	if err == nil {
		t.Fatalf("rollback succeeded although the candidate audit state could not be removed:\n%s", output)
	}
	f.resume(t)
	if got := readOrMissing(t, f.audit); got != "old log\n" {
		t.Fatalf("audit log = %q", got)
	}
	if got := readOrMissing(t, f.audit+".state"); got != "<missing>" {
		t.Fatalf("candidate-created audit state remained: %q", got)
	}
}

func TestInstallRollbackLeavesUnchangedAuditPairAlone(t *testing.T) {
	f := newAuditPairFixture(t)
	output, err := runControlPlaneTxn(t, f.db, f.txn, `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'new db' > "$DB"
control_plane_txn_rollback
`)
	if err != nil {
		t.Fatalf("rollback failed: %v\n%s", err, output)
	}
	f.assertOriginal(t)
	if matches, _ := filepath.Glob(f.audit + ".failed-upgrade-*"); len(matches) != 0 {
		t.Fatalf("unchanged audit pair was preserved as candidate evidence: %v", matches)
	}
}

// The space preflight must count the audit pair, not only SQLite, and check
// each filesystem on its own. stat is overridden so the audit directory looks
// like a separate, nearly full volume.
func TestInstallTransactionSpaceCheckCountsAuditPairPerFilesystem(t *testing.T) {
	f := newAuditPairFixture(t)
	if err := os.WriteFile(f.audit, []byte(strings.Repeat("e", 64*1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	auditDir := t.TempDir()
	audit := filepath.Join(auditDir, "audit.jsonl")
	if err := os.Rename(f.audit, audit); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.audit+".state", audit+".state"); err != nil {
		t.Fatal(err)
	}
	output, err := runControlPlaneTxnEnv(t, f.db, f.txn, `
AUDIT_DIR=$(dirname -- "$AUDIT_FILE")
stat() {
  if [[ $1 == -c && $2 == %d && ${4:-} == "$AUDIT_DIR" ]]; then echo 9999; return 0; fi
  if [[ $1 == -f && ${5:-} == "$AUDIT_DIR" ]]; then echo '16 * 4096'; return 0; fi
  command stat "$@"
}
control_plane_txn_begin "$DB" "$TXN" "$AUDIT_FILE"
`, "AUDIT_FILE="+audit)
	if err == nil {
		t.Fatalf("snapshot accepted an audit volume without room for evidence and staging:\n%s", output)
	}
	if !strings.Contains(output, auditDir) {
		t.Fatalf("space failure did not name the audit filesystem:\n%s", output)
	}
	if _, statErr := os.Stat(filepath.Join(f.txn, "control-plane", "meta")); !os.IsNotExist(statErr) {
		t.Fatalf("transaction became active despite the failed space check")
	}
}
