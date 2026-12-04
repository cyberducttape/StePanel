package stepanel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cyberducttape/StePanel/internal/backup"
	"log"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"
)

// Type alias for backward compatibility
type BackupSchedule = backup.BackupSchedule

type backupSchedules struct {
	mu    sync.Mutex
	path  string
	items map[string]BackupSchedule
	// rows, when bound (bindBackupSchedules), makes backup_schedules the
	// store's persistence; the scheduler advances a schedule and records its
	// outbox intent in one transaction on that database.
	rows *keyedRowState[BackupSchedule]
}

// durableDB returns the bound control-plane database, or nil.
func (s *backupSchedules) durableDB() *sql.DB {
	if s == nil || !s.rows.bound() {
		return nil
	}
	return s.rows.db
}

type backupScheduleOutboxItem struct {
	id, site, key string
	payload       []byte
}

func openBackupSchedules(path string) (*backupSchedules, error) {
	s := &backupSchedules{path: path, items: map[string]BackupSchedule{}}
	b, err := readStateFile(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if errors.Is(err, errStateFileTooLarge) {
		return nil, errors.New("backup schedule state exceeds 1 MiB")
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.items); err != nil {
		return nil, fmt.Errorf("decode backup schedules: %w", err)
	}
	for site, item := range s.items {
		if item.KeepLast == 0 {
			item.KeepLast = 7
			s.items[site] = item
		}
		if safeUser(site) == "" || item.Site != site || item.IntervalMinutes < 5 || item.IntervalMinutes > 10080 || item.KeepLast < 1 || item.KeepLast > 365 || item.NextRun.IsZero() {
			return nil, fmt.Errorf("invalid backup schedule for site %q", site)
		}
	}
	return s, nil
}
func (s *backupSchedules) persistLocked() error {
	if s.rows.bound() {
		return backupScheduleRows.persist(s.rows, s.items)
	}
	b, err := json.Marshal(s.items)
	if err != nil {
		return err
	}
	return writeAtomic(s.path, append(b, '\n'), 0600)
}
func (s *backupSchedules) list() []BackupSchedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]BackupSchedule, 0, len(s.items))
	for _, v := range s.items {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

func (a *App) backupSchedules(w http.ResponseWriter, r *http.Request) {
	if a.Schedules == nil {
		http.Error(w, "backup scheduling is unavailable", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"schedules": a.Schedules.list()})
	case http.MethodPut:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		var in BackupSchedule
		if err := decodeJSON(w, r, 4096, &in); err != nil {
			http.Error(w, "invalid JSON", 400)
			return
		}
		in.Site = safeUser(in.Site)
		if in.KeepLast == 0 {
			in.KeepLast = 7
		}
		if in.Site == "" || in.IntervalMinutes < 5 || in.IntervalMinutes > 10080 || in.KeepLast < 1 || in.KeepLast > 365 {
			http.Error(w, "site is invalid, interval must be 5-10080 minutes, and keep_last must be 1-365", 422)
			return
		}
		if in.IncludeDatabases && a.Config.DBCtl == "" {
			if !a.localPreview() {
				http.Error(w, "managed database backup requires the local database helper", 422)
				return
			}
			// Same files-only rule as an on-demand backup in the preview.
			in.IncludeDatabases = false
		}
		if _, err := existingManagedDocRoot(a.Config, in.Site); err != nil {
			http.Error(w, "site document root does not exist", 422)
			return
		}
		operationCtx, release, lockErr := a.acquireSiteMutationLockContext(withSuspensionExempt(r.Context()), in.Site)
		if lockErr != nil {
			http.Error(w, "backup schedule mutation is busy", http.StatusConflict)
			return
		}
		defer release()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "backup schedule mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		in.Enabled = true
		in.NextRun = time.Now().UTC().Add(time.Duration(in.IntervalMinutes) * time.Minute)
		err := retryRefreshedStateChange(func() error {
			a.Schedules.mu.Lock()
			defer a.Schedules.mu.Unlock()
			return persistMapKeyChange(a.Schedules.items, in.Site, &in, a.Schedules.persistLocked)
		})
		if err != nil {
			http.Error(w, "could not persist backup schedule", 500)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "backup schedule mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "backup.schedule.updated", in.Site, fmt.Sprintf("every %d minutes; keep last %d", in.IntervalMinutes, in.KeepLast))
		writeJSON(w, http.StatusOK, in)
	case http.MethodDelete:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		site := safeUser(r.URL.Query().Get("site"))
		if site == "" {
			http.Error(w, "invalid site", 422)
			return
		}
		operationCtx, release, lockErr := a.acquireSiteMutationLockContext(withSuspensionExempt(r.Context()), site)
		if lockErr != nil {
			http.Error(w, "backup schedule mutation is busy", http.StatusConflict)
			return
		}
		defer release()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "backup schedule mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		err := retryRefreshedStateChange(func() error {
			a.Schedules.mu.Lock()
			defer a.Schedules.mu.Unlock()
			return persistMapKeyChange(a.Schedules.items, site, (*BackupSchedule)(nil), a.Schedules.persistLocked)
		})
		if err != nil {
			http.Error(w, "could not persist backup schedule", 500)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "backup schedule mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "backup.schedule.deleted", site, "schedule removed")
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", 405)
	}
}

