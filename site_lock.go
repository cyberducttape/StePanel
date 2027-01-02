package stepanel

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/operations"
)

// acquireSiteMutationLock composes the process-local lock with the SQLite
// fenced lease. The local lock keeps same-process callers cheap; the durable
// lease prevents a panel and external worker from mutating the same site at
// the same time. Tests that construct App without a database retain the local
// lock behavior.
func (a *App) acquireSiteMutationLock(ctx context.Context, key string) (func(), error) {
	_, release, err := a.acquireSiteMutationLockContext(ctx, key)
	return release, err
}

// acquireSiteMutationLockContext returns a child context that is cancelled
// when the durable lease is fenced by another owner. High-risk operations
// must pass this context to their helper calls; otherwise Hold would detect a
// lost lease but the operation could continue mutating host state.
// databaseLockKey is the mutation lock for one managed database. Every
// operation that reads, clones, rotates, restores, or drops a database by
// name must hold this key (TestDatabaseLocksUseOneKeyHelper).
func databaseLockKey(name string) string {
	return "database:" + name
}

// appPortLockKey serializes port claims across sites. Each site's lock only
// excludes that site, so without it two sites could pass the port check for
// the same free port at once. The colon keeps it apart from site names.
const appPortLockKey = "app-port:registry"

// acquireAppPortLock is held, inside the site's own lock, from the port check
// until the application's manifest names the port. Always take it after the
// site lock and never the other way round.
func (a *App) acquireAppPortLock(ctx context.Context) (context.Context, func(), error) {
	return a.acquireSiteMutationLockContextUnchecked(ctx, appPortLockKey)
}

// certificateLockKey names the lease the root broker requires for issuing a
// domain's certificate.
func certificateLockKey(domain string) string {
	return "certificate:" + strings.ToLower(domain)
}

func (a *App) acquireSiteMutationLockContextUnchecked(ctx context.Context, key string) (context.Context, func(), error) {
	localRelease, err := a.siteOperations.Acquire(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if a.dbLocks == nil {
		return ctx, localRelease, nil
	}
	lease, err := a.dbLocks.Acquire(ctx, key)
	if err != nil {
		localRelease()
		return nil, nil, err
	}
	return a.holdSiteMutationLease(ctx, key, lease, localRelease)
}

// errSiteMutationBusy reports that another operation holds a site's mutation
// lock, so a caller that must not wait can retry the site later.
var errSiteMutationBusy = errors.New("site has a mutation in progress")

// tryAcquireSiteMutationLockContext is acquireSiteMutationLockContext for
// callers that serve many sites and must not wait on one of them. It returns
// errSiteMutationBusy instead of waiting when the lock is held in this
// process or by another process's live lease.
func (a *App) tryAcquireSiteMutationLockContextUnchecked(ctx context.Context, key string) (context.Context, func(), error) {
	localRelease, ok := a.siteOperations.TryAcquire(key)
	if !ok {
		return nil, nil, errSiteMutationBusy
	}
	if a.dbLocks == nil {
		return ctx, localRelease, nil
	}
	lease, err := a.dbLocks.TryAcquire(key)
	if err != nil {
		localRelease()
		if errors.Is(err, operations.ErrLockHeld) {
			return nil, nil, errSiteMutationBusy
		}
		return nil, nil, err
	}
	return a.holdSiteMutationLease(ctx, key, lease, localRelease)
}

// errSiteLeaseLost is the cause of an operation context cancelled because
// another owner fenced its lease, as opposed to the caller giving up.
var errSiteLeaseLost = errors.New("site mutation lease was lost")

// siteRecordTimeout bounds recording the result of a finished host change.
const siteRecordTimeout = 10 * time.Second

// siteRecordContext is for recording the result of a host change while its
// lock is still held. A request that reached its deadline or whose client left
// does not stop the record; a lost lease does, because the next owner may
// already have recorded newer state.
func siteRecordContext(operationCtx context.Context) (context.Context, context.CancelFunc) {
	if errors.Is(context.Cause(operationCtx), errSiteLeaseLost) {
		return operationCtx, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(operationCtx), siteRecordTimeout)
}

// releaseWhenSettled runs release now or, when a host change is still running
// after its caller gave up, once that change is over. The root broker kills a
// helper whose lease is released, and the next owner must not work on a site
// that is still being changed.
func releaseWhenSettled(inflight *operations.Inflight, release func()) {
	settled := inflight.Settled()
	if settled == nil {
		release()
		return
	}
	go func() {
		<-settled
		release()
	}()
}

// holdSiteMutationLease renews an acquired durable lease until release and
// cancels the returned context if another owner fences it.
func (a *App) holdSiteMutationLease(ctx context.Context, key string, lease operations.Lease, localRelease func()) (context.Context, func(), error) {
	operationCtx, cancelOperation := context.WithCancelCause(ctx)
	inflight := &operations.Inflight{}
	operationCtx = operations.WithInflight(operations.WithFencingTokens(operationCtx, lease.Token()), inflight)
	holdCtx, cancelHold := context.WithCancel(context.Background())
	holdDone := make(chan struct{})
	go func() {
		defer close(holdDone)
		if err := a.dbLocks.Hold(holdCtx, lease); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("durable site lock %s was lost: %v", key, err)
			cancelOperation(errSiteLeaseLost)
		}
	}()
	return operationCtx, func() {
		cancelOperation(nil)
		releaseWhenSettled(inflight, func() {
			cancelHold()
			<-holdDone
			if err := a.dbLocks.Release(lease); err != nil && !errors.Is(err, operations.ErrLeaseLost) {
				log.Printf("release durable site lock %s: %v", key, err)
			}
			localRelease()
		})
	}, nil
}

