package stepanel

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/apitokens"
)

// The token store lives in internal/apitokens; these names keep root callers
// unchanged.
type (
	apiTokenStore    = apitokens.Store
	apiTokenInfo     = apitokens.Info
	apiTokenIdentity = apitokens.Identity
)

const apiTokenIdempotencyRetention = apitokens.IdempotencyRetention

var (
	errAPITokenInactive     = apitokens.ErrInactive
	errIdempotencyConflict  = apitokens.ErrIdempotencyConflict
	errIdempotencyInFlight  = apitokens.ErrIdempotencyInFlight
	pruneExpiredIdempotency = apitokens.PruneExpiredIdempotency
	adminAPIScopes          = apitokens.AdminScopes
	customerAPIScopes       = apitokens.CustomerScopes
)

func (a Auth) adminAPITokens(w http.ResponseWriter, r *http.Request) {
	if !a.IsAdministrator(r) || a.IsAPITokenRequest(r) || a.apiTokens == nil {
		http.Error(w, "administrator browser session required", http.StatusForbidden)
		return
	}
	username := a.UsernameForRequest(r)
	switch r.Method {
	case http.MethodGet:
		items, err := a.apiTokens.List(username)
		if err != nil {
			http.Error(w, "API token state is unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tokens": items})
	case http.MethodPost:
		if !a.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		var request struct {
			Name      string   `json:"name"`
			ExpiresAt *int64   `json:"expires_at"`
			Scopes    []string `json:"scopes"`
		}
		if err := decodeJSON(w, r, 16<<10, &request); err != nil {
			http.Error(w, "invalid token request", http.StatusBadRequest)
			return
		}
		if len(request.Scopes) == 0 {
			http.Error(w, "at least one administrator scope is required", http.StatusUnprocessableEntity)
			return
		}
		intent, err := BeginSecurityAudit(a.AuditLog, username, "auth.admin_api_token.created", username, "scopes="+strings.Join(request.Scopes, ","))
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		var item apiTokenInfo
		var secret string
		if operationKey != "" {
			item, secret, err = a.apiTokens.CreateScopedIdempotent(username, request.Name, request.ExpiresAt, request.Scopes, adminAPIScopes, "auth.admin_api_token.create", operationKey)
		} else {
			item, secret, err = a.apiTokens.CreateScoped(username, request.Name, request.ExpiresAt, request.Scopes, adminAPIScopes)
		}
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) || errors.Is(err, errIdempotencyInFlight) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		intent.Completed("token=" + item.ID + " scopes=" + strings.Join(item.Scopes, ","))
		if operationKey == "" && r.Context().Err() != nil {
			http.Error(w, "administrator token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"token": secret, "metadata": item})
	case http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/api/admin/tokens/")
		if id == "" || strings.Contains(id, "/") || !a.CSRF(r) {
			http.Error(w, "invalid token request", http.StatusBadRequest)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if operationKey != "" {
			err = a.apiTokens.RevokeIdempotent(username, id, "auth.admin_api_token.revoke", operationKey)
		} else {
			err = a.apiTokens.Revoke(username, id)
		}
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) || errors.Is(err, errIdempotencyInFlight) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		RevocationAudit(a.AuditLog, username, "auth.admin_api_token.revoked", id, "administrator token revoked")
		if operationKey == "" && r.Context().Err() != nil {
			http.Error(w, "administrator token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// adminAPITokens serializes administrator token mutations with other account
// control-plane changes. The legacy Auth receiver remains focused on token
// storage and validation; the App wrapper owns the durable mutation fence.
func (a *App) adminAPITokens(w http.ResponseWriter, r *http.Request) {
	username := a.Auth.UsernameForRequest(r)
	operationCtx, release, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "administrator token mutation is busy", http.StatusConflict)
		return
	}
	defer release()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "administrator token mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	a.Auth.adminAPITokens(w, r.WithContext(operationCtx))
}

func (a *App) apiTokens(w http.ResponseWriter, r *http.Request) {
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.APITokens == nil {
		http.Error(w, "customer API tokens are unavailable", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		if _, bearer := r.Context().Value(apiTokenUsernameKey{}).(string); bearer {
			http.Error(w, "token management requires the customer session", http.StatusForbidden)
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		items, err := a.APITokens.List(username)
		if err != nil {
			http.Error(w, "API token state is unavailable", 503)
			return
		}
		legacyDeadline := a.Auth.legacyTokenDeadline().Unix()
		for i := range items {
			if items[i].LegacyUnscoped && items[i].RevokedAt == nil {
				items[i].LegacyExpiresAt = &legacyDeadline
			}
		}
		// Compute legacy token warnings for security center
		hasLegacyTokens := false
		legacyCount := 0
		for _, token := range items {
			if token.LegacyUnscoped && token.RevokedAt == nil {
				hasLegacyTokens = true
				legacyCount++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"tokens":            items,
			"has_legacy_tokens": hasLegacyTokens,
			"legacy_count":      legacyCount,
		})
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		var request struct {
			Name      string   `json:"name"`
			ExpiresAt *int64   `json:"expires_at"`
			Scopes    []string `json:"scopes"`
		}
		if err := decodeJSON(w, r, 16<<10, &request); err != nil {
			http.Error(w, "invalid token request", 400)
			return
		}
		if len(request.Scopes) == 0 {
			http.Error(w, "at least one scope is required; a token with no scopes can perform no actions", http.StatusUnprocessableEntity)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if a.Accounts != nil {
			account, exists := a.Accounts.Get(username)
			if !exists || a.Accounts.TenantSuspended(username) {
				http.Error(w, "customer tenant is unavailable", http.StatusForbidden)
				return
			}
			for _, scope := range request.Scopes {
				if !roleAllowsCustomerScope(accountRole(account), scope) {
					http.Error(w, "API token scope exceeds the member role", http.StatusForbidden)
					return
				}
			}
		}
		operationCtx, release, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "API token mutation is busy", http.StatusConflict)
			return
		}
		defer release()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "API token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, username, "auth.api_token.created", username, "scopes="+strings.Join(request.Scopes, ","))
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		var item apiTokenInfo
		var secret string
		if operationKey != "" {
			item, secret, err = a.APITokens.CreateScopedIdempotent(username, request.Name, request.ExpiresAt, request.Scopes, customerAPIScopes, "auth.api_token.create", operationKey)
		} else {
			item, secret, err = a.APITokens.CreateScoped(username, request.Name, request.ExpiresAt, request.Scopes, customerAPIScopes)
		}
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) || errors.Is(err, errIdempotencyInFlight) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			intent.Failed(err.Error())
			http.Error(w, err.Error(), 422)
			return
		}
		intent.Completed("token=" + item.ID + " scopes=" + strings.Join(item.Scopes, ","))
		if operationKey == "" && operationCtx.Err() != nil {
			http.Error(w, "API token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"token": secret, "metadata": item})
	case http.MethodDelete:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/account/tokens/")
		if id == "" || strings.Contains(id, "/") {
			http.Error(w, "token ID is required", 400)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		operationCtx, release, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "API token mutation is busy", http.StatusConflict)
			return
		}
		defer release()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "API token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if operationKey != "" {
			err = a.APITokens.RevokeIdempotent(username, id, "auth.api_token.revoke", operationKey)
		} else {
			err = a.APITokens.Revoke(username, id)
		}
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) || errors.Is(err, errIdempotencyInFlight) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), 404)
			return
		}
		RevocationAudit(a.Config.AuditLog, username, "auth.api_token.revoked", id, "customer token revoked")
		if operationKey == "" && operationCtx.Err() != nil {
			http.Error(w, "API token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// customerSecurityCenter returns token security warnings for the customer dashboard
func (a *App) customerSecurityCenter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.APITokens == nil {
		http.Error(w, "security center is unavailable", http.StatusForbidden)
		return
	}

	items, err := a.APITokens.List(username)
	if err != nil {
		http.Error(w, "API token state is unavailable", 503)
		return
	}

	// Identify legacy unscoped tokens requiring migration
	type LegacyTokenWarning struct {
		TokenID     string `json:"token_id"`
		TokenName   string `json:"token_name"`
		TokenPrefix string `json:"token_prefix"`
		CreatedAt   int64  `json:"created_at"`
		AccessLevel string `json:"access_level"`
		RiskLevel   string `json:"risk_level"`
		Action      string `json:"action"`
	}

	var legacyTokens []LegacyTokenWarning
	// Calculate days until deadline dynamically (not a hardcoded constant that becomes wrong every day)
	deadline := a.Auth.legacyTokenDeadline()
	daysUntilDeadline := int64(time.Until(deadline).Hours() / 24)
	if daysUntilDeadline < 0 {
		daysUntilDeadline = 0 // Deadline has passed
	}

	for _, token := range items {
		if token.LegacyUnscoped && token.RevokedAt == nil {
			legacyTokens = append(legacyTokens, LegacyTokenWarning{
				TokenID:     token.ID,
				TokenName:   token.Name,
				TokenPrefix: token.Prefix,
				CreatedAt:   token.CreatedAt,
				AccessLevel: "Full account access (all scopes)",
				RiskLevel:   "High",
				Action:      "Regenerate with specific scopes required by " + deadline.Format("2006-01-02"),
			})
		}
	}

	// Phase 2 status: notify user about migration timeline
	migrationStatus := "warning"
	if len(legacyTokens) == 0 {
		migrationStatus = "compliant"
	} else if daysUntilDeadline < 7 {
		migrationStatus = "urgent"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"has_legacy_tokens":   len(legacyTokens) > 0,
		"legacy_count":        len(legacyTokens),
		"legacy_tokens":       legacyTokens,
		"migration_deadline":  deadline.Format(time.RFC3339),
		"days_until_deadline": daysUntilDeadline,
		"migration_status":    migrationStatus,
		"phase":               2,
		"notification_status": "audit_required_external_delivery",
		"warning_message":     "Legacy API tokens with unlimited access were created before scope-based access control was introduced. Regenerate them with specific scopes to limit what they can do.",
		"notification_sent":   false, // Phase 2: email notifications not yet implemented
	})
}
