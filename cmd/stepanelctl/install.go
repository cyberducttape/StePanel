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
	"path/filepath"
	"runtime"
	"sort"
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
	SchemaVersion           int               `json:"schema_version"`
	InstallationID          string            `json:"installation_id"`
	State                   string            `json:"state"`
	CurrentPhase            string            `json:"current_phase"`
	CompletedPhases         []string          `json:"completed_phases"`
	PendingPhases           []string          `json:"pending_phases"`
	NeedsRevalidation       []string          `json:"needs_revalidation"`
	UpdatedAt               time.Time         `json:"updated_at"`
	Profile                 map[string]string `json:"profile"`
	PanelHostname           string            `json:"panel_hostname"`
	OffsiteTarget           string            `json:"offsite_target"`
	SourceJournal           string            `json:"source_journal"`
	InstallerPath           string            `json:"installer_path,omitempty"`
	SettingsPath            string            `json:"settings_path,omitempty"`
	ExternalLoginHostname   string            `json:"external_login_hostname,omitempty"`
	ExternalLoginVerifiedAt string            `json:"external_login_verified_at,omitempty"`
}

type installationCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type recoveryJournalSummary struct {
	Mutation          bool
	Committed         bool
	Acknowledged      bool
	RollbackAttempted bool
	PanelHostname     string
	ChangedPhases     []string
	RetainedPhases    []string
	ManualPhases      []string
	Tail              []string
}

func runInstallDoctor(out io.Writer) error {
	checks := []installationCheck{}
	packageManager := ""
	if data, err := os.ReadFile("/etc/os-release"); err != nil {
		checks = append(checks, installationCheck{Name: "Linux distribution", Status: "PENDING", Detail: err.Error()})
	} else {
		id := ""
		idLike := ""
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "ID=") {
				id = strings.Trim(strings.TrimPrefix(line, "ID="), "\"'")
			}
			if strings.HasPrefix(line, "ID_LIKE=") {
				idLike = strings.Trim(strings.TrimPrefix(line, "ID_LIKE="), "\"'")
			}
		}
		var supported bool
		packageManager, supported = installDoctorPackageManager(id, idLike)
		status := "PENDING"
		if supported {
			status = "PASS"
		}
		detail := id
		if detail == "" {
			detail = "distribution ID is missing"
		}
		checks = append(checks, installationCheck{Name: "Linux distribution", Status: status, Detail: detail})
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
	missingPackages := map[string]struct{}{}
	for _, command := range []string{"git", "bash", "python3", "tar", "sha256sum", "flock", "findmnt", "ss"} {
		_, err := exec.LookPath(command)
		status, detail := "PASS", "available"
		if err != nil {
			status, detail = "PENDING", "not found; install before guided setup"
			if packageName := installDoctorPackage(command, packageManager); packageName != "" {
				missingPackages[packageName] = struct{}{}
			}
		}
		checks = append(checks, installationCheck{Name: "command " + command, Status: status, Detail: detail})
	}
	if _, err := exec.LookPath("curl"); err != nil {
		if _, wgetErr := exec.LookPath("wget"); wgetErr != nil {
			detail := "install curl or wget before guided setup"
			if packageName := installDoctorPackage("curl", packageManager); packageName != "" {
				missingPackages[packageName] = struct{}{}
				detail = "not found; curl will be installed with the missing prerequisites below"
			}
			checks = append(checks, installationCheck{Name: "downloader", Status: "PENDING", Detail: detail})
		} else {
			checks = append(checks, installationCheck{Name: "downloader", Status: "PASS", Detail: "wget available"})
		}
	} else {
		checks = append(checks, installationCheck{Name: "downloader", Status: "PASS", Detail: "curl available"})
	}
	tmpPath := filepath.Clean(envOr("TMPDIR", "/tmp"))
	paths := []string{tmpPath}
	if tmpPath != "/var" {
		paths = append(paths, "/var")
	}
	for _, path := range paths {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(path, &fs); err != nil {
			checks = append(checks, installationCheck{Name: "free space " + path, Status: "PENDING", Detail: err.Error()})
			continue
		}
		availableMiB := fs.Bavail * uint64(fs.Bsize) / (1024 * 1024)
		status := "PASS"
		requiredMiB := installDoctorMinimumSpaceMiB(path, tmpPath)
		if availableMiB < requiredMiB {
			status = "PENDING"
		}
		checks = append(checks, installationCheck{Name: "free space " + path, Status: status, Detail: fmt.Sprintf("%d MiB available; %d MiB required", availableMiB, requiredMiB)})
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
	if len(missingPackages) > 0 {
		packages := make([]string, 0, len(missingPackages))
		for packageName := range missingPackages {
			packages = append(packages, packageName)
		}
		sort.Strings(packages)
		packageList := strings.Join(packages, " ")
		switch packageManager {
		case "apt":
			fmt.Fprintf(out, "Install missing prerequisites with: sudo apt-get update && sudo apt-get install -y %s\n", packageList)
		case "dnf":
			fmt.Fprintf(out, "Install missing prerequisites with: sudo dnf install -y %s\n", packageList)
		default:
			fmt.Fprintf(out, "Install these packages with your distribution's package manager: %s\n", packageList)
		}
	}
	fmt.Fprintln(out, "Package availability, enforced quotas, rclone access, and public DNS are checked in later guided stages.")
	for _, check := range checks {
		if check.Status == "PENDING" {
			return errors.New("installation doctor found prerequisites to resolve")
		}
	}
	return nil
}

func installDoctorPackage(command, packageManager string) string {
	packages := map[string]map[string]string{
		"git":       {"apt": "git", "dnf": "git"},
		"bash":      {"apt": "bash", "dnf": "bash"},
		"python3":   {"apt": "python3", "dnf": "python3"},
		"tar":       {"apt": "tar", "dnf": "tar"},
		"sha256sum": {"apt": "coreutils", "dnf": "coreutils"},
		"flock":     {"apt": "util-linux", "dnf": "util-linux"},
		"findmnt":   {"apt": "util-linux", "dnf": "util-linux"},
		"ss":        {"apt": "iproute2", "dnf": "iproute"},
		"curl":      {"apt": "curl", "dnf": "curl"},
	}
	return packages[command][packageManager]
}

func installDoctorPackageManager(id, idLike string) (string, bool) {
	supported := map[string]string{
		"ubuntu": "apt", "debian": "apt", "linuxmint": "apt",
		"rocky": "dnf", "almalinux": "dnf", "fedora": "dnf",
		"rhel": "dnf", "centos": "dnf",
	}
	for _, candidate := range append([]string{id}, strings.Fields(idLike)...) {
		if manager, ok := supported[strings.ToLower(candidate)]; ok {
			return manager, true
		}
	}
	return "", false
}

func installDoctorMinimumSpaceMiB(path, tmpPath string) uint64 {
	if filepath.Clean(path) == filepath.Clean(tmpPath) {
		return 2048
	}
	return 512
}

