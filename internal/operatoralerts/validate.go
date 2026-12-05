// Package operatoralerts owns validation shared by setup and runtime alert
// delivery, so saved settings cannot pass one path and fail the other.
package operatoralerts

import (
	"errors"
	"fmt"
	"net/mail"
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
		if len(config.WebhookSecret) < 32 {
			return errors.New("STEPANEL_ALERT_WEBHOOK_SECRET must contain at least 32 characters when a webhook URL is configured")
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
		address, err := mail.ParseAddress(value)
		if err != nil || address.Address != value || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("%s must be a single email address", name)
		}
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
