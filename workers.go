package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

type Worker struct {
	Site      string `json:"site"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Processes int    `json:"processes"`
	MemoryMB  int    `json:"memory_mb"`
	Retries   int    `json:"retries"`
	Root      string `json:"root"`
	State     string `json:"state,omitempty"`
	LastError string `json:"last_error,omitempty"`
	Deleted   bool   `json:"deleted,omitempty"`
}
type WorkerStore struct {
	mu     sync.RWMutex
	path   string
	values map[string]Worker
	// rows, when bound, makes a relational table the store's persistence.
	rows *keyedRowState[Worker]
}

var workerTypes = map[string]bool{"laravel": true, "horizon": true, "node": true, "celery": true, "rq": true}

func OpenWorkerStore(path string) (*WorkerStore, error) {
	s := &WorkerStore{path: path, values: map[string]Worker{}}
	d, e := readStateFile(path, 4<<20)
	if errors.Is(e, os.ErrNotExist) {
		return s, nil
	}
	if errors.Is(e, errStateFileTooLarge) {
		return nil, errors.New("worker state exceeds 4 MiB")
	}
	if e != nil {
		return nil, e
	}
	if e = json.Unmarshal(d, &s.values); e != nil {
		return nil, e
	}
	for key, worker := range s.values {
		if worker.State == "" {
			worker.State = "applied"
		}
		s.values[key] = worker
	}
	return s, nil
}
func (s *WorkerStore) persistLocked() error {
	if s.rows.bound() {
		return workerRows.persist(s.rows, s.values)
	}
	d, e := json.MarshalIndent(s.values, "", "  ")
	if e != nil {
		return e
	}
	return writeAtomic(s.path, append(d, '\n'), 0600)
}

// save persists a complete desired worker state and restores the in-memory
// value if the write fails.
func (s *WorkerStore) save(key string, worker Worker) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return persistMapKeyChange(s.values, key, &worker, s.persistLocked)
}

// remove persists removal of a desired worker and restores the exact previous
// value if durable state cannot be updated.
func (s *WorkerStore) remove(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return persistMapKeyChange(s.values, key, (*Worker)(nil), s.persistLocked)
}
func validWorkerName(v string) bool {
	if v == "" || len(v) > 32 {
		return false
	}
	for _, c := range v {
		if !(c == '-' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
func (a *App) workers(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/workers/"), "/"), "/")
	if len(parts) < 1 || safeUser(parts[0]) == "" {
		http.Error(w, "invalid or inaccessible site", 403)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, parts[0], "invalid or inaccessible site", 403); !ok {
		return
	}
	if r.Method == http.MethodGet && !a.requireCustomerScope(w, r, "site:read") {
		return
	}
	site := parts[0]
	name := ""
	if len(parts) > 1 {
		name = parts[1]
	}
	// No helper accepts another name, so storing one would leave an operation
	// that fails on every reconciliation and keeps the panel unready.
	if len(parts) > 1 && !validWorkerName(name) {
		http.Error(w, "invalid worker", 422)
		return
	}
	if a.Workers == nil {
		http.Error(w, "worker state unavailable", 503)
		return
	}
	if len(parts) == 1 && r.Method == http.MethodGet {
		a.Workers.mu.RLock()
		list := []Worker{}
		for _, v := range a.Workers.values {
			if v.Site == site && !v.Deleted {
				list = append(list, v)
			}
		}
		a.Workers.mu.RUnlock()
		writeJSON(w, 200, map[string]any{"workers": list})
		return
	}
	if len(parts) == 3 && r.Method == http.MethodPost {
		if !a.Auth.CSRF(r) || (parts[2] != "start" && parts[2] != "stop" && parts[2] != "restart") {
			http.Error(w, "invalid worker action", 422)
			return
		}
		if !a.requireCustomerScope(w, r, "site:deploy") {
			return
		}
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
		if lockErr != nil {
			http.Error(w, "worker operation is busy", http.StatusConflict)
			return
		}
		defer releaseUnlock()
		if err := runWorkerAction(operationCtx, a.Config, parts[2], site, name); err != nil {
			http.Error(w, "worker action failed", 502)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "worker action cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "worker."+parts[2], site, name)
		writeJSON(w, 202, map[string]string{"site": site, "name": name, "action": parts[2]})
		return
	}
	if len(parts) != 2 {
		http.Error(w, "invalid worker", 422)
		return
	}
	name = parts[1]
	if r.Method == http.MethodDelete {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", 403)
			return
		}
		if !a.requireCustomerScope(w, r, "site:deploy") {
			return
		}
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
		if lockErr != nil {
			http.Error(w, "worker mutation is busy", http.StatusConflict)
			return
		}
		defer releaseUnlock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "worker mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		key := site + "/" + name
		a.Workers.mu.RLock()
		previous := a.Workers.values[key]
		a.Workers.mu.RUnlock()
		worker := previous
		worker.Site, worker.Name = site, name
		worker.State, worker.LastError, worker.Deleted = "pending", "", true
		e := a.Workers.save(key, worker)
		if e != nil {
			http.Error(w, "worker state could not be saved", 503)
			return
		}
		if e := a.applyWorker(operationCtx, worker); e != nil {
			a.recordWorkerError(key, e)
			http.Error(w, "worker removal is pending reconciliation", http.StatusBadGateway)
			return
		}
		if err := operationCtx.Err(); err != nil {
			a.recordWorkerError(key, err)
			http.Error(w, "worker removal is pending reconciliation", http.StatusConflict)
			return
		}
		e = a.Workers.remove(key)
		if e != nil {
			http.Error(w, "worker removed but state cleanup is pending", 503)
			return
		}
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "worker.deleted", site, name)
		w.WriteHeader(204)
		return
	}
	if r.Method != http.MethodPut || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", 403)
		return
	}
	var input Worker
	if e := decodeJSON(w, r, 4096, &input); e != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	input.Site = site
	input.Name = name
	input.State, input.LastError, input.Deleted = "pending", "", false
	if !validWorkerName(name) || !workerTypes[input.Type] || input.Processes < 1 || input.Processes > 64 || input.MemoryMB < 64 || input.MemoryMB > 65536 || input.Retries < 0 || input.Retries > 20 {
		http.Error(w, "invalid worker definition", 422)
		return
	}
	root, pathErr := siteDocRoot(a.Config, site)
	if pathErr != nil {
		http.Error(w, "invalid worker root", 422)
		return
	}
	input.Root = root
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
	if lockErr != nil {
		http.Error(w, "worker mutation is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "worker mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	key := site + "/" + name
	e := a.Workers.save(key, input)
	if e != nil {
		http.Error(w, "worker state could not be saved", 503)
		return
	}
	if e := a.applyWorker(operationCtx, input); e != nil {
		a.recordWorkerError(key, e)
		http.Error(w, "worker is pending reconciliation", 502)
		return
	}
	if err := operationCtx.Err(); err != nil {
		a.recordWorkerError(key, err)
		http.Error(w, "worker is pending reconciliation", http.StatusConflict)
		return
	}
	input.State, input.LastError = "applied", ""
	e = a.Workers.save(key, input)
	if e != nil {
		a.recordWorkerError(key, e)
		http.Error(w, "worker applied but state update is pending", 503)
		return
	}
	TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "worker.updated", site, name)
	writeJSON(w, 202, input)
}

func (a *App) applyWorker(ctx context.Context, worker Worker) error {
	if a.Config.Production {
		action := "apply"
		if worker.Deleted {
			action = "delete"
		}
		return runWorkerBroker(ctx, a.Config, rootbroker.WorkerRequest{Action: action, Site: worker.Site, Name: worker.Name, Type: worker.Type, Root: worker.Root, Processes: worker.Processes, MemoryMB: worker.MemoryMB, Retries: worker.Retries})
	}
	if worker.Deleted {
		return runHelperCommandWithTimeout(ctx, a.Config, helperServiceLifecycleTimeout, a.Config.AppCtl, "worker-delete", worker.Site, worker.Name)
	}
	return runHelperCommandWithTimeout(ctx, a.Config, helperServiceLifecycleTimeout, a.Config.AppCtl, "worker-apply", worker.Site, worker.Name, worker.Type, worker.Root, strconv.Itoa(worker.Processes), strconv.Itoa(worker.MemoryMB), strconv.Itoa(worker.Retries))
}

func runWorkerAction(ctx context.Context, cfg Config, action, site, name string) error {
	if cfg.Production {
		return runWorkerBroker(ctx, cfg, rootbroker.WorkerRequest{Action: action, Site: site, Name: name})
	}
	return runHelperCommandWithTimeout(ctx, cfg, helperServiceLifecycleTimeout, cfg.AppCtl, "worker-"+action, site, name)
}

func runWorkerBroker(ctx context.Context, cfg Config, request rootbroker.WorkerRequest) error {
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return err
	}
	response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "worker", Worker: &request})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Error)
	}
	return nil
}

func (a *App) recordWorkerError(key string, applyErr error) {
	a.Workers.mu.RLock()
	worker, ok := a.Workers.values[key]
	a.Workers.mu.RUnlock()
	if !ok {
		return
	}
	worker.State = "pending"
	worker.LastError = applyErr.Error()
	a.SaveWorkerState(key, worker)
}

func (a *App) reconcileWorkers(ctx context.Context) (reconciled []string, failed map[string]string) {
	failed = map[string]string{}
	if a.Workers == nil {
		return nil, failed
	}
	a.Workers.mu.RLock()
	pending := make([]Worker, 0)
	for _, worker := range a.Workers.values {
		if worker.State == "pending" || worker.Deleted {
			pending = append(pending, worker)
		}
	}
	a.Workers.mu.RUnlock()
	for _, snapshot := range pending {
		key := snapshot.Site + "/" + snapshot.Name
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, snapshot.Site)
		if lockErr != nil {
			failed[key] = lockErr.Error()
			continue
		}
		// Re-read under the site lock so a worker deleted or changed after
		// the snapshot is not recreated or reverted.
		a.Workers.mu.RLock()
		worker, exists := a.Workers.values[key]
		a.Workers.mu.RUnlock()
		if !exists || worker.State != "pending" && !worker.Deleted {
			releaseUnlock()
			continue
		}
		// Earlier releases stored removals under names no worker can have.
		// There is no unit to remove, only the record.
		if worker.Deleted && !validWorkerName(worker.Name) {
			if err := a.Workers.remove(key); err != nil {
				failed[key] = "state persistence failed"
			} else {
				reconciled = append(reconciled, key)
			}
			releaseUnlock()
			continue
		}
		if err := a.applyWorker(operationCtx, worker); err != nil {
			failed[key] = err.Error()
			a.recordWorkerError(key, err)
			releaseUnlock()
			continue
		}
		if err := operationCtx.Err(); err != nil {
			failed[key] = err.Error()
			a.recordWorkerError(key, err)
			releaseUnlock()
			continue
		}
		if worker.Deleted {
			if err := a.Workers.remove(key); err != nil {
				failed[key] = "state persistence failed"
				a.recordWorkerError(key, errors.New("state persistence failed"))
				releaseUnlock()
				continue
			}
		} else {
			worker.State, worker.LastError = "applied", ""
			if err := a.Workers.save(key, worker); err != nil {
				failed[key] = "state persistence failed"
				a.recordWorkerError(key, errors.New("state persistence failed"))
				releaseUnlock()
				continue
			}
			if err := operationCtx.Err(); err != nil {
				a.recordWorkerError(key, err)
				failed[key] = err.Error()
				releaseUnlock()
				continue
			}
		}
		reconciled = append(reconciled, key)
		releaseUnlock()
	}
	return reconciled, failed
}
