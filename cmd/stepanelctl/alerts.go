package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	stepanel "github.com/cyberducttape/StePanel"
	"github.com/cyberducttape/StePanel/internal/operatoralerts"
	"golang.org/x/term"
)

const operatorAlertEnvironmentPath = "/etc/ste-panel-alerts.env"
const operatorAlertAuditPath = "/var/lib/ste-panel/audit.jsonl"
const maxOperatorAlertInputBytes = 16 << 10

type alertTerminal struct {
	input  io.Reader
	file   *os.File
	reader *bufio.Reader
	output io.Writer
}

func newAlertTerminal(input io.Reader, output io.Writer) *alertTerminal {
	terminal := &alertTerminal{input: input, output: output}
	if file, ok := input.(*os.File); ok {
		terminal.file = file
	}
	terminal.reader = bufio.NewReader(input)
	return terminal
}

func (t *alertTerminal) line(prompt, defaultValue string) (string, error) {
	if defaultValue == "" {
		fmt.Fprint(t.output, prompt+": ")
	} else {
		fmt.Fprintf(t.output, "%s [%s]: ", prompt, defaultValue)
	}
	value, err := t.readLine()
	if err != nil {
		return "", err
	}
	if value == "" {
		value = defaultValue
	}
	return value, nil
}

func (t *alertTerminal) secret(prompt string) (string, error) {
	fmt.Fprint(t.output, prompt+": ")
	if t.file != nil && term.IsTerminal(int(t.file.Fd())) {
		value, err := term.ReadPassword(int(t.file.Fd()))
		fmt.Fprintln(t.output)
		return string(value), err
	}
	return t.lineWithoutPrompt()
}

func (t *alertTerminal) lineWithoutPrompt() (string, error) {
	return t.readLine()
}

func (t *alertTerminal) readLine() (string, error) {
	var value strings.Builder
	var one [1]byte
	for {
		var count int
		var err error
		if t.file != nil && term.IsTerminal(int(t.file.Fd())) {
			count, err = t.file.Read(one[:])
		} else {
			one[0], err = t.reader.ReadByte()
			if err == nil {
				count = 1
			}
		}
		if count == 1 {
			if one[0] == '\n' {
				return strings.TrimSuffix(value.String(), "\r"), nil
			}
			if value.Len() >= maxOperatorAlertInputBytes {
				return "", fmt.Errorf("input exceeds %d bytes", maxOperatorAlertInputBytes)
			}
			value.WriteByte(one[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) && value.Len() > 0 {
				return strings.TrimSuffix(value.String(), "\r"), nil
			}
			return "", err
		}
	}
}

func runAlertsCommand(args []string, input io.Reader, output, errOutput io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(output, "usage: sudo stepanelctl alerts configure email|webhook | sudo stepanelctl alerts clear")
		return nil
	}
	if os.Geteuid() != 0 {
		return errors.New("run this command with sudo so it can safely update StePanel's alert settings")
	}
	if err := verifyInstalledEnvironmentFile(); err != nil {
		return err
	}
	lock, err := acquireRecoveryAcknowledgementLock()
	if err != nil {
		return err
	}
	defer lock.Close()

	switch args[0] {
	case "configure":
		if len(args) != 2 || (args[1] != "email" && args[1] != "webhook") {
			return errors.New("usage: sudo stepanelctl alerts configure email|webhook")
		}
		return configureOperatorAlerts(args[1], input, output, errOutput, operatorAlertEnvironmentPath, 0, 0, recordOperatorAlertAudit, restartOperatorAlertServices)
	case "clear":
		if len(args) != 1 {
			return errors.New("usage: sudo stepanelctl alerts clear")
		}
		return configureOperatorAlerts("clear", input, output, errOutput, operatorAlertEnvironmentPath, 0, 0, recordOperatorAlertAudit, restartOperatorAlertServices)
	default:
		return fmt.Errorf("unknown alerts command %q; use `stepanelctl alerts --help`", args[0])
	}
}

