package stepanel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cyberducttape/StePanel/internal/audit"
	"github.com/cyberducttape/StePanel/internal/configdrift"
	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/recovery"
)

// Metrics contains the small, dependency-free Prometheus surface exposed by
// StePanel. Keeping the counters in-process makes the control plane observable
// even in minimal installations without a metrics SDK or sidecar.
type Metrics struct {
	restoresStarted      atomic.Uint64
	restoresCompleted    atomic.Uint64
	restoresFailed       atomic.Uint64
	activeRestores       atomic.Int64
	httpRequests         atomic.Uint64
	httpErrors           atomic.Uint64
	httpDurationNanos    atomic.Uint64
	httpStatus           [6]atomic.Uint64
	httpDurationBuckets  [12]atomic.Uint64
	stateErrors          [5]atomic.Uint64
	sqliteBusyErrors     atomic.Uint64
	uploadsStaged        atomic.Uint64
	uploadBytes          atomic.Uint64
	uploadRejections     [len(uploadRejectReasons)]atomic.Uint64
	oauthLimitRejections [len(oauthLimitReasons)]atomic.Uint64
	streamsOpened        atomic.Uint64
	streamsRejected      atomic.Uint64
	activeStreams        atomic.Int64
	// Visitor-confirmation reconciliation (domain_visitor_reconciler.go).
	visitorSweepRoutes        atomic.Int64
	visitorSweepDurationNanos atomic.Int64
	visitorSweeps             atomic.Uint64
	visitorWithdrawals        atomic.Uint64
	visitorWithdrawalFailures atomic.Uint64
	visitorWithdrawalsPending atomic.Int64
	// visitorWithdrawalOldestUnix is when the oldest pending withdrawal was
	// first held (Unix seconds), 0 when none is pending.
	visitorWithdrawalOldestUnix  atomic.Int64
	visitorWithdrawalSpoolErrors atomic.Uint64
	hostReconcilePasses          atomic.Uint64
	hostReconcileFailures        atomic.Uint64
	hostReconcilePending         atomic.Int64
}

// ObserveHostReconcile records the latest durable host reconciliation state.
func (m *Metrics) ObserveHostReconcile(pending int, err error) {
	if m == nil {
		return
	}
	m.hostReconcilePasses.Add(1)
	m.hostReconcilePending.Store(int64(pending))
	if err != nil {
		m.hostReconcileFailures.Add(1)
	}
}

// ObserveVisitorConfirmationSweep records one sweep: how many live
// confirmations it observed and how long it took.
func (m *Metrics) ObserveVisitorConfirmationSweep(routes int, duration time.Duration) {
	if m == nil {
		return
	}
	m.visitorSweeps.Add(1)
	m.visitorSweepRoutes.Store(int64(routes))
	m.visitorSweepDurationNanos.Store(int64(duration))
}

// VisitorConfirmationWithdrawn counts a withdrawn confirmation.
func (m *Metrics) VisitorConfirmationWithdrawn() {
	if m == nil {
		return
	}
	m.visitorWithdrawals.Add(1)
}

// VisitorWithdrawalFailed counts a withdrawal that could not be saved; it
// is held as pending (domain_visitor_reconciler.go) and retried.
func (m *Metrics) VisitorWithdrawalFailed() {
	if m == nil {
		return
	}
	m.visitorWithdrawalFailures.Add(1)
}

// SetVisitorWithdrawalsPending records how many contradicted confirmations
// are held as withdrawn while their withdrawal is not yet saved, and when
// the oldest of them was first held (zero when none is).
func (m *Metrics) SetVisitorWithdrawalsPending(n int, oldest time.Time) {
	if m == nil {
		return
	}
	m.visitorWithdrawalsPending.Store(int64(n))
	if oldest.IsZero() {
		m.visitorWithdrawalOldestUnix.Store(0)
	} else {
		m.visitorWithdrawalOldestUnix.Store(oldest.Unix())
	}
}

// VisitorWithdrawalSpoolFailed counts a pending withdrawal that could not
// be written to the spool, so it is held in memory only.
func (m *Metrics) VisitorWithdrawalSpoolFailed() {
	if m == nil {
		return
	}
	m.visitorWithdrawalSpoolErrors.Add(1)
}

// Upload rejection reasons are a bounded label set for
// stepanel_upload_rejections_total.
const (
	uploadRejectCapacity = iota
	uploadRejectTooLarge
	uploadRejectStalled
	uploadRejectLength
	uploadRejectInvalid
	uploadRejectInternal
)

var uploadRejectReasons = [...]string{"capacity", "too_large", "stalled", "length_required", "invalid", "internal"}
var oauthLimitReasons = [...]string{"source", "client_source", "inflight"}

// ObserveOAuthLimitRejection records a bounded-label OAuth authorization
// admission rejection.
func (m *Metrics) ObserveOAuthLimitRejection(reason string) {
	if m == nil {
		return
	}
	for i, candidate := range oauthLimitReasons {
		if reason == candidate {
			m.oauthLimitRejections[i].Add(1)
			return
		}
	}
}

var httpDurationBounds = [...]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
var stateMetricCategories = [...]string{"temporary", "persistence", "corruption", "cleanup", "unsupported"}

func (m *Metrics) ObserveStateError(category string) {
	if m == nil {
		return
	}
	for i, candidate := range stateMetricCategories {
		if strings.EqualFold(strings.TrimSpace(category), candidate) {
			m.stateErrors[i].Add(1)
			return
		}
	}
}

func (m *Metrics) ObserveSQLiteError(err error) {
	if m == nil || err == nil {
		return
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "sqlite_busy") || strings.Contains(message, "database is locked") || strings.Contains(message, "database table is locked") {
		m.sqliteBusyErrors.Add(1)
	}
}

