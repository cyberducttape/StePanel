package setup

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestAlertSMTPHostMatchesRuntimeValidation(t *testing.T) {
	for _, host := range []string{"smtp.example.com", "mail.provider.test", "2001:db8::1"} {
		if err := validateAlertSMTPHost(host); err != nil {
			t.Errorf("valid SMTP host %q rejected: %v", host, err)
		}
	}
	for _, host := range []string{"", "smtp/example.com", `smtp\\example.com`, "smtp host"} {
		if err := validateAlertSMTPHost(host); err == nil {
			t.Errorf("invalid SMTP host %q accepted", host)
		}
	}
}

func TestAlertWebhookURLUsesRuntimeDestinationPolicy(t *testing.T) {
	for _, url := range []string{"https://alerts.example.test/hook", "https://hooks.example.com/v1/stepanel"} {
		if err := validateAlertWebhookURL(url); err != nil {
			t.Errorf("valid webhook URL %q rejected: %v", url, err)
		}
	}
	for _, url := range []string{
		"http://alerts.example.test/hook",
		"https://127.0.0.1/hook",
		"https://user:pass@alerts.example.test/hook",
		"https://localhost/hook",
		"https://alerts.example.test/hook#fragment",
	} {
		if err := validateAlertWebhookURL(url); err == nil {
			t.Errorf("runtime-invalid webhook URL %q accepted", url)
		}
	}
}

// script feeds lines and secrets in order, failing the test if the guide
// asks for more input than scripted.
type script struct {
	lines   []string
	secrets []string
}

func (s *script) ReadLine() (string, error) {
	if len(s.lines) == 0 {
		return "", io.EOF
	}
	line := s.lines[0]
	s.lines = s.lines[1:]
	return line, nil
}

func (s *script) ReadSecret() (string, error) {
	if len(s.secrets) == 0 {
		return "", io.EOF
	}
	secret := s.secrets[0]
	s.secrets = s.secrets[1:]
	return secret, nil
}

type fakeHost struct {
	validCode    string
	codeChecks   int
	rclone       bool
	remotes      []string
	probeErrors  map[string]error
	probed       []string
	hashed       []string
	events       []string
	draws        byte
	supportTier  string
	supportErr   error
	configureErr error
	configures   int
	dns          map[string]DNSReport
	dnsErr       error
	dnsChecks    []string
}

func (h *fakeHost) HashPassword(password string) (string, error) {
	h.events = append(h.events, "password")
	h.hashed = append(h.hashed, password)
	return "hash-of-" + password, nil
}
func (h *fakeHost) VerifyTOTP(secret, code string, now time.Time) bool {
	h.events = append(h.events, "totp")
	h.codeChecks++
	return code == h.validCode && len(secret) == 32
}
func (h *fakeHost) Now() time.Time                    { return time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC) }
func (h *fakeHost) ClockStatus() (ClockStatus, error) { return ClockStatus{Synchronized: true}, nil }
func (h *fakeHost) Hostname() string                  { return "panel.example.org" }
func (h *fakeHost) Rclone() bool                      { return h.rclone }
func (h *fakeHost) RcloneRemotes() ([]string, error)  { return h.remotes, nil }
func (h *fakeHost) RcloneConfigFile() (string, error) { return "/root/.config/rclone/rclone.conf", nil }
func (h *fakeHost) ConfigureRclone() error {
	h.events = append(h.events, "configure-rclone")
	h.configures++
	if h.configureErr != nil {
		return h.configureErr
	}
	h.remotes = []string{"b2:"}
	return nil
}
func (h *fakeHost) ProbeOffsite(target string) error {
	h.events = append(h.events, "probe")
	h.probed = append(h.probed, target)
	return h.probeErrors[target]
}
func (h *fakeHost) SSHClientIP() string { return "203.0.113.10" }

