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
// The observation that sees the contradiction (a diagnostic request or the
// periodic sweep) withdraws the confirmation at once, before it returns, by
// a compare-and-swap in the route store: it clears the confirmation only
// while it is exactly the one observed (same time and evidence), so a newer
// confirmation is never cleared. Nothing is held in memory between the
// observation and the withdrawal, so a restart, crash or upgrade cannot
// lose it, and no later request can see the contradicted confirmation as
// valid. The confirmation endpoint saves through the same route-store lock,
// so the site lock is not needed and one busy site never delays another
// site's withdrawal.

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

// errVisitorConfirmationReplaced means the confirmation a contradiction
// names is no longer the stored one; the stored one is left alone.
var errVisitorConfirmationReplaced = errors.New("visitor confirmation was replaced")

const (
	// visitorConfirmationSweepInterval is how often every live confirmation
	// is observed again, besides the observations diagnostic requests make.
	visitorConfirmationSweepInterval = 15 * time.Minute
	// visitorConfirmationSweepWorkers bounds concurrent observations. Each
	// can take up to three seconds of DNS and two of certificate
	// inspection, so 500 confirmed domains need at most about 2.6 minutes.
	visitorConfirmationSweepWorkers = 8
	// visitorWithdrawalAttempts bounds retries of a withdrawal that lost a
	// race with another process writing the same route row.
	visitorWithdrawalAttempts = 3
)

// runVisitorConfirmationReconciler sweeps every live confirmation on an
// interval until ctx ends.
func (a *App) runVisitorConfirmationReconciler(ctx context.Context) {
	ticker := time.NewTicker(visitorConfirmationSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.sweepVisitorConfirmations(ctx)
		}
	}
}

// sweepVisitorConfirmations observes every live confirmation (not yet
// expired) with bounded concurrency; each observation withdraws the
// confirmation it contradicts. It returns the routes withdrawn.
func (a *App) sweepVisitorConfirmations(ctx context.Context) []string {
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
	var withdrawn []string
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
				if a.observeDomainConnection(ctx, route, mode).Withdrawn {
					mu.Lock()
					withdrawn = append(withdrawn, route.Name)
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
	return withdrawn
}

// enforceVisitorContradiction withdraws the confirmation c names and
// reports whether it did. A confirmation already replaced or a route no
// longer connected is not an error; a persistence failure is recorded and
// counted, and the next observation of the route tries again.
func (a *App) enforceVisitorContradiction(ctx context.Context, c visitorContradiction) bool {
	err := a.withdrawVisitorConfirmation(ctx, c)
	switch {
	case err == nil:
		return true
	case errors.Is(err, errVisitorConfirmationReplaced), errors.Is(err, errRouteNotConnected):
	default:
		a.Metrics.VisitorWithdrawalFailed()
		log.Printf("withdraw contradicted visitor confirmation for route %s: %v", c.Route, err)
	}
	return false
}

// withdrawVisitorConfirmation clears the confirmation c names, and only if
// it is still exactly that confirmation. It does not observe again.
func (a *App) withdrawVisitorConfirmation(ctx context.Context, c visitorContradiction) error {
	if a.Routes == nil {
		return errRouteNotConnected
	}
	var err error
	for attempt := 0; attempt < visitorWithdrawalAttempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, err = a.Routes.updateSettings(c.Route, c.Site, c.Domain, func(current *RouteDesired) error {
			if !current.VisitorAccessVerifiedAt.Equal(c.VerifiedAt) || current.VisitorAccessEvidence != c.ConfirmedEvidence {
				return errVisitorConfirmationReplaced
			}
			current.VisitorAccessVerifiedAt = time.Time{}
			current.VisitorAccessEvidence = ""
			return nil
		})
		// Another process changed the row: the store reloaded it; retry
		// the compare-and-swap against the reloaded confirmation.
		if !errors.Is(err, errControlPlaneStateRefreshed) {
			break
		}
	}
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
