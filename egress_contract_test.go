package stepanel

import (
	"os"
	"strings"
	"testing"
)

// Tenant code (site PHP, Node and Python apps, scheduled tasks) must not reach
// private networks or cloud instance metadata, which can hand out host
// credentials to a compromised plugin or an SSRF bug. Every unit that runs
// tenant code carries the tenant egress policy.
func TestTenantCodeUnitsCarryTheEgressPolicy(t *testing.T) {
	installer, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(string(installer), "\n") {
		if strings.Contains(line, `fpm-socket-root.conf"`) && strings.Contains(line, "printf '[Service]") {
			found = true
			if !strings.Contains(line, `"$TENANT_EGRESS_LINES"`) {
				t.Errorf("the PHP-FPM drop-in must carry the tenant egress policy: %s", line)
			}
		}
	}
	if !found {
		t.Fatal("the PHP-FPM drop-in was not found in install.sh")
	}
	policy, err := os.ReadFile("deploy/lib/install-tenant-egress.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, denied := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16", "100.100.100.200/32", "fc00::/7", "fe80::/10"} {
		if !strings.Contains(string(policy), denied) {
			t.Errorf("the tenant egress policy does not deny %s", denied)
		}
	}
	appctl, err := os.ReadFile("deploy/integrations/stepanel-appctl")
	if err != nil {
		t.Fatal(err)
	}
	// Extract the four actual service heredocs by their unit descriptions.
	// Splitting on every literal [Service] also matched validation strings and
	// diagnostics, which made unrelated helper code look like a unit template.
	for _, description := range []string{
		"Description=StePanel Node app $site",
		"Description=StePanel worker $site/$name",
		"Description=StePanel Python app $site",
		"Description=StePanel scheduled task $site/$name",
	} {
		descriptionAt := strings.Index(string(appctl), description)
		if descriptionAt < 0 {
			t.Fatalf("unit template %q was not found", description)
		}
		heredocAt := strings.LastIndex(string(appctl[:descriptionAt]), "<<EOF\n")
		if heredocAt < 0 {
			t.Fatalf("unit template %q is not in a heredoc", description)
		}
		unitStart := heredocAt + len("<<EOF\n")
		unitEndRel := strings.Index(string(appctl[descriptionAt:]), "\nEOF")
		if unitEndRel < 0 {
			t.Fatalf("unit template %q has no heredoc terminator", description)
		}
		unit := string(appctl[unitStart : descriptionAt+unitEndRel])
		if !strings.Contains(unit, "\n$tenant_egress\n") {
			t.Errorf("appctl unit template %q does not carry the tenant egress policy:\n%s", description, unit)
		}
	}
	if !strings.Contains(string(appctl), "printf '%s\\n' 'IPAddressDeny=169.254.0.0/16 100.100.100.200/32 fd00:ec2::254/128'") {
		t.Error("appctl must fall back to denying cloud metadata when no policy file exists")
	}
}

// TestTenantUnitsShareOneSandbox keeps every unit that runs tenant code on
// the same isolation block and listening-port policy, so the Node, worker,
// Python and task units cannot drift apart again, and keeps package commands
// (which run site-supplied build scripts) inside the same sandbox.
func TestTenantUnitsShareOneSandbox(t *testing.T) {
	appctl, err := os.ReadFile("deploy/integrations/stepanel-appctl")
	if err != nil {
		t.Fatal(err)
	}
	source := string(appctl)
	prefix := `tenant_sandbox="`
	start := strings.Index(source, prefix)
	if start < 0 {
		t.Fatal("the tenant sandbox block was not found in stepanel-appctl")
	}
	block := source[start+len(prefix):]
	block = "\n" + block[:strings.Index(block, `"`)] + "\n"
	for _, setting := range []string{"NoNewPrivileges=true", "PrivateTmp=true", "PrivateDevices=true", "ProtectSystem=strict", "$home_protection", "$site_view", "ProtectKernelTunables=true", "ProtectKernelModules=true", "ProtectKernelLogs=true", "ProtectControlGroups=true", "ProtectProc=invisible", "RestrictNamespaces=true", "RestrictSUIDSGID=true", "CapabilityBoundingSet=", "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6"} {
		if !strings.Contains(block, "\n"+setting+"\n") {
			t.Errorf("the tenant sandbox does not set %s", setting)
		}
	}
	templates := 0
	for _, description := range []string{"Description=StePanel Node app $site", "Description=StePanel worker $site/$name", "Description=StePanel Python app $site", "Description=StePanel scheduled task $site/$name"} {
		start := strings.Index(source, description)
		if start < 0 {
			t.Fatalf("unit template %q not found", description)
		}
		unit := source[start:]
		unit = unit[:strings.Index(unit, "\nEOF")]
		if !strings.Contains(unit, "\n$tenant_sandbox\n") || !strings.Contains(unit, "\n$(listen_policy") {
			t.Errorf("unit template %q does not use the tenant sandbox and listen policy", description)
		}
		for _, drift := range []string{"\nNoNewPrivileges=", "\nPrivateTmp=", "\nProtectSystem=", "\nUMask="} {
			if strings.Contains(unit, drift) {
				t.Errorf("unit template %q sets %s itself instead of through the sandbox", description, strings.TrimSpace(drift))
			}
		}
		templates++
	}
	if !strings.Contains(source, `"${sandbox_properties[@]}" -- "$@"`) {
		t.Error("package commands do not run inside the tenant sandbox")
	}
	if templates != 4 {
		t.Fatalf("checked %d unit templates, want 4", templates)
	}
}
