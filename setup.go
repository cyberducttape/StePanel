package stepanel

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	setupguide "github.com/cyberducttape/StePanel/internal/setup"
	"golang.org/x/term"
)

// existingInstallEnv is the configuration an installed StePanel runs with.
const existingInstallEnv = "/etc/ste-panel.env"

// runSetupCommand implements `stepanel setup`: the guided first-time setup
// that writes the installer settings file. `stepanel init` is an alias.
func runSetupCommand(args []string) {
	if err := runSetup(args, os.Stdin, os.Stdout, newSetupHost(), existingInstallEnv); err != nil {
		if errors.Is(err, setupguide.ErrCancelled) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Fprintf(os.Stderr, "setup failed: %v\n", err)
		os.Exit(1)
	}
}

func runSetup(args []string, in *os.File, out io.Writer, host setupguide.Host, existingEnv string) error {
	flags := flag.NewFlagSet("setup", flag.ContinueOnError)
	flags.SetOutput(out)
	output := flags.String("output", "stepanel-install.env", "where to write the installer settings")
	force := flags.Bool("force", false, "replace an existing settings file")
	fromInstaller := flags.Bool("from-installer", false, "invoked by install.sh --guided")
	stagingOnly := flags.Bool("staging-only", false, "configure a clearly labeled staging-only install without offsite backup readiness")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if _, err := os.Stat(existingEnv); err == nil {
		// New keys would orphan existing encrypted backups and break the
		// audit chain, so the guide never runs against an installed host.
		return fmt.Errorf("StePanel is already installed here (%s). To upgrade, run `sudo ./install.sh`; your settings and keys are kept", existingEnv)
	}
	if _, err := os.Lstat(*output); err == nil && !*force {
		quotedOutput := shellQuoteCommandArg(*output)
		_, preview, install := setupInstallCommands(quotedOutput)
		return fmt.Errorf("%s already exists; continue with the saved settings:\n  Preview: %s\n  Install: %s\nPass --force to replace it; its keys will be lost", *output, preview, install)
	}
	profile := "production"
	if *stagingOnly {
		profile = "staging-only"
	}
	answers, err := setupguide.NewGuideWithProfile(newSetupTerminal(in), out, host, profile).Run()
	if err != nil {
		return err
	}
	data, err := setupguide.EncodeEnvFile(answers.Env())
	if err != nil {
		return err
	}
	path, err := filepath.Abs(*output)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", *output, err)
	}
	if err := writeAtomic(path, data, 0600); err != nil {
		return fmt.Errorf("write settings: %w", err)
	}
	fmt.Fprintf(out, "\n✓ Settings saved to %s (readable only by its owner).\n", path)
	fmt.Fprintln(out, "  Keep a copy somewhere safe and offline: it holds the backup encryption")
	fmt.Fprintln(out, "  key, and without it encrypted backups cannot be restored.")
	if *stagingOnly {
		fmt.Fprintln(out, "  STAGING ONLY: this install has no offsite backup readiness and must not host customer production data.")
	}
	if !*fromInstaller {
		fmt.Fprintln(out, "\nNext:")
		quotedPath := shellQuoteCommandArg(path)
		description, preview, install := setupInstallCommands(quotedPath)
		fmt.Fprintf(out, "  %s\n", description)
		fmt.Fprintf(out, "    Preview: %s\n", preview)
		fmt.Fprintf(out, "    Install: %s\n", install)
	}
	return nil
}

// setupInstallCommands selects the installer that matches the context in
// which `stepanel setup` was run. Commands use a subshell cd so they remain
// copyable even when the user later changes directories.
func setupInstallCommands(quotedConfig string) (description, preview, install string) {
	workingDirectory, _ := os.Getwd()
	executable, _ := os.Executable()
	return setupInstallCommandsFromContext(quotedConfig, workingDirectory, executable)
}

