package rootbroker

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRequestTimeoutBoundsCertificateIssuance(t *testing.T) {
	if got := RequestTimeout(nil); got != defaultRequestTimeout {
		t.Fatalf("nil request timeout = %s", got)
	}
	if got := RequestTimeout(&Request{RequestType: "site"}); got != defaultRequestTimeout {
		t.Fatalf("default request timeout = %s", got)
	}
	request := &Request{RequestType: "certificate", Certificate: &CertificateRequest{Action: "issue"}}
	if got, want := RequestTimeout(request), 15*time.Minute; got != want {
		t.Fatalf("certificate timeout = %s, want %s", got, want)
	}
	request.Certificate.Action = "unsupported"
	if got := RequestTimeout(request); got != defaultRequestTimeout {
		t.Fatalf("unsupported certificate timeout = %s", got)
	}
}

func TestRequestTimeoutCoversPanelTimeoutClasses(t *testing.T) {
	cases := []struct {
		name string
		req  *Request
		want time.Duration
	}{
		{"app apply", &Request{RequestType: "app", App: &AppRequest{Action: "apply"}}, 60 * time.Second},
		{"app port routing check", &Request{RequestType: "app", App: &AppRequest{Action: "ports-check"}}, 30 * time.Second},
		{"worker restart", &Request{RequestType: "worker", Worker: &WorkerRequest{Action: "restart"}}, 60 * time.Second},
		{"runner build", &Request{RequestType: "runner", Runner: &RunnerRequest{Action: "build"}}, 30 * time.Minute},
		{"task apply", &Request{RequestType: "task", Task: &TaskRequest{Action: "apply"}}, 60 * time.Second},
		{"environment apply", &Request{RequestType: "environment", Environment: &EnvironmentRequest{Action: "apply"}}, 60 * time.Second},
		{"resource status", &Request{RequestType: "resource", Resource: &ResourceRequest{Action: "status"}}, 30 * time.Second},
		{"site delete", &Request{RequestType: "site", Site: &SiteRequest{Action: "delete"}}, 120 * time.Minute},
		{"site seal", &Request{RequestType: "site", Site: &SiteRequest{Action: "seal"}}, 120 * time.Minute},
		{"database restore", &Request{RequestType: "db", DB: &DBRequest{Action: "restore-dump"}}, 120 * time.Minute},
		{"database provision", &Request{RequestType: "db", DB: &DBRequest{Action: "provision"}}, 60 * time.Minute},
		{"git clone", &Request{RequestType: "git", Git: &GitRequest{Action: "clone"}}, 30 * time.Minute},
		{"runner build typed", &Request{RequestType: "runner", Runner: &RunnerRequest{Action: "build"}}, 30 * time.Minute},
		{"git delete", &Request{RequestType: "git", Git: &GitRequest{Action: "delete"}}, 60 * time.Second},
		{"composer install", &Request{RequestType: "app", App: &AppRequest{Action: "composer-install"}}, 15 * time.Minute},
		{"python apply", &Request{RequestType: "app", App: &AppRequest{Action: "python-apply"}}, 15 * time.Minute},
		{"node tool", &Request{RequestType: "app", App: &AppRequest{Action: "node-tool"}}, 15 * time.Minute},
		{"worker restart typed", &Request{RequestType: "worker", Worker: &WorkerRequest{Action: "restart"}}, 60 * time.Second},
		// Route mutations may need one bounded systemd service timeout for
		// activation and another for rollback, with route verification in both.
		{"proxy apply", &Request{RequestType: "proxy", Proxy: &ProxyRequest{Action: "apply"}}, 6 * time.Minute},
		{"vhost apply", &Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "apply"}}, 6 * time.Minute},
		{"vhost delete", &Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "delete"}}, 6 * time.Minute},
		{"vhost apply batch", &Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "apply-batch"}}, 10 * time.Minute},
		{"vhost verify batch", &Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "verify-batch"}}, 6 * time.Minute},
		{"file listing", &Request{RequestType: "files", Files: &FilesRequest{Action: "list"}}, 10 * time.Second},
		{"file download", &Request{RequestType: "files", Files: &FilesRequest{Action: "download"}}, 12 * time.Hour},
	}
	for _, tc := range cases {
		if got := RequestTimeout(tc.req); got != tc.want {
			t.Errorf("%s timeout = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestRouteBatchHelperBudgetFitsBrokerDeadline(t *testing.T) {
	budgetPattern := regexp.MustCompile(`(?m)^\s+route_batch_budget_begin ([0-9]+) ([0-9]+) ([0-9]+) `)
	brokerDeadline := RequestTimeout(&Request{
		RequestType: "vhost",
		Vhost:       &VhostRequest{Action: "apply-batch"},
	})
	for _, helper := range []string{
		"../../deploy/integrations/stepanel-vhostctl",
		"../../deploy/integrations/stepanel-caddy-vhostctl",
	} {
		source, err := os.ReadFile(helper)
		if err != nil {
			t.Fatal(err)
		}
		match := budgetPattern.FindSubmatch(source)
		if match == nil {
			t.Fatalf("%s does not declare a route batch budget", helper)
		}
		values := make([]time.Duration, 3)
		for i := range values {
			value, err := time.ParseDuration(string(match[i+1]) + "s")
			if err != nil {
				t.Fatalf("parse %s budget field %d: %v", helper, i, err)
			}
			values[i] = value
		}
		total, activation, recovery := values[0], values[1], values[2]
		if activation+recovery > total {
			t.Errorf("%s helper budget %s cannot contain activation %s and recovery %s", helper, total, activation, recovery)
		}
		if brokerDeadline < total+time.Minute {
			t.Errorf("broker deadline %s leaves less than one minute beyond %s helper budget in %s", brokerDeadline, total, helper)
		}
	}
}

// Every action the broker accepts must have an explicit timeout class, so a
// new long-running action cannot silently inherit the 30-second default and
// be SIGKILLed mid-operation.
func TestEveryBrokerActionHasATimeoutClass(t *testing.T) {
	source, err := os.ReadFile("broker.go")
	if err != nil {
		t.Fatal(err)
	}
	wordpressSource, err := os.ReadFile("wordpress.go")
	if err != nil {
		t.Fatal(err)
	}
	source = append(source, wordpressSource...)
	handlers := map[string]string{
		"site": "handleSiteRequest", "app": "handleAppRequest", "worker": "handleWorkerRequest", "runner": "handleRunnerRequest", "db": "handleDBRequest",
		"vhost": "handleVhostRequest", "proxy": "handleProxyRequest", "git": "handleGitRequest", "task": "handleTaskRequest", "environment": "handleEnvironmentRequest", "resource": "handleResourceRequest",
		"wordpress": "handleWordPressRequest",
	}
	text := string(source)
	for requestType, handler := range handlers {
		start := strings.Index(text, "func (b *Broker) "+handler+"(")
		if start < 0 {
			t.Fatalf("%s not found in broker.go", handler)
		}
		body := text[start:]
		body = body[:strings.Index(body, "\n}\n")]
		for _, match := range regexp.MustCompile(`case ((?:"[a-z-]+"(?:, )?)+):`).FindAllStringSubmatch(body, -1) {
			for _, action := range regexp.MustCompile(`"([a-z-]+)"`).FindAllStringSubmatch(match[1], -1) {
				if _, ok := typedTimeouts[requestType][action[1]]; !ok {
					t.Errorf("typed %s/%s has no timeout class in typedTimeouts", requestType, action[1])
				}
			}
		}
	}
}

// TestUserctlLockWaitFitsTheBrokerDeadline keeps stepanel-userctl's wait for
// the host-wide account lock well inside the broker deadline for account
// ensure and delete: a contended run must fail with the helper's own "try
// again" message, not be SIGKILLed by the broker mid-operation.
func TestUserctlLockWaitFitsTheBrokerDeadline(t *testing.T) {
	script, err := os.ReadFile("../../deploy/integrations/stepanel-userctl")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^account_lock_wait=([0-9]+)$`).FindSubmatch(script)
	if match == nil {
		t.Fatal("stepanel-userctl does not declare account_lock_wait")
	}
	wait, err := time.ParseDuration(string(match[1]) + "s")
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"ensure", "delete"} {
		deadline := typedTimeouts["account"][action]
		// Leave at least half the deadline for the work under the lock.
		if wait > deadline/2 {
			t.Errorf("account %s: lock wait %s exceeds half the broker deadline %s", action, wait, deadline)
		}
	}
	match = regexp.MustCompile(`(?m)^account_placement_lock_wait=([0-9]+)$`).FindSubmatch(script)
	if match == nil {
		t.Fatal("stepanel-userctl does not declare account_placement_lock_wait")
	}
	placementWait, err := time.ParseDuration(string(match[1]) + "s")
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"place", "unplace"} {
		if deadline := typedTimeouts["account"][action]; placementWait > deadline/2 {
			t.Errorf("account %s: lock wait %s exceeds half the broker deadline %s", action, placementWait, deadline)
		}
	}
}

func TestOnlyBoundedHostChangesFinishWithoutTheirCaller(t *testing.T) {
	for _, c := range []struct {
		req  *Request
		want bool
	}{
		{&Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "apply-batch"}}, true},
		{&Request{RequestType: "proxy", Proxy: &ProxyRequest{Action: "apply"}}, true},
		{&Request{RequestType: "site", Site: &SiteRequest{Action: "delete"}}, true},
		{&Request{RequestType: "app", App: &AppRequest{Action: "restart"}}, true},
		{&Request{RequestType: "db", DB: &DBRequest{Action: "rotate"}}, true},
		{&Request{RequestType: "app", App: &AppRequest{Action: "composer-install"}}, false},
		{&Request{RequestType: "runner", Runner: &RunnerRequest{Action: "build"}}, false},
		{&Request{RequestType: "git", Git: &GitRequest{Action: "clone"}}, false},
		{&Request{RequestType: "db", DB: &DBRequest{Action: "restore"}}, false},
		{&Request{RequestType: "db", DB: &DBRequest{Action: "dump"}}, false},
		{&Request{RequestType: "site", Site: &SiteRequest{Action: "fpm-status"}}, false},
		{&Request{RequestType: "health"}, false},
		{nil, false},
	} {
		if got := finishesWithoutCaller(c.req); got != c.want {
			t.Errorf("finishesWithoutCaller(%+v) = %v, want %v", c.req, got, c.want)
		}
	}
}
