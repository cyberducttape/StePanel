package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/sdk/go/stepanel"
)

func TestDefaultCLIURLUsesPublicNativeEndpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cli-endpoint")
	if err := os.WriteFile(path, []byte("http://[::1]:8123\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := defaultCLIURL(path); got != "http://[::1]:8123" {
		t.Fatalf("defaultCLIURL = %q", got)
	}
	if err := os.WriteFile(path, []byte("http://0.0.0.0:8123\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := defaultCLIURL(path); got != "http://127.0.0.1:8123" {
		t.Fatalf("custom endpoint = %q", got)
	}
	if got := defaultCLIURL(filepath.Join(dir, "missing")); got != "http://127.0.0.1:8080" {
		t.Fatalf("development default = %q", got)
	}
}

func TestCommandPath(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
		ok   bool
	}{
		{name: "production doctor", args: []string{"doctor", "--production"}, want: "/api/v1/admin/production-readiness", ok: true},
		{name: "doctor defaults to production report", args: []string{"doctor"}, want: "/api/v1/admin/production-readiness", ok: true},
		{name: "doctor json output", args: []string{"doctor", "--json"}, want: "/api/v1/admin/production-readiness", ok: true},
		{name: "job watch", args: []string{"jobs", "watch", "site-create-1"}, want: "/api/v1/jobs/site-create-1", ok: true},
		{name: "site inspect", args: []string{"site", "inspect", "example"}, want: "/api/v1/sites/overview/example", ok: true},
		{name: "unknown mutation", args: []string{"site", "delete", "example"}, ok: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := commandPath(test.args)
			if ok != test.ok || got != test.want {
				t.Fatalf("commandPath(%v) = %q, %v; want %q, %v", test.args, got, ok, test.want, test.ok)
			}
		})
	}
}

func TestInstallExternalLoginConfirmationIsAvailableInShellCompletions(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		t.Run(shell, func(t *testing.T) {
			var output bytes.Buffer
			if err := writeCompletion(shell, &output); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "confirm-external-login") {
				t.Fatalf("%s completion does not include install confirmation command:\n%s", shell, output.String())
			}
		})
	}
}

func TestSummarizeRecoveryJournal(t *testing.T) {
	tests := []struct {
		name          string
		journal       string
		mutation      bool
		committed     bool
		acknowledged  bool
		panelHostname string
		wantErr       bool
	}{
		{
			name:    "read-only preflight can be retried",
			journal: "2026-12-04T12:00:00Z\tinventory\tstarted\tretained\thost\n2026-12-04T12:00:01Z\tpreflight\tcomplete\tretained\tchecks passed\n",
		},
		{
			name:     "unfinished mutation requires review",
			journal:  "2026-12-04T12:00:00Z\tdependency_installation\tstarted\tmanual\tpackages may remain\n",
			mutation: true,
		},
		{
			name: "completed transaction retains its committed hostname",
			journal: "2026-12-04T12:00:00Z\tinventory\tstarted\tretained\thost\n" +
				"2026-12-04T12:00:01Z\tpreflight\tcomplete\tretained\tpanel_hostname=panel.example.test offsite_target=backup:stepanel\n" +
				"2026-12-04T12:00:02Z\tdependency_installation\tstarted\tmanual\tpackages\n" +
				"2026-12-04T12:01:00Z\tcommit\tcomplete\tmanual\tcommitted\n",
			mutation:      true,
			committed:     true,
			panelHostname: "panel.example.test",
		},
		{
			name:         "operator acknowledgement resolves review gate",
			journal:      "2026-12-04T12:00:00Z\tconfiguration\tstarted\tpartial\tconfiguration may remain\n2026-12-04T12:01:00Z\trecovery\tacknowledged\tmanual\toperator reviewed\n",
			mutation:     true,
			acknowledged: true,
		},
		{name: "malformed record fails closed", journal: "not a journal record\n", wantErr: true},
		{name: "truncated tail fails closed", journal: "2026-12-04T12:00:00Z\tdependency_installation\tstarted\tmanual\tpartial", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := summarizeRecoveryJournal(strings.NewReader(test.journal))
			if (err != nil) != test.wantErr {
				t.Fatalf("summarizeRecoveryJournal error = %v, wantErr %v", err, test.wantErr)
			}
			if err != nil {
				return
			}
			if got.Mutation != test.mutation || got.Committed != test.committed || got.Acknowledged != test.acknowledged || got.PanelHostname != test.panelHostname {
				t.Fatalf("summary = %+v; want mutation=%v committed=%v acknowledged=%v hostname=%q", got, test.mutation, test.committed, test.acknowledged, test.panelHostname)
			}
		})
	}
}