// acquireSiteMutationLocks is the compound-operation counterpart to
// acquireSiteMutationLock. Both local and durable locks use the order of
// operations.OrderKeys so two processes cannot deadlock while acquiring a site
// and one of its dependent resources (for example, a vhost or proxy).
func (a *App) acquireSiteMutationLocks(ctx context.Context, keys ...string) (func(), error) {
	_, release, err := a.acquireSiteMutationLocksContext(ctx, keys...)
	return release, err
}

// acquireSiteMutationLocksContext is the compound-lock equivalent of
// acquireSiteMutationLockContext. Losing any one fencing lease cancels the
// shared operation context, so a multi-resource mutation cannot continue with
// only a subset of its durable locks.
func (a *App) acquireSiteMutationLocksContextUnchecked(ctx context.Context, keys ...string) (context.Context, func(), error) {
	ordered := operations.OrderKeys(keys...)
	localRelease, err := a.siteOperations.AcquireMany(ctx, ordered...)
	if err != nil {
		return nil, nil, err
	}
	if a.dbLocks == nil {
		return ctx, localRelease, nil
	}
	operationCtx, cancelOperation := context.WithCancelCause(ctx)
	inflight := &operations.Inflight{}
	operationCtx = operations.WithInflight(operationCtx, inflight)

	type heldLease struct {
		key    string
		lease  operations.Lease
		cancel context.CancelFunc
		done   chan struct{}
	}
	held := make([]heldLease, 0, len(ordered))
	for _, key := range ordered {
		lease, err := a.dbLocks.Acquire(ctx, key)
		if err != nil {
			for i := len(held) - 1; i >= 0; i-- {
				held[i].cancel()
				<-held[i].done
				if releaseErr := a.dbLocks.Release(held[i].lease); releaseErr != nil && !errors.Is(releaseErr, operations.ErrLeaseLost) {
					log.Printf("release durable site lock %s after acquire failure: %v", held[i].key, releaseErr)
				}
			}
			localRelease()
			cancelOperation(nil)
			return nil, nil, err
		}
		holdCtx, cancelHold := context.WithCancel(context.Background())
		holdDone := make(chan struct{})
		held = append(held, heldLease{key: key, lease: lease, cancel: cancelHold, done: holdDone})
		operationCtx = operations.WithFencingTokens(operationCtx, lease.Token())
		go func(key string, lease operations.Lease, holdCtx context.Context) {
			defer close(holdDone)
			if err := a.dbLocks.Hold(holdCtx, lease); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("durable site lock %s was lost: %v", key, err)
				cancelOperation(errSiteLeaseLost)
			}
		}(key, lease, holdCtx)
	}
	return operationCtx, func() {
		cancelOperation(nil)
		releaseWhenSettled(inflight, func() {
			for i := len(held) - 1; i >= 0; i-- {
				held[i].cancel()
				<-held[i].done
				if err := a.dbLocks.Release(held[i].lease); err != nil && !errors.Is(err, operations.ErrLeaseLost) {
					log.Printf("release durable site lock %s: %v", held[i].key, err)
				}
			}
			localRelease()
		})
	}, nil
}

// The checked lock functions refuse a suspended site (ADR-0008) once the
// lock is held: a suspension recorded before the lock was granted is always
// seen, and the suspend job itself runs under the same lock.

