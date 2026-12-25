package stepanel

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	sessionstate "github.com/cyberducttape/StePanel/internal/session"
	siteauthority "github.com/cyberducttape/StePanel/internal/sites"
)

// Long-running site operations are durable "site.operation" jobs. The HTTP
// request is authenticated, CSRF-checked, and admitted with a site identity.
// The worker decodes the queued body into the route's typed command and
// calls the operation's service directly; it never synthesizes an HTTP
// request. The service repeats ownership, role, scope and (for webhooks)
// signed-site checks against current state. No HTTP connection is held for
// the duration of the work, and a dropped browser does not cancel it.
const siteOperationKind = "site.operation"

// Site operations have bounded, operation-specific budgets. The restore
// classes include time for compensation after their longest helper/transfer
// deadline, so the worker's parent context cannot cut those operations short.
const (
	siteOperationDefaultDeadline = 60 * time.Minute
	siteOperationCleanupReserve  = 15 * time.Minute
	siteOperationStagingDeadline = helperBackupRestoreTimeout + 30*time.Minute + siteOperationCleanupReserve
	siteOperationRestoreDeadline = 2*helperBackupRestoreTimeout + siteOperationCleanupReserve
)

type siteOperationTimeoutClass uint8

const (
	siteOperationTimeoutDefault siteOperationTimeoutClass = iota
	siteOperationTimeoutStaging
	siteOperationTimeoutRestore
	siteOperationTimeoutOffsiteRestore
)

func siteOperationDeadline(class siteOperationTimeoutClass) (time.Duration, error) {
	switch class {
	case siteOperationTimeoutDefault:
		return siteOperationDefaultDeadline, nil
	case siteOperationTimeoutStaging:
		return siteOperationStagingDeadline, nil
	case siteOperationTimeoutRestore:
		return siteOperationRestoreDeadline, nil
	case siteOperationTimeoutOffsiteRestore:
		transferDeadline, err := offsiteTransferTimeout()
		if err != nil {
			return 0, err
		}
		return transferDeadline + siteOperationRestoreDeadline, nil
	default:
		return 0, fmt.Errorf("unknown site-operation timeout class %d", class)
	}
}

// siteOperationBodyLimit covers the largest operation request (a release
// pipeline definition, 48 KiB).
const siteOperationBodyLimit = 64 << 10

// siteOperationInterrupted is recorded when a worker stopped mid-operation.
// The operation is not replayed automatically: the worker first repairs the
// site (recoverInterruptedSiteOperation), and repeating a deployment the
// requester may have since superseded is not theirs to have decided for them.
const siteOperationInterrupted = "the operation was interrupted by a restart and was not repeated; check the site and run it again"

type siteOperationRoute struct {
	handler  func(*App) http.HandlerFunc
	validate func([]byte) error
	execute  func(*App, context.Context, siteOperationCommand, siteOperationPrincipal) ([]byte, error)
	timeout  siteOperationTimeoutClass
	// site names the site the operation mutates. It owns the job, so
	// operations on one site run one at a time.
	site func(path string, body []byte) string
	// scope is the customer scope the operation requires. It is checked
	// before queueing so an unauthorized requester gets 403 rather than a job
	// that can only fail; the service checks it again when the job runs.
	scope string
}

// siteOperationCommand is the durable transport envelope. Operation-specific
// validators and executors decode Body into typed commands before admission
// and execution, respectively.
type siteOperationCommand struct {
	Operation string
	Path      string
	Query     string
	Site      string
	Body      []byte
}

// siteOperationPrincipal is the durable authorization context for a command.
// It carries identity and current token policy, never an HTTP request object.
type siteOperationPrincipal struct {
	Actor       string
	Token       bool
	Scopes      []string
	TenantID    string
	TenantBound bool
	// Webhook is the signed-site authorization of a webhook delivery,
	// rebuilt from the current webhook configuration when the job starts.
	Webhook *authenticatedWebhook
}

