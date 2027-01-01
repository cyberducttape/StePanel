package stepanel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCaddyBatchRecoversOnRealHost drives the production batch handler and
// reconciler against the real privileged helper, systemd and Caddy. The host
// activates the group, the final desired-state write fails, and the panel
// restarts. Reconciliation must finish the group from what is already live:
// no second activation, no view change, no leftover journal.
//
// It changes /etc/caddy and systemd units, so it runs only inside the
// disposable container prepared by deploy/lab/caddy-batch-recovery-smoke.sh.
func TestCaddyBatchRecoversOnRealHost(t *testing.T) {
	helper := os.Getenv("STEPANEL_TEST_CADDY_HOST_HELPER")
	if helper == "" {
		t.Skip("needs the disposable Caddy host from deploy/lab/caddy-batch-recovery-smoke.sh")
	}
	const site = "demo"
	domains := []string{"one-demo.localhost", "two-demo.localhost", "three-demo.localhost"}
	const routeRoot = "/etc/caddy/stepanel.d"
	const view = "/var/www/.stepanel-caddy-views/" + site

	output := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// The wrapper records each helper action and is otherwise transparent.
	work := t.TempDir()
	calls := filepath.Join(work, "calls")
	wrapper := filepath.Join(work, "vhostctl")
	if err := os.WriteFile(wrapper, []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$1\" >> %s\nexec %s \"$@\"\n", calls, helper)), 0700); err != nil {
		t.Fatal(err)
	}
	countCalls := func(action string) int {
		t.Helper()
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, line := range strings.Fields(string(data)) {
			if line == action {
				count++
			}
		}
		return count
	}
	reloads := func() int {
		return strings.Count(output("journalctl", "-u", "caddy", "-o", "cat", "--no-pager"), "Reloaded caddy.service")
	}
	type hostState struct{ pid, mount, files string }
	observe := func() hostState {
		t.Helper()
		state := hostState{
			pid:   output("systemctl", "show", "caddy", "-p", "MainPID", "--value"),
			mount: output("findmnt", "--mountpoint", view, "-no", "ID,SOURCE,OPTIONS"),
		}
		for _, domain := range domains {
			path := filepath.Join(routeRoot, siteVHostConfigName("caddy", site, domain))
			state.files += output("stat", "-c", "%n %i %Y", path) + "\n"
		}
		return state
	}

	dbPath := filepath.Join(work, "control-plane.db")
	open := func() (*App, func(string)) {
		t.Helper()
		db, err := openControlPlaneDB(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		store := &RouteStore{values: map[string]RouteDesired{}}
		if err := bindRoutes(store, db); err != nil {
			t.Fatal(err)
		}
		app := &App{Config: Config{WebRoot: "/var/www", VHostRoot: routeRoot, VHostCtl: wrapper, WebServer: "caddy"}, Routes: store}
		return app, func(statement string) {
			t.Helper()
			if _, err := db.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	requireRoutes := func(app *App, state string) {
		t.Helper()
		for _, domain := range domains {
			route, ok := app.Routes.get(siteVHostConfigName("caddy", site, domain))
			if !ok || route.State != state || (state == "applied") != (route.BatchID == "") {
				t.Fatalf("route %s = %+v, present=%t; want %s", domain, route, ok, state)
			}
		}
	}

	app, exec := open()
	deploy := func(token string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{"site": site, "domains": domains, "preview_token": token})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		app.siteDeploy(response, httptest.NewRequest(http.MethodPost, "/api/sites/deploy", bytes.NewReader(body)))
		return response
	}
	var preview ChangePreview
	if response := deploy(""); response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &preview) != nil {
		t.Fatalf("preview status = %d: %s", response.Code, response.Body)
	}
	reloadsBefore := reloads()
	for _, event := range []string{"INSERT", "UPDATE"} {
		exec(`CREATE TRIGGER block_applied_` + event + ` BEFORE ` + event + ` ON desired_routes WHEN NEW.state = 'applied'
			BEGIN SELECT RAISE(ABORT, 'injected final persistence failure'); END`)
	}
	if response := deploy(preview.PreviewToken); response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "routes activated but durable applied state") {
		t.Fatalf("interrupted deploy status = %d: %s", response.Code, response.Body)
	}
	requireRoutes(app, "pending")
	if got := reloads() - reloadsBefore; got != 1 {
		t.Fatalf("activation reloaded Caddy %d times; want 1", got)
	}
	live := observe()

	// The database recovers and the panel restarts with only durable state.
	exec(`DROP TRIGGER block_applied_INSERT; DROP TRIGGER block_applied_UPDATE`)
	app, _ = open()
	requireRoutes(app, "pending")
	reconciled, failed := app.reconcileRoutes(t.Context())
	if len(failed) != 0 || len(reconciled) != len(domains) {
		t.Fatalf("first reconciliation = %v, failures = %v", reconciled, failed)
	}
	requireRoutes(app, "applied")
	app, _ = open()
	if reconciled, failed = app.reconcileRoutes(t.Context()); len(failed) != 0 || len(reconciled) != 0 {
		t.Fatalf("second reconciliation = %v, failures = %v; want nothing to do", reconciled, failed)
	}
	requireRoutes(app, "applied")

	if applied, verified := countCalls("apply-batch"), countCalls("verify-batch"); applied != 1 || verified != 1 {
		t.Fatalf("helper ran apply-batch %d and verify-batch %d times; want 1 and 1", applied, verified)
	}
	if got := reloads() - reloadsBefore; got != 1 {
		t.Fatalf("recovery reloaded Caddy again (%d reloads in total)", got)
	}
	if after := observe(); after != live {
		t.Fatalf("recovery changed live host state\nbefore: %+v\nafter:  %+v", live, after)
	}
	if _, err := os.Lstat("/var/lib/ste-panel/route-batches/caddy.pending"); !os.IsNotExist(err) {
		t.Fatalf("route batch journal remains after recovery: %v", err)
	}
	for _, domain := range domains {
		headers := output("curl", "--noproxy", "*", "-sSkL", "-o", "/dev/null", "-D", "-", "--max-time", "5",
			"--resolve", domain+":80:127.0.0.1", "--resolve", domain+":443:127.0.0.1", "http://"+domain+"/")
		if !strings.Contains(headers, " 308 ") || !strings.Contains(strings.ToLower(headers), "x-stepanel-route-domain: "+domain) {
			t.Fatalf("%s is not served by its own route:\n%s", domain, headers)
		}
	}
}

