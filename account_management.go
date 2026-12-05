package stepanel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// PlanUsageMetrics shows a customer's usage against their plan limits
type PlanUsageMetrics struct {
	Username                   string     `json:"username"`
	Plan                       string     `json:"plan"`
	Suspended                  bool       `json:"suspended"`
	CreatedAt                  time.Time  `json:"created_at"`
	SitesUsed                  int        `json:"sites_used"`
	SiteLimit                  int        `json:"site_limit"`
	SitesPercent               int        `json:"sites_percent"` // 0-100
	DatabasesUsed              int        `json:"databases_used"`
	DatabaseLimit              int        `json:"database_limit"`
	DatabasesPercent           int        `json:"databases_percent"`
	DatabaseInventoryStale     bool       `json:"database_inventory_stale,omitempty"`
	DatabaseInventoryUpdatedAt *time.Time `json:"database_inventory_updated_at,omitempty"`
	WarningThreshold           int        `json:"warning_threshold_percent"`  // 80
	CriticalThreshold          int        `json:"critical_threshold_percent"` // 95
}

type adminAccountInventoryItem struct {
	HostingAccountSummary
	Usage      *PlanUsageMetrics `json:"usage,omitempty"`
	UsageError string            `json:"usage_error,omitempty"`
}

// CustomerAccountView is the narrow account representation exposed to a
// customer. It contains only tenant-owned inventory and plan limits.
type CustomerAccountView struct {
	Username string `json:"username"`
	TenantID string `json:"tenant_id"`
	Role     string `json:"role"`
	PlanUsageMetrics
	Sites                 []string `json:"sites"`
	MFAEnabled            bool     `json:"mfa_enabled"`
	PasswordResetRequired bool     `json:"password_reset_required"`
	MFAEnrollmentRequired bool     `json:"mfa_enrollment_required"`
	CPUPercent            int      `json:"cpu_percent"`
	MemoryMB              int      `json:"memory_mb"`
	DiskMB                int      `json:"disk_mb"`
	Inodes                int      `json:"inodes"`
	TasksMax              int      `json:"tasks_max"`
	RedisMemoryMB         int      `json:"redis_memory_mb"`
}

// SuspensionRequest holds parameters for account suspension
type SuspensionRequest struct {
	Username  string `json:"username"`
	Reason    string `json:"reason"`
	Permanent bool   `json:"permanent"` // false = temporary, auto-lift on usage drop; true = manual only
}

// SuspensionAuditEvent logs suspension activities
type SuspensionAuditEvent struct {
	Timestamp time.Time `json:"timestamp"`
	Action    string    `json:"action"` // suspend, unsuspend, warn
	Username  string    `json:"username"`
	Reason    string    `json:"reason"`
	Triggered string    `json:"triggered_by"`        // admin or automatic
	Threshold string    `json:"threshold,omitempty"` // sites_limit, database_limit
}

func (a *App) setAccountSuspended(ctx context.Context, username string, suspended bool) (HostingAccount, error) {
	if err := ctx.Err(); err != nil {
		return HostingAccount{}, err
	}
	action := "unsuspend"
	if suspended {
		action = "suspend"
	}
	if err := failureInjection(action, "before-persist"); err != nil {
		return HostingAccount{}, err
	}
	processKillInjection(action, "before-persist")
	account, err := a.Accounts.SetSuspended(username, suspended)
	if err != nil {
		return HostingAccount{}, err
	}
	processKillInjection(action, "persisted")
	return account, nil
}

// suspendAccountForPendingResources keeps an account fail-closed if resource
// enforcement is interrupted by the request deadline or mutation-lease
// cancellation. The caller holds the account mutation lock until it returns;
// detach only this bounded account-store write from the canceled operation.
func (a *App) suspendAccountForPendingResources(ctx context.Context, username string) error {
	if ctx.Err() == nil {
		if _, err := a.setAccountSuspended(ctx, username, true); err == nil || ctx.Err() == nil {
			return err
		}
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := a.setAccountSuspended(cleanupCtx, username, true)
	return err
}

func (a *App) autoSuspendAccount(ctx context.Context, username string) error {
	operationCtx, release, err := a.acquireSiteMutationLockContext(ctx, "account:"+username)
	if err != nil {
		return err
	}
	defer release()
	_, err = a.setAccountSuspended(operationCtx, username, true)
	return err
}

// accountPlanStatus returns the current usage and limits for a customer account
func (a *App) accountPlanStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Only administrators can check account plans
	if !a.Auth.IsAdministrator(r) {
		http.Error(w, "unauthorized", http.StatusForbidden)
		return
	}

	username := strings.TrimSpace(r.URL.Query().Get("account"))
	if username == "" {
		http.Error(w, "missing account parameter", http.StatusBadRequest)
		return
	}

	username = safeUser(username)
	if username == "" {
		http.Error(w, "invalid account name", http.StatusUnprocessableEntity)
		return
	}

	account, ok := a.Accounts.Get(username)
	if !ok {
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}
	if tenant, tenantOK := a.Accounts.Get(accountTenantID(account)); tenantOK {
		account = tenant
	}

	metrics, err := a.planUsageMetrics(r.Context(), account)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, metrics)
}

