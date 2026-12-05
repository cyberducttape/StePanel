package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cyberducttape/StePanel/internal/operatoralerts"
)

func TestConfigureAlertsEmailCreatesPrivateSystemdOverride(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	var restartCalls int
	input := strings.NewReader("ops@example.test\n\nsmtp.example.test\n\n\nCONFIGURE EMAIL ALERTS\n")
	var output strings.Builder
	err := configureOperatorAlerts("email", input, &output, io.Discard, path, os.Getuid(), os.Getgid(), func(string, string) error { return nil }, func() error {
		restartCalls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `STEPANEL_ALERT_EMAIL_TO="ops@example.test"`) || !strings.Contains(string(data), `STEPANEL_ALERT_SMTP_PORT="587"`) {
		t.Fatalf("email configuration was not saved: %s", data)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("alert settings mode = %v, err=%v; want 0600", info.Mode().Perm(), err)
	}
	if restartCalls != 1 || !strings.Contains(output.String(), "Send test alert") {
		t.Fatalf("restart calls=%d or next step missing from output %q", restartCalls, output.String())
	}
}

func TestConfigureAlertsDoesNotEchoSMTPPassword(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	secret := `mail$"\password`
	input := strings.NewReader("ops@example.test\n\npanel@example.test\nsmtp.example.test\n587\noperator\n" + secret + "\nCONFIGURE EMAIL ALERTS\n")
	var output strings.Builder
	err := configureOperatorAlerts("email", input, &output, io.Discard, path, os.Getuid(), os.Getgid(), func(string, string) error { return nil }, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), secret) {
		t.Fatalf("SMTP password appeared in output: %q", output.String())
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "STEPANEL_ALERT_SMTP_PASSWORD=") || strings.Contains(string(data), secret) {
		t.Fatalf("SMTP password was not safely stored: %s (err=%v)", data, err)
	}
}

func TestConfigureAlertsWebhookDoesNotPrintSecretOrURLPath(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	secret := strings.Repeat("s", 40)
	input := strings.NewReader("https://alerts.example.test/private/token?key=secret\n" + secret + "\nCONFIGURE WEBHOOK ALERTS\n")
	var output strings.Builder
	err := configureOperatorAlerts("webhook", input, &output, io.Discard, path, os.Getuid(), os.Getgid(), func(string, string) error { return nil }, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), secret) || strings.Contains(output.String(), "/private/token") || strings.Contains(output.String(), "?key=") {
		t.Fatalf("configuration output leaked a secret or webhook path: %q", output.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), secret) {
		t.Fatal("webhook signing secret was not stored in the protected override")
	}
}

