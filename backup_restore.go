package stepanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/backup"
	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/recovery"
	"github.com/cyberducttape/StePanel/internal/state"
)

// Type aliases for backward compatibility
type RestoreToStagingRequest = backup.RestoreToStagingRequest
type BackupRestoreResult = backup.BackupRestoreResult
type DurableBackupRestoreRequest = backup.DurableBackupRestoreRequest

// Lowercase alias for backward compatibility with existing code
type durableBackupRestoreRequest = backup.DurableBackupRestoreRequest

type durableBackupRehearsalRequest struct {
	Site        string `json:"site"`
	Backup      string `json:"backup"`
	Actor       string `json:"actor"`
	TenantID    string `json:"tenant_id,omitempty"`
	TenantBound bool   `json:"tenant_bound,omitempty"`
	// Scheduled rehearsals run as the scheduler after a scheduled backup;
	// they are authorized like scheduled backups, not as a user.
	Scheduled bool `json:"scheduled,omitempty"`
}

type backupRehearsalResult struct {
	Site             string           `json:"site"`
	Backup           string           `json:"backup"`
	Consistency      string           `json:"consistency"`
	EntriesVerified  int              `json:"entries_verified"`
	FilesExtracted   int              `json:"files_extracted"`
	BytesExtracted   int64            `json:"bytes_extracted"`
	DatabasesChecked []string         `json:"databases_checked,omitempty"`
	CompletedAt      time.Time        `json:"completed_at"`
	DurationMS       int64            `json:"duration_ms"`
	Phases           []recovery.Phase `json:"phases,omitempty"`
	// ApplicationProof is the built-in WordPress proof, when it ran.
	ApplicationProof *wordpressProofResult `json:"application_proof,omitempty"`
	// ApplicationProofSkipped explains why the rehearsal stayed at archive
	// level when no application proof ran.
	ApplicationProofSkipped string `json:"application_proof_skipped,omitempty"`
}

func (a *App) enqueueBackupRestoreJob(request durableBackupRestoreRequest, operationKey string) (Job, error) {
	if !request.TenantBound {
		tenantID, bound, err := a.durableTenantBinding(request.Site)
		if err != nil {
			return Job{}, err
		}
		request.TenantID, request.TenantBound = tenantID, bound
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return Job{}, err
	}
	job, _, err := a.Jobs.EnqueueIdempotent("backup.restore", request.Site, operationKey, payload, 2)
	return job, err
}

func (a *App) handleBackupRestoreJob(ctx context.Context, item Job) ([]byte, error) {
	var request durableBackupRestoreRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode backup restore job payload: %w", err)
	}
	if safeUser(request.Site) == "" || !backup.ValidName(request.Backup) || request.Actor == "" {
		return nil, errors.New("invalid durable backup restore payload")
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
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, request.Site)
	if lockErr != nil {
		return nil, fmt.Errorf("acquire durable site lock: %w", lockErr)
	}
	defer releaseUnlock()
	access, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, false)
	if err != nil {
		return nil, err
	}
	if err := a.reconcileInterruptedSiteWithLease(operationCtx, request.Site, a.siteManager); err != nil {
		return nil, fmt.Errorf("reconcile interrupted backup restore: %w", err)
	}
	// Restoring replaces live site content: Class A. A retried job records a
	// fresh intent for each attempt.
	intent, err := BeginSecurityAudit(a.Config.AuditLog, request.Actor, "backup."+request.Mode, request.Site, request.Backup)
	if err != nil {
		return nil, err
	}
	var result BackupRestoreResult
	var restoreErr error
	switch request.Mode {
	case "files":
		result, restoreErr = backupRestoreFiles(operationCtx, a.Config, request.Backup, access)
	case "database":
		var safety BackupResult
		var previous *databaseRestoreMarker
		previous, restoreErr = interruptedDatabaseRestore(a.Config.RecoveryRoot, item.ID, request)
		if restoreErr == nil {
			safety, restoreErr = databaseRestoreSafetyBackup(operationCtx, a.Config, access, previous, a.capacityLedger())
		}
		if restoreErr == nil {
			result, restoreErr = restoreManagedDatabase(operationCtx, a.Config, request.Backup, request.Site, request.Database, markDatabaseRestoreStarted(a.Config.RecoveryRoot, item.ID, request, safety), a.capacityLedger())
			result.SafetyBackup = safety.Path
			restoreErr = annotateDatabaseRestoreFailure(restoreErr, safety)
		}
	case "offsite-files":
		var root string
		var cleanup func()
		root, cleanup, restoreErr = downloadOffsiteBackupWithLedgerContext(operationCtx, a.Config, request.Site, request.Backup, a.capacityLedger())
		if restoreErr == nil {
			defer cleanup()
			result, restoreErr = backupRestoreFiles(operationCtx, a.Config.withDownloadedBackup(root), request.Backup, access)
		}
	case "offsite-database":
		var root string
		var cleanup func()
		var previous *databaseRestoreMarker
		previous, restoreErr = interruptedDatabaseRestore(a.Config.RecoveryRoot, item.ID, request)
		if restoreErr == nil {
			root, cleanup, restoreErr = downloadOffsiteBackupWithLedgerContext(operationCtx, a.Config, request.Site, request.Backup, a.capacityLedger())
		}
		if restoreErr == nil {
			defer cleanup()
			var safety BackupResult
			safety, restoreErr = databaseRestoreSafetyBackup(operationCtx, a.Config, access, previous, a.capacityLedger())
			if restoreErr == nil {
				result, restoreErr = restoreManagedDatabase(operationCtx, a.Config.withDownloadedBackup(root), request.Backup, request.Site, request.Database, markDatabaseRestoreStarted(a.Config.RecoveryRoot, item.ID, request, safety), a.capacityLedger())
				result.SafetyBackup = safety.Path
				restoreErr = annotateDatabaseRestoreFailure(restoreErr, safety)
			}
		}
	default:
		restoreErr = errors.New("unsupported backup restore mode")
	}
	if restoreErr != nil {
		intent.Failed(restoreErr.Error())
		return nil, restoreErr
	}
	intent.Completed(request.Backup)
	if request.Mode == "database" || request.Mode == "offsite-database" {
		if err := clearDatabaseRestoreMarker(a.Config.RecoveryRoot, item.ID); err != nil {
			log.Printf("database restore %s completed but its in-progress marker remains: %v", item.ID, err)
		}
	}
	if strings.HasPrefix(request.Mode, "offsite-") {
		a.recordOffsiteRestoreEvidence(request.Site, request.Backup, &result)
	}
	output, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return output, nil
}

// databaseRestoreMarker records that a job began restoring a dump and which
// pre-restore safety backup it took. It is written before the load and
// removed only when the job completes. The database helper loads into a
// shadow database and swaps it in, finishing an interrupted swap before any
// later dump or restore of that database, so the live database is always
// either the pre-restore state or the restored one. A re-run cannot tell
// which, so it reuses this safety backup instead of taking a new one that
// might already hold the restored data.
type databaseRestoreMarker struct {
	JobID        string    `json:"job_id"`
	Site         string    `json:"site"`
	Database     string    `json:"database"`
	SafetyBackup string    `json:"safety_backup"`
	StartedAt    time.Time `json:"started_at"`
}

var databaseRestoreJobIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

const maxDatabaseRestoreMarkerBytes = 1 << 20

func databaseRestoreMarkerPath(recoveryRoot, jobID string) (string, error) {
	if strings.TrimSpace(recoveryRoot) == "" || !databaseRestoreJobIDPattern.MatchString(jobID) || strings.Contains(jobID, "..") {
		return "", errors.New("database restore marker requires a recovery root and a valid job ID")
	}
	return safePath(recoveryRoot, "database-restore-"+jobID+".json")
}

