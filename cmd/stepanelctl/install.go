package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cyberducttape/StePanel/sdk/go/stepanel"
)

const installationStatePath = "/var/lib/stepanel/installation-state.json"

var installationPhases = []string{
	"host_discovery", "installation_profile", "dependency_preflight",
	"administrator_enrollment", "storage_and_notifications", "change_review",
	"installation_transaction", "first_login_verification", "first_website",
	"recovery_verification",
}

type installationState struct {
	SchemaVersion     int               `json:"schema_version"`
	InstallationID    string            `json:"installation_id"`
	State             string            `json:"state"`
	CurrentPhase      string            `json:"current_phase"`
	CompletedPhases   []string          `json:"completed_phases"`
	PendingPhases     []string          `json:"pending_phases"`
	NeedsRevalidation []string          `json:"needs_revalidation"`
	UpdatedAt         time.Time         `json:"updated_at"`
	Profile           map[string]string `json:"profile"`
	PanelHostname     string            `json:"panel_hostname"`
	OffsiteTarget     string            `json:"offsite_target"`
	SourceJournal     string            `json:"source_journal"`
}

type installationCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

func runInstallDoctor(out io.Writer) error {
	checks := []installationCheck{}
	if data, err := os.ReadFile("/etc/os-release"); err != nil {
		checks = append(checks, installationCheck{Name: "Linux distribution", Status: "PENDING", Detail: err.Error()})
	} else {
		id := ""
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "ID=") {
				id = strings.Trim(strings.TrimPrefix(line, "ID="), "\"'")
				break
			}
		}
		status := "PASS"
		if !regexp.MustCompile(`^(ubuntu|debian|rocky|almalinux|fedora|rhel|centos|linuxmint)$`).MatchString(id) {
			status = "PENDING"
		}
		checks = append(checks, installationCheck{Name: "Linux distribution", Status: status, Detail: id})
	}
	checks = append(checks, installationCheck{Name: "CPU and architecture", Status: "PASS", Detail: fmt.Sprintf("%d logical CPUs, %s", runtime.NumCPU(), runtime.GOARCH)})
	if meminfo, err := os.Open("/proc/meminfo"); err == nil {
		scanner := bufio.NewScanner(meminfo)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 2 && fields[0] == "MemTotal:" {
				kib, _ := strconv.ParseUint(fields[1], 10, 64)
				checks = append(checks, installationCheck{Name: "memory", Status: "REVIEW", Detail: fmt.Sprintf("%d MiB total; workload capacity should be sized for customer sites", kib/1024)})
				break
			}
		}
		meminfo.Close()
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		checks = append(checks, installationCheck{Name: "systemd", Status: "PENDING", Detail: "native service installation requires a running systemd host"})
	} else {
		checks = append(checks, installationCheck{Name: "systemd", Status: "PASS", Detail: "running system manager detected"})
	}
	for _, command := range []string{"git", "bash", "python3", "tar", "sha256sum", "flock", "ss"} {
		_, err := exec.LookPath(command)
		status, detail := "PASS", "available"
		if err != nil {
			status, detail = "PENDING", "install this build/host prerequisite before guided setup"
		}
		checks = append(checks, installationCheck{Name: "command " + command, Status: status, Detail: detail})
	}
	if _, err := exec.LookPath("curl"); err != nil {
		if _, wgetErr := exec.LookPath("wget"); wgetErr != nil {
			checks = append(checks, installationCheck{Name: "downloader", Status: "PENDING", Detail: "install curl or wget"})
		} else {
			checks = append(checks, installationCheck{Name: "downloader", Status: "PASS", Detail: "wget available"})
		}
	} else {
		checks = append(checks, installationCheck{Name: "downloader", Status: "PASS", Detail: "curl available"})
	}
	for _, path := range []string{"/tmp", "/var"} {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(path, &fs); err != nil {
			checks = append(checks, installationCheck{Name: "free space " + path, Status: "PENDING", Detail: err.Error()})
			continue
		}
		availableMiB := fs.Bavail * uint64(fs.Bsize) / (1024 * 1024)
		status := "PASS"
		if availableMiB < 512 {
			status = "PENDING"
		}
		checks = append(checks, installationCheck{Name: "free space " + path, Status: status, Detail: fmt.Sprintf("%d MiB available", availableMiB)})
	}
	for _, mount := range []string{"/var/www", "/home"} {
		output, err := exec.Command("findmnt", "-no", "FSTYPE,OPTIONS", "-T", mount).Output()
		detail := "enforcement is checked by the native host preflight; this quick check cannot establish quota enforcement"
		if err != nil {
			detail = "mount could not be inspected; native preflight resolves the nearest existing filesystem"
		} else if strings.TrimSpace(string(output)) != "" {
			detail += "; mount: " + strings.TrimSpace(string(output))
		}
		checks = append(checks, installationCheck{Name: "user quotas " + mount, Status: "REVIEW", Detail: detail})
	}
	listeners, listenerErr := exec.Command("ss", "-ltnH", "( sport = :80 or sport = :443 )").CombinedOutput()
	if listenerErr != nil {
		checks = append(checks, installationCheck{Name: "ports 80/443", Status: "PENDING", Detail: "could not inspect listeners; ensure `ss` is installed"})
	} else if detail := strings.TrimSpace(string(listeners)); detail != "" {
		checks = append(checks, installationCheck{Name: "ports 80/443", Status: "REVIEW", Detail: "existing listeners need explicit adoption review: " + detail})
	} else {
		checks = append(checks, installationCheck{Name: "ports 80/443", Status: "PASS", Detail: "no current TCP listeners"})
	}
	for _, check := range checks {
		fmt.Fprintf(out, "%-30s %-8s %s\n", check.Name, check.Status, check.Detail)
	}
	fmt.Fprintln(out, "Package availability, enforced quotas, rclone access, and public DNS are checked in later guided stages.")
	for _, check := range checks {
		if check.Status == "PENDING" {
			return errors.New("installation doctor found prerequisites to resolve")
		}
	}
	return nil
}