// PanelDNS reports every name as pointing here unless a test sets dns.
func (h *fakeHost) PanelDNS(hostname string) (DNSReport, error) {
	h.dnsChecks = append(h.dnsChecks, hostname)
	if h.dnsErr != nil {
		return DNSReport{}, h.dnsErr
	}
	if report, ok := h.dns[hostname]; ok {
		return report, nil
	}
	return DNSReport{IPv4: []string{"198.51.100.7"}, ServerIPv4: []string{"198.51.100.7"}}, nil
}
func (h *fakeHost) SupportTier(webServer, dbEngine string) (string, error) {
	h.events = append(h.events, "support-tier")
	if h.supportErr != nil {
		return "", h.supportErr
	}
	if h.supportTier != "" {
		return h.supportTier, nil
	}
	if webServer == "caddy" && dbEngine == "mariadb" {
		return "RECOMMENDED BETA PROFILE: Ubuntu 24.04 + Caddy + MariaDB", nil
	}
	return "SUPPORT TIER: selected host and stack is outside the current six-combination installed-host smoke matrix.", nil
}
func (h *fakeHost) Random(n int) ([]byte, error) {
	h.draws++
	return bytes.Repeat([]byte{h.draws}, n), nil
}

func newHost() *fakeHost {
	return &fakeHost{validCode: "123456", rclone: true, remotes: []string{"b2:"}, probeErrors: map[string]error{}}
}

const password = "correct horse battery staple"

func run(t *testing.T, host *fakeHost, lines []string, secrets []string) (Answers, string, error) {
	t.Helper()
	var out bytes.Buffer
	answers, err := NewGuide(&script{lines: lines, secrets: secrets}, &out, host).Run()
	return answers, out.String(), err
}

func TestGuideAcceptsDefaults(t *testing.T) {
	host := newHost()
	answers, out, err := run(t, host,
		[]string{"", "", "", "", "", "123456", "", "", "", ""},
		[]string{password, password})
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, want := range []string{
		"Only exploring? Stop here and run `bash scripts/evaluate-local.sh`",
		"loopback-only demo without installing services or changing",
		"This wizard is for a native host installation",
		"Operator Beta, not production-certified",
		"Ubuntu 24.04 + Caddy + MariaDB",
		"Do you plan to use Git deployments for customer websites?",
		"mandatory user quotas remain required",
		"Recommended",
		"Caddy + MariaDB",
		"Scan this QR code in your authenticator app",
		"If scanning is unavailable, choose \"Enter a setup key\"",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("setup transcript missing support guidance %q", want)
		}
	}
	if !strings.ContainsAny(out, "▀▄█") {
		t.Fatal("setup transcript does not contain a terminal QR code")
	}
	if answers.PanelHostname != "panel.example.org" || answers.WebServer != "caddy" || answers.DBEngine != "mariadb" || answers.AdminUsername != "admin" {
		t.Fatalf("answers = %+v", answers)
	}
	if strings.Contains(out, "Web server\n") || strings.Contains(out, "Database server\n") || strings.Contains(out, "asks 7 short") {
		t.Fatalf("recommended profile still asks separate stack questions:\n%s", out)
	}
	if answers.AdminPasswordHash != "hash-of-"+password || len(answers.TOTPSecret) != 32 {
		t.Fatalf("credentials = %q %q", answers.AdminPasswordHash, answers.TOTPSecret)
	}
	if answers.GitDeploymentsIntended {
		t.Fatal("Git deployment intent should default to no")
	}
	if answers.OffsiteTarget != "b2:stepanel-backups" || host.probed[0] != "b2:stepanel-backups" || answers.RcloneConfig == "" {
		t.Fatalf("offsite = %q probed %v", answers.OffsiteTarget, host.probed)
	}
	if len(host.events) < 4 || host.events[0] != "support-tier" || host.events[1] != "probe" || host.events[2] != "password" || host.events[3] != "totp" {
		t.Fatalf("setup side effects ran in unexpected order: %v", host.events)
	}
	if len(answers.Keys) != len(generatedKeys) {
		t.Fatalf("keys = %d", len(answers.Keys))
	}
	for name, key := range answers.Keys {
		if len(key) != 64 {
			t.Fatalf("%s has %d characters", name, len(key))
		}
	}
	// No secret may appear in the transcript.
	for _, secret := range []string{password, answers.AdminPasswordHash, answers.Keys["STEPANEL_BACKUP_ENCRYPTION_KEY"]} {
		if strings.Contains(out, secret) {
			t.Fatalf("transcript leaks %q", secret)
		}
	}
}

