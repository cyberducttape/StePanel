package stepanel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/doctor"
)

// migrationAnalysisRequest is the input for migration analysis
type migrationAnalysisRequest struct {
	SourceHostname      string `json:"source_hostname"`
	SourceSSHHost       string `json:"source_ssh_host"`
	SourceSSHPort       int    `json:"source_ssh_port"`
	SourceSSHUser       string `json:"source_ssh_user"`
	SourceSSHKey        string `json:"source_ssh_key,omitempty"` // Base64-encoded private key
	SourceSSHKnownHosts string `json:"source_ssh_known_hosts,omitempty"`
	DestinationHostname string `json:"destination_hostname"`
}

// migrationAnalysisResponse is the analysis result
type migrationAnalysisResponse struct {
	Analysis doctor.MigrationAnalysis `json:"analysis"`
}

func migrationAnalysisStatusPayload(jobID string, job Job) map[string]any {
	response := map[string]any{
		"job_id": jobID,
		"state":  job.State,
		"kind":   job.Kind,
	}
	if job.State == "completed" {
		if len(job.Output) > 0 {
			var result migrationAnalysisResponse
			if err := json.Unmarshal(job.Output, &result); err == nil {
				response["analysis"] = result.Analysis
			}
		}
	} else if job.State == "failed" || job.State == "dead-letter" {
		response["error"] = job.Error
		if job.Error == "" && len(job.Output) > 0 {
			response["error"] = string(job.Output)
		}
	}
	return response
}

// ProductionReadinessCheck represents a single production readiness check
type ProductionReadinessCheck struct {
	Name        string `json:"name"`
	Status      string `json:"status"`   // "pass", "warning", "fail"
	Severity    string `json:"severity"` // "info", "warning", "critical"
	Message     string `json:"message,omitempty"`
	Remediation string `json:"remediation,omitempty"`
}

// ProductionReadinessReport represents overall production readiness
type ProductionReadinessReport struct {
	IsProduction  bool                       `json:"is_production"`
	Checks        []ProductionReadinessCheck `json:"checks"`
	OverallStatus string                     `json:"overall_status"` // "healthy", "degraded", "critical"
}

const controlPlaneIntegrityFreshness = 30 * time.Minute

// productionReadiness handles production readiness checks
func (a *App) productionReadiness(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Only administrators can view production readiness
	if !a.Auth.IsAdministrator(r) {
		http.Error(w, "unauthorized", http.StatusForbidden)
		return
	}

	report := a.checkProductionReadiness()

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(report); err != nil {
		return
	}
}

// checkProductionReadiness performs comprehensive production readiness checks
func (a *App) checkProductionReadiness() ProductionReadinessReport {
	report := ProductionReadinessReport{
		IsProduction: a.Config.Production,
		Checks:       []ProductionReadinessCheck{},
	}

	// Only perform detailed checks in production mode
	if !a.Config.Production {
		report.OverallStatus = "not_ready"
		report.Checks = append(report.Checks, ProductionReadinessCheck{
			Name:     "Production Mode",
			Status:   "fail",
			Severity: "critical",
			Message:  fmt.Sprintf("Not configured for production: STEPANEL_ENV=%s (expected: STEPANEL_ENV=production)", os.Getenv("STEPANEL_ENV")),
		})
		return report
	}

	// Production mode checks
	checks := []ProductionReadinessCheck{
		checkDeploymentModeReadiness(),
		a.checkKernelReadiness(),
		a.checkApplicationPortRoutingReadiness(),
		a.checkControlPlaneReadiness(),
		a.checkControlPlaneIntegrityReadiness(),
		a.checkWorkerReadiness(),
		a.checkRootBrokerReadiness(),
		a.checkWebServerReadiness(),
		a.checkPHPReadiness(),
		a.checkBackupStorageReadiness(),
		a.checkDiskSpaceReadiness(),
		a.checkFilesystemQuotaReadiness(),
		a.checkEncryptionKeysReadiness(),
		a.checkOfflineBackupReadiness(),
		a.checkTLSReadiness(),
		a.checkDNSReadiness(),
		checkClockReadiness(),
		checkSafetyBypassReadiness(),
	}

	report.Checks = checks

	// Determine overall status
	criticalCount := 0
	warningCount := 0
	for _, check := range checks {
		if check.Status == "fail" {
			criticalCount++
		} else if check.Status == "warning" {
			warningCount++
		}
	}

	if criticalCount > 0 {
		report.OverallStatus = "critical"
	} else if warningCount > 0 {
		report.OverallStatus = "degraded"
	} else {
		report.OverallStatus = "healthy"
	}

	return report
}

