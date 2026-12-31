package rootbroker

import (
	"strings"
	"testing"
)

func TestTypedRequestFixedCommandArgumentsAreValid(t *testing.T) {
	v := NewValidator("/var/www")
	public := "/var/www/sites/demo/public"
	release := "/var/www/sites/.stepanel-manager-staging/.stepanel-release-demo-2026010112"
	image := "docker.io/library/node:20.12@sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, action string
		args         []string
	}{
		{"appctl", "resource-apply", []string{"demo", "100", "100", "900", "1024", "100", "256"}},
		{"appctl", "resource-apply", []string{"demo", "100", "100", "900", "1024", "100", "256", ""}},
		{"appctl", "resource-apply", []string{"demo", "100", "100", "900", "1024", "100", "256", "alice"}},
		{"appctl", "account-resource-apply", []string{"alice", "100", "100", "900", "1024", "100", "256"}},
		{"runnerctl", "build", []string{"demo", image, release, "/var/lib/ste-panel/apps/pipeline-123.sh", "100", "1024", "256", "none", "1073741824"}},
		{"runnerctl", "build", []string{"demo", image, public, "/var/lib/ste-panel/apps/runner-9.sh", "100", "1024", "256", "egress", "1073741824"}},
	} {
		if err := v.validateFixedCommandArgs(tc.name, tc.action, tc.args); err != nil {
			t.Errorf("%s/%s %q rejected: %v", tc.name, tc.action, tc.args, err)
		}
	}
}

func TestTypedRequestFixedCommandArgumentsRejectInvalidInputs(t *testing.T) {
	v := NewValidator("/var/www")
	for _, tc := range []struct {
		why, name, action string
		args              []string
	}{
		{"unsupported action", "appctl", "task-apply", []string{"demo"}},
		{"unsupported helper", "rootctl", "exec", []string{"id"}},
		{"extra argument", "appctl", "resource-status", []string{"demo", "--force"}},
		{"missing argument", "appctl", "resource-status", nil},
		{"invalid account resource", "appctl", "account-resource-apply", []string{"alice", "100", "100", "900", "1024", "100", "-1"}},
		{"invalid site resource", "appctl", "resource-apply", []string{"demo", "100", "100", "900", "1024", "100", "256", "bad account"}},
		{"unpinned image", "runnerctl", "build", []string{"demo", "node:latest", "/var/www/sites/demo/public", "/var/lib/ste-panel/apps/runner-1.sh", "100", "1024", "256", "none", "1"}},
		{"arbitrary script", "runnerctl", "build", []string{"demo", "n@sha256:" + strings.Repeat("a", 64), "/var/www/sites/demo/public", "/etc/shadow", "100", "1024", "256", "none", "1"}},
		{"script outside application directory", "runnerctl", "build", []string{"demo", "n@sha256:" + strings.Repeat("a", 64), "/var/www/sites/demo/public", "/etc/runner-1.sh", "100", "1024", "256", "none", "1"}},
	} {
		if err := v.validateFixedCommandArgs(tc.name, tc.action, tc.args); err == nil {
			t.Errorf("%s: %s/%s %q accepted", tc.why, tc.name, tc.action, tc.args)
		}
	}
}

// Route deletion must accept the extension the configured web server's
// helper writes: Caddy routes are *.caddy, Apache and OpenLiteSpeed *.conf.
func TestVhostDeleteRouteNameMatchesWebServer(t *testing.T) {
	v := NewValidator("/var/www")
	for _, test := range []struct {
		server, name string
		ok           bool
	}{
		{"caddy", "site-shop-shop_example_com.caddy", true},
		{"caddy", "site-shop-shop_example_com.conf", false},
		{"apache", "site-shop-shop_example_com.conf", true},
		{"apache", "site-shop-shop_example_com.caddy", false},
		{"openlitespeed", "site-shop-shop_example_com.conf", true},
		{"caddy", "site-shop-../x.caddy", false},
	} {
		err := v.validateVhostRequest(&VhostRequest{Action: "delete", WebServer: test.server, Name: test.name})
		if (err == nil) != test.ok {
			t.Errorf("%s delete %q: err = %v, want ok=%v", test.server, test.name, err, test.ok)
		}
	}
}

func TestVhostApplyBatchIsBoundedAndRejectsAmbiguousInput(t *testing.T) {
	v := NewValidator("/var/www")
	cases := []struct {
		name string
		req  VhostRequest
		ok   bool
	}{
		{name: "valid caddy batch", req: VhostRequest{Action: "apply-batch", Site: "shop", Domains: []string{"shop.example.com", "www.shop.example.com"}, WebServer: "caddy"}, ok: true},
		{name: "valid apache batch", req: VhostRequest{Action: "apply-batch", Site: "shop", Domains: []string{"shop.example.com", "www.shop.example.com"}, WebServer: "apache"}, ok: true},
		{name: "valid caddy verification", req: VhostRequest{Action: "verify-batch", Site: "shop", Domains: []string{"shop.example.com", "www.shop.example.com"}, WebServer: "caddy"}, ok: true},
		{name: "valid apache verification", req: VhostRequest{Action: "verify-batch", Site: "shop", Domains: []string{"shop.example.com", "www.shop.example.com"}, WebServer: "apache"}, ok: true},
		{name: "too few", req: VhostRequest{Action: "apply-batch", Site: "shop", Domains: []string{"shop.example.com"}, WebServer: "caddy"}},
		{name: "too many", req: VhostRequest{Action: "apply-batch", Site: "shop", Domains: make([]string, 33), WebServer: "caddy"}},
		{name: "duplicate", req: VhostRequest{Action: "apply-batch", Site: "shop", Domains: []string{"shop.example.com", "SHOP.example.com"}, WebServer: "caddy"}},
		{name: "mixed single and batch", req: VhostRequest{Action: "apply-batch", Site: "shop", Domain: "shop.example.com", Domains: []string{"www.shop.example.com", "static.shop.example.com"}, WebServer: "caddy"}},
		{name: "invalid domain", req: VhostRequest{Action: "apply-batch", Site: "shop", Domains: []string{"shop.example.com", "-bad.example.com"}, WebServer: "caddy"}},
		{name: "unknown server", req: VhostRequest{Action: "apply-batch", Site: "shop", Domains: []string{"shop.example.com", "www.shop.example.com"}, WebServer: "unknown"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := v.validateVhostRequest(&tc.req)
			if (err == nil) != tc.ok {
				t.Fatalf("batch validation error = %v, want accepted=%t", err, tc.ok)
			}
		})
	}
}
