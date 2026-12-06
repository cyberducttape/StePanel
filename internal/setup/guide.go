// Package setup implements the guided first-time setup. It asks the
// operator a short series of questions, validates every answer immediately
// (including proving the authenticator app and the offsite backup remote
// work), generates all keys, and produces the settings install.sh needs.
//
// The guide performs no installation itself. It displays only the one-time
// authenticator enrollment material; passwords and generated encryption keys
// are never printed. Host side effects (hashing, clock, rclone) go through
// Host so the flow is testable with scripted input.
package setup

import (
	_ "embed"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/operatoralerts"
	passwordvalidation "github.com/cyberducttape/StePanel/internal/password"
	"github.com/skip2/go-qrcode"
)

// dnsRoutingPolicy is also read by the install-time shell verifier, keeping
// direct, proxy, and NAT classification behavior defined in one place.
//
//go:embed dns-routing-policy.tsv
var dnsRoutingPolicy string

type dnsPolicy struct {
	classification string
	summary        string
}

func dnsPolicyFor(mode string) dnsPolicy {
	for _, line := range strings.Split(dnsRoutingPolicy, "\n") {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) == 3 && fields[0] == mode {
			return dnsPolicy{classification: fields[1], summary: fields[2]}
		}
	}
	return dnsPolicy{classification: "compare", summary: "DNS should point directly to this server."}
}

// ErrCancelled is returned when the operator declines to continue or input
// ends before the guide finishes.
var ErrCancelled = errors.New("setup cancelled; installer settings were not saved. Any rclone configuration you created remains")

// Host provides the guide's side effects.
type Host interface {
	// HashPassword returns the stored form of the administrator password.
	HashPassword(password string) (string, error)
	// VerifyTOTP reports whether code is valid for the base32 secret at now,
	// allowing one 30-second step of clock drift.
	VerifyTOTP(secret, code string, now time.Time) bool
	Now() time.Time
	// ClockStatus reports whether the host time service confirms NTP sync.
	ClockStatus() (ClockStatus, error)
	// Hostname suggests a default panel hostname; it may be empty.
	Hostname() string
	// Rclone reports whether rclone is installed.
	Rclone() bool
	RcloneRemotes() ([]string, error)
	// RcloneConfigFile returns the absolute path of the rclone config in use.
	RcloneConfigFile() (string, error)
	// ConfigureRclone opens rclone's interactive configuration on the user's
	// terminal. It is called only after the platform support choice is accepted.
	ConfigureRclone() error
	// ProbeOffsite writes, reads back, and deletes a small object at target.
	ProbeOffsite(target string) error
	// SSHClientIP suggests a trusted management address; it may be empty.
	SSHClientIP() string
	// PanelDNS looks up hostname's public A and AAAA records and this
	// server's own public addresses. It is diagnostic only: an error means
	// DNS could not be checked, never that setup must stop.
	PanelDNS(hostname string) (DNSReport, error)
	// SupportTier reports installed-host evidence for this exact platform and
	// the selected web-server/database combination.
	SupportTier(webServer, dbEngine string) (string, error)
	Random(n int) ([]byte, error)
}

type ClockStatus struct {
	Synchronized bool
}

// Terminal reads operator input.
type Terminal interface {
	ReadLine() (string, error)
	// ReadSecret reads input without echoing it.
	ReadSecret() (string, error)
}

// Answers is the complete result of the guide.
type Answers struct {
	InstallProfile         string
	PanelHostname          string
	DNSMode                string
	WebServer              string
	InstallTLS             bool
	DBEngine               string
	AdminUsername          string
	AdminPasswordHash      string
	TOTPSecret             string
	OffsiteTarget          string
	RcloneConfig           string
	Fail2ban               bool
	Fail2banIgnoreIP       string
	InstallNode            bool
	InstallSecurity        bool
	InstallDBAdmin         bool
	GitDeploymentsIntended bool
	AlertEmailTo           string
	AlertEmailFrom         string
	AlertSMTPHost          string
	AlertSMTPPort          string
	AlertSMTPUser          string
	AlertSMTPPassword      string
	AlertWebhookURL        string
	AlertWebhookSecret     string
	// Keys maps installer variable names to generated key material.
	Keys map[string]string
}

// generatedKeys are created fresh for every new installation. They must
// never be regenerated for an existing one: the backup keys are required to
// restore existing backups and the audit key anchors the audit chain.
var generatedKeys = []string{
	"STEPANEL_SESSION_SECRET",
	"STEPANEL_AUDIT_KEY",
	"STEPANEL_ACCOUNT_KEY",
	"STEPANEL_ENVIRONMENT_KEY",
	"STEPANEL_BACKUP_SIGNING_KEY",
	"STEPANEL_BACKUP_ENCRYPTION_KEY",
}