// A public certificate takes seconds, or waits for DNS. The lab's certificate
// authority is unreachable, as it is in effect for a domain that does not
// point here yet: the batch must stay active instead of being rolled back.
func TestCaddyBatchKeepsRoutesAwaitingCertificatesOnRealHost(t *testing.T) {
	helper := os.Getenv("STEPANEL_TEST_CADDY_HOST_HELPER")
	if helper == "" {
		t.Skip("needs the disposable Caddy host from deploy/lab/caddy-batch-recovery-smoke.sh")
	}
	const site = "demo"
	domains := []string{"one.example.test", "two.example.test", "three.example.test"}
	for _, action := range []string{"apply-batch", "verify-batch"} {
		cmd := exec.Command(helper, action, site)
		cmd.Stdin = strings.NewReader(strings.Join(domains, "\n") + "\n")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "3 certificate(s) are not issued yet") {
			t.Fatalf("%s: %v\n%s", action, err, out)
		}
	}
	for _, domain := range domains {
		if _, err := os.Stat(filepath.Join("/etc/caddy/stepanel.d", siteVHostConfigName("caddy", site, domain))); err != nil {
			t.Fatalf("route was not kept: %v", err)
		}
	}
	if _, err := os.Lstat("/var/lib/ste-panel/route-batches/caddy.pending"); !os.IsNotExist(err) {
		t.Fatalf("route batch journal remains: %v", err)
	}
}

// A systemd reload takes about a second on a host with 500 sites. Only a new
// or damaged view policy needs one; a route for a site already served does not.
func TestCaddyBatchReloadsSystemdOnlyForChangedViewsOnRealHost(t *testing.T) {
	helper := os.Getenv("STEPANEL_TEST_CADDY_HOST_HELPER")
	if helper == "" {
		t.Skip("needs the disposable Caddy host from deploy/lab/caddy-batch-recovery-smoke.sh")
	}
	run := func(input, name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// systemd records when it last loaded its units.
	lastReload := func() string {
		t.Helper()
		value := run("", "systemctl", "show", "-p", "UnitsLoadTimestampMonotonic", "--value")
		if value == "" || value == "0" {
			t.Fatalf("systemd reports no unit load time: %q", value)
		}
		return value
	}
	run("", helper, "apply", "demo", "view-demo.localhost")
	before := lastReload()
	run("reload-a-demo.localhost\nreload-b-demo.localhost\n", helper, "apply-batch", "demo")
	if after := lastReload(); after != before {
		t.Fatalf("a route batch for a served site reloaded systemd (%s, then %s)", before, after)
	}

	// Without its dependency Caddy could start before the policy applies.
	links, err := filepath.Glob("/etc/systemd/system/caddy.service.requires/*demo-nosymfollow.service")
	if err != nil || len(links) != 1 {
		t.Fatalf("view policy links = %v, %v; want one", links, err)
	}
	if err := os.Remove(links[0]); err != nil {
		t.Fatal(err)
	}
	run("", helper, "apply", "demo", "view-demo.localhost")
	if _, err := os.Readlink(links[0]); err != nil {
		t.Fatalf("a missing policy dependency was not restored: %v", err)
	}
	if after := lastReload(); after == before {
		t.Fatal("a restored policy dependency was not loaded by systemd")
	}
}
