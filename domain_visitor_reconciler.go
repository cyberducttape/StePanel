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
// confirmation is never cleared, and no later request can see the
// contradicted confirmation as valid. The confirmation endpoint saves through the same route-store lock,
// so the site lock is not needed and one busy site never delays another
// site's withdrawal.
//
// The withdrawal runs under its own bounded context, not the request's, so
// a browser that disconnects does not abandon it. Before the route store
// is written, the contradiction is held as pending: in memory, and in a
// spool file under the recovery root, which does not depend on the
// control-plane database. So a crash between the observation and the save
// leaves it held, and a save that fails (a control-plane database outage,
// exhausted retries) keeps it held. While a pending contradiction names
// the stored confirmation, every observation treats that confirmation as
// withdrawn (fail closed), even after a restart or a DNS rollback. A spool
// record that cannot be read at startup withdraws its route's stored
// confirmation. A pending withdrawal is retried by its own worker with
// backoff, and by observations of the route once its backoff has passed,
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
	// visitorWithdrawalRetryInterval is the first retry delay of a failed
	// withdrawal; it doubles on every failure up to
	// visitorWithdrawalMaxBackoff.
	visitorWithdrawalRetryInterval = time.Minute
	visitorWithdrawalMaxBackoff    = 15 * time.Minute
	// visitorWithdrawalRetryTick is how often due retries are looked for.
	visitorWithdrawalRetryTick = 15 * time.Second
	// visitorWithdrawalRetryWorkers bounds concurrent retries. Each takes
	// at most visitorWithdrawalTimeout, so 500 routes pending through a
	// database outage are tried in about ten and a half minutes, within
	// the backoff they have reached by then.
	visitorWithdrawalRetryWorkers = 8
	// visitorWithdrawalSpoolDir, under the recovery root, holds one file
	// per route whose withdrawal is pending.
	visitorWithdrawalSpoolDir = "visitor-withdrawal-spool"
)

// visitorWithdrawalTimeout bounds one withdrawal, independently of the
// request or sweep that observed the contradiction. Tests shorten it.
var visitorWithdrawalTimeout = 10 * time.Second

// visitorWithdrawalLedger holds the pending withdrawals by route name. The
// zero value is ready to use.
//
// mu guards the maps and is never held across file I/O. Every change to
// one route's record (memory and spool together) runs under that route's
// lock, so a release of an old record can never remove the spool file of a
// newer one written meanwhile.
type visitorWithdrawalLedger struct {
	mu      sync.Mutex
	pending map[string]*pendingVisitorWithdrawal
	routes  map[string]*visitorRouteLock
}

// pendingVisitorWithdrawal is one held contradiction and its retry state.
type pendingVisitorWithdrawal struct {
	c visitorContradiction
	// heldAt is when this process (or, after a restart, the load) first
	// held it; the oldest is exported as a metric.
	heldAt time.Time
	// durable is whether the spool holds it; a record held only in memory
	// is written again on every retry.
	durable     bool
	attempts    int
	nextAttempt time.Time
}

type visitorRouteLock struct {
	mu   sync.Mutex
	refs int
}

// lockRoute serializes the ledger operations of one route and returns the
// unlock function.
func (l *visitorWithdrawalLedger) lockRoute(route string) func() {
	l.mu.Lock()
	if l.routes == nil {
		l.routes = map[string]*visitorRouteLock{}
	}
	lock := l.routes[route]
	if lock == nil {
		lock = &visitorRouteLock{}
		l.routes[route] = lock
	}
	lock.refs++
	l.mu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		l.mu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(l.routes, route)
		}
		l.mu.Unlock()
	}
}

// names reports whether c withdraws exactly route's stored confirmation.
func (c visitorContradiction) names(route RouteDesired) bool {
	return !route.VisitorAccessVerifiedAt.IsZero() && route.VisitorAccessVerifiedAt.Equal(c.VerifiedAt) && route.VisitorAccessEvidence == c.ConfirmedEvidence
}

// sameConfirmation reports whether c and other withdraw the same
// confirmation.
func (c visitorContradiction) sameConfirmation(other visitorContradiction) bool {
	return c.Route == other.Route && c.VerifiedAt.Equal(other.VerifiedAt) && c.ConfirmedEvidence == other.ConfirmedEvidence
}

// pendingVisitorWithdrawal returns the pending contradiction of route's
// stored confirmation, if there is one, and whether a retry is due.
func (a *App) pendingVisitorWithdrawal(route RouteDesired) (visitorContradiction, bool, bool) {
	a.visitorPending.mu.Lock()
	defer a.visitorPending.mu.Unlock()
	held, ok := a.visitorPending.pending[route.Name]
	if !ok || !held.c.names(route) {
		return visitorContradiction{}, false, false
	}
	return held.c, true, !time.Now().Before(held.nextAttempt)
}