func (m *Metrics) ObserveHTTP(status int, duration time.Duration) {
	if m == nil {
		return
	}
	if duration < 0 {
		duration = 0
	}
	m.httpRequests.Add(1)
	if status >= 500 {
		m.httpErrors.Add(1)
	}
	m.httpDurationNanos.Add(uint64(duration))
	bucket := status / 100
	if bucket >= 1 && bucket <= 5 {
		m.httpStatus[bucket].Add(1)
	}
	seconds := duration.Seconds()
	for i, bound := range httpDurationBounds {
		if seconds <= bound {
			m.httpDurationBuckets[i].Add(1)
		}
	}
	// The final bucket is the +Inf bucket and therefore counts every request.
	m.httpDurationBuckets[len(httpDurationBounds)].Add(1)
}

func NewMetrics() *Metrics { return &Metrics{} }

// ObserveUploadStaged records an archive streamed into its staged object.
func (m *Metrics) ObserveUploadStaged(bytes int64) {
	if m == nil || bytes < 0 {
		return
	}
	m.uploadsStaged.Add(1)
	m.uploadBytes.Add(uint64(bytes))
}

// ObserveUploadRejected records an upload refused at admission or while
// streaming, by bounded reason.
func (m *Metrics) ObserveUploadRejected(reason int) {
	if m == nil || reason < 0 || reason >= len(uploadRejectReasons) {
		return
	}
	m.uploadRejections[reason].Add(1)
}

// StreamOpened and StreamClosed track long-lived event streams. Streams are
// kept out of the HTTP duration histogram, where their 30-minute lifetimes
// would swamp request latency.
func (m *Metrics) StreamOpened() {
	if m == nil {
		return
	}
	m.streamsOpened.Add(1)
	m.activeStreams.Add(1)
}

func (m *Metrics) StreamClosed() {
	if m == nil {
		return
	}
	m.activeStreams.Add(-1)
}

// StreamRejected records a stream refused by the concurrency limits.
func (m *Metrics) StreamRejected() {
	if m == nil {
		return
	}
	m.streamsRejected.Add(1)
}

func (m *Metrics) RestoreStarted() {
	if m == nil {
		return
	}
	m.restoresStarted.Add(1)
	m.activeRestores.Add(1)
}

func (m *Metrics) RestoreFinished(err error) {
	if m == nil {
		return
	}
	m.activeRestores.Add(-1)
	if err != nil {
		m.restoresFailed.Add(1)
		return
	}
	m.restoresCompleted.Add(1)
}