func runInstallationCommand(args []string, base, token string, in io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(out, "usage: stepanelctl install doctor|plan|status|resume|verify|report|confirm-external-login|acknowledge-recovery")
		return nil
	}
	if args[0] == "acknowledge-recovery" {
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install acknowledge-recovery")
		}
		return acknowledgeInstallationRecovery(in, out)
	}
	if args[0] == "doctor" {
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install doctor")
		}
		return runInstallDoctor(out)
	}
	if args[0] == "confirm-external-login" {
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install confirm-external-login")
		}
		return confirmExternalLogin(in, out)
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
		return runInstallationStatus(state, func() []installationCheck {
			return append(verifyInstallation(state), verifyInstallationApplicationProgress(base, token)...)
		}, out)
	case "plan":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install plan")
		}
		return runInstallationPlan(state, func() []installationCheck {
			checks := append(verifyInstallation(state), verifyInstallationApplicationProgress(base, token)...)
			return checks
		}, out)
	case "verify":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install verify")
		}
		return runInstallationVerification(state, func() []installationCheck {
			checks := verifyInstallation(state)
			return append(checks, verifyInstallationApplicationProgress(base, token)...)
		}, out)
	case "resume":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install resume")
		}
		return runInstallationResume(state, func() []installationCheck {
			checks := verifyInstallation(state)
			return append(checks, verifyInstallationApplicationProgress(base, token)...)
		}, out)
	case "report":
		if len(args) != 1 {
			return errors.New("usage: stepanelctl install report")
		}
		return runInstallationReport(state, func() []installationCheck {
			return append(verifyInstallation(state), verifyInstallationApplicationProgress(base, token)...)
		}, out)
	default:
		fmt.Fprintln(errOut, "usage: stepanelctl install doctor|plan|status|resume|verify|report|confirm-external-login|acknowledge-recovery")
		return fmt.Errorf("unknown install command %q", args[0])
	}
}

func printInstallationRecoveryGuidance(state installationState, out io.Writer) {
	fmt.Fprintf(out, "This installation stopped before commit. Review %s and docs/INSTALLER_RECOVERY.md, then repair any host changes.\n", state.SourceJournal)
	fmt.Fprintln(out, "After reviewing the host, acknowledge the recovery decision:")
	fmt.Fprintln(out, "  sudo stepanelctl install acknowledge-recovery")
	if state.InstallerPath == "" {
		fmt.Fprintln(out, "Then rerun setup from the original source checkout with the corrected settings.")
		return
	}
	if state.SettingsPath == "" {
		fmt.Fprintf(out, "Then rerun the installer from its original checkout with the corrected settings:\n  sudo %s\n", shellQuote(state.InstallerPath))
		return
	}
	fmt.Fprintln(out, "Then retry without repeating the setup questions:")
	fmt.Fprintf(out, "  sudo %s --config %s\n", shellQuote(state.InstallerPath), shellQuote(state.SettingsPath))
}

func installationRecoveryCheck(state installationState) installationCheck {
	detail := "review the incomplete installation journal, then run `sudo stepanelctl install acknowledge-recovery` before live checks"
	if state.SourceJournal != "" {
		detail = fmt.Sprintf("review %s and docs/INSTALLER_RECOVERY.md, then run `sudo stepanelctl install acknowledge-recovery`", state.SourceJournal)
	}
	return installationCheck{Name: "installation recovery", Status: "PENDING", Detail: detail}
}

func ambiguousInstallationCheck() installationCheck {
	return installationCheck{
		Name:   "installation recovery",
		Status: "PENDING",
		Detail: "StePanel files or services exist without a trustworthy installation record; inspect /var/lib/stepanel/install-journal and docs/INSTALLER_RECOVERY.md before retrying setup",
	}
}

func printAmbiguousInstallationReview(state installationState, out io.Writer) {
	_ = printInstallationStatus(state, out)
	fmt.Fprintln(out, "\nManual review required:")
	fmt.Fprintln(out, "StePanel files or services exist, but the installer cannot determine whether setup completed safely.")
	fmt.Fprintln(out, "Live checks are paused because backup checks may refresh and save OAuth credentials.")
	fmt.Fprintln(out, "Inspect /var/lib/stepanel/install-journal, existing StePanel services and files, and docs/INSTALLER_RECOVERY.md before retrying setup.")
}

func printInterruptedInstallationStatus(state installationState, out io.Writer) error {
	if err := printInstallationStatus(state, out); err != nil {
		return err
	}
	fmt.Fprintln(out, "\nRecovery required:")
	printInstallationRecoveryGuidance(state, out)
	return nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func acknowledgeInstallationRecovery(in io.Reader, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("run `sudo stepanelctl install acknowledge-recovery` after reviewing and repairing the host")
	}
	recoveryLock, err := acquireRecoveryAcknowledgementLock()
	if err != nil {
		return err
	}
	defer recoveryLock.Close()
	state, err := readInstallationState()
	if err != nil {
		return err
	}
	journals, err := readInstallationJournalReportSnapshot("/var/lib/stepanel/install-journal")
	if err != nil {
		return err
	}
	pending := pendingRecoveryJournal(journals)
	if pending == nil {
		return errors.New("the newest installation attempt has no unacknowledged incomplete transaction")
	}
	journalName := pending.Name
	state.SourceJournal = journalName
	journalPath := filepath.Join("/var/lib/stepanel/install-journal", journalName)
	journal, summary, err := readRecoveryJournal(journalPath)
	if err != nil {
		return err
	}
	defer journal.Close()
	if !summary.Mutation || summary.Committed || summary.Acknowledged {
		return errors.New("the newest journal has no unacknowledged incomplete installation transaction")
	}
	fmt.Fprintf(out, "Recovery journal: %s\n", state.SourceJournal)
	fmt.Fprintln(out, "Recent journal records:")
	for _, line := range summary.Tail {
		fmt.Fprintf(out, "  %s\n", line)
	}
	fmt.Fprintln(out, "This command records your review; it does not repair packages, services, data, or configuration.")
	fmt.Fprintf(out, "After reviewing the host and completing any required repair, type ACKNOWLEDGE %s: ", state.SourceJournal)
	confirmationReader := bufio.NewReader(in)
	confirmation, err := confirmationReader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSpace(confirmation) != "ACKNOWLEDGE "+state.SourceJournal {
		return errors.New("recovery was not acknowledged; no journal changes were made")
	}
	fmt.Fprint(out, "Was StePanel already installed and working before this interrupted attempt? [y/n]: ")
	previousInstallInput, err := confirmationReader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	previousInstall, err := parsePreviousInstallAnswer(previousInstallInput)
	if err != nil {
		return err
	}
	archivedEnvironment := ""
	if !previousInstall {
		archivedEnvironment, err = archiveInterruptedEnvironment(state.SourceJournal)
		if err != nil {
			return err
		}
	}
	if err := appendRecoveryAcknowledgement(journal, previousInstall); err != nil {
		return err
	}
	journal.Close()
	state.State = "partially_configured"
	state.CurrentPhase = "installation_transaction"
	state.UpdatedAt = time.Now().UTC()
	if err := writeInstallationState(state); err != nil {
		return fmt.Errorf("recovery acknowledgement was journaled, but installation status could not be refreshed: %w", err)
	}
	if archivedEnvironment != "" {
		fmt.Fprintf(out, "The uncommitted environment was preserved at %s and removed from the upgrade path. Re-run guided setup; reuse stepanel-install.env if it is available.\n", archivedEnvironment)
	} else {
		fmt.Fprintln(out, "Recovery review recorded. Re-run the guided installer or install command; it will repeat host preflight and use the existing installation settings.")
	}
	return nil
}