func TestStagingOnlyGuideDoesNotRequireOrConfigureOffsiteStorage(t *testing.T) {
	host := newHost()
	host.rclone = false
	var out bytes.Buffer
	answers, err := NewGuideWithProfile(
		&script{lines: []string{"", "", "", "", "123456", "", "", "", ""}, secrets: []string{password, password}},
		&out, host, "staging-only",
	).Run()
	if err != nil {
		t.Fatalf("staging setup: %v\n%s", err, out.String())
	}
	if answers.InstallProfile != "staging-only" || answers.OffsiteTarget != "" || answers.RcloneConfig != "" {
		t.Fatalf("staging answers contain production storage configuration: %+v", answers)
	}
	for _, event := range host.events {
		if event == "configure-rclone" || event == "probe" {
			t.Fatalf("staging setup touched backup credentials: %v", host.events)
		}
	}
	env := map[string]string{}
	for _, pair := range answers.Env() {
		env[pair[0]] = pair[1]
	}
	if env["STEPANEL_INSTALL_PROFILE"] != "staging-only" || env["STEPANEL_REQUIRE_OFFSITE_BACKUP"] != "0" || env["STEPANEL_OFFSITE_TARGET"] != "" {
		t.Fatalf("staging settings are unsafe or incomplete: %#v", env)
	}
	for _, want := range []string{"STAGING-ONLY", "must not be hosted here", "not configured (staging only)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("staging setup output missing %q", want)
		}
	}
}

func TestGuideRepromptsInvalidAnswers(t *testing.T) {
	host := newHost()
	host.probeErrors["b2:bad"] = errors.New("access denied")
	answers, out, err := run(t, host,
		[]string{
			"1", "localhost", "not a host", "Panel.Example.COM", // direct DNS, then hostname: two rejections
			"custom",           // choose individual components
			"9", "apache", "n", // web server: invalid choice, then apache without certificates
			"3", "y", // PostgreSQL by number, acknowledge matrix warning
			"s3:x", "b2:bad", "y", "b2:sites", // offsite: unknown remote, failing probe, retry, good
			"bad user!", "ops", // username
			"12345", "000000", "123456", // TOTP: malformed, wrong, right
			"y", "y", "not-an-ip", "198.51.100.0/24 2001:db8::1", "y", "n", "y", // extras
			"", "y", "y", // skip alert setup, select Git deployments, then save
		},
		[]string{"short", "short", password, "different password!", password, password})
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if answers.PanelHostname != "panel.example.com" || answers.WebServer != "apache" || answers.InstallTLS || answers.DBEngine != "postgresql" || answers.AdminUsername != "ops" {
		t.Fatalf("answers = %+v", answers)
	}
	if answers.OffsiteTarget != "b2:sites" || !answers.Fail2ban || answers.Fail2banIgnoreIP != "198.51.100.0/24 2001:db8::1" || !answers.InstallNode || answers.InstallSecurity || !answers.InstallDBAdmin || !answers.GitDeploymentsIntended {
		t.Fatalf("answers = %+v", answers)
	}
	for _, want := range []string{"not one of the configured remotes", "access denied", "do not match", "does not match", "phpPgAdmin", "is not an IP address", "outside the current", "Continue outside the tested host matrix?", "Do you plan to use Git deployments for customer websites?"} {
		if !strings.Contains(out, want) {
			t.Errorf("transcript missing %q", want)
		}
	}
	if len(host.hashed) != 1 {
		t.Fatalf("hashed %d passwords, want only the confirmed one", len(host.hashed))
	}
	lastProbe, firstCredential := -1, len(host.events)
	for i, event := range host.events {
		if event == "probe" {
			lastProbe = i
		}
		if (event == "password" || event == "totp") && firstCredential == len(host.events) {
			firstCredential = i
		}
	}
	if lastProbe < 0 || firstCredential <= lastProbe {
		t.Fatalf("storage probe did not precede credential setup: %v", host.events)
	}
}