func (m *Metrics) Write(w io.Writer) {
	if m == nil {
		return
	}
	_, _ = fmt.Fprintf(w, "# HELP stepanel_up StePanel process health\n# TYPE stepanel_up gauge\nstepanel_up 1\n")
	_, _ = fmt.Fprintf(w, "# HELP stepanel_restore_jobs_started_total Restore jobs accepted\n# TYPE stepanel_restore_jobs_started_total counter\nstepanel_restore_jobs_started_total %d\n", m.restoresStarted.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_restore_jobs_completed_total Restore jobs completed successfully\n# TYPE stepanel_restore_jobs_completed_total counter\nstepanel_restore_jobs_completed_total %d\n", m.restoresCompleted.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_restore_jobs_failed_total Restore jobs that failed\n# TYPE stepanel_restore_jobs_failed_total counter\nstepanel_restore_jobs_failed_total %d\n", m.restoresFailed.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_restore_jobs_active Current restore jobs\n# TYPE stepanel_restore_jobs_active gauge\nstepanel_restore_jobs_active %d\n", m.activeRestores.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_http_requests_total HTTP requests served\n# TYPE stepanel_http_requests_total counter\nstepanel_http_requests_total %d\n", m.httpRequests.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_http_errors_total HTTP 5xx responses\n# TYPE stepanel_http_errors_total counter\nstepanel_http_errors_total %d\n", m.httpErrors.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_http_request_duration_seconds_total Cumulative HTTP request duration\n# TYPE stepanel_http_request_duration_seconds_total counter\nstepanel_http_request_duration_seconds_total %.6f\n", float64(m.httpDurationNanos.Load())/float64(time.Second))
	_, _ = fmt.Fprintf(w, "# HELP stepanel_http_responses_total HTTP responses by status class\n# TYPE stepanel_http_responses_total counter\n")
	for bucket := 1; bucket <= 5; bucket++ {
		_, _ = fmt.Fprintf(w, "stepanel_http_responses_total{class=\"%dxx\"} %d\n", bucket, m.httpStatus[bucket].Load())
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_http_request_duration_seconds HTTP request duration histogram")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_http_request_duration_seconds histogram")
	for i, bound := range httpDurationBounds {
		_, _ = fmt.Fprintf(w, "stepanel_http_request_duration_seconds_bucket{le=\"%g\"} %d\n", bound, m.httpDurationBuckets[i].Load())
	}
	_, _ = fmt.Fprintf(w, "stepanel_http_request_duration_seconds_bucket{le=\"+Inf\"} %d\n", m.httpDurationBuckets[len(httpDurationBounds)].Load())
	_, _ = fmt.Fprintf(w, "stepanel_http_request_duration_seconds_sum %.6f\n", float64(m.httpDurationNanos.Load())/float64(time.Second))
	_, _ = fmt.Fprintf(w, "stepanel_http_request_duration_seconds_count %d\n", m.httpRequests.Load())
	_, _ = fmt.Fprintln(w, "# HELP stepanel_state_errors_total Durable operation errors by bounded category")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_state_errors_total counter")
	for i, category := range stateMetricCategories {
		_, _ = fmt.Fprintf(w, "stepanel_state_errors_total{category=\"%s\"} %d\n", category, m.stateErrors[i].Load())
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_sqlite_busy_errors_total SQLite busy or locked errors observed by durable state paths")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_sqlite_busy_errors_total counter")
	_, _ = fmt.Fprintf(w, "stepanel_sqlite_busy_errors_total %d\n", m.sqliteBusyErrors.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_uploads_staged_total Archive uploads streamed into a staged object\n# TYPE stepanel_uploads_staged_total counter\nstepanel_uploads_staged_total %d\n", m.uploadsStaged.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_upload_bytes_total Archive bytes streamed into staged objects\n# TYPE stepanel_upload_bytes_total counter\nstepanel_upload_bytes_total %d\n", m.uploadBytes.Load())
	_, _ = fmt.Fprintln(w, "# HELP stepanel_upload_rejections_total Archive uploads refused at admission or while streaming, by reason")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_upload_rejections_total counter")
	for i, reason := range uploadRejectReasons {
		_, _ = fmt.Fprintf(w, "stepanel_upload_rejections_total{reason=\"%s\"} %d\n", reason, m.uploadRejections[i].Load())
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_oauth_authorization_rejections_total OAuth authorization requests refused by admission controls, by bounded reason")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_oauth_authorization_rejections_total counter")
	for i, reason := range oauthLimitReasons {
		_, _ = fmt.Fprintf(w, "stepanel_oauth_authorization_rejections_total{reason=\"%s\"} %d\n", reason, m.oauthLimitRejections[i].Load())
	}
	_, _ = fmt.Fprintf(w, "# HELP stepanel_event_streams_opened_total Server-sent event streams accepted\n# TYPE stepanel_event_streams_opened_total counter\nstepanel_event_streams_opened_total %d\n", m.streamsOpened.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_event_streams_rejected_total Server-sent event streams refused by concurrency limits\n# TYPE stepanel_event_streams_rejected_total counter\nstepanel_event_streams_rejected_total %d\n", m.streamsRejected.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_event_streams_active Open server-sent event streams\n# TYPE stepanel_event_streams_active gauge\nstepanel_event_streams_active %d\n", m.activeStreams.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_visitor_confirmation_sweeps_total Visitor-confirmation sweeps completed\n# TYPE stepanel_visitor_confirmation_sweeps_total counter\nstepanel_visitor_confirmation_sweeps_total %d\n", m.visitorSweeps.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_visitor_confirmation_sweep_routes Live confirmations observed by the last sweep\n# TYPE stepanel_visitor_confirmation_sweep_routes gauge\nstepanel_visitor_confirmation_sweep_routes %d\n", m.visitorSweepRoutes.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_visitor_confirmation_sweep_duration_seconds Duration of the last visitor-confirmation sweep\n# TYPE stepanel_visitor_confirmation_sweep_duration_seconds gauge\nstepanel_visitor_confirmation_sweep_duration_seconds %.6f\n", float64(m.visitorSweepDurationNanos.Load())/float64(time.Second))
	_, _ = fmt.Fprintf(w, "# HELP stepanel_visitor_confirmations_withdrawn_total Visitor confirmations withdrawn because current evidence contradicted them\n# TYPE stepanel_visitor_confirmations_withdrawn_total counter\nstepanel_visitor_confirmations_withdrawn_total %d\n", m.visitorWithdrawals.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_visitor_confirmation_withdrawal_failures_total Contradicted visitor confirmations whose withdrawal could not be saved\n# TYPE stepanel_visitor_confirmation_withdrawal_failures_total counter\nstepanel_visitor_confirmation_withdrawal_failures_total %d\n", m.visitorWithdrawalFailures.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_visitor_confirmation_withdrawals_pending Contradicted visitor confirmations treated as withdrawn while the withdrawal is not yet saved\n# TYPE stepanel_visitor_confirmation_withdrawals_pending gauge\nstepanel_visitor_confirmation_withdrawals_pending %d\n", m.visitorWithdrawalsPending.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_visitor_confirmation_withdrawal_oldest_pending_timestamp_seconds When the oldest pending visitor-confirmation withdrawal was first held (Unix time), 0 when none is pending\n# TYPE stepanel_visitor_confirmation_withdrawal_oldest_pending_timestamp_seconds gauge\nstepanel_visitor_confirmation_withdrawal_oldest_pending_timestamp_seconds %d\n", m.visitorWithdrawalOldestUnix.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_visitor_confirmation_withdrawal_spool_failures_total Pending visitor-confirmation withdrawals that could not be written to the recovery spool and were held in memory only\n# TYPE stepanel_visitor_confirmation_withdrawal_spool_failures_total counter\nstepanel_visitor_confirmation_withdrawal_spool_failures_total %d\n", m.visitorWithdrawalSpoolErrors.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_host_reconciliation_passes_total Durable host reconciliation passes\n# TYPE stepanel_host_reconciliation_passes_total counter\nstepanel_host_reconciliation_passes_total %d\n", m.hostReconcilePasses.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_host_reconciliation_failures_total Host reconciliation passes that left durable desired state unapplied\n# TYPE stepanel_host_reconciliation_failures_total counter\nstepanel_host_reconciliation_failures_total %d\n", m.hostReconcileFailures.Load())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_host_reconciliation_pending_domains Current host reconciliation domains with unapplied desired state\n# TYPE stepanel_host_reconciliation_pending_domains gauge\nstepanel_host_reconciliation_pending_domains %d\n", m.hostReconcilePending.Load())
}

func writeReadinessMetrics(w io.Writer, checks map[string]ReadinessCheck) {
	_, _ = fmt.Fprintln(w, "# HELP stepanel_readiness_check_ready Whether a readiness check currently passes")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_readiness_check_ready gauge")
	for name, check := range checks {
		value := 0
		if check.Ready {
			value = 1
		}
		_, _ = fmt.Fprintf(w, "stepanel_readiness_check_ready{check=\"%s\"} %d\n", name, value)
	}
}

func writeJobMetrics(w io.Writer, jobs *Jobs) {
	stats := JobQueueStats{}
	inventoryErrors := 0
	if jobs != nil {
		var err error
		stats, err = jobs.QueueStats()
		if err != nil {
			inventoryErrors = 1
		}
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_jobs_queued Current durable jobs waiting for a worker")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_jobs_queued gauge")
	_, _ = fmt.Fprintf(w, "stepanel_jobs_queued %d\n", stats.Queued)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_jobs_running Current durable jobs held by workers")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_jobs_running gauge")
	_, _ = fmt.Fprintf(w, "stepanel_jobs_running %d\n", stats.Running)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_jobs_dead_letter Jobs requiring operator review")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_jobs_dead_letter gauge")
	_, _ = fmt.Fprintf(w, "stepanel_jobs_dead_letter %d\n", stats.DeadLetter)
	oldestQueuedAge := 0.0
	if !stats.OldestQueuedAt.IsZero() {
		oldestQueuedAge = time.Since(stats.OldestQueuedAt).Seconds()
		if oldestQueuedAge < 0 {
			oldestQueuedAge = 0
		}
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_jobs_oldest_queued_age_seconds Age of the oldest queued durable job")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_jobs_oldest_queued_age_seconds gauge")
	_, _ = fmt.Fprintf(w, "stepanel_jobs_oldest_queued_age_seconds %.0f\n", oldestQueuedAge)
	oldestDeadLetterAge := 0.0
	if !stats.OldestDeadLetterAt.IsZero() {
		oldestDeadLetterAge = max(time.Since(stats.OldestDeadLetterAt).Seconds(), 0)
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_jobs_dead_letter_oldest_age_seconds Age of the oldest dead-letter job awaiting operator review")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_jobs_dead_letter_oldest_age_seconds gauge")
	_, _ = fmt.Fprintf(w, "stepanel_jobs_dead_letter_oldest_age_seconds %.0f\n", oldestDeadLetterAge)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_jobs_inventory_errors Whether durable job inventory collection failed")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_jobs_inventory_errors gauge")
	_, _ = fmt.Fprintf(w, "stepanel_jobs_inventory_errors %d\n", inventoryErrors)
}

func writeOperatorNotificationMetrics(w io.Writer, store *operatorNotificationStore, cfg Config) {
	up, pending, failures, oldestAge := 0, 0, 0, int64(0)
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		status, err := store.status(ctx, cfg)
		cancel()
		if err == nil {
			up, pending, failures, oldestAge = 1, status.Pending, status.FailedDeliveries, status.OldestPendingAge
		}
	}
	_, _ = fmt.Fprintf(w, "# HELP stepanel_operator_notification_outbox_up Whether notification outbox status was read\n# TYPE stepanel_operator_notification_outbox_up gauge\nstepanel_operator_notification_outbox_up %d\n", up)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_operator_notifications_pending Required alert channel deliveries still pending\n# TYPE stepanel_operator_notifications_pending gauge\nstepanel_operator_notifications_pending %d\n", pending)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_operator_notifications_failed Deliveries with a recorded failure\n# TYPE stepanel_operator_notifications_failed gauge\nstepanel_operator_notifications_failed %d\n", failures)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_operator_notifications_oldest_pending_age_seconds Age of the oldest undelivered alert\n# TYPE stepanel_operator_notifications_oldest_pending_age_seconds gauge\nstepanel_operator_notifications_oldest_pending_age_seconds %d\n", oldestAge)
}

