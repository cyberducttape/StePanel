package stepanel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/operations"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

// slowBroker accepts one request, reports it on received, and answers once
// finish is closed.
func slowBroker(t *testing.T) (received <-chan rootbroker.Request, finish chan struct{}) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "broker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("STEPANEL_ROOT_BROKER_SOCKET", socket)
	requests := make(chan rootbroker.Request, 1)
	finish = make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var request rootbroker.Request
		if err := json.NewDecoder(conn).Decode(&request); err != nil {
			return
		}
		requests <- request
		<-finish
		_ = json.NewEncoder(conn).Encode(rootbroker.Response{OK: true})
	}()
	return requests, finish
}

func inflightTestLocks(t *testing.T) (*operations.DBLocks, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "locks.sqlite")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	locks, err := operations.NewDBLocks(db, "panel", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return locks, db
}

// The broker finishes an admitted host change after its caller leaves, but
// kills the helper when the lease is released. The lease must therefore
// outlast the change, without making the caller wait for it.
func TestSiteLockIsHeldUntilAnAbandonedHostChangeFinishes(t *testing.T) {
	for name, acquire := range map[string]func(*App, context.Context) (context.Context, func(), error){
		"single": func(a *App, ctx context.Context) (context.Context, func(), error) {
			return a.acquireSiteMutationLockContext(ctx, "demo")
		},
		"compound": func(a *App, ctx context.Context) (context.Context, func(), error) {
			return a.acquireSiteMutationLocksContext(ctx, "demo", "vhost:demo")
		},
	} {
		t.Run(name, func(t *testing.T) {
			received, finish := slowBroker(t)
			locks, db := inflightTestLocks(t)
			app := &App{dbLocks: locks}
			request, endRequest := context.WithCancel(context.Background())
			defer endRequest()
			operationCtx, release, err := acquire(app, request)
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() {
				result <- runTypedVhostOperation(operationCtx, Config{WebRoot: t.TempDir()}, rootbroker.VhostRequest{Action: "apply", Site: "demo", Domain: "demo.example.com", WebServer: "caddy"})
			}()
			token := (<-received).Fencing[0]
			endRequest()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("abandoned change returned %v, want context canceled", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the caller waited for the abandoned change")
			}
			released := make(chan struct{})
			go func() { release(); close(released) }()
			select {
			case <-released:
			case <-time.After(5 * time.Second):
				t.Fatal("release waited for the abandoned change")
			}
			if err := operations.VerifyFencingToken(db, token); err != nil {
				t.Fatalf("the lease ended while the helper was still changing the host: %v", err)
			}
			waitCtx, cancelWait := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancelWait()
			if _, _, err := acquire(app, waitCtx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("a second change was admitted or ignored its deadline: %v", err)
			}
			close(finish)
			nextCtx, cancelNext := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancelNext()
			_, releaseNext, err := acquire(app, nextCtx)
			if err != nil {
				t.Fatalf("the lock was not released after the change finished: %v", err)
			}
			releaseNext()
		})
	}
}

// holdLocalSiteLock takes a site's process-local lock and returns its release.
func holdLocalSiteLock(t *testing.T, app *App, key string) func() {
	t.Helper()
	release, err := app.siteOperations.Acquire(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	return release
}
