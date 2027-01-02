// Package operations contains concurrency primitives shared by host
// operation adapters. The lock registry serializes mutations for related
// sites while allowing unrelated sites to proceed concurrently.
package operations

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Locks serializes operations that share a site-level staging, environment,
// database, route, or release path. References keep a lock alive for waiters
// without leaking registry entries.
type Locks struct {
	mu    sync.Mutex
	locks map[string]*operationLock
}

type operationLock struct {
	held chan struct{} // holds one value while the lock is taken
	refs int
}

// reference returns the lock for key, kept in the registry until the returned
// function is called.
func (l *Locks) reference(key string) (*operationLock, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.locks == nil {
		l.locks = make(map[string]*operationLock)
	}
	lock := l.locks[key]
	if lock == nil {
		lock = &operationLock{held: make(chan struct{}, 1)}
		l.locks[key] = lock
	}
	lock.refs++
	return lock, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if lock.refs--; lock.refs == 0 {
			delete(l.locks, key)
		}
	}
}

// Acquire obtains the lock for one operation key. It stops waiting when ctx
// ends, so a request never outlives its deadline behind a long operation.
func (l *Locks) Acquire(ctx context.Context, key string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lock, drop := l.reference(key)
	select {
	case lock.held <- struct{}{}:
		return func() {
			<-lock.held
			drop()
		}, nil
	case <-ctx.Done():
		drop()
		return nil, fmt.Errorf("wait for the %s lock: %w", key, ctx.Err())
	}
}

// TryAcquire obtains the lock for one operation key only if no other
// operation holds it. It reports false, holding nothing, when the key is busy.
func (l *Locks) TryAcquire(key string) (func(), bool) {
	lock, drop := l.reference(key)
	select {
	case lock.held <- struct{}{}:
		return func() {
			<-lock.held
			drop()
		}, true
	default:
		drop()
		return nil, false
	}
}

// AcquireMany obtains a stable set of related operation locks in
// OrderKeys order, preventing lock-order deadlocks between concurrent requests.
func (l *Locks) AcquireMany(ctx context.Context, keys ...string) (func(), error) {
	ordered := OrderKeys(keys...)
	unlockers := make([]func(), 0, len(ordered))
	releaseAll := func() {
		for i := len(unlockers) - 1; i >= 0; i-- {
			unlockers[i]()
		}
	}
	for _, key := range ordered {
		unlock, err := l.Acquire(ctx, key)
		if err != nil {
			releaseAll()
			return nil, err
		}
		unlockers = append(unlockers, unlock)
	}
	return releaseAll, nil
}

// OrderKeys returns the distinct, non-empty keys in the order every compound
// operation must acquire them. Account keys come first: account workflows take
// their account key and then the keys of its sites, so plain sorting would
// deadlock with them over a site whose name sorts before "account:".
func OrderKeys(keys ...string) []string {
	ordered := make([]string, 0, len(keys))
	for _, key := range keys {
		if key != "" && !slices.Contains(ordered, key) {
			ordered = append(ordered, key)
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		left, right := strings.HasPrefix(ordered[i], "account:"), strings.HasPrefix(ordered[j], "account:")
		if left != right {
			return left
		}
		return ordered[i] < ordered[j]
	})
	return ordered
}

// Len reports the number of currently referenced operation keys. It is
// intended for diagnostics and contract tests.
func (l *Locks) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.locks)
}