func (a *App) acquireSiteMutationLockContext(ctx context.Context, key string) (context.Context, func(), error) {
	operationCtx, release, err := a.acquireSiteMutationLockContextUnchecked(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if err := a.checkSiteNotSuspended(ctx, key); err != nil {
		release()
		return nil, nil, err
	}
	return operationCtx, a.releaseDroppingSiteProbes(release, key), nil
}

func (a *App) tryAcquireSiteMutationLockContext(ctx context.Context, key string) (context.Context, func(), error) {
	operationCtx, release, err := a.tryAcquireSiteMutationLockContextUnchecked(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if err := a.checkSiteNotSuspended(ctx, key); err != nil {
		release()
		return nil, nil, err
	}
	return operationCtx, a.releaseDroppingSiteProbes(release, key), nil
}

func (a *App) acquireSiteMutationLocksContext(ctx context.Context, keys ...string) (context.Context, func(), error) {
	operationCtx, release, err := a.acquireSiteMutationLocksContextUnchecked(ctx, keys...)
	if err != nil {
		return nil, nil, err
	}
	for _, key := range keys {
		if err := a.checkSiteNotSuspended(ctx, key); err != nil {
			release()
			return nil, nil, err
		}
	}
	return operationCtx, a.releaseDroppingSiteProbes(release, keys...), nil
}

// errSiteUnavailable reports that a request's site was deleted, or is no
// longer the requester's, once the request holds the site's lock.
var errSiteUnavailable = errors.New("site does not exist or is no longer assigned to this account")

// acquireRequestSiteLock takes the locks for a request that adds or changes
// something on a site, then checks the requester's access and the site's
// existence again. The handler's own check ran before the wait, and a
// deletion may have finished since: state stored now would outlive the site
// and reach the next site created under its name. Removals do not need it.
func (a *App) acquireRequestSiteLock(ctx context.Context, r *http.Request, site string, others ...string) (context.Context, func(), error) {
	return a.acquireSiteLockStillAllowed(ctx, func() bool { return a.canAccessSite(r, site) }, site, others...)
}

// acquireRequesterSiteLock is acquireRequestSiteLock for a service that runs
// for an HTTP request or a durable job.
func (a *App) acquireRequesterSiteLock(ctx context.Context, req siteRequester, site string, others ...string) (context.Context, func(), error) {
	return a.acquireSiteLockStillAllowed(ctx, func() bool { return req.canAccess(site) }, site, others...)
}

// acquireAuthorizedSiteLock is acquireRequestSiteLock for a service that was
// handed a capability: once the lock is held, actor must still be allowed to
// act on the site, and the site must still belong to the same tenant.
func (a *App) acquireAuthorizedSiteLock(ctx context.Context, actor string, access SiteCapability, others ...string) (context.Context, func(), error) {
	return a.acquireSiteLockStillAllowed(ctx, func() bool {
		_, err := a.authorizeDurableSiteJobForTenant(access.Site(), actor, access.TenantID(), a.Accounts != nil, false)
		return err == nil
	}, access.Site(), others...)
}

func (a *App) acquireSiteLockStillAllowed(ctx context.Context, allowed func() bool, site string, others ...string) (context.Context, func(), error) {
	operationCtx, release, err := a.acquireSiteMutationLocksContext(ctx, append([]string{site}, others...)...)
	if err != nil {
		return nil, nil, err
	}
	exists, err := a.siteExists(site)
	if err == nil && (!exists || !allowed()) {
		err = errSiteUnavailable
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return operationCtx, release, nil
}

// siteLockFailure gives the status and message for a site lock that was not
// granted.
func siteLockFailure(err error, busy string) (int, string) {
	if errors.Is(err, errSiteUnavailable) {
		return http.StatusNotFound, err.Error()
	}
	return http.StatusConflict, busy
}

// writeSiteLockError answers a request whose site lock was not granted.
func writeSiteLockError(w http.ResponseWriter, err error, busy string) {
	status, message := siteLockFailure(err, busy)
	http.Error(w, message, status)
}

// releaseDroppingSiteProbes wraps a site lock's release so a cached
// application database probe of the site is dropped once a mutation under
// the lock (an install, a restore, a configuration or credential change)
// is done. Keys that are not site names drop nothing.
func (a *App) releaseDroppingSiteProbes(release func(), keys ...string) func() {
	return func() {
		defer release()
		for _, key := range keys {
			a.invalidateWordPressDBProbe(key)
		}
	}
}
