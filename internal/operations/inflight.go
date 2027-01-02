package operations

import (
	"context"
	"sync"
)

// Inflight counts host changes that are still running under a lock after
// their caller stopped waiting. The zero value is ready to use.
type Inflight struct {
	mu    sync.Mutex
	count int
	idle  chan struct{}
}

func (i *Inflight) begin() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.count == 0 {
		i.idle = make(chan struct{})
	}
	i.count++
}

func (i *Inflight) end() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.count--; i.count == 0 {
		close(i.idle)
	}
}

// Settled returns nil when nothing is running, otherwise a channel that is
// closed once everything that is running now has finished.
func (i *Inflight) Settled() <-chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.count == 0 {
		return nil
	}
	return i.idle
}

type inflightContextKey struct{}

// WithInflight makes host changes started under ctx count towards tracker, in
// addition to the trackers of any outer lock.
func WithInflight(ctx context.Context, tracker *Inflight) context.Context {
	outer, _ := ctx.Value(inflightContextKey{}).([]*Inflight)
	return context.WithValue(ctx, inflightContextKey{}, append(append([]*Inflight(nil), outer...), tracker))
}

// BeginInflight records one running host change with every lock held by ctx.
// The returned function must be called exactly once, when the change is over.
func BeginInflight(ctx context.Context) func() {
	trackers, _ := ctx.Value(inflightContextKey{}).([]*Inflight)
	for _, tracker := range trackers {
		tracker.begin()
	}
	return func() {
		for _, tracker := range trackers {
			tracker.end()
		}
	}
}
