package stepanel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
	"github.com/cyberducttape/StePanel/internal/safehttp"
)

var scheduledTaskNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// ScheduledTask is intentionally a systemd-timer definition, rather than a
// writable crontab fragment. Commands execute as the isolated site identity;
// the helper applies time, process and filesystem restrictions consistently.
type ScheduledTask struct {
	Site                string          `json:"site"`
	Name                string          `json:"name"`
	Runtime             string          `json:"runtime"`
	Command             string          `json:"command"`
	OnCalendar          string          `json:"on_calendar"`
	TimeoutSec          int             `json:"timeout_sec"`
	Enabled             bool            `json:"enabled"`
	MinIntervalSeconds  int             `json:"min_interval_seconds"`
	MaxConcurrentRuns   int             `json:"max_concurrent_runs"`
	MissedRunPolicy     string          `json:"missed_run_policy"`
	CPUPercent          int             `json:"cpu_percent"`
	MemoryMB            int             `json:"memory_mb"`
	TasksMax            int             `json:"tasks_max"`
	NotifyWebhook       string          `json:"notify_webhook,omitempty"`
	State               string          `json:"state,omitempty"`
	LastError           string          `json:"last_error,omitempty"`
	Deleted             bool            `json:"deleted,omitempty"`
	LastRunAt           int64           `json:"last_run_at,omitempty"`
	LastRunExitCode     int             `json:"last_run_exit_code,omitempty"`
	LastRunOutput       []string        `json:"last_run_output,omitempty"`
	ConsecutiveFailures int             `json:"consecutive_failures,omitempty"`
	AutoDisabledAt      int64           `json:"auto_disabled_at,omitempty"`
	CurrentRunCount     int             `json:"current_run_count,omitempty"`
	Executions          []TaskExecution `json:"executions,omitempty"`
}

type TaskExecution struct {
	StartedAt   int64  `json:"started_at"`
	DurationSec int64  `json:"duration_seconds"`
	Result      string `json:"result"`
	ExitCode    string `json:"exit_code"`
	ExitStatus  string `json:"exit_status"`
}

type taskHistorySnapshot struct {
	Executions          []TaskExecution `json:"executions"`
	CurrentRunCount     int             `json:"current_run_count"`
	ConsecutiveFailures int             `json:"consecutive_failures"`
	AutoDisabledAt      int64           `json:"auto_disabled_at"`
	DisablePending      bool            `json:"disable_pending"`
	Enabled             bool            `json:"enabled"`
}

func loadTaskHistory(ctx context.Context, cfg Config, site, name string) (taskHistorySnapshot, error) {
	output, err, handled := runTaskBroker(ctx, cfg, rootbroker.TaskRequest{Action: "history", Site: site, Name: name})
	if !handled {
		var raw []byte
		raw, err, _ = runAllowlistedHelperOutput(ctx, cfg, nil, cfg.AppCtl, "task-history", site, name)
		output = raw
	}
	if err != nil {
		return taskHistorySnapshot{}, err
	}
	var snapshot taskHistorySnapshot
	if err := json.Unmarshal(output, &snapshot); err != nil {
		return taskHistorySnapshot{}, fmt.Errorf("decode task history: %w", err)
	}
	return snapshot, nil
}

type TaskStore struct {
	mu     sync.RWMutex
	path   string
	values map[string]ScheduledTask
	// rows, when bound (bindScheduledTasks), makes the scheduled task tables
	// the store's persistence.
	rows *keyedRowState[ScheduledTask]
}