func TestGuideDeclinesUnverifiedStackBeforeSaving(t *testing.T) {
	host := newHost()
	_, out, err := run(t, host,
		[]string{"", "custom", "", "postgresql", "n"},
		[]string{password, password})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Contains(out, "Settings saved") {
		t.Fatalf("settings were reported saved after declining support warning:\n%s", out)
	}
	if len(host.hashed) != 0 || host.codeChecks != 0 || len(host.probed) != 0 {
		t.Fatalf("setup continued after declining support warning: hashes=%d totp=%d probes=%v", len(host.hashed), host.codeChecks, host.probed)
	}
}

func TestGuideShowsExactHostTierAndDeclinesBeforeSecrets(t *testing.T) {
	host := newHost()
	host.supportTier = "SUPPORT TIER: Debian 13 + Caddy + MariaDB is outside the current six-combination installed-host smoke matrix.\nThis installer may support packages, but this combination needs operator validation."
	_, out, err := run(t, host, []string{"", "custom", "", "", "n"}, nil)
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if !strings.Contains(out, "Debian 13 + Caddy + MariaDB") || !strings.Contains(out, "Continue outside the tested host matrix?") {
		t.Fatalf("exact platform support and confirmation were not shown:\n%s", out)
	}
	if strings.Contains(out, "Step 4 of") || strings.Contains(out, "Administrator account") || strings.Contains(out, "Settings saved") {
		t.Fatalf("setup continued past unsupported-tier confirmation:\n%s", out)
	}
	if len(host.probed) != 0 || len(host.hashed) != 0 || host.codeChecks != 0 {
		t.Fatalf("unsupported tier was confirmed after collecting secrets or probing storage: %+v", host)
	}
}

func TestGuideExplainsClockAfterRepeatedCodeFailures(t *testing.T) {
	host := newHost()
	_, out, err := run(t, host,
		[]string{"", "", "", "", "", "111111", "222222", "333333", "123456", "", "", "", ""},
		[]string{password, password})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "check this server's clock") || host.codeChecks != 4 {
		t.Fatalf("checks = %d\n%s", host.codeChecks, out)
	}
}

func TestGuideStopsWithInstructionsWithoutRclone(t *testing.T) {
	host := newHost()
	host.rclone = false
	_, out, err := run(t, host, []string{"", "", "", "", "123456"}, []string{password, password})
	if !errors.Is(err, ErrCancelled) || !strings.Contains(out, "Install it with `sudo apt install rclone`") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Contains(out, "Step 1 of") || len(host.hashed) != 0 || host.codeChecks != 0 {
		t.Fatalf("setup collected answers before reporting missing rclone:\n%s", out)
	}
	host = newHost()
	host.remotes = nil
	_, out, err = run(t, host, []string{"", "", "", "n"}, nil)
	if !errors.Is(err, ErrCancelled) || !strings.Contains(out, "Configure a backup remote now?") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Contains(out, "Step 3 of") || strings.Contains(out, "Administrator account") || len(host.hashed) != 0 || host.codeChecks != 0 {
		t.Fatalf("setup collected credentials after the operator declined rclone configuration:\n%s", out)
	}
	if host.configures != 0 {
		t.Fatal("rclone config launched after the operator declined")
	}
}

