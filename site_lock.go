package stepanel

import (
	"context"
	"errors"
	"log"
	"sort"
	"strings"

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
	localRelease := a.siteOperations.Acquire(key)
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

// holdSiteMutationLease renews an acquired durable lease until release and
// cancels the returned context if another owner fences it.
func (a *App) holdSiteMutationLease(ctx context.Context, key string, lease operations.Lease, localRelease func()) (context.Context, func(), error) {
	operationCtx, cancelOperation := context.WithCancel(ctx)
	operationCtx = operations.WithFencingTokens(operationCtx, lease.Token())
	holdCtx, cancelHold := context.WithCancel(context.Background())
	holdDone := make(chan struct{})
	go func() {
		defer close(holdDone)
		if err := a.dbLocks.Hold(holdCtx, lease); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("durable site lock %s was lost: %v", key, err)
			cancelOperation()
		}
	}()
	return operationCtx, func() {
		cancelHold()
		<-holdDone
		cancelOperation()
		if err := a.dbLocks.Release(lease); err != nil && !errors.Is(err, operations.ErrLeaseLost) {
			log.Printf("release durable site lock %s: %v", key, err)
		}
		localRelease()
	}, nil
}

// acquireSiteMutationLocks is the compound-operation counterpart to
// acquireSiteMutationLock. Both local and durable locks use the same sorted,
// de-duplicated order so two processes cannot deadlock while acquiring a site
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
	unique := make(map[string]struct{}, len(keys))
	ordered := make([]string, 0, len(keys))
	for _, key := range keys {
		if key == "" {
			continue
		}
		if _, exists := unique[key]; exists {
			continue
		}
		unique[key] = struct{}{}
		ordered = append(ordered, key)
	}
	sort.Strings(ordered)
	localRelease := a.siteOperations.AcquireMany(ordered...)
	if a.dbLocks == nil {
		return ctx, localRelease, nil
	}
	operationCtx, cancelOperation := context.WithCancel(ctx)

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
			cancelOperation()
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
				cancelOperation()
			}
		}(key, lease, holdCtx)
	}
	return operationCtx, func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i].cancel()
			<-held[i].done
			if err := a.dbLocks.Release(held[i].lease); err != nil && !errors.Is(err, operations.ErrLeaseLost) {
				log.Printf("release durable site lock %s: %v", held[i].key, err)
			}
		}
		cancelOperation()
		localRelease()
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