func runInstallationCommand(args []string, base, token string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(out, "usage: stepanelctl install doctor|plan|status|resume|verify|report")
		return nil
	}
	if args[0] == "doctor" {
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install doctor")
		}
		return runInstallDoctor(out)
	}
	state, err := readInstallationState()
	if err != nil {
		return err
	}
	switch args[0] {
	case "status":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install status")
		}
		checks := append(verifyInstallation(state), verifyInstallationApplicationProgress(base, token)...)
		state = applyInstallationProgress(state, checks)
		if err := printInstallationStatus(state, out); err != nil {
			return err
		}
		fmt.Fprintln(out, "Live verification:")
		for _, check := range checks {
			fmt.Fprintf(out, "  %-30s %-8s %s\n", check.Name, check.Status, check.Detail)
		}
		return nil
	case "plan":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install plan")
		}
		return printInstallationPlan(state, out)
	case "verify":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install verify")
		}
		checks := verifyInstallation(state)
		checks = append(checks, verifyInstallationApplicationProgress(base, token)...)
		for _, check := range checks {
			fmt.Fprintf(out, "%-32s %-8s %s\n", check.Name, check.Status, check.Detail)
		}
		if failedChecks(checks) {
			return errors.New("installation verification has pending or failed checks; resolve them and run `stepanelctl install resume`")
		}
		return nil
	case "resume":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install resume")
		}
		checks := verifyInstallation(state)
		checks = append(checks, verifyInstallationApplicationProgress(base, token)...)
		for _, check := range checks {
			fmt.Fprintf(out, "%-32s %-8s %s\n", check.Name, check.Status, check.Detail)
		}
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Verification was retried without replaying package, service, or filesystem changes.")
		if failedChecks(checks) {
			fmt.Fprintln(out, "Fix the pending items above, then run `stepanelctl install resume` again.")
			return errors.New("installation still has pending checks")
		}
		return nil
	case "report":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install report")
		}
		checks := append(verifyInstallation(state), verifyInstallationApplicationProgress(base, token)...)
		state = applyInstallationProgress(state, checks)
		report := struct {
			Installation installationState   `json:"installation"`
			Checks       []installationCheck `json:"checks"`
		}{state, checks}
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	default:
		fmt.Fprintln(errOut, "usage: stepanelctl install doctor|plan|status|resume|verify|report")
		return fmt.Errorf("unknown install command %q", args[0])
	}
}