func TestConfigureAlertsClearNeedsExactConfirmation(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	if err := os.WriteFile(path, []byte("old-settings"), 0o600); err != nil {
		t.Fatal(err)
	}
	var restarted bool
	err := configureOperatorAlerts("clear", strings.NewReader("no\n"), io.Discard, io.Discard, path, os.Getuid(), os.Getgid(), func(string, string) error { return nil }, func() error {
		restarted = true
		return nil
	})
	if err == nil || restarted {
		t.Fatalf("unconfirmed clear err=%v restart=%v", err, restarted)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "old-settings" {
		t.Fatalf("unconfirmed clear changed settings: %q, err=%v", data, err)
	}
}

func TestConfigureAlertsRequiresDurableIntentAndRecordsOutcome(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	var events []string
	input := strings.NewReader("ops@example.test\n\nsmtp.example.test\n\n\nCONFIGURE EMAIL ALERTS\n")
	err := configureOperatorAlerts("email", input, io.Discard, io.Discard, path, os.Getuid(), os.Getgid(), func(action, detail string) error {
		events = append(events, action+":"+detail)
		if strings.HasSuffix(action, ".initiated") {
			return errors.New("audit unavailable")
		}
		return nil
	}, func() error { return nil })
	if err == nil {
		t.Fatal("configuration proceeded without a durable audit intent")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration changed without audit intent: %v", err)
	}

	events = nil
	input = strings.NewReader("ops@example.test\n\nsmtp.example.test\n\n\nCONFIGURE EMAIL ALERTS\n")
	err = configureOperatorAlerts("email", input, io.Discard, io.Discard, path, os.Getuid(), os.Getgid(), func(action, detail string) error {
		events = append(events, action)
		return nil
	}, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"operator.alerts.configured.initiated", "operator.alerts.configured"}
	if len(events) != len(want) || events[0] != want[0] || events[1] != want[1] {
		t.Fatalf("audit events = %v, want %v", events, want)
	}
}

func TestConfigureAlertsRecordsFailureOutcome(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	var events []string
	input := strings.NewReader("ops@example.test\n\nsmtp.example.test\n\n\nCONFIGURE EMAIL ALERTS\n")
	err := configureOperatorAlerts("email", input, io.Discard, io.Discard, path, os.Getuid(), os.Getgid(), func(action, detail string) error {
		events = append(events, action)
		return nil
	}, func() error { return errors.New("restart failed") })
	if err == nil {
		t.Fatal("restart failure was not returned")
	}
	want := []string{"operator.alerts.configured.initiated", "operator.alerts.configured.failed"}
	if len(events) != len(want) || events[0] != want[0] || events[1] != want[1] {
		t.Fatalf("audit events = %v, want %v", events, want)
	}
}

func TestMergeAlertEnvironmentPreservesTheOtherChannel(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	previous, err := operatoralerts.EncodeWebhookEnvironment(operatoralerts.Config{
		WebhookURL: "https://alerts.example.test/hook", WebhookSecret: strings.Repeat("s", 40),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, previous, 0o600); err != nil {
		t.Fatal(err)
	}
	updates, err := operatoralerts.EncodeEmailEnvironment(operatoralerts.Config{
		EmailTo: "ops@example.test", EmailFrom: "panel@example.test", SMTPHost: "smtp.example.test", SMTPPort: 587,
	})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := mergeOperatorAlertEnvironment(path, updates, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"STEPANEL_ALERT_WEBHOOK_URL=", "STEPANEL_ALERT_WEBHOOK_SECRET=", "STEPANEL_ALERT_EMAIL_TO="} {
		if !strings.Contains(string(merged), want) {
			t.Errorf("merged settings do not preserve both channels (%q): %s", want, merged)
		}
	}
}

func TestAlertEnvironmentChangeRollsBackWhenServiceRestartFails(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	previous := []byte("STEPANEL_ALERT_EMAIL_TO=\"old@example.test\"\n")
	if err := os.WriteFile(path, previous, 0o600); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	err := updateOperatorAlertEnvironmentFile(path, []byte("new settings\n"), os.Getuid(), os.Getgid(), func() error {
		restarts++
		if restarts == 1 {
			return errors.New("simulated restart failure")
		}
		return nil
	})
	if err == nil {
		t.Fatal("configuration reported success after service restart failed")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(previous) {
		t.Fatalf("previous settings were not restored: %q, err=%v", got, err)
	}
	if restarts != 2 {
		t.Fatalf("service restart attempted %d times, want initial and rollback restart", restarts)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("restored mode=%v err=%v", info.Mode().Perm(), err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		t.Fatalf("restored owner is unsafe: %#v", info.Sys())
	}
}

func TestAlertEnvironmentChangeRemovesNewFileAfterRestartFailure(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "ste-panel-alerts.env")
	restarts := 0
	err := updateOperatorAlertEnvironmentFile(path, []byte("new settings\n"), os.Getuid(), os.Getgid(), func() error {
		restarts++
		if restarts == 1 {
			return errors.New("simulated restart failure")
		}
		return nil
	})
	if err == nil {
		t.Fatal("configuration reported success after service restart failed")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new alert override remains after rollback: %v", err)
	}
	if restarts != 2 {
		t.Fatalf("service restart attempted %d times, want initial and rollback restart", restarts)
	}
}
