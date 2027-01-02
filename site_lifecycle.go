package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
	"github.com/cyberducttape/StePanel/internal/sitelifecycle"
)

type durableSiteTerminationRequest struct {
	Site        string `json:"site"`
	Actor       string `json:"actor"`
	TenantID    string `json:"tenant_id,omitempty"`
	TenantBound bool   `json:"tenant_bound,omitempty"`
}

// authorizeSiteTermination permits the narrowly defined final-reconciliation
// case where this same admin job already removed the site's resources and
// ownership, then stopped before its termination journal was retired.
func (a *App) authorizeSiteTermination(request durableSiteTerminationRequest, jobID string) (AuthorizedDurableSite, error) {
	access, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, false)
	if err == nil || !a.Auth.IsAdministratorActor(request.Actor) || !request.TenantBound {
		return access, err
	}
	if a.Accounts == nil {
		return AuthorizedDurableSite{}, err
	}
	path, pathErr := terminationJournalPath(a.Config.RecoveryRoot, jobID)
	if pathErr != nil {
		return AuthorizedDurableSite{}, err
	}
	if _, statErr := os.Lstat(path); statErr != nil {
		return AuthorizedDurableSite{}, err
	}
	journal, journalErr := loadOrCreateTerminationJournal(a.Config.RecoveryRoot, jobID, request.Site, request.Actor)
	if journalErr != nil || !journal.isComplete(stepSiteStateRemoved) {
		return AuthorizedDurableSite{}, err
	}
	_, owned, ownerErr := a.Accounts.OwnerOfSiteWithError(request.Site)
	if ownerErr != nil || owned {
		return AuthorizedDurableSite{}, err
	}
	return AuthorizedDurableSite{site: request.Site, tenantID: request.TenantID}, nil
}

type terminationPlanCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // pass, warning, blocker
	Detail string `json:"detail"`
}

type terminationPlanChange struct {
	Resource string   `json:"resource"`
	Action   string   `json:"action"`
	Targets  []string `json:"targets,omitempty"`
	Detail   string   `json:"detail,omitempty"`
}

type terminationPlan struct {
	Operation     string                  `json:"operation"`
	Site          string                  `json:"site"`
	Ready         bool                    `json:"ready"`
	Preconditions []terminationPlanCheck  `json:"preconditions"`
	Changes       []terminationPlanChange `json:"changes"`
	Rollback      string                  `json:"rollback"`
	PreviewNote   string                  `json:"preview_note"`
}