var siteOperationRoutes = map[string]siteOperationRoute{
	"release.pipeline":          {handler: func(a *App) http.HandlerFunc { return a.releasePipeline }, validate: validateReleasePipelinePayload, execute: executeReleasePipelineCommand, site: siteFromBody, scope: "site:deploy"},
	"runner.build":              {handler: func(a *App) http.HandlerFunc { return a.runnerBuild }, validate: validateRunnerBuildPayload, execute: executeRunnerBuildCommand, site: siteFromBody, scope: "site:deploy"},
	"git.deploy":                {handler: func(a *App) http.HandlerFunc { return a.gitDeploy }, validate: validateGitDeployPayload, execute: executeGitDeployCommand, site: siteFromBody, scope: "deploy:write"},
	"composer.install":          {handler: func(a *App) http.HandlerFunc { return a.composer }, validate: validateComposerInstallPayload, execute: executeComposerInstallCommand, site: siteFromPath("/api/composer/"), scope: "site:deploy"},
	"node.tooling":              {handler: func(a *App) http.HandlerFunc { return a.nodeTooling }, validate: validateNodeToolingPayload, execute: executeNodeToolingCommand, site: siteFromBody, scope: "site:deploy"},
	"python.deploy":             {handler: func(a *App) http.HandlerFunc { return a.pythonDeploy }, validate: validatePythonAppPayload, execute: executePythonDeploymentCommand, site: siteFromBody, scope: "deploy:write"},
	"staging.create":            {handler: func(a *App) http.HandlerFunc { return a.stagingCreate }, validate: validateStagingCreatePayload, execute: executeStagingCreateCommand, site: siteFromBody, scope: "site:deploy", timeout: siteOperationTimeoutStaging},
	"staging.promote":           {handler: func(a *App) http.HandlerFunc { return a.stagingPromote }, validate: validateStagingPromotionPayload, execute: executeStagingPromotionCommand, site: siteFromBody, scope: "site:deploy"},
	"backup.restore-to-staging": {handler: func(a *App) http.HandlerFunc { return a.backupRestoreToStaging }, validate: validateRestoreToStagingPayload, execute: executeRestoreToStagingCommand, site: siteFromBody, scope: "backup:restore", timeout: siteOperationTimeoutRestore},
	"backup.offsite-to-staging": {handler: func(a *App) http.HandlerFunc { return a.backupRestoreOffsiteToStaging }, validate: validateRestoreToStagingPayload, execute: executeOffsiteRestoreToStagingCommand, site: siteFromBody, scope: "backup:restore", timeout: siteOperationTimeoutOffsiteRestore},
}

func siteFromBody(_ string, body []byte) string {
	var input struct {
		Site string `json:"site"`
	}
	if json.Unmarshal(body, &input) != nil {
		return ""
	}
	return safeUser(input.Site)
}

func siteFromPath(prefix string) func(string, []byte) string {
	return func(path string, _ []byte) string {
		site, _, _ := strings.Cut(strings.TrimPrefix(path, prefix), "/")
		return safeUser(site)
	}
}

