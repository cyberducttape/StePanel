package stepanel

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestKeyedRowConflictReloadUsesCallerContext(t *testing.T) {
	started := make(chan struct{})
	table := keyedRowTable[string]{
		name: "test rows",
		load: func(ctx context.Context, _ *sql.DB) (map[string]string, map[string]int64, error) {
			close(started)
			<-ctx.Done()
			return nil, nil, ctx.Err()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, _, err := table.loadWithParentTimeout(ctx, nil)
		result <- err
	}()
	<-started
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("reload error = %v, want caller cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("conflict reload did not stop when its caller was canceled")
	}
}
