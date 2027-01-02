package stepanel

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// failTxnSync makes the transaction directory's sync fail, optionally only
// while a progress record matches a pattern.
func failTxnSync(record, pattern string) string {
	condition := ""
	if record != "" {
		condition = fmt.Sprintf(` && grep -qs -- '%s' "$TXN/control-plane/%s"`, pattern, record)
	}
	return `
sync() { if [[ ${2:-} == "$TXN/control-plane" ]]` + condition + `; then return 1; fi; command sync "$@"; }
`
}

// A progress record can be visible although its directory sync failed. No
// retry may change an active file, or report success, until that sync works.
func TestInstallRollbackNeverTrustsAnUnpublishedProgressRecord(t *testing.T) {
	auditOnly := `
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
printf 'new log\n' > "$AUDIT"
printf 'new state\n' > "$AUDIT.state"
`
	failRename := func(record string) string {
		return `
mv() { if [[ ${4:-} == "$TXN/control-plane/` + record + `" ]]; then return 1; fi; command mv "$@"; }
`
	}
	// The sync after a record is unlinked: no record exists, but one was written.
	failClearance := func(record string) string {
		return `
rm() { command rm "$@"; if [[ ${3:-} == "$TXN/control-plane/` + record + `" ]]; then : > "$TXN/cleared"; fi; }
sync() { if [[ ${2:-} == "$TXN/control-plane" && -e "$TXN/cleared" ]]; then return 1; fi; command sync "$@"; }
`
	}
	for name, test := range map[string]struct{ candidate, inject string }{
		"database record before rename":    {manifestCandidate, failRename("db-restore")},
		"database moving record":           {manifestCandidate, failTxnSync("db-restore", "phase=moving")},
		"database restoring record":        {manifestCandidate, failTxnSync("db-restore", "phase=restoring")},
		"database record clearance":        {manifestCandidate, failClearance("db-restore")},
		"audit record before rename":       {auditOnly, failRename("audit-restore")},
		"audit record":                     {auditOnly, failTxnSync("audit-restore", "aside=")},
		"audit record clearance":           {auditOnly, failClearance("audit-restore")},
		"audit record after database work": {manifestCandidate, failTxnSync("audit-restore", "aside=")},
	} {
		t.Run(name, func(t *testing.T) {
			f := newManifestFixture(t)
			output, _ := runControlPlaneTxn(t, f.db, f.txn, test.candidate+test.inject+rollbackStatus)
			if !strings.Contains(output, "status=1 active=1") {
				t.Fatalf("rollback ignored the failed publication:\n%s", output)
			}
			stopped := f.state(t)
			beforeRename := strings.Contains(name, "before rename")
			for attempt := 0; attempt < 2; attempt++ {
				output, err := runControlPlaneTxn(t, f.db, f.txn, test.inject+`control_plane_txn_resume "$TXN"`)
				if err == nil {
					t.Fatalf("retry %d succeeded while publication still fails:\n%s", attempt, output)
				}
				if !beforeRename { // each audit attempt before publication keeps its own evidence copy
					f.assertState(t, stopped)
				}
			}
			if beforeRename {
				for file := range manifestOriginal {
					if got := readOrMissing(t, filepath.Join(f.dir, file)); got != stopped[file] {
						t.Fatalf("%s changed without a published record: %q", file, got)
					}
				}
			}
			f.resume(t)
			f.assertOriginal(t)
			if test.candidate == manifestCandidate {
				f.assertCandidateDatabaseEvidence(t)
			}
		})
	}
}

// Damaged progress records are refused before anything changes.
func TestInstallRollbackRefusesMalformedProgressRecords(t *testing.T) {
	const stamp = ".failed-upgrade-20270101T000000.000000001"
	for name, write := range map[string]string{
		"database without phase":      `printf 'aside=%s\n' "$DB` + stamp + `" > "$R/db-restore"`,
		"database extra line":         `printf 'aside=%s\nphase=moving\nphase=restoring\n' "$DB` + stamp + `" > "$R/db-restore"`,
		"database unknown phase":      `printf 'aside=%s\nphase=done\n' "$DB` + stamp + `" > "$R/db-restore"`,
		"database foreign evidence":   `printf 'aside=/elsewhere` + stamp + `\nphase=moving\n' > "$R/db-restore"`,
		"database malformed evidence": `printf 'aside=%s.failed-upgrade-x/../y\nphase=moving\n' "$DB" > "$R/db-restore"`,
		"database symlink":            `ln -s /nonexistent "$R/db-restore"`,
		"audit empty":                 `: > "$R/audit-restore"`,
		"audit foreign evidence":      `printf 'aside=%s\n' "$DB` + stamp + `" > "$R/audit-restore"`,
		"audit directory":             `mkdir "$R/audit-restore"`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newManifestFixture(t)
			if output, err := runControlPlaneTxn(t, f.db, f.txn, manifestCandidate+`R="$TXN/control-plane"; `+write); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			before := f.state(t)
			output, err := runControlPlaneTxn(t, f.db, f.txn, `control_plane_txn_resume "$TXN"`)
			if err == nil || !strings.Contains(output, "unreadable; refusing to continue") {
				t.Fatalf("malformed record accepted: %v\n%s", err, output)
			}
			f.assertState(t, before)
		})
	}
}