func setupInstallCommandsFromContext(quotedConfig, workingDirectory, executable string) (description, preview, install string) {
	candidates := []string{workingDirectory}
	if executable != "" {
		candidates = append(candidates, filepath.Dir(executable))
	}
	roots := make([]string, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		root, err := filepath.Abs(candidate)
		if err != nil || seen[root] {
			continue
		}
		seen[root] = true
		roots = append(roots, root)
		if regularSetupFile(root, "go.mod") && regularSetupFile(root, "install.sh") && regularSetupFile(root, "scripts/install-guided.sh") {
			prefix := "(cd " + shellQuoteCommandArg(root) + " && "
			return "From this StePanel source checkout (builds matching binaries):",
				prefix + "./scripts/install-guided.sh --config " + quotedConfig + " --dry-run)",
				prefix + "./scripts/install-guided.sh --config " + quotedConfig + ")"
		}
	}
	for _, root := range roots {
		if regularSetupFile(root, "install.sh") && regularSetupFile(root, "stepanel-root") && regularSetupFile(root, "stepanelctl") {
			prefix := "(cd " + shellQuoteCommandArg(root) + " && sudo ./install.sh --config " + quotedConfig
			return "From this extracted StePanel release directory (uses its matching binaries):",
				prefix + " --dry-run)", prefix + ")"
		}
	}
	return "From a StePanel source checkout, run the guided installer (it builds matching binaries):",
		"./scripts/install-guided.sh --config " + quotedConfig + " --dry-run",
		"./scripts/install-guided.sh --config " + quotedConfig
}

func regularSetupFile(root, name string) bool {
	info, err := os.Stat(filepath.Join(root, name))
	return err == nil && info.Mode().IsRegular()
}

// shellQuote returns one POSIX-shell argument. Setup paths are user-selected,
// so quote them before printing copyable privileged commands.
func shellQuoteCommandArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// setupTerminal reads lines from stdin and secrets without echo when stdin
// is a terminal. Piped input is read line by line for automation and tests.
type setupTerminal struct {
	file   *os.File
	reader *bufio.Reader
}

func newSetupTerminal(file *os.File) *setupTerminal {
	return &setupTerminal{file: file, reader: bufio.NewReader(file)}
}

func (t *setupTerminal) ReadLine() (string, error) {
	line, err := t.reader.ReadString('\n')
	if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (t *setupTerminal) ReadSecret() (string, error) {
	if term.IsTerminal(int(t.file.Fd())) {
		secret, err := term.ReadPassword(int(t.file.Fd()))
		return string(secret), err
	}
	return t.ReadLine()
}

// setupHost connects the guide to this host.
type setupHost struct{}

//go:embed deploy/lib/install-support-tier.sh
var setupSupportTierScript string

func newSetupHost() setupHost { return setupHost{} }

func (setupHost) HashPassword(password string) (string, error) { return hashPassword(password) }

func (setupHost) VerifyTOTP(secret, code string, now time.Time) bool {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return false
	}
	counter := now.Unix() / 30
	for drift := int64(-1); drift <= 1; drift++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(key, uint64(counter+drift))), []byte(code)) == 1 {
			return true
		}
	}
	return false
}

func (setupHost) Now() time.Time { return time.Now().UTC() }

func (setupHost) ClockStatus() (setupguide.ClockStatus, error) {
	if _, err := exec.LookPath("timedatectl"); err != nil {
		return setupguide.ClockStatus{}, fmt.Errorf("timedatectl is unavailable: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "timedatectl", "show", "--property=NTPSynchronized", "--value").Output()
	if err != nil {
		return setupguide.ClockStatus{}, fmt.Errorf("read timedatectl synchronization status: %w", err)
	}
	status := strings.TrimSpace(string(output))
	if status != "yes" && status != "no" {
		return setupguide.ClockStatus{}, fmt.Errorf("timedatectl returned unexpected synchronization status %q", status)
	}
	return setupguide.ClockStatus{Synchronized: status == "yes"}, nil
}

func (setupHost) Hostname() string {
	name, err := os.Hostname()
	if err != nil {
		return ""
	}
	return name
}

func (setupHost) Rclone() bool {
	_, err := exec.LookPath("rclone")
	return err == nil
}

func rcloneOutput(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "rclone", args...).Output()
	if err != nil {
		return "", fmt.Errorf("rclone %s: %w", strings.Join(args, " "), err)
	}
	return string(output), nil
}

func (setupHost) RcloneRemotes() ([]string, error) {
	output, err := rcloneOutput("listremotes")
	if err != nil {
		return nil, err
	}
	return strings.Fields(output), nil
}

func (setupHost) RcloneConfigFile() (string, error) {
	output, err := rcloneOutput("config", "file")
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[len(lines)-1]) == "" {
		return "", errors.New("rclone did not report its configuration file")
	}
	path := strings.TrimSpace(lines[len(lines)-1])
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("rclone configuration path %q is not absolute", path)
	}
	return path, nil
}

func (setupHost) ConfigureRclone() error {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open interactive terminal for rclone config: %w", err)
	}
	defer tty.Close()
	cmd := exec.Command("rclone", "config")
	cmd.Stdin = tty
	cmd.Stdout = tty
	cmd.Stderr = tty
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rclone config: %w", err)
	}
	return nil
}