func (a *App) planUsageMetrics(ctx context.Context, account HostingAccount) (PlanUsageMetrics, error) {
	if _, exists := hostingPlans[account.Plan]; !exists {
		return PlanUsageMetrics{}, errors.New("plan not found")
	}
	databasesUsed := 0
	var snapshot databaseInventorySnapshot
	if len(account.Sites) > 0 {
		var err error
		snapshot, err = a.cachedManagedDatabaseInventorySnapshotContext(ctx)
		if err != nil {
			return PlanUsageMetrics{}, fmt.Errorf("database inventory unavailable: %w", err)
		}
		sites := make(map[string]struct{}, len(account.Sites))
		for _, site := range account.Sites {
			sites[site] = struct{}{}
		}
		for _, database := range snapshot.Items {
			if _, ok := sites[database.Site]; ok {
				databasesUsed++
			}
		}
	}
	metrics, err := planUsageMetricsForDatabaseCount(account, databasesUsed)
	if err != nil {
		return PlanUsageMetrics{}, err
	}
	if snapshot.Stale {
		metrics.DatabaseInventoryStale = true
		if !snapshot.Collected.IsZero() {
			updatedAt := snapshot.Collected.UTC()
			metrics.DatabaseInventoryUpdatedAt = &updatedAt
		}
	}
	return metrics, nil
}

func planUsageMetricsForDatabaseCount(account HostingAccount, databasesUsed int) (PlanUsageMetrics, error) {
	plan, exists := hostingPlans[account.Plan]
	if !exists {
		return PlanUsageMetrics{}, errors.New("plan not found")
	}
	percent := func(used, limit int) int {
		if limit <= 0 {
			return 0
		}
		return (used * 100) / limit
	}
	return PlanUsageMetrics{
		Username: account.Username, Plan: account.Plan, Suspended: account.Suspended,
		CreatedAt: account.CreatedAt, SitesUsed: len(account.Sites), SiteLimit: plan.SiteLimit,
		SitesPercent: percent(len(account.Sites), plan.SiteLimit), DatabasesUsed: databasesUsed,
		DatabaseLimit: plan.DatabaseLimit, DatabasesPercent: percent(databasesUsed, plan.DatabaseLimit),
		WarningThreshold: 80, CriticalThreshold: 95,
	}, nil
}

func (a *App) adminAccountInventory(ctx context.Context, accounts []HostingAccount) []adminAccountInventoryItem {
	owners := make(map[string]HostingAccount, len(accounts))
	ownersByAccount := make(map[string]string, len(accounts))
	needsDatabaseInventory := false
	for _, account := range accounts {
		ownerName := accountTenantID(account)
		owner, ok := a.Accounts.Get(ownerName)
		if !ok {
			ownerName, owner = account.Username, account
		}
		owners[ownerName] = owner
		ownersByAccount[account.Username] = ownerName
		needsDatabaseInventory = needsDatabaseInventory || len(owner.Sites) > 0
	}
	databaseCounts := make(map[string]int)
	var inventoryErr error
	if needsDatabaseInventory {
		var inventory []DatabaseResource
		inventory, inventoryErr = managedDatabaseInventoryContext(ctx, a.Config)
		if inventoryErr == nil {
			for _, database := range inventory {
				databaseCounts[database.Site]++
			}
		}
	}
	usageByOwner := make(map[string]*PlanUsageMetrics, len(owners))
	errorsByOwner := make(map[string]string, len(owners))
	for ownerName, owner := range owners {
		if inventoryErr != nil && len(owner.Sites) > 0 {
			errorsByOwner[ownerName] = "database inventory unavailable: " + inventoryErr.Error()
			continue
		}
		count := 0
		for _, site := range owner.Sites {
			count += databaseCounts[site]
		}
		metrics, err := planUsageMetricsForDatabaseCount(owner, count)
		if err != nil {
			errorsByOwner[ownerName] = err.Error()
			continue
		}
		usageByOwner[ownerName] = &metrics
	}
	result := make([]adminAccountInventoryItem, 0, len(accounts))
	for _, account := range accounts {
		ownerName := ownersByAccount[account.Username]
		result = append(result, adminAccountInventoryItem{
			HostingAccountSummary: publicHostingAccount(account),
			Usage:                 usageByOwner[ownerName],
			UsageError:            errorsByOwner[ownerName],
		})
	}
	return result
}