func TestParsePreviousInstallAnswerRequiresExplicitChoice(t *testing.T) {
	tests := []struct {
		input string
		want  bool
		valid bool
	}{
		{input: "y", want: true, valid: true},
		{input: " YES ", want: true, valid: true},
		{input: "n", want: false, valid: true},
		{input: "No", want: false, valid: true},
		{input: "", valid: false},
		{input: "maybe", valid: false},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			got, err := parsePreviousInstallAnswer(test.input)
			if (err == nil) != test.valid {
				t.Fatalf("parsePreviousInstallAnswer(%q) error = %v; valid = %v", test.input, err, test.valid)
			}
			if err == nil && got != test.want {
				t.Fatalf("parsePreviousInstallAnswer(%q) = %v; want %v", test.input, got, test.want)
			}
		})
	}
}

func TestRecoveryJournalSummaryClassifiesHostChangesAndRollback(t *testing.T) {
	journal := strings.NewReader("2026-12-04T12:00:00Z\tconfiguration\tstarted\tmanual\tSMTP_PASSWORD=must-not-appear\n" +
		"2026-12-04T12:00:01Z\tactivation\tstarted\tpartial\tservice state may change\n" +
		"2026-12-04T12:00:02Z\trecovery\tstarted\tpartial\trestoring registered files\n")
	summary, err := summarizeRecoveryJournal(journal)
	if err != nil {
		t.Fatal(err)
	}
	if !summary.Mutation || !summary.RollbackAttempted {
		t.Fatalf("mutation/rollback classification = %+v", summary)
	}
	if !slices.Contains(summary.ManualPhases, "configuration") || !slices.Contains(summary.ChangedPhases, "activation") {
		t.Fatalf("phase classification = %+v", summary)
	}
}

func TestInstallationStatusAndPlanUseOperatorLabels(t *testing.T) {
	state := installationState{
		InstallationID:    "test-id",
		State:             "partially_configured",
		CurrentPhase:      "first_login_verification",
		CompletedPhases:   []string{"host_discovery"},
		PendingPhases:     []string{"first_login_verification", "first_website"},
		NeedsRevalidation: []string{"public_dns", "trusted_https"},
	}
	checks := []installationCheck{
		{Name: "external login", Status: "PENDING", Detail: "from a separate network, open https://panel.example.test/login, then run `sudo stepanelctl install confirm-external-login`"},
		{Name: "trusted HTTPS and reverse proxy", Status: "PASS"},
	}
	var status bytes.Buffer
	if err := printInstallationStatus(state, &status); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Setup in progress", "Verify panel access", "Host discovery", "Create your first website", "Public DNS, Trusted HTTPS"} {
		if !strings.Contains(status.String(), want) {
			t.Errorf("status output missing %q:\n%s", want, status.String())
		}
	}
	if strings.Contains(status.String(), "first_login_verification") || strings.Contains(status.String(), "partially_configured") {
		t.Errorf("status output leaked internal identifiers:\n%s", status.String())
	}

	var plan bytes.Buffer
	if err := printInstallationPlan(state, checks, &plan); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Setup in progress", "Choose your hosting setup", "Test backup recovery", "Next steps:", "External login access (PENDING)", "sudo stepanelctl install confirm-external-login"} {
		if !strings.Contains(plan.String(), want) {
			t.Errorf("plan output missing %q:\n%s", want, plan.String())
		}
	}
}

func TestExternalLoginMustBeConfirmedForFirstLoginPhase(t *testing.T) {
	state := installationState{
		InstallationID:    "test-installation",
		State:             "partially_configured",
		PanelHostname:     "panel.example.test",
		CompletedPhases:   append([]string(nil), installationPhases[:7]...),
		NeedsRevalidation: []string{"external_login"},
	}
	checks := []installationCheck{
		{Name: "stepanel-root-broker.service", Status: "PASS"},
		{Name: "stepanel.service", Status: "PASS"},
		{Name: "stepanel-worker.service", Status: "PASS"},
		{Name: "panel readiness", Status: "PASS"},
		{Name: "public DNS", Status: "PASS"},
		{Name: "trusted HTTPS and reverse proxy", Status: "PASS"},
		{Name: "external login", Status: "PENDING"},
		{Name: "offsite backup access", Status: "PASS"},
		{Name: "notification delivery", Status: "PASS"},
		{Name: "first website", Status: "PASS"},
		{Name: "recovery verification", Status: "PASS"},
	}

	status := applyInstallationProgress(state, checks)
	if status.CurrentPhase != "first_login_verification" {
		t.Fatalf("current phase = %q, want first_login_verification", status.CurrentPhase)
	}
	if !strings.Contains(strings.Join(status.NeedsRevalidation, ","), "external_login") {
		t.Fatalf("external login was not left for revalidation: %v", status.NeedsRevalidation)
	}
	if check := externalLoginCheck(status); check.Status != "PENDING" || !strings.Contains(check.Detail, "confirm-external-login") {
		t.Fatalf("unconfirmed external login check = %+v", check)
	}

	state.ExternalLoginHostname = state.PanelHostname
	state.ExternalLoginVerifiedAt = "2026-12-05T12:00:00Z"
	checks[6].Status = "PASS"
	verified := applyInstallationProgress(state, checks)
	if verified.CurrentPhase != "complete" || verified.State != "complete" {
		t.Fatalf("confirmed installation status = %+v; want complete", verified)
	}
	if len(verified.NeedsRevalidation) != 0 {
		t.Fatalf("verified external login remains stale: %v", verified.NeedsRevalidation)
	}
	if check := externalLoginCheck(verified); check.Status != "PASS" {
		t.Fatalf("verified external login check = %+v", check)
	}
}

