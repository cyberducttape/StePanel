// Package operatoralerts owns validation shared by setup and runtime alert
// delivery, so saved settings cannot pass one path and fail the other.
package operatoralerts

import (
	"errors"
	"fmt"
	"net/mail"
	"sort"
	"strings"

	"github.com/cyberducttape/StePanel/internal/safehttp"
)

type Config struct {
	WebhookURL, WebhookSecret              string
	EmailTo, EmailFrom, SMTPHost, SMTPUser string
	SMTPPassword                           string
	SMTPPort                               int
}

func Validate(config Config) error {
	if config.WebhookURL != "" {
		if err := ValidateWebhookURL(config.WebhookURL); err != nil {
			return fmt.Errorf("STEPANEL_ALERT_WEBHOOK_URL: %w", err)
		}
		if err := ValidateWebhookSecret(config.WebhookSecret); err != nil {
			return fmt.Errorf("STEPANEL_ALERT_WEBHOOK_SECRET: %w", err)
		}
	} else if config.WebhookSecret != "" {
		return errors.New("STEPANEL_ALERT_WEBHOOK_SECRET requires a webhook URL")
	}
	anySMTP := config.EmailTo != "" || config.EmailFrom != "" || config.SMTPHost != "" || config.SMTPUser != "" || config.SMTPPassword != ""
	if !anySMTP {
		return nil
	}
	if config.EmailTo == "" || config.EmailFrom == "" || config.SMTPHost == "" {
		return errors.New("SMTP alerts require STEPANEL_ALERT_EMAIL_TO, STEPANEL_ALERT_EMAIL_FROM, and STEPANEL_ALERT_SMTP_HOST")
	}
	if err := ValidateSMTPHost(config.SMTPHost); err != nil || config.SMTPPort < 1 || config.SMTPPort > 65535 {
		return errors.New("STEPANEL_ALERT_SMTP_HOST or STEPANEL_ALERT_SMTP_PORT is invalid")
	}
	if (config.SMTPUser == "") != (config.SMTPPassword == "") {
		return errors.New("SMTP alert username and password must be configured together")
	}
	for name, value := range map[string]string{"STEPANEL_ALERT_EMAIL_TO": config.EmailTo, "STEPANEL_ALERT_EMAIL_FROM": config.EmailFrom} {
		if err := ValidateEmail(value); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func ValidateEmail(value string) error {
	address, err := mail.ParseAddress(value)
	if err != nil || address.Address != value || strings.ContainsAny(value, "\r\n") || len(value) > 254 {
		return errors.New("must be a single valid email address")
	}
	return nil
}

func ValidateWebhookSecret(value string) error {
	if len(value) < 32 || strings.ContainsAny(value, "\x00\r\n") {
		return errors.New("webhook signing secret must contain at least 32 bytes and no line breaks")
	}
	return nil
}

func ValidateSMTPHost(value string) error {
	if strings.TrimSpace(value) == "" || strings.ContainsAny(value, " \t\r\n\x00/\\") {
		return errors.New("SMTP server host is invalid")
	}
	return nil
}

func ValidateWebhookURL(value string) error {
	return (safehttp.Policy{}).ValidateURL(value)
}

// EncodeEnvironment renders an alert-only systemd EnvironmentFile. Every
// supported key is emitted so empty values explicitly clear older settings
// loaded from the primary installation environment file.
func EncodeEnvironment(config Config) ([]byte, error) {
	if err := Validate(config); err != nil {
		return nil, err
	}
	values := map[string]string{
		"STEPANEL_ALERT_EMAIL_FROM":     config.EmailFrom,
		"STEPANEL_ALERT_EMAIL_TO":       config.EmailTo,
		"STEPANEL_ALERT_SMTP_HOST":      config.SMTPHost,
		"STEPANEL_ALERT_SMTP_PASSWORD":  config.SMTPPassword,
		"STEPANEL_ALERT_SMTP_PORT":      "",
		"STEPANEL_ALERT_SMTP_USER":      config.SMTPUser,
		"STEPANEL_ALERT_WEBHOOK_SECRET": config.WebhookSecret,
		"STEPANEL_ALERT_WEBHOOK_URL":    config.WebhookURL,
	}
	if config.SMTPPort > 0 {
		values["STEPANEL_ALERT_SMTP_PORT"] = fmt.Sprintf("%d", config.SMTPPort)
	}
	return encodeEnvironment(values)
}

func EncodeEmailEnvironment(config Config) ([]byte, error) {
	if config.WebhookURL != "" || config.WebhookSecret != "" {
		return nil, errors.New("email environment cannot include webhook settings")
	}
	if err := Validate(config); err != nil {
		return nil, err
	}
	if config.EmailTo == "" || config.EmailFrom == "" || config.SMTPHost == "" {
		return nil, errors.New("email environment requires a recipient, sender, and SMTP host")
	}
	values := map[string]string{
		"STEPANEL_ALERT_EMAIL_FROM":    config.EmailFrom,
		"STEPANEL_ALERT_EMAIL_TO":      config.EmailTo,
		"STEPANEL_ALERT_SMTP_HOST":     config.SMTPHost,
		"STEPANEL_ALERT_SMTP_PASSWORD": config.SMTPPassword,
		"STEPANEL_ALERT_SMTP_PORT":     "",
		"STEPANEL_ALERT_SMTP_USER":     config.SMTPUser,
	}
	if config.SMTPPort > 0 {
		values["STEPANEL_ALERT_SMTP_PORT"] = fmt.Sprintf("%d", config.SMTPPort)
	}
	return encodeEnvironment(values)
}

func EncodeWebhookEnvironment(config Config) ([]byte, error) {
	if config.EmailTo != "" || config.EmailFrom != "" || config.SMTPHost != "" || config.SMTPPort != 0 || config.SMTPUser != "" || config.SMTPPassword != "" {
		return nil, errors.New("webhook environment cannot include email settings")
	}
	if err := Validate(config); err != nil {
		return nil, err
	}
	if config.WebhookURL == "" || config.WebhookSecret == "" {
		return nil, errors.New("webhook environment requires a URL and signing secret")
	}
	return encodeEnvironment(map[string]string{
		"STEPANEL_ALERT_WEBHOOK_SECRET": config.WebhookSecret,
		"STEPANEL_ALERT_WEBHOOK_URL":    config.WebhookURL,
	})
}

func encodeEnvironment(values map[string]string) ([]byte, error) {
	keys := make([]string, 0, len(values))
	for key, value := range values {
		if strings.ContainsAny(value, "\x00\r\n") {
			return nil, fmt.Errorf("%s may not contain NUL or line breaks", key)
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var output strings.Builder
	for _, key := range keys {
		output.WriteString(key)
		output.WriteByte('=')
		output.WriteString(encodeSystemdValue(values[key]))
		output.WriteByte('\n')
	}
	return []byte(output.String()), nil
}

func encodeSystemdValue(value string) string {
	var output strings.Builder
	output.Grow(len(value) + 2)
	output.WriteByte('"')
	for i := 0; i < len(value); i++ {
		switch ch := value[i]; ch {
		case '"', '\\', '`', '$':
			output.WriteByte('\\')
			output.WriteByte(ch)
		default:
			output.WriteByte(ch)
		}
	}
	output.WriteByte('"')
	return output.String()
}
