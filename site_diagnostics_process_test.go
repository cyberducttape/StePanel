package stepanel

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The subprocess uses a separate App and SQLite connection, as the worker
// does. Its invalidation must make the HTTP process reject an older flight.
func TestWordPressInvalidationAcrossProcesses(t *testing.T) {
	if path := os.Getenv("STEPANEL_TEST_DIAGNOSTIC_DB"); path != "" {
		db, err := openControlPlaneDB(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		app := &App{Jobs: newJobsWithDB(db)}
		app.invalidateAllWordPressDBProbes()
		return
	}
	path := filepath.Join(t.TempDir(), "control.db")
	db, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app, _, _ := wordpressProbeFixture(t, "0")
	app.Jobs = newJobsWithDB(db)
	started, release, _ := blockingDBCheck(t)
	done := make(chan siteWordPressDBProbe, 1)
	go func() { done <- app.siteWordPressDatabaseCheck(context.Background(), "shop", false) }()
	waitStarted(t, started, 1)
	cmd := exec.Command(os.Args[0], "-test.run=^TestWordPressInvalidationAcrossProcesses$")
	cmd.Env = append(os.Environ(), "STEPANEL_TEST_DIAGNOSTIC_DB="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		release <- nil
		<-done
		t.Fatalf("worker invalidation: %v: %s", err, output)
	}
	release <- nil
	if result := <-done; result.Status != "unknown" {
		t.Fatalf("stale cross-process result: %+v", result)
	}
	if _, ok := app.wordpressDBProbeCache["shop"]; ok {
		t.Fatal("invalidated observation cached")
	}
	// Prime the cache, mutate from another process again, then require a
	// fresh flight rather than returning that process-local cached result.
	go func() { done <- app.siteWordPressDatabaseCheck(context.Background(), "shop", false) }()
	waitStarted(t, started, 2)
	release <- nil
	if result := <-done; result.Status != "connected" {
		t.Fatalf("fresh observation: %+v", result)
	}
	cmd = exec.Command(os.Args[0], "-test.run=^TestWordPressInvalidationAcrossProcesses$")
	cmd.Env = append(os.Environ(), "STEPANEL_TEST_DIAGNOSTIC_DB="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second worker invalidation: %v: %s", err, output)
	}
	go func() { done <- app.siteWordPressDatabaseCheck(context.Background(), "shop", false) }()
	waitStarted(t, started, 3)
	release <- nil
	if result := <-done; result.Status != "connected" {
		t.Fatalf("post-mutation observation: %+v", result)
	}

}
