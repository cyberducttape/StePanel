package stepanel

// Customer account self-service endpoints: invitation acceptance and the
// signed-in customer's password, MFA, recovery codes, and sessions.

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	passwordvalidation "github.com/cyberducttape/StePanel/internal/password"
	"github.com/skip2/go-qrcode"
	"golang.org/x/crypto/bcrypt"
)

func (a *App) acceptAccountInvitation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if a.Accounts == nil {
		http.Error(w, "customer account storage is unavailable", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if err := passwordvalidation.Validate(input.Password, 20); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	invitation, ok, err := a.Accounts.LookupInvitation(input.Token)
	if err != nil {
		http.Error(w, "unable to validate invitation", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "invitation is invalid, expired, or already used", http.StatusGone)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+invitation.Username)
	if lockErr != nil {
		http.Error(w, "account activation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if _, ok, err = a.Accounts.LookupInvitation(input.Token); err != nil {
		http.Error(w, "unable to validate invitation", http.StatusServiceUnavailable)
		return
	} else if !ok {
		http.Error(w, "invitation is invalid, expired, or already used", http.StatusGone)
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, "customer invitation", "hosting.account.invitation-accepted", invitation.Username, "customer selected a password; MFA enrollment required")
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	if _, err := a.Accounts.Create(invitation.Username, input.Password, "", invitation.Plan, nil); err != nil {
		intent.Failed(err.Error())
		http.Error(w, "unable to activate customer account: "+err.Error(), http.StatusConflict)
		return
	}
	account, err := a.Accounts.SetPassword(invitation.Username, input.Password)
	if err != nil {
		intent.Failed("save customer-selected password: " + err.Error() + a.removeUnactivatedLogin(invitation.Username))
		http.Error(w, "unable to save the new password", http.StatusServiceUnavailable)
		return
	}
	pendingResources, resourceErr := a.ensurePlanResourcesContext(operationCtx, account)
	if resourceErr != nil || len(pendingResources) > 0 {
		removal := a.removeUnactivatedLogin(invitation.Username)
		if resourceErr != nil {
			intent.Failed("plan resources unavailable: " + resourceErr.Error() + removal)
		} else {
			intent.Failed("plan resources pending: " + strings.Join(pendingResources, ",") + removal)
		}
		http.Error(w, "account activation could not finish because plan resources are not ready; ask the hosting provider to issue a new invitation", http.StatusServiceUnavailable)
		return
	}
	if err := operationCtx.Err(); err != nil {
		intent.Failed("account activation cancelled before invitation redemption: " + err.Error() + a.removeUnactivatedLogin(invitation.Username))
		http.Error(w, "account activation was cancelled; try again or ask the hosting provider for a new invitation", http.StatusServiceUnavailable)
		return
	}
	if _, err := a.Accounts.RedeemInvitation(input.Token, time.Now().UTC()); err != nil {
		intent.Failed("consume invitation: " + err.Error() + a.removeUnactivatedLogin(invitation.Username))
		http.Error(w, "invitation could not be consumed; ask the hosting provider for help", http.StatusServiceUnavailable)
		return
	}
	intent.Completed("account active; customer must enroll an authenticator at first sign-in")
	writeJSON(w, http.StatusCreated, map[string]any{"username": invitation.Username, "login_url": "/login", "mfa_enrollment_required": true})
}

// removeUnactivatedLogin withdraws the login of an activation that failed. If
// that fails too, the customer's password already works, so the returned text
// goes into the audit outcome and the log for the hosting provider.
func (a *App) removeUnactivatedLogin(username string) string {
	err := a.Accounts.RemoveLogin(username)
	if err == nil {
		return ""
	}
	log.Printf("account activation of %q failed and its login could not be removed: %v", username, err)
	return "; the login could not be removed and remains usable: " + err.Error()
}

func (a *App) accountInvitationPage(w http.ResponseWriter, r *http.Request) {
	page, err := webAssets.ReadFile("web/invite.html")
	if err != nil {
		http.Error(w, "invitation page is unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page)
}

func (a *App) customerPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "account credential mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	var input struct {
		CurrentPassword string `json:"current_password"`
		CurrentTOTP     string `json:"current_totp"`
		Password        string `json:"password"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if !a.reauthenticateCustomer(w, r, username, input.CurrentPassword, input.CurrentTOTP) {
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.password-changed", username, "customer password change")
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	if _, err := a.Accounts.SetPassword(username, input.Password); err != nil {
		intent.Failed(err.Error())
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Auth.sessions != nil {
		if err := a.Auth.sessions.revokeUser(username); err != nil {
			intent.Completed("password changed; session revocation failed: " + err.Error())
			http.Error(w, "password changed but session revocation could not be persisted", http.StatusServiceUnavailable)
			return
		}
	}
	intent.Completed("customer completed password recovery")
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) customerRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	var input struct {
		CurrentPassword string `json:"current_password"`
		CurrentTOTP     string `json:"current_totp"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	account, ok := a.Accounts.Get(username)
	if !ok {
		http.Error(w, "customer account not found", http.StatusNotFound)
		return
	}
	if !account.MFAConfigured {
		http.Error(w, "enable authenticator MFA before generating recovery codes", http.StatusConflict)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "account credential mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if !a.reauthenticateCustomer(w, r, username, input.CurrentPassword, input.CurrentTOTP) {
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.recovery-codes-generated", username, "customer replaced one-time recovery codes")
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	account, codes, err := a.Accounts.GenerateRecoveryCodes(username)
	if err != nil {
		intent.Failed(err.Error())
		http.Error(w, "could not save recovery codes", http.StatusInternalServerError)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Auth.sessions != nil {
		if err := a.Auth.sessions.revokeUser(username); err != nil {
			intent.Completed("recovery codes generated; session revocation failed: " + err.Error())
			http.Error(w, "recovery codes saved but session revocation could not be persisted", http.StatusServiceUnavailable)
			return
		}
	}
	intent.Completed("customer generated one-time recovery codes and sessions were revoked")
	w.Header().Set("Cache-Control", "no-store, private")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"account": publicHostingAccount(account), "recovery_codes": codes})
}

func (a *App) customerMFASetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	if _, ok := a.Accounts.Get(username); !ok {
		http.Error(w, "customer account not found", http.StatusNotFound)
		return
	}
	secretBytes := make([]byte, 20)
	if _, err := io.ReadFull(rand.Reader, secretBytes); err != nil {
		http.Error(w, "could not generate authenticator setup", http.StatusInternalServerError)
		return
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secretBytes)
	issuer := "StePanel"
	label := issuer + ":" + username
	uri := (&url.URL{
		Scheme: "otpauth",
		Host:   "totp",
		Path:   "/" + label,
		RawQuery: url.Values{
			"secret": {secret}, "issuer": {issuer}, "algorithm": {"SHA1"},
			"digits": {"6"}, "period": {"30"},
		}.Encode(),
	}).String()
	qr, err := qrcode.Encode(uri, qrcode.Medium, 256)
	if err != nil {
		http.Error(w, "could not create authenticator QR code", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store, private")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]string{
		"secret":      secret,
		"otpauth_uri": uri,
		"qr_data_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(qr),
	})
}

func (a *App) customerMFA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "account credential mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	var input struct {
		CurrentPassword string `json:"current_password"`
		CurrentTOTP     string `json:"current_totp"`
		TOTPSecret      string `json:"totp_secret"`
		Code            string `json:"code"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if !a.reauthenticateCustomer(w, r, username, input.CurrentPassword, input.CurrentTOTP) {
		return
	}
	if !newSetupHost().VerifyTOTP(input.TOTPSecret, strings.TrimSpace(input.Code), time.Now().UTC()) {
		http.Error(w, "authenticator code did not match; scan the QR code and try the current 6-digit code", http.StatusUnprocessableEntity)
		return
	}
	action := "hosting.account.mfa-enrolled"
	detail := "customer MFA enrollment"
	if existing, ok := a.Accounts.Get(username); ok && existing.MFAConfigured {
		action = "hosting.account.mfa-rotated"
		detail = "customer authenticator replacement"
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), action, username, detail)
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	if _, err := a.Accounts.SetTOTP(username, input.TOTPSecret); err != nil {
		intent.Failed(err.Error())
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Auth.sessions != nil {
		if err := a.Auth.sessions.revokeUser(username); err != nil {
			intent.Completed("MFA enrolled; session revocation failed: " + err.Error())
			http.Error(w, "MFA enrollment saved but session revocation could not be persisted", http.StatusServiceUnavailable)
			return
		}
	}
	intent.Completed("customer enrolled authenticator MFA; session revoked")
	w.WriteHeader(http.StatusNoContent)
}

// reauthenticateCustomer ensures a stolen customer session alone cannot
// replace the account's password or authenticator. Existing MFA accounts
// must prove the current factor with a fresh, replay-protected code.
func (a *App) reauthenticateCustomer(w http.ResponseWriter, r *http.Request, username, password, totp string) bool {
	key := a.Auth.ClientIP(r) + "\x00" + username
	if a.Auth.credentialLimiter != nil && !a.Auth.credentialLimiter.Allow(key) {
		http.Error(w, "too many credential verification attempts; try again later", http.StatusTooManyRequests)
		return false
	}
	account, ok := a.Accounts.Get(username)
	valid := ok && bcrypt.CompareHashAndPassword([]byte(account.PasswordHash), []byte(password)) == nil
	if valid && account.MFAConfigured {
		secret, err := decodeTOTPSecret(account.TOTPSecret)
		valid = err == nil && a.Auth.consumeTOTPFor(username, secret, strings.TrimSpace(totp), time.Now().UTC())
	}
	if !valid {
		http.Error(w, "current password or authenticator code is incorrect", http.StatusForbidden)
		return false
	}
	if a.Auth.credentialLimiter != nil {
		a.Auth.credentialLimiter.Reset(key)
	}
	return true
}

// customerSessionsRevoke is the self-service "log out of all other devices"
// action. Unlike password/MFA changes, which revoke every session for the
// account including the one making the request, this deliberately keeps the
// caller's own current session valid - it exists for a customer who suspects
// a stolen cookie or a lingering session on another device, without forcing
// themselves to log back in immediately.
func (a *App) customerSessionsRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "account session mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account session mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Auth.sessions != nil {
		currentID := a.Auth.sessionID(r)
		if err := a.Auth.sessions.revokeUserExcept(username, currentID); err != nil {
			http.Error(w, "sessions could not be revoked", http.StatusServiceUnavailable)
			return
		}
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account session mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	RevocationAudit(a.Config.AuditLog, username, "hosting.account.sessions-revoked", username, "customer logged out other sessions")
	w.WriteHeader(http.StatusNoContent)
}