// interruptedDatabaseRestore returns the marker an earlier attempt of this
// job left, or nil for a first attempt. A marker that cannot be read or that
// names another site, database or safety backup stops the job: retrying
// without the original safety backup could lose the pre-restore state.
func interruptedDatabaseRestore(recoveryRoot, jobID string, request durableBackupRestoreRequest) (*databaseRestoreMarker, error) {
	path, err := databaseRestoreMarkerPath(recoveryRoot, jobID)
	if err != nil {
		return nil, err
	}
	data, err := readStateFile(path, maxDatabaseRestoreMarkerBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		if errors.Is(err, errStateFileTooLarge) {
			return nil, doNotRetry(fmt.Errorf("an earlier attempt of this restore left an oversized marker, so its pre-restore safety backup is unknown: %w", err))
		}
		return nil, fmt.Errorf("read database restore marker: %w", err)
	}
	var marker databaseRestoreMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		return nil, doNotRetry(fmt.Errorf("an earlier attempt of this restore was interrupted and its marker %s is unreadable, so its pre-restore safety backup is unknown: %w", filepath.Base(path), err))
	}
	if marker.Site != request.Site || marker.Database != request.Database || !backup.ValidName(marker.SafetyBackup) {
		return nil, doNotRetry(fmt.Errorf("an earlier attempt of this restore was interrupted and its marker %s does not match the job", filepath.Base(path)))
	}
	return &marker, nil
}

// databaseRestoreSafetyBackup takes the pre-restore safety backup, or on a
// re-run verifies and reuses the one the interrupted attempt took.
func databaseRestoreSafetyBackup(ctx context.Context, cfg Config, access SiteCapability, previous *databaseRestoreMarker, ledger *capacityLedger) (BackupResult, error) {
	if previous == nil {
		return createSiteBackupContext(ctx, cfg, access, true, ledger)
	}
	path, err := cfg.backupDirectory(previous.SafetyBackup)
	if err != nil {
		return BackupResult{}, doNotRetry(fmt.Errorf("an earlier attempt of this restore was interrupted and its safety backup name is invalid: %w", err))
	}
	if _, err := VerifySiteBackupStrict(path, cfg.BackupSigningKey, cfg.backupDecryptionKeys()...); err != nil {
		return BackupResult{}, doNotRetry(fmt.Errorf("an earlier attempt of this restore was interrupted and its pre-restore safety backup %s does not verify: %w", previous.SafetyBackup, err))
	}
	log.Printf("database restore %s resumes an interrupted attempt and reuses pre-restore safety backup %s", previous.JobID, previous.SafetyBackup)
	return BackupResult{Path: path}, nil
}

func markDatabaseRestoreStarted(recoveryRoot, jobID string, request durableBackupRestoreRequest, safety BackupResult) func() error {
	return func() error {
		path, err := databaseRestoreMarkerPath(recoveryRoot, jobID)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(recoveryRoot, 0700); err != nil {
			return fmt.Errorf("prepare database restore marker root: %w", err)
		}
		data, err := json.Marshal(databaseRestoreMarker{JobID: jobID, Site: request.Site, Database: request.Database, SafetyBackup: filepath.Base(safety.Path), StartedAt: time.Now().UTC()})
		if err != nil {
			return err
		}
		if err := writeAtomic(path, append(data, '\n'), 0600); err != nil {
			return fmt.Errorf("record database restore start: %w", err)
		}
		return nil
	}
}