func TestTrustedHTTPSLoginCheckRequiresStePanelLoginPage(t *testing.T) {
	validPage := "<!doctype html><title>Sign in · StePanel</title><input id=\"username\" name=\"username\">"
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{name: "StePanel login page", status: http.StatusOK, body: validPage, want: true},
		{name: "unrelated 200 page", status: http.StatusOK, body: "<title>Default proxy page</title>", want: false},
		{name: "login form without StePanel identity", status: http.StatusOK, body: `<input id="username" name="username">`, want: false},
		{name: "redirect not followed", status: http.StatusFound, body: validPage, want: false},
		{name: "no content", status: http.StatusNoContent, body: "", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := &http.Response{StatusCode: test.status, Body: io.NopCloser(strings.NewReader(test.body))}
			if got := trustedHTTPSLoginResponse(response); got != test.want {
				t.Fatalf("trustedHTTPSLoginResponse() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestTrustedHTTPSRedirectStaysOnPanelOrigin(t *testing.T) {
	for _, test := range []struct {
		name string
		url  string
		want bool
	}{
		{name: "same host", url: "https://panel.example.test/login/", want: true},
		{name: "same host explicit TLS port", url: "https://panel.example.test:443/login/", want: true},
		{name: "HTTP downgrade", url: "http://panel.example.test/login/", want: false},
		{name: "foreign host", url: "https://login.example.test/login/", want: false},
		{name: "nonstandard port", url: "https://panel.example.test:8443/login/", want: false},
		{name: "userinfo", url: "https://panel.example.test@evil.example/login/", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.url, nil)
			if got := trustedHTTPSRedirect(request, "panel.example.test"); got != test.want {
				t.Fatalf("trustedHTTPSRedirect(%q) = %v, want %v", test.url, got, test.want)
			}
		})
	}
}

func TestProbeTrustedHTTPSLoginChecksFinalResponse(t *testing.T) {
	validPage := "<!doctype html><title>Sign in · StePanel</title><input id=\"username\" name=\"username\">"
	mode := "valid"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "valid":
			_, _ = io.WriteString(w, validPage)
		case "wrong-page":
			_, _ = io.WriteString(w, "<title>Default proxy page</title>")
		case "foreign-redirect":
			http.Redirect(w, r, "https://elsewhere.invalid/login", http.StatusFound)
		}
	}))
	defer server.Close()

	client := server.Client()
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !trustedHTTPSRedirect(request, "127.0.0.1") {
			return errors.New("redirect left panel origin")
		}
		return nil
	}

	for _, test := range []struct {
		name    string
		mode    string
		wantOK  bool
		wantErr bool
	}{
		{name: "sign-in page", mode: "valid", wantOK: true},
		{name: "unrelated 200 page", mode: "wrong-page"},
		{name: "foreign redirect", mode: "foreign-redirect", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			mode = test.mode
			ok, _, err := probeTrustedHTTPSLogin(client, server.URL+"/login")
			if (err != nil) != test.wantErr || ok != test.wantOK {
				t.Fatalf("probeTrustedHTTPSLogin() = (%v, %v), want (%v, err=%v)", ok, err, test.wantOK, test.wantErr)
			}
		})
	}
}

func TestTrustedHTTPSFailureGuidanceClassifiesInfrastructureCauses(t *testing.T) {
	state := installationState{PanelHostname: "panel.example.test", Profile: map[string]string{"web_server": "caddy"}}
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "certificate verification", err: &tls.CertificateVerificationError{Err: errors.New("unknown authority")}, want: "certificate is untrusted"},
		{name: "public DNS", err: &net.DNSError{Err: "no such host", Name: state.PanelHostname, IsNotFound: true}, want: "public A and AAAA records"},
		{name: "refused port", err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, want: "inbound TCP 443"},
		{name: "timeout including IPv6 path", err: context.DeadlineExceeded, want: "advertised IPv6 address"},
		{name: "proxy redirect", err: errors.New("panel login route redirected away from the same-host HTTPS origin"), want: "CDN/reverse-proxy"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := trustedHTTPSFailureDetailForError(state, test.err.Error(), test.err)
			if !strings.Contains(got, test.want) {
				t.Fatalf("trustedHTTPSFailureDetailForError() = %q, want guidance containing %q", got, test.want)
			}
		})
	}
}