// applyInstallationProgress overlays current checks on the durable journal
// snapshot so status, plan, and report show the stage the operator can resume
// at now. The secret-free file stays owned and updated by the root installer.
func applyInstallationProgress(state installationState, checks []installationCheck) installationState {
	// This is a live view layered over the durable installer journal. Refresh
	// its timestamp so `status` and `report` do not label new checks with the
	// older journal-write time.
	state.UpdatedAt = time.Now().UTC()
	statuses := make(map[string]string, len(checks))
	for _, check := range checks {
		statuses[check.Name] = check.Status
	}
	groups := map[string][]string{
		"storage_and_notifications": {"offsite backup access", "notification delivery"},
		"first_login_verification": {
			"stepanel-root-broker.service", "stepanel.service", "stepanel-worker.service",
			"panel readiness", "public DNS", "trusted HTTPS and reverse proxy",
		},
		"first_website":         {"first website"},
		"recovery_verification": {"recovery verification"},
	}
	completed := make(map[string]bool, len(state.CompletedPhases))
	for _, phase := range state.CompletedPhases {
		completed[phase] = true
	}
	for phase, required := range groups {
		passed := len(required) > 0
		for _, name := range required {
			if statuses[name] != "PASS" {
				passed = false
				break
			}
		}
		completed[phase] = passed
	}
	state.CompletedPhases = state.CompletedPhases[:0]
	state.PendingPhases = state.PendingPhases[:0]
	state.CurrentPhase = "complete"
	for _, phase := range installationPhases {
		if completed[phase] {
			state.CompletedPhases = append(state.CompletedPhases, phase)
			continue
		}
		state.PendingPhases = append(state.PendingPhases, phase)
		if state.CurrentPhase == "complete" {
			state.CurrentPhase = phase
		}
	}
	revalidationChecks := map[string]string{
		"notification_delivery": "notification delivery",
		"public_dns":            "public DNS",
		"trusted_https":         "trusted HTTPS and reverse proxy",
		"offsite_backup_access": "offsite backup access",
		"restore_rehearsal":     "recovery verification",
	}
	remaining := state.NeedsRevalidation[:0]
	for _, item := range state.NeedsRevalidation {
		if check, known := revalidationChecks[item]; known && statuses[check] == "PASS" {
			continue
		}
		remaining = append(remaining, item)
	}
	state.NeedsRevalidation = remaining
	// The journal's state describes the last installer transaction. Live
	// verification can show that later phases are still pending, so keep the
	// headline state consistent with the phase list shown below it.
	if state.State != "requires_attention" && state.State != "not_started" && state.State != "ambiguous" && state.State != "legacy_untracked" {
		switch {
		case state.CurrentPhase == "complete":
			state.State = "complete"
		case completed["installation_transaction"] &&
			(completed["first_login_verification"] || state.CurrentPhase == "first_website" || state.CurrentPhase == "recovery_verification"):
			state.State = "core_ready"
		case completed["installation_transaction"]:
			state.State = "partially_configured"
		}
	}
	return state
}