func visitorWithdrawalSpoolPath(recoveryRoot, route string) (string, error) {
	if recoveryRoot == "" {
		return "", errors.New("no recovery root is configured")
	}
	dir, err := safePath(recoveryRoot, visitorWithdrawalSpoolDir)
	if err != nil {
		return "", err
	}
	return safePath(dir, visitorWithdrawalSpoolName(route))
}

func visitorWithdrawalSpoolName(route string) string {
	sum := sha256.Sum256([]byte(route))
	return hex.EncodeToString(sum[:16]) + ".json"
}

// publishVisitorWithdrawalMetrics exports the pending count and when the
// oldest pending withdrawal was first held. Caller holds the ledger mutex.
func (a *App) publishVisitorWithdrawalMetricsLocked() {
	var oldest time.Time
	for _, held := range a.visitorPending.pending {
		if oldest.IsZero() || held.heldAt.Before(oldest) {
			oldest = held.heldAt
		}
	}
	a.Metrics.SetVisitorWithdrawalsPending(len(a.visitorPending.pending), oldest)
}

// holdVisitorWithdrawal records c as pending: in memory first (so this
// process fails closed even if the spool cannot be written) and then in
// the spool (so a restart does too). It is called before the withdrawal is
// attempted, so a crash between observing the contradiction and saving
// the withdrawal still leaves it held. A record for a newer confirmation
// of the route is never replaced by one for an older confirmation, and a
// record for the same confirmation keeps its first observation. It
// reports whether the record is durable.
func (a *App) holdVisitorWithdrawal(c visitorContradiction) bool {
	unlock := a.visitorPending.lockRoute(c.Route)
	defer unlock()
	a.visitorPending.mu.Lock()
	if a.visitorPending.pending == nil {
		a.visitorPending.pending = map[string]*pendingVisitorWithdrawal{}
	}
	held := a.visitorPending.pending[c.Route]
	switch {
	case held != nil && held.c.sameConfirmation(c):
		if held.durable {
			a.visitorPending.mu.Unlock()
			return true
		}
		c = held.c
	case held != nil && held.c.VerifiedAt.After(c.VerifiedAt):
		// Held for a newer confirmation: this older contradiction no
		// longer names the stored confirmation.
		durable := held.durable
		a.visitorPending.mu.Unlock()
		return durable
	default:
		held = &pendingVisitorWithdrawal{c: c, heldAt: time.Now().UTC()}
		a.visitorPending.pending[c.Route] = held
		a.publishVisitorWithdrawalMetricsLocked()
	}
	a.visitorPending.mu.Unlock()
	err := a.writeVisitorWithdrawalSpool(c)
	a.visitorPending.mu.Lock()
	if current := a.visitorPending.pending[c.Route]; current == held {
		held.durable = err == nil
	}
	a.visitorPending.mu.Unlock()
	if err != nil {
		a.Metrics.VisitorWithdrawalSpoolFailed()
		a.observeStateError(state.NewPersistenceError("visitor_withdrawal_spool", err, "a contradicted visitor confirmation for "+c.Route+" is held as withdrawn in memory only until its withdrawal is saved or the spool can be written"))
		return false
	}
	return true
}

// visitorWithdrawalSpoolHook runs before every spool write ("write") and
// removal ("remove"). Tests replace it to interleave ledger operations.
var visitorWithdrawalSpoolHook = func(op string) {}
var writeVisitorWithdrawalRecord = writeAtomic

func (a *App) writeVisitorWithdrawalSpool(c visitorContradiction) error {
	visitorWithdrawalSpoolHook("write")
	path, err := visitorWithdrawalSpoolPath(a.Config.RecoveryRoot, c.Route)
	if err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeVisitorWithdrawalRecord(path, data, 0600)
}

