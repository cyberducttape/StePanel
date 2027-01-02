package operations

import (
	"context"
	"testing"
	"time"
)

func settled(t *testing.T, name string, tracker *Inflight, want bool) {
	t.Helper()
	if got := tracker.Settled() == nil; got != want {
		t.Fatalf("%s lock settled = %v, want %v", name, got, want)
	}
}

func TestInflightCountsTowardsEveryHeldLock(t *testing.T) {
	var outer, inner Inflight
	settled(t, "idle", &outer, true)
	ctx := WithInflight(context.Background(), &outer)
	nested := WithInflight(ctx, &inner)

	endOuter := BeginInflight(ctx)
	settled(t, "outer", &outer, false)
	settled(t, "inner", &inner, true)
	endNested := BeginInflight(nested)
	wait := outer.Settled()
	endOuter()
	settled(t, "outer", &outer, false)
	settled(t, "inner", &inner, false)
	select {
	case <-wait:
		t.Fatal("the outer lock settled while a nested change was running")
	default:
	}
	endNested()
	select {
	case <-wait:
	case <-time.After(5 * time.Second):
		t.Fatal("the outer lock never settled")
	}
	settled(t, "outer", &outer, true)
	settled(t, "inner", &inner, true)

	// A tracker can be used again, and a context without locks is fine.
	endAgain := BeginInflight(ctx)
	settled(t, "reused", &outer, false)
	endAgain()
	settled(t, "reused", &outer, true)
	BeginInflight(context.Background())()
}