// Stop the rollback, or fail it, at every single file operation in turn. A
// fresh shell must always finish with the original files and one complete
// candidate database; a failed operation must never be reported as success.
func TestInstallRollbackSurvivesAStopAtEveryFileOperation(t *testing.T) {
	const wrap = `
step() {
  local command=$1; shift
  calls=$((calls + 1))
  if (( calls == STOP )); then
    case $MODE in
      before) exit 137 ;;
      after) command "$command" "$@"; exit 137 ;;
      fail) echo "INJECTED"; return 1 ;;
    esac
  fi
  command "$command" "$@"
}
calls=0
for name in mv cp rm sync chmod; do eval "$name() { step $name \"\$@\"; }"; done
`
	const changeModes = `chmod 0400 "$DB" "$AUDIT.state"
`
	total := regexp.MustCompile(`calls=(\d+)`)
	for _, mode := range []string{"before", "after", "fail"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			for stop := 1; ; stop++ {
				f := newManifestFixture(t)
				env := []string{fmt.Sprintf("STOP=%d", stop), "MODE=" + mode}
				output, _ := runControlPlaneTxnEnv(t, f.db, f.txn, manifestCandidate+changeModes+wrap+rollbackStatus+`printf 'calls=%s\n' "$calls"`, env...)
				completed := strings.Contains(output, "status=0")
				if completed && strings.Contains(output, "INJECTED") {
					t.Fatalf("operation %d failed but rollback succeeded:\n%s", stop, output)
				}
				if !completed {
					f.resume(t)
				}
				f.assertOriginal(t)
				f.assertCandidateDatabaseEvidence(t)
				for name := range manifestOriginal {
					if info, err := os.Stat(filepath.Join(f.dir, name)); err != nil || info.Mode().Perm() != 0o600 {
						t.Fatalf("operation %d: %s mode = %v, %v", stop, name, info, err)
					}
				}
				if completed {
					if stop < 30 {
						t.Fatalf("only %s operations were swept", total.FindString(output))
					}
					return
				}
			}
		})
	}
}