func clearDatabaseRestoreMarker(recoveryRoot, jobID string) error {
	path, err := databaseRestoreMarkerPath(recoveryRoot, jobID)
	if err != nil {
		return err
	}
	if err := state.RemoveDurable(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// annotateDatabaseRestoreFailure keeps the recovery artifact discoverable
// when the subsequent in-place database import fails. The full filesystem
// path is intentionally omitted because job errors can be visible to a site
// operator; the backup identifier is enough to locate it in the authorized
// backup listing.
func annotateDatabaseRestoreFailure(restoreErr error, safety BackupResult) error {
	if restoreErr == nil || safety.Path == "" {
		return restoreErr
	}
	return fmt.Errorf("%w; pre-restore safety backup was retained as %s", restoreErr, filepath.Base(safety.Path))
}

// handleBackupRehearsalJob verifies and extracts a backup into a disposable
// directory. It deliberately does not activate a site or run a database
// engine, making it safe to schedule as a recurring recovery check. Every
// attempt that reaches the backup is recorded in the recovery store with its
// timing and recovery.LevelArchive, so the site's recovery status reflects
// failures as well as passes.
func (a *App) handleBackupRehearsalJob(ctx context.Context, item Job) ([]byte, error) {
	var request durableBackupRehearsalRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode backup rehearsal job payload: %w", err)
	}
	if safeUser(request.Site) == "" || !backup.ValidName(request.Backup) || strings.TrimSpace(request.Actor) == "" {
		return nil, errors.New("invalid backup rehearsal payload")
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
	trigger := recovery.TriggerManual
	if request.Scheduled {
		trigger = recovery.TriggerScheduled
	}
	run := &rehearsalRun{record: recovery.Rehearsal{Site: request.Site, Backup: request.Backup, Trigger: trigger, Level: recovery.LevelArchive, StartedAt: time.Now().UTC()}}
	result, err := a.rehearseBackupArchive(ctx, request, run)
	if err != nil && ctx.Err() != nil {
		// Shutdown or cancellation says nothing about the backup.
		return nil, err
	}
	run.record.FinishedAt = time.Now().UTC()
	run.record.DurationMS = run.record.FinishedAt.Sub(run.record.StartedAt).Milliseconds()
	if err != nil {
		run.record.Outcome = recovery.OutcomeFailed
		run.record.Error = err.Error()
	} else {
		run.record.Outcome = recovery.OutcomePassed
	}
	if a.Recovery != nil {
		if recordErr := a.Recovery.Record(context.WithoutCancel(ctx), run.record); recordErr != nil {
			if err != nil {
				return nil, fmt.Errorf("%w (recording the failed rehearsal also failed: %v)", err, recordErr)
			}
			// Do not report a pass that the recovery status cannot show.
			return nil, fmt.Errorf("rehearsal passed but could not be recorded: %w", recordErr)
		}
	}
	if err != nil {
		TelemetryAudit(a.Config.AuditLog, request.Actor, "backup.rehearsal.failed", request.Site, request.Backup)
		return nil, err
	}
	result.DurationMS = run.record.DurationMS
	result.Phases = run.record.Phases
	TelemetryAudit(a.Config.AuditLog, request.Actor, "backup.rehearsal.completed", request.Site, request.Backup)
	return json.Marshal(result)
}

// rehearsalRun accumulates the timed phases of one rehearsal.
type rehearsalRun struct {
	record     recovery.Rehearsal
	phaseStart time.Time
}

func (r *rehearsalRun) begin() { r.phaseStart = time.Now() }

func (r *rehearsalRun) end(name string) {
	r.record.Phases = append(r.record.Phases, recovery.Phase{Name: name, DurationMS: time.Since(r.phaseStart).Milliseconds()})
}

func backupRehearsalExpandedBytes(manifest BackupManifest) (uint64, error) {
	const maxInt64 = uint64(^uint64(0) >> 1)
	var total uint64
	for _, entry := range manifest.Entries {
		if entry.Size < 0 || uint64(entry.Size) > maxInt64-total {
			return 0, errors.New("backup rehearsal expanded size is invalid or exceeds the supported limit")
		}
		total += uint64(entry.Size)
	}
	return total, nil
}

func (a *App) rehearseBackupArchive(operationCtx context.Context, request durableBackupRehearsalRequest, run *rehearsalRun) (backupRehearsalResult, error) {
	// The backup directory is published atomically and is immutable after
	// publication, so a rehearsal does not need to serialize with live-site
	// mutations. Avoiding the mutation lock keeps this read-only check from
	// delaying customer restores or deployments.
	backupRoot, err := a.Config.backupDirectory(request.Backup)
	if err != nil {
		return backupRehearsalResult{}, err
	}
	run.begin()
	manifest, err := VerifySiteBackupStrict(backupRoot, a.Config.BackupSigningKey, a.Config.backupDecryptionKeys()...)
	if err != nil {
		return backupRehearsalResult{}, fmt.Errorf("verify backup: %w", err)
	}
	if manifest.Site != request.Site {
		return backupRehearsalResult{}, errors.New("backup does not belong to site")
	}
	run.end("verify")
	run.record.BackupCreatedAt = manifest.CreatedAt
	run.record.Encrypted = manifest.Encryption != ""
	if err := os.MkdirAll(a.Config.ImportRoot, 0700); err != nil {
		return backupRehearsalResult{}, fmt.Errorf("create rehearsal root: %w", err)
	}
	expandedBytes, err := backupRehearsalExpandedBytes(manifest)
	if err != nil {
		return backupRehearsalResult{}, err
	}
	// Admission accounts for the full extracted tree and all concurrent holds,
	// not just the operator's free-space reserve. Keep the reservation until
	// extraction and validation have removed the staging tree.
	reservation, err := a.capacityLedger().reserve(a.Config, "backup-rehearsal", a.Config.ImportRoot, []capacityDemand{{Path: a.Config.ImportRoot, Bytes: expandedBytes}})
	if err != nil {
		return backupRehearsalResult{}, fmt.Errorf("admit backup rehearsal extraction: %w", err)
	}
	defer reservation.release()
	stage, stageLock, err := createImportStage(a.Config.ImportRoot, "backup-rehearsal-")
	if err != nil {
		return backupRehearsalResult{}, err
	}
	defer removeImportStage(stage, stageLock)
	archivePath, err := safePath(backupRoot, manifest.Archive)
	if err != nil {
		return backupRehearsalResult{}, err
	}
	run.begin()
	if err := extractBackupArchiveContext(operationCtx, archivePath, stage, a.Config.backupDecryptionKeys(), manifest); err != nil {
		return backupRehearsalResult{}, fmt.Errorf("extract verified backup: %w", err)
	}
	run.end("extract")
	run.begin()
	source, err := safePath(stage, "site", "public")
	if err != nil {
		return backupRehearsalResult{}, fmt.Errorf("invalid backup layout: %w", err)
	}
	info, err := os.Stat(source)
	if err != nil {
		return backupRehearsalResult{}, fmt.Errorf("inspect extracted backup site files: %w", err)
	}
	if !info.IsDir() {
		return backupRehearsalResult{}, errors.New("backup site files are not a directory")
	}
	result := backupRehearsalResult{Site: request.Site, Backup: request.Backup, Consistency: manifest.Consistency, EntriesVerified: len(manifest.Entries), DatabasesChecked: append([]string(nil), manifest.Databases...), CompletedAt: time.Now().UTC()}
	err = filepath.WalkDir(stage, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := operationCtx.Err(); err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("backup rehearsal found symlink %q", strings.TrimPrefix(path, stage+string(filepath.Separator)))
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup rehearsal found non-regular file %q", path)
		}
		result.FilesExtracted++
		result.BytesExtracted += info.Size()
		return nil
	})
	if err != nil {
		return backupRehearsalResult{}, fmt.Errorf("validate extracted backup: %w", err)
	}
	for _, database := range manifest.Databases {
		path, err := safePath(stage, "databases", database+".dump")
		if err != nil {
			return backupRehearsalResult{}, err
		}
		info, err := os.Stat(path)
		if err != nil {
			return backupRehearsalResult{}, fmt.Errorf("inspect database dump %q: %w", database, err)
		}
		if !info.Mode().IsRegular() {
			return backupRehearsalResult{}, fmt.Errorf("database dump %q is not a regular file", database)
		}
	}
	run.end("validate")
	if command := strings.TrimSpace(a.Config.RecoveryProofCommand); command != "" {
		run.record.ApplicationProofAttempted = true
		run.begin()
		proofCtx, cancel := context.WithTimeout(operationCtx, 15*time.Minute)
		proofErr := runRecoveryProofCommand(proofCtx, command, request.Site, stage)
		cancel()
		if proofErr != nil {
			return backupRehearsalResult{}, fmt.Errorf("application recovery proof failed: %w", proofErr)
		}
		run.end("application-proof")
		run.record.Level = recovery.LevelApplication
	} else if wordpressProofEnabled(a.Config, request.Scheduled) {
		run.begin()
		proof, proofErr := a.proveWordPressRestore(operationCtx, stage, manifest.Databases)
		switch {
		case errors.Is(proofErr, errRecoveryProofUnsupported):
			result.ApplicationProofSkipped = proofErr.Error()
		case proofErr != nil:
			run.record.ApplicationProofAttempted = true
			return backupRehearsalResult{}, fmt.Errorf("WordPress application recovery proof failed: %w", proofErr)
		default:
			run.end("application-proof")
			run.record.ApplicationProofAttempted = true
			run.record.Level = recovery.LevelApplication
			result.ApplicationProof = &proof
			run.record.SyntheticTransactionPassed = proof.SyntheticTransactionPassed
			run.record.TransactionChannel = proof.TransactionChannel
			run.record.TLSHandshakeVerified = proof.TLSHandshakeVerified
		}
	} else {
		result.ApplicationProofSkipped = "no application proof is configured for this rehearsal"
	}
	run.record.FilesRestored = result.FilesExtracted
	run.record.BytesRestored = result.BytesExtracted
	run.record.Databases = result.DatabasesChecked
	return result, nil
}

func (a *App) backupRehearse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var input durableBackupRehearsalRequest
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(input.Site)
	input.Backup = strings.TrimSpace(input.Backup)
	if input.Site == "" || !backup.ValidName(input.Backup) {
		http.Error(w, "invalid backup", http.StatusUnprocessableEntity)
		return
	}
	access, ok := a.requireSiteAccess(w, r, input.Site, "site is not assigned to this account", http.StatusForbidden)
	if !ok {
		return
	}
	if !a.requireCustomerScope(w, r, "backup:restore") {
		return
	}
	backupRoot, err := a.Config.backupDirectory(input.Backup)
	if err != nil {
		http.Error(w, "invalid backup", http.StatusUnprocessableEntity)
		return
	}
	if claimedBackupSite(backupRoot) != input.Site {
		http.Error(w, "backup verification failed", http.StatusUnprocessableEntity)
		return
	}
	manifest, err := VerifySiteBackupStrict(backupRoot, a.Config.BackupSigningKey, a.Config.backupDecryptionKeys()...)
	if err != nil || manifest.Site != input.Site {
		http.Error(w, "backup verification failed", http.StatusUnprocessableEntity)
		return
	}
	input.Actor = a.Auth.UsernameForRequest(r)
	input.TenantID = access.TenantID()
	input.TenantBound = a.Accounts != nil
	payload, err := json.Marshal(input)
	if err != nil {
		http.Error(w, "could not encode rehearsal job", http.StatusInternalServerError)
		return
	}
	operationKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if operationKey != "" && !validJobOperationKey(operationKey) {
		http.Error(w, "invalid idempotency key", http.StatusUnprocessableEntity)
		return
	}
	job, _, err := a.Jobs.EnqueueIdempotent("backup.rehearsal", input.Site, operationKey, payload, 2)
	if err != nil {
		writeJobEnqueueError(w, err, "could not persist rehearsal job")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": filepath.Join("/api/jobs", job.ID), "kind": "backup.rehearsal"})
}