// Env returns the installer settings in a stable order.
func (a Answers) Env() [][2]string {
	flag := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	requireOffsite := "1"
	if a.InstallProfile == "staging-only" {
		requireOffsite = "0"
	}
	env := [][2]string{
		{"STEPANEL_PANEL_HOSTNAME", a.PanelHostname},
		{"STEPANEL_DNS_MODE", a.DNSMode},
		{"STEPANEL_WEBSERVER", a.WebServer},
		{"STEPANEL_INSTALL_TLS", flag(a.InstallTLS)},
		{"STEPANEL_DB_ENGINE", a.DBEngine},
		{"STEPANEL_DB_VERSION", "default"},
		{"STEPANEL_ADMIN_USERNAME", a.AdminUsername},
		{"STEPANEL_ADMIN_PASSWORD_HASH", a.AdminPasswordHash},
		{"STEPANEL_ADMIN_TOTP_SECRET", a.TOTPSecret},
		{"STEPANEL_REQUIRE_OFFSITE_BACKUP", requireOffsite},
		{"STEPANEL_OFFSITE_TARGET", a.OffsiteTarget},
	}
	for _, pair := range [][2]string{
		{"STEPANEL_INSTALL_PROFILE", a.InstallProfile},
		{"STEPANEL_ALERT_EMAIL_TO", a.AlertEmailTo}, {"STEPANEL_ALERT_EMAIL_FROM", a.AlertEmailFrom},
		{"STEPANEL_ALERT_SMTP_HOST", a.AlertSMTPHost}, {"STEPANEL_ALERT_SMTP_PORT", a.AlertSMTPPort},
		{"STEPANEL_ALERT_SMTP_USER", a.AlertSMTPUser}, {"STEPANEL_ALERT_SMTP_PASSWORD", a.AlertSMTPPassword},
		{"STEPANEL_ALERT_WEBHOOK_URL", a.AlertWebhookURL}, {"STEPANEL_ALERT_WEBHOOK_SECRET", a.AlertWebhookSecret},
	} {
		if pair[1] != "" {
			env = append(env, pair)
		}
	}
	if a.RcloneConfig != "" {
		env = append(env, [2]string{"RCLONE_CONFIG", a.RcloneConfig})
	}
	env = append(env,
		[2]string{"STEPANEL_INSTALL_FAIL2BAN", flag(a.Fail2ban)},
		[2]string{"STEPANEL_INSTALL_NODE", flag(a.InstallNode)},
		[2]string{"STEPANEL_INSTALL_SECURITY", flag(a.InstallSecurity)},
		[2]string{"STEPANEL_INSTALL_DB_ADMIN", flag(a.InstallDBAdmin)},
		[2]string{"STEPANEL_GIT_DEPLOYMENTS_INTENDED", flag(a.GitDeploymentsIntended)},
	)
	if a.Fail2ban {
		env = append(env, [2]string{"STEPANEL_FAIL2BAN_IGNORE_IP", a.Fail2banIgnoreIP})
	}
	for _, name := range generatedKeys {
		env = append(env, [2]string{name, a.Keys[name]})
	}
	return env
}

var envKeyPattern = regexp.MustCompile(`^(STEPANEL_[A-Z0-9_]+|RCLONE_CONFIG)$`)

// EncodeEnvFile renders settings in the format install.sh reads:
// KEY="value", escaping only backslash and double quote.
func EncodeEnvFile(env [][2]string) ([]byte, error) {
	var b strings.Builder
	b.WriteString("# StePanel installer settings written by `stepanel setup`.\n")
	b.WriteString("# Contains secrets: keep this file root-only and store a copy offline.\n")
	for _, pair := range env {
		key, value := pair[0], pair[1]
		if !envKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("unsupported setting name %q", key)
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, fmt.Errorf("setting %s contains a line break", key)
		}
		value = strings.ReplaceAll(value, `\`, `\\`)
		value = strings.ReplaceAll(value, `"`, `\"`)
		fmt.Fprintf(&b, "%s=\"%s\"\n", key, value)
	}
	return []byte(b.String()), nil
}

// Guide runs the interactive setup.
type Guide struct {
	term           Terminal
	out            io.Writer
	host           Host
	installProfile string
	totalSteps     int
	stepOffset     int
	rcloneRemotes  []string
	rcloneConfig   string
}

func NewGuide(term Terminal, out io.Writer, host Host) *Guide {
	return NewGuideWithProfile(term, out, host, "production")
}

func NewGuideWithProfile(term Terminal, out io.Writer, host Host, profile string) *Guide {
	steps, offset := totalSteps, 0
	if profile == "staging-only" {
		steps, offset = totalSteps-1, 1
	}
	return &Guide{term: term, out: out, host: host, installProfile: profile, totalSteps: steps, stepOffset: offset}
}

func (g *Guide) say(format string, args ...any) {
	fmt.Fprintf(g.out, format+"\n", args...)
}

func (g *Guide) step(number, total int, title string) {
	g.say("")
	g.say("Step %d of %d · %s", number, total, title)
	g.say("%s", strings.Repeat("─", 48))
}

func (g *Guide) line() (string, error) {
	value, err := g.term.ReadLine()
	if err != nil {
		return "", ErrCancelled
	}
	return strings.TrimSpace(value), nil
}

// ask prompts until validate accepts the answer.
func (g *Guide) ask(question, fallback string, validate func(string) error) (string, error) {
	for {
		if fallback != "" {
			fmt.Fprintf(g.out, "%s [%s]: ", question, fallback)
		} else {
			fmt.Fprintf(g.out, "%s: ", question)
		}
		value, err := g.line()
		if err != nil {
			return "", err
		}
		if value == "" {
			value = fallback
		}
		if validate != nil {
			if err := validate(value); err != nil {
				g.say("  ✗ %v", err)
				continue
			}
		}
		return value, nil
	}
}