func (a *App) buildTerminationPlan(site string) terminationPlan {
	plan := terminationPlan{
		Operation:   "terminate",
		Site:        site,
		PreviewNote: "This is a read-only snapshot. The worker rechecks resources under the site mutation lease before changing host state.",
		Rollback:    "Termination is not automatically reversible. Recovery requires restoring the verified backup and recreating service configuration.",
	}
	checks := []terminationPlanCheck{{Name: "Site document root", Status: "pass", Detail: "site document root exists"}}
	if root, err := siteDocRoot(a.Config, site); err != nil {
		checks = append(checks, terminationPlanCheck{Name: "Filesystem inventory", Status: "blocker", Detail: "site document root could not be resolved"})
	} else {
		plan.Changes = append(plan.Changes, terminationPlanChange{Resource: "Filesystem", Action: "remove after verified backup", Targets: []string{root}})
	}
	if a.Config.DBCtl == "" {
		checks = append(checks, terminationPlanCheck{Name: "Managed database helper", Status: "blocker", Detail: "no database helper is configured"})
	} else {
		databases, err := managedDatabaseInventory(a.Config)
		if err != nil {
			checks = append(checks, terminationPlanCheck{Name: "Managed database inventory", Status: "blocker", Detail: "database inventory is unavailable; cleanup targets cannot be confirmed"})
		} else {
			targets := []string{}
			for _, database := range databases {
				if database.Site == site {
					targets = append(targets, database.Name)
				}
			}
			checks = append(checks, terminationPlanCheck{Name: "Managed database helper", Status: "pass", Detail: "database cleanup targets were read from the managed inventory"})
			plan.Changes = append(plan.Changes, terminationPlanChange{Resource: "Databases", Action: "drop managed databases", Targets: targets, Detail: "Only databases assigned to this site are eligible for removal."})
		}
	}
	checks = append(checks, terminationPlanCheck{Name: "Verified backup", Status: "warning", Detail: "no existing recovery artifact is asserted; execution will create and verify a final backup before destructive steps"})
	routes, routeErr := siteRoutesForWithError(a.Config.VHostRoot, site)
	if routeErr != nil {
		checks = append(checks, terminationPlanCheck{Name: "Route inventory", Status: "blocker", Detail: "managed route inventory is unavailable"})
	} else {
		targets := make([]string, 0, len(routes))
		for _, route := range routes {
			targets = append(targets, route.Domain)
		}
		plan.Changes = append(plan.Changes, terminationPlanChange{Resource: "Web routes", Action: "remove managed virtual hosts", Targets: targets})
	}
	proxies, proxyErr := siteProxiesForWithError(a.Config.ProxyRoot, site)
	if proxyErr != nil {
		checks = append(checks, terminationPlanCheck{Name: "Proxy inventory", Status: "blocker", Detail: "managed proxy inventory is unavailable"})
	} else {
		targets := make([]string, 0, len(proxies))
		for _, proxy := range proxies {
			targets = append(targets, proxy.Name)
		}
		plan.Changes = append(plan.Changes, terminationPlanChange{Resource: "Proxy routes", Action: "remove managed proxy configuration", Targets: targets})
	}
	if a.Config.SiteCtl == "" {
		checks = append(checks, terminationPlanCheck{Name: "Site service helper", Status: "blocker", Detail: "site teardown helper is unavailable"})
	}
	plan.Changes = append(plan.Changes,
		terminationPlanChange{Resource: "Services", Action: "remove site services", Targets: []string{"PHP-FPM pool", "managed application units", "site account"}},
		terminationPlanChange{Resource: "Site configuration", Action: "remove site-owned records", Targets: []string{"domain claims", "environment values", "resource profile", "PHP profile", "Redis allocation", "Composer state", "workers", "scheduled tasks", "backup schedule"}},
		terminationPlanChange{Resource: "Recovery", Action: "create and verify final backup before cleanup", Detail: "The backup is retained; offsite upload is required when configured."},
	)
	if a.Jobs != nil {
		jobs, err := a.Jobs.ListActiveForSite(site)
		if err != nil {
			checks = append(checks, terminationPlanCheck{Name: "Conflicting jobs", Status: "blocker", Detail: "durable job state is unavailable: " + err.Error()})
		} else {
			for _, job := range jobs {
				if job.Kind != "site.terminate" {
					checks = append(checks, terminationPlanCheck{Name: "Conflicting jobs", Status: "blocker", Detail: fmt.Sprintf("job %s (%s) is %s", job.ID, job.Kind, job.State)})
				}
			}
		}
	}
	plan.Preconditions = checks
	plan.Ready = true
	for _, check := range checks {
		if check.Status == "blocker" {
			plan.Ready = false
			break
		}
	}
	return plan
}

// enqueueSiteTermination records a destructive lifecycle operation before any
// host state is changed. The site is the serialization key, so a retry or a
// duplicate request cannot run two teardown workflows concurrently.
func (a *App) enqueueSiteTermination(site, actor string, operationKeys ...string) (Job, error) {
	operationKey := ""
	if len(operationKeys) > 0 {
		operationKey = operationKeys[0]
	}
	tenantID, tenantBound, err := a.durableTenantBinding(site)
	if err != nil {
		return Job{}, err
	}
	payload, err := json.Marshal(durableSiteTerminationRequest{Site: site, Actor: actor, TenantID: tenantID, TenantBound: tenantBound})
	if err != nil {
		return Job{}, err
	}
	job, _, err := a.Jobs.EnqueueIdempotent("site.terminate", site, operationKey, payload, 5)
	return job, err
}