func TestGuideConfiguresRcloneAfterSupportReview(t *testing.T) {
	host := newHost()
	host.remotes = nil
	_, out, err := run(t, host,
		[]string{"", "", "", "y", "", "", "123456", "", "", "", ""},
		[]string{password, password})
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if host.configures != 1 || len(host.probed) != 1 || host.probed[0] != "b2:stepanel-backups" {
		t.Fatalf("rclone config/probe = %d/%v", host.configures, host.probed)
	}
	var supportAt, configureAt int = -1, -1
	for index, event := range host.events {
		switch event {
		case "support-tier":
			supportAt = index
		case "configure-rclone":
			configureAt = index
		}
	}
	if supportAt < 0 || configureAt <= supportAt {
		t.Fatalf("rclone credentials were configured before the support choice: %v", host.events)
	}
}

func TestGuideCancellationExplainsRcloneConfigurationPersists(t *testing.T) {
	host := newHost()
	host.remotes = nil
	_, out, err := run(t, host,
		[]string{"", "", "", "y", "", "", "123456", "", "n"},
		[]string{password, password})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, want := range []string{
		"rclone updates your user-level",
		"that change remains if you cancel setup",
		"installer settings were not saved",
		"Any rclone configuration you created remains",
	} {
		if !strings.Contains(out, want) && !strings.Contains(err.Error(), want) {
			t.Errorf("cancellation omitted %q\noutput: %s\nerror: %v", want, out, err)
		}
	}
	if host.configures != 1 || strings.Contains(out, "Settings saved") {
		t.Fatalf("expected persisted rclone config but no installer settings: configures=%d\n%s", host.configures, out)
	}
}

func TestGuideCanBeDeclined(t *testing.T) {
	_, _, err := run(t, newHost(), []string{"", "", "", "", "", "", "123456", "", "n"}, []string{password, password})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("err = %v", err)
	}
	_, _, err = run(t, newHost(), []string{""}, nil)
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("early end of input: err = %v", err)
	}
}

func TestEncodeEnvFileMatchesInstallerFormat(t *testing.T) {
	data, err := EncodeEnvFile([][2]string{{"STEPANEL_A", `plain`}, {"STEPANEL_B", `has "quotes" and \slash`}, {"RCLONE_CONFIG", "/root/rclone.conf"}})
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"STEPANEL_A=\"plain\"\n", `STEPANEL_B="has \"quotes\" and \\slash"` + "\n", "RCLONE_CONFIG=\"/root/rclone.conf\"\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("encoded file missing %q:\n%s", want, text)
		}
	}
	if _, err := EncodeEnvFile([][2]string{{"PATH", "/bin"}}); err == nil {
		t.Fatal("unsupported variable accepted")
	}
	if _, err := EncodeEnvFile([][2]string{{"STEPANEL_X", "a\nb"}}); err == nil {
		t.Fatal("line break accepted")
	}
}

func TestAnswersEnvIncludesEverythingTheInstallerRequires(t *testing.T) {
	answers, _, err := run(t, newHost(), []string{"", "", "", "", "", "", "123456", "", "", "", ""}, []string{password, password})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, pair := range answers.Env() {
		env[pair[0]] = pair[1]
	}
	for _, required := range []string{
		"STEPANEL_PANEL_HOSTNAME", "STEPANEL_ADMIN_PASSWORD_HASH", "STEPANEL_ADMIN_TOTP_SECRET",
		"STEPANEL_ACCOUNT_KEY", "STEPANEL_ENVIRONMENT_KEY", "STEPANEL_BACKUP_SIGNING_KEY",
		"STEPANEL_BACKUP_ENCRYPTION_KEY", "STEPANEL_AUDIT_KEY", "STEPANEL_SESSION_SECRET",
		"STEPANEL_REQUIRE_OFFSITE_BACKUP", "STEPANEL_OFFSITE_TARGET", "STEPANEL_WEBSERVER", "STEPANEL_DB_ENGINE",
		"STEPANEL_GIT_DEPLOYMENTS_INTENDED",
	} {
		if env[required] == "" {
			t.Errorf("installer setting %s is missing", required)
		}
	}
	seen := map[string]string{}
	for _, name := range generatedKeys {
		if other, dup := seen[env[name]]; dup {
			t.Errorf("%s repeats %s", name, other)
		}
		seen[env[name]] = name
	}
}