func TestStagingInstallDefersOffsiteBackupCheck(t *testing.T) {
	staging := installationState{
		State:   "partially_configured",
		Profile: map[string]string{"install_profile": "staging-only"},
		CompletedPhases: []string{
			"host_discovery", "installation_profile", "dependency_preflight",
			"administrator_enrollment", "change_review",
		},
		NeedsRevalidation: []string{"offsite_backup_access"},
	}
	check := verifyInstallationOffsiteStorage(staging)
	if check.Status != "DEFERRED" {
		t.Fatalf("staging offsite check = %+v, want DEFERRED", check)
	}
	checks := []installationCheck{
		check,
		{Name: "notification delivery", Status: "PASS"},
	}
	progress := applyInstallationProgress(staging, checks)
	if !containsInstallationPhase(progress.CompletedPhases, "storage_and_notifications") {
		t.Fatalf("staging storage phase remained pending: %+v", progress)
	}
	if containsInstallationPhase(progress.NeedsRevalidation, "offsite_backup_access") {
		t.Fatalf("intentionally deferred staging backup remains marked for revalidation: %v", progress.NeedsRevalidation)
	}

	production := installationState{Profile: map[string]string{"install_profile": "production"}}
	if got := verifyInstallationOffsiteStorage(production); got.Status != "PENDING" {
		t.Fatalf("production offsite check = %+v, want PENDING", got)
	}
}

func containsInstallationPhase(phases []string, target string) bool {
	for _, phase := range phases {
		if phase == target {
			return true
		}
	}
	return false
}

func TestInstallDoctorReportsSupportedPackageRemediation(t *testing.T) {
	for _, test := range []struct {
		name, id, idLike, wantManager string
	}{
		{name: "Ubuntu", id: "ubuntu", wantManager: "apt"},
		{name: "RHEL derivative", id: "oracle", idLike: "fedora rhel", wantManager: "dnf"},
		{name: "unsupported", id: "arch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, supported := installDoctorPackageManager(test.id, test.idLike)
			if supported != (test.wantManager != "") || manager != test.wantManager {
				t.Fatalf("package manager = %q, supported=%v; want %q", manager, supported, test.wantManager)
			}
		})
	}

	for _, test := range []struct{ command, manager, want string }{
		{"python3", "apt", "python3"},
		{"sha256sum", "dnf", "coreutils"},
		{"findmnt", "apt", "util-linux"},
		{"ss", "apt", "iproute2"},
		{"ss", "dnf", "iproute"},
		{"ss", "unknown", ""},
	} {
		if got := installDoctorPackage(test.command, test.manager); got != test.want {
			t.Errorf("package for %s on %s = %q, want %q", test.command, test.manager, got, test.want)
		}
	}
}

func TestInstallDoctorDiskThresholdMatchesBuildPreflight(t *testing.T) {
	if got := installDoctorMinimumSpaceMiB("/tmp", "/tmp"); got != 2048 {
		t.Fatalf("temporary space threshold = %d MiB, want 2048", got)
	}
	if got := installDoctorMinimumSpaceMiB("/var", "/tmp"); got != 512 {
		t.Fatalf("/var space threshold = %d MiB, want 512", got)
	}
	if got := installDoctorMinimumSpaceMiB("/var", "/var"); got != 2048 {
		t.Fatalf("shared temporary filesystem threshold = %d MiB, want 2048", got)
	}
}

func TestExternalLoginConfirmationIsBoundToExactHostname(t *testing.T) {
	if !externalLoginConfirmationMatches("EXTERNAL LOGIN VERIFIED panel.example.test\n", "panel.example.test") {
		t.Fatal("expected exact hostname confirmation to match")
	}
	for _, input := range []string{
		"EXTERNAL LOGIN VERIFIED other.example.test",
		"EXTERNAL LOGIN VERIFIED panel.example.test extra",
		"external login verified panel.example.test",
	} {
		if externalLoginConfirmationMatches(input, "panel.example.test") {
			t.Errorf("confirmation %q unexpectedly matched", input)
		}
	}
	if externalLoginConfirmationMatches("EXTERNAL LOGIN VERIFIED ", "") {
		t.Fatal("empty hostname must never be confirmable")
	}
}

func TestExternalLoginConfirmationExpiresWhenHostnameChanges(t *testing.T) {
	check := externalLoginCheck(installationState{
		PanelHostname:           "new.example.test",
		ExternalLoginHostname:   "old.example.test",
		ExternalLoginVerifiedAt: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
	})
	if check.Status != "PENDING" || !strings.Contains(check.Detail, "new.example.test") {
		t.Fatalf("hostname change did not require a new external check: %+v", check)
	}
}