func (a *App) siteTermination(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) || !a.Auth.IsAdministrator(r) {
		http.Error(w, "administrator CSRF request required", http.StatusForbidden)
		return
	}
	operationKey, err := requestOperationKey(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	var input struct {
		Site         string `json:"site"`
		Confirmation string `json:"confirmation"`
		DryRun       bool   `json:"dry_run,omitempty"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(strings.TrimSpace(input.Site))
	if input.Site == "" || input.Confirmation != "DELETE "+input.Site {
		http.Error(w, "confirmation must exactly match DELETE "+input.Site, http.StatusUnprocessableEntity)
		return
	}
	root, err := siteDocRoot(a.Config, input.Site)
	if err != nil {
		http.Error(w, "invalid site", http.StatusUnprocessableEntity)
		return
	}
	if _, err := os.Stat(root); err != nil {
		http.Error(w, "site document root does not exist", http.StatusNotFound)
		return
	}
	if input.DryRun {
		writeJSON(w, http.StatusOK, buildTerminationPlanResponse(a.buildTerminationPlan(input.Site)))
		return
	}
	job, err := a.enqueueSiteTermination(input.Site, a.Auth.UsernameForRequest(r), operationKey)
	if err != nil {
		writeJobEnqueueError(w, err, "could not persist site termination job")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": "/api/jobs/" + job.ID})
}

func buildTerminationPlanResponse(plan terminationPlan) map[string]any {
	return map[string]any{"plan": plan}
}

// handleSiteTermination executes the destructive site-termination step
// sequence with roll-forward recovery. Each step consults a persistent
// step journal (site_lifecycle_journal.go): if the step is already
// recorded as complete, it is skipped; otherwise the step runs and, on
// success, is journaled before the next step begins. A process crash
// between steps therefore never re-runs a committed step, and a crash
// during a step retries only that step. The journal is removed only
// after every step commits — the persisted audit trail becomes the
// durable record of the termination from that point.
//
// The gate before any destructive work is BACKUP_VERIFIED. All later
// steps are roll-forward: retries after that point drive the sequence
// to completion rather than trying to un-do anything.
func (a *App) handleSiteTermination(ctx context.Context, item Job) ([]byte, error) {
	var request durableSiteTerminationRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode site termination payload: %w", err)
	}
	if safeUser(request.Site) == "" || request.Actor == "" {
		return nil, errors.New("site termination requires site and actor")
	}
	if _, err := a.authorizeSiteTermination(request, item.ID); err != nil {
		return nil, err
	}
	if err := a.Jobs.CheckNotCancelled(item.ID); err != nil {
		return nil, err
	}
	// Termination is allowed for a suspended site (ADR-0008).
	operationCtx, release, err := a.acquireSiteMutationLockContext(withSuspensionExempt(ctx), request.Site)
	if err != nil {
		return nil, fmt.Errorf("acquire durable site lock: %w", err)
	}
	defer release()
	access, err := a.authorizeSiteTermination(request, item.ID)
	if err != nil {
		return nil, err
	}

	journal, err := loadOrCreateTerminationJournal(a.Config.RecoveryRoot, item.ID, request.Site, request.Actor)
	if err != nil {
		return nil, fmt.Errorf("prepare termination journal: %w", err)
	}

	// The step sequence, its recovery gate and its audit rules live in the
	// sitelifecycle domain package; this handler only supplies authority
	// (the authorized site capability under the site lock) and host access.
	backupPath, err := sitelifecycle.Termination{
		JobID:   item.ID,
		Journal: lifecycleJournal{journal},
		Host:    &terminationHost{app: a, access: access, site: request.Site, startedAt: item.StartedAt},
		Audit:   lifecycleAuditor{log: a.Config.AuditLog, actor: request.Actor, site: request.Site},
		Faults:  lifecycleFaults{operation: "terminate"},
	}.Run(operationCtx)
	if err != nil {
		return nil, err
	}
	if a.Suspensions != nil {
		if err := a.Suspensions.remove(request.Site); err != nil {
			return nil, err
		}
	}
	return json.Marshal(map[string]any{
		"site":         request.Site,
		"backup":       map[string]string{"path": backupPath},
		"completed_at": time.Now().UTC(),
	})
}

// lifecycleAuditor persists sitelifecycle audit events, failing closed.
type lifecycleAuditor struct {
	log, actor, site string
}

func (l lifecycleAuditor) Audit(action, detail string) error {
	return SecurityAuditRequired(l.log, l.actor, action, l.site, detail)
}

// lifecycleFaults routes sitelifecycle stages to the failure-drill hooks.
type lifecycleFaults struct{ operation string }

func (l lifecycleFaults) Fail(stage string) error { return failureInjection(l.operation, stage) }
func (l lifecycleFaults) Kill(stage string)       { processKillInjection(l.operation, stage) }

// terminationHost implements sitelifecycle.TerminationHost for one
// authorized site. It is the privilege seam of termination: every method
// reaches host state only through the configured helpers and stores.
type terminationHost struct {
	app       *App
	access    SiteCapability
	site      string
	startedAt time.Time
}

func (h *terminationHost) VerifiedBackup(ctx context.Context) (string, error) {
	backup, err := h.app.terminationBackup(ctx, h.access, h.startedAt)
	if err != nil {
		return "", err
	}
	return backup.Path, nil
}

func (h *terminationHost) CheckTeardownPrerequisites() error {
	if h.app.Config.DBCtl == "" {
		return errors.New("site termination requires the managed database helper")
	}
	return nil
}

// RemoveDatabases invokes the managed-database helper's idempotent
// "drop-managed" verb for each of the site's databases.
func (h *terminationHost) RemoveDatabases(ctx context.Context) error {
	databases, err := managedDatabaseInventory(h.app.Config)
	if err != nil {
		return fmt.Errorf("inspect managed databases before termination: %w", err)
	}
	for _, database := range databases {
		if database.Site != h.site {
			continue
		}
		if err := runDatabaseTermination(ctx, h.app.Config, database); err != nil {
			return err
		}
	}
	return nil
}

func (h *terminationHost) RemoveRoutes(ctx context.Context) error {
	if h.app.Routes != nil {
		if err := h.app.Routes.removeSite(h.access); err != nil {
			return fmt.Errorf("remove route desired state before termination: %w", err)
		}
	}
	routes, err := siteRoutesForWithError(h.app.Config.VHostRoot, h.site)
	if err != nil {
		return fmt.Errorf("inspect managed routes before termination: %w", err)
	}
	for _, route := range routes {
		if err := h.app.deleteManagedRoute(ctx, h.app.Config.VHostCtl, routeConfigName(h.app.Config, route), route.Site, route.Domain); err != nil {
			return err
		}
	}
	return nil
}

func (h *terminationHost) RemoveProxies(ctx context.Context) error {
	proxies, err := siteProxiesForWithError(h.app.Config.ProxyRoot, h.site)
	if err != nil {
		return fmt.Errorf("inspect managed proxies before termination: %w", err)
	}
	for _, proxy := range proxies {
		if err := h.app.deleteManagedRoute(ctx, h.app.Config.ProxyCtl, filepath.Base(proxy.Config), h.site, proxy.Domain); err != nil {
			return err
		}
	}
	return nil
}

func (h *terminationHost) RemoveTasks(ctx context.Context) error {
	if err := h.app.removeSiteTasks(ctx, h.access); err != nil {
		return err
	}
	if err := h.app.removeSiteBackupSchedule(ctx, h.site); err != nil {
		return err
	}
	return nil
}

func (h *terminationHost) RemoveServices(ctx context.Context) error {
	return h.app.removeSiteServices(ctx, h.access)
}

func (h *terminationHost) RemoveSiteState(ctx context.Context) error {
	return h.app.removeSiteState(ctx, h.access)
}

func (h *terminationHost) DetachOwnership(ctx context.Context) error {
	return h.app.detachSiteOwnership(ctx, h.access)
}

func (a *App) terminationBackup(ctx context.Context, site SiteCapability, started time.Time) (BackupResult, error) {
	if err := ctx.Err(); err != nil {
		return BackupResult{}, err
	}
	items, err := listBackupsPage(a.Config.BackupRoot, site, 500, a.Config.backupVerificationKeys()...)
	if err != nil {
		return BackupResult{}, fmt.Errorf("inspect retained site backups: %w", err)
	}
	for _, item := range items {
		if item.VerifiedAt.IsZero() || item.VerifiedAt.Before(started) {
			continue
		}
		if err := a.ensureTerminationOffsiteBackup(ctx, item); err != nil {
			return BackupResult{}, err
		}
		return item, nil
	}
	result, err := createSiteBackupContext(ctx, a.Config, site, true, a.capacityLedger())
	if err != nil {
		return BackupResult{}, fmt.Errorf("create verified termination backup: %w", err)
	}
	if err := a.ensureTerminationOffsiteBackup(ctx, result); err != nil {
		return BackupResult{}, err
	}
	return result, nil
}

// ensureTerminationOffsiteBackup enforces STEPANEL_REQUIRE_OFFSITE_BACKUP for
// the one operation where losing a site's only copy is irreversible: deleting
// its host state. A scheduled/manual backup job already blocks on offsite
// upload success (see handleSiteBackupJob), but termination can otherwise
// pick up a locally-verified backup that never left the host, silently
// defeating the operator's offsite requirement right before the data it
// protects is destroyed.
func (a *App) ensureTerminationOffsiteBackup(ctx context.Context, result BackupResult) error {
	if !a.Config.RequireOffsiteBackup {
		return nil
	}
	if err := a.uploadOffsiteBackup(ctx, result); err != nil {
		return fmt.Errorf("offsite backup is required before site termination: %w", err)
	}
	return nil
}

func runDatabaseTermination(ctx context.Context, cfg Config, database DatabaseResource) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	output, err := runDatabaseHelperContext(ctx, cfg, time.Minute, "", "drop-managed", database.Name, database.User)
	if err != nil {
		return fmt.Errorf("drop managed database %s: %w: %s", database.Name, err, strings.TrimSpace(string(output)))
	}
	return nil
}

// deleteManagedRoute removes a site's route or proxy under the site's lease,
// naming the site and served domain so the broker and helper can prove the
// file is this site's.
func (a *App) deleteManagedRoute(ctx context.Context, helper, name, site, domain string) error {
	if helper == "" {
		return fmt.Errorf("cannot remove managed route %s: helper is unavailable", name)
	}
	var err error
	switch filepath.Clean(helper) {
	case filepath.Clean(a.Config.VHostCtl):
		err = deleteSiteRoute(ctx, a.Config, name, site, domain)
	case filepath.Clean(a.Config.ProxyCtl):
		err = deleteProxyRoute(ctx, a.Config, name, site, domain)
	default:
		err = errors.New("managed route helper has no typed root-broker operation")
	}
	if err != nil {
		return fmt.Errorf("remove managed route %s: %w", name, err)
	}
	return nil
}

func routeConfigName(cfg Config, route siteRoute) string {
	return siteVHostConfigName(cfg.WebServer, route.Site, route.Domain)
}

func (a *App) removeSiteServices(ctx context.Context, site SiteCapability) error {
	siteName := site.Site()
	labBroker, err := a.labRootBrokerClient()
	if err != nil {
		return err
	}
	hasApplication := false
	owners, err := appPortOwners(a.Config)
	if errors.Is(err, errAppPortOwnershipUnknown) {
		// Some manifest is unreadable, possibly another site's: assume this
		// site may have an application and remove its services anyway.
		log.Printf("site termination %s: %v; removing application services in case they exist", siteName, err)
		owners, hasApplication, err = nil, true, nil
	}
	if err != nil {
		return fmt.Errorf("inspect application manifests before termination: %w", err)
	}
	for _, owner := range owners {
		if owner.site == siteName {
			hasApplication = true
			break
		}
	}
	if hasApplication && a.Config.AppCtl == "" {
		return errors.New("managed application services exist but the application helper is unavailable")
	}
	if a.Config.AppCtl != "" {
		var err error
		if labBroker != nil {
			resp, callErr := labBroker.AppDelete(ctx, siteName)
			if callErr != nil {
				err = callErr
			} else if !resp.OK {
				err = errors.New(resp.Error)
			}
		} else {
			err = runAppLifecycle(ctx, a.Config, "delete", siteName)
		}
		if err != nil {
			return fmt.Errorf("remove managed application services for %s: %w", siteName, err)
		}
	}
	// With its services gone, forget the site's applications. Left behind,
	// the manifests would keep claiming ports, and a later site given the
	// same name would inherit the old release as its rollback target.
	if hasApplication {
		if err := removeSiteAppState(a.Config, siteName); err != nil {
			return fmt.Errorf("remove application state for %s: %w", siteName, err)
		}
	}
	if a.Config.GitCtl != "" {
		if err := deleteGitDeployKey(ctx, a.Config, siteName); err != nil {
			return fmt.Errorf("remove Git deploy key for %s: %w", siteName, err)
		}
	}
	if a.Config.SiteCtl == "" {
		return errors.New("site teardown helper is unavailable")
	}
	var helperErr error
	if labBroker != nil {
		resp, callErr := labBroker.SiteDelete(ctx, siteName)
		if callErr != nil {
			helperErr = callErr
		} else if !resp.OK {
			helperErr = errors.New(resp.Error)
		}
	} else {
		helperErr = runHelperCommandWithTimeout(ctx, a.Config, helperServiceLifecycleTimeout, a.Config.SiteCtl, "delete", siteName)
	}
	if helperErr != nil {
		return fmt.Errorf("remove PHP, SSH, quota, and site filesystem state for %s: %w", siteName, helperErr)
	}
	// The helper tears down host identities and services. The lifecycle
	// manager owns the final path-safe filesystem cleanup contract, so a
	// helper implementation cannot silently broaden deletion scope. The
	// operation is idempotent because the helper may already have removed the
	// directory. In the lab socket mode, the root helper has already removed
	// the complete tree; an unprivileged second walk would fail on root-owned
	// entries such as the PHP session directory.
	if a.siteManager != nil && labBroker == nil {
		if err := a.siteManager.Delete(ctx, siteName); err != nil {
			return fmt.Errorf("finalize managed site deletion for %s: %w", siteName, err)
		}
	}
	// A site placed in a hosting account (ADR-0007) releases its directory;
	// the account and its Unix user stay for the account's other sites.
	if db := sitePlacementDB.Load(); db != nil {
		if err := unplaceSite(ctx, a.Config, db, siteName); err != nil {
			return fmt.Errorf("forget hosting-account placement of %s: %w", siteName, err)
		}
	}
	// Invalidate site-related metadata caches after deletion
	if a.MetadataCache != nil {
		a.MetadataCache.InvalidateSite(siteName)
	}
	return nil
}

func (a *App) labRootBrokerClient() (*rootbroker.Client, error) {
	if !labDirectRootBrokerEnabled() || strings.TrimSpace(os.Getenv("STEPANEL_LAB_ROOT_BROKER_SOCKET")) == "" {
		return nil, nil
	}
	return rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
}

func (a *App) removeSiteTasks(ctx context.Context, site SiteCapability) error {
	if a.Tasks == nil {
		return nil
	}
	siteName := site.Site()
	a.Tasks.mu.RLock()
	tasks := make([]ScheduledTask, 0)
	for _, task := range a.Tasks.values {
		if task.Site == siteName {
			tasks = append(tasks, task)
		}
	}
	a.Tasks.mu.RUnlock()
	for _, task := range tasks {
		task.Deleted = true
		if err := a.applyTask(ctx, task); err != nil {
			return fmt.Errorf("remove scheduled task %s/%s: %w", siteName, task.Name, err)
		}
	}
	return nil
}

func (a *App) removeSiteState(ctx context.Context, site SiteCapability) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Deployment authority is bound to this site's lifecycle, not to its
	// reusable name: revoke the webhook first, before ownership is
	// detached, so a later site with the same name inherits nothing and no
	// queued delivery can still run.
	if a.Webhooks != nil {
		if err := a.Webhooks.RevokeWebhookConfig(site.Site()); err != nil {
			return fmt.Errorf("revoke webhook authorization: %w", err)
		}
	}
	if a.Routes != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.Routes.removeSite(site); err != nil {
			return fmt.Errorf("remove route desired state: %w", err)
		}
	}
	if a.Domains != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.Domains.removeSite(site); err != nil {
			return fmt.Errorf("remove domain claim state: %w", err)
		}
	}
	siteName := site.Site()
	if a.Resources != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.Resources.mu.Lock()
		err := persistMapKeyChange(a.Resources.values, siteName, (*ResourceProfile)(nil), a.Resources.persistLocked)
		a.Resources.mu.Unlock()
		if err != nil {
			return fmt.Errorf("remove resource profile state: %w", err)
		}
	}
	return a.removeStoredSiteSettings(ctx, siteName)
}

// clearInheritedSiteSettings removes settings stored under the name of a site
// that is about to be created, with the site's lock held. Releases in which a
// deletion worked from the worker's outdated copies could leave SSH keys,
// secrets, tasks and workers behind, and a new site must not inherit them.
// Domain claims and the resource profile are kept: the new site's owner may
// already have been given them.
func (a *App) clearInheritedSiteSettings(ctx context.Context, site SiteCapability) error {
	// The timers run on the host; removing one is safe to repeat.
	if err := a.removeSiteTasks(ctx, site); err != nil {
		return fmt.Errorf("clear inherited tasks: %w", err)
	}
	if err := a.removeSiteBackupSchedule(ctx, site.Site()); err != nil {
		return fmt.Errorf("clear inherited backup schedule: %w", err)
	}
	if err := a.removeStoredSiteSettings(ctx, site.Site()); err != nil {
		return fmt.Errorf("clear inherited settings: %w", err)
	}
	return nil
}

// removeStoredSiteSettings deletes the site's own settings from every store
// that is keyed by site name. Nothing is written for a store that has none.
func (a *App) removeStoredSiteSettings(ctx context.Context, siteName string) error {
	if a.Access != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.Access.mu.Lock()
		err := persistMapKeyChange(a.Access.values, siteName, (*SiteAccess)(nil), a.Access.persistLocked)
		a.Access.mu.Unlock()
		if err != nil {
			return err
		}
	}
	if a.Environments != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.Environments.mu.Lock()
		err := persistMapKeyChange(a.Environments.values, siteName, (*map[string]environmentValue)(nil), a.Environments.persistLocked)
		a.Environments.mu.Unlock()
		if err != nil {
			return fmt.Errorf("remove site environment state: %w", err)
		}
	}
	if a.Redis != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.Redis.mu.Lock()
		err := persistMapKeyChange(a.Redis.values, siteName, (*RedisAllocation)(nil), a.Redis.persistLocked)
		a.Redis.mu.Unlock()
		if err != nil {
			return fmt.Errorf("remove Redis allocation state: %w", err)
		}
	}
	if a.PHP != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.PHP.mu.Lock()
		err := persistMapKeyChange(a.PHP.values, siteName, (*PHPProfile)(nil), a.PHP.persistLocked)
		a.PHP.mu.Unlock()
		if err != nil {
			return fmt.Errorf("remove PHP profile state: %w", err)
		}
	}
	if a.Composer != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.Composer.mu.Lock()
		err := persistMapKeyChange(a.Composer.latest, siteName, (*ComposerOperation)(nil), a.Composer.persistLocked)
		a.Composer.mu.Unlock()
		if err != nil {
			return fmt.Errorf("remove Composer state: %w", err)
		}
	}
	if a.Workers != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.Workers.mu.Lock()
		err := persistMapFilter(a.Workers.values, func(_ string, value Worker) bool { return value.Site == siteName }, a.Workers.persistLocked)
		a.Workers.mu.Unlock()
		if err != nil {
			return fmt.Errorf("remove worker state: %w", err)
		}
	}
	if a.Tasks != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.Tasks.mu.Lock()
		err := persistMapFilter(a.Tasks.values, func(_ string, value ScheduledTask) bool { return value.Site == siteName }, a.Tasks.persistLocked)
		a.Tasks.mu.Unlock()
		if err != nil {
			return fmt.Errorf("remove scheduled task state: %w", err)
		}
	}
	return nil
}

func persistPHPProfilesLocked(store *PHPProfileStore) error {
	data, err := json.Marshal(store.values)
	if err != nil {
		return err
	}
	return writeAtomic(store.path, append(data, '\n'), 0600)
}

func persistComposerLocked(store *ComposerStore) error {
	data, err := json.Marshal(store.latest)
	if err != nil {
		return err
	}
	return writeAtomic(store.path, append(data, '\n'), 0600)
}

func (a *App) detachSiteOwnership(ctx context.Context, site SiteCapability) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.Accounts == nil {
		return nil
	}
	siteName := site.Site()
	owner, ok, err := a.Accounts.OwnerOfSiteWithError(siteName)
	if err != nil {
		return fmt.Errorf("read ownership for site %s: %w", siteName, err)
	}
	if !ok {
		return nil
	}
	account, ok := a.Accounts.Get(owner)
	if !ok {
		return fmt.Errorf("site %s has missing owning account %s", siteName, owner)
	}
	remaining := make([]string, 0, len(account.Sites))
	for _, assigned := range account.Sites {
		if assigned != siteName {
			remaining = append(remaining, assigned)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := a.Accounts.Update(owner, account.Plan, remaining); err != nil {
		return fmt.Errorf("detach site ownership: %w", err)
	}
	if a.Resources != nil && a.Config.AppCtl != "" {
		if plan, exists := hostingPlans[account.Plan]; exists && remaining != nil {
			if err := a.applyAccountResourceEnvelopeContext(ctx, owner, plan); err != nil {
				return fmt.Errorf("reconcile remaining account resources: %w", err)
			}
		}
	}
	return nil
}
