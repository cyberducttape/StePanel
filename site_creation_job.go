package stepanel

// The site.create durable job: stages the template, prepares and seals the
// site through the root broker, and commits or rolls back its transaction.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/mail"
	"path/filepath"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	passwordvalidation "github.com/cyberducttape/StePanel/internal/password"
)

func (a *App) handleSiteCreation(ctx context.Context, item Job) ([]byte, error) {
	var req durableSiteCreationRequest
	if err := json.Unmarshal(item.Payload, &req); err != nil {
		return nil, fmt.Errorf("decode site creation request: %w", err)
	}
	terminalAttempt := item.MaxAttempts > 0 && item.Attempts+1 >= item.MaxAttempts
	creationCompleted := false
	defer func() {
		if creationCompleted || !terminalAttempt || !req.CustomerProvisioning || a.Accounts == nil {
			return
		}
		// Retries with a new Idempotency-Key reuse the tenant's reservation
		// and can queue a second job for the same site. When that job fails
		// because another job created the site, the reservation now belongs to
		// a live site and must stay.
		if exists, err := a.siteExists(req.Site); err != nil || exists {
			if err != nil {
				log.Printf("keep site creation reservation for %s/%s: inspect site: %v", req.Actor, req.Site, err)
			}
			return
		}
		if err := a.Accounts.UnassignSite(req.Actor, req.Site); err != nil {
			log.Printf("release site creation reservation for %s/%s: %v", req.Actor, req.Site, err)
		}
		a.rearmDomainReservation(req.Site, req.TenantID, req.ReservationGenerations)
	}()
	if !validSiteName(req.Site) || safeUser(req.Site) != req.Site {
		return nil, errors.New("invalid site name in site creation payload")
	}
	template, ok := siteTemplates[req.Template]
	if !ok {
		return nil, fmt.Errorf("unsupported site template %q", req.Template)
	}
	if a.Config.WebRoot == "" {
		return nil, errors.New("site creation requires a configured web root")
	}
	if _, err := a.authorizeBoundDurableSiteJob(req.Site, req.Actor, req.TenantID, req.TenantBound, false); err != nil {
		return nil, fmt.Errorf("site creation authorization: %w", err)
	}
	var customerAccount HostingAccount
	lockKeys := []string{req.Site}
	if req.WordPress != nil {
		address, addressErr := mail.ParseAddress(req.WordPress.AdminEmail)
		passwordErr := passwordvalidation.Validate(req.WordPress.AdminPassword, 20)
		if req.Template != "wordpress" || !domainname.Valid(req.WordPress.Domain) || strings.TrimSpace(req.WordPress.Title) == "" || len(req.WordPress.Title) > 150 || strings.ContainsAny(req.WordPress.Title, "\x00\r\n") || !wordpressAdminUserPattern.MatchString(req.WordPress.AdminUser) || addressErr != nil || address.Address != req.WordPress.AdminEmail || passwordErr != nil {
			return nil, errors.New("invalid durable WordPress provisioning request")
		}
		if a.Config.WebServer != "caddy" && a.Config.WebServer != "apache" {
			return nil, errors.New("WordPress provisioning currently requires Caddy or Apache")
		}
		lockKeys = append(lockKeys, "vhost:"+siteVHostConfigName(a.Config.WebServer, req.Site, req.WordPress.Domain))
	} else if req.Template == "wordpress" {
		return nil, errors.New("WordPress provisioning details are missing")
	}
	if kind := siteCreationDeploymentKind(req.Template); kind != "" {
		if req.Deployment == nil || req.Deployment.Kind != kind {
			return nil, doNotRetry(fmt.Errorf("the %s site's deployment plan is missing", req.Template))
		}
	} else if req.Deployment != nil {
		return nil, doNotRetry(errors.New("site creation payload has a deployment its template does not use"))
	}
	operationCtx, release, err := a.acquireSiteMutationLocksContext(ctx, lockKeys...)
	if err != nil {
		return nil, fmt.Errorf("acquire site mutation lock: %w", err)
	}
	defer release()
	access, err := a.authorizeBoundDurableSiteJob(req.Site, req.Actor, req.TenantID, req.TenantBound, false)
	if err != nil {
		return nil, fmt.Errorf("site creation authorization: %w", err)
	}
	if req.CustomerProvisioning {
		var found bool
		if a.Accounts == nil {
			return nil, errors.New("customer account state is unavailable")
		}
		customerAccount, found = a.Accounts.Get(req.Actor)
		if !found || !a.Accounts.OwnsSite(req.Actor, req.Site) || a.Accounts.TenantSuspended(req.Actor) {
			return nil, errors.New("customer site assignment is no longer active")
		}
		// The domain was verified when the request was accepted, outside
		// this lock; it must still be this site's verified claim now.
		if req.WordPress != nil && (a.Domains == nil || !a.Domains.verifiedForTenant(req.Site, req.WordPress.Domain, access.TenantID())) {
			return nil, doNotRetry(errors.New("the site's domain ownership is no longer verified"))
		}
	}
	if exists, err := a.siteExists(req.Site); err != nil {
		return nil, fmt.Errorf("inspect site: %w", err)
	} else if exists {
		// An earlier attempt of this job may have committed and then lost
		// its worker before the job was marked completed.
		if output, ok := a.committedSiteCreationResult(req); ok {
			creationCompleted = true
			return output, nil
		}
		return nil, fmt.Errorf("site %q already exists", req.Site)
	}
	// A new site never inherits webhook authorization left under its name
	// (for example by a site removed before termination revoked webhooks).
	if a.Webhooks != nil {
		if err := a.Webhooks.RevokeWebhookConfig(req.Site); err != nil {
			return nil, fmt.Errorf("clear inherited webhook authorization: %w", err)
		}
	}
	if err := a.clearInheritedSiteSettings(operationCtx, access.Site()); err != nil {
		return nil, err
	}
	if req.WordPress != nil && a.Routes != nil {
		for _, route := range a.Routes.list() {
			if strings.EqualFold(route.Domain, req.WordPress.Domain) {
				return nil, fmt.Errorf("domain %q is already assigned to a managed site", req.WordPress.Domain)
			}
		}
	}
	// Place the site in its hosting account before staging, so its stage is
	// allocated on the home filesystem (ADR-0007).
	placement, placed := req.placement()
	placedByJob := false
	if placed {
		db := sitePlacementDB.Load()
		if db == nil {
			return nil, errors.New("hosting-account placement requires the control-plane database")
		}
		if placedByJob, err = placeSiteInAccount(operationCtx, a.Config, db, placement); err != nil {
			return nil, fmt.Errorf("place site in hosting account: %w", err)
		}
		// Registered before the transaction's cleanup, so it runs after the
		// partially created site tree is gone.
		defer func() {
			if placedByJob && !creationCompleted {
				if err := unplaceSite(context.WithoutCancel(ctx), a.Config, db, req.Site); err != nil {
					log.Printf("forget placement of partially created site %s: %v", req.Site, err)
				}
			}
		}()
	}
	canonical, err := siteDocRoot(a.Config, req.Site)
	if err != nil {
		return nil, fmt.Errorf("resolve site root: %w", err)
	}

	intent, err := BeginSecurityAudit(a.Config.AuditLog, req.Actor, "site.created", req.Site, "template="+req.Template)
	if err != nil {
		return nil, err
	}
	var outcome string
	defer intent.Finish(&outcome, "site was not created")

	manager := a.siteManager
	if manager == nil {
		manager, err = newSiteManagerForConfig(a.Config)
		if err != nil {
			return nil, fmt.Errorf("initialize site manager: %w", err)
		}
	}
	staging, stagingOwner, err := manager.CreateSiteStagingLease(operationCtx, req.Site, ".stepanel-create-")
	if err != nil {
		return nil, fmt.Errorf("create site staging: %w", err)
	}
	defer func() {
		if err := manager.ReleaseStagingLease(staging, stagingOwner); err != nil {
			log.Printf("release site-creation staging lease for %s: %v", req.Site, err)
		}
	}()
	activated := false
	defer func() {
		if !activated {
			if err := manager.DiscardStaging(context.Background(), staging); err != nil {
				log.Printf("discard site creation staging for %s: %v", req.Site, err)
			}
		}
	}()
	if err := template.populate(operationCtx, a, req.Site, staging); err != nil {
		return nil, fmt.Errorf("populate %s: %w", template.description, err)
	}

	txn, err := beginManagedSiteTransaction(operationCtx, a.Config, canonical, siteCreationTransactionKind, access)
	if err != nil {
		return nil, fmt.Errorf("begin site creation transaction: %w", err)
	}
	committed, prepared := false, false
	createdResourceProfile := false
	backupScheduleCreated := false
	defer func() {
		if committed {
			return
		}
		// Overviews built while the job ran may list the half-created site;
		// drop them so the dashboard does not offer a site that was rolled back.
		if a.MetadataCache != nil {
			defer a.MetadataCache.InvalidateSite(req.Site)
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(operationCtx), helperConfigMutationTimeout)
		var compensationErrors []error
		if err := txn.cleanupRoutes(cleanupCtx, a.Config); err != nil {
			compensationErrors = append(compensationErrors, fmt.Errorf("remove newly published route: %w", err))
		}
		if err := txn.Rollback(); err != nil {
			compensationErrors = append(compensationErrors, fmt.Errorf("restore site filesystem: %w", err))
		}
		if req.WordPress != nil && a.Routes != nil {
			name := siteVHostConfigName(a.Config.WebServer, req.Site, req.WordPress.Domain)
			if err := a.Routes.remove(name); err != nil {
				compensationErrors = append(compensationErrors, fmt.Errorf("remove route state %s: %w", name, err))
			}
		}
		if backupScheduleCreated && a.Schedules != nil {
			a.Schedules.mu.Lock()
			if removeErr := persistMapKeyChange(a.Schedules.items, req.Site, (*BackupSchedule)(nil), a.Schedules.persistLocked); removeErr != nil {
				log.Printf("remove backup schedule for failed site creation %s: %v", req.Site, removeErr)
			}
			a.Schedules.mu.Unlock()
		}
		if prepared {
			// The site did not exist before this job: remove the account, PHP
			// pool and site root the helper created, through the documented
			// privileged deletion path, then finalize through SiteManager.
			// Keep the job's lease token: the broker rejects unfenced
			// mutations, and ctx may already be cancelled.
			removed := false
			if err := siteHelperContext(cleanupCtx, a.Config, "delete", req.Site); err != nil {
				log.Printf("remove partially created site %s: %v", req.Site, err)
			} else if err := manager.Delete(cleanupCtx, req.Site); err != nil {
				log.Printf("finalize removal of partially created site %s: %v", req.Site, err)
			} else {
				removed = true
			}
			if removed && createdResourceProfile {
				if err := a.removeProvisionedSiteResourceProfile(req.Actor, req.Site); err != nil {
					log.Printf("remove failed provisioning resource profile for %s: %v", req.Site, err)
				}
			}
		}
		if prepared {
			if err := txn.cleanupDatabases(cleanupCtx, a.Config); err != nil {
				compensationErrors = append(compensationErrors, fmt.Errorf("remove provisioned WordPress database: %w", err))
			}
		}
		if len(compensationErrors) > 0 {
			cause := errors.Join(compensationErrors...)
			log.Printf("site creation compensation is incomplete for %s: %v", req.Site, cause)
			if err := txn.MarkRecoveryRequired(cause); err != nil {
				log.Printf("persist site creation recovery requirement for %s: %v", req.Site, err)
			}
		}
		cleanupCancel()
	}()

	prepared = true
	if err := siteHelperContext(operationCtx, a.Config, "prepare", req.Site); err != nil {
		return nil, fmt.Errorf("prepare isolated site: %w", err)
	}
	if req.CustomerProvisioning {
		createdResourceProfile, err = a.prepareProvisionedSiteResources(operationCtx, customerAccount, req.Site)
		if err != nil {
			return nil, err
		}
	}
	if _, err := manager.ActivateStaged(operationCtx, req.Site, staging); err != nil {
		return nil, fmt.Errorf("activate site: %w", err)
	}
	activated = true
	processKillInjection("create", "activate")
	if err := siteHelperContext(operationCtx, a.Config, "seal", req.Site); err != nil {
		return nil, fmt.Errorf("seal isolated site: %w", err)
	}
	result := SiteCreationResult{Site: req.Site, Template: req.Template, PublicRoot: canonical}
	if req.WordPress != nil {
		if err := a.provisionWordPressOnNewSite(operationCtx, req, access, txn); err != nil {
			return nil, err
		}
		if a.Routes != nil {
			for _, route := range a.Routes.list() {
				if strings.EqualFold(route.Domain, req.WordPress.Domain) {
					return nil, fmt.Errorf("domain %q became assigned to another managed route", req.WordPress.Domain)
				}
			}
		}
		httpsState, err := a.publishWordPressRoute(operationCtx, req, txn)
		if err != nil {
			return nil, err
		}
		result.Domain = req.WordPress.Domain
		result.Database = wordpressDatabaseName(req.Site)
		result.HTTPS = httpsState
		backup, err := createSiteBackupContext(operationCtx, a.Config, access, true, a.capacityLedger())
		if err != nil {
			return nil, fmt.Errorf("create the initial verified WordPress recovery point: %w", err)
		}
		result.RecoveryPoint = filepath.Base(backup.Path)
		result.RecoveryVerifiedAt = backup.VerifiedAt
		result.RecoverySHA256 = backup.ArchiveSHA256
		result.RecoveryEvidence = "Archive and database dump integrity verified. Application-level restore rehearsal has not yet run."
		if a.Schedules == nil {
			return nil, errors.New("initial recovery point exists, but automatic backup scheduling is unavailable")
		}
		schedule := BackupSchedule{Site: req.Site, IntervalMinutes: 1440, KeepLast: 7, IncludeDatabases: true, Enabled: true, NextRun: time.Now().UTC().Add(24 * time.Hour)}
		a.Schedules.mu.Lock()
		scheduleErr := persistMapKeyChange(a.Schedules.items, req.Site, &schedule, a.Schedules.persistLocked)
		a.Schedules.mu.Unlock()
		if scheduleErr != nil {
			return nil, fmt.Errorf("initial recovery point was created but daily backup schedule could not be saved: %w", scheduleErr)
		}
		backupScheduleCreated = true
		result.BackupSchedule = "daily; keep last 7; include database"
		result.NextSteps = []string{"Open the new domain over HTTPS and complete an application smoke check.", "The documented recovery point is " + result.RecoveryPoint + "; daily database-inclusive backups are scheduled."}
	} else if req.Template == "git" {
		result.NextSteps = []string{"The Git deployment queued with this site publishes the repository next; follow its deployment job.", "Publish a route for the site with POST /api/sites/deploy"}
	} else if req.Template == "node" {
		result.NextSteps = []string{"The Node.js deployment queued with this site starts the starter application and routes the domain to it next; follow its deployment job.", "Replace package.json and server.js in the site's files with your application, then deploy again."}
	} else {
		result.NextSteps = []string{"Publish a route for the site with POST /api/sites/deploy"}
	}
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	rootIdentity, err := siteRootIdentity(a.Config, req.Site)
	if err != nil {
		return nil, fmt.Errorf("record the new site's identity: %w", err)
	}
	if req.Deployment != nil {
		// Queued before the commit, so a deployment that cannot be queued
		// rolls the creation back. It names this job and the new site root,
		// and runs only once this job has completed and that root is still
		// the site's.
		deploymentJob, err := a.queueSiteCreationDeployment(item.ID, req.Site, req.Template, rootIdentity, req.Deployment)
		if err != nil {
			return nil, fmt.Errorf("queue the site's deployment: %w", err)
		}
		result.DeploymentJobID = deploymentJob.ID
	}
	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode site creation result: %w", err)
	}
	if item.LeaseToken != "" {
		// Unleased invocations (tooling and unit tests) cannot be retried by
		// a worker and have no claim to checkpoint.
		req.Committing = &siteCreationCheckpoint{TransactionID: txn.ID, RootIdentity: rootIdentity, Result: output}
		checkpoint, err := json.Marshal(req)
		if err != nil {
			return nil, fmt.Errorf("encode site creation checkpoint: %w", err)
		}
		if err := a.Jobs.UpdateClaimPayload(item.ID, item.LeaseToken, checkpoint); err != nil {
			return nil, fmt.Errorf("record site creation checkpoint: %w", err)
		}
	}
	if err := txn.Commit(); err != nil {
		return nil, fmt.Errorf("commit site creation transaction: %w", err)
	}
	committed = true
	outcome = "template=" + req.Template
	if a.MetadataCache != nil {
		a.MetadataCache.InvalidateSite(req.Site)
	}
	creationCompleted = true
	return output, nil
}