func TestInterruptedInstallResumeShowsAcknowledgementAndSavedRetry(t *testing.T) {
	state := installationState{
		State:         "requires_attention",
		SourceJournal: "20261205T071000Z-42.tsv",
		InstallerPath: "/srv/StePanel checkout/install.sh",
		SettingsPath:  "/srv/StePanel checkout/answers with 'quotes.env",
	}
	var output bytes.Buffer
	printInstallationRecoveryGuidance(state, &output)
	text := output.String()
	for _, want := range []string{
		"20261205T071000Z-42.tsv",
		"sudo stepanelctl install acknowledge-recovery",
		"Then retry without repeating the setup questions:",
		`sudo '/srv/StePanel checkout/install.sh' --config '/srv/StePanel checkout/answers with '\''quotes.env'`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("recovery guidance missing %q:\n%s", want, text)
		}
	}
	if strings.Index(text, "acknowledge-recovery") > strings.Index(text, "Then retry") {
		t.Errorf("recovery guidance retries before acknowledgment:\n%s", text)
	}
}

func TestInterruptedInstallPlanShowsRecoveryWithoutLiveProbes(t *testing.T) {
	state := installationState{
		State:         "requires_attention",
		SourceJournal: "20261205T071000Z-42.tsv",
		InstallerPath: "/srv/StePanel/install.sh",
		SettingsPath:  "/srv/StePanel/answers.env",
	}
	checksCalled := false
	var output bytes.Buffer
	if err := runInstallationPlan(state, func() []installationCheck {
		checksCalled = true
		return []installationCheck{{Name: "offsite backup access", Status: "PASS"}}
	}, &output); err != nil {
		t.Fatal(err)
	}
	if checksCalled {
		t.Fatal("interrupted install plan ran live service or storage probes")
	}
	for _, want := range []string{
		"20261205T071000Z-42.tsv",
		"sudo stepanelctl install acknowledge-recovery",
		"sudo '/srv/StePanel/install.sh' --config '/srv/StePanel/answers.env'",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("interrupted plan missing %q:\n%s", want, output.String())
		}
	}
}

func TestInterruptedInstallStatusPrioritizesRecoveryGuidance(t *testing.T) {
	state := installationState{
		InstallationID: "install-1",
		State:          "requires_attention",
		SourceJournal:  "20261205T071000Z-42.tsv",
	}
	var output bytes.Buffer
	if err := printInterruptedInstallationStatus(state, &output); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Needs recovery review",
		"Recovery required:",
		"20261205T071000Z-42.tsv",
		"sudo stepanelctl install acknowledge-recovery",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("interrupted status missing %q:\n%s", want, output.String())
		}
	}
}

func TestInstallationRecoveryReportCheckIsActionable(t *testing.T) {
	check := installationRecoveryCheck(installationState{
		State:         "requires_attention",
		SourceJournal: "20261205T071000Z-42.tsv",
	})
	if check.Name != "installation recovery" || check.Status != "PENDING" || !strings.Contains(check.Detail, "sudo stepanelctl install acknowledge-recovery") {
		t.Fatalf("recovery report check is not actionable: %+v", check)
	}
}