// backupVerify performs the same archive and manifest checks used before a
// restore, without extracting or changing host state.
func (a *App) backupVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var input struct {
		Backup string `json:"backup"`
		Site   string `json:"site"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(input.Site)
	input.Backup = strings.TrimSpace(input.Backup)
	if input.Site == "" || !backup.ValidName(input.Backup) {
		http.Error(w, "invalid backup", http.StatusUnprocessableEntity)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, input.Site, "invalid backup", http.StatusUnprocessableEntity); !ok {
		return
	}
	if !a.requireCustomerScope(w, r, "backup:read") {
		return
	}
	path, err := a.Config.backupDirectory(input.Backup)
	if err != nil {
		http.Error(w, "invalid backup", http.StatusUnprocessableEntity)
		return
	}
	if claimedBackupSite(path) != input.Site {
		http.Error(w, "backup verification failed", http.StatusUnprocessableEntity)
		return
	}
	manifest, err := VerifySiteBackupStrict(path, a.Config.BackupSigningKey, a.Config.backupDecryptionKeys()...)
	if err != nil {
		http.Error(w, "backup verification failed", http.StatusUnprocessableEntity)
		return
	}
	if manifest.Site != input.Site {
		http.Error(w, "backup does not belong to site", http.StatusForbidden)
		return
	}
	TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "backup.verify", input.Site, input.Backup)
	writeJSON(w, http.StatusOK, map[string]any{"verified": true, "backup": input.Backup, "site": manifest.Site, "consistency": manifest.Consistency, "filesystem_consistency": manifest.FilesystemConsistency, "database_consistency": manifest.DatabaseConsistency, "application_consistency": manifest.ApplicationConsistency, "web_requests_quiesced": manifest.WebRequestsQuiesced, "archive_verified": manifest.ArchiveVerified, "database_dump_verified": manifest.DatabaseDumpVerified, "application_quiesced": manifest.ApplicationQuiesced, "filesystem_snapshot": manifest.FilesystemSnapshot, "manifest_signed": manifest.SignatureAlgorithm != ""})
}

// restoreToStagingBodyLimit bounds both restore-to-staging request bodies.
const restoreToStagingBodyLimit = 4096

func (a *App) backupRestoreToStaging(w http.ResponseWriter, r *http.Request) {
	a.serveRestoreToStaging(w, r, a.restoreLocalBackupToStaging)
}

func (a *App) backupRestoreOffsiteToStaging(w http.ResponseWriter, r *http.Request) {
	a.serveRestoreToStaging(w, r, a.restoreOffsiteBackupToStaging)
}

type restoreToStagingService func(context.Context, siteRequester, RestoreToStagingRequest) (map[string]any, error)

func (a *App) serveRestoreToStaging(w http.ResponseWriter, r *http.Request, service restoreToStagingService) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", 403)
		return
	}
	var input RestoreToStagingRequest
	if e := decodeJSON(w, r, restoreToStagingBodyLimit, &input); e != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	result, err := service(r.Context(), httpSiteRequester{a, r}, input)
	if err != nil {
		writeSiteOperationError(w, r, err)
		return
	}
	writeJSON(w, 202, result)
}

func validateRestoreToStagingPayload(body []byte) error {
	var input RestoreToStagingRequest
	if err := decodeOperationBody(body, restoreToStagingBodyLimit, &input); err != nil {
		return errors.New("invalid JSON")
	}
	return nil
}

// executeRestoreToStagingCommand runs a queued local restore into a staging
// site; executeOffsiteRestoreToStagingCommand downloads the offsite copy
// first. The services repeat every ownership and scope check.
func executeRestoreToStagingCommand(a *App, ctx context.Context, command siteOperationCommand, principal siteOperationPrincipal) ([]byte, error) {
	return executeRestoreToStaging(a, ctx, command, principal, a.restoreLocalBackupToStaging)
}

func executeOffsiteRestoreToStagingCommand(a *App, ctx context.Context, command siteOperationCommand, principal siteOperationPrincipal) ([]byte, error) {
	return executeRestoreToStaging(a, ctx, command, principal, a.restoreOffsiteBackupToStaging)
}

func executeRestoreToStaging(a *App, ctx context.Context, command siteOperationCommand, principal siteOperationPrincipal, service restoreToStagingService) ([]byte, error) {
	var input RestoreToStagingRequest
	if err := decodeOperationBody(command.Body, restoreToStagingBodyLimit, &input); err != nil || safeUser(input.Site) != command.Site {
		return nil, errors.New("invalid restore-to-staging command")
	}
	return siteOperationResult(service(ctx, durableSiteRequester{a: a, principal: principal, operation: command.Operation}, input))
}

// restoreLocalBackupToStaging restores a local backup into a new staging site.
func (a *App) restoreLocalBackupToStaging(ctx context.Context, req siteRequester, input RestoreToStagingRequest) (map[string]any, error) {
	input.Site = safeUser(input.Site)
	input.Backup = strings.TrimSpace(input.Backup)
	input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
	directory, err := a.Config.backupDirectory(input.Backup)
	if !backup.ValidName(input.Backup) || err != nil {
		return nil, operationFailure(422, "invalid backup")
	}
	return a.restoreBackupToStaging(ctx, req, input, directory)
}

// restoreOffsiteBackupToStaging downloads an offsite backup of a site the
// requester may access and restores it into a new staging site.
func (a *App) restoreOffsiteBackupToStaging(ctx context.Context, req siteRequester, input RestoreToStagingRequest) (map[string]any, error) {
	input.SourceSite = safeUser(input.SourceSite)
	input.Site = safeUser(input.Site)
	input.Backup = strings.TrimSpace(input.Backup)
	input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
	if input.SourceSite == "" || !backup.ValidName(input.Backup) {
		return nil, operationFailure(http.StatusForbidden, "invalid or inaccessible source site")
	}
	if _, ok := req.siteAccess(input.SourceSite); !ok {
		return nil, operationFailure(http.StatusForbidden, "invalid or inaccessible source site")
	}
	if !req.customerScope("backup:restore") {
		return nil, operationFailure(http.StatusForbidden, "API token lacks the backup:restore scope")
	}
	root, cleanup, err := downloadOffsiteBackupWithLedgerContext(ctx, a.Config, input.SourceSite, input.Backup, a.capacityLedger())
	if err != nil {
		return nil, operationFailure(http.StatusBadGateway, "could not download offsite backup: "+err.Error())
	}
	defer cleanup()
	return a.restoreBackupToStaging(ctx, req, input, root)
}

// restoreBackupToStaging verifies a backup and restores it into a new
// staging site. Both restore-to-staging services end here.
func (a *App) restoreBackupToStaging(ctx context.Context, req siteRequester, input RestoreToStagingRequest, backup string) (map[string]any, error) {
	// Re-validate here as well as at the HTTP entry points. This helper is also
	// called by the offsite restore path, and keeping the validation adjacent to
	// the path construction makes the path-safety invariant explicit.
	if !validSiteName(input.Site) || input.Backup == "." || input.Backup == "" || !domainname.Valid(input.Domain) {
		return nil, operationFailure(422, "invalid restore destination")
	}
	access, ok := req.siteAccess(input.Site)
	if !ok {
		return nil, operationFailure(422, "invalid restore destination")
	}
	if !req.customerScope("backup:restore") {
		return nil, operationFailure(http.StatusForbidden, "API token lacks the backup:restore scope")
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, input.Site)
	if lockErr != nil {
		return nil, operationFailure(http.StatusConflict, "site restore is busy")
	}
	defer releaseUnlock()
	if claimed := claimedBackupSite(backup); claimed == "" || !req.canAccess(claimed) {
		return nil, operationFailure(422, "backup verification failed")
	}
	manifest, e := VerifySiteBackupStrict(backup, a.Config.BackupSigningKey, a.Config.backupDecryptionKeys()...)
	if e != nil {
		return nil, operationFailure(422, "backup verification failed")
	}
	if _, ok := req.siteAccess(manifest.Site); !ok {
		return nil, operationFailure(http.StatusForbidden, "backup source site is not assigned to this account")
	}
	// Validate database restore parameters (if provided)
	input.Database = strings.ToLower(strings.TrimSpace(input.Database))
	input.TargetDatabase = strings.ToLower(strings.TrimSpace(input.TargetDatabase))
	input.TargetUser = strings.ToLower(strings.TrimSpace(input.TargetUser))

	dbValidationErrors := ValidateRestoreDatabaseInput(a.Config, RestoreDatabaseInput{
		Database:       input.Database,
		TargetDatabase: input.TargetDatabase,
		TargetUser:     input.TargetUser,
		TargetPassword: input.TargetPassword,
	}, manifest)
	if len(dbValidationErrors) > 0 {
		return nil, operationFailure(http.StatusUnprocessableEntity, strings.Join(dbValidationErrors, "; "))
	}

	// Determine if database restoration is requested
	hasDatabase := input.Database != "" && input.TargetDatabase != "" && input.TargetUser != "" && input.TargetPassword != ""
	dest, e := siteDocRoot(a.Config, input.Site)
	if e != nil {
		return nil, operationFailure(422, "invalid destination")
	}
	// dest is produced by safePath, which rejects absolute/traversal components
	// and symlinked path components beneath the configured web root; input.Site
	// is also constrained by validSiteName above.
	if _, e = os.Stat(dest); e == nil {
		return nil, operationFailure(409, "staging destination already exists")
	}
	if e = a.clearInheritedSiteSettings(operationCtx, access.Site()); e != nil {
		return nil, operationFailure(http.StatusServiceUnavailable, "could not clear settings left by an earlier site with this name")
	}
	if e = os.MkdirAll(a.Config.ImportRoot, 0700); e != nil {
		return nil, operationFailure(500, "could not prepare restore staging")
	}
	stage, stageLock, e := createImportStage(a.Config.ImportRoot, "backup-restore-")
	if e != nil {
		return nil, operationFailure(500, "could not prepare restore staging")
	}
	defer removeImportStage(stage, stageLock)
	archivePath, archiveErr := safePath(backup, manifest.Archive)
	if archiveErr != nil {
		return nil, operationFailure(422, "invalid verified backup path")
	}
	if e = extractBackupArchiveContext(operationCtx, archivePath, stage, a.Config.backupDecryptionKeys(), manifest); e != nil {
		return nil, operationFailure(502, "could not extract verified backup")
	}
	source, e := safePath(stage, "site", "public")
	if e != nil {
		return nil, operationFailure(422, "invalid backup layout")
	}
	info, statErr := os.Stat(source)
	if statErr != nil {
		return nil, operationFailure(http.StatusUnprocessableEntity, "could not inspect backup site files: "+statErr.Error())
	}
	if !info.IsDir() {
		return nil, operationFailure(http.StatusUnprocessableEntity, "backup site files are not a directory")
	}
	managerStage, managerStageOwner, stageErr := createSiteManagerStaging(operationCtx, a.Config, input.Site, ".stepanel-backup-restore-")
	if stageErr != nil {
		return nil, operationFailure(503, "could not create lifecycle staging tree")
	}
	defer func() {
		if err := releaseSiteManagerStagingLease(a.Config, managerStage, managerStageOwner); err != nil {
			log.Printf("release backup staging-restore lease for %s: %v", input.Site, err)
		}
	}()
	var txn *SiteTransaction
	managerActivated := false
	defer func() {
		if !managerActivated {
			if discardErr := a.discardSiteStaging(context.Background(), managerStage); discardErr != nil {
				a.markStagingRestoreRecoveryRequired("staging_restore_files", discardErr, "staging filesystem cleanup failed; startup reconciliation is required", txn)
			}
		}
	}()
	txn, e = beginManagedSiteTransaction(operationCtx, a.Config, dest, "backup.restore-to-staging", access)
	if e != nil {
		return nil, operationFailure(503, "could not journal restore")
	}
	committed := false
	defer func() {
		if !committed {
			var compensationErrors []error
			routeCleanupCtx, cancelRouteCleanup := context.WithTimeout(context.WithoutCancel(operationCtx), helperConfigMutationTimeout)
			if routeErr := txn.cleanupRoutes(routeCleanupCtx, a.Config); routeErr != nil {
				log.Printf("staging route cleanup failed for %s: %v", input.Site, routeErr)
				cancelRouteCleanup()
				a.markStagingRestoreRecoveryRequired("staging_restore_compensation", fmt.Errorf("route cleanup: %w", routeErr), "staging route could not be removed; site state retained for operator reconciliation", txn)
				return
			}
			cancelRouteCleanup()
			if rollbackErr := txn.Rollback(); rollbackErr != nil {
				log.Printf("backup staging rollback failed for transaction %s: %v", txn.ID, rollbackErr)
				compensationErrors = append(compensationErrors, fmt.Errorf("restore journal rollback: %w", rollbackErr))
			}
			// The staging site did not exist before this restore: remove the
			// identity and PHP-FPM pool "prepare" created and the site
			// directory with its noindex marker, so a failure leaves nothing
			// half-provisioned behind.
			// Keep the site lease's fencing tokens (it is released after this
			// deferred compensation): the root broker refuses unfenced site
			// deletion and database cleanup.
			cleanupCtx := context.WithoutCancel(operationCtx)
			if teardownErr := siteHelperContext(cleanupCtx, a.Config, "delete", input.Site); teardownErr != nil {
				log.Printf("staging site teardown failed for %s: %v", input.Site, teardownErr)
				compensationErrors = append(compensationErrors, fmt.Errorf("site teardown: %w", teardownErr))
			}
			if deleteErr := a.deleteSiteTree(cleanupCtx, input.Site); deleteErr != nil {
				log.Printf("staging site cleanup failed for %s: %v", input.Site, deleteErr)
				compensationErrors = append(compensationErrors, fmt.Errorf("site filesystem cleanup: %w", deleteErr))
			}
			if cleanupErr := txn.cleanupDatabases(cleanupCtx, a.Config); cleanupErr != nil {
				log.Printf("staging database cleanup failed for %s: %v", input.TargetDatabase, cleanupErr)
				compensationErrors = append(compensationErrors, fmt.Errorf("database cleanup: %w", cleanupErr))
			}
			if len(compensationErrors) > 0 {
				a.markStagingRestoreRecoveryRequired("staging_restore_compensation", errors.Join(compensationErrors...), "staging restore compensation is incomplete; startup reconciliation is required", txn)
			}
		}
	}()
	if e = siteHelperContext(operationCtx, a.Config, "prepare", input.Site); e != nil {
		return nil, operationFailure(502, "could not prepare isolated staging site")
	}
	marker, markerErr := sitePrivatePath(a.Config, input.Site, ".stepanel-staging-noindex")
	if markerErr != nil {
		return nil, operationFailure(422, "invalid staging marker path")
	}
	if e = writeAtomic(marker, []byte("managed restore staging noindex\n"), 0600); e != nil {
		return nil, operationFailure(503, "could not apply restore indexing protection")
	}
	if e = copyTreeContext(operationCtx, source, managerStage); e != nil {
		return nil, operationFailure(502, "could not restore site files")
	}
	if e = a.activateStagedSite(operationCtx, input.Site, managerStage); e != nil {
		return nil, operationFailure(503, "could not publish restored site through lifecycle manager")
	}
	managerActivated = true
	if e = siteHelperContext(operationCtx, a.Config, "seal", input.Site); e != nil {
		return nil, operationFailure(502, "could not seal restored site")
	}
	if hasDatabase {
		if e = txn.TrackDatabase(ManagedDatabase{Name: input.TargetDatabase, User: input.TargetUser, Kind: "panel"}); e != nil {
			return nil, operationFailure(503, "could not journal staging database")
		}
		_, e = restoreDatabaseIntoStagingContext(operationCtx, a.Config, stage, input, a.capacityLedger())
		if e != nil {
			return nil, operationFailure(502, "could not restore staging database: "+e.Error())
		}
	}
	routeName := siteVHostConfigName(a.Config.WebServer, input.Site, input.Domain)
	if e = txn.TrackRoute(routeName, input.Domain); e != nil {
		return nil, operationFailure(503, "could not journal staging route")
	}
	if e = runVhostMutation(operationCtx, a.Config, "apply", input.Site, input.Domain); e != nil {
		return nil, operationFailure(502, "could not activate restored staging route")
	}
	if e = txn.MarkRouteApplied(routeName); e != nil {
		return nil, operationFailure(503, "could not record activated staging route")
	}
	if e = txn.Commit(); e != nil {
		return nil, operationFailure(503, "could not commit restore")
	}
	committed = true
	TelemetryAudit(a.Config.AuditLog, req.actor(), "backup.restore-to-staging", input.Site, input.Backup)
	return map[string]any{"site": input.Site, "domain": input.Domain, "backup": input.Backup, "source_site": manifest.Site, "files_restored": true, "databases_restored": hasDatabase, "database": input.TargetDatabase, "restore_mode": "staging", "consistency": manifest.Consistency, "created_at": time.Now().UTC()}, nil
}

// cleanupStagingRestoreDatabase compensates a failed staged restore using an
// independent bounded context. The import request may already be canceled or
// timed out, but its newly provisioned database still needs to be removed.
func (a *App) cleanupStagingRestoreDatabase(database, username string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := runDatabaseHelperContext(ctx, a.Config, time.Minute, "", "drop-managed", database, username)
	if err != nil {
		return fmt.Errorf("staging database compensation failed: %w", err)
	}
	return nil
}

func (a *App) markStagingRestoreRecoveryRequired(operation string, err error, message string, transactions ...*SiteTransaction) {
	stateErr := state.NewCleanupError(operation, err, message)
	a.observeStateError(stateErr)
	a.recovery.set(stateErr)
	for _, txn := range transactions {
		if txn == nil {
			continue
		}
		if persistErr := txn.MarkRecoveryRequired(stateErr); persistErr != nil {
			combined := state.NewCleanupError(operation, errors.Join(stateErr, persistErr), message+"; durable intervention journal could not be updated")
			a.observeStateError(combined)
			a.recovery.set(combined)
		}
		break
	}
}

func extractBackupArchiveContext(ctx context.Context, archive, destination string, encryptionKeys []string, manifest BackupManifest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if manifest.Archive == "backup.tar.gz" {
		file, info, err := openRegularNoFollow(archive, nil)
		if err != nil {
			return err
		}
		if info.Size() != manifest.Bytes {
			_ = file.Close()
			return errors.New("archive size changed after verification")
		}
		hash := sha256.New()
		if _, err := io.Copy(hash, file); err != nil {
			_ = file.Close()
			return fmt.Errorf("hash verified backup archive: %w", err)
		}
		if hex.EncodeToString(hash.Sum(nil)) != manifest.ArchiveSHA256 {
			_ = file.Close()
			return errors.New("archive changed after verification")
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			_ = file.Close()
			return err
		}
		extractErr := extractArchiveReaderContext(ctx, file, destination, "")
		closeErr := file.Close()
		if extractErr != nil {
			return extractErr
		}
		return closeErr
	}
	file, info, err := openRegularNoFollow(archive, nil)
	if err != nil {
		return err
	}
	if info.Size() != manifest.Bytes {
		_ = file.Close()
		return errors.New("encrypted archive size changed after verification")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		_ = file.Close()
		return fmt.Errorf("hash verified encrypted backup archive: %w", err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != manifest.ArchiveSHA256 {
		_ = file.Close()
		return errors.New("encrypted archive changed after verification")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		return err
	}
	consumeErr := backup.WithDecryptedArchiveReader(file, encryptionKeys, manifest.Encryption, func(plaintext string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		plain, _, err := openRegularNoFollow(plaintext, nil)
		if err != nil {
			return err
		}
		verifyErr := verifyBackupArchiveContents(plain, manifest)
		if verifyErr == nil {
			if _, err := plain.Seek(0, io.SeekStart); err != nil {
				verifyErr = err
			} else {
				verifyErr = extractArchiveReaderContext(ctx, plain, destination, "")
			}
		}
		closeErr := plain.Close()
		if verifyErr != nil {
			return verifyErr
		}
		return closeErr
	})
	closeErr := file.Close()
	if consumeErr != nil {
		return consumeErr
	}
	return closeErr
}

func restoreDatabaseIntoStagingContext(ctx context.Context, cfg Config, stage string, input RestoreToStagingRequest, ledgers ...*capacityLedger) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if cfg.Production {
		var ledger *capacityLedger
		if len(ledgers) > 0 {
			ledger = ledgers[0]
		}
		if err := requireDatabaseRestoreAdmission(cfg, ledger); err != nil {
			return false, err
		}
	}
	if !validManagedDatabaseIdentifier(input.Database, databaseNameLimit(cfg)) {
		return false, errors.New("invalid staging database name")
	}
	dump, err := safePath(stage, "databases", input.Database+".dump")
	if err != nil {
		return false, err
	}
	info, err := os.Stat(dump)
	if err != nil || !info.Mode().IsRegular() {
		return false, errors.New("selected database dump is unavailable")
	}
	if err := failureInjection("restore", "provision"); err != nil {
		return false, err
	}
	processKillInjection("restore", "provision")
	encoding := "utf8mb4"
	if cfg.DBEngine == "postgresql" {
		encoding = "UTF8"
	}
	if _, err := runDatabaseHelperContext(ctx, cfg, time.Minute, input.TargetPassword, "provision", input.TargetDatabase, input.TargetUser, input.Site, encoding); err != nil {
		return false, fmt.Errorf("provision staging database: %w", err)
	}
	if err := failureInjection("restore", "provisioned"); err != nil {
		return true, err
	}
	processKillInjection("restore", "provisioned")
	file, err := os.Open(dump)
	if err != nil {
		return true, err
	}
	defer file.Close()
	ctx, cancel := context.WithTimeout(ctx, helperBackupRestoreTimeout)
	defer cancel()
	if err := failureInjection("restore", "database"); err != nil {
		return true, err
	}
	processKillInjection("restore", "database")
	if err := runDatabaseRestoreFromPath(ctx, cfg, "restore-dump", input.Site, input.TargetDatabase, "restore", "", dump, ledgers...); err != nil {
		return true, fmt.Errorf("import staging database: %w", err)
	}
	return true, nil
}

// backupRestoreFiles replaces only the managed site files. It deliberately
// leaves databases untouched and uses the normal site recovery journal so an
// interrupted extraction can be resumed or rolled back by the operator.
func backupRestoreFiles(ctx context.Context, cfg Config, backupName string, site SiteCapability) (BackupRestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return BackupRestoreResult{}, err
	}
	siteName := site.Site()
	if !backup.ValidName(backupName) {
		return BackupRestoreResult{}, errors.New("invalid backup path")
	}
	backup, err := cfg.backupDirectory(backupName)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	manifest, err := VerifySiteBackupStrict(backup, cfg.BackupSigningKey, cfg.backupDecryptionKeys()...)
	if err != nil {
		return BackupRestoreResult{}, fmt.Errorf("verify backup: %w", err)
	}
	if err := failureInjection("restore", "verify"); err != nil {
		return BackupRestoreResult{}, err
	}
	processKillInjection("restore", "verify")
	if manifest.Site != siteName {
		return BackupRestoreResult{}, errors.New("backup does not belong to destination site")
	}
	if err := os.MkdirAll(cfg.ImportRoot, 0700); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("create restore staging root: %w", err)
	}
	stage, stageLock, err := createImportStage(cfg.ImportRoot, "backup-files-restore-")
	if err != nil {
		return BackupRestoreResult{}, err
	}
	defer removeImportStage(stage, stageLock)
	archivePath, err := safePath(backup, manifest.Archive)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	if err := extractBackupArchiveContext(ctx, archivePath, stage, cfg.backupDecryptionKeys(), manifest); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("extract verified backup: %w", err)
	}
	if err := failureInjection("restore", "extract"); err != nil {
		return BackupRestoreResult{}, err
	}
	processKillInjection("restore", "extract")
	if err := ctx.Err(); err != nil {
		return BackupRestoreResult{}, err
	}
	source, err := safePath(stage, "site", "public")
	if err != nil {
		return BackupRestoreResult{}, fmt.Errorf("invalid backup layout: %w", err)
	}
	info, err := os.Stat(source)
	if err != nil {
		return BackupRestoreResult{}, fmt.Errorf("inspect backup site files: %w", err)
	}
	if !info.IsDir() {
		return BackupRestoreResult{}, errors.New("backup site files are not a directory")
	}
	dest, err := siteDocRoot(cfg, siteName)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	txn, err := beginManagedSiteTransaction(ctx, cfg, dest, "backup.restore-files", site)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	managerStage, managerStageOwner, err := createSiteManagerStaging(ctx, cfg, siteName, ".stepanel-backup-")
	if err != nil {
		return BackupRestoreResult{}, fmt.Errorf("create lifecycle staging tree: %w", err)
	}
	defer func() {
		if err := releaseSiteManagerStagingLease(cfg, managerStage, managerStageOwner); err != nil {
			log.Printf("release backup restore lease for %s: %v", siteName, err)
		}
	}()
	managerActivated := false
	defer func() {
		if !managerActivated {
			logStagingDiscardFailure(managerStage, discardSiteManagerStaging(context.Background(), cfg, managerStage))
		}
	}()
	ok := false
	defer func() {
		if !ok {
			if rollbackErr := txn.Rollback(); rollbackErr != nil {
				log.Printf("backup file restore rollback failed for transaction %s: %v", txn.ID, rollbackErr)
			}
		}
	}()
	if err := siteHelperContext(ctx, cfg, "prepare", siteName); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("prepare site: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return BackupRestoreResult{}, err
	}
	if err := copyTreeContext(ctx, source, managerStage); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("restore site files: %w", err)
	}
	if err := failureInjection("restore", "activate"); err != nil {
		return BackupRestoreResult{}, err
	}
	processKillInjection("restore", "activate")
	if err := activateStagedSiteWithConfig(ctx, cfg, siteName, managerStage); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("activate restored site through manager: %w", err)
	}
	managerActivated = true
	if err := siteHelperContext(ctx, cfg, "seal", siteName); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("seal site: %w", err)
	}
	if err := failureInjection("restore", "commit"); err != nil {
		return BackupRestoreResult{}, err
	}
	processKillInjection("restore", "commit")
	if err := txn.Commit(); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("commit restore journal: %w", err)
	}
	ok = true
	return BackupRestoreResult{Site: siteName, Backup: filepath.Base(backup), Mode: "files-only", FilesRestored: true, DatabasePreserved: true, Consistency: manifest.Consistency, CompletedAt: time.Now().UTC()}, nil
}

func (a *App) backupRestoreFilesHTTP(w http.ResponseWriter, r *http.Request) {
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
		Backup  string `json:"backup"`
		Site    string `json:"site"`
		Confirm string `json:"confirm"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(input.Site)
	input.Backup = strings.TrimSpace(input.Backup)
	if input.Site == "" || !backup.ValidName(input.Backup) || input.Confirm != "RESTORE_FILES" {
		http.Error(w, "site, backup, and confirm=RESTORE_FILES are required", http.StatusUnprocessableEntity)
		return
	}
	if a.Jobs == nil {
		http.Error(w, "job system unavailable", http.StatusServiceUnavailable)
		return
	}
	backup, err := a.Config.backupDirectory(input.Backup)
	if err != nil {
		http.Error(w, "invalid backup", http.StatusUnprocessableEntity)
		return
	}
	if _, err := VerifySiteBackupStrict(backup, a.Config.BackupSigningKey, a.Config.backupDecryptionKeys()...); err != nil {
		http.Error(w, "backup verification failed", http.StatusUnprocessableEntity)
		return
	}
	job, err := a.enqueueBackupRestoreJob(durableBackupRestoreRequest{Mode: "files", Site: input.Site, Backup: input.Backup, Actor: a.Auth.UsernameForRequest(r)}, operationKey)
	if err != nil {
		writeJobEnqueueError(w, err, "could not persist restore job")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": "/api/jobs/" + job.ID, "mode": "files-only"})
}

func backupContainsDatabase(manifest BackupManifest, database string) bool {
	for _, name := range manifest.Databases {
		if name == database {
			return true
		}
	}
	return false
}

// databaseRestoreUnchangedMessage is what stepanel-dbctl restore-dump
// reports when it fails before swapping the loaded shadow database in.
const databaseRestoreUnchangedMessage = "the live database was not changed"

// restoreManagedDatabase restores a backup's dump through stepanel-dbctl,
// which loads it into a shadow database and swaps that in, so a failure
// leaves the live database in its pre-restore or its restored state.
// beforeLoad runs after every check and immediately before the helper.
func restoreManagedDatabase(ctx context.Context, cfg Config, backupName, site, database string, beforeLoad func() error, ledgers ...*capacityLedger) (BackupRestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return BackupRestoreResult{}, err
	}
	if !backup.ValidName(backupName) || !validManagedDatabaseIdentifier(database, databaseNameLimit(cfg)) {
		return BackupRestoreResult{}, errors.New("invalid backup path")
	}
	backup, err := cfg.backupDirectory(backupName)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	manifest, err := VerifySiteBackupStrict(backup, cfg.BackupSigningKey, cfg.backupDecryptionKeys()...)
	if err != nil {
		return BackupRestoreResult{}, fmt.Errorf("verify backup: %w", err)
	}
	if !backupContainsDatabase(manifest, database) {
		return BackupRestoreResult{}, errors.New("backup does not contain the selected database")
	}
	if cfg.DBCtl == "" {
		return BackupRestoreResult{}, errors.New("managed database helper is not configured")
	}
	if err := os.MkdirAll(cfg.ImportRoot, 0700); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("create restore staging root: %w", err)
	}
	stage, stageLock, err := createImportStage(cfg.ImportRoot, "backup-database-restore-")
	if err != nil {
		return BackupRestoreResult{}, err
	}
	defer removeImportStage(stage, stageLock)
	archivePath, err := safePath(backup, manifest.Archive)
	if err != nil {
		return BackupRestoreResult{}, err
	}
	if err := extractBackupArchiveContext(ctx, archivePath, stage, cfg.backupDecryptionKeys(), manifest); err != nil {
		return BackupRestoreResult{}, fmt.Errorf("extract verified backup: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return BackupRestoreResult{}, err
	}
	dump, err := safePath(stage, "databases", database+".dump")
	if err != nil {
		return BackupRestoreResult{}, err
	}
	input, info, err := openRegularNoFollow(dump, nil)
	if err != nil {
		return BackupRestoreResult{}, fmt.Errorf("inspect selected database dump: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = input.Close()
		return BackupRestoreResult{}, errors.New("selected database dump is not a regular file")
	}
	if err := failureInjection("restore", "database"); err != nil {
		return BackupRestoreResult{}, err
	}
	processKillInjection("restore", "database")
	defer input.Close()
	ctx, cancel := context.WithTimeout(ctx, helperBackupRestoreTimeout)
	defer cancel()
	if beforeLoad != nil {
		if err := beforeLoad(); err != nil {
			return BackupRestoreResult{}, err
		}
	}
	if err := runDatabaseRestoreFromPath(ctx, cfg, "restore-dump", site, database, "restore", "", dump, ledgers...); err != nil {
		if strings.Contains(err.Error(), databaseRestoreUnchangedMessage) {
			return BackupRestoreResult{}, fmt.Errorf("restore database %s failed while loading; the live database was not changed: %w", database, err)
		}
		return BackupRestoreResult{}, fmt.Errorf("restore database %s did not report completion; the live database holds either its pre-restore or its restored state, MySQL/MariaDB site logins stay refused until the swap finishes, and the next restore, backup or startup reconcile finishes it: %w", database, err)
	}
	return BackupRestoreResult{Site: site, Backup: filepath.Base(backup), Mode: "database-only", Database: database, DatabaseRestored: true, DatabasePreserved: false, Consistency: manifest.Consistency, SchemaRollback: "manual: restore the safety backup or apply a forward migration", CompletedAt: time.Now().UTC()}, nil
}

func (a *App) backupRestoreDatabaseHTTP(w http.ResponseWriter, r *http.Request) {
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
		Backup   string `json:"backup"`
		Site     string `json:"site"`
		Database string `json:"database"`
		Confirm  string `json:"confirm"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(input.Site)
	input.Backup = strings.TrimSpace(input.Backup)
	if input.Site == "" || !backup.ValidName(input.Backup) || !validManagedDatabaseIdentifier(input.Database, 64) || input.Confirm != "RESTORE_DATABASE" {
		http.Error(w, "site, backup, database, and confirm=RESTORE_DATABASE are required", http.StatusUnprocessableEntity)
		return
	}
	if a.Jobs == nil || a.Config.DBCtl == "" {
		http.Error(w, "managed database restore is unavailable", http.StatusServiceUnavailable)
		return
	}
	backup, err := a.Config.backupDirectory(input.Backup)
	if err != nil {
		http.Error(w, "invalid backup", http.StatusUnprocessableEntity)
		return
	}
	manifest, err := VerifySiteBackupStrict(backup, a.Config.BackupSigningKey, a.Config.backupDecryptionKeys()...)
	if err != nil || manifest.Site != input.Site || !backupContainsDatabase(manifest, input.Database) {
		http.Error(w, "verified backup does not contain the selected site database", http.StatusUnprocessableEntity)
		return
	}
	job, err := a.enqueueBackupRestoreJob(durableBackupRestoreRequest{Mode: "database", Site: input.Site, Backup: input.Backup, Database: input.Database, Actor: a.Auth.UsernameForRequest(r)}, operationKey)
	if err != nil {
		writeJobEnqueueError(w, err, "could not persist restore job")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": "/api/jobs/" + job.ID, "mode": "database-only", "schema_rollback": "manual"})
}

func (a *App) backupRestoreOffsiteFilesHTTP(w http.ResponseWriter, r *http.Request) {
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
		Backup  string `json:"backup"`
		Site    string `json:"site"`
		Confirm string `json:"confirm"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(input.Site)
	input.Backup = strings.TrimSpace(input.Backup)
	if input.Site == "" || !backup.ValidName(input.Backup) || input.Confirm != "RESTORE_OFFSITE_FILES" {
		http.Error(w, "site, backup, and confirm=RESTORE_OFFSITE_FILES are required", http.StatusUnprocessableEntity)
		return
	}
	if a.Jobs == nil || a.Config.OffsiteTarget == "" {
		http.Error(w, "offsite backup restore is unavailable", http.StatusServiceUnavailable)
		return
	}
	job, err := a.enqueueBackupRestoreJob(durableBackupRestoreRequest{Mode: "offsite-files", Site: input.Site, Backup: input.Backup, Actor: a.Auth.UsernameForRequest(r)}, operationKey)
	if err != nil {
		writeJobEnqueueError(w, err, "could not persist restore job")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": "/api/jobs/" + job.ID, "mode": "offsite-files-only"})
}

func (a *App) backupRestoreOffsiteDatabaseHTTP(w http.ResponseWriter, r *http.Request) {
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
		Backup   string `json:"backup"`
		Site     string `json:"site"`
		Database string `json:"database"`
		Confirm  string `json:"confirm"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(input.Site)
	input.Backup = strings.TrimSpace(input.Backup)
	if input.Site == "" || !backup.ValidName(input.Backup) || !validManagedDatabaseIdentifier(input.Database, 64) || input.Confirm != "RESTORE_OFFSITE_DATABASE" {
		http.Error(w, "site, backup, database, and confirm=RESTORE_OFFSITE_DATABASE are required", http.StatusUnprocessableEntity)
		return
	}
	if a.Jobs == nil || a.Config.OffsiteTarget == "" || a.Config.DBCtl == "" {
		http.Error(w, "offsite database restore is unavailable", http.StatusServiceUnavailable)
		return
	}
	job, err := a.enqueueBackupRestoreJob(durableBackupRestoreRequest{Mode: "offsite-database", Site: input.Site, Backup: input.Backup, Database: input.Database, Actor: a.Auth.UsernameForRequest(r)}, operationKey)
	if err != nil {
		writeJobEnqueueError(w, err, "could not persist restore job")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": "/api/jobs/" + job.ID, "mode": "offsite-database-only", "schema_rollback": "manual"})
}

// recordOffsiteRestoreEvidence runs after a live offsite restore has
// committed. Returning an error from the job here would let the durable worker
// retry it and restore production a second time, so a failed evidence write is
// reported as a warning on the completed result instead.
func (a *App) recordOffsiteRestoreEvidence(site, backupName string, result *BackupRestoreResult) {
	if a.BackupIndex == nil {
		return
	}
	if err := a.BackupIndex.MarkOffsiteRestoreVerified(a.Config.OffsiteTarget, site, backupName, time.Now().UTC()); err != nil {
		log.Printf("offsite restore of %s/%s completed but its verification record was not saved: %v", site, backupName, err)
		result.Warnings = append(result.Warnings, "Restore completed, but the offsite restore verification record could not be saved; recovery status will not show this restore as offsite proof.")
	}
}
