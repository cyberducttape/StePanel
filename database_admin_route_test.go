package stepanel

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// renderInstallerDBAdminCaddy renders install.sh's own database-admin Caddy
// site block, so the dashboard's detector is tested against what the
// installer really writes.
func renderInstallerDBAdminCaddy(t *testing.T, url, packagePath string) string {
	t.Helper()
	script, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)# Match the URL itself and paths below it only.*?printf '\\t\}\\n\\treverse_proxy 127\.0\.0\.1:8090\\n\}\\n'\n`).Find(script)
	if block == nil {
		t.Fatal("install.sh no longer has the database-admin Caddy block")
	}
	command := exec.Command("bash", "-c", string(block))
	command.Env = append(os.Environ(), "PANEL_HOSTNAME=panel.example.test", "DB_ADMIN_URL="+url,
		"DB_ADMIN_ALLOW=203.0.113.0/24", "DB_ADMIN_PATH="+packagePath, "DB_ADMIN_SOCKET=/run/php/stepanel-db-admin.sock")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("render database-admin Caddy block: %v", err)
	}
	return string(output)
}

func TestCaddyDBAdminDetectorMatchesInstaller(t *testing.T) {
	roots := databaseAdminRoots("mysql")
	for _, url := range []string{"/phpmyadmin", "/dbadmin"} {
		config := renderInstallerDBAdminCaddy(t, url, "/usr/share/phpmyadmin")
		if !caddyDBAdminConfigText(config, url, roots) {
			t.Errorf("detector does not recognize the installer's route for %s:\n%s", url, config)
		}
		if caddyDBAdminConfigText(config, url+"x", roots) {
			t.Errorf("detector accepted the route for %s as a route for %sx", url, url)
		}
		if caddyDBAdminConfigText(strings.Replace(config, "forward_auth 127.0.0.1:8090", "", 1), url, roots) {
			t.Errorf("detector accepted a %s route without the panel administrator check", url)
		}
	}
	// The earlier generator served /usr/share under a prefix match; that
	// route must not count as protected and correctly rooted.
	old := "panel.example.test {\n\troute {\n\t\t@dbadmin_allowed {\n\t\t\tpath /phpmyadmin*\n\t\t\tremote_ip 127.0.0.1\n\t\t}\n" +
		"\t\thandle @dbadmin_allowed {\n\t\t\tforward_auth 127.0.0.1:8090 {\n\t\t\t\turi /database-admin-authorize\n\t\t\t}\n" +
		"\t\t\troot * /usr/share\n\t\t\tphp_fastcgi unix//run/php/x.sock\n\t\t\tfile_server\n\t\t}\n\t}\n}\n"
	if caddyDBAdminConfigText(old, "/phpmyadmin", roots) {
		t.Error("detector accepted the earlier prefix-matched /usr/share route")
	}
}