func (a *App) runDueBackups() {
	if a.Schedules == nil || a.Jobs == nil || a.Jobs.db == nil {
		return
	}
	now := time.Now().UTC()
	a.Schedules.mu.Lock()
	due := make([]BackupSchedule, 0)
	for _, s := range a.Schedules.items {
		if !s.Enabled || s.NextRun.After(now) {
			continue
		}
		due = append(due, s)
	}
	a.Schedules.mu.Unlock()
	if err := a.dispatchBackupScheduleOutbox(); err != nil {
		log.Printf("dispatch scheduled backup outbox: %v", err)
	}
	db := a.Schedules.durableDB()
	if db == nil {
		TelemetryAudit(a.Config.AuditLog, "scheduler", "backup.schedule.persistence_failed", "", "schedule state is not bound to the durable control-plane database")
		return
	}
	if db != a.Jobs.db {
		TelemetryAudit(a.Config.AuditLog, "scheduler", "backup.schedule.persistence_failed", "", "backup schedules and jobs do not share a control-plane database")
		return
	}
	for _, schedule := range due {
		if err := a.stageScheduledBackup(db, schedule, now); err != nil {
			TelemetryAudit(a.Config.AuditLog, "scheduler", "backup.schedule.persistence_failed", schedule.Site, err.Error())
		}
	}
	if err := a.dispatchBackupScheduleOutbox(); err != nil {
		log.Printf("dispatch scheduled backup outbox: %v", err)
	}
}

