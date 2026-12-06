package stepanel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	jobadmission "github.com/cyberducttape/StePanel/internal/jobs"
	"github.com/cyberducttape/StePanel/internal/secretbox"
	"github.com/cyberducttape/StePanel/internal/state"
)

var (
	ErrJobBusy                  = errors.New("too many long-running jobs or target is already active")
	ErrIdempotencyConflict      = errors.New("idempotency key was already used with a different request")
	ErrDurableWorkerUnavailable = errors.New("no compatible durable worker is available")
	// ErrJobQueueFull refuses new work while the pending backlog is at the
	// configured limit (STEPANEL_MAX_PENDING_JOBS). A blocked backlog no
	// longer slows claims, but the owner-head walk, listings and worker drain
	// time still grow with it (docs/CAPACITY.md); refusing early keeps the
	// queue serviceable.
	ErrJobQueueFull = errors.New("the durable job queue is at its pending-job limit; retry after queued work drains")
)

// defaultMaxPendingJobs bounds the owner-head claim walk to about 70 ms even
// if every pending job had a different blocked owner (2026-11-01 benchmark);
// maxPendingJobsLimit is the largest backlog that has been measured.
const (
	defaultMaxPendingJobs = 10_000
	maxPendingJobsLimit   = 100_000
)

// authorizeDurableSiteJob rechecks tenant policy at execution time. Queue
// admission is not sufficient because an account can be suspended or detached
// from a site while a worker is waiting on another job. On success, returns
// an AuthorizedDurableSite capability that can be passed to data-access
// functions expecting SiteCapability.
func (a *App) authorizeDurableSiteJob(site, actor string, scheduled bool) (AuthorizedDurableSite, error) {
	return a.authorizeDurableSiteJobForTenant(site, actor, "", false, scheduled)
}

// authorizeDurableSiteJobForTenant binds queued work to the tenant that owned
// the site when it was admitted. Ownership is checked again immediately before
// execution so transferring both an account and site cannot re-authorize an
// old job under a different tenant.
func (a *App) authorizeDurableSiteJobForTenant(site, actor, tenantID string, tenantBound, scheduled bool) (AuthorizedDurableSite, error) {
	if safeUser(site) == "" || strings.TrimSpace(actor) == "" {
		return AuthorizedDurableSite{}, errors.New("durable site job has invalid ownership data")
	}
	if a.Accounts == nil {
		if scheduled || a.Auth.IsAdministratorActor(actor) {
			if tenantBound {
				return AuthorizedDurableSite{}, errors.New("durable job tenant ownership is unavailable")
			}
			return AuthorizedDurableSite{site: site}, nil
		}
		return AuthorizedDurableSite{}, errors.New("tenant ownership state is unavailable")
	}
	owner, owned, err := a.Accounts.OwnerOfSiteWithError(site)
	if err != nil {
		return AuthorizedDurableSite{}, fmt.Errorf("read durable site ownership: %w", err)
	}
	currentTenant := ""
	if owned {
		currentTenant = owner
	}
	if tenantBound && currentTenant != tenantID {
		return AuthorizedDurableSite{}, errors.New("site tenant ownership changed after the durable job was queued")
	}
	if scheduled || a.Auth.IsAdministratorActor(actor) {
		return AuthorizedDurableSite{site: site, tenantID: currentTenant}, nil
	}
	account, ok := a.Accounts.Get(actor)
	if !ok || a.Accounts.TenantSuspended(actor) || accountTenantID(account) != currentTenant || !a.Accounts.OwnsSite(actor, site) {
		return AuthorizedDurableSite{}, errors.New("durable job actor no longer owns the site")
	}
	return AuthorizedDurableSite{site: site, tenantID: currentTenant}, nil
}

// durableTenantBinding snapshots current site ownership for a queued job. The
// bound flag is true even for an unassigned legacy site so reassignment from
// the unassigned state is detectable later.
func (a *App) durableTenantBinding(site string) (string, bool, error) {
	if a.Accounts == nil {
		return "", false, nil
	}
	owner, owned, err := a.Accounts.OwnerOfSiteWithError(site)
	if err != nil {
		return "", false, fmt.Errorf("read site tenant before queueing job: %w", err)
	}
	if !owned {
		return "", true, nil
	}
	return owner, true, nil
}

func (a *App) authorizeBoundDurableSiteJob(site, actor, tenantID string, tenantBound, scheduled bool) (AuthorizedDurableSite, error) {
	if a.Accounts != nil && !tenantBound {
		return AuthorizedDurableSite{}, doNotRetry(errors.New("durable job has no immutable tenant binding; submit it again"))
	}
	return a.authorizeDurableSiteJobForTenant(site, actor, tenantID, tenantBound, scheduled)
}

const maxJobStateBytes = 16 << 20

// DurableJobProtocolVersion changes whenever the durable payload or worker
// execution contract becomes incompatible. It is persisted in heartbeats so
// deployments can reject mixed worker/control-plane protocols explicitly.
const durableJobProtocolVersion = 5

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func validJobOperationKey(value string) bool {
	if len(value) < 1 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._:-", r) {
			continue
		}
		return false
	}
	return true
}

// requestOperationKey validates an optional HTTP idempotency key. Callers may
// pass the returned value directly to EnqueueIdempotent. An empty value means
// the caller did not request retry coalescing, so a new durable job is created.
func requestOperationKey(r *http.Request) (string, error) {
	if r == nil {
		return "", errors.New("request is required")
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key != "" && !validJobOperationKey(key) {
		return "", errors.New("invalid Idempotency-Key")
	}
	return key, nil
}

func newJobID(kind string) (string, error) {
	random, err := randomSecret()
	if err != nil {
		return "", err
	}
	return kind + "-" + random, nil
}

type Job struct {
	ID                   string               `json:"id"`
	Revision             int64                `json:"revision"`
	Kind                 string               `json:"kind"`
	OperationKey         string               `json:"operation_key,omitempty"`
	IdempotencyExpiresAt *time.Time           `json:"idempotency_expires_at,omitempty"`
	State                string               `json:"state"`
	User                 string               `json:"user"`
	Result               *ImportResult        `json:"result,omitempty"`
	WPress               *WPressResult        `json:"wpress,omitempty"`
	Certificate          *CertificateResult   `json:"certificate,omitempty"`
	Backup               *BackupResult        `json:"backup,omitempty"`
	Restore              *BackupRestoreResult `json:"restore,omitempty"`
	Cloud                *CloudActionResult   `json:"cloud,omitempty"`
	Error                string               `json:"error,omitempty"`
	StartedAt            time.Time            `json:"started_at"`
	FinishedAt           *time.Time           `json:"finished_at,omitempty"`
	Payload              json.RawMessage      `json:"-"`
	Output               json.RawMessage      `json:"output,omitempty"`
	Attempts             int                  `json:"attempts,omitempty"`
	MaxAttempts          int                  `json:"max_attempts,omitempty"`
	NextAttempt          *time.Time           `json:"next_attempt_at,omitempty"`
	Progress             int                  `json:"progress,omitempty"`
	Cancel               bool                 `json:"cancel_requested,omitempty"`
	LeaseOwner           string               `json:"-"`
	LeaseToken           string               `json:"-"`
	LeaseExpires         *time.Time           `json:"-"`
}

// JobEvent is emitted after a durable job change has been persisted. Payloads
// are deliberately omitted from the event stream; the browser only needs the
// public job state and can fetch a detail record when required.
type JobEvent struct {
	Job Job `json:"job"`
}

type persistedJob struct {
	Job
	Payload json.RawMessage `json:"payload,omitempty"`
}

var encryptedJobPayloadPrefix = []byte("SPJ1")

// errJobPayloadKeyUnavailable distinguishes a worker configuration problem
// from a permanently unreadable payload. Callers must leave the durable row
// untouched so another correctly configured worker can process it later.
var errJobPayloadKeyUnavailable = errors.New("job payload encryption key is unavailable")

// persistedJobRecord decodes a current durable row in one pass: its payload
// is a JSON base64 string, decoded straight into bytes. Rows written before
// payload encoding fall back to persistedJob (decodeDurableJobRecord).
type persistedJobRecord struct {
	Job
	Payload []byte `json:"payload,omitempty"`
}

// decodeDurableJobRecord decodes a durable job row and its payload. Startup
// decodes every pending job, so the common case avoids re-scanning the
// payload: decoding into RawMessage and then into bytes scans it again.
func decodeDurableJobRecord(data []byte) (Job, error) {
	var record persistedJobRecord
	if err := json.Unmarshal(data, &record); err == nil {
		item := record.Job
		item.Payload = record.Payload
		return item, nil
	}
	var legacy persistedJob
	if err := json.Unmarshal(data, &legacy); err != nil {
		return Job{}, err
	}
	item := legacy.Job
	item.Payload = decodePersistedJobPayload(legacy.Payload)
	return item, nil
}

func decodePersistedJobPayload(raw json.RawMessage) []byte {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var encoded []byte
	if err := json.Unmarshal(raw, &encoded); err == nil {
		return encoded
	}
	// Rows written before payload encryption stored the JSON payload directly.
	return append([]byte(nil), raw...)
}

const jobLeaseDuration = 2 * time.Minute

var errJobLeaseNotHeld = errors.New("job lease is not held by this worker")

const workerHeartbeatFreshness = 30 * time.Second

var durableWorkerJobKinds = []string{"cpmove.restore", "cpmove.inspect", "site.backup", "certificate.issue", "wordpress.restore", "backup.restore", "backup.rehearsal", "cloud.action", "node.deployment", "site.terminate", "migration.analysis", "archive.inspect", "archive.import", "site.create", "site.operation", siteSuspendJobKind, siteResumeJobKind, auditCheckpointJobKind}

type workerHeartbeatState struct {
	mu          sync.RWMutex
	currentJobs map[string]bool
}

func workerHostID() string {
	if data, err := os.ReadFile("/etc/machine-id"); err == nil {
		if value := strings.TrimSpace(string(data)); value != "" {
			return value
		}
	}
	if value, err := os.Hostname(); err == nil && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	return "unknown-host"
}

func (j *Jobs) publishWorkerHeartbeat(workerID, hostID string, pid int, startedAt time.Time, supported []string, current []string) error {
	if j.db == nil {
		return errors.New("worker heartbeat requires a durable database")
	}
	supportedJSON, err := json.Marshal(supported)
	if err != nil {
		return err
	}
	currentJSON, err := json.Marshal(current)
	if err != nil {
		return err
	}
	_, err = j.db.Exec(`INSERT INTO worker_heartbeats (worker_id, host_id, pid, started_at, last_seen, supported_job_kinds, current_jobs, version, build, protocol_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(worker_id) DO UPDATE SET host_id=excluded.host_id, pid=excluded.pid, started_at=excluded.started_at, last_seen=excluded.last_seen, supported_job_kinds=excluded.supported_job_kinds, current_jobs=excluded.current_jobs, version=excluded.version, build=excluded.build, protocol_version=excluded.protocol_version`,
		workerID, hostID, pid, startedAt.UnixNano(), time.Now().UTC().UnixNano(), string(supportedJSON), string(currentJSON), Version, Commit, durableJobProtocolVersion)
	return err
}

func (j *Jobs) removeWorkerHeartbeat(workerID string) error {
	if j.db == nil {
		return nil
	}
	_, err := j.db.Exec(`DELETE FROM worker_heartbeats WHERE worker_id = ?`, workerID)
	return err
}

func (j *Jobs) workerReadiness(requiredKinds []string, maxAge time.Duration) (bool, string, error) {
	if j == nil || j.db == nil {
		return false, "durable worker heartbeat store is unavailable", nil
	}
	if maxAge <= 0 {
		maxAge = workerHeartbeatFreshness
	}
	rows, err := j.db.Query(`SELECT worker_id, last_seen, supported_job_kinds, version, build, protocol_version FROM worker_heartbeats WHERE last_seen >= ?`, time.Now().UTC().Add(-maxAge).UnixNano())
	if err != nil {
		return false, "worker heartbeat query failed: " + err.Error(), err
	}
	defer rows.Close()
	var incompatibleWorker string
	for rows.Next() {
		var workerID, kindsJSON, version, build string
		var lastSeen int64
		var protocolVersion int
		if err := rows.Scan(&workerID, &lastSeen, &kindsJSON, &version, &build, &protocolVersion); err != nil {
			return false, "worker heartbeat row is invalid: " + err.Error(), err
		}
		if protocolVersion != durableJobProtocolVersion || version != Version || build != Commit {
			if incompatibleWorker == "" {
				incompatibleWorker = fmt.Sprintf("worker %s has version %q/build %q/protocol %d; panel requires version %q/build %q/protocol %d", workerID, version, build, protocolVersion, Version, Commit, durableJobProtocolVersion)
			}
			continue
		}
		var supported []string
		if err := json.Unmarshal([]byte(kindsJSON), &supported); err != nil {
			continue
		}
		set := make(map[string]bool, len(supported))
		for _, kind := range supported {
			set[kind] = true
		}
		compatible := true
		for _, kind := range requiredKinds {
			if !set[kind] {
				compatible = false
				break
			}
		}
		if compatible {
			return true, fmt.Sprintf("worker %s is alive (version %s, build %s)", workerID, version, build), nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, "worker heartbeat query failed: " + err.Error(), err
	}
	if incompatibleWorker != "" {
		return false, incompatibleWorker, nil
	}
	return false, fmt.Sprintf("no fresh durable worker with matching panel version %q and build %q and required job kinds within %s", Version, Commit, maxAge), nil
}

func (j *Jobs) publishWorkerContract() error {
	if j == nil || j.db == nil {
		return errors.New("worker contract requires the durable control-plane database")
	}
	_, err := j.db.Exec(`INSERT INTO worker_control_contract (id, version, build, protocol_version, updated_at)
		VALUES (1, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET version=excluded.version, build=excluded.build, protocol_version=excluded.protocol_version, updated_at=excluded.updated_at`,
		Version, Commit, durableJobProtocolVersion, time.Now().UTC().UnixNano())
	return err
}

func (j *Jobs) verifyWorkerContract() error {
	if j == nil || j.db == nil {
		return errors.New("worker contract store is unavailable")
	}
	var version, build string
	var protocol int
	err := j.db.QueryRow(`SELECT version, build, protocol_version FROM worker_control_contract WHERE id = 1`).Scan(&version, &build, &protocol)
	if err != nil {
		return fmt.Errorf("read panel worker contract: %w", err)
	}
	if version != Version || build != Commit || protocol != durableJobProtocolVersion {
		return fmt.Errorf("worker binary %q/%q protocol %d does not match panel contract %q/%q protocol %d", Version, Commit, durableJobProtocolVersion, version, build, protocol)
	}
	return nil
}

// Claim acquires a durable lease for a queued job. It is the boundary used by
// local workers and future remote agents; only the lease holder may complete
// or renew the job.
func (j *Jobs) Claim(id, owner string) (Job, bool, error) {
	if j.db == nil || id == "" || owner == "" {
		return Job{}, false, errors.New("durable job claiming requires a job ID and owner")
	}
	now := time.Now().UTC()
	expires := now.Add(j.leaseDuration())
	leaseToken, err := randomSecret()
	if err != nil {
		return Job{}, false, fmt.Errorf("create durable job lease token: %w", err)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	item, ok := j.items[id]
	if !ok || item == nil || item.State != "queued" {
		return Job{}, false, nil
	}
	previous := *item
	item.State = "running"
	item.LeaseOwner = owner
	item.LeaseToken = leaseToken
	item.LeaseExpires = &expires
	result, err := j.db.Exec(`UPDATE jobs SET state='running', lease_owner=?, lease_token=?, lease_expires_at=?, updated_at=unixepoch() WHERE id=? AND state='queued'`, owner, leaseToken, expires.UnixNano(), id)
	if err != nil {
		*item = previous
		return Job{}, false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		*item = previous
		return Job{}, false, err
	}
	if count != 1 {
		*item = previous
		return Job{}, false, nil
	}
	item.Revision++
	copy := *item
	return copy, true, nil
}

func (j *Jobs) encodeDurableItem(item *Job) ([]byte, any, any, any, error) {
	if item == nil || item.ID == "" {
		return nil, nil, nil, nil, errors.New("cannot persist invalid job")
	}
	sealedPayload, err := j.sealPayload(item)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("seal durable job %s: %w", item.ID, err)
	}
	encodedPayload, err := json.Marshal(sealedPayload)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("encode durable job payload %s: %w", item.ID, err)
	}
	data, err := json.Marshal(&persistedJob{Job: *item, Payload: encodedPayload})
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("encode durable job %s: %w", item.ID, err)
	}
	if len(data) > maxJobStateBytes {
		return nil, nil, nil, nil, errors.New("durable job payload exceeds 16 MiB")
	}
	var finished, leaseExpires, nextAttempt any
	if item.FinishedAt != nil {
		finished = item.FinishedAt.UnixNano()
	}
	if item.LeaseExpires != nil {
		leaseExpires = item.LeaseExpires.UnixNano()
	}
	if item.NextAttempt != nil {
		nextAttempt = item.NextAttempt.UnixNano()
	}
	return data, finished, leaseExpires, nextAttempt, nil
}

