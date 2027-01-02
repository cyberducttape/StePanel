package stepanel

// Durable job handlers: the worker-side payloads and handlers for the
// cPanel move, backup, certificate, and WPress jobs, and the dispatch that
// routes each claimed job to its handler.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/backup"
	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

type durableCPMoveRequest struct {
	UploadID    string `json:"upload_id"`
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	User        string `json:"user"`
	Actor       string `json:"actor"`
	TenantID    string `json:"tenant_id,omitempty"`
	TenantBound bool   `json:"tenant_bound,omitempty"`
	RestoreDBs  bool   `json:"restore_databases"`
	// PlanDigest binds the job to the destination plan the operator approved
	// (cpmovePlanDigest).
	PlanDigest string `json:"plan_digest"`
}

type durableBackupRequest struct {
	Site             string    `json:"site"`
	IncludeDatabases bool      `json:"include_databases"`
	Scheduled        bool      `json:"scheduled"`
	KeepLast         int       `json:"keep_last,omitempty"`
	Actor            string    `json:"actor"`
	StartedAt        time.Time `json:"started_at,omitempty"`
	BackupPath       string    `json:"backup_path,omitempty"`
	BackupSHA256     string    `json:"backup_sha256,omitempty"`
	BackupBytes      int64     `json:"backup_bytes,omitempty"`
	TenantID         string    `json:"tenant_id,omitempty"`
	TenantBound      bool      `json:"tenant_bound,omitempty"`
}

type durableCertificateRequest struct {
	Domain string                     `json:"domain"`
	Email  string                     `json:"email"`
	Actor  string                     `json:"actor"`
	Before certificateLineageSnapshot `json:"before"`
}