func TestInstallationRecoveryReportSeparatesCommittedPreviewAndInterruptedJournals(t *testing.T) {
	state := installationState{State: "operational"}
	committed := &namedRecoveryJournal{
		Name:    "20261206T100000Z.tsv",
		Summary: recoveryJournalSummary{Mutation: true, Committed: true, ChangedPhases: []string{"services"}},
	}
	preview := &namedRecoveryJournal{Name: "20261206T110000Z.tsv", Summary: recoveryJournalSummary{}}
	report := installationRecoveryReportForJournals(state, installationJournalReportSnapshot{
		Latest: preview, Committed: committed, NonMutating: preview,
	})
	if report.Status != "committed" || report.Journal != committed.Name || report.LatestCommittedJournal != committed.Name || report.LatestNonMutatingJournal != preview.Name || !report.HostChangesObserved {
		t.Fatalf("read-only preview displaced committed installation report: %+v", report)
	}
	olderAttempt := &namedRecoveryJournal{Name: "20261206T090000Z.tsv", Summary: recoveryJournalSummary{Mutation: true}}
	if pendingRecoveryJournal(installationJournalReportSnapshot{Latest: preview, Committed: committed, Pending: olderAttempt}) != nil {
		t.Fatal("a completed later installation was treated as pending recovery")
	}

	pending := &namedRecoveryJournal{
		Name:    "20261206T120000Z.tsv",
		Summary: recoveryJournalSummary{Mutation: true, RollbackAttempted: true, RetainedPhases: []string{"packages"}},
	}
	laterPreview := &namedRecoveryJournal{Name: "20261206T130000Z.tsv", Summary: recoveryJournalSummary{}}
	report = installationRecoveryReportForJournals(state, installationJournalReportSnapshot{
		Latest: laterPreview, Committed: committed, Pending: pending, NonMutating: laterPreview,
	})
	if report.Status != "interrupted" || report.Journal != pending.Name || report.PendingRecoveryJournal != pending.Name || report.LatestCommittedJournal != committed.Name || report.LatestNonMutatingJournal != laterPreview.Name || !report.RollbackAttempted || len(report.Retained) != 1 {
		t.Fatalf("pending mutation and read-only preview were not reported separately: %+v", report)
	}
	acknowledged := &namedRecoveryJournal{
		Name:    "20261206T140000Z.tsv",
		Summary: recoveryJournalSummary{Mutation: true, Acknowledged: true},
	}
	report = installationRecoveryReportForJournals(state, installationJournalReportSnapshot{Pending: acknowledged, Latest: acknowledged})
	if report.RecoveryState != "acknowledged" || !report.Acknowledged || !report.ReadyToResume || report.ManualRemediationRequired {
		t.Fatalf("acknowledged recovery was not made explicit and resumable: %+v", report)
	}
	needsManual := &namedRecoveryJournal{
		Name:    "20261206T150000Z.tsv",
		Summary: recoveryJournalSummary{Mutation: true, Acknowledged: true, ManualPhases: []string{"services"}},
	}
	report = installationRecoveryReportForJournals(state, installationJournalReportSnapshot{Pending: needsManual, Latest: needsManual})
	if report.RecoveryState != "acknowledged" || !report.Acknowledged || report.ManualRemediationRequired || !report.ReadyToResume {
		t.Fatalf("acknowledgment did not clear historical remediation flags: %+v", report)
	}
	if got := pendingRecoveryJournal(installationJournalReportSnapshot{Latest: laterPreview, Committed: committed, Pending: pending}); got == nil || got.Name != pending.Name {
		t.Fatalf("latest read-only preview hid pending mutation: %+v", got)
	}

	report = installationRecoveryReportForJournals(installationState{}, installationJournalReportSnapshot{Latest: preview, NonMutating: preview})
	if report.Status != "no_host_changes_recorded" || report.Journal != preview.Name {
		t.Fatalf("preview-only host was misclassified: %+v", report)
	}
}

func TestInterruptedInstallDiagnosticsDoNotRunLiveProbes(t *testing.T) {
	state := installationState{
		InstallationID: "install-1",
		State:          "requires_attention",
		SourceJournal:  "20261205T071000Z-42.tsv",
	}
	tests := []struct {
		name    string
		run     func(installationState, func() []installationCheck, io.Writer) error
		wantErr bool
	}{
		{name: "status", run: runInstallationStatus},
		{name: "plan", run: runInstallationPlan},
		{name: "verify", run: runInstallationVerification, wantErr: true},
		{name: "resume", run: runInstallationResume, wantErr: true},
		{name: "report", run: runInstallationReport},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			probes := 0
			var output bytes.Buffer
			err := test.run(state, func() []installationCheck {
				probes++
				return []installationCheck{{Name: "offsite backup access", Status: "PASS"}}
			}, &output)
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
			if probes != 0 {
				t.Fatalf("ran %d live checks before recovery acknowledgment", probes)
			}
			for _, want := range []string{"20261205T071000Z-42.tsv", "acknowledge-recovery"} {
				if !strings.Contains(output.String(), want) {
					t.Errorf("recovery output missing %q:\n%s", want, output.String())
				}
			}
		})
	}
}

func TestAmbiguousInstallDiagnosticsDoNotRunLiveProbes(t *testing.T) {
	state := installationState{State: "ambiguous", CurrentPhase: "host_discovery"}
	tests := []struct {
		name    string
		run     func(installationState, func() []installationCheck, io.Writer) error
		wantErr bool
	}{
		{name: "status", run: runInstallationStatus},
		{name: "plan", run: runInstallationPlan},
		{name: "verify", run: runInstallationVerification, wantErr: true},
		{name: "resume", run: runInstallationResume, wantErr: true},
		{name: "report", run: runInstallationReport},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			probes := 0
			var output bytes.Buffer
			err := test.run(state, func() []installationCheck {
				probes++
				return []installationCheck{{Name: "offsite backup access", Status: "PASS"}}
			}, &output)
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
			if probes != 0 {
				t.Fatalf("ran %d live checks for an unclassified installation", probes)
			}
			if !strings.Contains(output.String(), "Manual review required") && !strings.Contains(output.String(), "installation recovery") {
				t.Fatalf("ambiguous installation output omitted its review gate:\n%s", output.String())
			}
			if test.name != "report" {
				for _, want := range []string{"install-journal", "INSTALLER_RECOVERY.md"} {
					if !strings.Contains(output.String(), want) {
						t.Errorf("review output missing %q:\n%s", want, output.String())
					}
				}
			}
		})
	}
}