func (a *App) checkApplicationPortRoutingReadiness() ProductionReadinessCheck {
	if environment := detectContainerRuntime(); environment != "" {
		return ProductionReadinessCheck{
			Name: "Application Port Routing", Status: "warning", Severity: "warning",
			Message:     "owner-based application port routing is unavailable in " + environment + " evaluation environments",
			Remediation: "Use the native systemd install on a supported Linux host for tenant application port isolation",
		}
	}
	if err := requireAppPortRouting(context.Background(), a.Config); err != nil {
		return ProductionReadinessCheck{
			Name: "Application Port Routing", Status: "fail", Severity: "critical",
			Message:     "owner-based application port routing is not enforced: " + err.Error(),
			Remediation: "Start stepanel-app-ports.service and restore its nftables input chain before deploying or starting customer applications",
		}
	}
	return ProductionReadinessCheck{Name: "Application Port Routing", Status: "pass", Severity: "info", Message: "the boot service and owner-matched nftables routes are active"}
}

// containerMarkers are files container runtimes create in every container
// (Docker and Podman respectively). Variables so tests can redirect them.
var containerMarkers = []string{"/.dockerenv", "/run/.containerenv"}

// detectContainerRuntime names the container environment StePanel runs in,
// or returns "" on a native host.
func detectContainerRuntime() string {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return "Kubernetes"
	}
	for _, marker := range containerMarkers {
		if _, err := os.Stat(marker); err == nil {
			return "container"
		}
	}
	return ""
}

// checkDeploymentModeReadiness states which deployment contract applies. Only
// the native systemd install provides host management (accounts, PHP-FPM,
// quotas, web server configuration, root broker); container packaging is for
// evaluation or limited control-plane integration.
func checkDeploymentModeReadiness() ProductionReadinessCheck {
	environment := detectContainerRuntime()
	if environment == "" {
		return ProductionReadinessCheck{Name: "Deployment Mode", Status: "pass", Severity: "info", Message: "native host deployment: full hosting management is supported when the remaining checks pass"}
	}
	return ProductionReadinessCheck{
		Name:        "Deployment Mode",
		Status:      "warning",
		Severity:    "warning",
		Message:     environment + " deployment: control-plane packaging for evaluation or limited integration only. Host management (system accounts, PHP-FPM, filesystem quotas, web server configuration and the root broker) is not provided inside the container.",
		Remediation: "Use the native systemd install (install.sh) for supported hosting management",
	}
}

func (a *App) checkKernelReadiness() ProductionReadinessCheck {
	if runtime.GOOS != "linux" {
		return ProductionReadinessCheck{Name: "Kernel", Status: "fail", Severity: "critical", Message: "production host must run Linux"}
	}
	if _, err := os.Stat("/proc"); err != nil {
		return ProductionReadinessCheck{Name: "Kernel", Status: "fail", Severity: "critical", Message: "procfs is unavailable: " + err.Error()}
	}
	return ProductionReadinessCheck{Name: "Kernel", Status: "pass", Severity: "info", Message: "Linux kernel and procfs detected"}
}

func (a *App) checkControlPlaneReadiness() ProductionReadinessCheck {
	if a.Jobs == nil {
		return ProductionReadinessCheck{Name: "Control Plane", Status: "fail", Severity: "critical", Message: "durable job store is not initialized"}
	}
	check, err := a.Jobs.ReadinessStatus()
	if err != nil || !check.Ready {
		message := check.Detail
		if message == "" && err != nil {
			message = err.Error()
		}
		return ProductionReadinessCheck{Name: "Control Plane", Status: "fail", Severity: "critical", Message: message, Remediation: "Check control-plane database availability and free disk space; preserve the database before attempting repair"}
	}
	return ProductionReadinessCheck{Name: "Control Plane", Status: "pass", Severity: "info", Message: check.Detail}
}