// confirmExternalLogin records an operator's separate-network check. The host
// cannot prove that its own public route is reachable from another network,
// so this confirmation is explicit, hostname-bound, and retained in the
// private installer journal.
func confirmExternalLogin(in io.Reader, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("run `sudo stepanelctl install confirm-external-login` after checking the login page from another network")
	}
	lock, err := acquireRecoveryAcknowledgementLock()
	if err != nil {
		return err
	}
	defer lock.Close()

	state, err := readInstallationState()
	if err != nil {
		return err
	}
	if state.InstallationID == "" || state.PanelHostname == "" || state.State == "requires_attention" {
		return errors.New("no installed panel hostname is recorded; finish the native installation before confirming external access")
	}
	journalName, err := latestCommittedInstallationJournalName()
	if err != nil {
		return err
	}
	journalPath := filepath.Join("/var/lib/stepanel/install-journal", journalName)
	journal, summary, err := readRecoveryJournal(journalPath)
	if err != nil {
		return err
	}
	defer journal.Close()
	if !summary.Committed {
		return errors.New("no committed installation journal is available for the external login confirmation")
	}
	if summary.PanelHostname == "" || summary.PanelHostname != state.PanelHostname {
		return errors.New("the recorded panel hostname differs from the latest committed installation; finish the installation before confirming external access")
	}

	fmt.Fprintf(out, "From a device on a different network, open https://%s/login and confirm the StePanel sign-in page loads. This confirmation records your check; it cannot independently prove external reachability.\n", state.PanelHostname)
	fmt.Fprintf(out, "Type EXTERNAL LOGIN VERIFIED %s: ", state.PanelHostname)
	reader := bufio.NewReader(in)
	confirmation, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if !externalLoginConfirmationMatches(confirmation, state.PanelHostname) {
		return errors.New("external login was not confirmed; no installation status was changed")
	}

	verifiedAt := time.Now().UTC()
	detail := "external_login=operator_confirmed_from_separate_network"
	if err := appendInstallationJournalRecord(journal, "verification", "external_login_verified", "retained", detail); err != nil {
		return err
	}
	journal.Close()
	state.ExternalLoginHostname = state.PanelHostname
	state.ExternalLoginVerifiedAt = verifiedAt.Format(time.RFC3339)
	state.NeedsRevalidation = removeInstallationPhase(state.NeedsRevalidation, "external_login")
	state.UpdatedAt = verifiedAt
	if err := writeInstallationState(state); err != nil {
		return fmt.Errorf("external login check was journaled, but installation status could not be refreshed: %w", err)
	}
	fmt.Fprintf(out, "External login confirmation recorded for %s at %s. Run `stepanelctl install status` to review the remaining setup phases.\n", state.PanelHostname, verifiedAt.Format(time.RFC3339))
	return nil
}

func appendInstallationJournalRecord(file *os.File, phase, status, recovery, detail string) error {
	fd, err := syscall.Open(file.Name(), syscall.O_WRONLY|syscall.O_APPEND|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil || stat.Uid != 0 || stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Mode&0o077 != 0 {
		return errors.New("installer journal has unsafe ownership, type, or permissions")
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("installer journal is in use; retry after the active operation finishes")
	}
	line := time.Now().UTC().Format(time.RFC3339) + "\t" + phase + "\t" + status + "\t" + recovery + "\t" + detail + "\n"
	data := []byte(line)
	for len(data) > 0 {
		written, err := syscall.Write(fd, data)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return syscall.Fsync(fd)
}

func removeInstallationPhase(phases []string, target string) []string {
	remaining := make([]string, 0, len(phases))
	for _, phase := range phases {
		if phase != target {
			remaining = append(remaining, phase)
		}
	}
	return remaining
}

// latestCommittedInstallationJournalName ignores later read-only previews but
// refuses to attest an older installation while a newer mutating attempt is
// still incomplete.
func latestCommittedInstallationJournalName() (string, error) {
	const directory = "/var/lib/stepanel/install-journal"
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("installer journal directory is unavailable or unsafe")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return "", errors.New("installer journal directory has unsafe ownership or permissions")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return "", err
	}
	for index := len(entries) - 1; index >= 0; index-- {
		entry := entries[index]
		name := entry.Name()
		if !strings.HasSuffix(name, ".tsv") || entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return "", fmt.Errorf("installer journal directory contains an unexpected or unsafe entry %q", name)
		}
		journal, summary, err := readRecoveryJournal(filepath.Join(directory, name))
		if err != nil {
			return "", err
		}
		journal.Close()
		if summary.Mutation && !summary.Committed {
			return "", errors.New("the newest installation attempt is incomplete; review it before confirming external access")
		}
		if summary.Committed {
			return name, nil
		}
	}
	return "", errors.New("no committed installation journal is available")
}

func parsePreviousInstallAnswer(input string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	default:
		return false, errors.New("answer yes or no explicitly; no journal changes were made")
	}
}