// A candidate that changed only access metadata leaves the previous release
// unable to write. Rollback repairs it in place, without candidate evidence.
func TestInstallRollbackRestoresAccessMetadata(t *testing.T) {
	begin := `control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
`
	legacy := `sed -i -e 's/^format=4$/format=2/' -e '/^access\./d' "$TXN/control-plane/meta"
`
	for name, script := range map[string]string{
		"every member":    begin + `chmod 0400 "$DB" "$DB-wal" "$DB-shm" "$AUDIT" "$AUDIT.state"`,
		"wider mode":      begin + `chmod 0666 "$DB-wal"`,
		"legacy manifest": begin + legacy + `chmod 0400 "$DB" "$AUDIT"`,
		"format 3 manifest": begin + `sed -i -e 's/^format=4$/format=3/' -e '/^access\./s/ [^ ]*$//' "$TXN/control-plane/meta"
chmod 0400 "$DB" "$AUDIT"`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newManifestFixture(t)
			const failing = `
sync() { if [[ ${2:-} == "$DB" ]]; then return 1; fi; command sync "$@"; }
`
			// A repair whose sync failed looks finished; the retry must still fail.
			output, _ := runControlPlaneTxn(t, f.db, f.txn, script+failing+rollbackStatus)
			if !strings.Contains(output, "status=1 active=1") || !strings.Contains(output, "Restoring the access metadata") {
				t.Fatalf("unexpected first attempt:\n%s", output)
			}
			if output, err := runControlPlaneTxn(t, f.db, f.txn, failing+`control_plane_txn_resume "$TXN"`); err == nil {
				t.Fatalf("retry skipped the failed sync:\n%s", output)
			}
			f.resume(t)
			f.assertState(t, manifestOriginal) // no evidence files were created
			for file := range manifestOriginal {
				info, err := os.Stat(filepath.Join(f.dir, file))
				if err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("%s mode = %v, %v", file, info, err)
				}
			}
		})
	}

	if _, err := exec.LookPath("getfattr"); err == nil {
		if _, err := exec.LookPath("setfattr"); err == nil {
			t.Run("extended attribute only", func(t *testing.T) {
				f := newManifestFixture(t)
				script := begin + `
setfattr -n user.stepanel-rollback-test -v original "$DB"
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
setfattr -n user.stepanel-rollback-test -v candidate "$DB"
control_plane_txn_rollback
[[ $(getfattr --only-values -n user.stepanel-rollback-test -- "$DB") == original ]]
`
				output, err := runControlPlaneTxn(t, f.db, f.txn, script)
				if err != nil {
					t.Fatalf("extended attribute was not restored: %v\n%s", err, output)
				}
				f.assertState(t, manifestOriginal)
			})
		}
	}

	t.Run("unchanged files are left alone", func(t *testing.T) {
		f := newManifestFixture(t)
		forbid := `
for name in mv cp rm chmod chown setfacl; do eval "$name() { echo MUTATED; return 1; }"; done
`
		output, err := runControlPlaneTxn(t, f.db, f.txn, begin+forbid+rollbackStatus)
		if err != nil || !strings.Contains(output, "status=0 active=0") || strings.Contains(output, "MUTATED") {
			t.Fatalf("unchanged rollback: %v\n%s", err, output)
		}
		f.assertState(t, manifestOriginal)
	})

	for name, tamper := range map[string]string{
		"altered snapshot mode":        `chmod 0644 "$TXN/control-plane/db"`,
		"missing access metadata":      `sed -i '/^access\.db=/d' "$TXN/control-plane/meta"`,
		"missing xattr metadata field": `sed -i '/^access\.db=/s/ [^ ]*$//' "$TXN/control-plane/meta"`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newManifestFixture(t)
			output, _ := runControlPlaneTxn(t, f.db, f.txn, manifestCandidate+tamper+rollbackStatus)
			if !strings.Contains(output, "status=1") || !strings.Contains(output, "No active file was changed") {
				t.Fatalf("snapshot with %s accepted:\n%s", name, output)
			}
			if got := readOrMissing(t, f.db); got != "new db" {
				t.Fatalf("active database changed: %q", got)
			}
		})
	}

	for name, replace := range map[string]string{
		"symlinked database": `mv "$DB" "$DIR/target"; ln -s "$DIR/target" "$DB"`,
		"symlinked audit":    `mv "$AUDIT" "$DIR/target"; ln -s "$DIR/target" "$AUDIT"`,
		"audit FIFO":         `rm "$AUDIT"; mkfifo "$AUDIT"`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newManifestFixture(t)
			output, _ := runControlPlaneTxn(t, f.db, f.txn, begin+replace+rollbackStatus)
			if !strings.Contains(output, "status=1") || !strings.Contains(output, "Refusing unexpected") {
				t.Fatalf("%s accepted:\n%s", name, output)
			}
		})
	}
}

// Ownership and ACLs need root. CI runs this with sudo in the caddy-host job.
func TestInstallRollbackRestoresServiceIdentityAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to change file ownership")
	}
	f := newManifestFixture(t)
	// The service user must be able to reach the files below the test directory.
	script := `
parent=$DIR; while [[ $parent != / ]]; do chmod o+x "$parent"; parent=$(dirname "$parent"); done
chown 12345:12345 "$DB" "$DB-wal" "$DB-shm" "$AUDIT" "$AUDIT.state"
as_service() { setpriv --reuid "$1" --regid "$1" --clear-groups bash -c '[[ -r $1 && -w $1 ]]' _ "$2"; }
acl=0
if command -v setfacl >/dev/null && setfacl -m u:12346:rw "$DB" 2>/dev/null; then acl=1; fi
control_plane_txn_begin "$DB" "$TXN" "$AUDIT"
if (( acl )); then setfacl -b "$DB"; fi
chown 0:0 "$DB" "$DB-wal" "$DB-shm" "$AUDIT" "$AUDIT.state"
if as_service 12345 "$DB"; then echo 'fixture did not remove access'; exit 1; fi
control_plane_txn_rollback
for file in "$DB" "$DB-wal" "$DB-shm" "$AUDIT" "$AUDIT.state"; do as_service 12345 "$file" || { echo "service cannot write $file"; exit 1; }; done
if (( acl )); then as_service 12346 "$DB" || { echo 'ACL was not restored'; exit 1; }; fi
echo "restored acl=$acl"
`
	output, err := runControlPlaneTxn(t, f.db, f.txn, script)
	if err != nil || !strings.Contains(output, "restored acl=") {
		t.Fatalf("%v\n%s", err, output)
	}
	t.Log(output)
	f.assertState(t, manifestOriginal)
}