func TestLiveInstallChecksDiscloseOAuthRefreshSideEffect(t *testing.T) {
	state := installationState{InstallationID: "install-1", State: "partially_configured"}
	checks := func() []installationCheck {
		return []installationCheck{{Name: "offsite backup access", Status: "PASS", Detail: "an OAuth refresh may have been saved"}}
	}
	for _, test := range []struct {
		name string
		run  func(installationState, func() []installationCheck, io.Writer) error
	}{
		{name: "status", run: runInstallationStatus},
		{name: "plan", run: runInstallationPlan},
		{name: "verify", run: runInstallationVerification},
		{name: "resume", run: runInstallationResume},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := test.run(state, checks, &output); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"Live checks query public DNS", "Rclone may refresh and save OAuth credentials"} {
				if !strings.Contains(output.String(), want) {
					t.Errorf("%s output missing %q:\n%s", test.name, want, output.String())
				}
			}
		})
	}
	var report bytes.Buffer
	if err := runInstallationReport(state, checks, &report); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report.String(), "OAuth refresh may have been saved") {
		t.Fatalf("report omitted the backup credential side effect:\n%s", report.String())
	}
}

func TestInterruptedInstallResumeExplainsRetryWithoutSavedSettings(t *testing.T) {
	state := installationState{
		State:         "requires_attention",
		SourceJournal: "20261205T071000Z-42.tsv",
		InstallerPath: "/srv/StePanel/install.sh",
	}
	var output bytes.Buffer
	printInstallationRecoveryGuidance(state, &output)
	text := output.String()
	if !strings.Contains(text, "with the corrected settings") || !strings.Contains(text, "sudo '/srv/StePanel/install.sh'") {
		t.Errorf("recovery guidance missing explicit-config fallback:\n%s", text)
	}
	if strings.Contains(text, "without repeating the setup questions") || strings.Contains(text, "--config") {
		t.Errorf("recovery guidance claims saved settings when no file was recorded:\n%s", text)
	}
}

func TestRenderReadinessReportExplainsFailuresAndNextSteps(t *testing.T) {
	var output bytes.Buffer
	report := readinessReport{
		IsProduction:  true,
		OverallStatus: "critical",
		Checks: []readinessCheck{
			{Name: "Root Broker", Status: "fail", Message: "broker socket is unavailable", Remediation: "Start the configured broker and verify its socket"},
			{Name: "Backup Storage", Status: "warning", Message: "remote restore has not been verified"},
		},
	}
	if err := renderReadinessReport(&output, report); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"StePanel readiness: CRITICAL (production mode)",
		"[FAIL] Root Broker",
		"broker socket is unavailable",
		"Next: Start the configured broker and verify its socket",
		"[WARNING] Backup Storage",
		"remote restore has not been verified",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("doctor output missing %q:\n%s", want, output.String())
		}
	}
}

func TestReadinessReportFailureExitPolicy(t *testing.T) {
	for _, test := range []struct {
		status string
		failed bool
	}{
		{status: "healthy", failed: false},
		{status: "degraded", failed: false},
		{status: "critical", failed: true},
		{status: "not_ready", failed: true},
		{status: "unknown", failed: true},
		{status: "", failed: true},
	} {
		if got := readinessReportFailed(readinessReport{OverallStatus: test.status}); got != test.failed {
			t.Errorf("status %q: failed = %v, want %v", test.status, got, test.failed)
		}
	}
}

func TestDoctorShowsReadableAndJSONReportsAndFailsNotReady(t *testing.T) {
	const body = `{"is_production":true,"overall_status":"critical","checks":[{"name":"Root Broker","status":"fail","severity":"critical","message":"socket is unavailable","remediation":"Start the broker"}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/production-readiness" {
			t.Errorf("doctor request = %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{name: "human", want: "[FAIL] Root Broker"},
		{name: "json", args: []string{"--json"}, want: `"overall_status":"critical"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output, errorsOut bytes.Buffer
			err := doctor(stepanel.New(server.URL, "test-token"), context.Background(), test.args, &output, &errorsOut)
			if err == nil || !strings.Contains(err.Error(), "readiness is critical") {
				t.Fatalf("doctor error = %v, want critical readiness", err)
			}
			if !strings.Contains(output.String(), test.want) {
				t.Fatalf("doctor output missing %q:\n%s", test.want, output.String())
			}
		})
	}
}

func TestDoctorHelpExitsSuccessfullyWithoutRequest(t *testing.T) {
	var output, errorsOut bytes.Buffer
	err := doctor(nil, context.Background(), []string{"--help"}, &output, &errorsOut)
	if err != nil {
		t.Fatalf("doctor --help error = %v", err)
	}
	for _, want := range []string{"Usage of doctor:", "-production", "-json"} {
		if !strings.Contains(errorsOut.String(), want) {
			t.Errorf("doctor help missing %q:\n%s", want, errorsOut.String())
		}
	}
}

