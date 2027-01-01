package stepanel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runInstallRollback replaces three managed files, adds one and replaces a
// symlink, then lets the installation fail inside the real exit trap.
func runInstallRollback(t *testing.T, inject string) (dir, txn, output string, status int) {
	t.Helper()
	library, err := filepath.Abs("deploy/lib/install-rollback.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir, txn = t.TempDir(), filepath.Join(t.TempDir(), "txn")
	script := `set -Eeuo pipefail
. "$LIB"
INSTALL_COMMITTED=0 CONTROL_PLANE_TXN_ACTIVE=0 UPGRADE_DRAIN_ACTIVE=0 STEPANEL_SERVICES_STOPPED=1
STEPANEL_BROKER_WAS_ENABLED=1 STEPANEL_BROKER_WAS_ACTIVE=1 STEPANEL_WAS_ENABLED=1 STEPANEL_WAS_ACTIVE=1
STEPANEL_WORKER_WAS_ENABLED=1 STEPANEL_WORKER_WAS_ACTIVE=1
INSTALL_TXN_PRESERVE=0 APACHE_SERVICE=apache2 INSTALL_JOURNAL=journal BACKUP_LAYOUT_INTRODUCED=0 INSTALL_TXN=$TXN
declare -a TXN_TARGETS=() TXN_BACKUPS=() TXN_EXISTED=() TXN_TEMPS=() APACHE_CADDY_MIGRATION_SITES=() APACHE_CADDY_MIGRATION_DOMAINS=() INSTALL_HOST_SERVICES=()
declare -A EARLY_PHP_POOL_BACKUPS=() INSTALL_HOST_SERVICE_WAS_ACTIVE=()
install_journal_record() { echo "journal: $*"; }
systemctl() { echo "systemctl: $*"; }
curl() { :; }
mkdir -m 0700 "$TXN"
for name in one two three; do printf 'old %s' "$name" > "$DIR/$name"; done
chmod 0750 "$DIR/one"; chmod 0600 "$DIR/two"
ln -s one "$DIR/link"
for name in one two three added link; do backup_managed_target "$DIR/$name"; done
for name in one two three added; do printf 'new %s' "$name" > "$DIR/$name"; chmod 0644 "$DIR/$name"; done
ln -sfn two "$DIR/link"
` + inject + `
trap rollback_install ERR EXIT
trap 'exit 130' INT
exit 7
`
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LIB=" + library, "DIR=" + dir, "TXN=" + txn}
	data, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return dir, txn, string(data), cmd.ProcessState.ExitCode()
}

func assertManagedFiles(t *testing.T, dir, output string, want map[string]string) {
	t.Helper()
	for name, content := range want {
		if got := readOrMissing(t, filepath.Join(dir, name)); got != content {
			t.Errorf("%s = %q, want %q\n%s", name, got, content, output)
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".stepanel-rollback.*")); len(leftovers) != 0 {
		t.Errorf("rollback staging left behind: %v", leftovers)
	}
}

func TestInstallRollbackRestoresManagedFiles(t *testing.T) {
	original := map[string]string{"one": "old one", "two": "old two", "three": "old three", "added": "<missing>"}
	interrupt := func(signal string) string {
		return `mv() { kill -` + signal + ` $$; command mv "$@"; }
`
	}
	for name, inject := range map[string]string{
		"undisturbed":   "",
		"second Ctrl-C": interrupt("INT"),
		"terminated":    interrupt("TERM"),
		"lost terminal": interrupt("HUP"),
		"closed output": `sync() { exec >&- 2>&-; command sync "$@"; }
`,
	} {
		t.Run(name, func(t *testing.T) {
			dir, txn, output, status := runInstallRollback(t, inject)
			if status != 7 {
				t.Fatalf("status = %d, want the installer's own 7\n%s", status, output)
			}
			assertManagedFiles(t, dir, output, original)
			if target, err := os.Readlink(filepath.Join(dir, "link")); err != nil || target != "one" {
				t.Errorf("link = %q, %v", target, err)
			}
			for file, mode := range map[string]os.FileMode{"one": 0o750, "two": 0o600} {
				if info, err := os.Stat(filepath.Join(dir, file)); err != nil || info.Mode().Perm() != mode {
					t.Errorf("%s mode = %v, %v", file, info, err)
				}
			}
			if _, err := os.Stat(txn); !os.IsNotExist(err) {
				t.Errorf("completed rollback kept its transaction: %v", err)
			}
			if name != "closed output" && !strings.Contains(output, "systemctl: start stepanel.service") {
				t.Errorf("services were not restored:\n%s", output)
			}
		})
	}
}

// One file that cannot be restored must not stop the others, disappear, or be
// followed by starting a mixture of two releases.
func TestInstallRollbackContinuesPastAFileItCannotRestore(t *testing.T) {
	for name, inject := range map[string]string{
		"copy fails": `cp() { if [[ "$*" == *"$TXN/1 "* ]]; then return 1; fi; command cp "$@"; }
`,
		"copy is silently short": `cp() { command cp "$@"; if [[ "$*" == *"$TXN/1 "* ]]; then printf 'ol' > "${!#}"; fi; }
`,
		"staged sync fails": `sync() { if [[ "$(cat -- "${!#}" 2>/dev/null)" == 'old two' ]]; then return 1; fi; command sync "$@"; }
`,
		"rename fails": `mv() { if [[ ${!#} == "$DIR/two" ]]; then return 1; fi; command mv "$@"; }
`,
	} {
		t.Run(name, func(t *testing.T) {
			dir, txn, output, status := runInstallRollback(t, inject)
			if status != 7 {
				t.Fatalf("status = %d\n%s", status, output)
			}
			assertManagedFiles(t, dir, output, map[string]string{"one": "old one", "two": "new two", "three": "old three", "added": "<missing>"})
			if got := readOrMissing(t, filepath.Join(txn, "1")); got != "old two" {
				t.Errorf("original was not retained: %q", got)
			}
			if !strings.Contains(output, filepath.Join(dir, "two")+"; its original is kept at "+filepath.Join(txn, "1")) {
				t.Errorf("failure does not say where the original is:\n%s", output)
			}
			if strings.Contains(output, "systemctl: start stepanel") || !strings.Contains(output, "managed-file:"+filepath.Join(dir, "two")) {
				t.Errorf("incomplete rollback started services or was not journaled:\n%s", output)
			}
		})
	}
}
