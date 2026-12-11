package stepanel

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/cyberducttape/StePanel/internal/state"
)

// Visitor-confirmation reconciliation. A browser confirmation that current
// evidence contradicts is withdrawn durably, so it never revives when a
// temporary DNS or certificate change is reversed.
//
// Contradictions come from two places: a diagnostic GET (which writes
// nothing itself) and a periodic sweep. Either one records an immutable
// visitorContradiction naming the exact confirmation it contradicts; a
// separate worker withdraws that confirmation by compare-and-swap, without
// observing again, so the contradiction need not still hold when the work
// is processed. Sweeps never delay withdrawals.

// visitorContradiction is one observed contradiction of one confirmation.
type visitorContradiction struct {
	Route, Site, Domain string
	// VerifiedAt and ConfirmedEvidence identify the confirmation; a newer
	// confirmation of the same route is never withdrawn by this record.
	VerifiedAt        time.Time
	ConfirmedEvidence string
	ObservedEvidence  string
	ObservedAt        time.Time
	Reason            string
}

func (c visitorContradiction) key() string {
	return c.Route + "\x00" + c.VerifiedAt.UTC().Format(time.RFC3339Nano) + "\x00" + c.ConfirmedEvidence
}

// maxPendingVisitorContradictions bounds the queue. Entries are keyed by
// route and confirmation, so the queue holds at most one per confirmed
// route; the bound only guards memory against a pathological route count.
const maxPendingVisitorContradictions = 10000

// visitorContradictionQueue deduplicates pending contradictions by the
// confirmation they contradict; the first observation is kept.
type visitorContradictionQueue struct {
	mu      sync.Mutex
	pending map[string]visitorContradiction
	wake    chan struct{}
	metrics *Metrics
}

func newVisitorContradictionQueue(metrics *Metrics) *visitorContradictionQueue {
	return &visitorContradictionQueue{pending: map[string]visitorContradiction{}, wake: make(chan struct{}, 1), metrics: metrics}
}

// add queues c unless the same confirmation is already queued. It reports
// false only when the queue is full; the drop is counted, never silent.
func (q *visitorContradictionQueue) add(c visitorContradiction) bool {
	q.mu.Lock()
	key := c.key()
	if _, queued := q.pending[key]; !queued {
		if len(q.pending) >= maxPendingVisitorContradictions {
			q.mu.Unlock()
			q.metrics.VisitorContradictionDropped()
			log.Printf("visitor confirmation review queue is full; dropped the contradiction for route %s", c.Route)
			return false
		}
		q.pending[key] = c
	}
	q.metrics.SetVisitorContradictionsPending(len(q.pending))
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *visitorContradictionQueue) drain() []visitorContradiction {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := make([]visitorContradiction, 0, len(q.pending))
	for key, item := range q.pending {
		items = append(items, item)
		delete(q.pending, key)
	}
	q.metrics.SetVisitorContradictionsPending(0)
	return items
}

// reportVisitorContradiction queues c for withdrawal. Diagnostic requests
// call it; it never blocks and never writes the route.
func (a *App) reportVisitorContradiction(c visitorContradiction) {
	if a.visitorContradictions == nil {
		return
	}
	a.visitorContradictions.add(c)
}

// errVisitorConfirmationReplaced means the confirmation a contradiction
// names is no longer the stored one; the stored one is left alone.
var errVisitorConfirmationReplaced = errors.New("visitor confirmation was replaced")

const (
	// visitorConfirmationSweepInterval is how often every live confirmation
	// is observed again, besides contradictions diagnostic requests report.
	visitorConfirmationSweepInterval = 15 * time.Minute
	// visitorContradictionRetryPause spaces withdrawal runs, so a
	// contradiction re-queued after a lock or persistence failure is retried
	// shortly rather than in a tight loop.
	visitorContradictionRetryPause = 5 * time.Second
	// visitorConfirmationSweepWorkers bounds concurrent observations. Each
	// can take up to three seconds of DNS and two of certificate
	// inspection, so 500 confirmed domains need at most about 2.6 minutes.
	visitorConfirmationSweepWorkers = 8
)

// runVisitorConfirmationReconciler starts the withdrawal worker and the
// periodic sweep; it returns when ctx ends.
func (a *App) runVisitorConfirmationReconciler(ctx context.Context) {
	if a.visitorContradictions == nil {
		return
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-a.visitorContradictions.wake:
				a.processVisitorContradictions(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(visitorContradictionRetryPause):
			}
		}
	}()
	ticker := time.NewTicker(visitorConfirmationSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-ticker.C:
			for _, contradiction := range a.sweepVisitorConfirmations(ctx) {
				a.reportVisitorContradiction(contradiction)
			}
		}
	}
}