type siteOperationPayload struct {
	Operation   string   `json:"operation"`
	Path        string   `json:"path"`
	Query       string   `json:"query,omitempty"`
	Body        []byte   `json:"body,omitempty"`
	Site        string   `json:"site"`
	Actor       string   `json:"actor,omitempty"`
	TenantID    string   `json:"tenant_id,omitempty"`
	TenantBound bool     `json:"tenant_bound,omitempty"`
	Token       bool     `json:"token,omitempty"`
	TokenID     string   `json:"token_id,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
	Webhook     bool     `json:"webhook,omitempty"`
	// WebhookGeneration is the webhook secret generation that authenticated
	// a queued delivery (never the secret itself).
	WebhookGeneration int64 `json:"webhook_generation,omitempty"`
	// RequiresJob names the site.create job that queued this operation; the
	// operation runs only if that job completed (site_creation_deployment.go).
	RequiresJob string `json:"requires_job,omitempty"`
	// RequiresSiteRoot is the identity of the site root that job created.
	RequiresSiteRoot string `json:"requires_site_root,omitempty"`
	queuedSession
}

// queuedSession binds work accepted from a browser session to that session
// and to the account's session revocation generation at the time.
type queuedSession struct {
	SessionGeneration int64  `json:"session_generation,omitempty"`
	SessionHash       string `json:"session_hash,omitempty"`
}

// bindQueuedSession records the queuing browser session for later
// revalidation. API-token and webhook work is bound to its own credential.
func (a *App) bindQueuedSession(r *http.Request, actor string) (queuedSession, error) {
	if a.Auth.sessions == nil || actor == "" || a.Auth.IsAPITokenRequest(r) {
		return queuedSession{}, nil
	}
	generation, err := a.Auth.sessions.generation(actor)
	if err != nil {
		return queuedSession{}, fmt.Errorf("read session generation: %w", err)
	}
	return queuedSession{SessionGeneration: generation, SessionHash: sessionstate.HashSessionID(a.Auth.sessionID(r))}, nil
}

// revalidateQueuedSession enforces the queued-work contract for browser
// sessions, the counterpart of revalidateQueuedToken:
//
//   - Logging out ends one session and does not cancel work the user already
//     queued, like closing a browser tab.
//   - An account-wide revocation (password change or reset, suspension, MFA
//     or role change, deletion, "log out other devices") cancels work queued
//     before it, except work queued by a session that survived it (the
//     session that logged out the other devices).
//   - The account must still exist and must not be suspended.
//
// An operation already running completes. The handler still re-checks the
// requester's current role and site ownership.
func (a *App) revalidateQueuedSession(actor string, binding queuedSession) error {
	if a.Auth.sessions == nil || actor == "" {
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(actor), []byte(a.Auth.Username)) != 1 && a.Accounts != nil {
		account, ok := a.Accounts.Get(actor)
		if !ok {
			return doNotRetry(errors.New("the account that queued this operation no longer exists"))
		}
		if account.Suspended || a.Accounts.TenantSuspended(actor) {
			return doNotRetry(errors.New("the account that queued this operation is suspended"))
		}
	}
	generation, err := a.Auth.sessions.generation(actor)
	if err != nil {
		return fmt.Errorf("revalidate queuing session: %w", err)
	}
	if generation == binding.SessionGeneration {
		return nil
	}
	alive, err := a.Auth.sessions.activeSessionHash(actor, binding.SessionHash)
	if err != nil {
		return fmt.Errorf("revalidate queuing session: %w", err)
	}
	if alive {
		return nil
	}
	TelemetryAudit(a.Config.AuditLog, actor, "session.queued_work.revoked", actor, fmt.Sprintf("queued under session generation %d, current %d", binding.SessionGeneration, generation))
	return doNotRetry(errors.New("the account's sessions were revoked after this operation was queued; submit it again"))
}

// siteOperation answers POST requests for a long operation with a queued
// durable job. Other methods (Composer status) are served synchronously.
func (a *App) siteOperation(name string) http.HandlerFunc {
	route, ok := siteOperationRoutes[name]
	if !ok {
		panic("unknown site operation " + name)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			route.handler(a)(w, r)
			return
		}
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, siteOperationBodyLimit))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "request body is too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		site := route.site(r.URL.Path, body)
		if site == "" {
			http.Error(w, "a valid site is required", http.StatusUnprocessableEntity)
			return
		}
		if a.siteIsSuspended(site) {
			http.Error(w, errSiteSuspended.Error(), http.StatusConflict)
			return
		}
		if route.validate != nil {
			if err := route.validate(body); err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
		}
		access, ok := a.requireSiteAccess(w, r, site, "site is not assigned to this account", http.StatusForbidden)
		if !ok {
			return
		}
		if route.scope != "" && !a.requireCustomerScope(w, r, route.scope) {
			return
		}
		scopes, _ := r.Context().Value(apiTokenScopesKey{}).([]string)
		actor := a.Auth.UsernameForRequest(r)
		binding, err := a.bindQueuedSession(r, actor)
		if err != nil {
			http.Error(w, "session state is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		a.enqueueSiteOperation(w, r, siteOperationPayload{
			Operation:     name,
			Path:          r.URL.Path,
			Query:         r.URL.RawQuery,
			Body:          body,
			Site:          site,
			Actor:         actor,
			TenantID:      access.TenantID(),
			TenantBound:   a.Accounts != nil,
			Token:         a.Auth.IsAPITokenRequest(r),
			TokenID:       a.Auth.APITokenID(r),
			Scopes:        scopes,
			queuedSession: binding,
		})
	}
}

func (a *App) enqueueSiteOperation(w http.ResponseWriter, r *http.Request, payload siteOperationPayload) {
	operationKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if operationKey != "" && !validJobOperationKey(operationKey) {
		http.Error(w, "invalid Idempotency-Key", http.StatusUnprocessableEntity)
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, "could not encode operation", http.StatusInternalServerError)
		return
	}
	job, _, err := a.Jobs.EnqueueIdempotent(siteOperationKind, payload.Site, operationKey, data, 1)
	if err != nil {
		if errors.Is(err, ErrIdempotencyConflict) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, "could not queue operation", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": "/api/jobs/" + job.ID, "operation": payload.Operation, "site": payload.Site})
}

// handleSiteOperationJob revalidates the queuing principal and runs the
// route's typed executor.
func (a *App) handleSiteOperationJob(ctx context.Context, item Job) ([]byte, error) {
	var payload siteOperationPayload
	if err := json.Unmarshal(item.Payload, &payload); err != nil {
		return nil, fmt.Errorf("decode site operation: %w", err)
	}
	route, ok := siteOperationRoutes[payload.Operation]
	if !ok || route.execute == nil || payload.Site == "" || !strings.HasPrefix(payload.Path, "/api/") {
		return nil, fmt.Errorf("invalid site operation %q", payload.Operation)
	}
	if item.Progress > 0 {
		return nil, a.recoverInterruptedSiteOperation(ctx, payload.Site)
	}
	if err := a.requireCompletedSiteCreation(payload.RequiresJob, payload.Site, payload.RequiresSiteRoot); err != nil {
		return nil, err
	}
	deadline, err := siteOperationDeadline(route.timeout)
	if err != nil {
		return nil, fmt.Errorf("resolve site operation deadline: %w", err)
	}
	// Mark the operation started, so a worker that dies mid-operation leaves
	// a record that the next claim recognizes as interrupted.
	if err := a.Jobs.UpdateClaim(item.ID, item.LeaseToken, 1); err != nil {
		return nil, fmt.Errorf("record operation start: %w", err)
	}
	operationCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	principal := siteOperationPrincipal{Actor: payload.Actor, Token: payload.Token, Scopes: append([]string(nil), payload.Scopes...), TenantID: payload.TenantID, TenantBound: payload.TenantBound}
	switch {
	case payload.Webhook:
		// Re-read the webhook policy: a secret or allowlist revoked while the
		// delivery was queued must stop the deployment.
		if a.Webhooks == nil {
			return nil, errors.New("per-site webhook configuration is unavailable")
		}
		config, err := a.Webhooks.GetWebhookConfig(payload.Site)
		if err != nil {
			return nil, fmt.Errorf("load webhook configuration: %w", err)
		}
		if config == nil || config.WebhookSecret == "" {
			return nil, doNotRetry(errors.New("the webhook for this site was removed before the deployment ran"))
		}
		if config.SecretShared {
			return nil, doNotRetry(ErrWebhookSecretShared)
		}
		// Rotating the signing secret revokes deliveries accepted under the
		// previous one. Deliveries queued before generations were recorded
		// carry none and are refused too; the sender can redeliver.
		if payload.WebhookGeneration == 0 || config.SecretGeneration != payload.WebhookGeneration {
			TelemetryAudit(a.Config.AuditLog, "webhook", "webhook.deploy.revoked", payload.Site, fmt.Sprintf("queued under secret generation %d, current %d", payload.WebhookGeneration, config.SecretGeneration))
			return nil, doNotRetry(errors.New("the webhook signing secret changed after this delivery was accepted; the deployment was not run"))
		}
		config.Site = payload.Site
		webhook := newAuthenticatedWebhook(config)
		principal.Webhook = &webhook
	case payload.Token:
		token, err := a.revalidateQueuedToken(payload)
		if err != nil {
			return nil, err
		}
		principal.Actor = token.Username
		principal.Scopes = append([]string(nil), token.Scopes...)
	case payload.Actor != "":
		if err := a.revalidateQueuedSession(payload.Actor, payload.queuedSession); err != nil {
			return nil, err
		}
	}
	if payload.Webhook && a.Accounts != nil && !payload.TenantBound {
		return nil, doNotRetry(errors.New("legacy webhook job has no immutable tenant binding; ask the sender to redeliver"))
	}
	if !payload.Webhook && !payload.TenantBound && !a.Auth.IsAdministratorActor(payload.Actor) {
		return nil, doNotRetry(errors.New("legacy customer job has no immutable tenant binding; submit the operation again"))
	}
	if payload.TenantBound {
		if payload.Webhook {
			if _, err := a.authorizeDurableSiteJobForTenant(payload.Site, a.Auth.Username, payload.TenantID, true, true); err != nil {
				return nil, fmt.Errorf("webhook site ownership changed before execution: %w", err)
			}
		} else if _, err := a.authorizeDurableSiteJobForTenant(payload.Site, principal.Actor, payload.TenantID, true, false); err != nil {
			return nil, err
		}
	}
	return route.execute(a, operationCtx, siteOperationCommand{
		Operation: payload.Operation, Path: payload.Path, Query: payload.Query,
		Site: payload.Site, Body: append([]byte(nil), payload.Body...),
	}, principal)
}

// revalidateQueuedToken enforces the queued-work contract for API tokens: an
// operation queued under a token runs only if that token is still valid when
// a worker starts it. Revoking or expiring a token therefore cancels its
// queued operations; an operation already running completes. The replay uses
// the token's current scopes, and the handler re-checks the member's current
// role and site ownership.
func (a *App) revalidateQueuedToken(payload siteOperationPayload) (apiTokenIdentity, error) {
	if payload.TokenID == "" {
		return apiTokenIdentity{}, errors.New("operation was queued by an API token without a recorded token identity; submit it again")
	}
	token, err := a.APITokens.ActiveToken(payload.TokenID)
	if errors.Is(err, errAPITokenInactive) {
		return apiTokenIdentity{}, errors.New("the API token that queued this operation was revoked or expired before it ran")
	}
	if err != nil {
		return apiTokenIdentity{}, fmt.Errorf("revalidate queuing API token: %w", err)
	}
	if token.Username != payload.Actor {
		return apiTokenIdentity{}, errors.New("queuing API token no longer belongs to the requester")
	}
	return token, nil
}

// recoverInterruptedSiteOperation repairs a site whose operation a worker
// crash interrupted, using the same recovery panel startup runs (journals of
// interrupted release activations and site transactions), limited to this
// site and under its lease, then reports the operation as interrupted.
func (a *App) recoverInterruptedSiteOperation(ctx context.Context, site string) error {
	siteCtx, unlock, err := a.acquireSiteMutationLockContext(ctx, site)
	if err != nil {
		return fmt.Errorf("%s; recovery could not lock the site: %w", siteOperationInterrupted, err)
	}
	defer unlock()
	manager := a.siteManager
	if manager == nil {
		if manager, err = newSiteManagerForConfig(a.Config); err != nil {
			return fmt.Errorf("%s; recovery is unavailable: %w", siteOperationInterrupted, err)
		}
	}
	if err := a.reconcileInterruptedSiteWithLease(siteCtx, site, manager); err != nil {
		return fmt.Errorf("%s; recovery of the site is incomplete and is retried when the panel restarts: %w", siteOperationInterrupted, err)
	}
	return errors.New(siteOperationInterrupted)
}

// reconcileInterruptedSiteWithLease completes recovery journals left by an
// earlier attempt while the caller holds the site's mutation lease. Durable
// retries use this before creating a new journal; otherwise a retry can leave
// two generations of site state and a later lifecycle operation can strand the
// older journal permanently.
func (a *App) reconcileInterruptedSiteWithLease(ctx context.Context, site string, manager siteauthority.Manager) error {
	if manager == nil {
		var err error
		manager, err = newSiteManagerForConfig(a.Config)
		if err != nil {
			return err
		}
	}
	held := func(context.Context, string) (context.Context, func(), error) {
		return ctx, func() {}, nil
	}
	if failures := recoverInterruptedStateWithRoutes(a.Config, manager, held, site, a.Routes, a.Resources); len(failures) > 0 {
		return errors.Join(failures...)
	}
	return nil
}