func TestSubcommandHelpExitsSuccessfullyWithoutPanel(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "site create", args: []string{"site", "create", "--help"}},
		{name: "backup list", args: []string{"backup", "list", "--help"}},
		{name: "migration inspect", args: []string{"migration", "inspect", "--help"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output, errorsOut bytes.Buffer
			err := runCLI("http://127.0.0.1:1", "", test.args, nil, &output, &errorsOut)
			if err != nil {
				t.Fatalf("help command error = %v", err)
			}
		})
	}
}

func TestVerifyOffsiteStorageRefusesOptionLikeTargets(t *testing.T) {
	for _, target := range []string{"--config=/tmp/x:y", "-vv", "no-remote-separator", "s3:bucket\nother"} {
		check := verifyOffsiteStorage(target)
		if check.Status != "PENDING" || !strings.Contains(check.Detail, "not an rclone remote") {
			t.Errorf("verifyOffsiteStorage(%q) = %+v, want a refusal before running rclone", target, check)
		}
	}
}

// A fresh server has no API token: doctor runs the host checks and explains
// how to get the full report instead of failing to reach the API.
func TestDoctorWithoutTokenRunsHostChecks(t *testing.T) {
	previous := hostDoctor
	t.Cleanup(func() { hostDoctor = previous })
	ran := false
	hostDoctor = func(out io.Writer) error {
		ran = true
		_, err := io.WriteString(out, "Live verification:\n")
		return err
	}
	var output, errorsOut bytes.Buffer
	if err := run("http://127.0.0.1:1", "", []string{"doctor"}, strings.NewReader(""), &output, &errorsOut); err != nil {
		t.Fatalf("doctor without token = %v\n%s", err, output.String())
	}
	if !ran || !strings.Contains(output.String(), "No STEPANEL_TOKEN is set") || !strings.Contains(output.String(), "Temporary read-only API access") || !strings.Contains(output.String(), "Live verification:") {
		t.Fatalf("doctor without token output:\n%s", output.String())
	}
	ran = false
	output.Reset()
	err := run("http://127.0.0.1:1", "", []string{"doctor", "--json"}, strings.NewReader(""), &output, &errorsOut)
	if err == nil || !strings.Contains(err.Error(), "needs STEPANEL_TOKEN") || ran {
		t.Fatalf("doctor --json without token = %v, host checks ran = %v", err, ran)
	}
	if err := run("http://127.0.0.1:1", "", []string{"doctor", "--help"}, strings.NewReader(""), &output, &errorsOut); err != nil || ran {
		t.Fatalf("doctor --help without token = %v, host checks ran = %v", err, ran)
	}
}

// site create --wait for a deploying template succeeds only when the
// deployment the creation queued also completes.
func TestSiteCreateWaitFollowsTheDeploymentJob(t *testing.T) {
	for _, test := range []struct {
		name        string
		creation    string
		deployment  string
		wantErr     string
		wantPolling bool
	}{
		{name: "deployment completes", creation: `{"state":"completed","output":{"deployment_job_id":"deploy-1"}}`, deployment: `{"state":"completed"}`, wantPolling: true},
		{name: "deployment fails", creation: `{"state":"completed","output":{"deployment_job_id":"deploy-1"}}`, deployment: `{"state":"failed","error":"npm start failed"}`, wantErr: "failed", wantPolling: true},
		{name: "deployment missing", creation: `{"state":"completed","output":{}}`, wantErr: "names no deployment job"},
		{name: "creation fails", creation: `{"state":"failed"}`, wantErr: "failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			deploymentPolled := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sites"):
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"job_id":"create-1","site":"app","template":"node"}`))
				case r.URL.Path == "/api/v1/jobs/create-1":
					_, _ = w.Write([]byte(test.creation))
				case r.URL.Path == "/api/v1/jobs/deploy-1":
					deploymentPolled = true
					_, _ = w.Write([]byte(test.deployment))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			var output bytes.Buffer
			args := []string{"--site", "app", "--template", "node", "--domain", "app.example.test", "--node-version", "22.11.0", "--port", "3000", "--backend", "http://127.0.0.1:3000", "--wait"}
			err := createSite(stepanel.New(server.URL, "test-token"), context.Background(), args, nil, &output)
			if test.wantErr == "" && err != nil {
				t.Fatalf("createSite: %v", err)
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("createSite error = %v, want %q", err, test.wantErr)
			}
			if deploymentPolled != test.wantPolling {
				t.Fatalf("deployment polled = %v, want %v", deploymentPolled, test.wantPolling)
			}
		})
	}
}

func TestSiteCreateRejectsUnknownTemplate(t *testing.T) {
	err := createSite(stepanel.New("http://127.0.0.1:1", "test-token"), context.Background(), []string{"--site", "app", "--template", "cobol"}, nil, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "unsupported --template") {
		t.Fatalf("err = %v", err)
	}
}