// Full SQLite verification runs in the background maintenance loop. The
// interactive doctor reports the latest result rather than competing with
// active job transactions by running quick_check synchronously.
func (a *App) checkControlPlaneIntegrityReadiness() ProductionReadinessCheck {
	if a.Jobs == nil || a.Jobs.db == nil {
		return ProductionReadinessCheck{Name: "Control Plane Integrity", Status: "fail", Severity: "critical", Message: "durable control-plane database is unavailable"}
	}
	checkedAt, integrityErr, checked := a.Jobs.IntegrityStatus()
	if !checked {
		return ProductionReadinessCheck{
			Name:        "Control Plane Integrity",
			Status:      "warning",
			Severity:    "warning",
			Message:     "a full SQLite integrity verification has not completed since this process started",
			Remediation: "Wait for the scheduled control-plane integrity check, then run stepanelctl doctor again",
		}
	}
	if integrityErr != nil {
		return ProductionReadinessCheck{
			Name:        "Control Plane Integrity",
			Status:      "fail",
			Severity:    "critical",
			Message:     fmt.Sprintf("full SQLite integrity verification failed at %s: %v", checkedAt.Format(time.RFC3339), integrityErr),
			Remediation: "Stop control-plane mutations and follow the database recovery runbook; do not delete or replace the database",
		}
	}
	age := time.Since(checkedAt)
	if age < 0 {
		return ProductionReadinessCheck{
			Name:        "Control Plane Integrity",
			Status:      "warning",
			Severity:    "warning",
			Message:     "last full SQLite integrity verification is timestamped " + checkedAt.Format(time.RFC3339) + ", which is ahead of the host clock",
			Remediation: "Check host time synchronization and wait for a fresh integrity verification",
		}
	}
	if age > controlPlaneIntegrityFreshness {
		return ProductionReadinessCheck{
			Name:        "Control Plane Integrity",
			Status:      "warning",
			Severity:    "warning",
			Message:     fmt.Sprintf("last full SQLite integrity verification succeeded at %s, but its evidence is stale (%s old)", checkedAt.Format(time.RFC3339), age.Round(time.Minute)),
			Remediation: "Check the control-plane maintenance loop and database availability, then wait for a fresh scheduled integrity verification",
		}
	}
	return ProductionReadinessCheck{
		Name:     "Control Plane Integrity",
		Status:   "pass",
		Severity: "info",
		Message:  "full SQLite integrity verification succeeded at " + checkedAt.Format(time.RFC3339),
	}
}

func (a *App) checkWorkerReadiness() ProductionReadinessCheck {
	if a.Config.WorkerMode != "external" {
		return ProductionReadinessCheck{Name: "Worker", Status: "pass", Severity: "info", Message: "jobs execute in the control-plane process"}
	}
	checks := readinessChecks(a.Config, a.Jobs)
	check, ok := checks["durable_worker"]
	if !ok || !check.Ready {
		message := "external durable worker is unavailable"
		if ok && check.Detail != "" {
			message = check.Detail
		}
		return ProductionReadinessCheck{Name: "Worker", Status: "fail", Severity: "critical", Message: message, Remediation: "Start stepanel-worker and verify its heartbeat"}
	}
	return ProductionReadinessCheck{Name: "Worker", Status: "pass", Severity: "info", Message: check.Detail}
}

func (a *App) checkRootBrokerReadiness() ProductionReadinessCheck {
	check := rootBrokerHealthCheck()
	if check.Ready {
		return ProductionReadinessCheck{Name: "Root Broker", Status: "pass", Severity: "info", Message: check.Detail}
	}
	return ProductionReadinessCheck{Name: "Root Broker", Status: "fail", Severity: "critical", Message: check.Detail, Remediation: "Start the configured stepanel-root broker and verify its socket"}
}

func (a *App) checkWebServerReadiness() ProductionReadinessCheck {
	webserver := strings.ToLower(strings.TrimSpace(a.Config.WebServer))
	allowed := map[string]bool{"apache": true, "apache2": true, "caddy": true, "openlitespeed": true, "lsws": true}
	if !allowed[webserver] {
		return ProductionReadinessCheck{Name: "Web Server", Status: "fail", Severity: "critical", Message: "unsupported web server: " + webserver}
	}
	services := ServiceStatus()
	service := webserver
	if webserver == "apache" {
		service = "apache2"
		if services[service] == "" {
			service = "httpd"
		}
	}
	if state := services[service]; state != "active" && state != "installed" {
		return ProductionReadinessCheck{Name: "Web Server", Status: "fail", Severity: "critical", Message: fmt.Sprintf("%s service state is %s", webserver, state), Remediation: "Start the configured web server and verify its virtual-host configuration"}
	}
	return ProductionReadinessCheck{Name: "Web Server", Status: "pass", Severity: "info", Message: fmt.Sprintf("%s service is %s", webserver, services[service])}
}