func (j *Jobs) persistDurableItem(item *Job) error {
	data, finished, leaseExpires, nextAttempt, err := j.encodeDurableItem(item)
	if err != nil {
		return err
	}
	_, err = j.db.Exec(`INSERT INTO jobs (id, kind, operation_key, idempotency_expires_at, state, owner, started_at, finished_at, payload, lease_owner, lease_token, lease_expires_at, next_attempt_at, cancel_requested, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, unixepoch()) ON CONFLICT(id) DO UPDATE SET kind=excluded.kind, operation_key=excluded.operation_key, idempotency_expires_at=excluded.idempotency_expires_at, state=excluded.state, owner=excluded.owner, started_at=excluded.started_at, finished_at=excluded.finished_at, payload=excluded.payload, lease_owner=excluded.lease_owner, lease_token=excluded.lease_token, lease_expires_at=excluded.lease_expires_at, next_attempt_at=excluded.next_attempt_at, cancel_requested=excluded.cancel_requested, updated_at=excluded.updated_at`, item.ID, item.Kind, item.OperationKey, nullableTimeNano(item.IdempotencyExpiresAt), item.State, item.User, item.StartedAt.UnixNano(), finished, data, nullString(item.LeaseOwner), nullString(item.LeaseToken), leaseExpires, nextAttempt, boolInt(item.Cancel))
	if err == nil {
		item.Revision++
	}
	return err
}

func (j *Jobs) persistDurableItemCAS(item *Job, expectedLeaseToken string) error {
	data, finished, leaseExpires, nextAttempt, err := j.encodeDurableItem(item)
	if err != nil {
		return err
	}
	result, err := j.db.Exec(`UPDATE jobs SET kind=?, operation_key=?, idempotency_expires_at=?, state=?, owner=?, started_at=?, finished_at=?, payload=?, lease_owner=?, lease_token=?, lease_expires_at=?, next_attempt_at=?, cancel_requested=?, updated_at=unixepoch() WHERE id=? AND state='running' AND lease_token=? AND lease_expires_at > ?`, item.Kind, item.OperationKey, nullableTimeNano(item.IdempotencyExpiresAt), item.State, item.User, item.StartedAt.UnixNano(), finished, data, nullString(item.LeaseOwner), nullString(item.LeaseToken), leaseExpires, nextAttempt, boolInt(item.Cancel), item.ID, expectedLeaseToken, time.Now().UTC().UnixNano())
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errJobLeaseNotHeld
	}
	item.Revision++
	return nil
}

func nullableTimeNano(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UnixNano()
}