func (g *Guide) confirm(question string, fallback bool) (bool, error) {
	hint := "y/N"
	if fallback {
		hint = "Y/n"
	}
	for {
		fmt.Fprintf(g.out, "%s [%s]: ", question, hint)
		value, err := g.line()
		if err != nil {
			return false, err
		}
		switch strings.ToLower(value) {
		case "":
			return fallback, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		g.say("  ✗ Please answer y or n.")
	}
}

type choice struct {
	key, label, detail string
}

func (g *Guide) choose(question string, options []choice, fallback string) (string, error) {
	for i, option := range options {
		marker := " "
		if option.key == fallback {
			marker = "*"
		}
		g.say("  %s %d) %-14s %s", marker, i+1, option.label, option.detail)
	}
	return g.ask(question, fallback, func(value string) error {
		for i, option := range options {
			if value == option.key || value == fmt.Sprint(i+1) || strings.EqualFold(value, option.label) {
				return nil
			}
		}
		return errors.New("choose one of the numbers or names listed")
	})
}

func resolveChoice(value string, options []choice) string {
	for i, option := range options {
		if value == option.key || value == fmt.Sprint(i+1) || strings.EqualFold(value, option.label) {
			return option.key
		}
	}
	return value
}

var adminUsernamePattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

const totalSteps = 7

// Run walks the operator through setup and returns the answers. Nothing is
// written; the caller decides where the result goes.
func (g *Guide) Run() (Answers, error) {
	answers := Answers{Keys: map[string]string{}, InstallProfile: g.installProfile}
	g.say("StePanel guided setup")
	g.say("")
	g.say("Only exploring? Stop here and run `bash scripts/evaluate-local.sh` from the checkout.")
	g.say("That opens a loopback-only demo without installing services or changing")
	g.say("this host. Do not use it for customer data or expose it to a network.")
	g.say("")
	g.say("This wizard is for a native host installation. It will configure system")
	if answers.InstallProfile == "staging-only" {
		g.say("services for a STAGING-ONLY server. Customer production data must not be hosted here.")
		g.say("Offsite backup readiness is disabled until you install a verified backup destination.")
	} else {
		g.say("services and requires verified offsite backup storage.")
	}
	g.say("")
	g.say("This walks through %d short steps, checking answers as you go.", g.totalSteps)
	if answers.InstallProfile != "staging-only" {
		g.say("If rclone is installed without a remote, setup can open its storage")
		g.say("configuration after you confirm the host and stack support tier.")
	}
	g.say("Press Enter to accept a [default].")
	g.say("This wizard does not install host packages or change system services.")
	if answers.InstallProfile != "staging-only" {
		g.say("If you choose to configure a backup remote, rclone updates your user-level")
		g.say("configuration immediately; that change remains if you cancel setup.")
	}
	g.say("The native installer asks separately before making system changes.")
	g.say("")
	g.say("Support status: StePanel is Operator Beta, not production-certified.")
	g.say("Most-tested starting point: Ubuntu 24.04 + Caddy + MariaDB.")
	g.say("Other choices have less or no installed-host evidence; see the installation support matrix.")
	if answers.InstallProfile != "staging-only" {
		if err := g.checkOffsitePrerequisites(); err != nil {
			return Answers{}, err
		}
	}

	if err := g.panelAddress(&answers); err != nil {
		return Answers{}, err
	}
	if err := g.platform(&answers); err != nil {
		return Answers{}, err
	}
	g.platformCompatibility(answers)
	if err := g.confirmSupportChoice(answers); err != nil {
		return Answers{}, err
	}
	if answers.InstallProfile != "staging-only" {
		if err := g.ensureOffsiteRemote(); err != nil {
			return Answers{}, err
		}
		if err := g.offsite(&answers); err != nil {
			return Answers{}, err
		}
	}
	if err := g.administrator(&answers); err != nil {
		return Answers{}, err
	}
	if err := g.twoFactor(&answers); err != nil {
		return Answers{}, err
	}
	if err := g.extras(&answers); err != nil {
		return Answers{}, err
	}
	if err := g.notifications(&answers); err != nil {
		return Answers{}, err
	}
	g.say("")
	g.say("Git deployments are optional and require enforced project quotas on /var/www.")
	g.say("Host preflight checks this before system changes. If project quotas are not active, Git deployments and release pipelines stay unavailable; mandatory user quotas remain required.")
	gitDeploymentsIntended, err := g.confirm("Do you plan to use Git deployments for customer websites?", false)
	if err != nil {
		return Answers{}, err
	}
	answers.GitDeploymentsIntended = gitDeploymentsIntended
	for _, name := range generatedKeys {
		raw, err := g.host.Random(32)
		if err != nil {
			return Answers{}, fmt.Errorf("generate %s: %w", name, err)
		}
		answers.Keys[name] = hex.EncodeToString(raw)
	}
	g.review(answers)
	ok, err := g.confirm("Save these settings?", true)
	if err != nil {
		return Answers{}, err
	}
	if !ok {
		return Answers{}, ErrCancelled
	}
	return answers, nil
}

func (g *Guide) confirmSupportChoice(a Answers) error {
	tier, err := g.host.SupportTier(a.WebServer, a.DBEngine)
	if err != nil {
		return fmt.Errorf("check installed-host support tier: %w", err)
	}
	tier = strings.TrimSpace(tier)
	if tier == "" {
		return errors.New("installed-host support tier was empty")
	}
	g.say("")
	for _, line := range strings.Split(tier, "\n") {
		g.say("  %s", line)
	}
	if !strings.HasPrefix(tier, "SUPPORT TIER:") {
		return nil
	}
	g.say("")
	g.say("  ! This exact host and stack has no installed-host smoke evidence.")
	g.say("    Continue only if you can validate and support it yourself.")
	ok, err := g.confirm("Continue outside the tested host matrix?", false)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("unverified platform choice declined: %w", ErrCancelled)
	}
	return nil
}

// checkOffsitePrerequisites runs before collecting credentials so operators
// discover a missing rclone installation before doing setup work. Remote
// creation is offered later, after the platform support choice is accepted.
func (g *Guide) checkOffsitePrerequisites() error {
	g.say("")
	g.say("Checking offsite-backup prerequisites before collecting setup answers.")
	if !g.host.Rclone() {
		g.say("  ✗ rclone is not installed. Install it with `sudo apt install rclone` (or `sudo dnf install rclone`), then run setup again; the wizard can configure the remote.")
		return fmt.Errorf("rclone is required for offsite backups: %w", ErrCancelled)
	}
	return nil
}

func (g *Guide) ensureOffsiteRemote() error {
	remotes, err := g.host.RcloneRemotes()
	if err != nil {
		g.say("  ✗ Could not read the rclone configuration: %v", err)
		return fmt.Errorf("list rclone remotes: %w", err)
	}
	if len(remotes) == 0 {
		g.say("")
		g.say("No offsite storage remote is configured yet. StePanel can open")
		g.say("rclone's setup now; your provider credentials stay in rclone's private config.")
		ok, err := g.confirm("Configure a backup remote now?", true)
		if err != nil {
			return err
		}
		if !ok {
			g.say("Setup cancelled. Configure storage with `rclone config`, then run setup again.")
			return ErrCancelled
		}
		if err := g.host.ConfigureRclone(); err != nil {
			g.say("  ✗ rclone configuration did not complete: %v", err)
			return fmt.Errorf("configure rclone remote: %w", err)
		}
		remotes, err = g.host.RcloneRemotes()
		if err != nil {
			return fmt.Errorf("read rclone remotes after configuration: %w", err)
		}
		if len(remotes) == 0 {
			g.say("  ✗ No remote was created. Run `rclone config` and retry setup.")
			return fmt.Errorf("no rclone remote was created: %w", ErrCancelled)
		}
	}
	config, err := g.host.RcloneConfigFile()
	if err != nil {
		g.say("  ✗ Could not locate the rclone configuration: %v", err)
		return fmt.Errorf("locate rclone configuration: %w", err)
	}
	g.rcloneRemotes = remotes
	g.rcloneConfig = config
	g.say("  ✓ rclone is ready. Configured remotes: %s", strings.Join(remotes, ", "))
	return nil
}