func (a *App) checkPHPReadiness() ProductionReadinessCheck {
	if !isExecutableRegularFile(a.Config.SiteCtl) {
		return ProductionReadinessCheck{Name: "PHP", Status: "fail", Severity: "critical", Message: "the configured site helper is not executable", Remediation: "Install stepanel-sitectl and set STEPANEL_SITECTL"}
	}
	return ProductionReadinessCheck{Name: "PHP", Status: "pass", Severity: "info", Message: "site helper is executable; PHP-FPM is managed through the typed helper boundary"}
}

func (a *App) checkBackupStorageReadiness() ProductionReadinessCheck {
	free, err := availableBytes(a.Config.BackupRoot)
	if err != nil {
		return ProductionReadinessCheck{Name: "Backup Storage", Status: "fail", Severity: "critical", Message: err.Error()}
	}
	if free < a.Config.MinFreeBytes {
		return ProductionReadinessCheck{Name: "Backup Storage", Status: "fail", Severity: "critical", Message: fmt.Sprintf("%d bytes free; minimum is %d", free, a.Config.MinFreeBytes)}
	}
	return ProductionReadinessCheck{Name: "Backup Storage", Status: "pass", Severity: "info", Message: fmt.Sprintf("%d bytes free", free)}
}

func (a *App) checkDiskSpaceReadiness() ProductionReadinessCheck {
	free, err := availableBytes(a.Config.WebRoot)
	if err != nil {
		return ProductionReadinessCheck{Name: "Disk Space", Status: "fail", Severity: "critical", Message: err.Error()}
	}
	if free < a.Config.MinFreeBytes {
		return ProductionReadinessCheck{Name: "Disk Space", Status: "fail", Severity: "critical", Message: fmt.Sprintf("%d bytes free on %s; minimum is %d", free, a.Config.WebRoot, a.Config.MinFreeBytes)}
	}
	return ProductionReadinessCheck{Name: "Disk Space", Status: "pass", Severity: "info", Message: fmt.Sprintf("%d bytes free on %s", free, a.Config.WebRoot)}
}

func (a *App) checkDNSReadiness() ProductionReadinessCheck {
	capability := a.checkDNSCapability()
	if capability.Mode == CapabilityAvailable {
		return ProductionReadinessCheck{Name: "DNS", Status: "pass", Severity: "info", Message: capability.Reason}
	}
	return ProductionReadinessCheck{Name: "DNS", Status: "warning", Severity: "warning", Message: capability.Reason, Remediation: "Validate each production domain and configure provider credentials for automated DNS changes"}
}

