package stepanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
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
//
// The withdrawal runs under its own bounded context, not the request's, so
// a browser that disconnects does not abandon it. If it still cannot be
// saved (a control-plane database outage, exhausted retries), the
// contradiction is held as pending: in memory, and in a spool file under
// the recovery root, which does not depend on the control-plane database.
// While a pending contradiction names the stored confirmation, every
// observation treats that confirmation as withdrawn (fail closed), even
// after a restart or a DNS rollback. The pending withdrawal is retried on
// every observation of the route and every visitorWithdrawalRetryInterval,
// and dropped once it is saved or once the stored confirmation is a
// different (newer) one.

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
	// visitorWithdrawalTimeout bounds one withdrawal, independently of the
	// request or sweep that observed the contradiction.
	visitorWithdrawalTimeout = 10 * time.Second
	// visitorWithdrawalRetryInterval is how often pending withdrawals are
	// retried between observations.
	visitorWithdrawalRetryInterval = time.Minute
	// visitorWithdrawalSpoolDir, under the recovery root, holds one file
	// per route whose withdrawal is pending.
	visitorWithdrawalSpoolDir = "visitor-withdrawal-spool"
)

// visitorWithdrawalLedger holds the pending withdrawals by route name. The
// zero value is ready to use.
type visitorWithdrawalLedger struct {
	mu      sync.Mutex
	pending map[string]visitorContradiction
}

// names reports whether c withdraws exactly route's stored confirmation.
func (c visitorContradiction) names(route RouteDesired) bool {
	return !route.VisitorAccessVerifiedAt.IsZero() && route.VisitorAccessVerifiedAt.Equal(c.VerifiedAt) && route.VisitorAccessEvidence == c.ConfirmedEvidence
}

// pendingVisitorWithdrawal returns the pending contradiction of route's
// stored confirmation, if there is one.
func (a *App) pendingVisitorWithdrawal(route RouteDesired) (visitorContradiction, bool) {
	a.visitorPending.mu.Lock()
	defer a.visitorPending.mu.Unlock()
	c, ok := a.visitorPending.pending[route.Name]
	if !ok || !c.names(route) {
		return visitorContradiction{}, false
	}
	return c, true
}

func visitorWithdrawalSpoolPath(recoveryRoot, route string) (string, error) {
	if recoveryRoot == "" {
		return "", errors.New("no recovery root is configured")
	}
	dir, err := safePath(recoveryRoot, visitorWithdrawalSpoolDir)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(route))
	return safePath(dir, hex.EncodeToString(sum[:16])+".json")
}

// holdVisitorWithdrawal records c as pending, in memory first (so this
// process fails closed even if the spool cannot be written) and then in
// the spool (so a restart does too).
func (a *App) holdVisitorWithdrawal(c visitorContradiction) {
	a.visitorPending.mu.Lock()
	if a.visitorPending.pending == nil {
		a.visitorPending.pending = map[string]visitorContradiction{}
	}
	a.visitorPending.pending[c.Route] = c
	count := len(a.visitorPending.pending)
	a.visitorPending.mu.Unlock()
	a.Metrics.SetVisitorWithdrawalsPending(count)
	path, err := visitorWithdrawalSpoolPath(a.Config.RecoveryRoot, c.Route)
	if err == nil {
		var data []byte
		if data, err = json.Marshal(c); err == nil {
			err = writeAtomic(path, data, 0600)
		}
	}
	if err != nil {
		a.observeStateError(state.NewPersistenceError("visitor_withdrawal_spool", err, "a contradicted visitor confirmation for "+c.Route+" is held as withdrawn only until this process restarts"))
	}
}