// sweepVisitorConfirmations observes every live confirmation (not yet
// expired) with bounded concurrency and returns the contradictions found.
// It never writes.
func (a *App) sweepVisitorConfirmations(ctx context.Context) []visitorContradiction {
	if a.Routes == nil {
		return nil
	}
	started := time.Now()
	var candidates []RouteDesired
	for _, route := range a.Routes.list() {
		if !route.VisitorAccessVerifiedAt.IsZero() && started.Sub(route.VisitorAccessVerifiedAt) < visitorConfirmationLifetime {
			candidates = append(candidates, route)
		}
	}
	work := make(chan RouteDesired)
	var mu sync.Mutex
	var found []visitorContradiction
	var wg sync.WaitGroup
	for i := 0; i < visitorConfirmationSweepWorkers && i < len(candidates); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for route := range work {
				mode := route.NetworkMode
				if mode == "" {
					mode = domainNetworkDirect
				}
				if observed := a.observeDomainConnection(ctx, route, mode); observed.contradiction != nil {
					mu.Lock()
					found = append(found, *observed.contradiction)
					mu.Unlock()
				}
			}
		}()
	}
	for _, route := range candidates {
		if ctx.Err() != nil {
			break
		}
		work <- route
	}
	close(work)
	wg.Wait()
	a.Metrics.ObserveVisitorConfirmationSweep(len(candidates), time.Since(started))
	return found
}

// processVisitorContradictions withdraws every queued contradiction's
// confirmation and returns the routes whose confirmation was withdrawn.
func (a *App) processVisitorContradictions(ctx context.Context) []string {
	if a.visitorContradictions == nil {
		return nil
	}
	var withdrawn []string
	for _, contradiction := range a.visitorContradictions.drain() {
		if ctx.Err() != nil {
			// Not processed: keep it for the next run.
			a.visitorContradictions.add(contradiction)
			continue
		}
		err := a.withdrawVisitorConfirmation(ctx, contradiction)
		switch {
		case err == nil:
			withdrawn = append(withdrawn, contradiction.Route)
		case errors.Is(err, errVisitorConfirmationReplaced), errors.Is(err, errRouteNotConnected):
		default:
			log.Printf("withdraw contradicted visitor confirmation for route %s: %v", contradiction.Route, err)
			// A lock or persistence failure: retry on the next wake-up.
			a.visitorContradictions.add(contradiction)
		}
	}
	return withdrawn
}

// withdrawVisitorConfirmation clears the confirmation c names, under the
// same site lock as the confirmation endpoint, and only if it is still
// exactly that confirmation. It does not observe again.
func (a *App) withdrawVisitorConfirmation(ctx context.Context, c visitorContradiction) error {
	lockCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, release, err := a.acquireSiteMutationLocksContext(lockCtx, c.Site, "domain-connection:"+c.Route)
	if err != nil {
		return fmt.Errorf("lock site: %w", err)
	}
	defer release()
	_, err = a.Routes.updateSettings(c.Route, c.Site, c.Domain, func(current *RouteDesired) error {
		if !current.VisitorAccessVerifiedAt.Equal(c.VerifiedAt) || current.VisitorAccessEvidence != c.ConfirmedEvidence {
			return errVisitorConfirmationReplaced
		}
		current.VisitorAccessVerifiedAt = time.Time{}
		current.VisitorAccessEvidence = ""
		return nil
	})
	if err != nil {
		if !errors.Is(err, errVisitorConfirmationReplaced) && !errors.Is(err, errRouteNotConnected) {
			a.observeStateError(state.NewPersistenceError("save_route", err, "failed to withdraw a contradicted visitor confirmation for "+c.Route))
		}
		return err
	}
	a.Metrics.VisitorConfirmationWithdrawn()
	TelemetryAudit(a.Config.AuditLog, "system", "domain.visitor_access.withdrawn", c.Route,
		fmt.Sprintf("site=%s domain=%s confirmed_evidence=%s observed_evidence=%s observed_at=%s reason=%q",
			c.Site, c.Domain, c.ConfirmedEvidence, c.ObservedEvidence, c.ObservedAt.UTC().Format(time.RFC3339), c.Reason))
	return nil
}