// DNSReport is what public DNS says about the panel hostname, and the public
// addresses this server has on its own network interfaces.
type DNSReport struct {
	Mode                   string
	IPv4, IPv6             []string
	ServerIPv4, ServerIPv6 []string
}

// diagnosePanelDNS explains, in plain steps, why hostname would not reach
// this server yet. ok is true when every public record points here.
func diagnosePanelDNS(hostname string, r DNSReport) (ok bool, problems []string) {
	policy := dnsPolicyFor(r.Mode)
	if policy.classification == "unconfirmed" {
		if len(r.IPv4)+len(r.IPv6) == 0 {
			return false, []string{fmt.Sprintf("%s has no public A or AAAA record yet. %s", hostname, policy.summary)}
		}
		return false, []string{fmt.Sprintf("Public DNS for %s resolves, but routing cannot be confirmed from this server. %s", hostname, policy.summary)}
	}
	contains := func(list []string, value string) bool {
		for _, item := range list {
			if item == value {
				return true
			}
		}
		return false
	}
	foreign := func(records, server []string) []string {
		var out []string
		for _, record := range records {
			if !contains(server, record) {
				out = append(out, record)
			}
		}
		return out
	}
	serverIPv4 := "this server's public IPv4 address"
	if len(r.ServerIPv4) > 0 {
		serverIPv4 = strings.Join(r.ServerIPv4, " or ")
	}
	switch {
	case len(r.IPv4) == 0 && len(r.IPv6) == 0:
		problems = append(problems, fmt.Sprintf("%s has no public A or AAAA record yet. At your DNS provider, create an A record for %s pointing to %s.", hostname, hostname, serverIPv4))
	case len(r.IPv4) == 0 && len(r.ServerIPv6) == 0:
		problems = append(problems, fmt.Sprintf("%s has no A record, so IPv4 visitors cannot reach it. Create an A record pointing to %s.", hostname, serverIPv4))
	case len(r.ServerIPv4) == 0 && len(r.IPv4) > 0:
		problems = append(problems, fmt.Sprintf("%s points to %s. This server has no public IPv4 address on its own network interfaces (it may be behind NAT), so this cannot be confirmed here: check that %s is the public address your provider gave this server.", hostname, strings.Join(r.IPv4, ", "), strings.Join(r.IPv4, ", ")))
	default:
		if wrong := foreign(r.IPv4, r.ServerIPv4); len(wrong) > 0 {
			problems = append(problems, fmt.Sprintf("%s points to %s, which is not this server (%s). Change its A record to %s and remove any others.", hostname, strings.Join(wrong, ", "), strings.Join(r.ServerIPv4, ", "), serverIPv4))
		}
	}
	if len(r.IPv6) > 0 {
		if len(r.ServerIPv6) == 0 {
			problems = append(problems, fmt.Sprintf("%s has an AAAA (IPv6) record, %s, but this server has no public IPv6 address. Remove that AAAA record: IPv6 visitors and certificate checks would go to another machine.", hostname, strings.Join(r.IPv6, ", ")))
		} else if wrong := foreign(r.IPv6, r.ServerIPv6); len(wrong) > 0 {
			problems = append(problems, fmt.Sprintf("%s has a stale AAAA (IPv6) record, %s; this server's IPv6 address is %s. Update or remove it, or IPv6 visitors and certificate checks reach another machine.", hostname, strings.Join(wrong, ", "), strings.Join(r.ServerIPv6, ", ")))
		}
	}
	if len(problems) > 0 {
		problems = append(problems, "Public DNS is only one requirement: ports 80 and 443 must reach the server, and certificate setup depends on the web server selected in the next step. DNS caches and provider updates may take longer than expected.")
	}
	return len(problems) == 0, problems
}

