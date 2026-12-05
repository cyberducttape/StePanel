package operatoralerts

import (
	"strings"
	"testing"
)

func TestEncodeEnvironmentClearsEveryPreviouslyConfiguredChannel(t *testing.T) {
	content, err := EncodeEnvironment(Config{})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if len(lines) != 8 {
		t.Fatalf("environment contains %d settings, want all 8 alert settings", len(lines))
	}
	for _, name := range []string{
		"STEPANEL_ALERT_EMAIL_FROM", "STEPANEL_ALERT_EMAIL_TO", "STEPANEL_ALERT_SMTP_HOST",
		"STEPANEL_ALERT_SMTP_PASSWORD", "STEPANEL_ALERT_SMTP_PORT", "STEPANEL_ALERT_SMTP_USER",
		"STEPANEL_ALERT_WEBHOOK_SECRET", "STEPANEL_ALERT_WEBHOOK_URL",
	} {
		if !strings.Contains(string(content), name+`=""`) {
			t.Errorf("empty alert override for %s is missing", name)
		}
	}
}

func TestEncodeEnvironmentQuotesSecretsForSystemd(t *testing.T) {
	config := Config{
		EmailTo: "ops@example.test", EmailFrom: "panel@example.test",
		SMTPHost: "smtp.example.test", SMTPPort: 587,
		SMTPUser: "operator", SMTPPassword: `p$ss"word\\part`,
	}
	content, err := EncodeEnvironment(config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), `STEPANEL_ALERT_SMTP_PASSWORD="p\$ss\"word\\\\part"`) {
		t.Fatalf("SMTP password was not safely quoted in EnvironmentFile: %q", content)
	}
	if lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n"); len(lines) != 8 {
		t.Fatalf("SMTP password changed EnvironmentFile line count: %q", content)
	}
}

func TestChannelEnvironmentFilesContainOnlyTheirOwnSettings(t *testing.T) {
	config := Config{
		EmailTo: "ops@example.test", EmailFrom: "panel@example.test",
		SMTPHost: "smtp.example.test", SMTPPort: 587,
	}
	email, err := EncodeEmailEnvironment(config)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSuffix(string(email), "\n"), "\n"); len(lines) != 6 {
		t.Fatalf("email override has %d settings, want six: %s", len(lines), email)
	}
	if strings.Contains(string(email), "STEPANEL_ALERT_WEBHOOK_") {
		t.Fatalf("email override includes webhook settings: %s", email)
	}
	webhook, err := EncodeWebhookEnvironment(Config{
		WebhookURL: "https://alerts.example.test/hook", WebhookSecret: strings.Repeat("s", 40),
	})
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSuffix(string(webhook), "\n"), "\n"); len(lines) != 2 {
		t.Fatalf("webhook override has %d settings, want two: %s", len(lines), webhook)
	}
	if strings.Contains(string(webhook), "STEPANEL_ALERT_EMAIL_") || strings.Contains(string(webhook), "STEPANEL_ALERT_SMTP_") {
		t.Fatalf("webhook override includes email settings: %s", webhook)
	}
}