func acquireRecoveryAcknowledgementLock() (*os.File, error) {
	const lockDir = "/run/stepanel-installer"
	if err := os.Mkdir(lockDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(lockDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("installer lock directory is unavailable or unsafe")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || info.Mode().Perm() != 0o700 {
		return nil, errors.New("installer lock directory must be root-owned with mode 0700")
	}
	fd, err := syscall.Open(filepath.Join(lockDir, "installer.lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	var lockStat syscall.Stat_t
	if err := syscall.Fstat(fd, &lockStat); err != nil || lockStat.Uid != 0 || lockStat.Mode&syscall.S_IFMT != syscall.S_IFREG || lockStat.Mode&0o077 != 0 {
		syscall.Close(fd)
		return nil, errors.New("installer lock file has unsafe ownership, type, or permissions")
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		return nil, errors.New("another installer is active; retry after it finishes")
	}
	return os.NewFile(uintptr(fd), "installer.lock"), nil
}

func readRecoveryJournal(path string) (*os.File, recoveryJournalSummary, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, recoveryJournalSummary{}, err
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil || stat.Uid != 0 || stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Mode&0o077 != 0 || stat.Size > 16<<20 {
		syscall.Close(fd)
		return nil, recoveryJournalSummary{}, errors.New("recovery journal has unsafe ownership, type, permissions, or size")
	}
	file := os.NewFile(uintptr(fd), path)
	summary, err := summarizeRecoveryJournal(file)
	if err != nil {
		file.Close()
		return nil, recoveryJournalSummary{}, err
	}
	return file, summary, nil
}

func summarizeRecoveryJournal(input io.Reader) (recoveryJournalSummary, error) {
	var summary recoveryJournalSummary
	reader := bufio.NewReader(input)
	for {
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return recoveryJournalSummary{}, err
		}
		if len(line) > 0 {
			if err == io.EOF {
				return recoveryJournalSummary{}, errors.New("recovery journal ends with a truncated record")
			}
			line = strings.TrimSuffix(line, "\n")
			columns := strings.SplitN(line, "\t", 5)
			if len(columns) != 5 {
				return recoveryJournalSummary{}, errors.New("recovery journal contains a malformed record")
			}
			if _, parseErr := time.Parse(time.RFC3339, columns[0]); parseErr != nil {
				return recoveryJournalSummary{}, errors.New("recovery journal contains an invalid timestamp")
			}
			for _, field := range columns[1:4] {
				if field == "" || strings.Trim(field, "abcdefghijklmnopqrstuvwxyz_") != "" {
					return recoveryJournalSummary{}, errors.New("recovery journal contains an invalid phase, status, or recovery class")
				}
			}
			phase, status := columns[1], columns[2]
			recoveryClass := columns[3]
			if phase != "inventory" && phase != "preflight" && phase != "commit" && phase != "recovery" {
				summary.ChangedPhases = appendUnique(summary.ChangedPhases, recoveryPhaseLabel(phase))
			}
			if recoveryClass == "retained" {
				summary.RetainedPhases = appendUnique(summary.RetainedPhases, recoveryPhaseLabel(phase))
			}
			if recoveryClass == "manual" && phase != "recovery" {
				summary.ManualPhases = appendUnique(summary.ManualPhases, recoveryPhaseLabel(phase))
			}
			if phase == "recovery" && status == "started" {
				summary.RollbackAttempted = true
			}
			if phase == "preflight" && status == "complete" {
				for _, field := range strings.Fields(columns[4]) {
					if strings.HasPrefix(field, "panel_hostname=") {
						summary.PanelHostname = strings.TrimPrefix(field, "panel_hostname=")
					}
				}
			}
			if phase != "inventory" && phase != "preflight" {
				summary.Mutation = true
			}
			if phase == "commit" && status == "complete" {
				summary.Committed = true
			}
			if phase == "recovery" && status == "acknowledged" && columns[3] == "manual" {
				summary.Acknowledged = true
			}
			summary.Tail = append(summary.Tail, line)
			if len(summary.Tail) > 8 {
				summary.Tail = summary.Tail[1:]
			}
		}
		if errors.Is(err, io.EOF) {
			return summary, nil
		}
	}
}

func appendRecoveryAcknowledgement(file *os.File, previousInstall bool) error {
	fd, err := syscall.Open(file.Name(), syscall.O_WRONLY|syscall.O_APPEND|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil || stat.Uid != 0 || stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Mode&0o077 != 0 {
		return errors.New("recovery journal changed or has unsafe permissions")
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("recovery journal is in use; retry after the active operation finishes")
	}
	installationKind := "fresh"
	if previousInstall {
		installationKind = "existing"
	}
	line := time.Now().UTC().Format(time.RFC3339) + "\trecovery\tacknowledged\tmanual\toperator reviewed host recovery; previous_install=" + installationKind + "\n"
	n, err := syscall.Write(fd, []byte(line))
	if err != nil {
		return err
	}
	if n != len(line) {
		return io.ErrShortWrite
	}
	return syscall.Fsync(fd)
}

func archiveInterruptedEnvironment(journalName string) (string, error) {
	const source = "/etc/ste-panel.env"
	const directory = "/var/lib/stepanel/installation-recovery"
	const stateDirectory = "/var/lib/stepanel"
	if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if err := os.Mkdir(directory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	dirInfo, err := os.Lstat(directory)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("installation recovery directory is unavailable or unsafe")
	}
	if stat, ok := dirInfo.Sys().(*syscall.Stat_t); !ok || stat.Uid != 0 || dirInfo.Mode().Perm() != 0o700 {
		return "", errors.New("installation recovery directory must be root-owned with mode 0700")
	}
	stateInfo, err := os.Lstat(stateDirectory)
	if err != nil || !stateInfo.IsDir() || stateInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("installation state directory is unavailable or unsafe")
	}
	if stat, ok := stateInfo.Sys().(*syscall.Stat_t); !ok || stat.Uid != 0 || stateInfo.Mode().Perm()&0o022 != 0 {
		return "", errors.New("installation state directory has unsafe ownership or permissions")
	}
	parentfd, err := syscall.Open(stateDirectory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	if err := syscall.Fsync(parentfd); err != nil {
		syscall.Close(parentfd)
		return "", err
	}
	syscall.Close(parentfd)
	fd, err := syscall.Open(source, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	var sourceStat syscall.Stat_t
	if err := syscall.Fstat(fd, &sourceStat); err != nil || sourceStat.Uid != 0 || sourceStat.Mode&syscall.S_IFMT != syscall.S_IFREG || sourceStat.Mode&0o077 != 0 || sourceStat.Nlink != 1 || sourceStat.Size > 1<<20 {
		syscall.Close(fd)
		return "", errors.New("staged environment file has unsafe ownership, type, permissions, links, or size")
	}
	sourceFile := os.NewFile(uintptr(fd), source)
	defer sourceFile.Close()
	name := strings.TrimSuffix(journalName, ".tsv") + ".env"
	target := filepath.Join(directory, name)
	if _, err := os.Lstat(target); err == nil {
		return "", errors.New("a recovery copy of the staged environment already exists; inspect it before continuing")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	temporary, err := os.CreateTemp(directory, ".environment.*")
	if err != nil {
		return "", err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chown(0, 0); err != nil {
		temporary.Close()
		return "", err
	}
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return "", err
	}
	if _, err := io.Copy(temporary, io.LimitReader(sourceFile, (1<<20)+1)); err != nil {
		temporary.Close()
		return "", err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return "", err
	}
	if err := temporary.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(temporaryName, target); err != nil {
		return "", err
	}
	dirfd, err := syscall.Open(directory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	if err := syscall.Fsync(dirfd); err != nil {
		syscall.Close(dirfd)
		return "", err
	}
	if err := os.Remove(source); err != nil {
		_ = os.Remove(target)
		_ = syscall.Fsync(dirfd)
		syscall.Close(dirfd)
		return "", err
	}
	if err := syscall.Fsync(dirfd); err != nil {
		syscall.Close(dirfd)
		return "", err
	}
	etcfd, err := syscall.Open("/etc", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		syscall.Close(dirfd)
		return "", err
	}
	if err := syscall.Fsync(etcfd); err != nil {
		syscall.Close(etcfd)
		syscall.Close(dirfd)
		return "", err
	}
	syscall.Close(etcfd)
	syscall.Close(dirfd)
	return target, nil
}

func writeInstallationState(state installationState) error {
	if os.Geteuid() != 0 {
		return errors.New("installation status can only be updated by root")
	}
	directory := filepath.Dir(installationStatePath)
	dirInfo, err := os.Lstat(directory)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("installation status directory is unavailable or unsafe")
	}
	if stat, ok := dirInfo.Sys().(*syscall.Stat_t); !ok || stat.Uid != 0 || dirInfo.Mode().Perm()&0o022 != 0 {
		return errors.New("installation status directory has unsafe ownership or permissions")
	}
	if info, err := os.Lstat(installationStatePath); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("installation status file has an unsafe type")
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
			return errors.New("installation status file has unsafe ownership or permissions")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".installation-state.*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chown(0, 0); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Chmod(0o644); err != nil {
		temporary.Close()
		return err
	}
	encoder := json.NewEncoder(temporary)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(state); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, installationStatePath); err != nil {
		return err
	}
	dirfd, err := syscall.Open(directory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(dirfd)
	return syscall.Fsync(dirfd)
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
			"panel readiness", "public DNS", "trusted HTTPS and reverse proxy", "external login",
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
			status := statuses[name]
			deferredStagingBackup := phase == "storage_and_notifications" &&
				name == "offsite backup access" &&
				state.Profile["install_profile"] == "staging-only" &&
				status == "DEFERRED"
			if status != "PASS" && !deferredStagingBackup {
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
		"external_login":        "external login",
		"offsite_backup_access": "offsite backup access",
		"restore_rehearsal":     "recovery verification",
	}
	remaining := state.NeedsRevalidation[:0]
	for _, item := range state.NeedsRevalidation {
		checkStatus := statuses[revalidationChecks[item]]
		stagingBackupDeferred := item == "offsite_backup_access" &&
			state.Profile["install_profile"] == "staging-only" && checkStatus == "DEFERRED"
		if checkStatus == "PASS" || stagingBackupDeferred {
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
	fmt.Fprintf(out, "Installation: %s\nID: %s\nCurrent phase: %s\nUpdated: %s\n", installationStateLabel(state.State), state.InstallationID, installationPhaseLabel(state.CurrentPhase), state.UpdatedAt.Format(time.RFC3339))
	if state.PanelHostname != "" {
		fmt.Fprintf(out, "Panel hostname: %s\n", state.PanelHostname)
	}
	fmt.Fprintf(out, "Completed: %s\nPending: %s\nNeeds revalidation: %s\n", formatInstallationPhases(state.CompletedPhases), formatInstallationPhases(state.PendingPhases), formatRevalidationChecks(state.NeedsRevalidation))
	return nil
}

func runInstallationStatus(state installationState, liveChecks func() []installationCheck, out io.Writer) error {
	if state.State == "requires_attention" {
		return printInterruptedInstallationStatus(state, out)
	}
	if state.State == "ambiguous" {
		printAmbiguousInstallationReview(state, out)
		return nil
	}
	checks := liveChecks()
	state = applyInstallationProgress(state, checks)
	if err := printInstallationStatus(state, out); err != nil {
		return err
	}
	printInstallationLiveCheckNotice(out)
	fmt.Fprintln(out, "Live verification:")
	for _, check := range checks {
		fmt.Fprintf(out, "  %-30s %-8s %s\n", check.Name, check.Status, check.Detail)
	}
	return nil
}

func runInstallationVerification(state installationState, liveChecks func() []installationCheck, out io.Writer) error {
	if state.State == "requires_attention" {
		printInstallationRecoveryGuidance(state, out)
		return errors.New("review and acknowledge the interrupted installation before running live verification")
	}
	if state.State == "ambiguous" {
		printAmbiguousInstallationReview(state, out)
		return errors.New("review the unclassified installation before running live verification")
	}
	checks := liveChecks()
	printInstallationLiveCheckNotice(out)
	for _, check := range checks {
		fmt.Fprintf(out, "%-32s %-8s %s\n", check.Name, check.Status, check.Detail)
	}
	if failedChecks(checks) {
		return errors.New("installation verification has pending or failed checks; resolve them and run `stepanelctl install resume`")
	}
	return nil
}

func runInstallationResume(state installationState, liveChecks func() []installationCheck, out io.Writer) error {
	if state.State == "requires_attention" {
		printInstallationRecoveryGuidance(state, out)
		return errors.New("review and acknowledge the interrupted installation before retrying")
	}
	if state.State == "ambiguous" {
		printAmbiguousInstallationReview(state, out)
		return errors.New("review the unclassified installation before retrying")
	}
	checks := liveChecks()
	printInstallationLiveCheckNotice(out)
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
}

func runInstallationReport(state installationState, liveChecks func() []installationCheck, out io.Writer) error {
	checks := []installationCheck(nil)
	if state.State == "requires_attention" {
		checks = []installationCheck{installationRecoveryCheck(state)}
	} else if state.State == "ambiguous" {
		checks = []installationCheck{ambiguousInstallationCheck()}
	} else {
		checks = liveChecks()
		state = applyInstallationProgress(state, checks)
	}
	journals, journalErr := readInstallationJournalReportSnapshot("/var/lib/stepanel/install-journal")
	recovery := installationRecoveryReportForJournals(state, journals)
	if journalErr != nil {
		recovery = installationRecoveryReport{Status: "unavailable", NextAction: "Review the installer journal and docs/INSTALLER_RECOVERY.md before making host changes."}
	}
	report := struct {
		Installation installationState          `json:"installation"`
		Checks       []installationCheck        `json:"checks"`
		Recovery     installationRecoveryReport `json:"recovery"`
	}{state, checks, recovery}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}

type installationRecoveryReport struct {
	Journal                   string   `json:"journal,omitempty"`
	LatestCommittedJournal    string   `json:"latest_committed_journal,omitempty"`
	LatestNonMutatingJournal  string   `json:"latest_non_mutating_journal,omitempty"`
	PendingRecoveryJournal    string   `json:"pending_recovery_journal,omitempty"`
	Status                    string   `json:"status"`
	RecoveryState             string   `json:"recovery_state"`
	Acknowledged              bool     `json:"acknowledged"`
	ManualRemediationRequired bool     `json:"manual_remediation_required"`
	ReadyToResume             bool     `json:"ready_to_resume"`
	HostChangesObserved       bool     `json:"host_changes_observed"`
	RollbackAttempted         bool     `json:"rollback_attempted"`
	RollbackSummary           string   `json:"rollback_summary,omitempty"`
	Changed                   []string `json:"changed_phases,omitempty"`
	Retained                  []string `json:"retained_or_unreverted_phases,omitempty"`
	ManualReview              []string `json:"manual_review_phases,omitempty"`
	NextAction                string   `json:"next_safe_action"`
}

type namedRecoveryJournal struct {
	Name    string
	Summary recoveryJournalSummary
}

type installationJournalReportSnapshot struct {
	Latest      *namedRecoveryJournal
	Committed   *namedRecoveryJournal
	NonMutating *namedRecoveryJournal
	Pending     *namedRecoveryJournal
}

func readInstallationJournalReportSnapshot(directory string) (installationJournalReportSnapshot, error) {
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return installationJournalReportSnapshot{}, errors.New("installer journal directory is unavailable or unsafe")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return installationJournalReportSnapshot{}, errors.New("installer journal directory has unsafe ownership or permissions")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return installationJournalReportSnapshot{}, err
	}
	var snapshot installationJournalReportSnapshot
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".tsv") || entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return installationJournalReportSnapshot{}, fmt.Errorf("installer journal directory contains an unexpected or unsafe entry %q", entry.Name())
		}
	}
	for index := len(entries) - 1; index >= 0; index-- {
		name := entries[index].Name()
		journal, summary, err := readRecoveryJournal(filepath.Join(directory, name))
		if err != nil {
			return installationJournalReportSnapshot{}, err
		}
		journal.Close()
		entry := &namedRecoveryJournal{Name: name, Summary: summary}
		if snapshot.Latest == nil {
			snapshot.Latest = entry
		}
		if snapshot.Committed == nil && summary.Committed {
			snapshot.Committed = entry
		}
		if snapshot.NonMutating == nil && !summary.Mutation {
			snapshot.NonMutating = entry
		}
		if snapshot.Pending == nil && summary.Mutation && !summary.Committed {
			snapshot.Pending = entry
		}
	}
	return snapshot, nil
}

func installationRecoveryReportForJournals(state installationState, journals installationJournalReportSnapshot) installationRecoveryReport {
	report := installationRecoveryReport{Status: "unavailable", NextAction: "Review the installer journal and docs/INSTALLER_RECOVERY.md before making host changes."}
	pending := pendingRecoveryJournal(journals)
	selected := journals.Committed
	if pending != nil {
		selected = pending
		report.PendingRecoveryJournal = pending.Name
	} else if selected == nil {
		selected = journals.Latest
	}
	if journals.Committed != nil {
		report.LatestCommittedJournal = journals.Committed.Name
	}
	if journals.NonMutating != nil && (journals.Committed == nil || journals.NonMutating.Name > journals.Committed.Name) {
		report.LatestNonMutatingJournal = journals.NonMutating.Name
	}
	if selected == nil {
		return report
	}
	summary := selected.Summary
	report.Journal = selected.Name
	report.HostChangesObserved = summary.Mutation
	report.Acknowledged = summary.Acknowledged
	report.ManualRemediationRequired = !summary.Acknowledged && (len(summary.ManualPhases) > 0 || len(summary.RetainedPhases) > 0)
	report.RollbackAttempted = summary.RollbackAttempted
	report.Changed = summary.ChangedPhases
	report.Retained = summary.RetainedPhases
	report.ManualReview = summary.ManualPhases
	report.Status = "committed"
	report.RecoveryState = "committed"
	report.NextAction = "Run `sudo stepanelctl install verify`; review any retained or manual host changes listed above."
	if summary.RollbackAttempted {
		report.RollbackSummary = "Installer attempted to restore registered StePanel files, the control-plane database, and core service state where possible. Packages and unregistered host configuration may remain and require manual review."
	}
	if state.State == "requires_attention" || state.State == "ambiguous" {
		report.Status = state.State
		report.RecoveryState = state.State
		report.NextAction = "Review the journal and docs/INSTALLER_RECOVERY.md before acknowledging recovery or retrying setup."
	} else if pending != nil {
		report.Status = "interrupted"
		if summary.Acknowledged {
			report.RecoveryState = "acknowledged"
			report.ReadyToResume = true
			report.NextAction = "Recovery was acknowledged. The retained phases below are historical context; rerun guided setup to continue."
		} else if report.ManualRemediationRequired {
			report.RecoveryState = "manual_remediation_required"
			report.NextAction = "Complete the listed manual remediation before resuming setup; review docs/INSTALLER_RECOVERY.md and the retained changes below."
		} else if summary.RollbackAttempted {
			report.RecoveryState = "rollback_attempted"
			report.NextAction = "Rollback was attempted. Review the listed retained changes, then acknowledge recovery before resuming setup."
		} else {
			report.RecoveryState = "interrupted"
			report.NextAction = "Review the interrupted journal and docs/INSTALLER_RECOVERY.md, repair retained host changes, then run `sudo stepanelctl install acknowledge-recovery` before resuming."
		}
	} else if journals.Committed == nil && !summary.Mutation {
		report.Status = "no_host_changes_recorded"
		report.RecoveryState = "ready_to_resume"
		report.ReadyToResume = true
		report.NextAction = "Review the installation plan and rerun setup when ready; the available journal records no host changes."
	} else if journals.Committed == nil && !summary.Committed {
		report.Status = "interrupted"
		report.RecoveryState = "interrupted"
		report.NextAction = "Review the journal and docs/INSTALLER_RECOVERY.md, repair retained host changes, then run `sudo stepanelctl install acknowledge-recovery` before resuming."
	}
	return report
}

func pendingRecoveryJournal(journals installationJournalReportSnapshot) *namedRecoveryJournal {
	if journals.Pending == nil || journals.Committed != nil && journals.Pending.Name <= journals.Committed.Name {
		return nil
	}
	return journals.Pending
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func recoveryPhaseLabel(phase string) string {
	return strings.ToLower(installationPhaseLabel(phase))
}

func runInstallationPlan(state installationState, liveChecks func() []installationCheck, out io.Writer) error {
	if state.State == "requires_attention" {
		printInstallationRecoveryGuidance(state, out)
		return nil
	}
	if state.State == "ambiguous" {
		printAmbiguousInstallationReview(state, out)
		return nil
	}
	checks := liveChecks()
	state = applyInstallationProgress(state, checks)
	printInstallationLiveCheckNotice(out)
	return printInstallationPlan(state, checks, out)
}

func printInstallationLiveCheckNotice(out io.Writer) {
	fmt.Fprintln(out, "Live checks query public DNS and the configured backup remote. Rclone may refresh and save OAuth credentials in its private credential file; remote listing does not verify upload permission.")
}

func printInstallationPlan(state installationState, checks []installationCheck, out io.Writer) error {
	fmt.Fprintf(out, "Installation %s · %s\n", state.InstallationID, installationStateLabel(state.State))
	if len(state.Profile) != 0 {
		for _, key := range []string{"os", "package_manager", "web_server", "database", "install_profile"} {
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
		fmt.Fprintf(out, "%02d  %-32s %s\n", i+1, installationPhaseLabel(phase), status)
	}
	actions := 0
	for _, check := range checks {
		if check.Status == "PASS" {
			continue
		}
		if actions == 0 {
			fmt.Fprintln(out, "\nNext steps:")
		}
		name := installationCheckLabel(check.Name)
		fmt.Fprintf(out, "  - %s (%s): %s\n", name, check.Status, check.Detail)
		actions++
	}
	if actions == 0 {
		fmt.Fprintln(out, "\nAll live installation checks passed.")
	}
	return nil
}

func installationCheckLabel(name string) string {
	labels := map[string]string{
		"stepanel-root-broker.service":    "Root broker",
		"stepanel.service":                "Panel service",
		"stepanel-worker.service":         "Backup worker service",
		"panel readiness":                 "Panel readiness",
		"offsite backup access":           "Offsite backup access",
		"public DNS":                      "Public DNS",
		"trusted HTTPS and reverse proxy": "Trusted HTTPS and reverse proxy",
		"external login":                  installationPhaseLabel("external_login"),
		"notification delivery":           installationPhaseLabel("notification_delivery"),
		"first website":                   installationPhaseLabel("first_website"),
		"recovery verification":           installationPhaseLabel("recovery_verification"),
	}
	if label := labels[name]; label != "" {
		return label
	}
	return name
}

var installationPhaseLabels = map[string]string{
	"host_discovery":            "Host discovery",
	"installation_profile":      "Choose your hosting setup",
	"dependency_preflight":      "Check required software and resources",
	"administrator_enrollment":  "Create the administrator account",
	"storage_and_notifications": "Set up backups and alerts",
	"change_review":             "Review planned changes",
	"installation_transaction":  "Install and configure services",
	"first_login_verification":  "Verify panel access",
	"first_website":             "Create your first website",
	"recovery_verification":     "Test backup recovery",
	"complete":                  "Complete",
	"notification_delivery":     "Notification delivery",
	"public_dns":                "Public DNS",
	"trusted_https":             "Trusted HTTPS",
	"external_login":            "External login access",
	"offsite_backup_access":     "Offsite backup access",
	"restore_rehearsal":         "Restore rehearsal",
}

func installationPhaseLabel(phase string) string {
	if label := installationPhaseLabels[phase]; label != "" {
		return label
	}
	return strings.ToUpper(strings.ReplaceAll(phase, "_", " "))
}

func installationStateLabel(state string) string {
	switch state {
	case "not_started":
		return "Not started"
	case "partially_configured":
		return "Setup in progress"
	case "core_ready":
		return "Panel installed; first-use checks remain"
	case "complete":
		return "Setup complete"
	case "requires_attention":
		return "Needs recovery review"
	case "ambiguous":
		return "Installation state needs review"
	case "legacy_untracked":
		return "Existing installation needs verification"
	default:
		return strings.ToUpper(strings.ReplaceAll(state, "_", " "))
	}
}

func formatInstallationPhases(phases []string) string {
	labels := make([]string, 0, len(phases))
	for _, phase := range phases {
		labels = append(labels, installationPhaseLabel(phase))
	}
	if len(labels) == 0 {
		return "none"
	}
	return strings.Join(labels, ", ")
}

func formatRevalidationChecks(checks []string) string {
	labels := make([]string, 0, len(checks))
	for _, check := range checks {
		labels = append(labels, installationPhaseLabel(check))
	}
	if len(labels) == 0 {
		return "none"
	}
	return strings.Join(labels, ", ")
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
	checks = append(checks, verifyInstallationOffsiteStorage(state))
	if state.PanelHostname == "" {
		checks = append(checks, installationCheck{Name: "public DNS", Status: "PENDING", Detail: "panel hostname is not recorded; inspect the setup configuration"})
		checks = append(checks, installationCheck{Name: "trusted HTTPS", Status: "PENDING", Detail: "panel hostname is not recorded"})
		checks = append(checks, externalLoginCheck(state))
		return checks
	}
	addresses, dnsErr := lookupPublicDNS(state.PanelHostname)
	if dnsErr != nil || len(addresses) == 0 {
		checks = append(checks, installationCheck{Name: "public DNS", Status: "PENDING", Detail: "hostname did not resolve through public DNS; publish A/AAAA records and ensure outbound DNS is available"})
	} else {
		checks = append(checks, installationCheck{Name: "public DNS", Status: "PASS", Detail: fmt.Sprintf("public resolver returned %s; confirm these addresses point to this server", strings.Join(addresses, ", "))})
	}
	loginOK, loginStatus, err := probeTrustedHTTPSLogin(newTrustedHTTPSClient(state.PanelHostname), "https://"+state.PanelHostname+"/login")
	if err != nil {
		checks = append(checks, installationCheck{Name: "trusted HTTPS and reverse proxy", Status: "PENDING", Detail: trustedHTTPSFailureDetailForError(state, err.Error(), err)})
	} else {
		if !loginOK {
			detail := fmt.Sprintf("login route did not return StePanel's sign-in page (HTTP %d); check CDN/reverse-proxy routing and the panel web service", loginStatus)
			checks = append(checks, installationCheck{Name: "trusted HTTPS and reverse proxy", Status: "PENDING", Detail: trustedHTTPSFailureDetail(state, detail)})
		} else {
			detail := fmt.Sprintf("trusted HTTPS login route returned StePanel's sign-in page (HTTP %d)", loginStatus)
			checks = append(checks, installationCheck{Name: "trusted HTTPS and reverse proxy", Status: "PASS", Detail: detail})
		}
	}
	checks = append(checks, externalLoginCheck(state))
	return checks
}

func newTrustedHTTPSClient(hostname string) *http.Client {
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	return &http.Client{Timeout: 5 * time.Second, Transport: transport, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects while checking the panel login route")
		}
		if !trustedHTTPSRedirect(request, hostname) {
			return errors.New("panel login route redirected away from the same-host HTTPS origin")
		}
		return nil
	}}
}

func probeTrustedHTTPSLogin(client *http.Client, loginURL string) (bool, int, error) {
	response, err := client.Get(loginURL)
	if err != nil {
		return false, 0, err
	}
	defer response.Body.Close()
	return trustedHTTPSLoginResponse(response), response.StatusCode, nil
}

func trustedHTTPSLoginResponse(response *http.Response) bool {
	if response == nil || response.StatusCode != http.StatusOK || response.Body == nil {
		return false
	}
	const maxLoginPageBytes = 1 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxLoginPageBytes+1))
	if err != nil || len(body) > maxLoginPageBytes {
		return false
	}
	page := string(body)
	return strings.Contains(page, "<title>Sign in · StePanel</title>") &&
		strings.Contains(page, `<input id="username" name="username"`)
}

func trustedHTTPSRedirect(request *http.Request, hostname string) bool {
	if request == nil || request.URL == nil || request.URL.User != nil {
		return false
	}
	if !strings.EqualFold(request.URL.Scheme, "https") {
		return false
	}
	hostMatches := strings.EqualFold(strings.TrimSuffix(request.URL.Hostname(), "."), strings.TrimSuffix(hostname, "."))
	if !hostMatches {
		return false
	}
	return request.URL.Port() == "" || request.URL.Port() == "443"
}

func trustedHTTPSFailureDetail(state installationState, reason string) string {
	return trustedHTTPSFailureDetailForError(state, reason, errors.New(reason))
}

func trustedHTTPSFailureDetailForError(state installationState, reason string, cause error) string {
	nextStep := "Check that public DNS points to this server and inbound ports 80 and 443 are reachable, then run `sudo stepanelctl install resume` again."
	switch {
	case isCertificateVerificationFailure(cause):
		nextStep = "The certificate is untrusted, expired, or does not match this hostname. Issue or renew a certificate for the panel hostname, then run `sudo stepanelctl install resume` again."
	case isPublicDNSFailure(cause):
		nextStep = "Check the hostname's public A and AAAA records and ensure DNS queries can reach a public resolver; correct the records, then run `sudo stepanelctl install resume` again."
	case isConnectionRefused(cause):
		nextStep = "The host refused HTTPS on port 443. Check that the selected web server is listening and that host/provider firewall rules allow inbound TCP 443, then run `sudo stepanelctl install resume` again."
	case isConnectionTimeout(cause):
		nextStep = "The HTTPS connection timed out. Check inbound TCP 443 at the host and provider firewall, CDN/reverse-proxy forwarding, and whether an advertised IPv6 address reaches this server; then retry."
	case isPanelRouteFailure(cause):
		nextStep = "HTTPS connected, but the panel login route did not return StePanel's sign-in page. Check CDN/reverse-proxy host, upstream, and redirect settings, then run `sudo stepanelctl install resume` again."
	}
	switch strings.ToLower(state.Profile["web_server"]) {
	case "caddy":
		if !isCertificateVerificationFailure(cause) && !isPublicDNSFailure(cause) && !isConnectionRefused(cause) && !isConnectionTimeout(cause) && !isPanelRouteFailure(cause) {
			nextStep = "Caddy requests and renews certificates automatically after public DNS points to this server and inbound ports 80 and 443 are reachable. Fix DNS or firewall access, then retry; if both are correct, inspect `sudo journalctl -u caddy --since -30m`."
		}
	case "apache":
		if isCertificateVerificationFailure(cause) {
			// The certificate-specific remediation above is more useful than
			// repeating the generic Certbot command.
		} else if info, err := os.Lstat("/usr/local/sbin/stepanel-certbot"); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 && !isConnectionRefused(cause) && !isConnectionTimeout(cause) && !isPublicDNSFailure(cause) && !isPanelRouteFailure(cause) {
			nextStep = fmt.Sprintf("After public DNS points to this server and inbound ports 80 and 443 are reachable, issue the Apache certificate with `sudo stepanel-certbot %s CERTIFICATE_CONTACT_EMAIL`, then run `sudo stepanelctl install resume` again.", shellQuote(state.PanelHostname))
		} else if !isConnectionRefused(cause) && !isConnectionTimeout(cause) && !isPublicDNSFailure(cause) && !isPanelRouteFailure(cause) {
			nextStep = "Configure trusted TLS for the Apache panel route after public DNS points to this server and inbound ports 80 and 443 are reachable, then run `sudo stepanelctl install resume` again."
		}
	case "openlitespeed":
		if !isCertificateVerificationFailure(cause) && !isPublicDNSFailure(cause) && !isConnectionRefused(cause) && !isConnectionTimeout(cause) && !isPanelRouteFailure(cause) {
			nextStep = "Configure and verify trusted TLS and the reverse-proxy route for OpenLiteSpeed after public DNS points to this server and inbound ports 80 and 443 are reachable, then run `sudo stepanelctl install resume` again."
		}
	}
	return reason + "; " + nextStep
}

func isCertificateVerificationFailure(err error) bool {
	var verificationErr *tls.CertificateVerificationError
	return errors.As(err, &verificationErr)
}

func isPublicDNSFailure(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr)
}

func isConnectionRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}

func isConnectionTimeout(err error) bool {
	var networkErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkErr) && networkErr.Timeout())
}

func isPanelRouteFailure(err error) bool {
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "redirect") || strings.Contains(lower, "login route")
}

func externalLoginCheck(state installationState) installationCheck {
	if state.PanelHostname == "" {
		return installationCheck{Name: "external login", Status: "PENDING", Detail: "finish setup with the panel hostname, then confirm login access from a separate network"}
	}
	verifiedAt, err := time.Parse(time.RFC3339, state.ExternalLoginVerifiedAt)
	if err == nil && state.ExternalLoginHostname == state.PanelHostname {
		return installationCheck{Name: "external login", Status: "PASS", Detail: fmt.Sprintf("operator confirmed https://%s/login from a separate network at %s", state.PanelHostname, verifiedAt.UTC().Format(time.RFC3339))}
	}
	return installationCheck{Name: "external login", Status: "PENDING", Detail: fmt.Sprintf("from a separate network, open https://%s/login, then run `sudo stepanelctl install confirm-external-login`", state.PanelHostname)}
}

func externalLoginConfirmationMatches(input, hostname string) bool {
	return hostname != "" && strings.TrimSpace(input) == "EXTERNAL LOGIN VERIFIED "+hostname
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
	if strings.HasPrefix(target, "-") || !strings.Contains(target, ":") || strings.ContainsAny(target, "\x00\r\n") {
		// The panel refuses such a target too; never hand rclone an option.
		return installationCheck{Name: "offsite backup access", Status: "PENDING", Detail: "the recorded offsite destination is not an rclone remote such as s3:bucket/stepanel; rerun setup to choose it again"}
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
		return installationCheck{Name: "offsite backup access", Status: "PENDING", Detail: "read-only remote listing failed; OAuth credentials may have been refreshed and saved; run `sudo -v`, inspect credentials and provider access, then resume"}
	}
	return installationCheck{Name: "offsite backup access", Status: "PASS", Detail: "StePanel service-account credentials can access the configured remote; an OAuth refresh may have been saved. The read-only listing does not verify upload permissions."}
}