func (g *Guide) panelAddress(a *Answers) error {
	g.step(1, g.totalSteps, "Panel address")
	mode, err := g.choose("How does public traffic reach this server?", []choice{
		{key: "direct", label: "Direct", detail: "DNS points to this server's public address"},
		{key: "proxy", label: "CDN / proxy", detail: "A CDN or reverse proxy sits in front"},
		{key: "nat", label: "NAT / load balancer", detail: "A network device forwards traffic to this server"},
	}, "direct")
	if err != nil {
		return err
	}
	a.DNSMode = resolveChoice(mode, []choice{{key: "direct", label: "Direct"}, {key: "proxy", label: "CDN / proxy"}, {key: "nat", label: "NAT / load balancer"}})
	g.say("The name you will open in a browser, for example panel.yourcompany.com.")
	if a.DNSMode == "direct" {
		g.say("Its DNS record should point at this server so HTTPS can be set up.")
	} else if a.DNSMode == "proxy" {
		g.say("DNS can point at your CDN or reverse proxy; verify that it forwards traffic here.")
	} else {
		g.say("DNS can point at your NAT gateway or load balancer; verify it forwards traffic here.")
	}
	g.say("The name is checked against public DNS; a record that is not ready yet does")
	g.say("not stop setup, but sign-in over HTTPS waits until it is.")
	fallback := strings.ToLower(g.host.Hostname())
	if !domainname.Valid(fallback) {
		fallback = ""
	} else if report, err := g.host.PanelDNS(fallback); err == nil {
		report.Mode = a.DNSMode
		// Suggest the machine's own name only when it already reaches this
		// server; a provider-assigned name often belongs to someone else.
		if ok, _ := diagnosePanelDNS(fallback, report); !ok {
			fallback = ""
		}
	}
	for {
		value, err := g.ask("Panel hostname", fallback, func(value string) error {
			if err := domainname.Validate(value); err != nil {
				return fmt.Errorf("%v (use a full name like panel.example.org)", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		hostname := strings.ToLower(value)
		accepted, err := g.checkPanelDNS(hostname, a.DNSMode)
		if err != nil {
			return err
		}
		if accepted {
			a.PanelHostname = hostname
			return nil
		}
		fallback = ""
	}
}

// checkPanelDNS reports what public DNS says about hostname. It returns true
// to keep the name (DNS is ready, could not be checked, or the operator
// continues anyway) and false to enter another one.
func (g *Guide) checkPanelDNS(hostname, mode string) (bool, error) {
	for {
		report, err := g.host.PanelDNS(hostname)
		if err != nil {
			if mode == "direct" {
				g.say("  ! Could not check public DNS for %s (%v). Make sure an A or AAAA record points to this server before signing in.", hostname, err)
			} else {
				g.say("  ! Could not check public DNS for %s (%v). Verify the configured proxy or gateway routing before signing in.", hostname, err)
			}
			return true, nil
		}
		report.Mode = mode
		ok, problems := diagnosePanelDNS(hostname, report)
		if ok {
			g.say("  ✓ %s points to this server in public DNS.", hostname)
			return true, nil
		}
		if dnsPolicyFor(mode).classification == "compare" {
			g.say("  ! %s does not appear to point directly to this server yet:", hostname)
		} else {
			g.say("  ! Routing for %s is not confirmed from this server:", hostname)
		}
		for _, problem := range problems {
			g.say("    - %s", problem)
		}
		for {
			fmt.Fprint(g.out, "[Enter] continue with this name, r check again, e enter another name: ")
			answer, err := g.line()
			if err != nil {
				return false, err
			}
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "", "c", "continue":
				g.say("  Continuing. Run `sudo stepanelctl install verify` after updating DNS to check again.")
				return true, nil
			case "r", "retry", "check":
			case "e", "edit", "change":
				return false, nil
			default:
				g.say("  Choose Enter, r, or e.")
				continue
			}
			break
		}
	}
}

var webServers = []choice{
	{"caddy", "Caddy", "recommended · automatic HTTPS · host-smoke tested"},
	{"apache", "Apache", "host-smoke tested · .htaccess compatibility"},
	{"openlitespeed", "OpenLiteSpeed", "not in host-smoke matrix · operator integration"},
}

var installProfiles = []choice{
	{"recommended", "Recommended", "Caddy + MariaDB · automatic HTTPS · most-tested profile"},
	{"custom", "Custom", "choose a different web server or database"},
}

func (g *Guide) platform(a *Answers) error {
	g.step(2, g.totalSteps, "Web server and database")
	profile, err := g.choose("Install profile", installProfiles, "recommended")
	if err != nil {
		return err
	}
	if resolveChoice(profile, installProfiles) == "recommended" {
		a.WebServer = "caddy"
		a.DBEngine = "mariadb"
		g.say("  ✓ Caddy will obtain and renew HTTPS certificates automatically.")
		return nil
	}
	g.say("Choose components individually. Choices outside the smoke-tested matrix need operator validation.")
	if err := g.webServer(a); err != nil {
		return err
	}
	return g.database(a)
}

func (g *Guide) webServer(a *Answers) error {
	value, err := g.choose("Web server", webServers, "caddy")
	if err != nil {
		return err
	}
	a.WebServer = resolveChoice(value, webServers)
	switch a.WebServer {
	case "apache":
		a.InstallTLS, err = g.confirm("Get free Let's Encrypt certificates for sites automatically?", true)
		if err != nil {
			return err
		}
	case "openlitespeed":
		g.say("  ℹ OpenLiteSpeed TLS is configured outside StePanel.")
	default:
		g.say("  ✓ Caddy obtains and renews HTTPS certificates automatically.")
	}
	return nil
}

var databases = []choice{
	{"mariadb", "MariaDB", "recommended · host-smoke tested · MySQL-compatible"},
	{"mysql", "MySQL", "not in current installed-host matrix"},
	{"postgresql", "PostgreSQL", "not in current installed-host matrix · cPanel dumps need conversion"},
}

func (g *Guide) database(a *Answers) error {
	value, err := g.choose("Database", databases, "mariadb")
	if err != nil {
		return err
	}
	a.DBEngine = resolveChoice(value, databases)
	return nil
}

func (g *Guide) platformCompatibility(a Answers) {
	web, database := strings.ToLower(a.WebServer), strings.ToLower(a.DBEngine)
	profile := "Advanced configuration; validate and support each integration before hosting customer sites."
	if web == "caddy" && database == "mariadb" {
		profile = "Recommended first installation; strongest installed-host evidence."
	} else if web == "apache" && database == "mariadb" {
		profile = "Supported alternative; automatic TLS is optional and uses Certbot integration."
	}
	https := "Server dependent; operator TLS setup required."
	if web == "caddy" {
		https = "Automatic HTTPS after public DNS and ports 80/443 are reachable."
	} else if web == "apache" {
		https = "Automatic Certbot integration is available when selected."
	}
	htaccess := "Server dependent; review rewrite and access rules before migration."
	if web == "apache" {
		htaccess = "Native Apache support."
	} else if web == "caddy" {
		htaccess = "Not native; StePanel can translate supported rules, then you review the result."
	}
	wp := "Requires WP-CLI, the managed database helper, backups, and web-server-specific TLS readiness."
	if database == "postgresql" {
		wp = "Unavailable: WordPress provisioning and WPress imports require MySQL or MariaDB."
	}
	wpress := "Requires wpress-extract, WP-CLI, and a MySQL/MariaDB client; table prefix is detected during import."
	if database == "postgresql" {
		wpress = "Unavailable: All-in-One WP Migration archives cannot be imported into PostgreSQL."
	}
	dbAdmin := "Optional managed phpMyAdmin/phpPgAdmin route; available with Apache or Caddy when installed and configured, restricted to panel administrators and the configured IP allowlist."
	if web == "openlitespeed" {
		dbAdmin = "Not integrated: database administration needs an operator-managed protected PHP route."
	}
	cpMove := "MySQL/MariaDB database dumps can be restored when the managed database tools are available."
	if database == "postgresql" {
		cpMove = "Website files can be restored; cPanel MySQL dumps need conversion outside StePanel."
	}
	g.say("")
	g.say("Feature compatibility before you continue (%s + %s):", strings.ToUpper(web), strings.ToUpper(database))
	for _, row := range [][2]string{
		{"First installation", profile},
		{"Automatic HTTPS", https},
		{".htaccess", htaccess},
		{"WordPress site setup", wp},
		{"WordPress backup import", wpress},
		{"Database administration", dbAdmin},
		{"cPanel import", cpMove},
	} {
		g.say("  %-25s %s", row[0], row[1])
	}
	g.say("  %-25s %s", "Host verification", "The next check reports installed-host smoke evidence for this exact stack.")
}

func (g *Guide) administrator(a *Answers) error {
	g.step(4-g.stepOffset, g.totalSteps, "Administrator account")
	username, err := g.ask("Administrator username", "admin", func(value string) error {
		if !adminUsernamePattern.MatchString(value) {
			return errors.New("use 1-64 letters, digits, dots, dashes, or underscores")
		}
		return nil
	})
	if err != nil {
		return err
	}
	a.AdminUsername = username
	g.say("Pause terminal or server-console recording and screen sharing before continuing. The next setup steps display your administrator password and authenticator enrollment; StePanel does not include setup output in support diagnostics.")
	for {
		fmt.Fprint(g.out, "Password (press Enter to generate a strong one, or type at least 12 bytes, 16+ recommended; maximum 72 bytes): ")
		password, err := g.term.ReadSecret()
		fmt.Fprintln(g.out)
		if err != nil {
			return ErrCancelled
		}
		if password == "" {
			generated, err := g.generatedPassword()
			if err != nil {
				return err
			}
			hash, err := g.host.HashPassword(generated)
			if err != nil {
				return fmt.Errorf("hash administrator password: %w", err)
			}
			a.AdminPasswordHash = hash
			g.say("  ✓ Password set. Only its hash is saved.")
			return nil
		}
		if err := passwordvalidation.Validate(password, passwordvalidation.MinPasswordBytes); err != nil {
			g.say("  ✗ The password must contain 12 to 72 bytes and cannot contain NUL or line breaks.")
			continue
		}
		fmt.Fprint(g.out, "Repeat the password: ")
		repeat, err := g.term.ReadSecret()
		fmt.Fprintln(g.out)
		if err != nil {
			return ErrCancelled
		}
		if repeat != password {
			g.say("  ✗ The passwords do not match. Try again.")
			continue
		}
		hash, err := g.host.HashPassword(password)
		if err != nil {
			return fmt.Errorf("hash administrator password: %w", err)
		}
		a.AdminPasswordHash = hash
		g.say("  ✓ Password set. Only its hash is saved.")
		return nil
	}
}

// generatedPasswordAlphabet has 32 symbols, so each random byte maps to one
// uniformly (byte & 31), and leaves out l, o, 0 and 1, which are easy to
// misread when copying the password from the terminal.
const generatedPasswordAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"

// generatedPassword creates a 100-bit password in five groups of four
// (24 bytes with the dashes), shows it once, and has the operator type it
// back so it is known to be saved before only its hash is kept.
func (g *Guide) generatedPassword() (string, error) {
	for {
		raw, err := g.host.Random(20)
		if err != nil {
			return "", fmt.Errorf("generate administrator password: %w", err)
		}
		var b strings.Builder
		for i, value := range raw {
			if i > 0 && i%4 == 0 {
				b.WriteByte('-')
			}
			b.WriteByte(generatedPasswordAlphabet[value&31])
		}
		password := b.String()
		show := func() {
			g.say("")
			g.say("  Your administrator password:  %s", password)
			g.say("  Save it in your password manager now. It is not shown again or stored")
			g.say("  in readable form; clear your terminal scrollback afterwards if others use it.")
			g.say("")
		}
		show()
		regenerate := false
		for {
			fmt.Fprint(g.out, "Type the password to confirm you saved it (Enter to show it again, r to generate a different one): ")
			typed, err := g.term.ReadSecret()
			fmt.Fprintln(g.out)
			if err != nil {
				return "", ErrCancelled
			}
			switch strings.TrimSpace(typed) {
			case password:
				return password, nil
			case "":
				show()
			case "r", "R":
				regenerate = true
				g.say("  A new password will be generated. Save and confirm the new value.")
			default:
				g.say("  ✗ That does not match. Check the saved copy, or enter r for a new password.")
			}
			if regenerate {
				break
			}
		}
	}
}

// totpSecretBytes gives a 160-bit secret, the RFC 4226 recommendation and
// the installer's minimum.
const totpSecretBytes = 20

func (g *Guide) twoFactor(a *Answers) error {
	g.step(5-g.stepOffset, g.totalSteps, "Two-factor sign-in")
	g.say("Pause any session recording before scanning or copying the authenticator setup. Support diagnostics exclude the enrollment secret, but StePanel cannot control recording by your terminal, SSH client, or server provider.")
	for {
		clock, err := g.host.ClockStatus()
		if err != nil {
			g.say("  ✗ StePanel could not verify the server clock: %v", err)
			g.say("    Two-factor codes depend on accurate time. Install or enable the host's supported time service, then rerun setup.")
			return fmt.Errorf("verify server clock before authenticator enrollment: %w", err)
		}
		if clock.Synchronized {
			g.say("  ✓ The host reports that its clock is synchronized with a network time source (%s UTC).", g.host.Now().UTC().Format("2006-01-02 15:04:05"))
			break
		}
		g.say("  ✗ The host clock is not synchronized. Current server time: %s UTC.", g.host.Now().UTC().Format("2006-01-02 15:04:05"))
		g.say("    Compare it with your phone. Enable automatic time with `sudo timedatectl set-ntp true`.")
		g.say("    On chrony hosts, check `systemctl status chronyd` and `chronyc tracking`.")
		g.say("    Wait until `timedatectl status` reports System clock synchronized: yes, then retry this check.")
		retry, confirmErr := g.confirm("Retry the clock check after synchronizing time?", false)
		if confirmErr != nil {
			return confirmErr
		}
		if !retry {
			return fmt.Errorf("synchronize the server clock before authenticator enrollment: %w", ErrCancelled)
		}
	}
	raw, err := g.host.Random(totpSecretBytes)
	if err != nil {
		return fmt.Errorf("generate authenticator secret: %w", err)
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	var grouped []string
	for i := 0; i < len(secret); i += 4 {
		grouped = append(grouped, secret[i:min(i+4, len(secret))])
	}
	uri := (&url.URL{Scheme: "otpauth", Host: "totp", Path: "/StePanel:" + a.AdminUsername + "@" + a.PanelHostname,
		RawQuery: url.Values{"secret": {secret}, "issuer": {"StePanel"}}.Encode()}).String()
	qr, err := qrcode.New(uri, qrcode.Medium)
	if err != nil {
		return fmt.Errorf("create authenticator QR code: %w", err)
	}
	g.say("Administrators sign in with a password and a 6-digit code from an")
	g.say("authenticator app (Google Authenticator, 1Password, Bitwarden, Authy, ...).")
	g.say("")
	g.say("Scan this QR code in your authenticator app:")
	g.say("")
	g.say("%s", qr.ToSmallString(false))
	g.say("If scanning is unavailable, choose \"Enter a setup key\" and type:")
	g.say("")
	g.say("    %s", strings.Join(grouped, " "))
	g.say("")
	g.say("Or paste this link into an app that accepts otpauth links:")
	g.say("    %s", uri)
	g.say("")
	for attempt := 1; ; attempt++ {
		code, err := g.ask("Enter the 6-digit code the app shows now", "", func(value string) error {
			value = strings.ReplaceAll(value, " ", "")
			if len(value) != 6 || strings.Trim(value, "0123456789") != "" {
				return errors.New("enter the 6 digits shown in the app")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if g.host.VerifyTOTP(secret, strings.ReplaceAll(code, " ", ""), g.host.Now()) {
			a.TOTPSecret = secret
			g.say("  ✓ Authenticator confirmed. You will need it to sign in.")
			return nil
		}
		g.say("  ✗ That code does not match. Wait for the next code and try again.")
		if attempt%3 == 0 {
			g.say("  ℹ If codes keep failing, check this server's clock: %s UTC.", g.host.Now().UTC().Format("2006-01-02 15:04:05"))
			g.say("    It must be within 30 seconds of your phone (see `timedatectl`).")
		}
	}
}

func (g *Guide) offsite(a *Answers) error {
	g.step(3, g.totalSteps, "Offsite backups")
	g.say("StePanel requires a copy of every backup outside this server, so a")
	g.say("lost disk or server never means lost sites. It uses rclone, which")
	g.say("supports S3, Backblaze B2, Google Drive, SFTP, and many more.")
	g.say("Choose the provider you already use, then follow its prompt in rclone:")
	g.say("  S3: bucket, region, and a dedicated access key limited to that bucket.")
	g.say("  Backblaze B2: application key restricted to the backup bucket.")
	g.say("  Google Drive/OneDrive: complete the browser sign-in and allow token refresh.")
	g.say("  SFTP: use a dedicated account and a verified SSH host key.")
	g.say("The wizard tests the selected folder by writing, reading, and deleting a small object.")
	remotes := g.rcloneRemotes
	if len(remotes) == 0 {
		g.say("  ✗ No configured rclone remote is available; rerun setup after configuring storage.")
		return fmt.Errorf("no rclone remote is configured: %w", ErrCancelled)
	}
	g.say("")
	g.say("Configured rclone remotes: %s", strings.Join(remotes, ", "))
	fallback := strings.TrimSuffix(remotes[0], ":") + ":stepanel-backups"
	defaultTarget := fallback
	for {
		target, err := g.ask("Backup location (remote:path)", fallback, func(value string) error {
			name, path, ok := strings.Cut(value, ":")
			if !ok || name == "" || path == "" || strings.ContainsAny(value, " \t\"'\\") {
				return errors.New("use the form remote:path, for example " + fallback)
			}
			for _, remote := range remotes {
				if strings.TrimSuffix(remote, ":") == name {
					return nil
				}
			}
			return fmt.Errorf("%q is not one of the configured remotes", name)
		})
		if err != nil {
			return err
		}
		g.say("  … Testing %s (writes, reads back, and deletes a small file)", target)
		if err := g.host.ProbeOffsite(target); err != nil {
			g.say("  ✗ The test failed: %v", err)
			action, err := g.offsiteFailureAction()
			if err != nil {
				return err
			}
			switch action {
			case "retry":
				fallback = target
			case "different":
				fallback = defaultTarget
			case "configure":
				if err := g.host.ConfigureRclone(); err != nil {
					g.say("  ✗ Provider setup did not complete: %v", err)
					continue
				}
				updatedRemotes, err := g.host.RcloneRemotes()
				if err != nil || len(updatedRemotes) == 0 {
					g.say("  ✗ No usable rclone remote is available yet. Update provider access, then choose reconnect again.")
					continue
				}
				updatedConfig, err := g.host.RcloneConfigFile()
				if err != nil {
					g.say("  ✗ Could not locate the updated provider credentials: %v", err)
					continue
				}
				remotes, g.rcloneRemotes, g.rcloneConfig = updatedRemotes, updatedRemotes, updatedConfig
				fallback = strings.TrimSuffix(remotes[0], ":") + ":stepanel-backups"
				defaultTarget = fallback
			case "cancel":
				return fmt.Errorf("offsite backup location could not be verified: %w", ErrCancelled)
			}
			continue
		}
		g.say("  ✓ Backups can be written to and read from %s.", target)
		a.OffsiteTarget = target
		break
	}
	a.RcloneConfig = g.rcloneConfig
	return nil
}

func (g *Guide) offsiteFailureAction() (string, error) {
	g.say("  Fix provider access without restarting setup, retry this location, or choose another one.")
	for {
		fmt.Fprint(g.out, "After fixing access: [Enter] choose another location, r retry this location, c reconnect provider, n stop setup: ")
		value, err := g.line()
		if err != nil {
			return "", err
		}
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "", "y", "yes", "different", "another":
			return "different", nil
		case "r", "retry":
			return "retry", nil
		case "c", "configure", "reconnect":
			return "configure", nil
		case "n", "no", "cancel", "stop":
			return "cancel", nil
		default:
			g.say("  Choose Enter, r, c, or n.")
		}
	}
}

func (g *Guide) extras(a *Answers) error {
	g.step(6-g.stepOffset, g.totalSteps, "Optional features")
	want, err := g.confirm("Review optional features now? (you can add them later)", false)
	if err != nil || !want {
		return err
	}
	if a.Fail2ban, err = g.confirm("Block repeated failed sign-ins with Fail2ban?", true); err != nil {
		return err
	}
	if a.Fail2ban {
		g.say("  Fail2ban needs the addresses you manage this server from, so it")
		g.say("  never locks you out. Separate several with spaces.")
		a.Fail2banIgnoreIP, err = g.ask("Trusted IP addresses or networks", g.host.SSHClientIP(), func(value string) error {
			if value == "" {
				return errors.New("enter at least one address, for example 203.0.113.10 or 198.51.100.0/24")
			}
			for _, field := range strings.Fields(value) {
				if _, err := netip.ParseAddr(field); err == nil {
					continue
				}
				if _, err := netip.ParsePrefix(field); err == nil {
					continue
				}
				return fmt.Errorf("%q is not an IP address or network", field)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if a.InstallNode, err = g.confirm("Install Node.js for Node applications?", false); err != nil {
		return err
	}
	if a.InstallSecurity, err = g.confirm("Install malware scanning (ClamAV)?", false); err != nil {
		return err
	}
	label := "phpMyAdmin"
	if a.DBEngine == "postgresql" {
		label = "phpPgAdmin"
	}
	if a.InstallDBAdmin, err = g.confirm(fmt.Sprintf("Install the %s database tool (local access only)?", label), false); err != nil {
		return err
	}
	return nil
}

func (g *Guide) notifications(a *Answers) error {
	g.step(7-g.stepOffset, g.totalSteps, "Operator alerts")
	g.say("Alerts tell you when backups, storage, or host services need attention.")
	g.say("Email is the easiest option if you have a mailbox provider with SMTP access.")
	g.say("Use the provider's SMTP server and port 587; many providers require an app password.")
	g.say("After installation, send a test alert from Admin → Security to confirm delivery.")
	options := []choice{{"email", "Email", "SMTP details from your mailbox provider"}, {"webhook", "Webhook", "for operators with an HTTPS alert receiver"}, {"skip", "Set up later", "alerts remain pending until configured and tested"}}
	method, err := g.choose("Alert destination", options, "skip")
	if err != nil {
		return err
	}
	switch resolveChoice(method, options) {
	case "email":
		g.say("These settings are only for StePanel operator alerts; they do not change customer email.")
		a.AlertEmailTo, err = g.ask("Alert recipient email", "", validateAlertEmail)
		if err != nil {
			return err
		}
		a.AlertEmailFrom, err = g.ask("Sender email address", a.AlertEmailTo, validateAlertEmail)
		if err != nil {
			return err
		}
		a.AlertSMTPHost, err = g.ask("SMTP server hostname", "", validateAlertSMTPHost)
		if err != nil {
			return err
		}
		g.say("StePanel uses encrypted SMTP with STARTTLS. Port 587 is the usual choice; use your provider's documented settings.")
		a.AlertSMTPPort, err = g.ask("SMTP port", "587", func(v string) error {
			n, e := strconv.Atoi(v)
			if e != nil || n < 1 || n > 65535 {
				return errors.New("enter a port from 1 to 65535")
			}
			return nil
		})
		if err != nil {
			return err
		}
		a.AlertSMTPUser, err = g.ask("SMTP username (blank if not required)", "", func(v string) error {
			if strings.ContainsAny(v, "\r\n\x00") {
				return errors.New("invalid SMTP username")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if a.AlertSMTPUser != "" {
			fmt.Fprint(g.out, "SMTP password: ")
			a.AlertSMTPPassword, err = g.term.ReadSecret()
			fmt.Fprintln(g.out)
			if err != nil {
				return ErrCancelled
			}
			if a.AlertSMTPPassword == "" || strings.ContainsAny(a.AlertSMTPPassword, "\r\n\x00") {
				return errors.New("SMTP password is required and cannot contain line breaks")
			}
		}
	case "webhook":
		g.say("Choose this only if you already have a public HTTPS endpoint that receives StePanel alerts and verifies their signatures. Never put a webhook secret in the URL.")
		a.AlertWebhookURL, err = g.ask("Webhook URL", "", func(v string) error {
			return validateAlertWebhookURL(v)
		})
		if err != nil {
			return err
		}
		a.AlertWebhookSecret, err = g.ask("Webhook signing secret (at least 32 bytes)", "", func(v string) error {
			return operatoralerts.ValidateWebhookSecret(v)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func validateAlertWebhookURL(value string) error {
	if err := operatoralerts.ValidateWebhookURL(value); err != nil {
		return fmt.Errorf("enter a publicly reachable HTTPS webhook URL: %w", err)
	}
	return nil
}

func validateAlertEmail(value string) error {
	if err := operatoralerts.ValidateEmail(value); err != nil {
		return errors.New("enter a valid email address")
	}
	return nil
}

func validateAlertSMTPHost(value string) error {
	if err := operatoralerts.ValidateSMTPHost(value); err != nil {
		return errors.New("enter your provider's SMTP server hostname")
	}
	return nil
}

func (g *Guide) review(a Answers) {
	yes := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	g.say("")
	g.say("Review")
	g.say("%s", strings.Repeat("─", 48))
	if a.InstallProfile == "staging-only" {
		g.say("  INSTALL PROFILE    STAGING ONLY — no customer production data")
	} else {
		g.say("  Install profile   Production")
	}
	g.say("  Panel address     https://%s", a.PanelHostname)
	g.say("  Web server        %s", a.WebServer)
	if a.WebServer == "apache" {
		g.say("  Site certificates %s", yes(a.InstallTLS))
	}
	g.say("  Database          %s", a.DBEngine)
	g.say("  Administrator     %s (password and authenticator confirmed)", a.AdminUsername)
	if a.OffsiteTarget != "" {
		g.say("  Offsite backups   %s", a.OffsiteTarget)
	} else {
		g.say("  Offsite backups   not configured (staging only)")
	}
	if a.AlertEmailTo != "" {
		g.say("  Operator alerts   email to %s via %s:%s", a.AlertEmailTo, a.AlertSMTPHost, a.AlertSMTPPort)
	} else if a.AlertWebhookURL != "" {
		g.say("  Operator alerts   webhook %s", a.AlertWebhookURL)
	} else {
		g.say("  Operator alerts   set up later; operational health will remain pending")
	}
	if a.Fail2ban {
		g.say("  Fail2ban          yes, trusting %s", a.Fail2banIgnoreIP)
	} else {
		g.say("  Fail2ban          no")
	}
	g.say("  Node.js           %s", yes(a.InstallNode))
	g.say("  Malware scanning  %s", yes(a.InstallSecurity))
	g.say("  Database tool     %s", yes(a.InstallDBAdmin))
	g.say("  Git deployments   intended: %s (requires enforced project quotas)", yes(a.GitDeploymentsIntended))
	g.say("  Keys              %d generated (session, audit, account, environment, backup signing, backup encryption)", len(generatedKeys))
}
