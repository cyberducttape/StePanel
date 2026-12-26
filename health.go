package stepanel

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/audit"
	"github.com/cyberducttape/StePanel/internal/configdrift"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

type ReadinessCheck struct {
	Ready  bool   `json:"ready"`
	State  string `json:"state,omitempty"`
	Detail string `json:"detail,omitempty"`
}

const (
	ReadinessReady                = "ready"
	ReadinessPendingFirstWorkload = "pending_first_workload"
	ReadinessDegraded             = "degraded"
	ReadinessFailed               = "failed"
	ReadinessUnavailable          = "unavailable"
)

func offsiteBackupReadinessState(capability Capability) string {
	detail := strings.ToLower(capability.Reason)
	switch {
	case capability.Mode == CapabilityRemote:
		return ReadinessReady
	case strings.Contains(detail, "no successful backup recorded"):
		return ReadinessPendingFirstWorkload
	case strings.Contains(detail, "history is unavailable"), strings.Contains(detail, "history query failed"):
		return ReadinessUnavailable
	case strings.Contains(detail, "no offsite restore recorded"), strings.Contains(detail, "unreplicated backups"):
		return ReadinessDegraded
	case strings.Contains(detail, "not configured"), strings.Contains(detail, "probe is in progress"):
		return ReadinessUnavailable
	case capability.Mode == CapabilityDegraded:
		return ReadinessDegraded
	default:
		return ReadinessFailed
	}
}

func addReadinessStates(checks map[string]ReadinessCheck) {
	for name, check := range checks {
		if check.State == "" {
			if check.Ready {
				check.State = ReadinessReady
			} else {
				check.State = ReadinessFailed
				lowerDetail := strings.ToLower(check.Detail)
				if strings.Contains(lowerDetail, "unavailable") || strings.Contains(lowerDetail, "could not") || strings.Contains(lowerDetail, "query failed") {
					check.State = ReadinessUnavailable
				}
			}
		}
		checks[name] = check
	}
}

func (a *App) livez(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) readyz(w http.ResponseWriter, r *http.Request) {
	checks := readinessChecks(a.Config, a.Jobs)
	if a.Config.RequireOffsiteBackup {
		ready, reason := a.checkOffsiteTargetReadinessAsync()
		checks["offsite_backup"] = ReadinessCheck{Ready: ready, Detail: reason}
	}
	startupInProgress, startupError := a.startup.status()
	if startupInProgress {
		checks["startup_state"] = ReadinessCheck{Ready: false, Detail: "recovery and reconciliation in progress"}
	} else if startupError != nil {
		checks["startup_state"] = ReadinessCheck{Ready: false, Detail: startupError.Error()}
	} else {
		checks["startup_state"] = ReadinessCheck{Ready: true}
	}
	if recoveryErr := a.recovery.get(); recoveryErr != nil {
		checks["recovery_state"] = ReadinessCheck{Ready: false, Detail: recoveryErr.Error()}
	} else {
		checks["recovery_state"] = ReadinessCheck{Ready: true}
	}
	if err := a.Auth.SessionPersistenceError(); err != nil {
		checks["session_state"] = ReadinessCheck{Ready: false, Detail: err.Error()}
	} else {
		checks["session_state"] = ReadinessCheck{Ready: true}
	}
	ready := true
	for _, check := range checks {
		if !check.Ready {
			ready = false
			break
		}
	}
	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	if a.Auth.Enabled && !a.Auth.validSession(r) {
		for name, check := range checks {
			check.Detail = ""
			checks[name] = check
		}
	}
	writeJSON(w, status, map[string]any{"ready": ready, "checks": checks, "time": time.Now().UTC()})
}

