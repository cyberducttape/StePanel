package stepanel

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type operatorAlertTestChannel struct {
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// testOperatorNotifications sends an explicit test message through the same
// secured delivery paths as real alerts. It does not create a fake job or
// alter the durable alert outbox.
func (a *App) testOperatorNotifications(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if err := validateOperatorAlertConfig(a.Config); err != nil {
		http.Error(w, "operator alert configuration is invalid: "+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if !operatorAlertsConfigured(a.Config) {
		http.Error(w, "configure an SMTP or webhook alert destination before sending a test", http.StatusConflict)
		return
	}
	now := time.Now().UTC()
	a.operatorNotificationTestMu.Lock()
	if !a.operatorNotificationTestAt.IsZero() && now.Sub(a.operatorNotificationTestAt) < 30*time.Second {
		a.operatorNotificationTestMu.Unlock()
		http.Error(w, "wait 30 seconds before sending another operator alert test", http.StatusTooManyRequests)
		return
	}
	a.operatorNotificationTestAt = now
	a.operatorNotificationTestMu.Unlock()

	username := a.Auth.UsernameForRequest(r)
	channels := make([]string, 0, 2)
	if a.Config.AlertWebhookURL != "" {
		channels = append(channels, "webhook")
	}
	if a.Config.AlertSMTPHost != "" {
		channels = append(channels, "email")
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, username, "operator.alert.test", username, "channels="+strings.Join(channels, ","))
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}

	payload := operatorAlertPayload{
		Event: operatorNotificationPayloadName, EventID: "test-" + newRequestID(),
		JobID: "test", JobKind: "notification.delivery-test", Resource: "StePanel setup",
		State: "test", CreatedAt: now, Test: true,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		intent.Failed("could not encode delivery test")
		http.Error(w, "could not prepare the operator alert test", http.StatusInternalServerError)
		return
	}
	results := make(map[string]operatorAlertTestChannel, len(channels))
	var failures []string
	if a.Config.AlertWebhookURL != "" {
		if err := deliverOperatorWebhook(r.Context(), a.Config, payload.EventID, body); err != nil {
			results["webhook"] = operatorAlertTestChannel{Status: "failed", Detail: err.Error()}
			failures = append(failures, "webhook")
		} else {
			results["webhook"] = operatorAlertTestChannel{Status: "passed", Detail: "test event accepted by the endpoint"}
		}
	}
	if a.Config.AlertSMTPHost != "" {
		if err := deliverOperatorEmail(r.Context(), a.Config, payload); err != nil {
			results["email"] = operatorAlertTestChannel{Status: "failed", Detail: err.Error()}
			failures = append(failures, "email")
		} else {
			results["email"] = operatorAlertTestChannel{Status: "passed", Detail: "test message accepted by the SMTP server"}
		}
	}
	if a.Notifications == nil {
		intent.Failed("notification status store unavailable")
		http.Error(w, "alert test result could not be saved", http.StatusServiceUnavailable)
		return
	}
	if err := a.Notifications.recordTest(r.Context(), a.Config, len(failures) == 0, now); err != nil {
		intent.Failed("notification status could not be saved")
		http.Error(w, "alert test result could not be saved", http.StatusServiceUnavailable)
		return
	}
	if len(failures) > 0 {
		intent.Failed("delivery failed for: " + strings.Join(failures, ","))
	} else {
		intent.Completed("channels=" + strings.Join(channels, ","))
	}
	if r.Context().Err() != nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"all_delivered": len(failures) == 0, "channels": results})
}