type durableWPressRequest struct {
	TempPath     string `json:"temp_path"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	Site         string `json:"site"`
	DBSuffix     string `json:"db_suffix"`
	DBUserSuffix string `json:"db_user_suffix"`
	Password     string `json:"password"`
	SiteURL      string `json:"site_url"`
	TargetPrefix string `json:"target_prefix"`
	Force        bool   `json:"force"`
	Actor        string `json:"actor"`
	TenantID     string `json:"tenant_id,omitempty"`
	TenantBound  bool   `json:"tenant_bound,omitempty"`
}

func (a *App) handleCPMoveJob(ctx context.Context, item Job) ([]byte, error) {
	if item.Kind != "cpmove.restore" || item.State != "running" {
		return nil, errors.New("cpmove restore handler requires an active durable restore job")
	}
	var request durableCPMoveRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode cpmove job payload: %w", err)
	}
	upload, uploadErr := readCPMoveUploadForAcceptedRestore(a.Config.ImportRoot, request.UploadID)
	if safeUser(request.User) == "" || request.Filename == "" || request.Size < 0 || uploadErr != nil || upload.Owner != request.Actor || request.Filename != upload.Filename || request.Size != upload.Size {
		return nil, errors.New("invalid durable cpmove job payload")
	}
	if _, err := a.authorizeBoundDurableSiteJob(request.User, request.Actor, request.TenantID, request.TenantBound, false); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err := verifyCPMoveUpload(upload); err != nil {
		return nil, err
	}
	if err := a.Jobs.CheckNotCancelled(item.ID); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, errors.New("cpmove restore cancelled before execution")
		}
		return nil, err
	}
	removeUpload := false
	defer func() {
		if removeUpload {
			_ = os.Remove(upload.Path)
			_ = os.Remove(cpmoveUploadMetadataPath(a.Config.ImportRoot, request.UploadID))
		}
	}()
	if err := a.checkCPMoveCapacity(upload.ExpandedBytes, upload.DatabaseBytes, request.RestoreDBs, upload.PathObjects); err != nil {
		return nil, err
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, request.User)
	if lockErr != nil {
		return nil, fmt.Errorf("acquire cpmove site lock: %w", lockErr)
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	access, err := a.authorizeBoundDurableSiteJob(request.User, request.Actor, request.TenantID, request.TenantBound, false)
	if err != nil {
		return nil, err
	}
	// Revalidate the approved plan under the site lock, immediately before
	// the first mutation.
	if err := a.revalidateApprovedCPMovePlan(operationCtx, upload, request); err != nil {
		return nil, err
	}
	if err := a.reconcileInterruptedSiteWithLease(operationCtx, request.User, a.siteManager); err != nil {
		return nil, fmt.Errorf("reconcile interrupted cpmove restore: %w", err)
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, request.Actor, "cpmove.restore", request.User, request.Filename)
	if err != nil {
		return nil, err
	}
	// An archive can also restore over an existing site, which keeps its
	// settings.
	if exists, err := a.siteExists(request.User); err != nil {
		intent.Failed(err.Error())
		return nil, fmt.Errorf("inspect site: %w", err)
	} else if !exists {
		if err := a.clearInheritedSiteSettings(operationCtx, access.Site()); err != nil {
			intent.Failed(err.Error())
			return nil, err
		}
	}
	reportStarted := time.Now().UTC()
	a.Metrics.RestoreStarted()
	result, restoreErr := restoreCPMoveArchiveContextWithApp(operationCtx, a.Config, upload.Path, &multipart.FileHeader{Filename: request.Filename, Size: request.Size}, access, request.RestoreDBs, a, a.capacityLedger())
	result.SourceArchive = request.Filename
	result.ArchiveSHA256 = upload.SHA256
	result.ArchiveBytes = upload.Size
	result.ExpandedBytes = upload.ExpandedBytes
	result.StartedAt = reportStarted
	result.FinishedAt = time.Now().UTC()
	result.ReportCreatedAt = result.FinishedAt
	result.DatabaseRestoreRequested = request.RestoreDBs
	a.Metrics.RestoreFinished(restoreErr)
	if restoreErr != nil {
		intent.Failed(restoreErr.Error())
		if reportFile, openErr := os.Open(upload.Path); openErr == nil {
			info, inspectErr := inspectCPMove(reportFile, &multipart.FileHeader{Filename: request.Filename, Size: request.Size}, a.Config.MaxEntries)
			_ = reportFile.Close()
			if inspectErr == nil {
				if !hasMigrationCheckpoint(result, "archive_validation") {
					setMigrationCheckpoint(&result, "archive_validation", "completed", "", "The uploaded archive was re-inspected after the import failed; destination import was not proven complete.")
				}
				if !hasMigrationCheckpoint(result, "rollback_boundary") {
					setMigrationCheckpoint(&result, "rollback_boundary", "not_reached", "", "No durable site transaction checkpoint was returned by the failed import. Inspect host recovery journals before retrying.")
				}
				result.Compatibility = cpmoveCompatibilityChecks(a.Config, info)
				result.DatabaseVersions = assessCPMoveDatabaseVersions(a.Config, info)
				result.DomainMappings = realizedCPMoveDomainMappings(info, result)
				result.MailboxValidation = append([]MigrationMailboxValidation(nil), info.MailboxValidation...)
				result.DNSCutoverChecklist = cpmoveDNSCutoverChecklist(info)
				result.DNSComparisons = cpmoveDNSComparisons(info)
				result.TLSCertificates = append([]MigrationTLSCertificate(nil), info.TLSCertificates...)
				result.Evidence = buildCPMoveMigrationEvidence(info, result, request.RestoreDBs, cpmoveDomainPlan{}, nil)
				for i := range result.Evidence {
					result.Evidence[i].Status = "failed"
					result.Evidence[i].Disposition = MigrationFailed
					if result.Evidence[i].Category == "dns" || result.Evidence[i].Category == "cron_jobs" {
						result.Evidence[i].Disposition = MigrationUnsupported
					}
				}
				result.Rehearsal = &MigrationRehearsal{Status: "skipped", Details: "Application rehearsal did not run because the import did not complete."}
				result.PostMigrationChecks = cpmovePostMigrationChecks(info, result)
				result.ReportCreatedAt = time.Now().UTC()
				result.Components, result.OmittedComponentCount = buildMigrationComponents(info, result, request.RestoreDBs, restoreErr)
			}
		}
		partial, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			return nil, restoreErr
		}
		return partial, restoreErr
	}
	completionDetail := result.StagedAt
	if result.Rehearsal != nil {
		completionDetail += "; application rehearsal=" + result.Rehearsal.Status
	}
	intent.Completed(completionDetail)
	removeUpload = true

	// Invalidate metadata caches after successful site restore
	if a.MetadataCache != nil {
		a.MetadataCache.InvalidateSite(request.User)
	}

	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode cpmove result: %w", err)
	}
	return output, nil
}

func (a *App) handleBackupJob(ctx context.Context, item Job) ([]byte, error) {
	var request durableBackupRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode backup job payload: %w", err)
	}
	if safeUser(request.Site) == "" || request.Actor == "" || (request.Scheduled && request.KeepLast < 1) {
		return nil, errors.New("invalid durable backup job payload")
	}
	if _, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, request.Scheduled); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.Jobs.CheckNotCancelled(item.ID); err != nil {
		return nil, err
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, request.Site)
	if lockErr != nil {
		return nil, fmt.Errorf("acquire backup site lock: %w", lockErr)
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	access, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, request.Scheduled)
	if err != nil {
		return nil, err
	}
	var result BackupResult
	if request.BackupPath != "" {
		root, rootErr := filepath.Abs(a.Config.BackupRoot)
		persisted, pathErr := filepath.Abs(request.BackupPath)
		if rootErr != nil || pathErr != nil || persisted == root || !strings.HasPrefix(persisted, root+string(filepath.Separator)) {
			return nil, errors.New("persisted backup path is outside the backup root")
		}
		// A job recorded before per-site backup directories names the
		// backup's old place directly in the root; the name finds it now.
		candidate, resolveErr := backup.Path(root, filepath.Base(persisted))
		if resolveErr != nil {
			return nil, fmt.Errorf("persisted backup is not reusable: %w", resolveErr)
		}
		manifest, verifyErr := VerifySiteBackupStrict(candidate, a.Config.BackupSigningKey, a.Config.backupDecryptionKeys()...)
		if verifyErr != nil || manifest.Site != request.Site || manifest.ArchiveSHA256 != request.BackupSHA256 || (request.BackupBytes > 0 && manifest.Bytes != request.BackupBytes) {
			if verifyErr == nil {
				verifyErr = errors.New("persisted backup metadata does not match the job")
			}
			return nil, fmt.Errorf("persisted backup is not reusable: %w", verifyErr)
		}
		result = BackupResult{Site: request.Site, Path: candidate, ArchiveSHA256: manifest.ArchiveSHA256, Bytes: manifest.Bytes, Databases: manifest.Databases, CreatedAt: manifest.CreatedAt, VerifiedAt: manifest.VerifiedAt, Consistency: manifest.Consistency, ManifestSigned: manifest.SignatureAlgorithm != "", Encrypted: manifest.Encryption != ""}
	} else {
		result, err = createSiteBackupContext(operationCtx, a.Config, access, request.IncludeDatabases, a.capacityLedger())
		if err != nil {
			TelemetryAudit(a.Config.AuditLog, request.Actor, "site.backup.failed", request.Site, err.Error())
			if request.Scheduled {
				started := request.StartedAt
				if started.IsZero() {
					started = time.Now()
				}
				a.Schedules.recordResult(request.Site, started, err)
			}
			return nil, err
		}
		request.BackupPath, request.BackupSHA256, request.BackupBytes = result.Path, result.ArchiveSHA256, result.Bytes
		if a.Jobs != nil && item.LeaseOwner != "" {
			payload, marshalErr := json.Marshal(request)
			if marshalErr != nil {
				return nil, fmt.Errorf("encode reusable backup state: %w", marshalErr)
			}
			if updateErr := a.Jobs.UpdateClaimPayload(item.ID, item.LeaseToken, payload); updateErr != nil {
				return nil, fmt.Errorf("persist reusable backup state: %w", updateErr)
			}
		}
	}
	if err = a.uploadOffsiteBackup(operationCtx, result); err != nil {
		TelemetryAudit(a.Config.AuditLog, request.Actor, "site.backup.offsite_failed", request.Site, err.Error())
		if request.Scheduled {
			started := request.StartedAt
			if started.IsZero() {
				started = time.Now()
			}
			a.Schedules.recordResult(request.Site, started, err)
		}
		return nil, err
	}
	TelemetryAudit(a.Config.AuditLog, request.Actor, "site.backup.completed", request.Site, result.ArchiveSHA256)
	if request.Scheduled {
		started := request.StartedAt
		if started.IsZero() {
			started = time.Now()
		}
		a.Schedules.recordResult(request.Site, started, nil)
		report, err := pruneSiteBackups(a.Config.BackupRoot, access, request.KeepLast, filepath.Base(result.Path))
		if err != nil {
			TelemetryAudit(a.Config.AuditLog, request.Actor, "backup.retention.failed", request.Site, err.Error())
		} else if report.UnattributedCount > 0 {
			TelemetryAudit(a.Config.AuditLog, request.Actor, "backup.retention.unattributed", request.Site, fmt.Sprintf("%d entries kept; first: %s", report.UnattributedCount, strings.Join(report.Unattributed, ",")))
		}
		a.Schedules.recordRetention(request.Site, report, err)
		a.maybeEnqueueScheduledRehearsal(ctx, request.Site, filepath.Base(result.Path))
	}
	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode backup result: %w", err)
	}
	return output, nil
}

func (a *App) handleCertificateJob(ctx context.Context, item Job) ([]byte, error) {
	var request durableCertificateRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode certificate job payload: %w", err)
	}
	if !domainname.Valid(request.Domain) || request.Email == "" || request.Actor == "" {
		return nil, errors.New("invalid durable certificate job payload")
	}
	lineage, err := certificateLineageState(request.Domain)
	if err != nil || !lineage.sameContent(request.Before) {
		return nil, errors.New("certificate lineage changed after preview and before execution")
	}
	// The root broker admits a certificate issue only under this domain's
	// own fencing lease (rootbroker fencing scope).
	lockedCtx, releaseCertificate, err := a.acquireSiteMutationLockContext(ctx, certificateLockKey(request.Domain))
	if err != nil {
		return nil, fmt.Errorf("acquire certificate lock: %w", err)
	}
	defer releaseCertificate()
	certificateCtx, cancel := context.WithTimeout(lockedCtx, 15*time.Minute)
	defer cancel()
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
	if err != nil {
		return nil, fmt.Errorf("configure certificate broker: %w", err)
	}
	response, err := client.IssueCertificate(certificateCtx, request.Domain, request.Email)
	if err != nil {
		return nil, fmt.Errorf("certificate broker failed: %w", err)
	}
	if !response.OK {
		return nil, fmt.Errorf("certificate helper failed: %s", response.Error)
	}
	lineage, err = certificateLineageState(request.Domain)
	if err != nil || !lineage.Exists || !lineage.HostMatch || !time.Now().Before(lineage.NotAfter) {
		return nil, errors.New("certificate helper completed, but the active lineage did not verify for the requested hostname")
	}
	TelemetryAudit(a.Config.AuditLog, request.Actor, "certificate.issued", request.Domain, "Let's Encrypt certificate requested")
	output, err := json.Marshal(CertificateResult{
		Domain: request.Domain, Status: "verified", VerifiedAt: time.Now().UTC(), LineageSHA256: lineage.SHA256,
		Checks: []string{"Active Certbot lineage exists", "Leaf certificate hostname matches request", "Leaf certificate is not expired"},
	})
	if err != nil {
		return nil, err
	}
	return output, nil
}

func (a *App) handleWPressJob(ctx context.Context, item Job) ([]byte, error) {
	var request durableWPressRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode WordPress job payload: %w", err)
	}
	if err := validateWPressInput(request.Site, request.DBSuffix, request.DBUserSuffix, request.Password, request.TargetPrefix, request.SiteURL); err != nil || request.Actor == "" || request.Size < 0 || len(request.SHA256) != 64 || ensureInside(a.Config.ImportRoot, request.TempPath) != nil {
		if err == nil {
			err = errors.New("invalid WordPress job payload")
		}
		return nil, err
	}
	if _, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, false); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.Jobs.CheckNotCancelled(item.ID); err != nil {
		return nil, err
	}
	if err := verifyWPressUpload(request.TempPath, request.Size, request.SHA256); err != nil {
		return nil, err
	}
	removeStaged := false
	defer func() {
		if removeStaged {
			_ = os.Remove(request.TempPath)
		}
	}()
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, request.Site)
	if lockErr != nil {
		return nil, fmt.Errorf("acquire WordPress site lock: %w", lockErr)
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	access, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, false)
	if err != nil {
		return nil, err
	}
	if err := a.reconcileInterruptedSiteWithLease(operationCtx, request.Site, a.siteManager); err != nil {
		return nil, fmt.Errorf("reconcile interrupted WordPress restore: %w", err)
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, request.Actor, "wordpress.restore", request.Site, "staged WPress archive")
	if err != nil {
		return nil, err
	}
	a.Metrics.RestoreStarted()
	result, restoreErr := RestoreWPressContext(operationCtx, a.Config, request.TempPath, access, request.DBSuffix, request.DBUserSuffix, request.Password, request.SiteURL, request.TargetPrefix, request.Force, a.capacityLedger())
	a.Metrics.RestoreFinished(restoreErr)
	if restoreErr != nil {
		intent.Failed(restoreErr.Error())
		return nil, restoreErr
	}
	detail := fmt.Sprintf("%s; metadata=%t; htaccess=%t", result.StagedAt, result.MetadataApplied, result.HTAccessRestored)
	intent.Completed(detail)
	removeStaged = true
	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode WordPress result: %w", err)
	}
	return output, nil
}

func (a *App) handleDurableJob(ctx context.Context, item Job) ([]byte, error) {
	if a.ResourceBudget != nil {
		workload := durableWorkloadClass(item.Kind)
		if workload != "" {
			if !a.ResourceBudget.AcquireSlotContext(ctx, workload) {
				return nil, ctx.Err()
			}
			defer a.ResourceBudget.ReleaseSlot(workload)
		}
	}
	// A job may act on settings the panel saved after this process started.
	if err := a.refreshSharedState(ctx); err != nil {
		return nil, err
	}
	switch item.Kind {
	case "cpmove.restore":
		return a.handleCPMoveJob(ctx, item)
	case "cpmove.inspect":
		return a.handleCPMoveInspectionJob(ctx, item)
	case "site.backup":
		return a.handleBackupJob(ctx, item)
	case "certificate.issue":
		return a.handleCertificateJob(ctx, item)
	case "wordpress.restore":
		return a.handleWPressJob(ctx, item)
	case "backup.restore":
		return a.handleBackupRestoreJob(ctx, item)
	case "backup.rehearsal":
		return a.handleBackupRehearsalJob(ctx, item)
	case "cloud.action":
		return a.handleCloudJob(ctx, item)
	case "node.deployment":
		return a.handleNodeDeploymentJob(ctx, item)
	case "site.terminate":
		return a.handleSiteTermination(ctx, item)
	case siteSuspendJobKind:
		return a.handleSiteSuspendJob(ctx, item)
	case siteResumeJobKind:
		return a.handleSiteResumeJob(ctx, item)
	case "migration.analysis":
		return a.handleMigrationAnalysisJob(&item)
	case "archive.inspect":
		return a.handleArchiveInspectionJob(ctx, &item)
	case "archive.import":
		return a.handleArchiveImportJob(ctx, &item)
	case "site.create":
		return a.handleSiteCreation(ctx, item)
	case siteOperationKind:
		return a.handleSiteOperationJob(ctx, item)
	case auditCheckpointJobKind:
		return a.handleAuditCheckpointJob(ctx, item)
	default:
		return nil, fmt.Errorf("no durable worker handler for job kind %q", item.Kind)
	}
}

func durableWorkloadClass(kind string) string {
	switch kind {
	case "cpmove.restore", "wordpress.restore", "backup.restore", "backup.rehearsal":
		return "restore"
	case "site.backup":
		return "backup"
	case "cpmove.inspect", "archive.inspect", "archive.import", "migration.analysis", "site.create":
		return "extract"
	case "cloud.action", "certificate.issue", "node.deployment", siteOperationKind, auditCheckpointJobKind:
		return "build"
	case "site.terminate":
		return "db_restore"
	default:
		return ""
	}
}