func (a *App) operationalHealth(w http.ResponseWriter, r *http.Request) {
	checks := operationalChecks(a.Config, a.Jobs)
	var notificationStatus operatorNotificationStatus
	if a.Notifications != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
		status, err := a.Notifications.status(ctx, a.Config)
		cancel()
		if err != nil {
			checks["operator_notifications"] = ReadinessCheck{Ready: false, Detail: "notification outbox is unavailable"}
		} else {
			notificationStatus = status
			switch {
			case !status.Configured:
				checks["operator_notifications"] = ReadinessCheck{Ready: false, Detail: "no SMTP or webhook alert destination is configured"}
			case status.FailedDeliveries > 0:
				checks["operator_notifications"] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("%d alert delivery failure(s) require attention", status.FailedDeliveries)}
			case status.Pending > 0:
				checks["operator_notifications"] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("%d alert(s) await delivery", status.Pending)}
			default:
				checks["operator_notifications"] = ReadinessCheck{Ready: true}
			}
		}
	}
	var offsiteCapability Capability
	if a.Config.OffsiteTarget != "" {
		offsiteCapability = a.checkOffsiteBackupCapability()
		if a.Config.RequireOffsiteBackup {
			checks["offsite_backup"] = ReadinessCheck{Ready: offsiteCapability.Mode == CapabilityRemote, State: offsiteBackupReadinessState(offsiteCapability), Detail: string(offsiteCapability.Mode) + ": " + offsiteCapability.Reason}
		}
	}
	startupInProgress, startupError := a.startup.status()
	switch {
	case startupInProgress:
		checks["startup_reconciliation"] = ReadinessCheck{Ready: false, Detail: "recovery and reconciliation in progress"}
	case startupError != nil:
		checks["startup_reconciliation"] = ReadinessCheck{Ready: false, Detail: startupError.Error()}
	default:
		checks["startup_reconciliation"] = ReadinessCheck{Ready: true}
	}
	if recoveryErr := a.recovery.get(); recoveryErr != nil {
		checks["recovery_state"] = ReadinessCheck{Ready: false, Detail: recoveryErr.Error()}
	}
	operational := true
	for _, check := range checks {
		if !check.Ready {
			operational = false
			break
		}
	}
	status := http.StatusOK
	if !operational {
		status = http.StatusServiceUnavailable
	}
	addReadinessStates(checks)
	response := map[string]any{"ok": operational, "operational": operational, "checks": checks, "time": time.Now().UTC()}
	if a.Config.MCPEnabled {
		if used, limit, warning, err := a.oauthStore().RegistrationCapacity(); err == nil {
			response["oauth_registration_capacity"] = map[string]any{"used": used, "limit": limit, "warning": warning}
		} else {
			response["oauth_registration_capacity"] = map[string]any{"available": false}
		}
	}
	if a.Notifications != nil {
		response["operator_notifications"] = notificationStatus
	}
	alertTestStatus := operatorNotificationTestStatus{Detail: "alert delivery status store is unavailable"}
	if a.Notifications != nil {
		testCtx, testCancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
		var testErr error
		alertTestStatus, testErr = a.Notifications.testStatus(testCtx, a.Config)
		testCancel()
		if testErr != nil {
			alertTestStatus = operatorNotificationTestStatus{Configured: operatorAlertsConfigured(a.Config), Detail: "alert delivery test status is unavailable"}
		}
	}
	response["operator_alert_test"] = alertTestStatus
	if a.Jobs != nil && a.Jobs.db != nil {
		checkedAt, integrityErr, checked := a.Jobs.IntegrityStatus()
		verification := map[string]any{"checked": checked}
		if checked {
			verification["checked_at"] = checkedAt
			verification["ok"] = integrityErr == nil
			if integrityErr != nil {
				verification["error"] = integrityErr.Error()
			}
		}
		response["integrity_verification"] = verification
	}
	if a.Config.OffsiteTarget != "" && a.BackupIndex != nil {
		if summary, err := a.BackupIndex.OffsiteSummary(a.Config.OffsiteTarget); err == nil {
			remoteProbe, remoteCheckedAt := offsiteProbeEvidence(a.Config.OffsiteTarget)
			var writable, readable *bool
			var cryptographicIntegrity *bool
			if summary.LastSuccessfulBackup != nil {
				value := true
				writable = &value
			}
			if summary.LastVerifiedRestore != nil {
				value := true
				readable = &value
				cryptographicIntegrity = &value
			}
			response["offsite_backup_status"] = map[string]any{
				"configured": true, "remote_reachable": remoteProbe,
				"authenticated": remoteProbe, "writable": writable, "readable": readable,
				"cryptographic_integrity":            cryptographicIntegrity,
				"last_remote_verification":           remoteCheckedAt,
				"last_successful_backup":             summary.LastSuccessfulBackup,
				"last_successful_backup_age_seconds": offsiteAgeSeconds(summary.LastSuccessfulBackup),
				"last_verified_restore":              summary.LastVerifiedRestore,
				"last_verified_restore_age_seconds":  offsiteAgeSeconds(summary.LastVerifiedRestore),
				"oldest_unreplicated_backup":         summary.OldestUnreplicated,
				"oldest_unreplicated_age_seconds":    offsiteAgeSeconds(summary.OldestUnreplicated),
				"unreplicated_backups":               summary.UnreplicatedBackups,
				"tracked_backups":                    summary.TrackedBackups,
				"tracking_scope":                     "backups created after offsite tracking was enabled; legacy backups are not inventoried",
			}
		}
	}
	writeJSON(w, status, response)
}