func (setupHost) ProbeOffsite(target string) error {
	if err := validateOffsiteTarget(target); err != nil {
		return err
	}
	if err := refuseLocalFolderRemote(target, rcloneConfigDump); err != nil {
		return err
	}
	return probeOffsiteRemote(target)
}

// errLocalFolderRemote explains why a folder on this server cannot hold the
// off-site copy: it is not off-site, and the sandboxed panel service
// (ProtectSystem=strict) cannot write outside its own directories, so the
// install would pass this root-run probe and then fail its health check.
var errLocalFolderRemote = errors.New("this remote is a folder on this server, not off-site storage, and the panel service cannot write there; configure S3, Backblaze B2, SFTP, or another network remote with `rclone config` as your administrator account")

// rcloneConfigDump returns `rclone config dump` output: remote name to its
// settings, including "type".
func rcloneConfigDump() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "rclone", "config", "dump").Output()
}

// refuseLocalFolderRemote rejects a target whose remote is rclone's "local"
// backend, or an alias of a plain path. An unreadable configuration is left
// to the access probe that follows.
func refuseLocalFolderRemote(target string, dump func() ([]byte, error)) error {
	name, _, ok := strings.Cut(target, ":")
	if !ok || name == "" {
		return nil
	}
	data, err := dump()
	if err != nil {
		return nil
	}
	var remotes map[string]map[string]string
	if json.Unmarshal(data, &remotes) != nil {
		return nil
	}
	for hops := 0; hops < 8; hops++ {
		remote, found := remotes[name]
		if !found {
			return nil
		}
		switch remote["type"] {
		case "local":
			return errLocalFolderRemote
		case "alias":
			next := remote["remote"]
			if next == "" || strings.HasPrefix(next, "/") || !strings.Contains(next, ":") {
				return errLocalFolderRemote
			}
			name, _, _ = strings.Cut(next, ":")
		default:
			return nil
		}
	}
	return nil
}

func (setupHost) SSHClientIP() string {
	fields := strings.Fields(os.Getenv("SSH_CLIENT"))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// PanelDNS asks public resolvers directly, so /etc/hosts or a local resolver
// cannot make an unpublished name look ready, and lists the public addresses
// on this server's own interfaces to compare against.
func (setupHost) PanelDNS(hostname string) (setupguide.DNSReport, error) {
	var report setupguide.DNSReport
	var ips []net.IP
	var lastErr error
	found := false
	for _, server := range []string{"1.1.1.1:53", "8.8.8.8:53"} {
		resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: 2 * time.Second}
			return dialer.DialContext(ctx, network, server)
		}}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		addresses, err := resolver.LookupIP(ctx, "ip", hostname)
		cancel()
		var dnsErr *net.DNSError
		if err == nil || (errors.As(err, &dnsErr) && dnsErr.IsNotFound) {
			ips, found = addresses, true
			break
		}
		lastErr = err
	}
	if !found {
		return report, lastErr
	}
	for _, ip := range ips {
		if ip.To4() != nil {
			report.IPv4 = append(report.IPv4, ip.String())
		} else {
			report.IPv6 = append(report.IPv6, ip.String())
		}
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return report, nil
	}
	_, documentation, _ := net.ParseCIDR("2001:db8::/32")
	for _, address := range addresses {
		network, ok := address.(*net.IPNet)
		if !ok {
			continue
		}
		ip := network.IP
		if ip.To4() != nil {
			if validPublicIPv4(ip.String()) {
				report.ServerIPv4 = append(report.ServerIPv4, ip.String())
			}
		} else if ip.IsGlobalUnicast() && !ip.IsPrivate() && !documentation.Contains(ip) {
			report.ServerIPv6 = append(report.ServerIPv6, ip.String())
		}
	}
	return report, nil
}

func (setupHost) SupportTier(webServer, dbEngine string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	const classify = `source /dev/stdin
. /etc/os-release
install_support_tier "${ID:-unknown}" "${VERSION_ID:-unknown}" "$1" "$2"`
	cmd := exec.CommandContext(ctx, "/bin/bash", "-c", classify, "stepanel-support-tier", webServer, dbEngine)
	cmd.Stdin = strings.NewReader(setupSupportTierScript)
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("classify %s/%s on this host: %w", webServer, dbEngine, err)
	}
	return strings.TrimSpace(string(output)), nil
}

func (setupHost) Random(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}