// releaseVisitorWithdrawal drops the pending withdrawal of c's
// confirmation, from memory and the spool, if it is the one held (a record
// for another confirmation held meanwhile stays, file included).
func (a *App) releaseVisitorWithdrawal(c visitorContradiction) {
	unlock := a.visitorPending.lockRoute(c.Route)
	defer unlock()
	a.visitorPending.mu.Lock()
	held, ok := a.visitorPending.pending[c.Route]
	if !ok || !held.c.sameConfirmation(c) {
		a.visitorPending.mu.Unlock()
		return
	}
	delete(a.visitorPending.pending, c.Route)
	a.publishVisitorWithdrawalMetricsLocked()
	a.visitorPending.mu.Unlock()
	visitorWithdrawalSpoolHook("remove")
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

// deferVisitorWithdrawal schedules the next retry of c after a failed
// attempt, backing off from visitorWithdrawalRetryInterval to
// visitorWithdrawalMaxBackoff.
func (a *App) deferVisitorWithdrawal(c visitorContradiction) {
	a.visitorPending.mu.Lock()
	defer a.visitorPending.mu.Unlock()
	held, ok := a.visitorPending.pending[c.Route]
	if !ok || !held.c.sameConfirmation(c) {
		return
	}
	held.attempts++
	delay := visitorWithdrawalRetryInterval
	for i := 1; i < held.attempts && delay < visitorWithdrawalMaxBackoff; i++ {
		delay *= 2
	}
	held.nextAttempt = time.Now().Add(min(delay, visitorWithdrawalMaxBackoff))
}

// loadPendingVisitorWithdrawals reads the spool into memory at startup and
// returns how many withdrawals are pending. Recovery is conservative: a
// record that cannot be read or parsed is matched to its route by file
// name, and that route's stored confirmation is held as withdrawn, since
// the unreadable record may have withdrawn it. Such failures are returned
// (they make startup report degraded state) without stopping the others.
func (a *App) loadPendingVisitorWithdrawals() (int, error) {
	if a.Config.RecoveryRoot == "" {
		return 0, nil
	}
	dir, err := safePath(a.Config.RecoveryRoot, visitorWithdrawalSpoolDir)
	var entries []os.DirEntry
	if err == nil {
		entries, err = os.ReadDir(dir)
	}
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		// Missing access to the whole ledger is broader than an unreadable
		// record: any persisted confirmation may have been withdrawn.
		now := time.Now().UTC()
		a.visitorPending.mu.Lock()
		if a.visitorPending.pending == nil {
			a.visitorPending.pending = map[string]*pendingVisitorWithdrawal{}
		}
		if a.Routes != nil {
			for _, route := range a.Routes.list() {
				if route.VisitorAccessVerifiedAt.IsZero() {
					continue
				}
				c := visitorContradiction{Route: route.Name, Site: route.Site, Domain: route.Domain, VerifiedAt: route.VisitorAccessVerifiedAt, ConfirmedEvidence: route.VisitorAccessEvidence, ObservedAt: now, Reason: "the withdrawal ledger could not be inspected after restart, so this confirmation cannot be trusted."}
				a.visitorPending.pending[c.Route] = &pendingVisitorWithdrawal{c: c, heldAt: now}
			}
		}
		a.publishVisitorWithdrawalMetricsLocked()
		count := len(a.visitorPending.pending)
		a.visitorPending.mu.Unlock()
		return count, fmt.Errorf("read visitor withdrawal spool: %w", err)
	}
	var routesByFile map[string]RouteDesired
	routeForFile := func(name string) (RouteDesired, bool) {
		if routesByFile == nil && a.Routes != nil {
			routesByFile = map[string]RouteDesired{}
			for _, route := range a.Routes.list() {
				routesByFile[visitorWithdrawalSpoolName(route.Name)] = route
			}
		}
		route, ok := routesByFile[name]
		return route, ok
	}
	var failures []error
	now := time.Now().UTC()
	var unreadable []visitorContradiction
	a.visitorPending.mu.Lock()
	if a.visitorPending.pending == nil {
		a.visitorPending.pending = map[string]*pendingVisitorWithdrawal{}
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		var c visitorContradiction
		var readErr error
		if !entry.Type().IsRegular() {
			readErr = errors.New("not a regular file")
		} else if path, err := safePath(dir, entry.Name()); err != nil {
			readErr = err
		} else if data, err := os.ReadFile(path); err != nil {
			readErr = err
		} else if err := json.Unmarshal(data, &c); err != nil || c.Route == "" || visitorWithdrawalSpoolName(c.Route) != entry.Name() {
			readErr = errors.New("invalid pending withdrawal")
		}
		if readErr == nil {
			a.visitorPending.pending[c.Route] = &pendingVisitorWithdrawal{c: c, heldAt: now, durable: true}
			continue
		}
		failures = append(failures, fmt.Errorf("pending withdrawal %s: %w", entry.Name(), readErr))
		route, ok := routeForFile(entry.Name())
		if !ok || route.VisitorAccessVerifiedAt.IsZero() {
			// No route, or no confirmation, for it to withdraw.
			continue
		}
		c = visitorContradiction{
			Route: route.Name, Site: route.Site, Domain: route.Domain,
			VerifiedAt: route.VisitorAccessVerifiedAt, ConfirmedEvidence: route.VisitorAccessEvidence,
			ObservedAt: now, Reason: "a record of an earlier contradiction of it could not be read after a restart, so it is not trusted.",
		}
		a.visitorPending.pending[c.Route] = &pendingVisitorWithdrawal{c: c, heldAt: now}
		unreadable = append(unreadable, c)
	}
	a.publishVisitorWithdrawalMetricsLocked()
	count := len(a.visitorPending.pending)
	a.visitorPending.mu.Unlock()
	for _, c := range unreadable {
		// Replace the unreadable record with a readable one.
		if err := a.writeVisitorWithdrawalSpool(c); err != nil {
			failures = append(failures, fmt.Errorf("rewrite pending withdrawal for %s: %w", c.Route, err))
		} else {
			a.visitorPending.mu.Lock()
			if held := a.visitorPending.pending[c.Route]; held != nil && held.c.sameConfirmation(c) {
				held.durable = true
			}
			a.visitorPending.mu.Unlock()
		}
	}
	return count, errors.Join(failures...)
}