func offsiteAgeSeconds(at *time.Time) *int64 {
	if at == nil {
		return nil
	}
	age := int64(time.Since(*at).Seconds())
	if age < 0 {
		age = 0
	}
	return &age
}

func readinessChecks(cfg Config, jobs *Jobs) map[string]ReadinessCheck {
	checks := map[string]ReadinessCheck{}
	if cfg.Production || strings.TrimSpace(os.Getenv("STEPANEL_ROOT_BROKER_SOCKET")) != "" || strings.TrimSpace(os.Getenv("STEPANEL_LAB_ROOT_BROKER_SOCKET")) != "" {
		checks["root_broker"] = rootBrokerHealthCheck()
	}
	checks["audit_state"] = auditReadiness(audit.CurrentHealth())
	checks["control_plane_storage"] = controlPlaneStorageReadiness()
	if jobs == nil {
		checks["job_state"] = ReadinessCheck{Ready: false, Detail: "job store is not initialized"}
	} else if err := jobs.PersistenceError(); err != nil {
		checks["job_state"] = ReadinessCheck{Ready: false, Detail: err.Error()}
	} else if jobs.db != nil {
		capacityCheck, err := jobs.ReadinessStatus()
		if err != nil {
			checks["control_plane_integrity"] = ReadinessCheck{Ready: false, Detail: "control-plane readiness query failed: " + err.Error()}
		} else {
			checks["control_plane_integrity"] = ReadinessCheck{Ready: true, Detail: "control-plane readiness query succeeded"}
		}
		checks["job_state"] = ReadinessCheck{Ready: true}
		checks["capacity_ledger"] = capacityCheck
	} else {
		checks["job_state"] = ReadinessCheck{Ready: true}
	}
	if cfg.WorkerMode == "external" {
		if jobs == nil {
			checks["durable_worker"] = ReadinessCheck{Ready: false, Detail: "external worker mode requires a durable worker"}
		} else {
			ready, detail, err := jobs.workerReadiness(durableWorkerJobKinds, workerHeartbeatFreshness)
			if err != nil {
				detail = fmt.Sprintf("worker heartbeat unavailable: %v", err)
			}
			checks["durable_worker"] = ReadinessCheck{Ready: ready, Detail: detail}
		}
	}
	return checks
}

func operationalChecks(cfg Config, jobs *Jobs) map[string]ReadinessCheck {
	checks := map[string]ReadinessCheck{}
	if cfg.Production || strings.TrimSpace(os.Getenv("STEPANEL_ROOT_BROKER_SOCKET")) != "" || strings.TrimSpace(os.Getenv("STEPANEL_LAB_ROOT_BROKER_SOCKET")) != "" {
		checks["root_broker"] = rootBrokerHealthCheck()
	}
	if cfg.WorkerMode == "external" {
		if jobs == nil {
			checks["durable_worker"] = ReadinessCheck{Ready: false, Detail: "external worker mode requires a durable worker"}
		} else {
			ready, detail, err := jobs.workerReadiness(durableWorkerJobKinds, workerHeartbeatFreshness)
			if err != nil {
				detail = fmt.Sprintf("worker heartbeat unavailable: %v", err)
			}
			checks["durable_worker"] = ReadinessCheck{Ready: ready, Detail: detail}
		}
	}
	if defaultAuditOutbox != nil {
		if pending, err := defaultAuditOutbox.pendingCount(context.Background()); err != nil {
			checks["audit_outbox"] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("audit outbox unavailable: %v", err)}
		} else if pending > 0 {
			checks["audit_outbox"] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("%d audit event(s) await signed-log publication", pending)}
		} else {
			checks["audit_outbox"] = ReadinessCheck{Ready: true}
		}
		if unresolved, err := defaultAuditOutbox.unresolvedSecurityAuditOperations(context.Background(), time.Now().UTC()); err != nil {
			checks["security_audit_outcomes"] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("security audit reconciliation state unavailable: %v", err)}
		} else if unresolved > 0 {
			checks["security_audit_outcomes"] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("%d security operation(s) have no durable terminal audit outcome (outcome write failed, or pending longer than %s); inspect /api/security/audit/reconciliation before retrying any mutation", unresolved, securityAuditOrphanAge)}
		} else {
			checks["security_audit_outcomes"] = ReadinessCheck{Ready: true}
		}
	}
	if cfg.Production {
		status, err := configdrift.Read(configDriftStatusPath)
		ok, detail := configdrift.Health(status, err, time.Now())
		checks["config_drift"] = ReadinessCheck{Ready: ok, Detail: detail}
	}
	if jobs == nil || jobs.db == nil {
		checks["dead_letter_jobs"] = ReadinessCheck{Ready: false, Detail: "job store is not initialized"}
	} else if stats, err := jobs.QueueStats(); err != nil {
		checks["dead_letter_jobs"] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("durable queue unavailable: %v", err)}
	} else if stats.DeadLetter > 0 {
		checks["dead_letter_jobs"] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("%d durable jobs require operator review", stats.DeadLetter)}
	} else {
		checks["dead_letter_jobs"] = ReadinessCheck{Ready: true}
	}
	if jobs != nil && jobs.db != nil {
		capacityCheck, _ := jobs.ReadinessStatus()
		checks["capacity_ledger"] = capacityCheck
		_, integrityErr, checked := jobs.IntegrityStatus()
		switch {
		case !checked:
			checks["control_plane_integrity"] = ReadinessCheck{Ready: true, Detail: "full SQLite integrity verification is pending"}
		case integrityErr != nil:
			checks["control_plane_integrity"] = ReadinessCheck{Ready: false, Detail: integrityErr.Error()}
		default:
			checks["control_plane_integrity"] = ReadinessCheck{Ready: true, Detail: "latest full SQLite integrity verification succeeded"}
		}
	}
	roots := map[string]string{
		"backup_capacity":   cfg.BackupRoot,
		"import_capacity":   cfg.ImportRoot,
		"job_capacity":      filepath.Dir(cfg.JobState),
		"recovery_capacity": filepath.Dir(cfg.RecoveryRoot),
	}
	if cfg.RequireOffsiteBackup {
		capability := (&App{Config: cfg}).checkOffsiteBackupCapability()
		checks["offsite_backup"] = ReadinessCheck{Ready: capability.Mode == CapabilityRemote, State: offsiteBackupReadinessState(capability), Detail: string(capability.Mode) + ": " + capability.Reason}
	}
	names := make([]string, 0, len(roots))
	for name := range roots {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		path := roots[name]
		free, err := availableBytes(path)
		switch {
		case err != nil:
			checks[name] = ReadinessCheck{Ready: false, Detail: err.Error()}
		case free < cfg.MinFreeBytes:
			checks[name] = ReadinessCheck{Ready: false, Detail: fmt.Sprintf("%d bytes free; minimum is %d", free, cfg.MinFreeBytes)}
		default:
			checks[name] = ReadinessCheck{Ready: true, Detail: fmt.Sprintf("%d bytes free", free)}
		}
	}
	return checks
}