// Renew extends a worker lease. Expired leases cannot be renewed.
func (j *Jobs) Renew(id, leaseToken string) (bool, error) {
	if j.db == nil || id == "" || leaseToken == "" {
		return false, errors.New("durable job renewal requires a job ID and owner")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	item, ok := j.items[id]
	if !ok || item == nil || item.State != "running" || item.LeaseToken != leaseToken || item.LeaseExpires == nil || time.Now().UTC().After(*item.LeaseExpires) {
		return false, nil
	}
	previous := *item
	expires := time.Now().UTC().Add(j.leaseDuration())
	item.LeaseExpires = &expires
	if err := j.persistDurableItemCAS(item, leaseToken); err != nil {
		*item = previous
		return false, err
	}
	return true, nil
}

// RequeueExpired returns abandoned running jobs to the queue.
func (j *Jobs) RequeueExpired() (int, error) {
	if j.db == nil {
		return 0, errors.New("durable job requeue requires the control-plane database")
	}
	now := time.Now().UTC()
	j.mu.Lock()
	tx, err := beginImmediate(context.Background(), j.db)
	if err != nil {
		j.mu.Unlock()
		return 0, err
	}
	rows, err := tx.Query(`SELECT id, COALESCE(lease_owner,''), payload FROM jobs WHERE kind='cloud.action' AND state='running' AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?`, now.UnixNano())
	if err != nil {
		_ = tx.Rollback()
		j.mu.Unlock()
		return 0, err
	}
	type cloudExpired struct {
		id, owner string
		persisted persistedJob
	}
	var uncertain []cloudExpired
	for rows.Next() {
		var record cloudExpired
		var raw []byte
		if err := rows.Scan(&record.id, &record.owner, &raw); err != nil {
			_ = rows.Close()
			_ = tx.Rollback()
			j.mu.Unlock()
			return 0, err
		}
		if err := json.Unmarshal(raw, &record.persisted); err != nil {
			_ = rows.Close()
			_ = tx.Rollback()
			j.mu.Unlock()
			return 0, fmt.Errorf("decode expired cloud job %s: %w", record.id, err)
		}
		uncertain = append(uncertain, record)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = tx.Rollback()
		j.mu.Unlock()
		return 0, err
	}
	_ = rows.Close()
	finished := now
	const uncertainError = "worker lease expired during cloud action; provider outcome is unknown; reconcile remote state before retrying"
	for i := range uncertain {
		record := &uncertain[i]
		record.persisted.Job.State = "dead-letter"
		record.persisted.Job.Error = uncertainError
		record.persisted.Job.LeaseOwner = ""
		record.persisted.Job.LeaseExpires = nil
		record.persisted.Job.FinishedAt = &finished
		raw, err := json.Marshal(&record.persisted)
		if err != nil {
			_ = tx.Rollback()
			j.mu.Unlock()
			return 0, err
		}
		result, err := tx.Exec(`UPDATE jobs SET state='dead-letter', finished_at=?, payload=?, lease_owner=NULL, lease_token=NULL, lease_expires_at=NULL, next_attempt_at=NULL, updated_at=unixepoch() WHERE id=? AND state='running' AND lease_owner=? AND lease_expires_at <= ?`, finished.UnixNano(), raw, record.id, record.owner, now.UnixNano())
		if err != nil {
			_ = tx.Rollback()
			j.mu.Unlock()
			return 0, err
		}
		if count, _ := result.RowsAffected(); count == 0 {
			record.id = ""
		}
	}
	result, err := tx.Exec(`UPDATE jobs SET state='queued', lease_owner=NULL, lease_token=NULL, lease_expires_at=NULL, updated_at=unixepoch() WHERE state='running' AND kind<>'cloud.action' AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?`, now.UnixNano())
	if err != nil {
		_ = tx.Rollback()
		j.mu.Unlock()
		return 0, err
	}
	requeued, _ := result.RowsAffected()
	if err := tx.Commit(); err != nil {
		j.mu.Unlock()
		return 0, err
	}
	changed := int(requeued)
	var published []Job
	for _, item := range j.items {
		if item != nil && item.State == "running" && item.Kind != "cloud.action" && item.LeaseExpires != nil && !item.LeaseExpires.After(now) {
			item.State = "queued"
			item.LeaseOwner = ""
			item.LeaseToken = ""
			item.LeaseExpires = nil
			item.Revision++
			published = append(published, *item)
		}
	}
	for _, record := range uncertain {
		if record.id == "" {
			continue
		}
		changed++
		if item := j.items[record.id]; item != nil {
			item.State = "dead-letter"
			item.Error = uncertainError
			item.LeaseOwner = ""
			item.LeaseToken = ""
			item.LeaseExpires = nil
			item.FinishedAt = &finished
			item.Revision++
			published = append(published, *item)
		} else {
			job := record.persisted.Job
			job.Payload = nil
			job.Revision++
			published = append(published, job)
		}
	}
	j.mu.Unlock()
	for _, item := range published {
		j.publish(item)
	}
	return changed, nil
}

func (j *Jobs) finishClaim(id, leaseToken string, apply func(*Job)) error {
	if j.db == nil || id == "" || leaseToken == "" {
		return errors.New("durable job completion requires a job ID and owner")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	item, ok := j.items[id]
	if !ok || item == nil || item.State != "running" || item.LeaseToken != leaseToken {
		return errJobLeaseNotHeld
	}
	previous := *item
	apply(item)
	item.LeaseOwner = ""
	item.LeaseToken = ""
	item.LeaseExpires = nil
	if err := j.persistDurableItemCAS(item, leaseToken); err != nil {
		*item = previous
		return err
	}
	j.publish(*item)
	return nil
}

// Enqueue creates a durable job that can be claimed by an independent worker.
// Payload is opaque to the control plane and must contain only replay-safe
// operation input, never credentials or bearer tokens.
func (j *Jobs) Enqueue(kind, owner, operationKey string, payload []byte, maxAttempts int) (Job, error) {
	return j.enqueue(kind, owner, operationKey, payload, maxAttempts, nil)
}

func (j *Jobs) enqueue(kind, owner, operationKey string, payload []byte, maxAttempts int, expiresAt *time.Time) (Job, error) {
	if j.db == nil || strings.TrimSpace(kind) == "" || strings.TrimSpace(owner) == "" {
		return Job{}, errors.New("durable enqueue requires a kind and owner")
	}
	if len(payload) > maxJobStateBytes {
		return Job{}, errors.New("job payload exceeds 16 MiB")
	}
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if err := j.admissionWorkerReady(); err != nil {
		return Job{}, err
	}
	id, err := newJobID(kind)
	if err != nil {
		return Job{}, err
	}
	item := &Job{ID: id, Revision: 1, Kind: kind, OperationKey: operationKey, IdempotencyExpiresAt: expiresAt, State: "queued", User: owner, Payload: append([]byte(nil), payload...), MaxAttempts: maxAttempts, StartedAt: time.Now().UTC()}
	// The queue limit is checked and the job inserted in one write
	// transaction, so concurrent enqueues (also from other processes) can
	// never overshoot it.
	if err := j.addWith(item, j.persistAdmittedItem); err != nil {
		return Job{}, err
	}
	return *item, nil
}

func (j *Jobs) EnqueueIdempotent(kind, owner, operationKey string, payload []byte, maxAttempts int) (Job, bool, error) {
	return j.enqueueIdempotent(kind, owner, operationKey, payload, maxAttempts, nil)
}

func (j *Jobs) EnqueueIdempotentWithExpiry(kind, owner, operationKey string, payload []byte, maxAttempts int, expiresAt time.Time) (Job, bool, error) {
	if strings.TrimSpace(operationKey) == "" {
		return j.EnqueueIdempotent(kind, owner, operationKey, payload, maxAttempts)
	}
	if !expiresAt.After(time.Now().UTC()) {
		return Job{}, false, errors.New("idempotency expiration must be in the future")
	}
	expiresAt = expiresAt.UTC()
	return j.enqueueIdempotent(kind, owner, operationKey, payload, maxAttempts, &expiresAt)
}

func (j *Jobs) enqueueIdempotent(kind, owner, operationKey string, payload []byte, maxAttempts int, expiresAt *time.Time) (Job, bool, error) {
	if strings.TrimSpace(operationKey) == "" {
		item, err := j.enqueue(kind, owner, operationKey, payload, maxAttempts, expiresAt)
		return item, false, err
	}
	if j.db == nil {
		item, err := j.enqueue(kind, owner, operationKey, payload, maxAttempts, expiresAt)
		return item, false, err
	}
	if expiresAt != nil {
		if err := j.releaseExpiredIdempotencyKey(kind, owner, operationKey, time.Now().UTC()); err != nil {
			return Job{}, false, err
		}
	}
	if existing, found, err := j.lookupIdempotentJob(kind, owner, operationKey, payload); err != nil || found {
		return existing, found, err
	}
	item, err := j.enqueue(kind, owner, operationKey, payload, maxAttempts, expiresAt)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unique") {
		if existing, found, lookupErr := j.lookupIdempotentJob(kind, owner, operationKey, payload); lookupErr != nil || found {
			return existing, found, lookupErr
		}
	}
	return item, false, err
}

func (j *Jobs) releaseExpiredIdempotencyKey(kind, owner, operationKey string, now time.Time) error {
	tx, err := beginImmediate(context.Background(), j.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, payload FROM jobs WHERE kind=? AND owner=? AND operation_key=? AND idempotency_expires_at IS NOT NULL AND idempotency_expires_at<=? AND state NOT IN ('queued','running')`, kind, owner, operationKey, now.UnixNano())
	if err != nil {
		return err
	}
	type expiredJob struct {
		id      string
		payload []byte
	}
	var expired []expiredJob
	for rows.Next() {
		var item expiredJob
		if err := rows.Scan(&item.id, &item.payload); err != nil {
			_ = rows.Close()
			return err
		}
		expired = append(expired, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var released []string
	for _, item := range expired {
		var persisted persistedJob
		if err := json.Unmarshal(item.payload, &persisted); err != nil {
			return fmt.Errorf("decode expired idempotency job %s: %w", item.id, err)
		}
		persisted.Job.OperationKey = ""
		persisted.Job.IdempotencyExpiresAt = nil
		data, err := json.Marshal(&persisted)
		if err != nil {
			return err
		}
		result, err := tx.Exec(`UPDATE jobs SET operation_key='', idempotency_expires_at=NULL, payload=?, updated_at=unixepoch() WHERE id=? AND operation_key=? AND idempotency_expires_at<=? AND state NOT IN ('queued','running')`, data, item.id, operationKey, now.UnixNano())
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if updated == 1 {
			released = append(released, item.id)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	j.mu.Lock()
	for _, id := range released {
		if item := j.items[id]; item != nil {
			item.OperationKey = ""
			item.IdempotencyExpiresAt = nil
		}
	}
	j.mu.Unlock()
	return nil
}

// IdempotentJob returns the job recorded under operationKey for kind and
// owner, without comparing payloads. Callers that derive part of the payload
// from state that changes once the job succeeds use it to replay the
// original response, comparing their own request digest.
func (j *Jobs) IdempotentJob(kind, owner, operationKey string) (Job, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), durableJobReadTimeout)
	defer cancel()
	if j.db == nil || strings.TrimSpace(operationKey) == "" {
		return Job{}, false, nil
	}
	var existingID string
	err := j.db.QueryRowContext(ctx, `SELECT id FROM jobs WHERE kind = ? AND owner = ? AND operation_key = ? LIMIT 1`, kind, owner, operationKey).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return j.loadDurableJob(existingID)
}

func (j *Jobs) lookupIdempotentJob(kind, owner, operationKey string, payload []byte) (Job, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), durableJobReadTimeout)
	defer cancel()
	var existingID string
	err := j.db.QueryRowContext(ctx, `SELECT id FROM jobs WHERE kind = ? AND owner = ? AND operation_key = ? LIMIT 1`, kind, owner, operationKey).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	existing, found, err := j.loadDurableJob(existingID)
	if err != nil {
		return Job{}, false, err
	}
	if !found {
		return Job{}, false, nil
	}
	if !bytes.Equal(existing.Payload, payload) {
		return Job{}, false, ErrIdempotencyConflict
	}
	return existing, true, nil
}

// claimNextQuery selects among owner queue heads. Jobs of one owner run in
// order, so only an owner's oldest queued job can ever be eligible: it must
// be past its retry backoff, and the owner must have no running job with a
// live lease. Instead of testing every queued row against those rules (cost
// proportional to the backlog, about 211 ms at 100,000 queued rows), the
// query walks the distinct owners with queued work through
// jobs_state_owner_started_idx, takes each owner's head with one index seek,
// and picks the oldest eligible head: cost proportional to the number of
// owners with queued work (about 7 µs each on the benchmark host), not to
// the backlog. ClaimNext runs it only when the claim-order prefix is
// entirely blocked. The eligibility rules are unchanged.
const claimNextQuery = `WITH RECURSIVE queued_owners(owner) AS (
	SELECT (SELECT MIN(owner) FROM jobs WHERE state = 'queued')
	UNION ALL
	SELECT (SELECT MIN(owner) FROM jobs WHERE state = 'queued' AND owner > queued_owners.owner)
	FROM queued_owners WHERE queued_owners.owner IS NOT NULL
), heads(id) AS (
	SELECT (SELECT head.id FROM jobs AS head WHERE head.state = 'queued' AND head.owner = queued_owners.owner ORDER BY head.started_at, head.id LIMIT 1)
	FROM queued_owners WHERE queued_owners.owner IS NOT NULL
)
SELECT candidate.id, candidate.payload, candidate.kind, candidate.owner, candidate.started_at
FROM heads JOIN jobs AS candidate ON candidate.id = heads.id
WHERE (candidate.next_attempt_at IS NULL OR candidate.next_attempt_at <= ?)
AND NOT EXISTS (SELECT 1 FROM jobs AS active WHERE active.owner = candidate.owner AND active.state = 'running' AND (active.lease_expires_at IS NULL OR active.lease_expires_at > ?))`

// claimPrefixLength bounds the claim-order prefix ClaimNext checks before it
// falls back to the owner-head search.
const claimPrefixLength = 64

// claimPrefixQuery applies the full eligibility rules to the oldest queued
// jobs only (jobs_state_started_idx), so its cost does not depend on the
// backlog behind them. The running-owner and older-queued checks are
// separate so each is an exact seek on jobs_owner_state_idx; combined with
// OR, SQLite can use only the owner prefix and walks the owner's whole
// queue for every candidate.
var claimPrefixQuery = `SELECT candidate.id, candidate.payload, candidate.kind, candidate.owner, candidate.started_at
FROM (SELECT * FROM jobs WHERE state = 'queued' ORDER BY started_at, id LIMIT ` + strconv.Itoa(claimPrefixLength) + `) AS candidate
WHERE (candidate.next_attempt_at IS NULL OR candidate.next_attempt_at <= ?)
AND NOT EXISTS (SELECT 1 FROM jobs AS active WHERE active.owner = candidate.owner AND active.state = 'running' AND (active.lease_expires_at IS NULL OR active.lease_expires_at > ?))
AND NOT EXISTS (SELECT 1 FROM jobs AS older WHERE older.owner = candidate.owner AND older.state = 'queued' AND (older.started_at < candidate.started_at OR (older.started_at = candidate.started_at AND older.id < candidate.id)))`

// selectClaimCandidate returns the oldest eligible queued job (optionally of
// the given kinds), or sql.ErrNoRows. Eligible means: past its retry
// backoff, its owner has no running job with a live lease, and no older job
// of the same owner is queued.
func selectClaimCandidate(q interface {
	QueryRow(string, ...any) *sql.Row
}, nowNanos int64, kinds []string) (id string, payload []byte, kind, owner string, startedAt int64, err error) {
	args := []any{nowNanos, nowNanos}
	filter := ""
	if len(kinds) > 0 {
		placeholders := make([]string, len(kinds))
		for i, kind := range kinds {
			placeholders[i] = "?"
			args = append(args, kind)
		}
		filter = " AND candidate.kind IN (" + strings.Join(placeholders, ",") + ")"
	}
	// The common case: an eligible job near the front of the queue. Scanning
	// a bounded prefix in claim order is exact, because the first eligible
	// job in global order is found whenever it lies within the prefix.
	err = q.QueryRow(claimPrefixQuery+filter+` ORDER BY candidate.started_at, candidate.id LIMIT 1`, args...).Scan(&id, &payload, &kind, &owner, &startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		// The whole prefix is blocked behind running or backed-off owners:
		// search owner queue heads instead of every blocked row.
		err = q.QueryRow(claimNextQuery+filter+` ORDER BY candidate.started_at, candidate.id LIMIT 1`, args...).Scan(&id, &payload, &kind, &owner, &startedAt)
	}
	return id, payload, kind, owner, startedAt, err
}

// ClaimNext atomically claims the oldest eligible queued job directly in SQL.
// This avoids relying on a stale in-memory snapshot when multiple workers or
// hosts share the control-plane database.
func (j *Jobs) ClaimNext(owner string, kinds ...string) (Job, bool, error) {
	if j.db == nil || strings.TrimSpace(owner) == "" {
		return Job{}, false, errors.New("durable claim requires a worker owner")
	}
	tx, err := beginImmediate(context.Background(), j.db)
	if err != nil {
		return Job{}, false, err
	}
	defer tx.Rollback()
	nowNanos := time.Now().UTC().UnixNano()
	limit := j.workerLimit
	if limit < 1 {
		limit = 1
	}
	var active int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM jobs WHERE state = 'running' AND (lease_expires_at IS NULL OR lease_expires_at > ?)`, nowNanos).Scan(&active); err != nil {
		return Job{}, false, err
	}
	if active >= limit {
		return Job{}, false, nil
	}
	id, payload, kind, jobOwner, startedAt, err := selectClaimCandidate(tx, nowNanos, kinds)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	// Decode and decrypt before committing the lease. A bad durable payload is
	// permanent for this record; quarantine it instead of letting lease expiry
	// requeue it forever and block later work for the same owner.
	var persisted persistedJob
	decodeErr := json.Unmarshal(payload, &persisted)
	var item Job
	if decodeErr == nil {
		item = persisted.Job
		item.Payload = decodePersistedJobPayload(persisted.Payload)
		var opened []byte
		opened, decodeErr = j.openPayload(&item, item.Payload)
		if decodeErr == nil {
			item.Payload = opened
		}
	}
	if decodeErr != nil {
		if errors.Is(decodeErr, errJobPayloadKeyUnavailable) {
			return Job{}, false, fmt.Errorf("cannot claim durable job %s: %w", id, decodeErr)
		}
		diagnostic := "permanent job payload error: " + decodeErr.Error()
		finished := time.Now().UTC()
		if json.Unmarshal(payload, &persisted) == nil {
			persisted.Job.State = "dead-letter"
			persisted.Job.Error = diagnostic
			persisted.Job.FinishedAt = &finished
		} else {
			// Keep the invalid bytes for forensic review while making the row
			// readable by normal durable-job queries and startup recovery.
			encodedPayload, _ := json.Marshal(payload)
			persisted = persistedJob{Job: Job{ID: id, Kind: kind, User: jobOwner, StartedAt: time.Unix(0, startedAt).UTC(), State: "dead-letter", Error: diagnostic, FinishedAt: &finished}, Payload: encodedPayload}
		}
		if encoded, marshalErr := json.Marshal(&persisted); marshalErr == nil {
			payload = encoded
		}
		if _, err := tx.Exec(`UPDATE jobs SET state='dead-letter', finished_at=?, payload=?, lease_owner=NULL, lease_token=NULL, lease_expires_at=NULL, next_attempt_at=NULL, updated_at=unixepoch() WHERE id=? AND state='queued'`, finished.UnixNano(), payload, id); err != nil {
			return Job{}, false, err
		}
		var revision int64
		if err := tx.QueryRow(`SELECT revision FROM jobs WHERE id=?`, id).Scan(&revision); err != nil {
			return Job{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return Job{}, false, err
		}
		log.Printf("quarantined unreadable durable job %s: %v", id, decodeErr)
		if json.Unmarshal(payload, &persisted) == nil {
			persisted.Job.Payload = nil
			persisted.Job.Revision = revision
			j.mu.Lock()
			j.items[id] = &persisted.Job
			j.mu.Unlock()
			j.publish(persisted.Job)
		}
		return Job{}, false, nil
	}
	leaseToken, err := randomSecret()
	if err != nil {
		return Job{}, false, fmt.Errorf("create durable job lease token: %w", err)
	}
	expires := time.Now().UTC().Add(j.leaseDuration())
	if err := tx.QueryRow(`SELECT revision FROM jobs WHERE id=?`, id).Scan(&item.Revision); err != nil {
		return Job{}, false, err
	}
	result, err := tx.Exec(`UPDATE jobs SET state='running', lease_owner=?, lease_token=?, lease_expires_at=?, updated_at=unixepoch() WHERE id=? AND state='queued'`, owner, leaseToken, expires.UnixNano(), id)
	if err != nil {
		return Job{}, false, err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return Job{}, false, nil
	}
	if err := tx.Commit(); err != nil {
		return Job{}, false, err
	}
	item.State = "running"
	item.LeaseOwner = owner
	item.LeaseToken = leaseToken
	item.LeaseExpires = &expires
	item.Revision++
	j.mu.Lock()
	j.items[id] = &item
	j.mu.Unlock()
	j.publish(item)
	return item, true, nil
}

// nonRetryableJobError marks a handler failure that must not be retried
// automatically, because a retry could act on state the failed attempt left
// behind. The job is dead-lettered immediately for operator review.
type nonRetryableJobError struct{ err error }

func (e nonRetryableJobError) Error() string { return e.err.Error() }
func (e nonRetryableJobError) Unwrap() error { return e.err }

func doNotRetry(err error) error {
	if err == nil {
		return nil
	}
	return nonRetryableJobError{err: err}
}

func isNonRetryableJobError(err error) bool {
	var target nonRetryableJobError
	return errors.As(err, &target)
}

// FailClaim records a worker failure and schedules bounded exponential retry.
// Jobs that exhaust MaxAttempts become dead-letter records for operator review.
func (j *Jobs) FailClaim(id, leaseToken, message string) error {
	return j.failClaim(id, leaseToken, message, true)
}

func (j *Jobs) failClaim(id, leaseToken, message string, retry bool) error {
	return j.failClaimWithOutput(id, leaseToken, message, retry, nil)
}

func (j *Jobs) failClaimWithOutput(id, leaseToken, message string, retry bool, output []byte) error {
	if j.db == nil || id == "" || leaseToken == "" {
		return errors.New("durable failure requires a job ID and owner")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	item, ok := j.items[id]
	if !ok || item == nil || item.State != "running" || item.LeaseToken != leaseToken {
		return errJobLeaseNotHeld
	}
	previous := *item
	if len(output) > 0 {
		item.Output = append([]byte(nil), output...)
	}
	item.Attempts++
	item.Error = strings.TrimSpace(message)
	item.LeaseOwner = ""
	item.LeaseToken = ""
	item.LeaseExpires = nil
	if !retry || item.MaxAttempts > 0 && item.Attempts >= item.MaxAttempts {
		item.State = "dead-letter"
		now := time.Now().UTC()
		item.FinishedAt = &now
	} else {
		item.State = "queued"
		seconds := 1 << min(item.Attempts, 8)
		next := time.Now().UTC().Add(time.Duration(seconds) * time.Second)
		item.NextAttempt = &next
	}
	if err := j.persistDurableItemCAS(item, leaseToken); err != nil {
		*item = previous
		return err
	}
	j.publish(*item)
	return nil
}

// UpdateClaim persists worker progress without changing ownership.
func (j *Jobs) UpdateClaim(id, leaseToken string, progress int) error {
	if j.db == nil || id == "" || leaseToken == "" {
		return errors.New("durable progress requires a job ID and owner")
	}
	if progress < 0 {
		progress = 0
	}
	if progress > 100 {
		progress = 100
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	item, ok := j.items[id]
	if !ok || item == nil || item.State != "running" || item.LeaseToken != leaseToken {
		return errJobLeaseNotHeld
	}
	previous := *item
	item.Progress = progress
	if err := j.persistDurableItemCAS(item, leaseToken); err != nil {
		*item = previous
		return err
	}
	j.publish(*item)
	return nil
}

// UpdateClaimPayload persists replay-safe workflow state while a durable job
// is running. This is used when a workflow has completed an expensive local
// phase and must retry only a later remote phase.
func (j *Jobs) UpdateClaimPayload(id, leaseToken string, payload []byte) error {
	if j.db == nil || id == "" || leaseToken == "" {
		return errors.New("durable payload update requires a job ID and owner")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	item, ok := j.items[id]
	if !ok || item == nil || item.State != "running" || item.LeaseToken != leaseToken {
		return errJobLeaseNotHeld
	}
	previous := append([]byte(nil), item.Payload...)
	item.Payload = append([]byte(nil), payload...)
	if err := j.persistDurableItemCAS(item, leaseToken); err != nil {
		item.Payload = previous
		return err
	}
	j.publish(*item)
	return nil
}

func (j *Jobs) RequestCancel(id string) error {
	if j.db == nil || id == "" {
		return errors.New("durable cancellation requires a job ID")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	var state string
	if err := j.db.QueryRow(`SELECT state FROM jobs WHERE id = ?`, id).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("job is not cancellable")
		}
		return err
	}
	now := time.Now().UTC()
	switch state {
	case "queued":
		result, err := j.db.Exec(`UPDATE jobs SET state='cancelled', finished_at=?, cancel_requested=1, updated_at=unixepoch() WHERE id=? AND state='queued'`, now.UnixNano(), id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count != 1 {
			return errors.New("job is no longer queued")
		}
		if item := j.items[id]; item != nil {
			item.State, item.Cancel, item.FinishedAt = "cancelled", true, &now
			item.Revision++
			j.publish(*item)
		}
		return nil
	case "running":
		result, err := j.db.Exec(`UPDATE jobs SET cancel_requested=1, updated_at=unixepoch() WHERE id=? AND state='running'`, id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count != 1 {
			return errors.New("job is no longer running")
		}
		if item := j.items[id]; item != nil {
			item.Cancel = true
			item.Revision++
			j.publish(*item)
		}
		return nil
	default:
		return errors.New("job is not cancellable")
	}
}

// RequeueDeadLetter moves one operator-reviewed dead-letter job back to the
// durable queue. Attempts are reset because the operator is asserting that
// the original failure condition has been addressed.
func (j *Jobs) RequeueDeadLetter(id string) error {
	if j.db == nil || strings.TrimSpace(id) == "" {
		return errors.New("dead-letter retry requires a job ID")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	var raw []byte
	if err := j.db.QueryRow(`SELECT payload FROM jobs WHERE id=? AND state='dead-letter'`, id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("job is not a dead-letter record")
		}
		return err
	}
	var persisted persistedJob
	if err := json.Unmarshal(raw, &persisted); err != nil {
		return fmt.Errorf("decode dead-letter job: %w", err)
	}
	persisted.Job.Payload = decodePersistedJobPayload(persisted.Payload)
	opened, err := j.openPayload(&persisted.Job, persisted.Job.Payload)
	if err != nil {
		return fmt.Errorf("open dead-letter job payload: %w", err)
	}
	persisted.Job.Payload = opened
	item := &persisted.Job
	if item.State != "dead-letter" {
		return errors.New("job is not a dead-letter record")
	}
	item.State = "queued"
	item.Error = ""
	item.FinishedAt = nil
	item.NextAttempt = nil
	item.LeaseOwner = ""
	item.LeaseExpires = nil
	item.Cancel = false
	item.Attempts = 0
	item.Progress = 0
	data, finished, _, _, err := j.encodeDurableItem(item)
	if err != nil {
		return err
	}
	result, err := j.db.Exec(`UPDATE jobs SET kind=?, operation_key=?, state=?, owner=?, started_at=?, finished_at=?, payload=?, lease_owner=NULL, lease_token=NULL, lease_expires_at=NULL, next_attempt_at=NULL, cancel_requested=0, updated_at=unixepoch() WHERE id=? AND state='dead-letter'`, item.Kind, item.OperationKey, item.State, item.User, item.StartedAt.UnixNano(), finished, data, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("job is no longer a dead-letter record")
	}
	item.Revision++
	j.items[id] = item
	j.publish(*item)
	return nil
}

// CancellationRequestedWithError reads the authoritative cancellation bit.
// A successfully missing durable row is no longer runnable; database errors
// remain errors so workers do not misreport an outage as operator cancellation.
func (j *Jobs) CancellationRequestedWithError(id string) (bool, error) {
	if j.db != nil {
		var requested int
		err := j.db.QueryRow(`SELECT cancel_requested FROM jobs WHERE id = ?`, id).Scan(&requested)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read durable job cancellation state: %w", err)
		}
		return requested != 0, nil
	}
	j.mu.RLock()
	defer j.mu.RUnlock()
	item, ok := j.items[id]
	return ok && item != nil && item.Cancel, nil
}

// CancellationRequested lets legacy callers fail closed at a safe checkpoint.
// Production handlers use CheckNotCancelled so a database outage is recorded
// as an unavailable state, not as an explicit cancellation.
func (j *Jobs) CancellationRequested(id string) bool {
	requested, err := j.CancellationRequestedWithError(id)
	return err != nil || requested
}

func (j *Jobs) CheckNotCancelled(id string) error {
	requested, err := j.CancellationRequestedWithError(id)
	if err != nil {
		return fmt.Errorf("verify durable job cancellation state: %w", err)
	}
	if requested {
		return context.Canceled
	}
	return nil
}

type DurableJobHandler func(context.Context, Job) ([]byte, error)

type JobQueueStats struct {
	Queued             int
	Running            int
	DeadLetter         int
	OldestQueuedAt     time.Time
	OldestDeadLetterAt time.Time
}

const maxListedActiveJobs = 100

func (j *Jobs) QueueStats() (JobQueueStats, error) {
	if j.db == nil {
		return JobQueueStats{}, errors.New("queue statistics require the control-plane database")
	}
	var stats JobQueueStats
	var oldest, oldestDeadLetter sql.NullInt64
	err := j.db.QueryRow(`
		SELECT
			COALESCE(SUM(CASE WHEN state = 'queued' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN state = 'running' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN state = 'dead-letter' THEN 1 ELSE 0 END), 0),
			MIN(CASE WHEN state = 'queued' THEN started_at END),
			MIN(CASE WHEN state = 'dead-letter' THEN finished_at END)
		FROM jobs`).Scan(&stats.Queued, &stats.Running, &stats.DeadLetter, &oldest, &oldestDeadLetter)
	if err != nil {
		return JobQueueStats{}, err
	}
	if oldest.Valid {
		stats.OldestQueuedAt = time.Unix(0, oldest.Int64)
	}
	if oldestDeadLetter.Valid {
		stats.OldestDeadLetterAt = time.Unix(0, oldestDeadLetter.Int64)
	}
	return stats, nil
}

// ReadinessStatus performs the bounded database and capacity-ledger checks
// used by frequent health probes in one SQLite query. This matters because
// the panel uses a single connection: separate checks can each wait for their
// own timeout while competing with job traffic. Full integrity verification
// runs in maintenance and is exposed through IntegrityStatus.
func (j *Jobs) ReadinessStatus() (ReadinessCheck, error) {
	if j == nil || j.db == nil {
		return ReadinessCheck{Ready: false, Detail: "durable capacity ledger database is unavailable"}, errors.New("control-plane database is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	var result, tables, columns int
	err := j.db.QueryRowContext(ctx, `
		SELECT 1,
			(SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='capacity_reservations'),
			(SELECT COUNT(*) FROM pragma_table_info('capacity_reservations')
			 WHERE name IN ('reservation_id','device','bytes','workflow','staging_path','created_at','owner_pid','owner_start'))
	`).Scan(&result, &tables, &columns)
	if err != nil {
		return ReadinessCheck{Ready: false, Detail: fmt.Sprintf("durable capacity reservation ledger is unavailable: %v", err)}, err
	}
	if result != 1 {
		err := fmt.Errorf("control-plane readiness query returned %d", result)
		return ReadinessCheck{Ready: false, Detail: "durable capacity reservation ledger is unavailable: " + err.Error()}, err
	}
	if tables != 1 || columns != 8 {
		return ReadinessCheck{Ready: false, Detail: fmt.Sprintf("durable capacity reservation schema is incomplete (table=%d, required columns=%d/8)", tables, columns)}, nil
	}
	return ReadinessCheck{Ready: true, Detail: "durable capacity reservation ledger is readable"}, nil
}

// VerifyIntegrity runs the expensive structural check outside the readiness
// request path and records its latest result for operators.
func (j *Jobs) VerifyIntegrity(ctx context.Context) error {
	if j == nil || j.db == nil {
		return errors.New("control-plane database is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var result string
	err := j.db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&result)
	if err == nil && strings.TrimSpace(strings.ToLower(result)) != "ok" {
		err = fmt.Errorf("SQLite quick_check returned %q", result)
	}
	j.integrityMu.Lock()
	j.integrityAt = time.Now().UTC()
	j.integrityErr = err
	j.integrityMu.Unlock()
	return err
}

// IntegrityCheck is retained for explicit operator/doctor checks. Readiness
// probes use LightweightReadiness instead.
func (j *Jobs) IntegrityCheck() error {
	return j.VerifyIntegrity(context.Background())
}

func (j *Jobs) IntegrityStatus() (checkedAt time.Time, err error, checked bool) {
	if j == nil {
		return time.Time{}, errors.New("job store is unavailable"), false
	}
	j.integrityMu.RLock()
	defer j.integrityMu.RUnlock()
	if j.integrityAt.IsZero() {
		return time.Time{}, nil, false
	}
	return j.integrityAt, j.integrityErr, true
}

// RunWorker consumes the durable queue until ctx is cancelled. It is kept
// independent of HTTP and platform helpers so it can run in the panel process
// during the single-host phase or in a separately supervised worker later.
func (j *Jobs) RunWorker(ctx context.Context, owner string, kinds []string, poll time.Duration, handler DurableJobHandler) error {
	if j.db == nil || strings.TrimSpace(owner) == "" || handler == nil {
		return errors.New("durable worker requires a database, owner, and handler")
	}
	if j.requireCompatibleWorker.Load() {
		if err := j.verifyWorkerContract(); err != nil {
			return fmt.Errorf("refusing incompatible durable worker startup: %w", err)
		}
	}
	if poll <= 0 {
		poll = time.Second
	}
	backoff := workerBackoff{base: poll}
	// Startup database steps retry like the loop's: the panel's embedded
	// worker is never restarted, so it must not give up on a momentary lock.
	for {
		if _, err := j.RequeueExpired(); err == nil {
			break
		} else if !j.workerTransientFailure(ctx, owner, "requeue expired jobs at startup", err, &backoff) {
			return ctx.Err()
		}
	}
	startedAt := time.Now().UTC()
	heartbeat := &workerHeartbeatState{currentJobs: make(map[string]bool)}
	currentJobs := func() []string {
		heartbeat.mu.RLock()
		defer heartbeat.mu.RUnlock()
		result := make([]string, 0, len(heartbeat.currentJobs))
		for jobID := range heartbeat.currentJobs {
			result = append(result, jobID)
		}
		sort.Strings(result)
		return result
	}
	hostID := workerHostID()
	for {
		if err := j.publishWorkerHeartbeat(owner, hostID, os.Getpid(), startedAt, kinds, currentJobs()); err == nil {
			break
		} else if !j.workerTransientFailure(ctx, owner, "publish its heartbeat at startup", err, &backoff) {
			return ctx.Err()
		}
	}
	heartbeatStop := make(chan struct{})
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(workerHeartbeatFreshness / 3)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := j.publishWorkerHeartbeat(owner, hostID, os.Getpid(), startedAt, kinds, currentJobs()); err != nil {
					log.Printf("publish worker heartbeat %s: %v", owner, err)
				}
			case <-heartbeatStop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() {
		close(heartbeatStop)
		<-heartbeatDone
		if err := j.removeWorkerHeartbeat(owner); err != nil {
			log.Printf("remove worker heartbeat %s: %v", owner, err)
		}
	}()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	requeueTicker := time.NewTicker(j.leaseDuration() / 3)
	defer requeueTicker.Stop()
	paused := false
	for {
		if j.requireCompatibleWorker.Load() {
			if err := j.verifyWorkerContract(); err != nil {
				return fmt.Errorf("worker contract changed; refusing further job claims: %w", err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-requeueTicker.C:
			if _, err := j.RequeueExpired(); err != nil {
				if !j.workerTransientFailure(ctx, owner, "requeue expired jobs", err, &backoff) {
					return ctx.Err()
				}
				continue
			}
			j.mu.Lock()
			j.pruneFinishedCacheLocked(time.Now().Add(-finishedCacheRetention))
			j.mu.Unlock()
		default:
		}
		if open, reason := j.claimsOpen(); !open {
			if !paused {
				log.Printf("worker %s paused before claiming jobs: %s", owner, reason)
				paused = true
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
			continue
		} else if paused {
			log.Printf("worker %s resumed claiming jobs", owner)
			paused = false
		}
		item, claimed, err := j.ClaimNext(owner, kinds...)
		if err != nil {
			if !j.workerTransientFailure(ctx, owner, "claim a job", err, &backoff) {
				return ctx.Err()
			}
			continue
		}
		j.workerRecovered(owner, &backoff)
		if claimed {
			heartbeat.mu.Lock()
			heartbeat.currentJobs[item.ID] = true
			heartbeat.mu.Unlock()
			cancelRequested, cancelErr := j.CancellationRequestedWithError(item.ID)
			if cancelErr != nil {
				heartbeat.mu.Lock()
				delete(heartbeat.currentJobs, item.ID)
				heartbeat.mu.Unlock()
				// The claim's lease expires and the job is requeued.
				if !j.workerTransientFailure(ctx, owner, "verify cancellation state for job "+item.ID, cancelErr, &backoff) {
					return ctx.Err()
				}
				continue
			}
			if cancelRequested {
				if err := j.finishClaim(item.ID, item.LeaseToken, func(job *Job) {
					job.State = "cancelled"
					now := time.Now().UTC()
					job.FinishedAt = &now
				}); err != nil {
					if errors.Is(err, errJobLeaseNotHeld) {
						heartbeat.mu.Lock()
						delete(heartbeat.currentJobs, item.ID)
						heartbeat.mu.Unlock()
						continue
					}
					heartbeat.mu.Lock()
					delete(heartbeat.currentJobs, item.ID)
					heartbeat.mu.Unlock()
					if !j.workerTransientFailure(ctx, owner, "cancel job "+item.ID, err, &backoff) {
						return ctx.Err()
					}
					continue
				}
				heartbeat.mu.Lock()
				delete(heartbeat.currentJobs, item.ID)
				heartbeat.mu.Unlock()
				continue
			}
			var output []byte
			output, err = func() (runOutput []byte, runErr error) {
				handlerCtx, stopLease := j.maintainLeaseContext(ctx, &item)
				defer stopLease()
				defer func() {
					if recovered := recover(); recovered != nil {
						runErr = fmt.Errorf("worker panic: %v\n%s", recovered, debug.Stack())
					}
				}()
				return handler(handlerCtx, item)
			}()
			if err != nil {
				if failErr := j.failClaimWithOutput(item.ID, item.LeaseToken, err.Error(), !isNonRetryableJobError(err), output); failErr != nil {
					heartbeat.mu.Lock()
					delete(heartbeat.currentJobs, item.ID)
					heartbeat.mu.Unlock()
					if errors.Is(failErr, errJobLeaseNotHeld) {
						// A replacement worker owns the claim now. It is responsible
						// for completing or retrying the durable operation.
						continue
					}
					// The claim's lease expires and the job is retried.
					if !j.workerTransientFailure(ctx, owner, "record failure of job "+item.ID, failErr, &backoff) {
						return ctx.Err()
					}
					continue
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
			} else if err := j.finishClaim(item.ID, item.LeaseToken, func(job *Job) {
				job.State = "completed"
				job.Progress = 100
				job.Output = append([]byte(nil), output...)
				now := time.Now().UTC()
				job.FinishedAt = &now
			}); err != nil {
				heartbeat.mu.Lock()
				delete(heartbeat.currentJobs, item.ID)
				heartbeat.mu.Unlock()
				if errors.Is(err, errJobLeaseNotHeld) {
					continue
				}
				// The claim's lease expires and the job is retried.
				if !j.workerTransientFailure(ctx, owner, "record completion of job "+item.ID, err, &backoff) {
					return ctx.Err()
				}
				continue
			}
			heartbeat.mu.Lock()
			delete(heartbeat.currentJobs, item.ID)
			heartbeat.mu.Unlock()
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		case <-requeueTicker.C:
			// The loop's top-level select handles lease recovery while work is
			// being claimed or completed. When the queue is idle, this select is
			// the only place that can observe the recovery ticker; omitting it
			// leaves abandoned jobs in running forever after their leases expire.
			if _, err := j.RequeueExpired(); err != nil {
				if !j.workerTransientFailure(ctx, owner, "requeue expired jobs", err, &backoff) {
					return ctx.Err()
				}
				continue
			}
			j.mu.Lock()
			j.pruneFinishedCacheLocked(time.Now().Add(-finishedCacheRetention))
			j.mu.Unlock()
		}
	}
}

// workerBackoff spaces retries of a worker step that failed with a
// control-plane database error.
type workerBackoff struct {
	base     time.Duration
	delay    time.Duration
	failures int
	// recorded is the error the worker last reported for readiness.
	recorded error
}

const maxWorkerBackoff = 30 * time.Second

func (b *workerBackoff) next() time.Duration {
	if b.delay <= 0 {
		b.delay = b.base
	} else if b.delay *= 2; b.delay > maxWorkerBackoff {
		b.delay = maxWorkerBackoff
	}
	b.failures++
	return b.delay
}

func (b *workerBackoff) reset() {
	b.delay, b.failures = 0, 0
}

// workerRecovered clears the readiness error a worker reported once its
// loop works again, unless a different failure has replaced it since.
func (j *Jobs) workerRecovered(owner string, backoff *workerBackoff) {
	if backoff.failures == 0 {
		return
	}
	log.Printf("worker %s recovered after %d failed attempts", owner, backoff.failures)
	j.mu.Lock()
	if backoff.recorded != nil && j.persistErr != nil && errors.Is(j.persistErr, backoff.recorded) {
		j.persistErr = nil
	}
	j.mu.Unlock()
	backoff.recorded = nil
	backoff.reset()
}

// workerTransientFailure handles a database error inside the worker loop.
// Such errors are transient (a lock race with another process, a brief
// outage): the worker logs, records the failure for readiness, waits with
// backoff, and keeps running. Exiting instead would kill the worker process
// (or silently stop the panel's embedded worker for good) and cancel the
// jobs its sibling consumers are running. A claim whose bookkeeping failed
// is not lost: its lease expires and the job is requeued. It reports false
// only when ctx ended.
func (j *Jobs) workerTransientFailure(ctx context.Context, owner, step string, err error, backoff *workerBackoff) bool {
	delay := backoff.next()
	if backoff.failures == 1 || backoff.failures%20 == 0 {
		log.Printf("worker %s could not %s (attempt %d, retrying in %s): %v", owner, step, backoff.failures, delay, err)
	}
	j.mu.Lock()
	// A fixed operation name: the step can name a job and must not become
	// an unbounded metrics or log label.
	j.observePersistFailureLocked("durable_worker_loop", err)
	backoff.recorded = j.persistErr
	j.mu.Unlock()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// RunWorkerPool runs the durable worker with the configured number of local
// consumers. Each consumer has its own lease owner and heartbeat, while
// ClaimNext provides the cross-process atomic queue admission.
func (j *Jobs) RunWorkerPool(ctx context.Context, owner string, kinds []string, poll time.Duration, concurrency int, handler DurableJobHandler) error {
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency == 1 {
		return j.RunWorker(ctx, owner, kinds, poll, handler)
	}
	poolCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, concurrency)
	var workers sync.WaitGroup
	for index := 0; index < concurrency; index++ {
		workerOwner := fmt.Sprintf("%s-%d", owner, index)
		workers.Add(1)
		go func() {
			defer workers.Done()
			err := j.RunWorker(poolCtx, workerOwner, kinds, poll, handler)
			if err != nil && !errors.Is(err, context.Canceled) {
				cancel()
			}
			errs <- err
		}()
	}
	workers.Wait()
	close(errs)
	if err := ctx.Err(); err != nil {
		return err
	}
	for err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	return context.Canceled
}

// maintainLease keeps a local long-running execution owned until its callback
// finishes. A worker that loses the lease is logged and must not silently
// assume another worker will preserve its side effects.
func (j *Jobs) maintainLease(item *Job) func() {
	if j.db == nil || item == nil || item.LeaseToken == "" {
		return func() {}
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	interval := j.leaseDuration() / 3
	go func(owner, id string) {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				ok, err := j.Renew(id, owner)
				if err != nil {
					log.Printf("renew job lease %s: %v", id, err)
				} else if !ok {
					log.Printf("job lease %s is no longer owned by local worker", id)
					return
				}
			case <-stop:
				return
			}
		}
	}(item.LeaseToken, item.ID)
	return func() {
		close(stop)
		<-done
	}
}

// maintainLeaseContext renews a durable worker lease and cancels the handler
// context as soon as renewal fails or ownership is lost. Continuing a handler
// after that boundary could let two workers perform the same side effect.
func (j *Jobs) maintainLeaseContext(parent context.Context, item *Job) (context.Context, func()) {
	if j.db == nil || item == nil || item.LeaseToken == "" {
		return parent, func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	stop := make(chan struct{})
	done := make(chan struct{})
	interval := j.leaseDuration() / 3
	go func(owner, id string) {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				ok, err := j.Renew(id, owner)
				if err != nil {
					log.Printf("renew job lease %s: %v", id, err)
					cancel()
					return
				}
				if !ok {
					log.Printf("job lease %s is no longer owned by local worker", id)
					cancel()
					return
				}
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}(item.LeaseToken, item.ID)
	return ctx, func() {
		close(stop)
		<-done
		cancel()
	}
}

func (j *Jobs) SubmitCloud(id, target string, work func() (CloudActionResult, error)) error {
	j.admission.RLock()
	defer j.admission.RUnlock()
	if !j.reserve(target) {
		return ErrJobBusy
	}
	j.wg.Add(1)
	item := &Job{ID: id, Revision: 1, Kind: "cloud.action", State: "running", User: target, StartedAt: time.Now().UTC()}
	if err := j.add(item); err != nil {
		j.wg.Done()
		j.release(target)
		return fmt.Errorf("persist queued job: %w", err)
	}
	go func() {
		defer j.wg.Done()
		defer j.release(target)
		stopLease := j.maintainLease(item)
		defer stopLease()
		result, err := work()
		now := time.Now().UTC()
		j.mu.Lock()
		item.FinishedAt = &now
		if err != nil {
			item.State = "failed"
			item.Error = err.Error()
		} else {
			item.State = "completed"
			item.Cloud = &result
		}
		j.mu.Unlock()
		j.complete(item)
	}()
	return nil
}

type jobStore struct {
	Version int    `json:"version"`
	Jobs    []*Job `json:"jobs"`
}

// decodeJobStore accepts both the versioned object written by current
// releases and the top-level array written by older releases. Keeping this
// compatibility at the file boundary lets upgrades preserve queued and
// completed work instead of treating a valid legacy file as corrupt state.
func decodeJobStore(data []byte) (jobStore, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return jobStore{}, errors.New("job state is empty")
	}
	if trimmed[0] == '[' {
		var jobs []*Job
		if err := json.Unmarshal(trimmed, &jobs); err != nil {
			return jobStore{}, err
		}
		return jobStore{Version: 1, Jobs: jobs}, nil
	}
	var store jobStore
	if err := json.Unmarshal(trimmed, &store); err != nil {
		return jobStore{}, err
	}
	return store, nil
}

type Jobs struct {
	// maxPending bounds queued plus running durable jobs at enqueue; 0 means
	// defaultMaxPendingJobs.
	maxPending    atomic.Int64
	mu            sync.RWMutex
	items         map[string]*Job
	admissionGate *jobadmission.Admission
	activeDomains map[string]bool
	activeTargets map[string]bool
	wg            sync.WaitGroup
	admission     sync.RWMutex
	path          string
	db            *sql.DB
	ownedDB       *sql.DB
	persistErr    error
	payloadKey    []byte // pre-v2 key: SHA-256 of the account key
	payloadBox    *secretbox.Box
	// legacyPayloads permits reading payloads sealed without binding to
	// their job (or stored unsealed) until the store has been migrated;
	// legacyPayloadsSeen records that one was read.
	legacyPayloads     atomic.Bool
	legacyPayloadsSeen atomic.Bool
	leaseTTL           time.Duration
	workerLimit        int
	subscriberMu       sync.RWMutex
	subscribers        map[chan JobEvent]struct{}
	// stateErrors receives categorized persistence failures for metrics and
	// operator visibility; nil in tests that do not observe them.
	stateErrors  func(state.StateError)
	integrityMu  sync.RWMutex
	integrityAt  time.Time
	integrityErr error
	// claimGate, when set, must report open before a worker claims a job.
	claimGate               atomic.Pointer[func() (bool, string)]
	requireCompatibleWorker atomic.Bool
}

// SetClaimGate makes workers claim jobs only while gate reports open. The
// panel and the external worker use it to wait for startup recovery.
func (j *Jobs) SetClaimGate(gate func() (bool, string)) {
	j.claimGate.Store(&gate)
}

// RequireCompatibleWorker makes durable job admission fail closed unless a
// fresh worker matches this process release, build, protocol, and job-kind
// contract. Both panel and external-worker processes enable it in external
// worker mode.
func (j *Jobs) RequireCompatibleWorker(required bool) {
	j.requireCompatibleWorker.Store(required)
}

func (j *Jobs) admissionWorkerReady() error {
	if !j.requireCompatibleWorker.Load() {
		return nil
	}
	ready, detail, err := j.workerReadiness(durableWorkerJobKinds, workerHeartbeatFreshness)
	if err != nil || !ready {
		if strings.TrimSpace(detail) == "" {
			detail = "worker heartbeat is unavailable"
		}
		return fmt.Errorf("%w: %s", ErrDurableWorkerUnavailable, detail)
	}
	return nil
}

// SetMaxPending sets the pending-job admission limit (queued plus running).
func (j *Jobs) SetMaxPending(limit int) {
	j.maxPending.Store(int64(limit))
}

// pendingLimit is the configured cap on queued and running jobs.
func (j *Jobs) pendingLimit() int64 {
	limit := j.maxPending.Load()
	if limit <= 0 {
		limit = defaultMaxPendingJobs
	}
	return limit
}

// persistAdmittedItem inserts a newly queued job only if the pending backlog
// is below the limit, as one write transaction. BEGIN IMMEDIATE takes
// SQLite's writer reservation before the count, so no other enqueue (in this
// or another process) can commit between the count and the insert, and no
// stale WAL snapshot has to be upgraded. The limit is therefore exact.
func (j *Jobs) persistAdmittedItem(item *Job) error {
	data, finished, leaseExpires, nextAttempt, err := j.encodeDurableItem(item)
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := j.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open job admission connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin job admission: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK") // best-effort: abandoning an uncommitted transaction; the original error is returned
		}
	}()
	var pending int64
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE state IN ('queued', 'running')`).Scan(&pending); err != nil {
		return fmt.Errorf("count pending durable jobs: %w", err)
	}
	if limit := j.pendingLimit(); pending >= limit {
		return fmt.Errorf("%w (%d pending, limit %d)", ErrJobQueueFull, pending, limit)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO jobs (id, kind, operation_key, idempotency_expires_at, state, owner, started_at, finished_at, payload, lease_owner, lease_token, lease_expires_at, next_attempt_at, cancel_requested, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, unixepoch())`, item.ID, item.Kind, item.OperationKey, nullableTimeNano(item.IdempotencyExpiresAt), item.State, item.User, item.StartedAt.UnixNano(), finished, data, nullString(item.LeaseOwner), nullString(item.LeaseToken), leaseExpires, nextAttempt, boolInt(item.Cancel)); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit job admission: %w", err)
	}
	committed = true
	return nil
}

// jobAdmissionRefused reports whether an enqueue error is a temporary
// admission refusal the client should retry later (503), rather than a
// persistence failure.
func jobAdmissionRefused(err error) bool {
	return errors.Is(err, ErrJobQueueFull) || errors.Is(err, ErrDurableWorkerUnavailable)
}

// writeJobEnqueueError answers a failed enqueue: 503 with Retry-After for an
// admission refusal, otherwise 500 with message.
func writeJobEnqueueError(w http.ResponseWriter, err error, message string) {
	if jobAdmissionRefused(err) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	http.Error(w, message, http.StatusInternalServerError)
}

func (j *Jobs) claimsOpen() (bool, string) {
	gate := j.claimGate.Load()
	if gate == nil {
		return true, ""
	}
	return (*gate)()
}

// Durable startup retains every recovery-critical active/dead-letter job and
// only a bounded recent terminal window. Historical listings remain SQL-backed.
const durableTerminalJobCacheLimit = 500

// durableDeadLetterJobCacheLimit bounds the dead-letter jobs loaded at startup;
// the rest stay in the database and are read on demand.
const durableDeadLetterJobCacheLimit = 200

// SetStateErrorObserver reports durable persistence failures to fn.
func (j *Jobs) SetStateErrorObserver(fn func(state.StateError)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stateErrors = fn
}

// observePersistFailureLocked records a failed durable write. Callers hold j.mu.
func (j *Jobs) observePersistFailureLocked(operation string, err error) {
	j.persistErr = err
	if j.stateErrors != nil {
		j.stateErrors(state.Classify(operation, err, "durable job state"))
	}
}

func NewJobs() *Jobs { return newJobs("") }

func OpenJobs(path string, limits ...int) (*Jobs, error) {
	limit := 2
	if len(limits) > 0 && limits[0] > 0 {
		limit = limits[0]
	}
	jobs := newJobs(path, limit)
	if err := jobs.load(); err != nil {
		return nil, err
	}
	return jobs, nil
}

// OpenDurableJobs opens the relational job store used by production. A legacy
// JSON state file is imported once when the database has no jobs, which keeps
// upgrades recoverable without retaining JSON as the live source of truth.
func OpenDurableJobs(databasePath, legacyPath string, limits ...int) (*Jobs, error) {
	db, err := openControlPlaneDB(databasePath)
	if err != nil {
		return nil, err
	}
	j, err := openDurableJobsDB(db, legacyPath, limits...)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	j.ownedDB = db
	return j, nil
}

func openDurableJobsDB(db *sql.DB, legacyPath string, limits ...int) (*Jobs, error) {
	return openDurableJobsDBWithKey(db, legacyPath, "", limits...)
}

func openDurableJobsDBWithKey(db *sql.DB, legacyPath, payloadKey string, limits ...int) (*Jobs, error) {
	return openDurableJobsDBWithKeys(db, legacyPath, payloadKey, nil, limits...)
}

// openDurableJobsDBWithKeys opens the job store with payloads sealed under
// payloadKey; previousKeys (newest first) still open payloads sealed before
// a key rotation, and every such payload is re-sealed under payloadKey.
func openDurableJobsDBWithKeys(db *sql.DB, legacyPath, payloadKey string, previousKeys []string, limits ...int) (*Jobs, error) {
	j := newJobsWithDB(db, limits...)
	if strings.TrimSpace(payloadKey) == "" && len(previousKeys) > 0 {
		return nil, errors.New("previous account keys require STEPANEL_ACCOUNT_KEY")
	}
	if strings.TrimSpace(payloadKey) != "" {
		j.payloadKey = jobPayloadKey(payloadKey)
		box, err := secretbox.NewWithPrevious([]byte(payloadKey), keyBytes(previousKeys), "job-payload")
		if err != nil {
			return nil, err
		}
		j.payloadBox = box
	}
	legacyAllowed, err := legacyCiphertextAllowed(db, encryptionStoreJobPayloads)
	if err != nil {
		return nil, err
	}
	j.legacyPayloads.Store(legacyAllowed)
	if err := j.load(); err != nil {
		return nil, err
	}
	if len(j.items) == 0 && legacyPath != "" {
		legacy, legacyErr := OpenJobs(legacyPath, limits...)
		if legacyErr != nil && !errors.Is(legacyErr, os.ErrNotExist) {
			return nil, fmt.Errorf("load legacy job state: %w", legacyErr)
		}
		if legacyErr == nil && len(legacy.items) > 0 {
			for id, item := range legacy.items {
				j.items[id] = item
			}
			if err := j.persistLocked(); err != nil {
				return nil, fmt.Errorf("migrate legacy job state: %w", err)
			}
		}
	}
	if err := j.normalizeLegacyCloudJobOwners(); err != nil {
		return nil, fmt.Errorf("migrate cloud job resource owners: %w", err)
	}
	if j.payloadBox != nil && j.legacyPayloads.Load() {
		// Re-seal every payload bound to its job, then refuse the legacy
		// formats from now on.
		if j.legacyPayloadsSeen.Load() {
			if err := j.resealLegacyPayloads(); err != nil {
				return nil, fmt.Errorf("re-seal job payloads: %w", err)
			}
		}
		if err := markContextBoundEncryption(db, encryptionStoreJobPayloads); err != nil {
			return nil, err
		}
		j.legacyPayloads.Store(false)
		j.legacyPayloadsSeen.Store(false)
	}
	// Payloads sealed under a previous key are re-sealed after startup by
	// ResealRotatedPayloads, in bounded batches, rather than here.
	return j, nil
}

// durableJobReadTimeout bounds job status reads, listings and the
// idempotency lookup at submission, which serve requests. It outlasts one
// 5-second SQLite busy wait by a write queued ahead on the single
// control-plane connection; a request behind a genuinely slow transaction
// still fails as unavailable instead of hanging.
var durableJobReadTimeout = 7 * time.Second

// jobPayloadResealBatch bounds the rows read and rewritten per transaction
// when re-sealing job payloads, so a large job history never becomes one long
// scan or transaction.
var jobPayloadResealBatch = 500

// resealJobPayloads walks the jobs table in ID order, jobPayloadResealBatch
// rows at a time, and re-seals under the current key every payload that
// stale selects, rewriting each batch in one transaction. A row is replaced
// only if it is unchanged since it was read; a row changed meanwhile is left
// for another pass. progress, when set, is called after each batch.
func (j *Jobs) resealJobPayloads(ctx context.Context, stale func(*Job, []byte) (bool, error), open func(*Job, []byte) ([]byte, error), progress func(scanned, resealed int)) (int, error) {
	total := 0
	for pass := 0; pass < 5; pass++ {
		missed, scanned := 0, 0
		cursor := ""
		for {
			if err := ctx.Err(); err != nil {
				return total, err
			}
			batch, err := j.readResealBatch(ctx, cursor)
			if err != nil {
				return total, err
			}
			if len(batch) == 0 {
				break
			}
			cursor = batch[len(batch)-1].id
			scanned += len(batch)
			resealed, batchMissed, err := j.resealBatch(ctx, batch, stale, open)
			if err != nil {
				return total, err
			}
			total += resealed
			missed += batchMissed
			if progress != nil {
				progress(scanned, total)
			}
			if len(batch) < jobPayloadResealBatch {
				break
			}
		}
		if missed == 0 {
			return total, nil
		}
	}
	return total, errors.New("job payloads kept changing during re-sealing")
}

type resealJobRow struct {
	id        string
	raw       []byte
	persisted persistedJob
}

func (j *Jobs) readResealBatch(ctx context.Context, cursor string) ([]resealJobRow, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT id, payload FROM jobs WHERE id > ? ORDER BY id LIMIT ?`, cursor, jobPayloadResealBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []resealJobRow
	for rows.Next() {
		var row resealJobRow
		if err := rows.Scan(&row.id, &row.raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(row.raw, &row.persisted); err != nil {
			return nil, fmt.Errorf("decode job %s: %w", row.id, err)
		}
		if row.persisted.Job.ID != row.id {
			return nil, fmt.Errorf("job row %s holds the record of job %s", row.id, row.persisted.Job.ID)
		}
		batch = append(batch, row)
	}
	return batch, rows.Err()
}

// resealBatch re-seals the stale payloads of one batch in one transaction and
// reports how many were rewritten and how many had changed since the read.
func (j *Jobs) resealBatch(ctx context.Context, batch []resealJobRow, stale func(*Job, []byte) (bool, error), open func(*Job, []byte) ([]byte, error)) (int, int, error) {
	type rewrite struct {
		id         string
		raw, value []byte
	}
	var rewrites []rewrite
	for _, row := range batch {
		job := row.persisted.Job
		payload := decodePersistedJobPayload(row.persisted.Payload)
		needed, err := stale(&job, payload)
		if err != nil {
			return 0, 0, fmt.Errorf("job %s: %w", row.id, err)
		}
		if !needed {
			continue
		}
		opened, err := open(&job, payload)
		if err != nil {
			return 0, 0, fmt.Errorf("open payload of job %s: %w", row.id, err)
		}
		job.Payload = opened
		sealed, err := j.sealPayload(&job)
		if err != nil {
			return 0, 0, err
		}
		encoded, err := json.Marshal(sealed)
		if err != nil {
			return 0, 0, err
		}
		data, err := json.Marshal(&persistedJob{Job: job, Payload: encoded})
		if err != nil {
			return 0, 0, err
		}
		rewrites = append(rewrites, rewrite{id: row.id, raw: row.raw, value: data})
	}
	if len(rewrites) == 0 {
		return 0, 0, nil
	}
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	resealed, missed := 0, 0
	for _, item := range rewrites {
		result, err := tx.ExecContext(ctx, `UPDATE jobs SET payload = ? WHERE id = ? AND payload = ?`, item.value, item.id, item.raw)
		if err != nil {
			return 0, 0, fmt.Errorf("re-seal job %s: %w", item.id, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
		if changed == 1 {
			resealed++
		} else {
			missed++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit job payload re-seal batch: %w", err)
	}
	return resealed, missed, nil
}

// ResealRotatedPayloads re-seals, in bounded batches, every job payload that
// still opens only with a previous STEPANEL_ACCOUNT_KEY. The service keeps
// running meanwhile, because payloads open under either key, and the work is
// resumable: a re-sealed row opens with the current key and is skipped. Keep
// the previous key configured until this reports completion.
func (j *Jobs) ResealRotatedPayloads(ctx context.Context, progress func(scanned, resealed int)) (int, error) {
	if j.payloadBox == nil || !j.payloadBox.HasPrevious() {
		return 0, nil
	}
	stale := func(job *Job, payload []byte) (bool, error) {
		if !secretbox.IsSealed(payload) {
			return false, nil
		}
		_, previous, err := j.payloadBox.OpenReportingPrevious(payload, job.ID, job.Kind, job.User)
		if err != nil {
			return false, fmt.Errorf("payload opens with neither the current nor a previous key: %w", err)
		}
		return previous, nil
	}
	open := func(job *Job, payload []byte) ([]byte, error) {
		return j.payloadBox.Open(payload, job.ID, job.Kind, job.User)
	}
	return j.resealJobPayloads(ctx, stale, open, progress)
}

// normalizeLegacyCloudJobOwners upgrades pre-namespace job owners after their
// payloads have been opened with the original owner-bound encryption context.
// Re-persisting re-seals each payload against the new typed owner.
func (j *Jobs) normalizeLegacyCloudJobOwners() error {
	if j.db == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, item := range j.items {
		if item == nil || item.Kind != "cloud.action" {
			continue
		}
		var request durableCloudRequest
		if err := json.Unmarshal(item.Payload, &request); err != nil {
			return fmt.Errorf("decode cloud job %s: %w", item.ID, err)
		}
		owner := cloudJobOwner(request)
		if owner == "" || owner == item.User {
			continue
		}
		previous := *item
		item.User = owner
		if err := j.persistDurableItem(item); err != nil {
			*item = previous
			return fmt.Errorf("persist cloud job %s owner: %w", item.ID, err)
		}
	}
	return nil
}

func jobPayloadKey(value string) []byte {
	digest := sha256.Sum256([]byte(value))
	return digest[:]
}

// resealLegacyPayloads re-seals, in bounded batches, payloads written before
// context-bound sealing (unsealed or SPJ1). It completes before the store
// records the migration, so it runs at startup. Each row is updated only if
// unchanged since it was read, so a concurrent claim is never reverted.
func (j *Jobs) resealLegacyPayloads() error {
	stale := func(_ *Job, payload []byte) (bool, error) {
		return len(payload) > 0 && !secretbox.IsSealed(payload), nil
	}
	_, err := j.resealJobPayloads(context.Background(), stale, j.openPayload, nil)
	return err
}

// sealPayload seals a job payload bound to the job's ID, kind and owner, so
// a payload cannot be moved to another job (for example to replay a restore
// request against a different site).
func (j *Jobs) sealPayload(item *Job) ([]byte, error) {
	if j.payloadBox == nil || len(item.Payload) == 0 {
		return append([]byte(nil), item.Payload...), nil
	}
	return j.payloadBox.Seal(item.Payload, item.ID, item.Kind, item.User)
}

// openPayload opens a persisted payload for item. Payloads sealed without
// context binding (SPJ1) or stored unsealed while a key is configured are
// accepted only until the store has been migrated.
func (j *Jobs) openPayload(item *Job, payload []byte) ([]byte, error) {
	switch {
	case secretbox.IsSealed(payload):
		if j.payloadBox == nil {
			return nil, fmt.Errorf("%w: encrypted payload requires STEPANEL_ACCOUNT_KEY", errJobPayloadKeyUnavailable)
		}
		return j.payloadBox.Open(payload, item.ID, item.Kind, item.User)
	case bytes.HasPrefix(payload, encryptedJobPayloadPrefix):
		if len(j.payloadKey) == 0 {
			return nil, fmt.Errorf("%w: encrypted payload requires STEPANEL_ACCOUNT_KEY", errJobPayloadKeyUnavailable)
		}
		if !j.legacyPayloads.Load() {
			return nil, errors.New("job payload is not bound to its job; legacy ciphertexts are no longer accepted")
		}
		opened, err := secretbox.OpenLegacyWithKey(j.payloadKey, payload[len(encryptedJobPayloadPrefix):])
		if err != nil {
			return nil, err
		}
		j.legacyPayloadsSeen.Store(true)
		return opened, nil
	case j.payloadBox == nil || len(payload) == 0:
		return payload, nil
	case j.legacyPayloads.Load():
		// Written before payload encryption was enabled.
		j.legacyPayloadsSeen.Store(true)
		return payload, nil
	default:
		return nil, errors.New("unsealed job payload refused while payload encryption is enabled")
	}
}

func (j *Jobs) Close() error {
	if j.ownedDB == nil {
		return nil
	}
	err := j.ownedDB.Close()
	j.ownedDB = nil
	return err
}

func (j *Jobs) PayloadEncryptionEnabled() bool { return len(j.payloadKey) > 0 }

func newJobs(path string, limits ...int) *Jobs {
	limit := 2
	if len(limits) > 0 && limits[0] > 0 {
		limit = limits[0]
	}
	return &Jobs{
		items:         make(map[string]*Job),
		admissionGate: jobadmission.NewAdmission(limit),
		activeDomains: make(map[string]bool),
		activeTargets: make(map[string]bool),
		path:          path,
		leaseTTL:      jobLeaseDuration,
		workerLimit:   limit,
		subscribers:   make(map[chan JobEvent]struct{}),
	}
}

// Subscribe returns a bounded best-effort stream of job changes. A slow
// browser is refreshed from the durable snapshot by the client rather than
// blocking workers or other subscribers.
func (j *Jobs) Subscribe() (<-chan JobEvent, func()) {
	ch := make(chan JobEvent, 32)
	j.subscriberMu.Lock()
	j.subscribers[ch] = struct{}{}
	j.subscriberMu.Unlock()
	return ch, func() {
		j.subscriberMu.Lock()
		if _, ok := j.subscribers[ch]; ok {
			delete(j.subscribers, ch)
			close(ch)
		}
		j.subscriberMu.Unlock()
	}
}

func (j *Jobs) publish(item Job) {
	item.Payload = nil
	item.Output = nil
	item.Result = nil
	item.WPress = nil
	item.Certificate = nil
	item.Backup = nil
	item.Restore = nil
	item.Cloud = nil
	item.LeaseOwner = ""
	item.LeaseExpires = nil
	event := JobEvent{Job: item}
	j.subscriberMu.RLock()
	defer j.subscriberMu.RUnlock()
	for ch := range j.subscribers {
		select {
		case ch <- event:
		default:
		}
	}
}

func (j *Jobs) leaseDuration() time.Duration {
	if j.leaseTTL > 0 {
		return j.leaseTTL
	}
	return jobLeaseDuration
}

func newJobsWithDB(db *sql.DB, limits ...int) *Jobs {
	j := newJobs("", limits...)
	j.db = db
	return j
}

func (j *Jobs) load() error {
	if j.db != nil {
		// Queued and running jobs are loaded in full (admission bounds them).
		// Terminal and dead-letter history is bounded: older records are read
		// from the database on demand, so a dead-letter backlog cannot grow
		// startup time and memory without limit.
		rows, err := j.db.Query(`SELECT state, payload, lease_owner, lease_token, lease_expires_at, next_attempt_at, cancel_requested, revision FROM jobs WHERE state IN ('queued','running')
			OR id IN (SELECT id FROM jobs WHERE state IN ('completed','failed','cancelled') ORDER BY finished_at DESC, id DESC LIMIT ?)
			OR id IN (SELECT id FROM jobs WHERE state = 'dead-letter' ORDER BY finished_at DESC, id DESC LIMIT ?)
			ORDER BY started_at, id`, durableTerminalJobCacheLimit, durableDeadLetterJobCacheLimit)
		if err != nil {
			return fmt.Errorf("read durable job state: %w", err)
		}
		defer rows.Close()
		now := time.Now().UTC()
		reconciled := false
		type orphanedJobLease struct {
			id        string
			token     sql.NullString
			expiresAt sql.NullInt64
		}
		var orphaned []orphanedJobLease
		for rows.Next() {
			var state string
			var data []byte
			var leaseOwner, leaseToken sql.NullString
			var leaseExpires sql.NullInt64
			var nextAttempt sql.NullInt64
			var cancelRequested int
			var revision int64
			if err := rows.Scan(&state, &data, &leaseOwner, &leaseToken, &leaseExpires, &nextAttempt, &cancelRequested, &revision); err != nil {
				return fmt.Errorf("read durable job row: %w", err)
			}
			if len(data) > maxJobStateBytes {
				return errors.New("durable job payload exceeds 16 MiB")
			}
			item, decodeErr := decodeDurableJobRecord(data)
			if decodeErr != nil || item.ID == "" {
				return errors.New("durable job state contains an invalid job")
			}
			if state != "queued" && state != "running" && state != "completed" && state != "failed" && state != "cancelled" && state != "dead-letter" {
				return fmt.Errorf("durable job state contains invalid SQL state %q", state)
			}
			item.State = state
			item.Revision = revision
			openedPayload, err := j.openPayload(&item, item.Payload)
			if err != nil {
				return fmt.Errorf("open durable job payload: %w", err)
			}
			item.Payload = openedPayload
			if _, exists := j.items[item.ID]; exists {
				return fmt.Errorf("durable job state contains duplicate ID %q", item.ID)
			}
			if leaseOwner.Valid {
				item.LeaseOwner = leaseOwner.String
			}
			if leaseToken.Valid {
				item.LeaseToken = leaseToken.String
			}
			if leaseExpires.Valid {
				expires := time.Unix(0, leaseExpires.Int64).UTC()
				item.LeaseExpires = &expires
			}
			if nextAttempt.Valid {
				next := time.Unix(0, nextAttempt.Int64).UTC()
				item.NextAttempt = &next
			}
			item.Cancel = cancelRequested != 0 || item.Cancel
			if item.State == "running" && item.LeaseOwner == "" {
				orphaned = append(orphaned, orphanedJobLease{id: item.ID, token: leaseToken, expiresAt: leaseExpires})
				item.State = "failed"
				item.Error = "interrupted by an unclean shutdown; verify restore rollback and destination integrity"
				item.FinishedAt = &now
				item.LeaseToken = ""
				item.LeaseExpires = nil
				reconciled = true
			}
			copy := item
			j.items[item.ID] = &copy
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate durable job state: %w", err)
		}
		if reconciled {
			if err := rows.Close(); err != nil {
				return fmt.Errorf("close durable job rows before reconciliation: %w", err)
			}
			for _, orphan := range orphaned {
				item := j.items[orphan.id]
				data, _, _, _, err := j.encodeDurableItem(item)
				if err != nil {
					return fmt.Errorf("encode interrupted durable job %s: %w", orphan.id, err)
				}
				var expectedToken, expectedExpiry any
				if orphan.token.Valid {
					expectedToken = orphan.token.String
				}
				if orphan.expiresAt.Valid {
					expectedExpiry = orphan.expiresAt.Int64
				}
				result, err := j.db.Exec(`UPDATE jobs SET state='failed', finished_at=?, payload=?, lease_owner=NULL, lease_token=NULL, lease_expires_at=NULL, updated_at=unixepoch() WHERE id=? AND state='running' AND (lease_owner IS NULL OR lease_owner='') AND lease_token IS ? AND lease_expires_at IS ?`, now.UnixNano(), data, orphan.id, expectedToken, expectedExpiry)
				if err != nil {
					return fmt.Errorf("reconcile interrupted durable job %s: %w", orphan.id, err)
				}
				updated, err := result.RowsAffected()
				if err != nil {
					return fmt.Errorf("confirm interrupted durable job %s reconciliation: %w", orphan.id, err)
				}
				if updated != 1 {
					return fmt.Errorf("durable job %s changed during startup reconciliation; refusing stale state", orphan.id)
				}
			}
		}
		return nil
	}
	if j.path == "" {
		return nil
	}
	data, err := os.ReadFile(j.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read job state: %w", err)
	}
	if len(data) > maxJobStateBytes {
		return errors.New("job state exceeds 16 MiB")
	}
	legacyFormat := func() bool {
		trimmed := bytes.TrimSpace(data)
		return len(trimmed) > 0 && trimmed[0] == '['
	}()
	store, err := decodeJobStore(data)
	if err != nil {
		return fmt.Errorf("decode job state: %w", err)
	}
	if store.Version != 1 {
		return fmt.Errorf("unsupported job state version %d", store.Version)
	}
	now := time.Now().UTC()
	reconciled := false
	for _, item := range store.Jobs {
		if item == nil || item.ID == "" {
			return errors.New("job state contains an invalid job")
		}
		if _, exists := j.items[item.ID]; exists {
			return fmt.Errorf("job state contains duplicate ID %q", item.ID)
		}
		if item.State == "running" {
			item.State = "failed"
			item.Error = "interrupted by an unclean shutdown; verify restore rollback and destination integrity"
			item.FinishedAt = &now
			reconciled = true
		}
		j.items[item.ID] = item
	}
	if legacyFormat || reconciled {
		if err := j.persistLocked(); err != nil {
			return fmt.Errorf("persist migrated job state: %w", err)
		}
	}
	return nil
}

func (j *Jobs) persistLocked() error {
	if j.db != nil {
		tx, err := j.db.Begin()
		if err != nil {
			return fmt.Errorf("begin durable job transaction: %w", err)
		}
		rollback := func(err error) error {
			_ = tx.Rollback()
			return err
		}
		for _, item := range j.items {
			if item == nil || item.ID == "" {
				return rollback(errors.New("cannot persist invalid job"))
			}
			sealedPayload, err := j.sealPayload(item)
			if err != nil {
				return rollback(fmt.Errorf("seal durable job %s: %w", item.ID, err))
			}
			encodedPayload, err := json.Marshal(sealedPayload)
			if err != nil {
				return rollback(fmt.Errorf("encode durable job payload %s: %w", item.ID, err))
			}
			data, err := json.Marshal(&persistedJob{Job: *item, Payload: encodedPayload})
			if err != nil {
				return rollback(fmt.Errorf("encode durable job %s: %w", item.ID, err))
			}
			if len(data) > maxJobStateBytes {
				return rollback(errors.New("durable job payload exceeds 16 MiB"))
			}
			var finished any
			if item.FinishedAt != nil {
				finished = item.FinishedAt.UnixNano()
			}
			var leaseExpires any
			if item.LeaseExpires != nil {
				leaseExpires = item.LeaseExpires.UnixNano()
			}
			var nextAttempt any
			if item.NextAttempt != nil {
				nextAttempt = item.NextAttempt.UnixNano()
			}
			if _, err := tx.Exec(`INSERT INTO jobs (id, kind, operation_key, idempotency_expires_at, state, owner, started_at, finished_at, payload, lease_owner, lease_token, lease_expires_at, next_attempt_at, cancel_requested, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, unixepoch()) ON CONFLICT(id) DO UPDATE SET kind=excluded.kind, operation_key=excluded.operation_key, idempotency_expires_at=excluded.idempotency_expires_at, state=excluded.state, owner=excluded.owner, started_at=excluded.started_at, finished_at=excluded.finished_at, payload=excluded.payload, lease_owner=excluded.lease_owner, lease_token=excluded.lease_token, lease_expires_at=excluded.lease_expires_at, next_attempt_at=excluded.next_attempt_at, cancel_requested=excluded.cancel_requested, updated_at=excluded.updated_at`, item.ID, item.Kind, item.OperationKey, nullableTimeNano(item.IdempotencyExpiresAt), item.State, item.User, item.StartedAt.UnixNano(), finished, data, nullString(item.LeaseOwner), nullString(item.LeaseToken), leaseExpires, nextAttempt, boolInt(item.Cancel)); err != nil {
				return rollback(fmt.Errorf("write durable job %s: %w", item.ID, err))
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit durable job state: %w", err)
		}
		return nil
	}
	if j.path == "" {
		return nil
	}
	root := filepath.Dir(j.path)
	if err := os.MkdirAll(root, 0750); err != nil {
		return fmt.Errorf("create job state directory: %w", err)
	}
	ids := make([]string, 0, len(j.items))
	for id := range j.items {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	store := jobStore{Version: 1, Jobs: make([]*Job, 0, len(ids))}
	for _, id := range ids {
		store.Jobs = append(store.Jobs, j.items[id])
	}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return fmt.Errorf("encode job state: %w", err)
	}
	if len(data)+1 > maxJobStateBytes {
		return errors.New("job state exceeds 16 MiB; prune completed jobs before retrying")
	}
	tmp, err := os.CreateTemp(root, ".jobs-*.tmp")
	if err != nil {
		return fmt.Errorf("create job state: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	// Set restrictive permissions immediately to protect job state
	if err = tmp.Chmod(0600); err != nil {
		tmp.Close()
		return fmt.Errorf("secure job state file permissions: %w", err)
	}
	// Write job data with proper permissions guaranteed
	payload := append(data, '\n')
	if written, writeErr := tmp.Write(payload); writeErr != nil {
		tmp.Close()
		return fmt.Errorf("write job state: %w", writeErr)
	} else if written != len(payload) {
		tmp.Close()
		return fmt.Errorf("write job state: %w", io.ErrShortWrite)
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync job state: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close job state: %w", err)
	}
	if err := os.Rename(tmpName, j.path); err != nil {
		return fmt.Errorf("replace job state: %w", err)
	}
	dir, err := os.Open(root)
	if err != nil {
		return fmt.Errorf("open job state directory for sync: %w", err)
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return fmt.Errorf("sync job state directory: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close job state directory: %w", closeErr)
	}
	return nil
}

func (j *Jobs) add(item *Job) error {
	return j.addWith(item, j.persistDurableItem)
}

// addWith records item, persisting it to the durable store with persist.
func (j *Jobs) addWith(item *Job, persist func(*Job) error) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, exists := j.items[item.ID]; exists {
		return fmt.Errorf("job ID %q already exists", item.ID)
	}
	if j.db != nil && item.State == "running" {
		owner, err := randomSecret()
		if err != nil {
			return fmt.Errorf("create job lease owner: %w", err)
		}
		item.LeaseOwner = "local-" + owner
		item.LeaseToken, err = randomSecret()
		if err != nil {
			return fmt.Errorf("create job lease token: %w", err)
		}
		expires := time.Now().UTC().Add(j.leaseDuration())
		item.LeaseExpires = &expires
	}
	j.items[item.ID] = item
	var err error
	if j.db != nil {
		err = persist(item)
	} else {
		err = j.persistLocked()
	}
	if err != nil {
		delete(j.items, item.ID)
		// A full queue is an admission refusal, not a storage failure.
		if !errors.Is(err, ErrJobQueueFull) {
			j.observePersistFailureLocked("persist_job_admission", err)
		}
		return err
	}
	j.persistErr = nil
	j.publish(*item)
	return nil
}

func (j *Jobs) complete(item *Job) {
	j.mu.Lock()
	defer j.mu.Unlock()
	previousLeaseOwner := item.LeaseOwner
	previousLeaseToken := item.LeaseToken
	previousLeaseExpires := item.LeaseExpires
	item.LeaseOwner = ""
	item.LeaseToken = ""
	item.LeaseExpires = nil
	var err error
	if j.db != nil {
		err = j.persistDurableItemCAS(item, previousLeaseToken)
	} else {
		err = j.persistLocked()
	}
	if err != nil {
		j.observePersistFailureLocked("persist_job_completion", err)
		// Do not expose a completed result that was not durably recorded. The
		// durable row/file is still active (or its final state is uncertain),
		// so keep the in-memory view active as well; restart/requeue remains
		// honest and the readiness check exposes the persistence failure.
		item.State = "running"
		item.FinishedAt = nil
		item.LeaseOwner = previousLeaseOwner
		item.LeaseToken = previousLeaseToken
		item.LeaseExpires = previousLeaseExpires
		item.Output = nil
		item.Result = nil
		item.Backup = nil
		item.Restore = nil
		item.WPress = nil
		persistenceError := fmt.Sprintf("completion state could not be persisted: %v", err)
		if item.Error != "" {
			item.Error += "; " + persistenceError
		} else {
			item.Error = persistenceError
		}
		log.Printf("persist completed job %s: %v", item.ID, err)
		j.publish(*item)
	} else {
		j.persistErr = nil
		j.publish(*item)
	}
}

func (j *Jobs) PersistenceError() error {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.persistErr
}

func (j *Jobs) SubmitWPress(id, user string, work func() (WPressResult, error)) error {
	j.admission.RLock()
	defer j.admission.RUnlock()
	if !j.reserve(user) {
		return ErrJobBusy
	}
	j.wg.Add(1)
	item := &Job{ID: id, Revision: 1, Kind: "wordpress.restore", State: "running", User: user, StartedAt: time.Now().UTC()}
	if err := j.add(item); err != nil {
		j.wg.Done()
		j.release(user)
		return fmt.Errorf("persist queued job: %w", err)
	}
	go func() {
		defer j.wg.Done()
		defer j.release(user)
		stopLease := j.maintainLease(item)
		defer stopLease()
		result, err := work()
		now := time.Now().UTC()
		j.mu.Lock()
		item.FinishedAt = &now
		if err != nil {
			item.State = "failed"
			item.Error = err.Error()
		} else {
			item.State = "completed"
			item.WPress = &result
		}
		j.mu.Unlock()
		j.complete(item)
	}()
	return nil
}

func (j *Jobs) loadDurableJob(id string) (Job, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), durableJobReadTimeout)
	defer cancel()
	if j.db == nil {
		return Job{}, false, nil
	}
	var state string
	var data []byte
	var leaseOwner, leaseToken sql.NullString
	var leaseExpires, nextAttempt sql.NullInt64
	var cancelRequested int
	var revision int64
	err := j.db.QueryRowContext(ctx, `SELECT `+durableJobColumns+` FROM jobs WHERE id = ?`, id).Scan(&state, &data, &leaseOwner, &leaseToken, &leaseExpires, &nextAttempt, &cancelRequested, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	item, err := j.decodeDurableJob(state, data, leaseOwner, leaseToken, leaseExpires, nextAttempt, cancelRequested, revision)
	if err != nil {
		return Job{}, false, err
	}
	return item, true, nil
}

// durableJobColumns are the columns decodeDurableJob consumes, in order.
const durableJobColumns = `state, payload, lease_owner, lease_token, lease_expires_at, next_attempt_at, cancel_requested, revision`

const (
	maxActivePayloads = 10_000
	// A single Linode domain may contain up to 12,000 records. The pending DNS
	// view must not fail at an arbitrary lower per-owner cap; the global active
	// job budget remains the bound for this query.
	maxOwnerActivePayloads = maxActivePayloads
)

func (j *Jobs) decodeDurableJob(state string, data []byte, leaseOwner, leaseToken sql.NullString, leaseExpires, nextAttempt sql.NullInt64, cancelRequested int, revision int64) (Job, error) {
	var persisted persistedJob
	if err := json.Unmarshal(data, &persisted); err != nil {
		return Job{}, err
	}
	item := persisted.Job
	item.State = state
	item.Revision = revision
	item.Payload = decodePersistedJobPayload(persisted.Payload)
	opened, err := j.openPayload(&item, item.Payload)
	if err != nil {
		return Job{}, err
	}
	item.Payload = opened
	if leaseOwner.Valid {
		item.LeaseOwner = leaseOwner.String
	}
	if leaseToken.Valid {
		item.LeaseToken = leaseToken.String
	}
	if leaseExpires.Valid {
		expires := time.Unix(0, leaseExpires.Int64).UTC()
		item.LeaseExpires = &expires
	}
	if nextAttempt.Valid {
		next := time.Unix(0, nextAttempt.Int64).UTC()
		item.NextAttempt = &next
	}
	item.Cancel = cancelRequested != 0 || item.Cancel
	return item, nil
}

// ActivePayloads returns payloads of queued or running jobs of kind. The
// durable path decrypts them in one SQL pass; the in-memory path is retained
// for tests and development stores. It fails rather than exceeding the limit.
func (j *Jobs) ActivePayloads(kind string) ([]json.RawMessage, error) {
	if j == nil {
		return nil, errors.New("job store is unavailable")
	}
	if j.db == nil {
		j.mu.RLock()
		defer j.mu.RUnlock()
		payloads := make([]json.RawMessage, 0)
		for _, item := range j.items {
			if item == nil || item.Kind != kind || item.State != "queued" && item.State != "running" {
				continue
			}
			payloads = append(payloads, append(json.RawMessage(nil), item.Payload...))
			if len(payloads) > maxActivePayloads {
				return nil, fmt.Errorf("active job payload query exceeds its %d-job safety limit", maxActivePayloads)
			}
		}
		return payloads, nil
	}
	return j.activePayloads(`kind = ?`, []any{kind}, maxActivePayloads)
}

// ActivePayloadsForOwner reads only active jobs owned by one resource. Cloud
// DNS uses the provider-qualified domain owner, so a domain's pending view does
// not need to decrypt and decode unrelated cloud operations.
func (j *Jobs) ActivePayloadsForOwner(kind, owner string) ([]json.RawMessage, error) {
	if j.db == nil {
		return nil, nil
	}
	if strings.TrimSpace(kind) == "" || strings.TrimSpace(owner) == "" {
		return nil, errors.New("active job query requires a kind and owner")
	}
	return j.activePayloads(`kind = ? AND owner = ?`, []any{kind, owner}, maxOwnerActivePayloads)
}

func (j *Jobs) activePayloads(predicate string, args []any, limit int) ([]json.RawMessage, error) {
	queryArgs := append(append([]any(nil), args...), limit+1)
	rows, err := j.db.Query(`SELECT id, `+durableJobColumns+` FROM jobs WHERE `+predicate+` AND state IN ('queued', 'running') ORDER BY started_at ASC, id ASC LIMIT ?`, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("list active jobs: %w", err)
	}
	defer rows.Close()
	payloads := make([]json.RawMessage, 0)
	for rows.Next() {
		var id, state string
		var data []byte
		var leaseOwner, leaseToken sql.NullString
		var leaseExpires, nextAttempt sql.NullInt64
		var cancelRequested int

		var revision int64
		if err := rows.Scan(&id, &state, &data, &leaseOwner, &leaseToken, &leaseExpires, &nextAttempt, &cancelRequested, &revision); err != nil {
			return nil, fmt.Errorf("list active jobs: %w", err)
		}
		if len(payloads) == limit {
			return nil, fmt.Errorf("active job payload query exceeds its %d-job safety limit", limit)
		}
		item, err := j.decodeDurableJob(state, data, leaseOwner, leaseToken, leaseExpires, nextAttempt, cancelRequested, revision)
		if err != nil {
			return nil, fmt.Errorf("load active job %s: %w", id, err)
		}
		payloads = append(payloads, item.Payload)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list active jobs: %w", err)
	}
	return payloads, nil
}

// GetWithError reads durable state authoritatively. A database read failure is
// distinct from a missing job; callers serving an API status must report the
// control plane as degraded instead of returning a stale in-memory snapshot.
func (j *Jobs) GetWithError(id string) (Job, bool, error) {
	if j.db != nil {
		item, ok, err := j.loadDurableJob(id)
		if err != nil {
			return Job{}, false, err
		}
		if ok {
			materializeJobOutput(&item)
			j.cacheDurableRead(item)
			return item, true, nil
		}
		// A successful durable miss is authoritative too. Another process may
		// have pruned or archived the row since this process populated its
		// cache; returning that cached copy would resurrect deleted job state.
		j.mu.Lock()
		delete(j.items, id)
		j.mu.Unlock()
		return Job{}, false, nil
	}
	j.mu.RLock()
	defer j.mu.RUnlock()
	item, ok := j.items[id]
	if !ok {
		return Job{}, false, nil
	}
	copy := *item
	materializeJobOutput(&copy)
	return copy, true, nil
}

// cacheDurableRead admits a job discovered by this process, but never replaces
// an existing cache entry with a database snapshot taken before a concurrent
// local claim or transition. Durable reads remain authoritative to their
// caller; worker mutation state is owned by the local claim path.
func (j *Jobs) cacheDurableRead(item Job) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, exists := j.items[item.ID]; exists {
		return
	}
	stored := item
	j.items[item.ID] = &stored
}

func (j *Jobs) Get(id string) (Job, bool) {
	item, ok, err := j.GetWithError(id)
	if err != nil {
		return Job{}, false
	}
	return item, ok
}

func materializeJobOutput(item *Job) {
	if item == nil || len(item.Output) == 0 {
		return
	}
	switch item.Kind {
	case "cpmove.restore":
		if item.Result == nil {
			var result ImportResult
			if json.Unmarshal(item.Output, &result) == nil {
				item.Result = &result
			}
		}
	case "site.backup":
		if item.Backup == nil {
			var result BackupResult
			if json.Unmarshal(item.Output, &result) == nil {
				item.Backup = &result
			}
		}
	case "certificate.issue":
		if item.Certificate == nil {
			var result CertificateResult
			if json.Unmarshal(item.Output, &result) == nil {
				item.Certificate = &result
			}
		}
	case "wordpress.restore":
		if item.WPress == nil {
			var result WPressResult
			if json.Unmarshal(item.Output, &result) == nil {
				item.WPress = &result
			}
		}
	case "backup.restore":
		if item.Restore == nil {
			var result BackupRestoreResult
			if json.Unmarshal(item.Output, &result) == nil {
				item.Restore = &result
			}
		}
	case "cloud.action":
		if item.Cloud == nil {
			var result CloudActionResult
			if json.Unmarshal(item.Output, &result) == nil {
				item.Cloud = &result
			}
		}
	}
}

// stripJobOutput keeps activity-list responses focused on lifecycle state.
// Detail callers use Get/GetWithError when they need the completed result.
func stripJobOutput(item *Job) {
	if item == nil {
		return
	}
	item.Result = nil
	item.WPress = nil
	item.Certificate = nil
	item.Backup = nil
	item.Restore = nil
	item.Cloud = nil
	item.Output = nil
}

// List returns the limit most recent jobs plus a bounded active-job window,
// newest first. Active jobs are included so clients can report active work
// authoritatively even when it started before the recent window.
// listDurable returns independently bounded recent and active windows in a
// single query; it replaces an ID query followed by one lookup per job.
func (j *Jobs) listDurable(limit int, includeOutput bool) ([]Job, error) {
	ctx, cancel := context.WithTimeout(context.Background(), durableJobReadTimeout)
	defer cancel()
	rows, err := j.db.QueryContext(ctx, `SELECT id, `+durableJobColumns+` FROM jobs WHERE id IN (
			SELECT id FROM (SELECT id FROM jobs ORDER BY started_at DESC, id DESC LIMIT ?)
			UNION
			SELECT id FROM (SELECT id FROM jobs WHERE state IN ('queued', 'running') ORDER BY started_at ASC, id ASC LIMIT ?)
		) ORDER BY started_at DESC, id DESC`, limit, maxListedActiveJobs)
	if err != nil {
		return nil, fmt.Errorf("list durable jobs: %w", err)
	}
	defer rows.Close()
	items := make([]Job, 0, limit)
	for rows.Next() {
		var id, state string
		var data []byte
		var leaseOwner, leaseToken sql.NullString
		var leaseExpires, nextAttempt sql.NullInt64
		var cancelRequested int

		var revision int64
		if err := rows.Scan(&id, &state, &data, &leaseOwner, &leaseToken, &leaseExpires, &nextAttempt, &cancelRequested, &revision); err != nil {
			return nil, fmt.Errorf("list durable jobs: %w", err)
		}
		item, err := j.decodeDurableJob(state, data, leaseOwner, leaseToken, leaseExpires, nextAttempt, cancelRequested, revision)
		if err != nil {
			// As before, a single undecodable row is omitted rather than
			// hiding every other job from the Job Center.
			continue
		}
		if includeOutput {
			materializeJobOutput(&item)
		} else {
			stripJobOutput(&item)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list durable jobs: %w", err)
	}
	return items, nil
}

func (j *Jobs) List(limit int) []Job {
	items, err := j.ListWithError(limit)
	if err != nil {
		return nil
	}
	return items
}

// ListWithError returns durable job state when SQLite is configured. It does
// not substitute the process-local cache after a database error: cached jobs
// may be stale because another process owns job execution.
func (j *Jobs) ListWithError(limit int) ([]Job, error) {
	if limit < 1 {
		limit = 50
	}
	if j.db != nil {
		return j.listDurable(limit, true)
	}
	j.mu.RLock()
	items := make([]Job, 0, len(j.items))
	for _, item := range j.items {
		if item != nil {
			copy := *item
			materializeJobOutput(&copy)
			items = append(items, copy)
		}
	}
	j.mu.RUnlock()
	sort.Slice(items, func(i, k int) bool { return items[i].StartedAt.After(items[k].StartedAt) })
	if len(items) > limit {
		kept := items[:limit:limit]
		for _, item := range items[limit:] {
			if item.State == "queued" || item.State == "running" {
				kept = append(kept, item)
			}
		}
		items = kept
	}
	return items, nil
}

// ListSummaries returns activity rows without materializing completed result
// payloads. Use Get or GetWithError for a full job detail record.
func (j *Jobs) ListSummaries(limit int) []Job {
	items, err := j.ListSummariesWithError(limit)
	if err != nil {
		return nil
	}
	return items
}

// ListSummariesWithError is the authoritative activity-list API for HTTP
// callers. It never substitutes a stale in-memory cache for a failed durable
// read.
func (j *Jobs) ListSummariesWithError(limit int) ([]Job, error) {
	if limit < 1 {
		limit = 50
	}
	if j.db != nil {
		return j.listDurable(limit, false)
	}
	items, err := j.ListWithError(limit)
	if err != nil {
		return nil, err
	}
	for i := range items {
		stripJobOutput(&items[i])
	}
	return items, nil
}

// ListForOwners returns the durable job history for the supplied site owners.
// The owner predicate is applied inside SQLite before the limit, so one
// tenant's busy neighbors cannot hide its older completed jobs. It never
// falls back to the in-memory cache because callers use this for an
// authorization-sensitive operational view.
func (j *Jobs) ListForOwners(limit int, owners []string) ([]Job, error) {
	return j.listForOwners(limit, owners, true)
}

// ListForOwnersSummaries is the compact tenant-scoped activity view.
func (j *Jobs) ListForOwnersSummaries(limit int, owners []string) ([]Job, error) {
	return j.listForOwners(limit, owners, false)
}

// LatestForOwnersSummaries returns the newest durable job for each requested
// owner, filtered by kind in SQLite. Unlike a globally limited owner listing,
// busy owners cannot crowd out evidence for quieter owners.
func (j *Jobs) LatestForOwnersSummaries(kind string, owners []string) ([]Job, error) {
	ctx, cancel := context.WithTimeout(context.Background(), durableJobReadTimeout)
	defer cancel()
	if j == nil || j.db == nil {
		return nil, errors.New("durable job store is unavailable")
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return nil, errors.New("job kind is required")
	}
	clean := make([]string, 0, len(owners))
	seen := make(map[string]struct{}, len(owners))
	for _, owner := range owners {
		owner = strings.TrimSpace(owner)
		if owner == "" {
			continue
		}
		if _, ok := seen[owner]; ok {
			continue
		}
		seen[owner] = struct{}{}
		clean = append(clean, owner)
	}
	if len(clean) == 0 {
		return []Job{}, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(clean)), ",")
	query := `SELECT id, ` + durableJobColumns + ` FROM (
		SELECT id, state, payload, lease_owner, lease_token, lease_expires_at, next_attempt_at, cancel_requested, revision,
			ROW_NUMBER() OVER (PARTITION BY owner ORDER BY started_at DESC, id DESC) AS owner_rank
		FROM jobs WHERE kind = ? AND owner IN (` + placeholders + `)
	) WHERE owner_rank = 1 ORDER BY id`
	args := make([]any, 0, len(clean)+1)
	args = append(args, kind)
	for _, owner := range clean {
		args = append(args, owner)
	}
	rows, err := j.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list latest jobs for owners: %w", err)
	}
	defer rows.Close()
	items := make([]Job, 0, len(clean))
	for rows.Next() {
		var id, state string
		var data []byte
		var leaseOwner, leaseToken sql.NullString
		var leaseExpires, nextAttempt sql.NullInt64
		var cancelRequested int

		var revision int64
		if err := rows.Scan(&id, &state, &data, &leaseOwner, &leaseToken, &leaseExpires, &nextAttempt, &cancelRequested, &revision); err != nil {
			return nil, fmt.Errorf("scan latest jobs for owners: %w", err)
		}
		item, err := j.decodeDurableJob(state, data, leaseOwner, leaseToken, leaseExpires, nextAttempt, cancelRequested, revision)
		if err != nil {
			return nil, fmt.Errorf("decode latest job %s: %w", id, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate latest jobs for owners: %w", err)
	}
	for i := range items {
		stripJobOutput(&items[i])
	}
	return items, nil
}

func (j *Jobs) listForOwners(limit int, owners []string, includeOutput bool) ([]Job, error) {
	ctx, cancel := context.WithTimeout(context.Background(), durableJobReadTimeout)
	defer cancel()
	if j == nil || j.db == nil {
		return nil, errors.New("durable job store is unavailable")
	}
	if limit < 1 {
		limit = 50
	}
	clean := make([]string, 0, len(owners))
	seen := make(map[string]struct{}, len(owners))
	for _, owner := range owners {
		owner = strings.TrimSpace(owner)
		if owner == "" {
			continue
		}
		if _, ok := seen[owner]; ok {
			continue
		}
		seen[owner] = struct{}{}
		clean = append(clean, owner)
	}
	if len(clean) == 0 {
		return []Job{}, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(clean)), ",")
	query := `SELECT id, ` + durableJobColumns + ` FROM jobs WHERE id IN (
		SELECT id FROM (SELECT id FROM jobs WHERE owner IN (` + placeholders + `)
			ORDER BY started_at DESC, id DESC LIMIT ?)
		UNION
		SELECT id FROM (SELECT id FROM jobs WHERE owner IN (` + placeholders + `)
			AND state IN ('queued', 'running') ORDER BY started_at ASC, id ASC LIMIT ?)
	) ORDER BY started_at DESC, id DESC`
	args := make([]any, 0, len(clean)*2+2)
	for _, owner := range clean {
		args = append(args, owner)
	}
	args = append(args, limit)
	for _, owner := range clean {
		args = append(args, owner)
	}
	args = append(args, maxListedActiveJobs)
	rows, err := j.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list jobs for owners: %w", err)
	}
	defer rows.Close()
	items := make([]Job, 0, limit)
	for rows.Next() {
		var id, state string
		var data []byte
		var leaseOwner, leaseToken sql.NullString
		var leaseExpires, nextAttempt sql.NullInt64
		var cancelRequested int

		var revision int64
		if err := rows.Scan(&id, &state, &data, &leaseOwner, &leaseToken, &leaseExpires, &nextAttempt, &cancelRequested, &revision); err != nil {
			return nil, fmt.Errorf("scan jobs for owners: %w", err)
		}
		item, err := j.decodeDurableJob(state, data, leaseOwner, leaseToken, leaseExpires, nextAttempt, cancelRequested, revision)
		if err != nil {
			continue
		}
		if includeOutput {
			materializeJobOutput(&item)
		} else {
			stripJobOutput(&item)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate jobs for owners: %w", err)
	}
	return items, nil
}

// ListActiveForSite queries durable active jobs associated with one site. It
// checks both the owner and operation key because older workflows used the
// operation key as their site serialization field. It intentionally returns
// an error instead of falling back to the in-memory cache: callers using this
// method make destructive readiness decisions and must not rely on stale state
// when SQLite is unavailable.
func (j *Jobs) ListActiveForSite(site string) ([]Job, error) {
	ctx, cancel := context.WithTimeout(context.Background(), durableJobReadTimeout)
	defer cancel()
	if j == nil || j.db == nil {
		return nil, errors.New("durable job store is unavailable")
	}
	site = strings.TrimSpace(site)
	if site == "" {
		return nil, errors.New("site is required")
	}
	rows, err := j.db.QueryContext(ctx, `SELECT id, `+durableJobColumns+` FROM jobs WHERE (owner = ? OR operation_key = ?) AND state IN ('queued', 'running') ORDER BY started_at ASC, id ASC`, site, site)
	if err != nil {
		return nil, fmt.Errorf("list active jobs for site %s: %w", site, err)
	}
	defer rows.Close()
	items := make([]Job, 0)
	for rows.Next() {
		var id, state string
		var data []byte
		var leaseOwner, leaseToken sql.NullString
		var leaseExpires, nextAttempt sql.NullInt64
		var cancelRequested int

		var revision int64
		if err := rows.Scan(&id, &state, &data, &leaseOwner, &leaseToken, &leaseExpires, &nextAttempt, &cancelRequested, &revision); err != nil {
			return nil, fmt.Errorf("list active jobs for site %s: %w", site, err)
		}
		item, err := j.decodeDurableJob(state, data, leaseOwner, leaseToken, leaseExpires, nextAttempt, cancelRequested, revision)
		if err != nil {
			return nil, fmt.Errorf("decode active job %s: %w", id, err)
		}
		materializeJobOutput(&item)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list active jobs for site %s: %w", site, err)
	}
	return items, nil
}

func (j *Jobs) Submit(id, user string, work func() (ImportResult, error)) error {
	_, _, err := j.submitImport(id, user, "", work)
	return err
}

// SubmitIdempotent queues a cpmove restore with a caller-supplied operation
// key. Reusing the same key for the same account returns the original job ID
// and does not execute the restore a second time. The key is persisted with
// the job so this remains true after a control-plane restart.
func (j *Jobs) SubmitIdempotent(id, user, operationKey string, work func() (ImportResult, error)) (jobID string, existing bool, err error) {
	return j.submitImport(id, user, operationKey, work)
}

func (j *Jobs) submitImport(id, user, operationKey string, work func() (ImportResult, error)) (jobID string, existing bool, err error) {
	j.admission.RLock()
	defer j.admission.RUnlock()
	existingID, reserved := j.reserveOperation(user, "cpmove.restore", operationKey)
	if existingID != "" {
		return existingID, true, nil
	}
	if !reserved {
		return "", false, ErrJobBusy
	}
	j.wg.Add(1)
	item := &Job{ID: id, Kind: "cpmove.restore", OperationKey: operationKey, State: "running", User: user, StartedAt: time.Now().UTC()}
	if err := j.add(item); err != nil {
		j.wg.Done()
		j.release(user)
		return "", false, fmt.Errorf("persist queued job: %w", err)
	}
	go func() {
		defer j.wg.Done()
		defer j.release(user)
		stopLease := j.maintainLease(item)
		defer stopLease()
		result, err := work()
		now := time.Now().UTC()
		j.mu.Lock()
		item.FinishedAt = &now
		if err != nil {
			item.State = "failed"
			item.Error = err.Error()
		} else {
			item.State = "completed"
			item.Result = &result
		}
		j.mu.Unlock()
		j.complete(item)
	}()
	return id, false, nil
}

func (j *Jobs) SubmitBackup(id, site string, work func() (BackupResult, error)) error {
	j.admission.RLock()
	defer j.admission.RUnlock()
	if !j.reserve(site) {
		return ErrJobBusy
	}
	j.wg.Add(1)
	item := &Job{ID: id, Kind: "site.backup", State: "running", User: site, StartedAt: time.Now().UTC()}
	if err := j.add(item); err != nil {
		j.wg.Done()
		j.release(site)
		return fmt.Errorf("persist queued job: %w", err)
	}
	go func() {
		defer j.wg.Done()
		defer j.release(site)
		stopLease := j.maintainLease(item)
		defer stopLease()
		result, err := work()
		now := time.Now().UTC()
		j.mu.Lock()
		item.FinishedAt = &now
		if err != nil {
			item.State = "failed"
			item.Error = err.Error()
		} else {
			item.State = "completed"
			item.Backup = &result
		}
		j.mu.Unlock()
		j.complete(item)
	}()
	return nil
}

// SubmitBackupRestore queues a destructive, journaled site restore while
// using the same per-site admission guard as backup creation.
func (j *Jobs) SubmitBackupRestore(id, site string, work func() (BackupRestoreResult, error)) error {
	j.admission.RLock()
	defer j.admission.RUnlock()
	if !j.reserve(site) {
		return ErrJobBusy
	}
	j.wg.Add(1)
	item := &Job{ID: id, Kind: "site.backup-restore", State: "running", User: site, StartedAt: time.Now().UTC()}
	if err := j.add(item); err != nil {
		j.wg.Done()
		j.release(site)
		return fmt.Errorf("persist queued job: %w", err)
	}
	go func() {
		defer j.wg.Done()
		defer j.release(site)
		stopLease := j.maintainLease(item)
		defer stopLease()
		result, err := work()
		now := time.Now().UTC()
		j.mu.Lock()
		item.FinishedAt = &now
		if err != nil {
			item.State = "failed"
			item.Error = err.Error()
		} else {
			item.State = "completed"
			item.Restore = &result
		}
		j.mu.Unlock()
		j.complete(item)
	}()
	return nil
}

func (j *Jobs) reserve(target string) bool {
	_, reserved := j.reserveOperation(target, "", "")
	return reserved
}

// reserveOperation combines admission and idempotency lookup while holding
// the job lock after acquiring a slot. This closes the race where two retrying
// requests could both observe no matching operation before either persisted.
func (j *Jobs) reserveOperation(target, kind, operationKey string) (existingID string, reserved bool) {
	if !j.admissionGate.Acquire() {
		return "", false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if operationKey != "" {
		for _, item := range j.items {
			if item != nil && item.Kind == kind && item.User == target && item.OperationKey == operationKey {
				j.admissionGate.Release()
				return item.ID, false
			}
		}
	}
	if j.activeTargets[target] {
		j.admissionGate.Release()
		return "", false
	}
	j.activeTargets[target] = true
	return "", true
}

func (j *Jobs) release(target string) {
	j.mu.Lock()
	delete(j.activeTargets, target)
	j.mu.Unlock()
	j.admissionGate.Release()
}

func (j *Jobs) SubmitCertificate(id, domain string, work func() (CertificateResult, error)) error {
	j.admission.RLock()
	defer j.admission.RUnlock()
	if !j.admissionGate.Acquire() {
		return ErrJobBusy
	}
	j.mu.Lock()
	if j.activeDomains[domain] {
		j.mu.Unlock()
		j.admissionGate.Release()
		return ErrJobBusy
	}
	j.activeDomains[domain] = true
	j.mu.Unlock()
	j.wg.Add(1)
	item := &Job{ID: id, Kind: "certificate.issue", State: "running", User: domain, StartedAt: time.Now().UTC()}
	if err := j.add(item); err != nil {
		j.wg.Done()
		j.mu.Lock()
		delete(j.activeDomains, domain)
		j.mu.Unlock()
		j.admissionGate.Release()
		return fmt.Errorf("persist queued job: %w", err)
	}
	go func() {
		defer j.wg.Done()
		defer func() { j.mu.Lock(); delete(j.activeDomains, domain); j.mu.Unlock(); j.admissionGate.Release() }()
		stopLease := j.maintainLease(item)
		defer stopLease()
		result, err := work()
		now := time.Now().UTC()
		j.mu.Lock()
		item.FinishedAt = &now
		if err != nil {
			item.State = "failed"
			item.Error = err.Error()
		} else {
			item.State = "completed"
			item.Certificate = &result
		}
		j.mu.Unlock()
		j.complete(item)
	}()
	return nil
}

func (j *Jobs) Wait(ctx context.Context) error {
	j.admission.Lock()
	defer j.admission.Unlock()
	done := make(chan struct{})
	go func() {
		j.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Cleanup forgets finished jobs older than maxAge. The durable store is
// authoritative: a job leaves memory only after its removal has been
// committed. If the removal fails, the jobs stay in memory (and remain
// durable), the readiness check exposes the persistence error, and the next
// Cleanup retries them instead of leaving rows that would resurface on restart.
func (j *Jobs) Cleanup(maxAge time.Duration) {
	cutoff := time.Now().Add(-maxAge)
	if j.db != nil {
		removed, err := j.cleanupDurableJobs(cutoff, 500)
		j.mu.Lock()
		defer j.mu.Unlock()
		if err != nil {
			j.observePersistFailureLocked("persist_job_cleanup", err)
			log.Printf("persist job cleanup: %v", err)
			return
		}
		for _, id := range removed {
			delete(j.items, id) // invalidate cache entries changed by another process
		}
		j.pruneFinishedCacheLocked(cutoff)
		j.persistErr = nil
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	removed := make(map[string]*Job)
	for id, item := range j.items {
		if item.FinishedAt != nil && item.FinishedAt.Before(cutoff) && item.State != "dead-letter" {
			removed[id] = item
		}
	}
	if len(removed) == 0 {
		return
	}
	for id := range removed {
		delete(j.items, id)
	}
	if err := j.persistCleanupLocked(removed); err != nil {
		for id, item := range removed {
			j.items[id] = item
		}
		j.observePersistFailureLocked("persist_job_cleanup", err)
		log.Printf("persist job cleanup: %v", err)
		return
	}
	j.persistErr = nil
}

// finishedCacheRetention matches the panel's Cleanup age. A worker process
// never runs Cleanup, so without pruning it would keep every job it finished,
// output included, for its whole lifetime.
const finishedCacheRetention = 24 * time.Hour

// pruneFinishedCacheLocked drops finished durable jobs older than cutoff from
// the in-memory cache. SQLite stays authoritative for them (reads of a job go
// to the database); only queued and running jobs need the local entry,
// recent finished ones keep in-process operation keys idempotent, and
// dead-letter jobs stay until an operator reviews them. Callers must hold
// j.mu.
func (j *Jobs) pruneFinishedCacheLocked(cutoff time.Time) {
	if j.db == nil {
		return
	}
	for id, item := range j.items {
		if item != nil && item.FinishedAt != nil && item.FinishedAt.Before(cutoff) && (item.State == "completed" || item.State == "failed" || item.State == "cancelled") {
			delete(j.items, id)
		}
	}
}

// cleanupDurableJobs selects and deletes a bounded batch from authoritative
// SQLite state. The conditional delete rechecks terminal state and age so a
// row changed by another process is never removed from a stale cache snapshot.
func (j *Jobs) cleanupDurableJobs(cutoff time.Time, batch int) ([]string, error) {
	if batch <= 0 || batch > 500 {
		return nil, errors.New("durable job cleanup batch must be between 1 and 500")
	}
	tx, err := beginImmediate(context.Background(), j.db)
	if err != nil {
		return nil, fmt.Errorf("begin durable job cleanup: %w", err)
	}
	rows, err := tx.Query(`SELECT id FROM jobs WHERE finished_at IS NOT NULL AND finished_at < ? AND state IN ('completed','failed','cancelled') ORDER BY finished_at, id LIMIT ?`, cutoff.UnixNano(), batch)
	if err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("select expired durable jobs: %w", err)
	}
	ids := make([]string, 0, batch)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			_ = tx.Rollback()
			return nil, fmt.Errorf("select expired durable jobs: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = tx.Rollback()
		return nil, fmt.Errorf("select expired durable jobs: %w", err)
	}
	if err := rows.Close(); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("close expired durable job query: %w", err)
	}
	removed := make([]string, 0, len(ids))
	for _, id := range ids {
		result, err := tx.Exec(`DELETE FROM jobs WHERE id = ? AND finished_at IS NOT NULL AND finished_at < ? AND state IN ('completed','failed','cancelled')`, id, cutoff.UnixNano())
		if err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("delete completed durable job %s: %w", id, err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("confirm deletion of durable job %s: %w", id, err)
		}
		if count > 0 {
			removed = append(removed, id)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit durable job cleanup: %w", err)
	}
	return removed, nil
}

// ExpiredDeadLetter identifies a dead-letter job deleted by retention.
type ExpiredDeadLetter struct {
	ID, Kind, Owner string
	FinishedAt      time.Time
}

// ExpireDeadLetters deletes dead-letter jobs that finished before
// now-maxAge, in one bounded batch, and returns them so the caller can audit
// each deletion. Dead letters wait for operator review; without a bound they
// would accumulate forever and every restart would load them all. The
// conditional delete rechecks state and age, so a job an operator requeued
// meanwhile is never removed.
func (j *Jobs) ExpireDeadLetters(maxAge time.Duration, batch int) ([]ExpiredDeadLetter, error) {
	if j.db == nil || maxAge <= 0 {
		return nil, nil
	}
	if batch <= 0 || batch > 500 {
		return nil, errors.New("dead-letter expiry batch must be between 1 and 500")
	}
	cutoff := time.Now().Add(-maxAge).UnixNano()
	tx, err := beginImmediate(context.Background(), j.db)
	if err != nil {
		return nil, fmt.Errorf("begin dead-letter expiry: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, kind, owner, finished_at FROM jobs WHERE state = 'dead-letter' AND finished_at IS NOT NULL AND finished_at < ? ORDER BY finished_at, id LIMIT ?`, cutoff, batch)
	if err != nil {
		return nil, fmt.Errorf("select expired dead letters: %w", err)
	}
	var candidates []ExpiredDeadLetter
	for rows.Next() {
		var item ExpiredDeadLetter
		var finished int64
		if err := rows.Scan(&item.ID, &item.Kind, &item.Owner, &finished); err != nil {
			rows.Close()
			return nil, fmt.Errorf("select expired dead letters: %w", err)
		}
		item.FinishedAt = time.Unix(0, finished).UTC()
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("select expired dead letters: %w", err)
	}
	rows.Close()
	expired := make([]ExpiredDeadLetter, 0, len(candidates))
	for _, item := range candidates {
		result, err := tx.Exec(`DELETE FROM jobs WHERE id = ? AND state = 'dead-letter' AND finished_at < ?`, item.ID, cutoff)
		if err != nil {
			return nil, fmt.Errorf("delete expired dead letter %s: %w", item.ID, err)
		}
		if count, err := result.RowsAffected(); err != nil {
			return nil, err
		} else if count > 0 {
			expired = append(expired, item)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit dead-letter expiry: %w", err)
	}
	j.mu.Lock()
	for _, item := range expired {
		delete(j.items, item.ID)
	}
	j.mu.Unlock()
	return expired, nil
}

// persistCleanupLocked durably removes the given finished jobs. With SQLite all
// deletions commit in one transaction; the file store rewrites the remaining
// jobs atomically. Callers must hold j.mu and have already removed the jobs
// from j.items.
func (j *Jobs) persistCleanupLocked(removed map[string]*Job) error {
	if j.db == nil {
		return j.persistLocked()
	}
	tx, err := j.db.Begin()
	if err != nil {
		return fmt.Errorf("begin durable job cleanup: %w", err)
	}
	for id := range removed {
		// Only finished rows are eligible; never delete a row another process
		// has re-activated since this process loaded it.
		if _, err := tx.Exec(`DELETE FROM jobs WHERE id = ? AND finished_at IS NOT NULL AND state <> 'dead-letter'`, id); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("delete completed durable job %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit durable job cleanup: %w", err)
	}
	return nil
}