// releaseVisitorWithdrawal drops the pending withdrawal of route, if it is
// the one given (a newer contradiction held meanwhile stays).
func (a *App) releaseVisitorWithdrawal(c visitorContradiction) {
	a.visitorPending.mu.Lock()
	held, ok := a.visitorPending.pending[c.Route]
	if !ok || !held.VerifiedAt.Equal(c.VerifiedAt) || held.ConfirmedEvidence != c.ConfirmedEvidence {
		a.visitorPending.mu.Unlock()
		return
	}
	delete(a.visitorPending.pending, c.Route)
	count := len(a.visitorPending.pending)
	a.visitorPending.mu.Unlock()
	a.Metrics.SetVisitorWithdrawalsPending(count)
	path, err := visitorWithdrawalSpoolPath(a.Config.RecoveryRoot, c.Route)
	if err == nil {
		err = os.Remove(path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// A spool file left behind is harmless: after a restart it no
		// longer names the stored confirmation and is dropped then.
		log.Printf("remove pending visitor withdrawal for route %s: %v", c.Route, err)
	}
}

// loadPendingVisitorWithdrawals reads the spool into memory at startup and
// returns how many withdrawals are pending. An unreadable record is
// reported but does not stop the others from loading.
func (a *App) loadPendingVisitorWithdrawals() (int, error) {
	if a.Config.RecoveryRoot == "" {
		return 0, nil
	}
	dir, err := safePath(a.Config.RecoveryRoot, visitorWithdrawalSpoolDir)
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read visitor withdrawal spool: %w", err)
	}
	var failures []error
	a.visitorPending.mu.Lock()
	if a.visitorPending.pending == nil {
		a.visitorPending.pending = map[string]visitorContradiction{}
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path, err := safePath(dir, entry.Name())
		if err != nil {
			failures = append(failures, err)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			failures = append(failures, fmt.Errorf("read %s: %w", entry.Name(), err))
			continue
		}
		var c visitorContradiction
		if err := json.Unmarshal(data, &c); err != nil || c.Route == "" {
			failures = append(failures, fmt.Errorf("parse %s: invalid pending withdrawal", entry.Name()))
			continue
		}
		a.visitorPending.pending[c.Route] = c
	}
	count := len(a.visitorPending.pending)
	a.visitorPending.mu.Unlock()
	a.Metrics.SetVisitorWithdrawalsPending(count)
	return count, errors.Join(failures...)
}

// retryPendingVisitorWithdrawals tries every pending withdrawal again; one
// whose confirmation was replaced or whose route is gone is dropped.
func (a *App) retryPendingVisitorWithdrawals(ctx context.Context) {
	a.visitorPending.mu.Lock()
	held := make([]visitorContradiction, 0, len(a.visitorPending.pending))
	for _, c := range a.visitorPending.pending {
		held = append(held, c)
	}
	a.visitorPending.mu.Unlock()
	for _, c := range held {
		if ctx.Err() != nil {
			return
		}
		a.enforceVisitorContradiction(ctx, c)
	}
}

// runVisitorConfirmationReconciler sweeps every live confirmation on an
// interval, and retries pending withdrawals more often, until ctx ends.
func (a *App) runVisitorConfirmationReconciler(ctx context.Context) {
	sweep := time.NewTicker(visitorConfirmationSweepInterval)
	defer sweep.Stop()
	retry := time.NewTicker(visitorWithdrawalRetryInterval)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			a.sweepVisitorConfirmations(ctx)
		case <-retry.C:
			a.retryPendingVisitorWithdrawals(ctx)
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
// reports whether it did. It runs under its own bounded context, so the
// caller's cancellation does not abandon it. A confirmation already
// replaced or a route no longer connected is not an error, and drops any
// pending withdrawal of it; a persistence failure is counted and the
// contradiction is held as pending, so the confirmation stays withdrawn.
func (a *App) enforceVisitorContradiction(ctx context.Context, c visitorContradiction) bool {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), visitorWithdrawalTimeout)
	defer cancel()
	err := a.withdrawVisitorConfirmation(writeCtx, c)
	switch {
	case err == nil:
		a.releaseVisitorWithdrawal(c)
		return true
	case errors.Is(err, errVisitorConfirmationReplaced), errors.Is(err, errRouteNotConnected):
		a.releaseVisitorWithdrawal(c)
	default:
		a.Metrics.VisitorWithdrawalFailed()
		log.Printf("withdraw contradicted visitor confirmation for route %s: %v; holding it as withdrawn", c.Route, err)
		a.holdVisitorWithdrawal(c)
	}
	return false
}

// saveVisitorWithdrawal applies a withdrawal to the route store. Tests
// replace it to inject persistence failures.
var saveVisitorWithdrawal = func(a *App, c visitorContradiction, mutate func(*RouteDesired) error) error {
	_, err := a.Routes.updateSettings(c.Route, c.Site, c.Domain, mutate)
	return err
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
		err = saveVisitorWithdrawal(a, c, func(current *RouteDesired) error {
			if !c.names(*current) {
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
