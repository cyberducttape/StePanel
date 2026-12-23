package stepanel

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/accounts"
)

// The account model lives in internal/accounts; these names keep the root
// package's callers unchanged while the store is extracted incrementally.
type (
	HostingPlan           = accounts.HostingPlan
	HostingAccount        = accounts.HostingAccount
	HostingAccountSummary = accounts.Summary
)

// hostingPlans is the built-in plan table (the same map as accounts.Plans).
var hostingPlans = accounts.Plans

func publicHostingAccount(account HostingAccount) HostingAccountSummary {
	return accounts.Public(account)
}

func accountTenantID(account HostingAccount) string { return accounts.TenantID(account) }

func accountRole(account HostingAccount) string { return accounts.Role(account) }

func (a *App) accounts(w http.ResponseWriter, r *http.Request) {
	if a.Accounts == nil {
		http.Error(w, "shared-hosting accounts are unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/mfa") {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if actor := a.Auth.UsernameForRequest(r); !a.Auth.RecoveryActionAllowed(actor) {
			TelemetryAudit(a.Config.AuditLog, actor, "hosting.account.mfa-reset.throttled", actor, "account-recovery rate limit exceeded")
			http.Error(w, "too many account-recovery actions; try again later", http.StatusTooManyRequests)
			return
		}
		path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/mfa")
		username := safeUser(strings.Trim(path, "/"))
		if username == "" || strings.Contains(path, "/") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account recovery mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.mfa-reset", username, "TOTP regeneration and session revocation")
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		account, secret, err := a.Accounts.ResetTOTP(username)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if a.Auth.sessions != nil {
			if err := a.Auth.sessions.revokeUser(username); err != nil {
				intent.Completed("TOTP regenerated; session revocation failed: " + err.Error())
				http.Error(w, "MFA reset saved but session revocation could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		intent.Completed("TOTP regenerated and sessions revoked")
		writeJSON(w, http.StatusOK, map[string]any{"account": publicHostingAccount(account), "totp_secret": secret})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/recover") {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if actor := a.Auth.UsernameForRequest(r); !a.Auth.RecoveryActionAllowed(actor) {
			TelemetryAudit(a.Config.AuditLog, actor, "hosting.account.credentials-recovered.throttled", actor, "account-recovery rate limit exceeded")
			http.Error(w, "too many account-recovery actions; try again later", http.StatusTooManyRequests)
			return
		}
		path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/recover")
		username := safeUser(strings.Trim(path, "/"))
		if username == "" || strings.Contains(path, "/") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account recovery mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.credentials-recovered", username, "temporary password, new MFA, recovery codes, and session revocation")
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		account, password, totpSecret, recoveryCodes, err := a.Accounts.RecoverCredentials(username)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if a.Auth.sessions != nil {
			if err := a.Auth.sessions.revokeUser(username); err != nil {
				intent.Completed("credentials reset; session revocation failed: " + err.Error())
				http.Error(w, "credentials reset but session revocation could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		intent.Completed("temporary password, new MFA, recovery codes, and session revocation")
		writeJSON(w, http.StatusOK, map[string]any{"account": publicHostingAccount(account), "temporary_password": password, "totp_secret": totpSecret, "recovery_codes": recoveryCodes})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/recovery-codes") {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if actor := a.Auth.UsernameForRequest(r); !a.Auth.RecoveryActionAllowed(actor) {
			TelemetryAudit(a.Config.AuditLog, actor, "hosting.account.recovery-codes-generated.throttled", actor, "account-recovery rate limit exceeded")
			http.Error(w, "too many account-recovery actions; try again later", http.StatusTooManyRequests)
			return
		}
		path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/recovery-codes")
		username := safeUser(strings.Trim(path, "/"))
		if username == "" || strings.Contains(path, "/") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account recovery mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.recovery-codes-generated", username, "one-time recovery codes and session revocation")
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		account, codes, err := a.Accounts.GenerateRecoveryCodes(username)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if a.Auth.sessions != nil {
			if err := a.Auth.sessions.revokeUser(username); err != nil {
				intent.Completed("recovery codes generated; session revocation failed: " + err.Error())
				http.Error(w, "recovery codes saved but session revocation could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		intent.Completed("one-time recovery codes generated and sessions revoked")
		writeJSON(w, http.StatusOK, map[string]any{"account": publicHostingAccount(account), "recovery_codes": codes})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/sessions/revoke") {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if actor := a.Auth.UsernameForRequest(r); !a.Auth.RecoveryActionAllowed(actor) {
			TelemetryAudit(a.Config.AuditLog, actor, "hosting.account.sessions-revoked-by-admin.throttled", actor, "account-recovery rate limit exceeded")
			http.Error(w, "too many account-recovery actions; try again later", http.StatusTooManyRequests)
			return
		}
		path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/sessions/revoke")
		username := safeUser(strings.Trim(path, "/"))
		if username == "" || strings.Contains(path, "/") {
			http.Error(w, "invalid account", http.StatusBadRequest)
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
		if _, exists := a.Accounts.Get(username); !exists {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		if a.Auth.sessions != nil {
			if err := a.Auth.sessions.revokeUser(username); err != nil {
				http.Error(w, "session revocation could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.sessions-revoked-by-admin", username, "administrator forced logout")
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account session mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method == http.MethodPatch || r.Method == http.MethodDelete {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		username := strings.TrimPrefix(r.URL.Path, "/api/accounts/")
		username = safeUser(username)
		if username == "" || strings.Contains(r.URL.Path, "//") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if r.Method == http.MethodDelete {
			if account, exists := a.Accounts.Get(username); exists && len(account.Sites) > 0 {
				http.Error(w, "account still owns managed sites; detach or terminate workloads before removing the login", http.StatusConflict)
				return
			}
			intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.login-removed", username, "customer identity removal")
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			if a.APITokens != nil {
				if err := a.APITokens.revokeAll(username); err != nil {
					intent.Failed("API token revocation: " + err.Error())
					http.Error(w, "customer API token revocation could not be persisted", http.StatusServiceUnavailable)
					return
				}
			}
			if err := a.Accounts.RemoveLogin(username); err != nil {
				intent.Failed("API tokens revoked; login removal: " + err.Error())
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			if err := operationCtx.Err(); err != nil {
				http.Error(w, "account deletion cancelled because the mutation lock was lost", http.StatusConflict)
				return
			}
			if a.Auth.sessions != nil {
				if err := a.Auth.sessions.revokeUser(username); err != nil {
					intent.Completed("customer identity removed; session revocation failed: " + err.Error())
					http.Error(w, "customer removed but session revocation could not be persisted", http.StatusServiceUnavailable)
					return
				}
			}
			intent.Completed("customer identity removed after site ownership was cleared")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input struct {
			Suspended *bool    `json:"suspended"`
			Plan      string   `json:"plan"`
			Sites     []string `json:"sites"`
		}
		if err := decodeJSON(w, r, 8192, &input); err != nil {
			http.Error(w, "invalid account update", http.StatusBadRequest)
			return
		}
		if input.Suspended == nil && strings.TrimSpace(input.Plan) == "" && input.Sites == nil {
			http.Error(w, "suspended, plan, or sites is required", http.StatusBadRequest)
			return
		}
		if input.Suspended == nil {
			account, existing := a.Accounts.Get(username)
			if !existing {
				http.Error(w, "account not found", http.StatusNotFound)
				return
			}
			plan := account.Plan
			if strings.TrimSpace(input.Plan) != "" {
				plan = input.Plan
			}
			sites := account.Sites
			if input.Sites != nil {
				sites = input.Sites
			}
			for _, site := range sites {
				site = safeUser(site)
				root, pathErr := siteDocRoot(a.Config, site)
				if site == "" || pathErr != nil {
					http.Error(w, "invalid assigned site", http.StatusUnprocessableEntity)
					return
				}
				if info, statErr := os.Stat(root); statErr != nil || !info.IsDir() {
					http.Error(w, "assigned site document root does not exist", http.StatusUnprocessableEntity)
					return
				}
			}
			intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.updated", username, fmt.Sprintf("plan=%s sites=%s", plan, strings.Join(sites, ",")))
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			updated, err := a.Accounts.Update(username, plan, sites)
			if err != nil {
				intent.Failed(err.Error())
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			intent.Completed("plan or site assignments changed")
			if err := operationCtx.Err(); err != nil {
				if suspendErr := a.suspendAccountForPendingResources(operationCtx, username); suspendErr != nil {
					TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", username, "account update was interrupted and suspension failed: "+suspendErr.Error())
					http.Error(w, "account resource enforcement was interrupted and suspension could not be persisted", http.StatusServiceUnavailable)
					return
				}
				RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", username, "resource enforcement interrupted during account update")
				http.Error(w, "account suspended because resource enforcement was interrupted", http.StatusServiceUnavailable)
				return
			}
			pendingResources, resourceErr := a.reconcileAccountResourcePlan(operationCtx, account, updated)
			if resourceErr != nil {
				if suspendErr := a.suspendAccountForPendingResources(operationCtx, username); suspendErr != nil {
					resourceErr = fmt.Errorf("%w; account suspension failed: %v", resourceErr, suspendErr)
					TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", username, resourceErr.Error())
					http.Error(w, "account resource enforcement failed and suspension could not be persisted", http.StatusServiceUnavailable)
					return
				}
				RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", username, "resource reconciliation failed: "+resourceErr.Error())
				TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", username, resourceErr.Error())
				http.Error(w, "account suspended because resource enforcement could not be persisted", http.StatusServiceUnavailable)
				return
			}
			if len(pendingResources) > 0 {
				if suspendErr := a.suspendAccountForPendingResources(operationCtx, username); suspendErr != nil {
					TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", username, "resource enforcement is pending and account suspension failed: "+suspendErr.Error())
					http.Error(w, "resource enforcement is pending and account suspension could not be persisted", http.StatusServiceUnavailable)
					return
				}
				RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", username, "resource enforcement pending for: "+strings.Join(pendingResources, ","))
				http.Error(w, "account suspended until resource enforcement is applied", http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, http.StatusOK, publicHostingAccount(updated))
			return
		}
		// Unsuspending restores access and is recorded intent-first;
		// suspending is a revocation and is never blocked by the ledger.
		var unsuspend *SecurityAudit
		if !*input.Suspended {
			intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.unsuspended", username, "account lifecycle change")
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			unsuspend = intent
		}
		account, err := a.setAccountSuspended(operationCtx, username, *input.Suspended)
		if err != nil {
			unsuspend.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if account.Suspended {
			RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", username, "account lifecycle changed")
		} else {
			unsuspend.Completed("account lifecycle changed")
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account update cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if account.Suspended {
			if a.Auth.sessions != nil {
				if err := a.Auth.sessions.revokeUser(username); err != nil {
					// Account state is already safely suspended and validSession also
					// checks it, so panel access is denied even if session cleanup
					// cannot be persisted. Surface the reconciliation failure.
					http.Error(w, "account suspended but session revocation could not be persisted", http.StatusServiceUnavailable)
					return
				}
			}
		}
		writeJSON(w, http.StatusOK, publicHostingAccount(account))
		return
	}
	switch r.Method {
	case http.MethodGet:
		accounts, err := a.Accounts.ListWithError()
		if err != nil {
			http.Error(w, "unable to inspect account inventory", http.StatusInternalServerError)
			return
		}
		summaries := a.adminAccountInventory(r.Context(), accounts)
		writeJSON(w, http.StatusOK, map[string]any{"accounts": summaries, "plans": hostingPlans})
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		var input struct {
			Username   string   `json:"username"`
			Password   string   `json:"password"`
			TOTPSecret string   `json:"totp_secret"`
			Plan       string   `json:"plan"`
			Sites      []string `json:"sites"`
			Email      string   `json:"email"`
			Invite     bool     `json:"invite"`
		}
		if err := decodeJSON(w, r, 8192, &input); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if input.Invite {
			username := safeUser(input.Username)
			intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.invited", username, "single-use customer activation link")
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			token, expires, err := a.Accounts.CreateInvitation(username, input.Email, input.Plan, a.Auth.AuditActor(r))
			if err != nil {
				intent.Failed(err.Error())
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			intent.Completed("expires=" + expires.Format(time.RFC3339))
			writeJSON(w, http.StatusCreated, map[string]any{
				"username":   username,
				"email":      input.Email,
				"expires_at": expires,
				"invite_url": "/invite#" + token,
			})
			return
		}
		accountUsername := safeUser(input.Username)
		if accountUsername == "" {
			http.Error(w, "invalid account username", http.StatusUnprocessableEntity)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+accountUsername)
		if lockErr != nil {
			http.Error(w, "account creation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account creation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		for _, site := range input.Sites {
			site = safeUser(site)
			root, pathErr := siteDocRoot(a.Config, site)
			if site == "" || pathErr != nil {
				http.Error(w, "invalid assigned site", http.StatusUnprocessableEntity)
				return
			}
			if info, statErr := os.Stat(root); statErr != nil || !info.IsDir() {
				http.Error(w, "assigned site document root does not exist", http.StatusUnprocessableEntity)
				return
			}
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.created", input.Username, fmt.Sprintf("plan=%s sites=%s", input.Plan, strings.Join(input.Sites, ",")))
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		account, err := a.Accounts.Create(input.Username, input.Password, input.TOTPSecret, input.Plan, input.Sites)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if err := operationCtx.Err(); err != nil {
			suspendErr := a.suspendAccountForPendingResources(operationCtx, account.Username)
			if suspendErr != nil {
				intent.Failed("account creation was interrupted and suspension failed: " + suspendErr.Error())
				http.Error(w, "account resource enforcement was interrupted and suspension could not be persisted", http.StatusServiceUnavailable)
				return
			} else {
				intent.Completed("account created and suspended because resource enforcement was interrupted")
				RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", account.Username, "resource enforcement interrupted during account creation")
			}
			http.Error(w, "account suspended because resource enforcement was interrupted", http.StatusServiceUnavailable)
			return
		}
		pendingResources, resourceErr := a.ensurePlanResourcesContext(operationCtx, account)
		if resourceErr != nil {
			if removeErr := a.Accounts.RemoveLogin(account.Username); removeErr != nil {
				resourceErr = fmt.Errorf("%w; account rollback failed: %v", resourceErr, removeErr)
				if suspendErr := a.suspendAccountForPendingResources(operationCtx, account.Username); suspendErr != nil {
					resourceErr = fmt.Errorf("%w; account suspension failed: %v", resourceErr, suspendErr)
				} else {
					RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", account.Username, "resource setup failed and account rollback failed")
				}
				intent.Failed("account resource setup failed and rollback was incomplete: " + resourceErr.Error())
				http.Error(w, "account resource setup failed and account cleanup was incomplete", http.StatusServiceUnavailable)
				return
			}
			intent.Failed("rolled back: " + resourceErr.Error())
			http.Error(w, "account creation rolled back because plan resource profiles could not be persisted", http.StatusServiceUnavailable)
			return
		}
		intent.Completed(account.Plan)
		if len(pendingResources) > 0 {
			if suspendErr := a.suspendAccountForPendingResources(operationCtx, account.Username); suspendErr != nil {
				TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", account.Username, "resource enforcement is pending and account suspension failed: "+suspendErr.Error())
				http.Error(w, "resource enforcement is pending and account suspension could not be persisted", http.StatusServiceUnavailable)
				return
			}
			RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", account.Username, "resource enforcement pending for: "+strings.Join(pendingResources, ","))
			http.Error(w, "account suspended until resource enforcement is applied", http.StatusServiceUnavailable)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account creation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusCreated, publicHostingAccount(account))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