func TestDiagnosePanelDNSExplainsEachProblem(t *testing.T) {
	server := DNSReport{ServerIPv4: []string{"198.51.100.7"}}
	cases := []struct {
		name   string
		report DNSReport
		want   []string
	}{
		{"missing", server, []string{"has no public A or AAAA record yet", "pointing to 198.51.100.7"}},
		{"wrong A", DNSReport{IPv4: []string{"192.0.2.9"}, ServerIPv4: server.ServerIPv4}, []string{"points to 192.0.2.9, which is not this server (198.51.100.7)", "Change its A record to 198.51.100.7"}},
		{"stale AAAA without server IPv6", DNSReport{IPv4: []string{"198.51.100.7"}, IPv6: []string{"2001:db8::1"}, ServerIPv4: server.ServerIPv4}, []string{"has an AAAA (IPv6) record, 2001:db8::1, but this server has no public IPv6 address", "Remove that AAAA record"}},
		{"stale AAAA", DNSReport{IPv4: []string{"198.51.100.7"}, IPv6: []string{"2001:db8::1"}, ServerIPv4: server.ServerIPv4, ServerIPv6: []string{"2001:db8::2"}}, []string{"has a stale AAAA (IPv6) record, 2001:db8::1", "IPv6 address is 2001:db8::2"}},
		{"behind NAT", DNSReport{IPv4: []string{"192.0.2.9"}}, []string{"no public IPv4 address on its own network interfaces", "check that 192.0.2.9 is the public address"}},
	}
	for _, tc := range cases {
		ok, problems := diagnosePanelDNS("panel.example.org", tc.report)
		joined := strings.Join(problems, "\n")
		if ok {
			t.Errorf("%s: reported ready", tc.name)
		}
		for _, want := range tc.want {
			if !strings.Contains(joined, want) {
				t.Errorf("%s: missing %q in:\n%s", tc.name, want, joined)
			}
		}
		if !strings.Contains(joined, "certificate setup depends on the web server selected") {
			t.Errorf("%s: no certificate guidance", tc.name)
		}
	}
	if ok, problems := diagnosePanelDNS("panel.example.org", DNSReport{IPv4: []string{"198.51.100.7"}, IPv6: []string{"2001:db8::2"}, ServerIPv4: []string{"198.51.100.7"}, ServerIPv6: []string{"2001:db8::2"}}); !ok {
		t.Fatalf("matching records reported problems: %v", problems)
	}
}

// The machine's own name is not suggested when it does not reach this
// server, and a name with DNS problems is explained before it is kept.
func TestGuideChecksPanelDNSAndLetsTheOperatorChooseAnotherName(t *testing.T) {
	host := newHost()
	host.dns = map[string]DNSReport{
		"panel.example.org": {ServerIPv4: []string{"198.51.100.7"}},
		"stale.example.org": {IPv4: []string{"198.51.100.7"}, IPv6: []string{"2001:db8::1"}, ServerIPv4: []string{"198.51.100.7"}},
	}
	answers, out, err := run(t, host,
		[]string{"1", "stale.example.org", "e", "good.example.org", "", "", "", "123456", "", "", "", ""},
		[]string{password, password})
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Contains(out, "Panel hostname [panel.example.org]") {
		t.Fatalf("suggested a machine name that does not reach this server:\n%s", out)
	}
	for _, want := range []string{
		"stale.example.org does not appear to point directly to this server yet",
		"has an AAAA (IPv6) record, 2001:db8::1",
		"[Enter] continue with this name, r check again, e enter another name",
		"good.example.org points to this server in public DNS",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("transcript missing %q", want)
		}
	}
	if answers.PanelHostname != "good.example.org" {
		t.Fatalf("panel hostname = %q", answers.PanelHostname)
	}
}

