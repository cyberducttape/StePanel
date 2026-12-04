package rootbroker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// appctlWordPressFilter returns stepanel-appctl's wp-cli argument filter as a
// bash function, so the broker's real arguments can be checked against it.
func appctlWordPressFilter(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("..", "..", "deploy", "integrations", "stepanel-appctl"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	branch := strings.Index(text, "\n  wp)\n")
	if branch < 0 {
		t.Fatal("stepanel-appctl has no wp branch")
	}
	start := strings.Index(text[branch:], `for arg in "$@"; do`)
	end := strings.Index(text[branch+start:], "\n    done\n")
	if start < 0 || end < 0 {
		t.Fatal("stepanel-appctl wp branch has no argument filter loop")
	}
	return "filter() {\n" + text[branch+start:branch+start+end] + "\n    done\n}\n"
}

func runAppctlWordPressFilter(t *testing.T, filter string, args []string) error {
	t.Helper()
	command := exec.Command("bash", append([]string{"-c", filter + `filter "$@"`, "filter"}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		return &filterRefusal{output: strings.TrimSpace(string(output))}
	}
	return nil
}

type filterRefusal struct{ output string }

func (r *filterRefusal) Error() string { return r.output }

// Every named WordPress operation the broker builds must pass the helper's
// filter, or the operation can never run on a real host. core install's
// required --url once did not, so WordPress creation always failed.
func TestAppctlAcceptsEveryBrokerWordPressOperation(t *testing.T) {
	filter := appctlWordPressFilter(t)
	requests := map[string]WordPressRequest{
		"core-install": {Action: "core-install", URL: "https://shop.example.test", Title: "Shop", AdminUser: "shopadmin", AdminEmail: "owner@example.test", Secret: "a-strong-wordpress-password"},
		"status":       {Action: "status"},
		"db-check":     {Action: "db-check"},
		"core-update":  {Action: "core-update"},
		"cache-flush":  {Action: "cache-flush"},
	}
	for name, req := range requests {
		args, err := WordPressArgs(&req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := runAppctlWordPressFilter(t, filter, args); err != nil {
			t.Errorf("stepanel-appctl refuses the broker's %s arguments %q: %v", name, args, err)
		}
	}
}

func TestAppctlStillRefusesURLOutsideCoreInstall(t *testing.T) {
	filter := appctlWordPressFilter(t)
	for name, args := range map[string][]string{
		"global url":            {"option", "get", "home", "--url=https://other.example.test"},
		"core install http":     {"core", "install", "--url=http://shop.example.test"},
		"core install path":     {"core", "install", "--url=https://shop.example.test/../x"},
		"core install port":     {"core", "install", "--url=https://shop.example.test:8443"},
		"core install bare":     {"core", "install", "--url"},
		"exec still refused":    {"core", "install", "--exec=system('id');"},
		"require still refused": {"eval-file", "--require=/tmp/x.php"},
	} {
		if err := runAppctlWordPressFilter(t, filter, args); err == nil {
			t.Errorf("%s: stepanel-appctl accepted %q", name, args)
		}
	}
}