func OpenTaskStore(path string) (*TaskStore, error) {
	s := &TaskStore{path: path, values: map[string]ScheduledTask{}}
	d, err := readStateFile(path, 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if errors.Is(err, errStateFileTooLarge) {
		return nil, errors.New("task state exceeds 4 MiB")
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(d, &s.values); err != nil {
		return nil, err
	}
	for key, task := range s.values {
		if task.State == "" {
			task.State = "applied"
			s.values[key] = task
		}
	}
	return s, nil
}

// normalizeSafeguards upgrades persisted task definitions before reconciliation
// so older entries receive the enforced defaults and are republished as units.
func (s *TaskStore) normalizeSafeguards() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	previous := make(map[string]ScheduledTask)
	for key, task := range s.values {
		original := task
		if err := normalizeScheduledTask(&task); err != nil {
			return fmt.Errorf("normalize scheduled task %s: %w", key, err)
		}
		if task.State == "" {
			task.State = "applied"
		}
		if !reflect.DeepEqual(original, task) {
			task.State = "pending"
			previous[key] = original
			s.values[key] = task
			changed = true
		}
	}
	if changed {
		if err := s.persistLocked(); err != nil {
			if !errors.Is(err, errControlPlaneStateRefreshed) {
				for key, task := range previous {
					s.values[key] = task
				}
			}
			return err
		}
	}
	return nil
}
func (s *TaskStore) persistLocked() error {
	if s.rows.bound() {
		return scheduledTaskRows.persist(s.rows, s.values)
	}
	d, err := json.MarshalIndent(s.values, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.path, append(d, '\n'), 0600)
}

// save persists a complete desired task state and restores the in-memory
// value if durability fails. This keeps the running control plane aligned with
// the state that will be loaded after a restart.
func (s *TaskStore) save(key string, task ScheduledTask) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return persistMapKeyChange(s.values, key, &task, s.persistLocked)
}
func validTaskRuntime(v string) bool {
	return v == "php" || v == "node" || v == "python" || v == "shell"
}

const (
	// Phase 1: Output and execution safeguards
	maxTaskOutputLines      = 100             // Keep last 100 lines of output
	maxTaskOutputSize       = 1024 * 1024     // 1MB max output
	taskTimeoutDefault      = 5 * time.Minute // 5-minute execution limit
	autoDisableFailureCount = 10              // Disable after 10 consecutive failures
	minTaskIntervalSeconds  = 60
	maxTaskIntervalSeconds  = 31536000
	maxTaskHistory          = 20
)

var taskCalendarOccurrence = regexp.MustCompile(`(?m)^\s*(?:Next elapse:|Iteration #[0-9]+:)\s*(.+?) UTC\s*$`)

func normalizeScheduledTask(task *ScheduledTask) error {
	if task.MinIntervalSeconds == 0 {
		task.MinIntervalSeconds = minTaskIntervalSeconds
	}
	if task.MinIntervalSeconds < minTaskIntervalSeconds || task.MinIntervalSeconds > maxTaskIntervalSeconds {
		return fmt.Errorf("minimum interval must be between %d and %d seconds", minTaskIntervalSeconds, maxTaskIntervalSeconds)
	}
	if task.MaxConcurrentRuns == 0 {
		task.MaxConcurrentRuns = 1
	}
	if task.MaxConcurrentRuns != 1 {
		return errors.New("scheduled tasks support exactly one concurrent run")
	}
	if task.MissedRunPolicy == "" {
		task.MissedRunPolicy = "run_once"
	}
	if task.MissedRunPolicy != "run_once" && task.MissedRunPolicy != "skip" {
		return errors.New("missed-run policy must be run_once or skip")
	}
	if task.CPUPercent == 0 {
		task.CPUPercent = 100
	}
	if task.MemoryMB == 0 {
		task.MemoryMB = 1024
	}
	if task.TasksMax == 0 {
		task.TasksMax = 256
	}
	if task.CPUPercent < 25 || task.CPUPercent > 6400 || task.MemoryMB < 64 || task.MemoryMB > 1048576 || task.TasksMax < 16 || task.TasksMax > 100000 {
		return errors.New("task CPU, memory, or process limits are out of range")
	}
	if task.NotifyWebhook != "" && !validTaskWebhook(task.NotifyWebhook) {
		return errors.New("notification webhook must be a public HTTPS URL without credentials or control characters")
	}
	return nil
}