func checkClockReadiness() ProductionReadinessCheck {
	if _, err := exec.LookPath("timedatectl"); err != nil {
		return ProductionReadinessCheck{Name: "Clock Synchronization", Status: "warning", Severity: "warning", Message: "timedatectl is unavailable; clock synchronization was not verified"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "timedatectl", "show", "--property=NTPSynchronized", "--value").Output()
	if err == nil && strings.TrimSpace(string(output)) == "yes" {
		return ProductionReadinessCheck{Name: "Clock Synchronization", Status: "pass", Severity: "info", Message: "system time is synchronized"}
	}
	return ProductionReadinessCheck{Name: "Clock Synchronization", Status: "warning", Severity: "warning", Message: "system time synchronization could not be verified", Remediation: "Enable and verify systemd-timesyncd, chrony, or another trusted time source"}
}

// checkFilesystemQuotaReadiness checks if filesystem quotas are enforced
func (a *App) checkFilesystemQuotaReadiness() ProductionReadinessCheck {
	if a.Config.WebRoot == "" {
		return ProductionReadinessCheck{
			Name:     "Filesystem Quotas",
			Status:   "fail",
			Severity: "critical",
			Message:  "STEPANEL_WEB_ROOT is not configured",
		}
	}

	// Select the same longest containing mount used by startup validation; a
	// shorter parent mount must not make a separately mounted sites tree look
	// quota-enabled.
	bestMount := ""
	bestOptions := ""
	if mounts, err := os.ReadFile("/proc/mounts"); err == nil {
		for _, line := range strings.Split(string(mounts), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 4 {
				continue
			}
			mountpoint := fields[1]
			containsWebRoot := mountpoint == "/" || mountpoint == a.Config.WebRoot || strings.HasPrefix(a.Config.WebRoot, mountpoint+"/")
			if containsWebRoot && len(mountpoint) >= len(bestMount) {
				bestMount, bestOptions = mountpoint, fields[3]
			}
		}
	}

	if hasUserQuotaMountOption(bestOptions) {
		return ProductionReadinessCheck{
			Name:     "Filesystem Quotas",
			Status:   "pass",
			Severity: "info",
			Message:  "User filesystem quota options enabled on STEPANEL_WEB_ROOT (" + bestMount + ")",
		}
	}

	return ProductionReadinessCheck{
		Name:        "Filesystem Quotas",
		Status:      "fail",
		Severity:    "critical",
		Message:     "STEPANEL_WEB_ROOT does not have user quota support enabled (usrquota/uquota/usrjquota)",
		Remediation: "Enable user quotas on mount: mount -o remount,usrquota /var/www or update /etc/fstab",
	}
}

// checkEncryptionKeysReadiness checks encryption key configuration
func (a *App) checkEncryptionKeysReadiness() ProductionReadinessCheck {
	if a.Config.EnvironmentKey == "" || a.Config.BackupSigningKey == "" {
		return ProductionReadinessCheck{
			Name:     "Encryption Keys",
			Status:   "fail",
			Severity: "critical",
			Message:  "Required encryption keys not configured (STEPANEL_ENVIRONMENT_KEY or STEPANEL_BACKUP_SIGNING_KEY)",
		}
	}

	return ProductionReadinessCheck{
		Name:     "Encryption Keys",
		Status:   "pass",
		Severity: "info",
		Message:  "Required encryption keys are configured",
	}
}

// checkOfflineBackupReadiness checks offsite backup configuration
func (a *App) checkOfflineBackupReadiness() ProductionReadinessCheck {
	if !a.Config.RequireOffsiteBackup || a.Config.OffsiteTarget == "" {
		return ProductionReadinessCheck{
			Name:        "Offsite Backups",
			Status:      "fail",
			Severity:    "critical",
			Message:     "Offsite backup enforcement not configured",
			Remediation: "Set STEPANEL_REQUIRE_OFFSITE_BACKUP=1 and configure STEPANEL_OFFSITE_TARGET",
		}
	}

	return ProductionReadinessCheck{
		Name:     "Offsite Backups",
		Status:   "pass",
		Severity: "info",
		Message:  "Offsite backups required and configured",
	}
}

// checkSafetyBypassReadiness fails while any production invariant is bypassed,
// so a lab-only setting cannot quietly persist on a production host.
func checkSafetyBypassReadiness() ProductionReadinessCheck {
	bypasses := activeSafetyBypasses()
	if len(bypasses) == 0 {
		return ProductionReadinessCheck{Name: "Safety Bypasses", Status: "pass", Severity: "info", Message: "No production safety invariants are bypassed"}
	}
	return ProductionReadinessCheck{
		Name:        "Safety Bypasses",
		Status:      "fail",
		Severity:    "critical",
		Message:     "Unsafe lab mode is active: " + strings.Join(bypasses, ", "),
		Remediation: "Remove these variables from /etc/ste-panel.env and rerun sudo ./install.sh without --unsafe-lab",
	}
}

// checkTLSReadiness checks TLS configuration
func (a *App) checkTLSReadiness() ProductionReadinessCheck {
	if a.Config.TLSCertFile == "" || a.Config.TLSKeyFile == "" {
		if !a.Config.TLSAlreadyTerminated {
			return ProductionReadinessCheck{
				Name:        "TLS/HTTPS",
				Status:      "fail",
				Severity:    "critical",
				Message:     "Application TLS not configured and TLS not terminated by reverse proxy",
				Remediation: "Either provide STEPANEL_TLS_CERT_FILE and STEPANEL_TLS_KEY_FILE, or set STEPANEL_TLS_TERMINATED=1 if using a reverse proxy",
			}
		}

		return ProductionReadinessCheck{
			Name:     "TLS/HTTPS",
			Status:   "pass",
			Severity: "info",
			Message:  "TLS terminated by reverse proxy",
		}
	}

	return ProductionReadinessCheck{
		Name:     "TLS/HTTPS",
		Status:   "pass",
		Severity: "info",
		Message:  "Application TLS configured",
	}
}

// migrationDoctor handles migration analysis requests
func (a *App) migrationDoctor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Only administrators can use Migration Doctor
	if !a.Auth.IsAdministrator(r) {
		http.Error(w, "unauthorized", http.StatusForbidden)
		return
	}

	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	var req migrationAnalysisRequest
	if err := decodeJSON(w, r, 8192, &req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	// Validate request
	if req.SourceSSHHost == "" {
		http.Error(w, "source_ssh_host is required", http.StatusBadRequest)
		return
	}

	if req.SourceSSHPort == 0 {
		req.SourceSSHPort = 22
	}

	if req.SourceSSHUser == "" {
		req.SourceSSHUser = "root"
	}
	if req.SourceSSHKey != "" && len(a.Config.AccountKey) < 32 {
		http.Error(w, "source_ssh_key requires STEPANEL_ACCOUNT_KEY so the durable job can encrypt it", http.StatusUnprocessableEntity)
		return
	}
	operationKey, err := requestOperationKey(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}

	// Start analysis job
	jobPayload, err := json.Marshal(req)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	job, _, err := a.Jobs.EnqueueIdempotent("migration.analysis", a.administratorJobOwner(), operationKey, jobPayload, 1)
	if err != nil {
		writeJobEnqueueError(w, err, "could not create analysis job: "+err.Error())
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id":  job.ID,
		"status":  "analysis_in_progress",
		"message": fmt.Sprintf("Analyzing migration from %s to %s", req.SourceSSHHost, req.DestinationHostname),
	})
}