func rootBrokerHealthCheck() ReadinessCheck {
	socketPath := strings.TrimSpace(os.Getenv("STEPANEL_ROOT_BROKER_SOCKET"))
	if socketPath == "" {
		socketPath = strings.TrimSpace(os.Getenv("STEPANEL_LAB_ROOT_BROKER_SOCKET"))
	}
	if socketPath == "" {
		return ReadinessCheck{Ready: false, Detail: "root broker socket is not configured"}
	}
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", "/var/www")
	if err != nil {
		return ReadinessCheck{Ready: false, Detail: err.Error()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		return ReadinessCheck{Ready: false, Detail: err.Error()}
	}
	return ReadinessCheck{Ready: true, Detail: "root broker accepted a non-mutating health probe"}
}

func cpmoveRequiredFreeBytes(cfg Config, archiveBytes, expandedBytes int64, pathObjects int) (total, remaining uint64, err error) {
	if archiveBytes < 0 || expandedBytes < 0 {
		return 0, 0, fmt.Errorf("invalid cpmove size estimate")
	}
	reserve := uint64(cfg.MinFreeBytes)
	archive := uint64(archiveBytes)
	staged, err := cpmoveStagingBytes(expandedBytes, pathObjects)
	if err != nil {
		return 0, 0, err
	}
	if staged > (^uint64(0)-reserve)/2 || archive > ^uint64(0)-reserve-2*staged {
		return 0, 0, fmt.Errorf("cpmove capacity estimate overflow")
	}
	return archive + 2*staged + reserve, 2*staged + reserve, nil
}

// auditReadiness reports the latest audit append. Failures the writer has
// since recovered from keep ready true but stay visible in the detail.
func auditReadiness(h audit.Health) ReadinessCheck {
	if h.LastError != nil {
		return ReadinessCheck{Ready: false, Detail: fmt.Sprintf("%v (%d audit write failures since startup)", h.LastError, h.FailureCount)}
	}
	if h.FailureCount > 0 {
		return ReadinessCheck{Ready: true, Detail: fmt.Sprintf("recovered: %d audit write failures since startup, last at %s", h.FailureCount, h.LastFailure.Format(time.RFC3339))}
	}
	return ReadinessCheck{Ready: true}
}