// validTaskWebhook applies the shared outbound policy at save time. The
// character restrictions keep the URL a single safe word in the generated
// systemd unit; the sender re-enforces the policy on the connected address.
func validTaskWebhook(raw string) bool {
	return validTaskWebhookFor(safehttp.Policy{}, raw)
}

func validTaskWebhookFor(policy safehttp.Policy, raw string) bool {
	if strings.ContainsAny(raw, "\x00\r\n\t '\"\\") {
		return false
	}
	return policy.ValidateURL(raw) == nil
}

func validateTaskCalendarInterval(ctx context.Context, calendar string, minimumSeconds int) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	base := time.Now().UTC().Truncate(time.Second)
	cmd := exec.CommandContext(ctx, "systemd-analyze", "--base-time=@"+strconv.FormatInt(base.Unix(), 10), "calendar", "--iterations=32", calendar)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	output, err := cmd.CombinedOutput()
	if err != nil {
		if systemdAnalyzeRejectedOption(string(output)) {
			// systemd-analyze gained --iterations in systemd 245. Keep an older
			// systemd working through the previous bounded interface.
			return validateTaskCalendarIntervalLegacy(ctx, calendar, minimumSeconds, base)
		}
		return fmt.Errorf("invalid systemd calendar expression: %s", strings.TrimSpace(string(output)))
	}
	return validateTaskCalendarOccurrences(string(output), minimumSeconds)
}

// systemdAnalyzeRejectedOption reports whether systemd-analyze refused a
// command-line option rather than the calendar expression. getopt prints
// "unrecognized option"; some builds say "unknown option".
func systemdAnalyzeRejectedOption(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "unrecognized option") || strings.Contains(lower, "unknown option")
}

func validateTaskCalendarOccurrences(output string, minimumSeconds int) error {
	matches := taskCalendarOccurrence.FindAllStringSubmatch(output, -1)
	if len(matches) != 32 {
		return errors.New("scheduled task calendar must recur")
	}
	var previous time.Time
	for _, match := range matches {
		if len(match) < 2 {
			return errors.New("could not inspect scheduled task calendar recurrence")
		}
		occurrence, parseErr := time.Parse("Mon 2006-01-02 15:04:05", strings.TrimSpace(match[1]))
		if parseErr != nil {
			return fmt.Errorf("could not inspect calendar recurrence: %w", parseErr)
		}
		if !previous.IsZero() && int(occurrence.Sub(previous).Seconds()) < minimumSeconds {
			return fmt.Errorf("calendar runs more frequently than the configured minimum interval of %d seconds", minimumSeconds)
		}
		previous = occurrence
	}
	return nil
}

func validateTaskCalendarIntervalLegacy(ctx context.Context, calendar string, minimumSeconds int, base time.Time) error {
	var previous time.Time
	for range 32 {
		cmd := exec.CommandContext(ctx, "systemd-analyze", "--base-time=@"+strconv.FormatInt(base.Unix(), 10), "calendar", calendar)
		cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("invalid systemd calendar expression: %s", strings.TrimSpace(string(output)))
		}
		matches := taskCalendarOccurrence.FindStringSubmatch(string(output))
		if len(matches) < 2 {
			return errors.New("scheduled task calendar must recur")
		}
		occurrence, parseErr := time.Parse("Mon 2006-01-02 15:04:05", strings.TrimSpace(matches[1]))
		if parseErr != nil {
			return fmt.Errorf("could not inspect calendar recurrence: %w", parseErr)
		}
		if !previous.IsZero() && int(occurrence.Sub(previous).Seconds()) < minimumSeconds {
			return fmt.Errorf("calendar runs more frequently than the configured minimum interval of %d seconds", minimumSeconds)
		}
		previous = occurrence
		base = occurrence.Add(time.Second)
	}
	return nil
}

// killTask stops a running scheduled task via the typed root broker in
// production; non-production development keeps the local helper adapter.
func (a *App) killTask(ctx context.Context, site, name string) error {
	if !a.Config.Production && a.Config.AppCtl == "" {
		return errors.New("app control helper not configured")
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, site)
	if lockErr != nil {
		return fmt.Errorf("acquire task lock: %w", lockErr)
	}
	defer releaseUnlock()
	return killScheduledTask(operationCtx, a.Config, site, name)
}

