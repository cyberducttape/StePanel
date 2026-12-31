package stepanel

import (
	"context"
	"errors"
	"testing"
)

// A caller cancelled while its conflicting write reloads peer state must get
// its own cancellation back promptly: no refreshed-state sentinel, no partial
// publication, no storage verdict, and the store lock released so the next
// write sees coherent state.
func TestRouteConflictReloadHonoursCallerCancellation(t *testing.T) {
	_, panel, worker := openTwoRouteHandles(t)
	const name = "site-demo-one_example_com.caddy"
	peer := worker.values[name]
	peer.OriginTransport = "https"
	if err := worker.save(peer); err != nil {
		t.Fatal(err)
	}
	recordControlPlaneStorageResult(nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reached := false
	keyedRowConflictReloadHook = func() {
		// Barrier: the conflicting transaction is rolled back and the reload
		// has not started. The caller gives up here.
		reached = true
		cancel()
	}
	t.Cleanup(func() { keyedRowConflictReloadHook = nil })

	before := panel.values[name]
	_, err := panel.updateSettingsContext(ctx, name, "demo", "one.example.com", func(route *RouteDesired) error {
		route.OriginTransport = "http"
		return nil
	})
	keyedRowConflictReloadHook = nil
	if !reached {
		t.Fatal("the write did not reach the conflict reload")
	}
	if errors.Is(err, errControlPlaneStateRefreshed) {
		t.Fatalf("a cancelled reload returned the refreshed-state sentinel: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the caller's cancellation", err)
	}
	if errors.Is(err, errControlPlaneStorageUnavailable) || controlPlaneStorageFailure.Load() != nil {
		t.Fatalf("caller cancellation was recorded as a storage failure: %v", err)
	}
	if got := panel.values[name]; got != before {
		t.Fatalf("cancelled reload changed live values: %#v, want %#v", got, before)
	}
	if !panel.mu.TryLock() {
		t.Fatal("store lock is still held after the cancelled write returned")
	}
	panel.mu.Unlock()

	// The next write first refreshes (the baseline is still stale), then
	// applies on top of the peer's change.
	change := func() error {
		_, err := panel.updateSettingsContext(context.Background(), name, "demo", "one.example.com", func(route *RouteDesired) error {
			route.NetworkMode = "direct"
			return nil
		})
		return err
	}
	if err := retryRefreshedStateChange(change); err != nil {
		t.Fatalf("next write after cancellation: %v", err)
	}
	if got := panel.values[name]; got.OriginTransport != "https" || got.NetworkMode != "direct" {
		t.Fatalf("next write was not applied on the refreshed peer state: %#v", got)
	}
}
