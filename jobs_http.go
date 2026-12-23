package stepanel

// Job HTTP endpoints: job status, job listing, and the job event stream.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	httputil "github.com/cyberducttape/StePanel/internal/http"
)

func (a *App) jobStatus(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/retry") {
		if r.Method != http.MethodPost || !a.Auth.IsAdministrator(r) || !a.Auth.CSRF(r) {
			http.Error(w, "administrator dead-letter retry required", http.StatusForbidden)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/retry")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		if err := a.Jobs.RequeueDeadLetter(id); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "job.dead_letter.requeued", id, "operator-approved retry")
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "requeued", "job_id": id})
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/jobs/")
	if id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	job, ok, getErr := a.Jobs.GetWithError(id)
	if getErr != nil {
		http.Error(w, "job status is temporarily unavailable: control-plane database read failed", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, job.User, "job is not assigned to this account", http.StatusForbidden); !ok {
		return
	}
	if r.Method == http.MethodPost {
		if !a.Auth.IsAdministrator(r) && !a.Auth.HasRequiredCustomerScope(r, "site:deploy") {
			http.Error(w, "insufficient permission to cancel this job", http.StatusForbidden)
			return
		}
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if err := a.Jobs.RequestCancel(id); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "cancellation-requested"})
		return
	}
	writeJSON(w, http.StatusOK, job)
}
func (a *App) jobList(w http.ResponseWriter, r *http.Request) {
	var jobs []Job
	if a.Auth.IsAdministrator(r) {
		var err error
		jobs, err = a.Jobs.ListSummariesWithError(100)
		if err != nil {
			http.Error(w, "job history is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
	} else {
		if a.Accounts == nil {
			http.Error(w, "tenant ownership state is unavailable", http.StatusServiceUnavailable)
			return
		}
		sites, err := a.Accounts.GetSitesWithError(a.Auth.UsernameForRequest(r))
		if err != nil {
			http.Error(w, "job history is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		jobs, err = a.Jobs.ListForOwnersSummaries(100, sites)
		if err != nil {
			http.Error(w, "job history is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs, "time": time.Now().UTC()})
}

// jobEventsHeartbeat keeps intermediaries from idling out the job stream.
var jobEventsHeartbeat = 25 * time.Second

func (a *App) jobEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "event streaming is unavailable", http.StatusNotImplemented)
		return
	}
	release, admitted := a.streams.acquire(a.Auth.UsernameForRequest(r), maxEventStreamsPerPrincipal, maxEventStreamsTotal)
	if !admitted {
		a.Metrics.StreamRejected()
		w.Header().Set("Retry-After", "30")
		http.Error(w, "too many open event streams; close other dashboard tabs", http.StatusTooManyRequests)
		return
	}
	defer release()
	a.Metrics.StreamOpened()
	defer a.Metrics.StreamClosed()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	visible := func(job Job) bool {
		if a.Auth.IsAdministrator(r) {
			return true
		}
		return a.Accounts != nil && a.Accounts.OwnsSite(a.Auth.UsernameForRequest(r), job.User)
	}
	// The timeout middleware leaves this stream without a context deadline.
	// Each write gets its own deadline instead, which both detects a dead
	// peer and lifts the server-wide WriteTimeout that would otherwise kill a
	// healthy stream. Every heartbeat re-checks the credential, and the
	// stream rotates after a jittered lifetime so clients reconnect without
	// arriving in lockstep after a restart.
	timeouts := httputil.DefaultTimeouts()
	lifetime := timeouts.StreamLifetime - rand.N(timeouts.StreamLifetime/6)
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(lifetime + timeouts.StreamWrite)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		http.Error(w, "event streaming is unavailable", http.StatusInternalServerError)
		return
	}
	write := func(payload string) bool {
		if err := controller.SetWriteDeadline(time.Now().Add(timeouts.StreamWrite)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		if _, err := io.WriteString(w, payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	send := func(event string, value any) bool {
		data, err := json.Marshal(value)
		if err != nil {
			return false
		}
		return write(fmt.Sprintf("event: %s\ndata: %s\n\n", event, data))
	}

	listVisibleJobs := func() ([]Job, error) {
		if a.Auth.IsAdministrator(r) {
			return a.Jobs.ListSummariesWithError(100)
		}
		if a.Accounts == nil {
			return nil, errors.New("tenant ownership state is unavailable")
		}
		sites, err := a.Accounts.GetSitesWithError(a.Auth.UsernameForRequest(r))
		if err != nil {
			return nil, err
		}
		return a.Jobs.ListForOwnersSummaries(100, sites)
	}
	jobs, err := listVisibleJobs()
	if err != nil {
		http.Error(w, "job history is temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	updates, unsubscribe := a.Jobs.Subscribe()
	defer unsubscribe()
	if !send("snapshot", map[string]any{"jobs": jobs, "time": time.Now().UTC()}) {
		return
	}
	heartbeat := time.NewTicker(jobEventsHeartbeat)
	defer heartbeat.Stop()
	rotate := time.NewTimer(lifetime)
	defer rotate.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-rotate.C:
			return
		case event, open := <-updates:
			if !open {
				return
			}
			if visible(event.Job) && !send("job", event.Job) {
				return
			}
		case <-heartbeat.C:
			if !a.Auth.StillAuthenticated(r) {
				return
			}
			// Job mutations may be performed by the separately installed worker
			// process, whose in-memory subscribers are unrelated to this panel.
			// Reconcile an authorization-scoped durable snapshot on every heartbeat.
			updated, err := listVisibleJobs()
			if err != nil {
				if !send("degraded", map[string]string{"error": "job history is temporarily unavailable"}) {
					return
				}
			} else if !send("snapshot", map[string]any{"jobs": updated, "time": time.Now().UTC()}) {
				return
			}
			if !write(": keep-alive\n\n") {
				return
			}
		}
	}
}