// accountMe exposes only the authenticated customer's own tenant boundary.
// Administrator and bearer-token requests are rejected so this cannot become
// an account-enumeration primitive.
func (a *App) accountMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	account, ok := a.Accounts.Get(username)
	if !ok {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	tenant, tenantOK := a.Accounts.Get(accountTenantID(account))
	if !tenantOK {
		http.Error(w, "customer tenant is unavailable", http.StatusServiceUnavailable)
		return
	}
	metrics, err := a.planUsageMetrics(r.Context(), tenant)
	if err != nil {
		http.Error(w, "account plan is unavailable", http.StatusServiceUnavailable)
		return
	}
	plan := hostingPlans[tenant.Plan]
	writeJSON(w, http.StatusOK, CustomerAccountView{
		Username: username, TenantID: accountTenantID(account), Role: accountRole(account),
		PlanUsageMetrics:      metrics,
		Sites:                 append([]string(nil), tenant.Sites...),
		MFAEnabled:            account.TOTPSecret != "",
		PasswordResetRequired: account.PasswordResetRequired,
		MFAEnrollmentRequired: account.MFAEnrollmentRequired,
		CPUPercent:            plan.CPUPercent, MemoryMB: plan.MemoryMB, DiskMB: plan.DiskMB,
		Inodes: plan.Inodes, TasksMax: plan.TasksMax, RedisMemoryMB: plan.RedisMemoryMB,
	})
}

type tenantMemberRequest struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	TOTPSecret string `json:"totp_secret"`
	Role       string `json:"role"`
}

func (a *App) authenticatedTenantOwner(r *http.Request) (HostingAccount, bool) {
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		return HostingAccount{}, false
	}
	account, ok := a.Accounts.Get(username)
	return account, ok && accountRole(account) == "owner" && accountTenantID(account) == username && !account.Suspended
}