// retryPendingVisitorWithdrawals tries every pending withdrawal again now;
// one whose confirmation was replaced or whose route is gone is dropped.
func (a *App) retryPendingVisitorWithdrawals(ctx context.Context) {
	a.retryVisitorWithdrawals(ctx, false)
}

// retryVisitorWithdrawals tries the pending withdrawals again (only those
// whose backoff has passed when onlyDue), at most
// visitorWithdrawalRetryWorkers at a time.
func (a *App) retryVisitorWithdrawals(ctx context.Context, onlyDue bool) {
	now := time.Now()
	a.visitorPending.mu.Lock()
	held := make([]visitorContradiction, 0, len(a.visitorPending.pending))
	for _, p := range a.visitorPending.pending {
		if !onlyDue || !now.Before(p.nextAttempt) {
			held = append(held, p.c)
		}
	}
	a.visitorPending.mu.Unlock()
	work := make(chan visitorContradiction)
	var wg sync.WaitGroup
	for i := 0; i < visitorWithdrawalRetryWorkers && i < len(held); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range work {
				a.enforceVisitorContradiction(ctx, c)
			}
		}()
	}
	for _, c := range held {
		if ctx.Err() != nil {
			break
		}
		work <- c
	}
	close(work)
	wg.Wait()
}

// runVisitorWithdrawalRetries retries due pending withdrawals until ctx
// ends. It runs apart from the sweep, so a long sweep never delays it.
func (a *App) runVisitorWithdrawalRetries(ctx context.Context) {
	tick := time.NewTicker(visitorWithdrawalRetryTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			a.retryVisitorWithdrawals(ctx, true)
		}
	}
}

// runVisitorConfirmationReconciler sweeps every live confirmation on an
// interval until ctx ends, and runs the pending-withdrawal retries
// alongside it.
func (a *App) runVisitorConfirmationReconciler(ctx context.Context) {
	var retries sync.WaitGroup
	retries.Add(1)
	go func() {
		defer retries.Done()
		a.runVisitorWithdrawalRetries(ctx)
	}()
	defer retries.Wait()
	sweep := time.NewTicker(visitorConfirmationSweepInterval)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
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
// reports whether it did. The intent is held (memory and spool) before the
// route store is written, so a crash in between cannot lose it; replaying
// it is idempotent, because the write clears only the confirmation c
// names. It runs under its own bounded context, passed down to the route
// store, so the caller's cancellation does not abandon it and a blocked
// control-plane database cannot hold it longer than
// visitorWithdrawalTimeout. A confirmation already replaced or a route no
// longer connected is not an error, and drops the pending withdrawal; a
// persistence failure is counted and the withdrawal stays pending (so the
// confirmation stays withdrawn) and is retried with backoff.
func (a *App) enforceVisitorContradiction(ctx context.Context, c visitorContradiction) bool {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), visitorWithdrawalTimeout)
	defer cancel()
	a.holdVisitorWithdrawal(c)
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
		a.deferVisitorWithdrawal(c)
	}
	return false
}

// saveVisitorWithdrawal applies a withdrawal to the route store, within
// ctx. Tests replace it to inject persistence failures.
var saveVisitorWithdrawal = func(ctx context.Context, a *App, c visitorContradiction, mutate func(*RouteDesired) error) error {
	_, err := a.Routes.updateSettingsContext(ctx, c.Route, c.Site, c.Domain, mutate)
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
		err = saveVisitorWithdrawal(ctx, a, c, func(current *RouteDesired) error {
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