// DNS that is not ready yet, or cannot be checked, never blocks setup.
func TestGuideContinuesWhenPanelDNSIsNotReady(t *testing.T) {
	host := newHost()
	host.dns = map[string]DNSReport{"later.example.org": {ServerIPv4: []string{"198.51.100.7"}}}
	answers, out, err := run(t, host,
		[]string{"1", "later.example.org", "r", "", "", "", "", "123456", "", "", "", ""},
		[]string{password, password})
	if err != nil || answers.PanelHostname != "later.example.org" {
		t.Fatalf("answers = %+v, err = %v\n%s", answers, err, out)
	}
	if checks := strings.Count(strings.Join(host.dnsChecks, ","), "later.example.org"); checks != 2 {
		t.Fatalf("'r' did not check DNS again: %v", host.dnsChecks)
	}
	if !strings.Contains(out, "stepanelctl install verify") {
		t.Fatalf("no follow-up guidance when continuing:\n%s", out)
	}
	host = newHost()
	host.dnsErr = errors.New("network unreachable")
	answers, out, err = run(t, host, []string{"", "", "", "", "", "123456", "", "", "", ""}, []string{password, password})
	if err != nil || answers.PanelHostname != "panel.example.org" || !strings.Contains(out, "Could not check public DNS for panel.example.org") {
		t.Fatalf("unchecked DNS blocked setup: %+v, %v\n%s", answers, err, out)
	}
}

// Pressing Enter at the password prompt generates a strong password, shows
// it once, and keeps it only after it is typed back.
func TestGuideGeneratesAdministratorPassword(t *testing.T) {
	host := newHost()
	// The fake host's first random draw is all 0x01 bytes: every symbol is 'b'.
	const generated = "bbbb-bbbb-bbbb-bbbb-bbbb"
	answers, out, err := run(t, host,
		[]string{"", "", "", "", "", "123456", "", "", "", ""},
		[]string{"", "wrong-password", "", generated})
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if answers.AdminPasswordHash != "hash-of-"+generated {
		t.Fatalf("hash = %q, want the generated password's hash", answers.AdminPasswordHash)
	}
	if got := strings.Count(out, "Your administrator password:  "+generated); got != 2 {
		t.Fatalf("generated password shown %d times, want once plus once on request:\n%s", got, out)
	}
	for _, want := range []string{"press Enter to generate a strong one", "That does not match", "Save it in your password manager now"} {
		if !strings.Contains(out, want) {
			t.Errorf("transcript missing %q", want)
		}
	}
	if len(host.hashed) != 1 {
		t.Fatalf("hashed %d passwords, want only the confirmed one", len(host.hashed))
	}
}

func TestGeneratedAdministratorPasswordCanBeRegenerated(t *testing.T) {
	host := newHost()
	var out bytes.Buffer
	guide := NewGuide(&script{secrets: []string{"r", "cccc-cccc-cccc-cccc-cccc"}}, &out, host)
	password, err := guide.generatedPassword()
	if err != nil {
		t.Fatalf("generatedPassword() error = %v", err)
	}
	if password != "cccc-cccc-cccc-cccc-cccc" {
		t.Fatalf("generated password = %q, want the regenerated value", password)
	}
	if !strings.Contains(out.String(), "r to generate a different one") || !strings.Contains(out.String(), "A new password will be generated") {
		t.Fatalf("regeneration instructions missing from setup output:\n%s", out.String())
	}
}