func verifyInstalledEnvironmentFile() error {
	const path = "/etc/ste-panel.env"
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("StePanel installation settings are unavailable at %s: %w", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != 0 || stat.Nlink != 1 || info.Mode().Perm()&0o077 != 0 || info.Size() > 1<<20 {
		return errors.New("StePanel installation settings have unsafe type, ownership, permissions, links, or size")
	}
	return nil
}

func configureOperatorAlerts(mode string, input io.Reader, output, errOutput io.Writer, path string, ownerUID, ownerGID int, recordAudit func(action, detail string) error, restart func() error) error {
	terminal := newAlertTerminal(input, output)
	config := operatoralerts.Config{}
	switch mode {
	case "email":
		var err error
		config.EmailTo, err = promptAlertValue(terminal, "Alert recipient email", "", operatoralerts.ValidateEmail)
		if err != nil {
			return err
		}
		config.EmailFrom, err = promptAlertValue(terminal, "Sender email address", config.EmailTo, operatoralerts.ValidateEmail)
		if err != nil {
			return err
		}
		config.SMTPHost, err = promptAlertValue(terminal, "SMTP server hostname", "", operatoralerts.ValidateSMTPHost)
		if err != nil {
			return err
		}
		port, err := promptAlertValue(terminal, "SMTP port", "587", func(value string) error {
			number, parseErr := strconv.Atoi(value)
			if parseErr != nil || number < 1 || number > 65535 {
				return errors.New("enter a port from 1 to 65535")
			}
			return nil
		})
		if err != nil {
			return err
		}
		config.SMTPPort, _ = strconv.Atoi(port)
		config.SMTPUser, err = terminal.line("SMTP username (leave blank if not required)", "")
		if err != nil {
			return err
		}
		if config.SMTPUser != "" {
			config.SMTPPassword, err = terminal.secret("SMTP password or app password")
			if err != nil {
				return err
			}
		}
	case "webhook":
		var err error
		config.WebhookURL, err = promptAlertValue(terminal, "Webhook URL", "", operatoralerts.ValidateWebhookURL)
		if err != nil {
			return err
		}
		config.WebhookSecret, err = terminal.secret("Webhook signing secret (at least 32 bytes)")
		if err != nil {
			return err
		}
	case "clear":
		fmt.Fprintln(output, "This removes all configured SMTP and webhook alert destinations.")
	default:
		return errors.New("alert configuration mode must be email, webhook, or clear")
	}
	var content []byte
	var err error
	switch mode {
	case "email":
		content, err = operatoralerts.EncodeEmailEnvironment(config)
	case "webhook":
		content, err = operatoralerts.EncodeWebhookEnvironment(config)
	case "clear":
		content, err = operatoralerts.EncodeEnvironment(config)
	}
	if err != nil {
		fmt.Fprintf(errOutput, "Alert settings are invalid: %v\n", err)
		return err
	}
	if mode == "email" {
		fmt.Fprintf(output, "\nAlert plan: send to %s through %s:%d using STARTTLS.\n", config.EmailTo, config.SMTPHost, config.SMTPPort)
	} else if mode == "webhook" {
		parsed, _ := url.Parse(config.WebhookURL)
		fmt.Fprintf(output, "\nAlert plan: send signed HTTPS alerts to %s.\n", parsed.Hostname())
	}
	fmt.Fprintln(output, "Settings are stored in a root-only file; the panel and worker will restart.")
	confirmation := "CONFIGURE " + strings.ToUpper(mode) + " ALERTS"
	if mode == "clear" {
		confirmation = "CLEAR ALERTS"
	}
	fmt.Fprintf(output, "Type %q to apply: ", confirmation)
	answer, err := terminal.lineWithoutPrompt()
	if err != nil {
		return err
	}
	if strings.TrimSpace(answer) != confirmation {
		return errors.New("alert settings were not changed")
	}
	content, err = mergeOperatorAlertEnvironment(path, content, ownerUID)
	if err != nil {
		return fmt.Errorf("could not safely preserve existing alert settings: %w", err)
	}
	action := "operator.alerts.configured"
	if mode == "clear" {
		action = "operator.alerts.cleared"
	}
	if recordAudit == nil {
		return errors.New("security audit is unavailable; alert settings were not changed")
	}
	if err := recordAudit(action+".initiated", "provider="+mode); err != nil {
		return fmt.Errorf("security audit is unavailable; alert settings were not changed: %w", err)
	}
	if err := updateOperatorAlertEnvironmentFile(path, content, ownerUID, ownerGID, restart); err != nil {
		if auditErr := recordAudit(action+".failed", "provider="+mode+"; configuration attempt failed"); auditErr != nil {
			return errors.Join(err, fmt.Errorf("record failed alert configuration outcome: %w", auditErr))
		}
		return err
	}
	if err := recordAudit(action, "provider="+mode); err != nil {
		return fmt.Errorf("alert settings were applied and services restarted, but the security audit outcome could not be recorded: %w", err)
	}
	fmt.Fprintln(output, "Alert settings saved and the panel services restarted.")
	fmt.Fprintln(output, "Open Admin → Security and choose Send test alert to verify delivery.")
	return nil
}

func mergeOperatorAlertEnvironment(path string, updates []byte, ownerUID int) ([]byte, error) {
	values := make(map[string]string)
	if previous, existed, err := readPrivateAlertEnvironment(path, ownerUID); err != nil {
		return nil, err
	} else if existed {
		for _, line := range strings.Split(strings.TrimSuffix(string(previous), "\n"), "\n") {
			key, _, ok := strings.Cut(line, "=")
			if !ok || !operatorAlertEnvironmentKeys[key] || !strings.HasPrefix(line, key+`="`) || !strings.HasSuffix(line, `"`) {
				return nil, errors.New("existing alert settings contain an unsupported entry; inspect the root-only override before retrying")
			}
			if _, duplicate := values[key]; duplicate {
				return nil, fmt.Errorf("existing alert settings contain duplicate %s entries", key)
			}
			values[key] = line
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(updates), "\n"), "\n") {
		key, _, ok := strings.Cut(line, "=")
		if !ok || !operatorAlertEnvironmentKeys[key] || !strings.HasPrefix(line, key+`="`) || !strings.HasSuffix(line, `"`) {
			return nil, errors.New("generated alert settings contain an unsupported entry")
		}
		values[key] = line
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var output strings.Builder
	for _, key := range keys {
		output.WriteString(values[key])
		output.WriteByte('\n')
	}
	return []byte(output.String()), nil
}

var operatorAlertEnvironmentKeys = map[string]bool{
	"STEPANEL_ALERT_EMAIL_FROM": true, "STEPANEL_ALERT_EMAIL_TO": true,
	"STEPANEL_ALERT_SMTP_HOST": true, "STEPANEL_ALERT_SMTP_PASSWORD": true,
	"STEPANEL_ALERT_SMTP_PORT": true, "STEPANEL_ALERT_SMTP_USER": true,
	"STEPANEL_ALERT_WEBHOOK_SECRET": true, "STEPANEL_ALERT_WEBHOOK_URL": true,
}

func recordOperatorAlertAudit(action, detail string) error {
	actor := "root"
	if invokingUID := strings.TrimSpace(os.Getenv("SUDO_UID")); invokingUID != "" {
		if invokingUser, err := user.LookupId(invokingUID); err == nil {
			requestedName := strings.TrimSpace(os.Getenv("SUDO_USER"))
			if requestedName == "" || requestedName == invokingUser.Username {
				actor = invokingUser.Username
			}
		}
	}
	return stepanel.SecurityAuditRequired(operatorAlertAuditPath, actor, action, "operator-alerts", detail)
}

func promptAlertValue(terminal *alertTerminal, label, defaultValue string, validate func(string) error) (string, error) {
	for {
		value, err := terminal.line(label, defaultValue)
		if err != nil {
			return "", err
		}
		if err := validate(value); err != nil {
			fmt.Fprintf(terminal.output, "  %v\n", err)
			continue
		}
		return value, nil
	}
}

func restartOperatorAlertServices() error {
	// The worker may finish an active backup before stopping; its unit allows
	// up to 2h5m for a clean stop.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour+10*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "systemctl", "restart", "stepanel.service", "stepanel-worker.service")
	_, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("restarting StePanel services failed; inspect `systemctl status stepanel.service stepanel-worker.service`: %w", err)
	}
	return nil
}

func updateOperatorAlertEnvironmentFile(path string, content []byte, ownerUID, ownerGID int, restart func() error) error {
	previous, existed, err := readPrivateAlertEnvironment(path, ownerUID)
	if err != nil {
		return err
	}
	if err := writePrivateAlertEnvironment(path, content, ownerUID, ownerGID); err != nil {
		var restoreErr error
		if existed {
			restoreErr = writePrivateAlertEnvironment(path, previous, ownerUID, ownerGID)
		} else {
			restoreErr = removePrivateAlertEnvironment(path, ownerUID)
		}
		if restoreErr != nil {
			return fmt.Errorf("saving alert settings failed and prior settings could not be restored: %w (save: %v)", restoreErr, err)
		}
		return fmt.Errorf("saving alert settings failed; prior settings were restored: %w", err)
	}
	if err := restart(); err != nil {
		var restoreErr error
		if existed {
			restoreErr = writePrivateAlertEnvironment(path, previous, ownerUID, ownerGID)
		} else {
			restoreErr = removePrivateAlertEnvironment(path, ownerUID)
		}
		if restoreErr != nil {
			return fmt.Errorf("service restart failed and prior alert settings could not be restored: %w (restart: %v)", restoreErr, err)
		}
		if retryErr := restart(); retryErr != nil {
			return fmt.Errorf("service restart failed; prior alert settings were restored, but services did not restart with them: %w (initial restart: %v)", retryErr, err)
		}
		return fmt.Errorf("service restart failed; prior alert settings were restored: %w", err)
	}
	return nil
}

func readPrivateAlertEnvironment(path string, ownerUID int) ([]byte, bool, error) {
	if err := validateAlertEnvironmentDirectory(filepath.Dir(path), ownerUID); err != nil {
		return nil, false, err
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("open alert settings: %w", err)
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil || stat.Uid != uint32(ownerUID) || stat.Nlink != 1 || stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Mode&0o077 != 0 || stat.Size > 1<<20 {
		syscall.Close(fd)
		return nil, false, errors.New("alert settings file has unsafe type, ownership, permissions, links, or size")
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil {
		return nil, false, err
	}
	if len(content) > 1<<20 {
		return nil, false, errors.New("alert settings file exceeds 1 MiB")
	}
	return content, true, nil
}

func writePrivateAlertEnvironment(path string, content []byte, ownerUID, ownerGID int) (resultErr error) {
	if len(content) > 1<<20 {
		return errors.New("alert settings file exceeds 1 MiB")
	}
	if err := validateAlertEnvironmentDirectory(filepath.Dir(path), ownerUID); err != nil {
		return err
	}
	if _, existed, err := readPrivateAlertEnvironment(path, ownerUID); err != nil {
		return err
	} else if !existed {
		if _, err := os.Lstat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
			return errors.New("alert settings path changed during validation")
		}
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".stepanel-alerts.*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() {
		if err := os.Remove(temporaryPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, fmt.Errorf("remove temporary alert settings: %w", err))
		}
	}()
	if err := temporary.Chown(ownerUID, ownerGID); err != nil {
		return errors.Join(err, temporary.Close())
	}
	if err := temporary.Chmod(0o600); err != nil {
		return errors.Join(err, temporary.Close())
	}
	if _, err := temporary.Write(content); err != nil {
		return errors.Join(err, temporary.Close())
	}
	if err := temporary.Sync(); err != nil {
		return errors.Join(err, temporary.Close())
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return syncAlertEnvironmentDirectory(filepath.Dir(path))
}

func removePrivateAlertEnvironment(path string, ownerUID int) error {
	if _, existed, err := readPrivateAlertEnvironment(path, ownerUID); err != nil {
		return err
	} else if !existed {
		return nil
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncAlertEnvironmentDirectory(filepath.Dir(path))
}

func validateAlertEnvironmentDirectory(path string, ownerUID int) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("alert settings directory is unavailable or unsafe")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(ownerUID) || info.Mode().Perm()&0o022 != 0 {
		if !ok {
			return errors.New("alert settings directory has unavailable ownership metadata")
		}
		return fmt.Errorf("alert settings directory has unsafe ownership or permissions (uid=%d mode=%04o)", stat.Uid, info.Mode().Perm())
	}
	return nil
}

func syncAlertEnvironmentDirectory(path string) error {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	return syscall.Fsync(fd)
}