func readInstallationState() (installationState, error) {
	var state installationState
	info, err := os.Lstat(installationStatePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			state = installationState{SchemaVersion: 1, CurrentPhase: "host_discovery", PendingPhases: append([]string(nil), installationPhases...)}
			if _, envErr := os.Stat("/etc/ste-panel.env"); envErr == nil {
				state.State, state.CurrentPhase = "legacy_untracked", "first_login_verification"
			} else if _, unitErr := os.Stat("/etc/systemd/system/stepanel.service"); unitErr == nil {
				state.State = "ambiguous"
			} else if _, journalErr := os.Stat("/var/lib/stepanel/install-journal"); journalErr == nil {
				state.State = "ambiguous"
			} else if _, binaryErr := os.Stat("/opt/stepanel/stepanel"); binaryErr == nil {
				state.State = "ambiguous"
			} else {
				state.State = "not_started"
			}
			return state, nil
		}
		return state, fmt.Errorf("installation status is unavailable: %w; run the native installer or inspect /var/lib/stepanel/install-journal", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o022 != 0 || info.Size() > 1<<20 {
		return state, errors.New("installation status file has unsafe type, permissions, or size")
	}
	fd, err := syscall.Open(installationStatePath, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return state, err
	}
	file := os.NewFile(uintptr(fd), installationStatePath)
	defer file.Close()
	if err := json.NewDecoder(io.LimitReader(file, (1<<20)+1)).Decode(&state); err != nil {
		return state, fmt.Errorf("decode installation status: %w", err)
	}
	if state.SchemaVersion != 1 || state.InstallationID == "" {
		return state, errors.New("installation status has an unsupported or incomplete schema")
	}
	return state, nil
}

func printInstallationStatus(state installationState, out io.Writer) error {
	fmt.Fprintf(out, "Installation: %s\nID: %s\nCurrent phase: %s\nUpdated: %s\n", state.State, state.InstallationID, state.CurrentPhase, state.UpdatedAt.Format(time.RFC3339))
	if state.PanelHostname != "" {
		fmt.Fprintf(out, "Panel hostname: %s\n", state.PanelHostname)
	}
	fmt.Fprintf(out, "Completed: %s\nPending: %s\nNeeds revalidation: %s\n", strings.Join(state.CompletedPhases, ", "), strings.Join(state.PendingPhases, ", "), strings.Join(state.NeedsRevalidation, ", "))
	return nil
}

func printInstallationPlan(state installationState, out io.Writer) error {
	fmt.Fprintf(out, "Installation %s · state %s\n", state.InstallationID, state.State)
	if len(state.Profile) != 0 {
		for _, key := range []string{"os", "package_manager", "web_server", "database"} {
			if value := state.Profile[key]; value != "" {
				fmt.Fprintf(out, "  %s: %s\n", strings.ReplaceAll(key, "_", " "), value)
			}
		}
	}
	completed := make(map[string]bool, len(state.CompletedPhases))
	for _, phase := range state.CompletedPhases {
		completed[phase] = true
	}
	for i, phase := range installationPhases {
		status := "PENDING"
		if completed[phase] {
			status = "COMPLETE"
		}
		fmt.Fprintf(out, "%02d  %-30s %s\n", i+1, phase, status)
	}
	return nil
}

func verifyInstallation(state installationState) []installationCheck {
	checks := make([]installationCheck, 0, 9)
	for _, unit := range []string{"stepanel-root-broker.service", "stepanel.service", "stepanel-worker.service"} {
		output, err := exec.Command("systemctl", "is-active", unit).CombinedOutput()
		status, detail := "PASS", strings.TrimSpace(string(output))
		if err != nil {
			status = "PENDING"
			if detail == "" {
				detail = "run systemctl status " + unit
			}
		}
		checks = append(checks, installationCheck{Name: unit, Status: status, Detail: detail})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:8090/readyz", nil)
	response, err := http.DefaultClient.Do(request)
	if err == nil {
		response.Body.Close()
	}
	readyStatus, readyDetail := "PASS", "local readiness endpoint returned HTTP 200"
	if err != nil {
		readyStatus, readyDetail = "PENDING", err.Error()
	} else if response.StatusCode < 200 || response.StatusCode >= 300 {
		readyStatus, readyDetail = "PENDING", fmt.Sprintf("/readyz returned HTTP %d", response.StatusCode)
	}
	checks = append(checks, installationCheck{Name: "panel readiness", Status: readyStatus, Detail: readyDetail})
	checks = append(checks, verifyOffsiteStorage(state.OffsiteTarget))
	if state.PanelHostname == "" {
		checks = append(checks, installationCheck{Name: "public DNS", Status: "PENDING", Detail: "panel hostname is not recorded; inspect the setup configuration"})
		checks = append(checks, installationCheck{Name: "trusted HTTPS", Status: "PENDING", Detail: "panel hostname is not recorded"})
		checks = append(checks, installationCheck{Name: "external login", Status: "INFO", Detail: "this command runs on the host; verify login from another network"})
		return checks
	}
	addresses, dnsErr := lookupPublicDNS(state.PanelHostname)
	if dnsErr != nil || len(addresses) == 0 {
		checks = append(checks, installationCheck{Name: "public DNS", Status: "PENDING", Detail: "hostname did not resolve through public DNS; publish A/AAAA records and ensure outbound DNS is available"})
	} else {
		checks = append(checks, installationCheck{Name: "public DNS", Status: "PASS", Detail: fmt.Sprintf("public resolver returned %s; confirm these addresses point to this server", strings.Join(addresses, ", "))})
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	client := &http.Client{Timeout: 5 * time.Second, Transport: transport, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err = client.Get("https://" + state.PanelHostname + "/login")
	if err != nil {
		checks = append(checks, installationCheck{Name: "trusted HTTPS and reverse proxy", Status: "PENDING", Detail: "verify DNS, ports 80/443, and certificate issuance; " + err.Error()})
	} else {
		response.Body.Close()
		status := "PASS"
		detail := fmt.Sprintf("trusted HTTPS login route returned HTTP %d", response.StatusCode)
		if response.StatusCode < 200 || response.StatusCode >= 400 {
			status = "PENDING"
		}
		checks = append(checks, installationCheck{Name: "trusted HTTPS and reverse proxy", Status: status, Detail: detail})
	}
	checks = append(checks, installationCheck{Name: "external login", Status: "INFO", Detail: "this command runs on the host; verify login from another network"})
	return checks
}

// lookupPublicDNS bypasses the host's resolver configuration and /etc/hosts,
// which can make a private or not-yet-published hostname appear ready.
func lookupPublicDNS(hostname string) ([]string, error) {
	var lastErr error
	for _, server := range []string{"1.1.1.1:53", "8.8.8.8:53"} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		resolver := &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				dialer := net.Dialer{Timeout: 2 * time.Second}
				return dialer.DialContext(ctx, network, server)
			},
		}
		addresses, err := resolver.LookupHost(ctx, hostname)
		cancel()
		if err == nil && len(addresses) > 0 {
			return addresses, nil
		}
		if err != nil {
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no public DNS addresses returned")
	}
	return nil, lastErr
}

func verifyOffsiteStorage(target string) installationCheck {
	if target == "" {
		return installationCheck{Name: "offsite backup access", Status: "PENDING", Detail: "no offsite destination is recorded; production installs require a verified remote"}
	}
	if _, err := exec.LookPath("rclone"); err != nil {
		return installationCheck{Name: "offsite backup access", Status: "PENDING", Detail: "rclone is unavailable; reinstall it before retrying"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := []string{"-n", "-u", "stepanel", "env", "RCLONE_CONFIG=/var/lib/ste-panel/credentials/rclone/rclone.conf", "rclone", "lsf", "--max-depth", "1", "--dirs-only", target}
	command := exec.CommandContext(ctx, "sudo", args...)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Run(); err != nil {
		return installationCheck{Name: "offsite backup access", Status: "PENDING", Detail: "read-only remote check failed; run `sudo -v`, inspect credentials and provider access, then resume"}
	}
	return installationCheck{Name: "offsite backup access", Status: "PASS", Detail: "StePanel service-account credentials can access the configured remote; this read-only check does not verify upload permissions"}
}

type installationAPIProgress struct {
	SiteCount                    int    `json:"site_count"`
	RehearsedSiteCount           int    `json:"rehearsed_site_count"`
	FirstWebsiteComplete         bool   `json:"first_website_complete"`
	RecoveryVerificationComplete bool   `json:"recovery_verification_complete"`
	OffsiteRestoreVerified       bool   `json:"offsite_restore_verified"`
	NotificationTestComplete     bool   `json:"notification_test_complete"`
	NotificationTestDetail       string `json:"notification_test_detail"`
}

func verifyInstallationApplicationProgress(base, token string) []installationCheck {
	if strings.TrimSpace(token) == "" {
		return []installationCheck{
			{Name: "notification delivery", Status: "PENDING", Detail: "set STEPANEL_TOKEN to an administrator API token with admin:read scope to inspect alert test status"},
			{Name: "first website", Status: "PENDING", Detail: "set STEPANEL_TOKEN to an administrator API token with admin:read scope, then resume"},
			{Name: "recovery verification", Status: "PENDING", Detail: "a token is required to verify a website, restore rehearsal, and offsite restore"},
		}
	}
	client := stepanel.New(base, token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	response, err := client.Do(ctx, http.MethodGet, "/api/install/progress", nil, "", nil)
	if err != nil {
		return []installationCheck{
			{Name: "notification delivery", Status: "PENDING", Detail: "installation progress API is unavailable"},
			{Name: "first website", Status: "PENDING", Detail: "installation progress API is unavailable: " + err.Error()},
			{Name: "recovery verification", Status: "PENDING", Detail: "installation progress API is unavailable"},
		}
	}
	defer response.Body.Close()
	if response.Status < 200 || response.Status >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		message := fmt.Sprintf("installation progress API returned HTTP %d", response.Status)
		if strings.TrimSpace(string(detail)) != "" {
			message += ": " + strings.TrimSpace(string(detail))
		}
		return []installationCheck{
			{Name: "notification delivery", Status: "PENDING", Detail: message},
			{Name: "first website", Status: "PENDING", Detail: message},
			{Name: "recovery verification", Status: "PENDING", Detail: message},
		}
	}
	var progress installationAPIProgress
	if err := json.NewDecoder(io.LimitReader(response.Body, (1<<20)+1)).Decode(&progress); err != nil {
		detail := "installation progress response could not be decoded"
		return []installationCheck{{Name: "notification delivery", Status: "PENDING", Detail: detail}, {Name: "first website", Status: "PENDING", Detail: detail}, {Name: "recovery verification", Status: "PENDING", Detail: detail}}
	}
	notification := installationCheck{Name: "notification delivery", Status: "PENDING", Detail: progress.NotificationTestDetail}
	if progress.NotificationTestComplete {
		notification.Status, notification.Detail = "PASS", progress.NotificationTestDetail
	}
	first := installationCheck{Name: "first website", Status: "PENDING", Detail: "create the first website from the supported template list"}
	if progress.FirstWebsiteComplete {
		first.Status, first.Detail = "PASS", fmt.Sprintf("%d active website(s) detected", progress.SiteCount)
	}
	recovery := installationCheck{Name: "recovery verification", Status: "PENDING", Detail: "create and verify an offsite backup, then complete a restore rehearsal"}
	if progress.RecoveryVerificationComplete {
		recovery.Status = "PASS"
		recovery.Detail = fmt.Sprintf("%d website(s) have a passing rehearsal and an offsite restore is verified", progress.RehearsedSiteCount)
	} else if progress.SiteCount == 0 {
		recovery.Detail = "create the first website before taking a backup and rehearsing its restore"
	} else if !progress.OffsiteRestoreVerified {
		recovery.Detail = "a website exists; verify an offsite restore after creating its backup"
	}
	return []installationCheck{notification, first, recovery}
}

func failedChecks(checks []installationCheck) bool {
	for _, check := range checks {
		if check.Status == "PENDING" || check.Status == "FAIL" {
			return true
		}
	}
	return false
}