func killScheduledTask(ctx context.Context, cfg Config, site, name string) error {
	if cfg.Production {
		client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
		if err != nil {
			return err
		}
		response, err := client.TaskKill(ctx, site, name)
		if err != nil {
			return err
		}
		if !response.OK {
			return errors.New(response.Error)
		}
		return nil
	}
	if cfg.AppCtl == "" {
		return errors.New("app control helper not configured")
	}
	return runHelperCommandWithTimeout(ctx, cfg, 15*time.Second, cfg.AppCtl, "task-kill", site, name)
}

// Task overlap is prevented by systemd's single active oneshot service per
// task unit. Runtime, resource, recurrence, missed-run, failure, history,
// notification, and manual-stop safeguards are enforced by task-apply and the
// generated unit; do not add a second in-memory run counter as an authority.

func (a *App) tasks(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/tasks/"), "/"), "/")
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
	if a.Tasks == nil {
		http.Error(w, "invalid or inaccessible site", 403)
		return
	}
	site := parts[0]
	if len(parts) == 1 && r.Method == http.MethodGet {
		a.Tasks.mu.RLock()
		result := []ScheduledTask{}
		for _, task := range a.Tasks.values {
			if task.Site == site && !task.Deleted {
				result = append(result, task)
			}
		}
		a.Tasks.mu.RUnlock()
		for i := range result {
			history, err := loadTaskHistory(r.Context(), a.Config, site, result[i].Name)
			if err != nil {
				http.Error(w, "task execution state is unavailable", http.StatusServiceUnavailable)
				return
			}
			result[i].Enabled = history.Enabled
			result[i].CurrentRunCount = history.CurrentRunCount
			result[i].ConsecutiveFailures = history.ConsecutiveFailures
			result[i].AutoDisabledAt = history.AutoDisabledAt
			result[i].Executions = history.Executions
			if len(history.Executions) > 0 {
				result[i].LastRunAt = history.Executions[0].StartedAt
				result[i].LastRunExitCode, _ = strconv.Atoi(history.Executions[0].ExitStatus)
			}
		}
		writeJSON(w, 200, map[string]any{"tasks": result})
		return
	}
	if len(parts) < 2 || len(parts) > 3 || !validWorkerName(parts[1]) {
		http.Error(w, "invalid task", 422)
		return
	}
	name := parts[1]

	// Handle kill/cancel endpoint: POST /api/tasks/{site}/{name}/kill
	if len(parts) == 3 && parts[2] == "kill" {
		if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", 403)
			return
		}
		if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
			http.Error(w, "insufficient token scope for task operations", http.StatusForbidden)
			return
		}
		if err := a.killTask(r.Context(), site, name); err != nil {
			http.Error(w, "could not kill task: "+err.Error(), 502)
			return
		}
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "task.killed", site, name)
		writeJSON(w, 202, map[string]string{"site": site, "name": name, "action": "kill"})
		return
	}

	if len(parts) != 2 {
		http.Error(w, "invalid task", 422)
		return
	}

	// Handle GET for task execution history
	if r.Method == http.MethodGet {
		key := site + "/" + name
		a.Tasks.mu.RLock()
		task, exists := a.Tasks.values[key]
		a.Tasks.mu.RUnlock()
		if !exists || task.Deleted {
			http.Error(w, "task not found", 404)
			return
		}
		history, err := loadTaskHistory(r.Context(), a.Config, site, name)
		if err != nil {
			http.Error(w, "task execution history is unavailable", http.StatusServiceUnavailable)
			return
		}
		lastRunAt, lastExitCode := int64(0), 0
		if len(history.Executions) > 0 {
			lastRunAt = history.Executions[0].StartedAt
			lastExitCode, _ = strconv.Atoi(history.Executions[0].ExitStatus)
		}
		response := map[string]any{
			"site":                 task.Site,
			"name":                 task.Name,
			"last_run_at":          lastRunAt,
			"last_run_exit_code":   lastExitCode,
			"last_error":           task.LastError,
			"executions":           history.Executions,
			"current_run_count":    history.CurrentRunCount,
			"consecutive_failures": history.ConsecutiveFailures,
			"auto_disabled_at":     history.AutoDisabledAt,
			"disable_pending":      history.DisablePending,
			"enabled":              history.Enabled,
		}
		writeJSON(w, 200, response)
		return
	}

	if r.Method == http.MethodDelete {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", 403)
			return
		}
		if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
			http.Error(w, "insufficient token scope for task operations", http.StatusForbidden)
			return
		}
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
		if lockErr != nil {
			http.Error(w, "task operation is busy", http.StatusConflict)
			return
		}
		defer releaseUnlock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "task operation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		key := site + "/" + name
		a.Tasks.mu.RLock()
		task := a.Tasks.values[key]
		a.Tasks.mu.RUnlock()
		task.Site, task.Name, task.State, task.Deleted, task.LastError = site, name, "pending", true, ""
		err := a.Tasks.save(key, task)
		if err != nil {
			http.Error(w, "could not persist task state", 503)
			return
		}
		if err := a.applyTask(operationCtx, task); err != nil {
			a.recordTaskError(key, err)
			http.Error(w, "scheduled task removal is pending reconciliation", 502)
			return
		}
		if err := operationCtx.Err(); err != nil {
			a.recordTaskError(key, err)
			http.Error(w, "scheduled task removal is pending reconciliation", http.StatusConflict)
			return
		}
		a.Tasks.mu.Lock()
		err = a.finalizeTaskDeletionLocked(key)
		a.Tasks.mu.Unlock()
		if err != nil {
			http.Error(w, "scheduled task removed but state cleanup is pending", 503)
			return
		}
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "task.deleted", site, name)
		w.WriteHeader(204)
		return
	}
	if r.Method != http.MethodPut || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", 403)
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
		http.Error(w, "insufficient token scope for task operations", http.StatusForbidden)
		return
	}
	var input ScheduledTask
	if err := decodeJSON(w, r, 8192, &input); err != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	input.Site, input.Name = site, name
	input.State = "pending"
	input.LastError = ""
	input.Deleted = false
	// Execution telemetry is owned by the privileged task runner. Never accept
	// client-supplied history or counters as part of a definition update.
	input.LastRunAt = 0
	input.LastRunExitCode = 0
	input.LastRunOutput = nil
	input.ConsecutiveFailures = 0
	input.AutoDisabledAt = 0
	input.CurrentRunCount = 0
	input.Executions = nil

	input.Command, input.OnCalendar = strings.TrimSpace(input.Command), strings.TrimSpace(input.OnCalendar)
	if err := normalizeScheduledTask(&input); err != nil {
		http.Error(w, "invalid scheduled task safeguards: "+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if !validTaskRuntime(input.Runtime) || input.Command == "" || len(input.Command) > 1024 || strings.ContainsAny(input.Command, "\x00\r\n") || input.OnCalendar == "" || len(input.OnCalendar) > 128 || strings.ContainsAny(input.OnCalendar, "\x00\r\n") || input.TimeoutSec < 1 || input.TimeoutSec > 86400 {
		http.Error(w, "invalid scheduled task definition", 422)
		return
	}
	if err := validateTaskCalendarInterval(r.Context(), input.OnCalendar, input.MinIntervalSeconds); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
	if lockErr != nil {
		http.Error(w, "task mutation is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "task mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	key := site + "/" + name
	err := a.Tasks.save(key, input)
	if err != nil {
		http.Error(w, "could not persist task state", 503)
		return
	}
	if err := a.applyTask(operationCtx, input); err != nil {
		a.recordTaskError(key, err)
		http.Error(w, "scheduled task is pending reconciliation", 502)
		return
	}
	if err := operationCtx.Err(); err != nil {
		a.recordTaskError(key, err)
		http.Error(w, "scheduled task is pending reconciliation", http.StatusConflict)
		return
	}
	input.State, input.LastError = "applied", ""
	err = a.Tasks.save(key, input)
	if err != nil {
		a.recordTaskError(key, err)
		http.Error(w, "scheduled task applied but state update is pending", 503)
		return
	}
	TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "task.updated", site, name)
	writeJSON(w, 202, input)
}

// finalizeTaskDeletionLocked removes a task only when the resulting desired
// state is durable. Callers must hold Tasks.mu. Restoring the map entry on a
// pre-commit write failure keeps the running process aligned with the state
// that will be loaded on the next startup.
func (a *App) finalizeTaskDeletionLocked(key string) error {
	return persistMapKeyChange(a.Tasks.values, key, (*ScheduledTask)(nil), a.Tasks.persistLocked)
}

func (a *App) applyTask(ctx context.Context, task ScheduledTask) error {
	if task.Deleted {
		_, err, handled := runTaskBroker(ctx, a.Config, rootbroker.TaskRequest{Action: "delete", Site: task.Site, Name: task.Name})
		if handled {
			return err
		}
		return runHelperCommandWithTimeout(ctx, a.Config, helperServiceLifecycleTimeout, a.Config.AppCtl, "task-delete", task.Site, task.Name)
	}
	request := rootbroker.TaskRequest{Action: "apply", Site: task.Site, Name: task.Name, Runtime: task.Runtime,
		Command: task.Command, OnCalendar: task.OnCalendar, TimeoutSec: task.TimeoutSec, Enabled: task.Enabled,
		MinIntervalSeconds: task.MinIntervalSeconds, MissedRunPolicy: task.MissedRunPolicy, CPUPercent: task.CPUPercent,
		MemoryMB: task.MemoryMB, TasksMax: task.TasksMax, NotifyWebhook: task.NotifyWebhook}
	if _, err, handled := runTaskBroker(ctx, a.Config, request); handled {
		return err
	}
	// The legacy path remains for development installs until broker rollout is complete.
	encodedCommand := base64.StdEncoding.EncodeToString([]byte(task.Command))
	// Keep task limits aligned with the site's desired resource profile. The
	// helper retains a conservative fallback for sites that have no profile.
	args := []string{"task-apply", task.Site, task.Name, task.Runtime, task.OnCalendar, stringBool(task.Enabled), itoa(task.TimeoutSec), encodedCommand,
		strconv.Itoa(task.MinIntervalSeconds), task.MissedRunPolicy, strconv.Itoa(task.CPUPercent), strconv.Itoa(task.MemoryMB), strconv.Itoa(task.TasksMax), task.NotifyWebhook}
	return runHelperCommandWithTimeout(ctx, a.Config, helperServiceLifecycleTimeout, a.Config.AppCtl, args...)
}

func runTaskBroker(ctx context.Context, cfg Config, task rootbroker.TaskRequest) ([]byte, error, bool) {
	if !cfg.Production && !labDirectRootBrokerEnabled() {
		return nil, nil, false
	}
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return nil, err, true
	}
	operationCtx, cancel := context.WithTimeout(ctx, helperServiceLifecycleTimeout)
	defer cancel()
	resp, err := client.TaskOperation(operationCtx, task)
	if err != nil {
		return nil, err, true
	}
	if !resp.OK {
		return nil, errors.New(resp.Error), true
	}
	var details rootbroker.TaskResponse
	if len(resp.Details) > 0 {
		if err := json.Unmarshal(resp.Details, &details); err != nil {
			return nil, err, true
		}
	}
	return []byte(details.Output), nil, true
}

func (a *App) recordTaskError(key string, applyErr error) {
	a.Tasks.mu.RLock()
	task, ok := a.Tasks.values[key]
	a.Tasks.mu.RUnlock()
	if !ok {
		return
	}
	task.State = "pending"
	task.LastError = applyErr.Error()
	a.SaveTaskState(key, task)
}

func (a *App) reconcileTasks(ctx context.Context) (reconciled []string, failed map[string]string) {
	failed = map[string]string{}
	if a.Config.Production || a.Config.AppCtl != "" {
		output, err, handled := runTaskBroker(ctx, a.Config, rootbroker.TaskRequest{Action: "pending-list"})
		if !handled {
			output, err, _ = runAllowlistedHelperOutput(ctx, a.Config, nil, a.Config.AppCtl, "task-pending-list")
		}
		if err != nil {
			failed["pending-disables"] = err.Error()
		} else {
			for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
				if line == "" {
					continue
				}
				if line == "__more__" {
					failed["pending-disables"] = "more than 32 scheduled-task disables are pending; remaining markers will be reconciled on the next pass"
					continue
				}
				parts := strings.Split(line, "\t")
				if len(parts) != 2 || !validSiteName(parts[0]) || !scheduledTaskNamePattern.MatchString(parts[1]) {
					failed["pending-disables"] = "scheduled-task helper returned an invalid pending identity"
					break
				}
				site, name := parts[0], parts[1]
				key := site + "/" + name
				operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, site)
				if lockErr != nil {
					failed[key] = lockErr.Error()
					continue
				}
				_, reconcileErr, reconcileHandled := runTaskBroker(operationCtx, a.Config, rootbroker.TaskRequest{Action: "reconcile-pending", Site: site, Name: name})
				if !reconcileHandled {
					_, reconcileErr, _ = runAllowlistedHelperOutput(operationCtx, a.Config, nil, a.Config.AppCtl, "task-reconcile-pending", site, name)
				}
				if reconcileErr != nil {
					failed[key] = reconcileErr.Error()
				}
				releaseUnlock()
			}
		}
	}
	a.Tasks.mu.RLock()
	pending := make([]ScheduledTask, 0)
	for _, task := range a.Tasks.values {
		if task.State == "pending" || task.Deleted {
			pending = append(pending, task)
		}
	}
	a.Tasks.mu.RUnlock()
	for _, snapshot := range pending {
		key := snapshot.Site + "/" + snapshot.Name
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, snapshot.Site)
		if lockErr != nil {
			failed[key] = lockErr.Error()
			continue
		}
		// Re-read under the site lock. Applying the earlier snapshot could
		// recreate a task deleted, or revert one changed, after it was taken.
		a.Tasks.mu.RLock()
		task, exists := a.Tasks.values[key]
		a.Tasks.mu.RUnlock()
		if !exists || task.State != "pending" && !task.Deleted {
			releaseUnlock()
			continue
		}
		if err := a.applyTask(operationCtx, task); err != nil {
			failed[key] = err.Error()
			a.recordTaskError(key, err)
			releaseUnlock()
			continue
		}
		if err := operationCtx.Err(); err != nil {
			failed[key] = err.Error()
			a.recordTaskError(key, err)
			releaseUnlock()
			continue
		}
		if task.Deleted {
			a.Tasks.mu.Lock()
			err := a.finalizeTaskDeletionLocked(key)
			a.Tasks.mu.Unlock()
			if err != nil {
				failed[key] = "state persistence failed"
				a.recordTaskError(key, errors.New("state persistence failed"))
				releaseUnlock()
				continue
			}
		} else {
			task.State, task.LastError = "applied", ""
			if err := a.Tasks.save(key, task); err != nil {
				failed[key] = "state persistence failed"
				a.recordTaskError(key, errors.New("state persistence failed"))
				releaseUnlock()
				continue
			}
			if err := operationCtx.Err(); err != nil {
				a.recordTaskError(key, err)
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

func (a *App) reconcileTasksHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) || !a.Auth.IsAdministrator(r) {
		http.Error(w, "administrator CSRF request required", http.StatusForbidden)
		return
	}
	reconciled, failed := a.reconcileTasks(r.Context())
	TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "tasks.reconciled", "tasks", strings.Join(reconciled, ","))
	writeJSON(w, http.StatusOK, map[string]any{"reconciled": reconciled, "failed": failed})
}

func stringBool(v bool) string {
	if v {
		return "1"
	}
	return "0"
}