func (a *App) accountMembers(w http.ResponseWriter, r *http.Request) {
	owner, ok := a.authenticatedTenantOwner(r)
	if !ok {
		http.Error(w, "tenant owner access required", http.StatusForbidden)
		return
	}
	memberName := strings.TrimPrefix(r.URL.Path, "/api/account/members/")
	memberName = safeUser(strings.Trim(memberName, "/"))
	if r.URL.Path != "/api/account/members" && memberName == "" {
		http.Error(w, "member username is required", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		members, err := a.Accounts.ListMembers(owner.Username)
		if err != nil {
			http.Error(w, "unable to read tenant members", http.StatusInternalServerError)
			return
		}
		result := make([]HostingAccountSummary, 0, len(members))
		for _, member := range members {
			result = append(result, publicHostingAccount(member))
		}
		writeJSON(w, http.StatusOK, map[string]any{"members": result})
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid csrf token", http.StatusForbidden)
			return
		}
		var req tenantMemberRequest
		if err := decodeJSON(w, r, 4096, &req); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		req.Username = safeUser(req.Username)
		req.Role = strings.ToLower(strings.TrimSpace(req.Role))
		if req.Username == "" || req.Role == "" || len(req.Password) < 20 {
			http.Error(w, "username, role, and a password of 20 to 72 bytes are required", http.StatusUnprocessableEntity)
			return
		}
		if _, err := decodeTOTPSecret(req.TOTPSecret); err != nil {
			http.Error(w, "invalid MFA secret", http.StatusUnprocessableEntity)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, owner.Username, "tenant.member.created", req.Username, req.Role)
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		member, err := a.Accounts.CreateMember(owner.Username, req.Username, req.Password, req.TOTPSecret, req.Role)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		intent.Completed(member.Role)
		writeJSON(w, http.StatusCreated, publicHostingAccount(member))
	case http.MethodPatch, http.MethodDelete:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid csrf token", http.StatusForbidden)
			return
		}
		member, exists := a.Accounts.Get(memberName)
		if !exists || accountRole(member) == "owner" || accountTenantID(member) != owner.Username {
			http.Error(w, "tenant member not found", http.StatusNotFound)
			return
		}
		if r.Method == http.MethodDelete {
			intent, err := BeginSecurityAudit(a.Config.AuditLog, owner.Username, "tenant.member.removed", memberName, "member identity removal")
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			if a.APITokens != nil {
				if err := a.APITokens.revokeAll(memberName); err != nil {
					intent.Failed("API token revocation: " + err.Error())
					http.Error(w, "member API token revocation could not be persisted", http.StatusServiceUnavailable)
					return
				}
			}
			if err := a.Accounts.RemoveLogin(memberName); err != nil {
				intent.Failed("API tokens revoked; login removal: " + err.Error())
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			if a.Auth.sessions != nil {
				if err := a.Auth.sessions.revokeUser(memberName); err != nil {
					intent.Completed("member identity removed; session revocation failed: " + err.Error())
					http.Error(w, "member removed but session revocation could not be persisted", http.StatusServiceUnavailable)
					return
				}
			}
			intent.Completed("member identity removed")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input struct {
			Suspended *bool  `json:"suspended"`
			Role      string `json:"role"`
		}
		if err := decodeJSON(w, r, 2048, &input); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if input.Suspended == nil && strings.TrimSpace(input.Role) == "" {
			http.Error(w, "suspended or role is required", http.StatusBadRequest)
			return
		}
		// A role change or unsuspension can grant access and is recorded
		// intent-first; a suspension alone is a revocation.
		requested := fmt.Sprintf("role=%q suspended=%v", strings.TrimSpace(input.Role), input.Suspended != nil && *input.Suspended)
		var intent *SecurityAudit
		if strings.TrimSpace(input.Role) != "" || (input.Suspended != nil && !*input.Suspended) {
			var err error
			if intent, err = BeginSecurityAudit(a.Config.AuditLog, owner.Username, "tenant.member.updated", memberName, requested); err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
		}
		var role *string
		if strings.TrimSpace(input.Role) != "" {
			role = &input.Role
		}
		// Suspension and role change are one mutation: a rejected role must
		// not leave the suspension half-applied.
		updated, err := a.Accounts.UpdateMember(memberName, role, input.Suspended)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		result := fmt.Sprintf("role=%s suspended=%t", accountRole(updated), updated.Suspended)
		if intent != nil {
			intent.Completed(result)
		} else {
			RevocationAudit(a.Config.AuditLog, owner.Username, "tenant.member.updated", memberName, result)
		}
		writeJSON(w, http.StatusOK, publicHostingAccount(updated))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// accountSuspend implements account suspension with audit logging
func (a *App) accountSuspend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !a.Auth.IsAdministrator(r) {
		http.Error(w, "unauthorized", http.StatusForbidden)
		return
	}

	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	var req SuspensionRequest
	if err := decodeJSON(w, r, 2048, &req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	req.Username = safeUser(req.Username)
	if req.Username == "" {
		http.Error(w, "invalid account name", http.StatusUnprocessableEntity)
		return
	}

	req.Reason = strings.TrimSpace(req.Reason)
	if req.Reason == "" {
		http.Error(w, "suspension reason required", http.StatusBadRequest)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+req.Username)
	if lockErr != nil {
		http.Error(w, "account mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()

	account, ok := a.Accounts.Get(req.Username)
	if !ok {
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}

	if account.Suspended {
		http.Error(w, "account already suspended", http.StatusConflict)
		return
	}

	// Perform suspension
	_, err := a.setAccountSuspended(operationCtx, req.Username, true)
	if err != nil {
		http.Error(w, "could not suspend account: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account suspension cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}

	// Audit the suspension
	auditAction := "account.suspended"
	if !req.Permanent {
		auditAction = "account.suspension.temporary"
	}

	// Suspension is a revocation: it is never blocked by the audit ledger.
	RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), auditAction, req.Username, req.Reason)

	// Return confirmation
	result := map[string]any{
		"username":  req.Username,
		"suspended": true,
		"reason":    req.Reason,
		"timestamp": time.Now().UTC(),
	}
	writeJSON(w, http.StatusOK, result)
}

// accountUnsuspend lifts account suspension
func (a *App) accountUnsuspend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !a.Auth.IsAdministrator(r) {
		http.Error(w, "unauthorized", http.StatusForbidden)
		return
	}

	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	var req struct {
		Username string `json:"username"`
		Reason   string `json:"reason,omitempty"`
	}

	if err := decodeJSON(w, r, 2048, &req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	req.Username = safeUser(req.Username)
	if req.Username == "" {
		http.Error(w, "invalid account name", http.StatusUnprocessableEntity)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+req.Username)
	if lockErr != nil {
		http.Error(w, "account mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()

	account, ok := a.Accounts.Get(req.Username)
	if !ok {
		http.Error(w, "account not found", http.StatusNotFound)
		return
	}

	if !account.Suspended {
		http.Error(w, "account is not suspended", http.StatusConflict)
		return
	}

	// Unsuspension restores access and is recorded before it happens.
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "account.unsuspended", req.Username, req.Reason)
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	_, err = a.setAccountSuspended(operationCtx, req.Username, false)
	if err != nil {
		intent.Failed(err.Error())
		http.Error(w, "could not unsuspend account: "+err.Error(), http.StatusInternalServerError)
		return
	}
	intent.Completed(req.Reason)
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account unsuspension cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}

	result := map[string]any{
		"username":  req.Username,
		"suspended": false,
		"timestamp": time.Now().UTC(),
	}
	writeJSON(w, http.StatusOK, result)
}

// checkPlanLimits automatically checks all accounts for limit violations
// and logs warnings for operators to take action
// checkPlanLimits audits plan usage warnings and suspends accounts whose
// usage exceeds their plan. It is not scheduled in this release. Admission
// and account validation keep usage within the plan, so usage can exceed it
// only when a release lowers a plan's limits. An account exactly at its
// limit is not suspended.
func (a *App) checkPlanLimits() error {
	if a.Accounts == nil {
		return errors.New("accounts store not initialized")
	}

	accounts, err := a.Accounts.ListWithError()
	if err != nil {
		return fmt.Errorf("read account inventory: %w", err)
	}
	warningThreshold := 80
	criticalThreshold := 95

	needsDatabaseInventory := false
	for _, account := range accounts {
		if _, exists := hostingPlans[account.Plan]; exists && len(account.Sites) > 0 {
			needsDatabaseInventory = true
			break
		}
	}
	databaseCounts := make(map[string]int)
	if needsDatabaseInventory {
		inventory, err := managedDatabaseInventoryContext(context.Background(), a.Config)
		if err != nil {
			return fmt.Errorf("database inventory unavailable: %w", err)
		}
		for _, database := range inventory {
			databaseCounts[database.Site]++
		}
	}

	for _, account := range accounts {
		plan, exists := hostingPlans[account.Plan]
		if !exists {
			continue
		}

		sitesUsed := len(account.Sites)
		sitesPercent := 0
		if plan.SiteLimit > 0 {
			sitesPercent = (sitesUsed * 100) / plan.SiteLimit
		}

		// Check site limit violations
		if sitesPercent >= criticalThreshold && !account.Suspended {
			// Auto-suspend if critical
			if plan.SiteLimit > 0 && sitesUsed > plan.SiteLimit {
				if err := a.autoSuspendAccount(context.Background(), account.Username); err != nil {
					return fmt.Errorf("auto-suspend account %s for site limit: %w", account.Username, err)
				}
				RevocationAudit(a.Config.AuditLog, "system", "account.suspended.auto", account.Username,
					fmt.Sprintf("site limit exceeded: %d/%d", sitesUsed, plan.SiteLimit))
			}
		} else if sitesPercent >= warningThreshold {
			// Log warning for operator
			TelemetryAudit(a.Config.AuditLog, "system", "account.usage.warning", account.Username,
				fmt.Sprintf("site usage at %d%% of limit (%d/%d)", sitesPercent, sitesUsed, plan.SiteLimit))
		}

		// Check database limit violations
		databasesUsed := 0
		for _, site := range account.Sites {
			databasesUsed += databaseCounts[site]
		}

		databasesPercent := 0
		if plan.DatabaseLimit > 0 {
			databasesPercent = (databasesUsed * 100) / plan.DatabaseLimit
		}

		if databasesPercent >= criticalThreshold && !account.Suspended {
			if plan.DatabaseLimit > 0 && databasesUsed > plan.DatabaseLimit {
				if err := a.autoSuspendAccount(context.Background(), account.Username); err != nil {
					return fmt.Errorf("auto-suspend account %s for database limit: %w", account.Username, err)
				}
				RevocationAudit(a.Config.AuditLog, "system", "account.suspended.auto", account.Username,
					fmt.Sprintf("database limit exceeded: %d/%d", databasesUsed, plan.DatabaseLimit))
			}
		} else if databasesPercent >= warningThreshold {
			TelemetryAudit(a.Config.AuditLog, "system", "account.usage.warning", account.Username,
				fmt.Sprintf("database usage at %d%% of limit (%d/%d)", databasesPercent, databasesUsed, plan.DatabaseLimit))
		}
	}

	return nil
}