// migrationAnalysisStatus returns the current status of an analysis job
func (a *App) migrationAnalysisStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !a.Auth.IsAdministrator(r) {
		http.Error(w, "unauthorized", http.StatusForbidden)
		return
	}

	jobID := strings.TrimSpace(r.URL.Query().Get("job_id"))
	if jobID == "" {
		http.Error(w, "job_id parameter required", http.StatusBadRequest)
		return
	}

	job, exists, err := a.Jobs.GetWithError(jobID)
	if err != nil {
		http.Error(w, "migration analysis is temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if !exists {
		http.Error(w, "job not found", http.StatusNotFound)
		return
	}

	writeJSON(w, http.StatusOK, migrationAnalysisStatusPayload(jobID, job))
}

// handleMigrationAnalysisJob executes a migration analysis in the background
func (a *App) handleMigrationAnalysisJob(r *Job) ([]byte, error) {
	var req migrationAnalysisRequest
	if err := json.Unmarshal(r.Payload, &req); err != nil {
		return nil, fmt.Errorf("decode migration analysis request: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	source, err := inspectMigrationSource(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("inspect source server: %w", err)
	}
	analysis := doctor.NewAnalyzer().Analyze(source, a.localMigrationInventory())
	analysis.Mode = "real"
	analysis.DataSource = "actual-server-scan"

	result := migrationAnalysisResponse{
		Analysis: *analysis,
	}

	TelemetryAudit(a.Config.AuditLog, "system", "migration.analysis.completed",
		fmt.Sprintf("%s -> %s", req.SourceSSHHost, req.DestinationHostname),
		fmt.Sprintf("source scan completed: blockers=%d warnings=%d", len(analysis.Blockers), len(analysis.Warnings)))

	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode migration analysis result: %w", err)
	}

	return output, nil
}

// resourceStatus handles resource utilization requests
func (a *App) resourceStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	status := a.ResourceBudget.Status()

	response := map[string]any{
		"timestamp":       time.Now().UTC(),
		"resource_budget": status,
		// Free space promised to in-progress uploads but not yet written.
		"upload_capacity_reserved_bytes": map[string]uint64{
			"import_root": a.capacityLedger().heldBytes(a.Config.ImportRoot),
			"sites":       a.capacityLedger().heldBytes(filepath.Join(a.Config.WebRoot, "sites")),
		},
		"event_streams": a.streams.status(),
	}

	writeJSON(w, http.StatusOK, response)
}