func verifyInstallationOffsiteStorage(state installationState) installationCheck {
	if state.Profile["install_profile"] == "staging-only" && state.OffsiteTarget == "" {
		return installationCheck{
			Name:   "offsite backup access",
			Status: "DEFERRED",
			Detail: "staging-only profile does not require offsite backups; configure and verify offsite storage before hosting production data",
		}
	}
	return verifyOffsiteStorage(state.OffsiteTarget)
}

type installationAPIProgress struct {
	SiteCount                                 int    `json:"site_count"`
	RehearsedSiteCount                        int    `json:"rehearsed_site_count"`
	ApplicationTestedSiteCount                int    `json:"application_tested_site_count"`
	LatestBackupRestorePassedSiteCount        int    `json:"latest_backup_restore_passed_site_count"`
	LatestBackupOffsiteRestorePassedSiteCount int    `json:"latest_backup_offsite_restore_passed_site_count"`
	RecoveryEvidenceExpiredSiteCount          int    `json:"recovery_evidence_expired_site_count"`
	FirstWebsiteComplete                      bool   `json:"first_website_complete"`
	RecoveryVerificationComplete              bool   `json:"recovery_verification_complete"`
	OffsiteRestoreVerified                    bool   `json:"offsite_restore_verified"`
	NotificationTestComplete                  bool   `json:"notification_test_complete"`
	NotificationTestDetail                    string `json:"notification_test_detail"`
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
	} else if progress.LatestBackupRestorePassedSiteCount < progress.SiteCount {
		recovery.Detail = fmt.Sprintf("%d of %d latest backups have passed a full application restore; restore tests of older backups do not verify the newest recovery point", progress.LatestBackupRestorePassedSiteCount, progress.SiteCount)
	} else if progress.RecoveryEvidenceExpiredSiteCount > 0 {
		recovery.Detail = fmt.Sprintf("recovery evidence is expired for %d website(s); refresh backup verification and restore tests", progress.RecoveryEvidenceExpiredSiteCount)
	} else if progress.LatestBackupOffsiteRestorePassedSiteCount < progress.SiteCount {
		recovery.Detail = fmt.Sprintf("%d of %d latest backups have a verified offsite restore", progress.LatestBackupOffsiteRestorePassedSiteCount, progress.SiteCount)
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