// stageScheduledBackup atomically advances the authoritative SQLite schedule
// image and records a durable intent for job admission. The dispatcher may
// safely replay the intent because its operation key is deterministic.
func (a *App) stageScheduledBackup(db *sql.DB, due BackupSchedule, now time.Time) error {
	tenantID, tenantBound, err := a.durableTenantBinding(due.Site)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), controlPlaneStateWriteTimeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // best-effort: a no-op after Commit
	current, revision, exists, err := loadReflectRow[BackupSchedule](ctx, tx, "backup_schedules", due.Site)
	if err != nil {
		return fmt.Errorf("read authoritative backup schedule: %w", err)
	}
	if !exists || !current.Enabled || !current.NextRun.Equal(due.NextRun) {
		_ = tx.Rollback() // best-effort: nothing was written
		if err := a.refreshBoundBackupSchedules(); err != nil {
			return fmt.Errorf("refresh schedules changed by another process: %w", err)
		}
		return nil
	}
	operationKey := fmt.Sprintf("schedule:%s:%d", current.Site, current.NextRun.UnixNano())
	started := now
	updated := current
	updated.LastRun = &started
	updated.NextRun = now.Add(time.Duration(current.IntervalMinutes) * time.Minute)
	payload, err := json.Marshal(durableBackupRequest{Site: current.Site, IncludeDatabases: current.IncludeDatabases, Scheduled: true, KeepLast: current.KeepLast, Actor: "scheduler", StartedAt: now, TenantID: tenantID, TenantBound: tenantBound})
	if err != nil {
		return err
	}
	applied, err := backupScheduleRows.update(ctx, tx, current.Site, updated, revision)
	if err != nil {
		return err
	}
	if !applied {
		return errors.New("backup schedule changed concurrently; retry on next scheduler tick")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO backup_schedule_outbox(id, site, operation_key, payload, created_at) VALUES(?, ?, ?, ?, ?) ON CONFLICT(operation_key) DO NOTHING`, operationKey, current.Site, operationKey, payload, now.UnixNano()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Refresh all schedule keys from the committed image so a process that had
	// stale peer state cannot later persist an accidental deletion of another
	// process's schedule. This small read is outside the queue dispatch and
	// transaction; the mutex is held only while decoding the current image.
	if err := a.refreshBoundBackupSchedules(); err != nil {
		log.Printf("refresh committed backup schedule state: %v", err)
		// The outbox and schedule transition are already durable; report success
		// so this intent is not represented as uncommitted work.
	}
	return nil
}

// refreshBoundBackupSchedules reloads every schedule from the table, so a
// process with a stale view never persists a deletion of another process's
// schedule.
func (a *App) refreshBoundBackupSchedules() error {
	a.Schedules.mu.Lock()
	defer a.Schedules.mu.Unlock()
	if !a.Schedules.rows.bound() {
		return errors.New("backup schedules are not bound to durable control-plane state")
	}
	loaded, revisions, err := backupScheduleRows.loadWithTimeout(a.Schedules.rows.db)
	if err != nil {
		return err
	}
	backupScheduleRows.replace(a.Schedules.rows, a.Schedules.items, loaded, revisions)
	return nil
}

func (a *App) dispatchBackupScheduleOutbox() error {
	if a.Jobs == nil || a.Jobs.db == nil {
		return errors.New("durable jobs are unavailable")
	}
	db := a.Schedules.durableDB()
	if db == nil {
		return errors.New("backup schedules are not bound to durable control-plane state")
	}
	if db != a.Jobs.db {
		return errors.New("backup schedules and jobs do not share a control-plane database")
	}
	// Only each site's oldest pending intent is eligible, so a site whose
	// intents cannot be delivered occupies one slot instead of the batch.
	rows, err := a.Jobs.db.Query(`SELECT id, site, operation_key, payload FROM (
		SELECT id, site, operation_key, payload, created_at,
			ROW_NUMBER() OVER (PARTITION BY site ORDER BY created_at, id) AS position
		FROM backup_schedule_outbox WHERE delivered_at IS NULL
	) WHERE position = 1 ORDER BY created_at, id LIMIT 100`)
	if err != nil {
		return err
	}
	var batch []backupScheduleOutboxItem
	for rows.Next() {
		var item backupScheduleOutboxItem
		if err := rows.Scan(&item.id, &item.site, &item.key, &item.payload); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	// A busy or failing site leaves its intent pending for the next tick and
	// never delays other sites. Errors that are not specific to one site
	// (schedule state or outbox writes) stop the batch.
	var siteFailures []error
	for _, item := range batch {
		retry, err := a.dispatchBackupScheduleItem(item)
		if err != nil && !retry {
			return errors.Join(append(siteFailures, err)...)
		}
		if err != nil && !errors.Is(err, errSiteMutationBusy) {
			siteFailures = append(siteFailures, err)
		}
	}
	return errors.Join(siteFailures...)
}

// dispatchBackupScheduleItem delivers one outbox intent. retry reports that
// err is local to the item's site and the intent stays pending.
func (a *App) dispatchBackupScheduleItem(item backupScheduleOutboxItem) (retry bool, err error) {
	operationCtx, release, lockErr := a.tryAcquireSiteMutationLockContext(context.Background(), item.site)
	if errors.Is(lockErr, errSiteMutationBusy) {
		return true, lockErr
	}
	if lockErr != nil {
		return false, fmt.Errorf("lock scheduled backup site %s: %w", item.site, lockErr)
	}
	defer release()
	if err := a.refreshBoundBackupSchedules(); err != nil {
		return false, fmt.Errorf("refresh schedule before dispatch for %s: %w", item.site, err)
	}
	a.Schedules.mu.Lock()
	schedule, exists := a.Schedules.items[item.site]
	a.Schedules.mu.Unlock()
	if !exists || !schedule.Enabled {
		if _, err := a.Jobs.db.Exec(`DELETE FROM backup_schedule_outbox WHERE id=? AND delivered_at IS NULL`, item.id); err != nil {
			return false, err
		}
		return false, nil
	}
	if err := operationCtx.Err(); err != nil {
		return true, fmt.Errorf("scheduled backup site lock for %s was lost: %w", item.site, err)
	}
	if err := a.enqueueScheduledBackupIntent(item); err != nil {
		return true, fmt.Errorf("enqueue schedule intent %s: %w", item.id, err)
	}
	if _, err := a.Jobs.db.Exec(`DELETE FROM backup_schedule_outbox WHERE id=? AND delivered_at IS NULL`, item.id); err != nil {
		return false, err
	}
	return false, nil
}

func (a *App) enqueueScheduledBackupIntent(item backupScheduleOutboxItem) error {
	_, _, err := a.Jobs.EnqueueIdempotent("site.backup", item.site, item.key, item.payload, 3)
	if !errors.Is(err, ErrIdempotencyConflict) {
		return err
	}
	// Before the outbox migration, a crash between enqueue and schedule
	// persistence could leave a job with the same schedule key but a different
	// StartedAt timestamp. Reconcile that prior intent semantically instead of
	// permanently wedging the outbox on a harmless timestamp difference.
	var existingID string
	if queryErr := a.Jobs.db.QueryRow(`SELECT id FROM jobs WHERE kind='site.backup' AND owner=? AND operation_key=?`, item.site, item.key).Scan(&existingID); queryErr != nil {
		return errors.Join(err, queryErr)
	}
	existing, found, loadErr := a.Jobs.loadDurableJob(existingID)
	if loadErr != nil || !found {
		return errors.Join(err, loadErr)
	}
	var wanted, actual durableBackupRequest
	if json.Unmarshal(item.payload, &wanted) != nil || json.Unmarshal(existing.Payload, &actual) != nil || wanted.Site != actual.Site || wanted.IncludeDatabases != actual.IncludeDatabases || wanted.Scheduled != actual.Scheduled || wanted.KeepLast != actual.KeepLast || wanted.Actor != actual.Actor {
		return err
	}
	return nil
}

// removeSiteBackupSchedule is an idempotent lifecycle cleanup operation. It
// is called from the journaled termination task-cleanup step so a deleted site
// can never leave a scheduler entry that targets a future site with the same
// name.
func (a *App) removeSiteBackupSchedule(ctx context.Context, site string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.Schedules == nil {
		return nil
	}
	// Termination runs in the worker, whose copy may predate a panel edit of
	// this schedule; a conflict reloads it and the removal is applied again.
	err := retryRefreshedStateChange(func() error {
		a.Schedules.mu.Lock()
		defer a.Schedules.mu.Unlock()
		if _, exists := a.Schedules.items[site]; !exists {
			return nil
		}
		return persistMapKeyChange(a.Schedules.items, site, (*BackupSchedule)(nil), a.Schedules.persistLocked)
	})
	if err != nil {
		return fmt.Errorf("remove backup schedule state: %w", err)
	}
	if a.Jobs != nil && a.Jobs.db != nil {
		if _, err := a.Jobs.db.Exec(`DELETE FROM backup_schedule_outbox WHERE site=?`, site); err != nil {
			return fmt.Errorf("remove pending backup schedule intents: %w", err)
		}
	}
	return ctx.Err()
}

// recordRetention keeps the latest retention outcome with the site's
// schedule, where the panel exports it as a persistent degraded state.
func (s *backupSchedules) recordRetention(site string, report backupRetentionReport, retentionErr error) {
	now := time.Now().UTC()
	err := retryRefreshedStateChange(func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		item, exists := s.items[site]
		if !exists {
			return nil
		}
		item.RetentionCheckedAt = &now
		item.RetentionError = ""
		if retentionErr != nil {
			item.RetentionError = retentionErr.Error()
		}
		item.RetentionUnattributed = append([]string(nil), report.Unattributed...)
		item.RetentionUnattributedCount = report.UnattributedCount
		return persistMapKeyChange(s.items, site, &item, s.persistLocked)
	})
	if err != nil {
		log.Printf("persist backup retention result for %s: %v", site, err)
	}
}

func (s *backupSchedules) recordResult(site string, started time.Time, resultErr error) {
	duration := time.Since(started).Milliseconds()
	now := time.Now().UTC()
	// Each attempt starts from the current schedule: after a conflicting
	// panel edit the state is reloaded, and the result applies to it.
	err := retryRefreshedStateChange(func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		item, exists := s.items[site]
		if !exists {
			return nil
		}
		item.LastDurationMS = duration
		if resultErr != nil {
			item.LastError = resultErr.Error()
			item.ConsecutiveFails++
		} else {
			success := now
			item.LastSuccess = &success
			item.LastError = ""
			item.ConsecutiveFails = 0
		}
		return persistMapKeyChange(s.items, site, &item, s.persistLocked)
	})
	if err != nil {
		log.Printf("persist backup result for %s: %v", site, err)
	}
}