func writeAuditOutboxMetrics(w io.Writer, store *auditOutboxStore) {
	up, pending, unresolved, oldestAge := 0, 0, 0, int64(0)
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer cancel()
		var oldest sql.NullInt64
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(created_at) FROM audit_outbox WHERE delivered_at IS NULL`).Scan(&pending, &oldest); err == nil {
			up = 1
			count, err := store.unresolvedSecurityAuditOperations(ctx, time.Now().UTC())
			if err != nil {
				up = 0
			}
			unresolved = count
			if oldest.Valid {
				oldestAge = int64(time.Since(time.Unix(0, oldest.Int64)).Seconds())
				if oldestAge < 0 {
					oldestAge = 0
				}
			}
		}
	}
	_, _ = fmt.Fprintf(w, "# HELP stepanel_audit_outbox_up Whether audit outbox status was read\n# TYPE stepanel_audit_outbox_up gauge\nstepanel_audit_outbox_up %d\n", up)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_audit_outbox_pending Undelivered durable audit events\n# TYPE stepanel_audit_outbox_pending gauge\nstepanel_audit_outbox_pending %d\n", pending)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_audit_outbox_oldest_pending_age_seconds Age of the oldest unpublished audit event\n# TYPE stepanel_audit_outbox_oldest_pending_age_seconds gauge\nstepanel_audit_outbox_oldest_pending_age_seconds %d\n", oldestAge)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_security_audit_outcomes_unresolved Security operations whose outcome write failed or that stayed pending past the longest operation bound; in-flight operations are excluded\n# TYPE stepanel_security_audit_outcomes_unresolved gauge\nstepanel_security_audit_outcomes_unresolved %d\n", unresolved)
}

// writeAuditWriterMetrics exposes audit append latency so contention on the
// serialized audit writer can be measured before changing its design.
func writeAuditWriterMetrics(w io.Writer, h audit.Health) {
	_, _ = fmt.Fprintf(w, "# HELP stepanel_audit_write_duration_seconds Time spent appending audit events while holding the writer lock\n# TYPE stepanel_audit_write_duration_seconds summary\nstepanel_audit_write_duration_seconds_sum %g\nstepanel_audit_write_duration_seconds_count %d\n", h.WriteTime.Seconds(), h.Writes)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_audit_lock_wait_seconds Time audit appends waited for the in-process writer lock\n# TYPE stepanel_audit_lock_wait_seconds summary\nstepanel_audit_lock_wait_seconds_sum %g\nstepanel_audit_lock_wait_seconds_count %d\n", h.LockWait.Seconds(), h.Writes)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_audit_write_failures_total Audit appends that failed since startup\n# TYPE stepanel_audit_write_failures_total counter\nstepanel_audit_write_failures_total %d\n", h.FailureCount)
}

func writeControlPlaneStorageMetrics(w io.Writer, db *sql.DB, path string, maxBytes int64) {
	up, logicalBytes, physicalBytes, limitBytes := 0, int64(0), int64(0), maxBytes
	if db != nil && maxBytes > 0 {
		var pages, pageSize, maxPages int64
		if db.QueryRow(`PRAGMA page_count`).Scan(&pages) == nil && db.QueryRow(`PRAGMA page_size`).Scan(&pageSize) == nil && db.QueryRow(`PRAGMA max_page_count`).Scan(&maxPages) == nil && pageSize > 0 {
			up = 1
			logicalBytes = pages * pageSize
			limitBytes = maxPages * pageSize
			for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
				if info, err := os.Stat(candidate); err == nil {
					physicalBytes += info.Size()
				}
			}
		}
	}
	ratio := 0.0
	if limitBytes > 0 {
		ratio = float64(logicalBytes) / float64(limitBytes)
	}
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_database_up Whether SQLite size statistics were collected\n# TYPE stepanel_control_plane_database_up gauge\nstepanel_control_plane_database_up %d\n", up)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_database_logical_bytes SQLite page bytes currently allocated\n# TYPE stepanel_control_plane_database_logical_bytes gauge\nstepanel_control_plane_database_logical_bytes %d\n", logicalBytes)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_database_physical_bytes Main database, WAL, and shared-memory file sizes\n# TYPE stepanel_control_plane_database_physical_bytes gauge\nstepanel_control_plane_database_physical_bytes %d\n", physicalBytes)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_database_limit_bytes Configured SQLite maximum page allocation\n# TYPE stepanel_control_plane_database_limit_bytes gauge\nstepanel_control_plane_database_limit_bytes %d\n", limitBytes)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_database_limit_ratio Fraction of configured maximum SQLite page allocation used\n# TYPE stepanel_control_plane_database_limit_ratio gauge\nstepanel_control_plane_database_limit_ratio %.6f\n", ratio)
	writeControlPlanePoolMetrics(w, db)
}

// writeControlPlanePoolMetrics exposes how long requests wait for the
// control-plane connection; sustained waits mean one slow operation is
// delaying unrelated ones.
func writeControlPlanePoolMetrics(w io.Writer, db *sql.DB) {
	var stats sql.DBStats
	if db != nil {
		stats = db.Stats()
	}
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_db_connection_waits_total Requests that waited for a control-plane database connection\n# TYPE stepanel_control_plane_db_connection_waits_total counter\nstepanel_control_plane_db_connection_waits_total %d\n", stats.WaitCount)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_db_connection_wait_seconds_total Total time spent waiting for a control-plane database connection\n# TYPE stepanel_control_plane_db_connection_wait_seconds_total counter\nstepanel_control_plane_db_connection_wait_seconds_total %.6f\n", stats.WaitDuration.Seconds())
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_db_connections_in_use Control-plane database connections currently in use\n# TYPE stepanel_control_plane_db_connections_in_use gauge\nstepanel_control_plane_db_connections_in_use %d\n", stats.InUse)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_control_plane_db_connections_max Configured maximum control-plane database connections\n# TYPE stepanel_control_plane_db_connections_max gauge\nstepanel_control_plane_db_connections_max %d\n", stats.MaxOpenConnections)
}

// writeCapacityReservationMetrics exposes durable admission holds without
// publishing customer paths, workflow names, or reservation identifiers. The
// device label is the Linux st_dev value already used by the ledger, keeping
// reservations on different filesystems distinguishable.
func writeCapacityReservationMetrics(w io.Writer, db *sql.DB) {
	type reservationStats struct {
		device        int64
		count         int64
		bytes         int64
		oldestCreated sql.NullInt64
	}
	up := 0
	items := make([]reservationStats, 0, 4)
	if db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		rows, err := db.QueryContext(ctx, `SELECT device, COUNT(*), COALESCE(SUM(bytes), 0), MIN(created_at)
			FROM capacity_reservations GROUP BY device ORDER BY device`)
		if err == nil {
			up = 1
			for rows.Next() {
				var item reservationStats
				if err = rows.Scan(&item.device, &item.count, &item.bytes, &item.oldestCreated); err != nil {
					up = 0
					items = items[:0]
					break
				}
				items = append(items, item)
			}
			if err == nil {
				err = rows.Err()
			}
			if closeErr := rows.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				up = 0
				items = items[:0]
			}
		}
		cancel()
	}
	var count, reservedBytes int64
	var oldestAge int64
	for _, item := range items {
		count += item.count
		reservedBytes += item.bytes
		age := int64(0)
		if item.oldestCreated.Valid {
			age = max(int64(time.Now().Unix()-item.oldestCreated.Int64), 0)
		}
		if age > oldestAge {
			oldestAge = age
		}
	}
	_, _ = fmt.Fprintf(w, "# HELP stepanel_capacity_reservations_up Whether the durable capacity reservation ledger was readable\n# TYPE stepanel_capacity_reservations_up gauge\nstepanel_capacity_reservations_up %d\n", up)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_capacity_reservations_active Active durable capacity reservations\n# TYPE stepanel_capacity_reservations_active gauge\nstepanel_capacity_reservations_active %d\n", count)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_capacity_reserved_bytes Bytes held by active durable capacity reservations\n# TYPE stepanel_capacity_reserved_bytes gauge\nstepanel_capacity_reserved_bytes %d\n", reservedBytes)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_capacity_reservation_oldest_age_seconds Age of the oldest active capacity reservation\n# TYPE stepanel_capacity_reservation_oldest_age_seconds gauge\nstepanel_capacity_reservation_oldest_age_seconds %d\n", oldestAge)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_capacity_reserved_bytes_by_device Bytes held by active capacity reservations, grouped by filesystem device")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_capacity_reserved_bytes_by_device gauge")
	for _, item := range items {
		_, _ = fmt.Fprintf(w, "stepanel_capacity_reserved_bytes_by_device{device=\"%d\"} %d\n", item.device, item.bytes)
	}
}

func writeDatabaseMetrics(w io.Writer, diagnostics DatabaseDiagnostics) {
	up := 0
	reason := databaseDiagnosticsMetricReason(diagnostics.FailureCode)
	if diagnostics.Available {
		up = 1
		reason = "none"
	}
	_, _ = fmt.Fprintf(w, "# HELP stepanel_database_diagnostics_up Database diagnostics collection succeeded\n# TYPE stepanel_database_diagnostics_up gauge\nstepanel_database_diagnostics_up{engine=%q,reason=%q} %d\n", diagnostics.Engine, reason, up)
	_, _ = fmt.Fprintf(w, "# HELP stepanel_database_diagnostics_sample_timestamp_seconds Time of the latest restricted database diagnostics query\n# TYPE stepanel_database_diagnostics_sample_timestamp_seconds gauge\nstepanel_database_diagnostics_sample_timestamp_seconds{engine=%q} %d\n", diagnostics.Engine, diagnostics.Collected.Unix())
	for _, name := range []string{"connections", "active_connections", "long_transactions", "blocked_sessions", "deadlocks", "database_bytes"} {
		_, _ = fmt.Fprintf(w, "# TYPE stepanel_database_%s gauge\nstepanel_database_%s{engine=%q} %d\n", name, name, diagnostics.Engine, diagnostics.Values[name])
	}
}

func databaseDiagnosticsMetricReason(code string) string {
	switch code {
	case "timeout", "cancelled", "connection_refused", "authentication", "socket_unavailable", "helper_unavailable", "probe_failed":
		return code
	default:
		return "unknown"
	}
}

// writeHostFilesystemMetrics exports byte and inode headroom for the few
// operator-configured storage roots that affect hosting recovery. Labels are
// fixed role names; host paths and customer data are never included.
// configDriftStatusPath is where the root drift check writes its result.
var configDriftStatusPath = configdrift.DefaultStatusPath

// writeConfigDriftMetrics reports the root configuration drift check: whether
// it has a usable result, when it last ran, and how many managed files differ
// from the manifest the installer recorded.
func writeConfigDriftMetrics(w io.Writer, path string) {
	status, err := configdrift.Read(path)
	up := 0
	if err == nil && status.ManifestPresent {
		up = 1
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_config_drift_check_up Whether the configuration drift check has a result against a recorded manifest")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_config_drift_check_up gauge")
	_, _ = fmt.Fprintf(w, "stepanel_config_drift_check_up %d\n", up)
	if up == 0 {
		return
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_config_drift_last_check_timestamp_seconds When the configuration drift check last ran")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_config_drift_last_check_timestamp_seconds gauge")
	_, _ = fmt.Fprintf(w, "stepanel_config_drift_last_check_timestamp_seconds %d\n", status.CheckedAt.Unix())
	_, _ = fmt.Fprintln(w, "# HELP stepanel_config_drift_files Managed files that differ from the manifest the installer recorded")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_config_drift_files gauge")
	_, _ = fmt.Fprintf(w, "stepanel_config_drift_files %d\n", status.Drifted)
}

func writeHostFilesystemMetrics(w io.Writer, cfg Config) {
	roots := []struct{ role, path string }{
		{"sites", cfg.WebRoot},
		{"backups", cfg.BackupRoot},
		{"databases", cfg.DBDataDir},
	}
	if cfg.ControlPlaneDB != "" {
		roots = append(roots, struct{ role, path string }{"control_plane", filepath.Dir(cfg.ControlPlaneDB)})
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_host_filesystem_probe_up Whether filesystem capacity was measured for a configured storage role")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_host_filesystem_probe_up gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_host_filesystem_available_bytes Available bytes on the filesystem containing a configured storage root")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_host_filesystem_available_bytes gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_host_filesystem_total_bytes Total bytes on the filesystem containing a configured storage root")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_host_filesystem_total_bytes gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_host_filesystem_available_inodes Available inodes on the filesystem containing a configured storage root")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_host_filesystem_available_inodes gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_host_filesystem_total_inodes Total inodes on the filesystem containing a configured storage root")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_host_filesystem_total_inodes gauge")
	for _, root := range roots {
		if strings.TrimSpace(root.path) == "" {
			continue
		}
		var stat syscall.Statfs_t
		if err := syscall.Statfs(root.path, &stat); err != nil {
			_, _ = fmt.Fprintf(w, "stepanel_host_filesystem_probe_up{role=%q} 0\n", root.role)
			continue
		}
		_, _ = fmt.Fprintf(w, "stepanel_host_filesystem_probe_up{role=%q} 1\n", root.role)
		_, _ = fmt.Fprintf(w, "stepanel_host_filesystem_available_bytes{role=%q} %d\n", root.role, stat.Bavail*uint64(stat.Bsize))
		_, _ = fmt.Fprintf(w, "stepanel_host_filesystem_total_bytes{role=%q} %d\n", root.role, stat.Blocks*uint64(stat.Bsize))
		_, _ = fmt.Fprintf(w, "stepanel_host_filesystem_available_inodes{role=%q} %d\n", root.role, stat.Ffree)
		_, _ = fmt.Fprintf(w, "stepanel_host_filesystem_total_inodes{role=%q} %d\n", root.role, stat.Files)
	}
}

func writeBackupScheduleMetrics(w io.Writer, schedules []BackupSchedule) {
	now := time.Now().UTC()
	var oldestAge float64
	var failures, withoutSuccess int
	for _, schedule := range schedules {
		failures += schedule.ConsecutiveFails
		if schedule.LastSuccess == nil {
			withoutSuccess++
			continue
		}
		age := now.Sub(*schedule.LastSuccess).Seconds()
		if age > oldestAge {
			oldestAge = age
		}
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_oldest_age_seconds Age of the oldest last-success time across scheduled backups")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_oldest_age_seconds gauge")
	_, _ = fmt.Fprintf(w, "stepanel_backup_oldest_age_seconds %.0f\n", oldestAge)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_consecutive_failures Sum of consecutive scheduled backup failures")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_consecutive_failures gauge")
	_, _ = fmt.Fprintf(w, "stepanel_backup_consecutive_failures %d\n", failures)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_schedules_without_success Scheduled backups that have never completed successfully")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_schedules_without_success gauge")
	_, _ = fmt.Fprintf(w, "stepanel_backup_schedules_without_success %d\n", withoutSuccess)
	// Per-site series let an alert name the overdue site. Site names are
	// validated to [a-z0-9_-], so they are safe label values.
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_last_success_age_seconds Time since the site's last successful scheduled backup")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_last_success_age_seconds gauge")
	for _, schedule := range schedules {
		if schedule.Enabled && schedule.LastSuccess != nil && safeUser(schedule.Site) == schedule.Site {
			_, _ = fmt.Fprintf(w, "stepanel_backup_last_success_age_seconds{site=%q} %.0f\n", schedule.Site, max(0, now.Sub(*schedule.LastSuccess).Seconds()))
		}
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_interval_seconds Configured interval of the site's enabled backup schedule")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_interval_seconds gauge")
	for _, schedule := range schedules {
		if schedule.Enabled && schedule.LastSuccess != nil && safeUser(schedule.Site) == schedule.Site {
			_, _ = fmt.Fprintf(w, "stepanel_backup_interval_seconds{site=%q} %d\n", schedule.Site, schedule.IntervalMinutes*60)
		}
	}
	// These per-site series include enabled schedules that have never succeeded
	// so monitoring can alert on missing recovery points as well as old ones.
	// Site identities are validated before becoming Prometheus labels.
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_success_present Whether an enabled site backup schedule has ever succeeded")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_success_present gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_consecutive_failures_by_site Consecutive failed attempts for an enabled site backup schedule")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_consecutive_failures_by_site gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_last_attempt_age_seconds Age of the latest attempt for an enabled site backup schedule")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_last_attempt_age_seconds gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_retention_ok Whether the latest scheduled retention for a site completed; 0 means backups may be accumulating")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_retention_ok gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_backup_retention_unattributed_entries Backup entries the site's latest retention kept because their ownership could not be read")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_backup_retention_unattributed_entries gauge")
	for _, schedule := range schedules {
		if !schedule.Enabled || safeUser(schedule.Site) != schedule.Site {
			continue
		}
		success := 0
		if schedule.LastSuccess != nil {
			success = 1
		}
		_, _ = fmt.Fprintf(w, "stepanel_backup_success_present{site=%q} %d\n", schedule.Site, success)
		_, _ = fmt.Fprintf(w, "stepanel_backup_consecutive_failures_by_site{site=%q} %d\n", schedule.Site, max(0, schedule.ConsecutiveFails))
		if schedule.LastRun != nil {
			_, _ = fmt.Fprintf(w, "stepanel_backup_last_attempt_age_seconds{site=%q} %.0f\n", schedule.Site, max(0, now.Sub(*schedule.LastRun).Seconds()))
		}
		if schedule.RetentionCheckedAt != nil {
			_, _ = fmt.Fprintf(w, "stepanel_backup_retention_ok{site=%q} %d\n", schedule.Site, boolMetric(schedule.RetentionError == ""))
			_, _ = fmt.Fprintf(w, "stepanel_backup_retention_unattributed_entries{site=%q} %d\n", schedule.Site, max(schedule.RetentionUnattributedCount, len(schedule.RetentionUnattributed)))
		}
	}
}

// writeCertificateRenewalMetrics exposes the latest durable issuance attempt
// per claimed domain. The finite state label avoids hiding quiet domains
// behind a globally limited job history query.
func writeCertificateRenewalMetrics(w io.Writer, jobs []Job, available bool) {
	up := 0
	if available {
		up = 1
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_certificate_renewal_inventory_up Whether durable certificate job evidence was read")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_certificate_renewal_inventory_up gauge")
	_, _ = fmt.Fprintf(w, "stepanel_certificate_renewal_inventory_up %d\n", up)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_certificate_renewal_latest_job_timestamp_seconds Creation time of the latest certificate issuance job by domain and state")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_certificate_renewal_latest_job_timestamp_seconds gauge")
	for _, job := range jobs {
		if job.Kind != "certificate.issue" || !domainname.Valid(job.User) || !validCertificateJobState(job.State) {
			continue
		}
		_, _ = fmt.Fprintf(w, "stepanel_certificate_renewal_latest_job_timestamp_seconds{domain=%q,state=%q} %d\n", job.User, job.State, job.StartedAt.Unix())
	}
}

func validCertificateJobState(state string) bool {
	switch state {
	case "queued", "running", "retrying", "succeeded", "failed", "dead-letter", "cancelled":
		return true
	default:
		return false
	}
}

// writeRecoveryProofMetrics exposes freshness of actual application-level
// restore proofs for sites with enabled backup schedules. Archive-only passes
// do not count as application proofs. The per-site max age matches the
// recovery status policy: twice the configured automatic rehearsal interval.
func writeRecoveryProofMetrics(w io.Writer, store *recovery.Store, schedules []BackupSchedule, intervalHours int) {
	up := 1
	var proofs map[string]time.Time
	if store == nil {
		up = 0
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		var err error
		proofs, err = store.LatestApplicationProofs(ctx)
		cancel()
		if err != nil {
			up = 0
		}
	}
	_, _ = fmt.Fprintln(w, "# HELP stepanel_recovery_proof_inventory_up Whether application recovery proof inventory collection succeeded")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_recovery_proof_inventory_up gauge")
	_, _ = fmt.Fprintf(w, "stepanel_recovery_proof_inventory_up %d\n", up)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_recovery_application_proof_present Whether the latest application-level recovery rehearsal passed")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_recovery_application_proof_present gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_recovery_application_proof_age_seconds Age of the latest successful application-level recovery proof")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_recovery_application_proof_age_seconds gauge")
	_, _ = fmt.Fprintln(w, "# HELP stepanel_recovery_rehearsal_max_age_seconds Maximum age allowed by the configured automatic rehearsal policy")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_recovery_rehearsal_max_age_seconds gauge")
	if up == 0 {
		return
	}
	now := time.Now().UTC()
	maxAge := max(0, intervalHours) * 2 * 3600
	seen := make(map[string]struct{}, len(schedules))
	for _, schedule := range schedules {
		if !schedule.Enabled || safeUser(schedule.Site) != schedule.Site {
			continue
		}
		if _, duplicate := seen[schedule.Site]; duplicate {
			continue
		}
		seen[schedule.Site] = struct{}{}
		proof, ok := proofs[schedule.Site]
		present := 0
		if ok {
			present = 1
		}
		_, _ = fmt.Fprintf(w, "stepanel_recovery_application_proof_present{site=%q} %d\n", schedule.Site, present)
		_, _ = fmt.Fprintf(w, "stepanel_recovery_rehearsal_max_age_seconds{site=%q} %d\n", schedule.Site, maxAge)
		if ok {
			_, _ = fmt.Fprintf(w, "stepanel_recovery_application_proof_age_seconds{site=%q} %.0f\n", schedule.Site, max(0, now.Sub(proof).Seconds()))
		}
	}
}

const gitReleaseMetricsRefreshInterval = time.Minute

type gitReleaseMetricsSnapshot struct {
	totalBytes      int64
	total           int
	inventoryErrors int
}

type gitReleaseMetricsCacheEntry struct {
	snapshot   gitReleaseMetricsSnapshot
	updatedAt  time.Time
	valid      bool
	refreshing bool
	done       chan struct{}
}

type gitReleaseMetricsCache struct {
	mu      sync.Mutex
	entries map[string]*gitReleaseMetricsCacheEntry
}

func (c *gitReleaseMetricsCache) get(key string, now func() time.Time, refresh func() gitReleaseMetricsSnapshot) (gitReleaseMetricsSnapshot, time.Time) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]*gitReleaseMetricsCacheEntry)
	}
	entry := c.entries[key]
	if entry == nil {
		entry = &gitReleaseMetricsCacheEntry{}
		c.entries[key] = entry
	}
	if entry.valid && now().Sub(entry.updatedAt) < gitReleaseMetricsRefreshInterval {
		snapshot, updatedAt := entry.snapshot, entry.updatedAt
		c.mu.Unlock()
		return snapshot, updatedAt
	}
	if entry.refreshing {
		if entry.valid {
			// A scrape can use the last complete sample while a refresh runs.
			snapshot, updatedAt := entry.snapshot, entry.updatedAt
			c.mu.Unlock()
			return snapshot, updatedAt
		}
		done := entry.done
		c.mu.Unlock()
		<-done
		c.mu.Lock()
		snapshot, updatedAt := entry.snapshot, entry.updatedAt
		c.mu.Unlock()
		return snapshot, updatedAt
	}
	entry.refreshing = true
	entry.done = make(chan struct{})
	done := entry.done
	c.mu.Unlock()

	snapshot := refresh()
	updatedAt := now()
	c.mu.Lock()
	entry.snapshot = snapshot
	entry.updatedAt = updatedAt
	entry.valid = true
	entry.refreshing = false
	close(done)
	c.mu.Unlock()
	return snapshot, updatedAt
}

var processGitReleaseMetricsCache gitReleaseMetricsCache

// writeGitReleaseMetrics serves a cached release inventory so Prometheus
// scrapes do not recursively walk every retained deployment tree. A refresh
// runs at most once per minute; the exported timestamp makes sample age clear.
func writeGitReleaseMetrics(w io.Writer, cfg Config) {
	key := filepath.Clean(cfg.WebRoot) + "\x00" + filepath.Clean(cfg.HomeRoot) + "\x00" + fmt.Sprintf("%p", sitePlacementDB.Load())
	snapshot, refreshedAt := processGitReleaseMetricsCache.get(key, time.Now, func() gitReleaseMetricsSnapshot {
		return collectGitReleaseMetrics(cfg)
	})
	_, _ = fmt.Fprintln(w, "# HELP stepanel_git_release_bytes Bytes retained by previous Git releases")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_git_release_bytes gauge")
	_, _ = fmt.Fprintf(w, "stepanel_git_release_bytes %d\n", snapshot.totalBytes)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_git_releases_total Number of previous Git releases retained")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_git_releases_total gauge")
	_, _ = fmt.Fprintf(w, "stepanel_git_releases_total %d\n", snapshot.total)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_git_release_inventory_errors Number of unreadable Git release inventory directories")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_git_release_inventory_errors gauge")
	_, _ = fmt.Fprintf(w, "stepanel_git_release_inventory_errors %d\n", snapshot.inventoryErrors)
	_, _ = fmt.Fprintln(w, "# HELP stepanel_git_release_metrics_last_refresh_timestamp_seconds Unix timestamp when Git release inventory was last refreshed")
	_, _ = fmt.Fprintln(w, "# TYPE stepanel_git_release_metrics_last_refresh_timestamp_seconds gauge")
	_, _ = fmt.Fprintf(w, "stepanel_git_release_metrics_last_refresh_timestamp_seconds %d\n", refreshedAt.Unix())
}

func collectGitReleaseMetrics(cfg Config) gitReleaseMetricsSnapshot {
	var snapshot gitReleaseMetricsSnapshot
	sites, err := allManagedSiteNames(cfg)
	if err != nil {
		snapshot.inventoryErrors++
	}
	for _, site := range sites {
		location, err := siteLocationFor(cfg, site)
		if err != nil {
			snapshot.inventoryErrors++
			continue
		}
		children, err := os.ReadDir(location.Home)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				snapshot.inventoryErrors++
			}
			continue
		}
		for _, release := range children {
			if !release.IsDir() || release.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(release.Name(), location.PreviousPrefix) {
				continue
			}
			size, err := gitReleaseSize(filepath.Join(location.Home, release.Name()))
			if err == nil {
				snapshot.total++
				snapshot.totalBytes += size
			}
		}
	}
	return snapshot
}
