package stepanel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// countdownContext reports cancellation after a fixed number of Err checks,
// so a test can stop a walk at a deterministic entry.
type countdownContext struct {
	context.Context
	remaining int
	checks    int
}

func (c *countdownContext) Err() error {
	c.checks++
	if c.remaining <= 0 {
		return context.Canceled
	}
	c.remaining--
	return nil
}

func writeMaildirFixture(t *testing.T, messages int) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "mail")
	for _, box := range []string{"example.com/alice", "example.com/bob", "example.org/carol"} {
		for _, sub := range []string{"cur", "new", "tmp"} {
			if err := os.MkdirAll(filepath.Join(root, box, sub), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < messages; i++ {
			if err := os.WriteFile(filepath.Join(root, box, "cur", "msg"+string(rune('a'+i%26))+string(rune('a'+i/26))), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(root, "example.com", "passwd"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCPMoveMailboxDiscoverySkipsMessageTrees(t *testing.T) {
	root := writeMaildirFixture(t, 200)
	ctx := &countdownContext{Context: context.Background(), remaining: 1 << 30}
	got, err := discoverCPMoveMailboxes(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example.com/alice", "example.com/bob", "example.org/carol"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mailboxes = %v, want %v", got, want)
	}
	// root, 2 domains, 1 file, 3 mailboxes: message directories and their
	// 600 files are never visited.
	if ctx.checks > 10 {
		t.Fatalf("discovery visited %d entries; it descended into message trees", ctx.checks)
	}
}

func TestCPMoveMailboxDiscoveryStopsOnCancellation(t *testing.T) {
	root := writeMaildirFixture(t, 5)
	ctx := &countdownContext{Context: context.Background(), remaining: 3}
	got, err := discoverCPMoveMailboxes(ctx, root)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want cancellation", err)
	}
	if len(got) >= 3 {
		t.Fatalf("cancelled discovery reported a complete inventory: %v", got)
	}
}

func TestCPMoveMailboxDiscoveryEmptyMaildir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mail")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := discoverCPMoveMailboxes(context.Background(), root)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty Maildir = %v, %v", got, err)
	}
}
