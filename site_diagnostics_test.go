package stepanel

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSiteWordPressDatabaseCheckUsesSiteWPCLIAndCachesEvidence(t *testing.T) {
	root := t.TempDir()
	public := filepath.Join(root, "sites", "shop", "public")
	if err := os.MkdirAll(public, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "wp-config.php"), []byte("<?php"), 0640); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "calls")
	wp := filepath.Join(root, "wp")
	if err := os.WriteFile(wp, []byte("#!/bin/sh\nprintf x >> \"$STEPANEL_TEST_WP_MARKER\"\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEPANEL_TEST_WP_MARKER", marker)
	a := &App{Config: Config{WebRoot: root, WPCLI: wp}}
	first := a.siteWordPressDatabaseCheck(context.Background(), "shop", false)
	if first.Status != "connected" || first.CollectedAt.IsZero() || first.Detail == "" {
		t.Fatalf("database probe = %+v, want timestamped connection evidence", first)
	}
	second := a.siteWordPressDatabaseCheck(context.Background(), "shop", false)
	if second.Status != "connected" || !second.CollectedAt.Equal(first.CollectedAt) {
		t.Fatalf("cached probe = %+v, want original evidence timestamp", second)
	}
	calls, err := os.ReadFile(marker)
	if err != nil || string(calls) != "x" {
		t.Fatalf("WP-CLI invocation marker = %q, err %v; expected one cached execution", calls, err)
	}
}

// wordpressProbeFixture is a WordPress site whose WP-CLI records each call
// and takes delay to answer.
func wordpressProbeFixture(t *testing.T, delay string) (*App, string, func() int) {
	t.Helper()
	root := t.TempDir()
	public := filepath.Join(root, "sites", "shop", "public")
	if err := os.MkdirAll(public, 0755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(public, "wp-config.php")
	if err := os.WriteFile(config, []byte("<?php"), 0640); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "calls")
	wp := filepath.Join(root, "wp")
	if err := os.WriteFile(wp, []byte("#!/bin/sh\nprintf x >> \"$STEPANEL_TEST_WP_MARKER\"\nsleep "+delay+"\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEPANEL_TEST_WP_MARKER", marker)
	calls := func() int {
		data, err := os.ReadFile(marker)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return len(data)
	}
	return &App{Config: Config{WebRoot: root, WPCLI: wp}}, config, calls
}

// STP-1211-001/013: "Retry the check" after a repair is always a new
// observation, however young the cached one is.
func TestSiteWordPressDatabaseRefreshIsAlwaysANewObservation(t *testing.T) {
	a, _, calls := wordpressProbeFixture(t, "0")
	first := a.siteWordPressDatabaseCheck(context.Background(), "shop", false)
	requested := time.Now().UTC()
	refreshed := a.siteWordPressDatabaseCheck(context.Background(), "shop", true)
	if calls() != 2 || refreshed.CollectedAt.Before(requested) || !refreshed.CollectedAt.After(first.CollectedAt) {
		t.Fatalf("refresh right after a probe: calls=%d first=%s refreshed=%s requested=%s", calls(), first.CollectedAt, refreshed.CollectedAt, requested)
	}
	// The refreshed result is what later plain requests see.
	if cached := a.siteWordPressDatabaseCheck(context.Background(), "shop", false); !cached.CollectedAt.Equal(refreshed.CollectedAt) || calls() != 2 {
		t.Fatalf("after a refresh the cache holds %s (calls=%d)", cached.CollectedAt, calls())
	}
}

// STP-1211-012: concurrent requests share one probe.
func TestSiteWordPressDatabaseProbesAreCoalesced(t *testing.T) {
	a, _, calls := wordpressProbeFixture(t, "0.3")
	var wg sync.WaitGroup
	results := make([]siteWordPressDBProbe, 6)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = a.siteWordPressDatabaseCheck(context.Background(), "shop", false)
		}()
	}
	wg.Wait()
	if calls() != 1 {
		t.Fatalf("six concurrent requests ran WP-CLI %d times, want 1", calls())
	}
	for _, result := range results {
		if result.Status != "connected" || !result.CollectedAt.Equal(results[0].CollectedAt) {
			t.Fatalf("coalesced results differ: %+v", results)
		}
	}
}

// STP-1211-012/013: a refresh asked for while an older probe runs does not
// take that probe's result (it may predate the repair); concurrent
// refreshes share one new probe.
func TestSiteWordPressDatabaseRefreshWaitsForAProbeThatStartsAfterIt(t *testing.T) {
	a, _, calls := wordpressProbeFixture(t, "0.3")
	older := make(chan siteWordPressDBProbe, 1)
	go func() { older <- a.siteWordPressDatabaseCheck(context.Background(), "shop", false) }()
	for calls() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	requested := time.Now().UTC()
	var wg sync.WaitGroup
	refreshed := make([]siteWordPressDBProbe, 3)
	for i := range refreshed {
		wg.Add(1)
		go func() {
			defer wg.Done()
			refreshed[i] = a.siteWordPressDatabaseCheck(context.Background(), "shop", true)
		}()
	}
	wg.Wait()
	first := <-older
	if calls() != 2 {
		t.Fatalf("WP-CLI ran %d times, want 2 (the running probe and one shared refresh)", calls())
	}
	for _, result := range refreshed {
		if result.CollectedAt.Before(requested) || !result.CollectedAt.After(first.CollectedAt) {
			t.Fatalf("a refresh returned a probe started before it was asked for: %s < %s", result.CollectedAt, requested)
		}
	}
}

// STP-1211-012: a cancelled caller does not cancel the probe others share,
// and a result never replaces a newer cached one.
func TestSiteWordPressDatabaseProbeOutlivesACancelledCallerAndNeverRegresses(t *testing.T) {
	a, _, calls := wordpressProbeFixture(t, "0.2")
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan siteWordPressDBProbe, 1)
	go func() { cancelled <- a.siteWordPressDatabaseCheck(ctx, "shop", false) }()
	for calls() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if got := <-cancelled; got.Status != "unknown" {
		t.Fatalf("cancelled caller got %+v", got)
	}
	if got := a.siteWordPressDatabaseCheck(context.Background(), "shop", false); got.Status != "connected" || calls() != 1 {
		t.Fatalf("the shared probe was abandoned with its first caller: %+v calls=%d", got, calls())
	}
	newer := siteWordPressDBProbe{Status: "failed", CollectedAt: time.Now().UTC().Add(time.Hour), expiresAt: time.Now().Add(time.Hour), configStamp: a.wordpressConfigStamp("shop")}
	a.wordpressDBProbeMu.Lock()
	a.wordpressDBProbeCache["shop"] = newer
	a.wordpressDBProbeMu.Unlock()
	a.siteWordPressDatabaseCheck(context.Background(), "shop", true)
	a.wordpressDBProbeMu.Lock()
	kept := a.wordpressDBProbeCache["shop"]
	a.wordpressDBProbeMu.Unlock()
	if !kept.CollectedAt.Equal(newer.CollectedAt) {
		t.Fatalf("an older probe replaced a newer cached one: %+v", kept)
	}
}

// STP-1211-013: a cached probe is dropped when wp-config.php changes, when
// a site mutation lock is released, and when a database changes.
func TestSiteWordPressDatabaseCacheIsInvalidatedByChanges(t *testing.T) {
	a, config, calls := wordpressProbeFixture(t, "0")
	a.siteWordPressDatabaseCheck(context.Background(), "shop", false)
	future := time.Now().Add(time.Minute)
	if err := os.WriteFile(config, []byte("<?php // new credentials"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(config, future, future); err != nil {
		t.Fatal(err)
	}
	a.siteWordPressDatabaseCheck(context.Background(), "shop", false)
	if calls() != 2 {
		t.Fatalf("a changed wp-config.php reused the cached probe (calls=%d)", calls())
	}
	a.releaseDroppingSiteProbes(func() {}, "shop")()
	a.siteWordPressDatabaseCheck(context.Background(), "shop", false)
	if calls() != 3 {
		t.Fatalf("releasing the site lock kept the cached probe (calls=%d)", calls())
	}
	a.invalidateDatabaseInventory()
	a.siteWordPressDatabaseCheck(context.Background(), "shop", false)
	if calls() != 4 {
		t.Fatalf("a database change kept the cached probe (calls=%d)", calls())
	}
}

func TestSiteWordPressDatabaseCheckDistinguishesMissingWordPressAndFailure(t *testing.T) {
	root := t.TempDir()
	public := filepath.Join(root, "sites", "plain", "public")
	if err := os.MkdirAll(public, 0755); err != nil {
		t.Fatal(err)
	}
	wpPublic := filepath.Join(root, "sites", "wp-site", "public")
	if err := os.MkdirAll(wpPublic, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wpPublic, "wp-config.php"), []byte("<?php"), 0640); err != nil {
		t.Fatal(err)
	}
	a := &App{Config: Config{WebRoot: root}}
	if got := a.siteWordPressDatabaseCheck(context.Background(), "plain", false); got.Status != "not_applicable" || got.Detail == "" {
		t.Fatalf("non-WordPress probe = %+v, want explicit not_applicable", got)
	}
	wp := filepath.Join(root, "wp-failing")
	if err := os.WriteFile(wp, []byte("#!/bin/sh\necho 'access denied' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	a.Config.WPCLI = wp
	got := a.siteWordPressDatabaseCheck(context.Background(), "wp-site", false)
	if got.Status != "failed" || got.Detail == "" || strings.Contains(strings.ToLower(got.Detail), "access denied") {
		t.Fatalf("failed probe = %+v; expected a useful redacted diagnosis", got)
	}
}

func TestInspectFilesystemCapacityIncludesEvidence(t *testing.T) {
	root := t.TempDir()
	got := inspectFilesystemCapacity("test volume", root)
	if got["status"] != "healthy" {
		t.Fatalf("status = %v, want healthy; diagnostic: %#v", got["status"], got)
	}
	for _, key := range []string{"available_bytes", "total_bytes", "available_inodes", "total_inodes", "collected_at", "detail"} {
		if _, ok := got[key]; !ok {
			t.Errorf("capacity evidence missing %q: %#v", key, got)
		}
	}
	if at, ok := got["collected_at"].(time.Time); !ok || at.IsZero() {
		t.Errorf("collected_at = %#v, want timestamp", got["collected_at"])
	}
}

func TestInspectFilesystemCapacityUnknownPathIsExplicit(t *testing.T) {
	got := inspectFilesystemCapacity("backup volume", filepath.Join(t.TempDir(), "missing"))
	if got["status"] != "unknown" {
		t.Fatalf("status = %v, want unknown", got["status"])
	}
	if got["detail"] == "" || got["collected_at"] == nil {
		t.Fatalf("unavailable probe must carry explanation and time: %#v", got)
	}
}

func TestFilesystemPressureEvidenceNamesExhaustedResource(t *testing.T) {
	tests := []struct {
		name         string
		bytes, inode uint64
		want         []string
	}{
		{name: "bytes", bytes: 4, inode: 40, want: []string{"free bytes below 10%"}},
		{name: "inodes", bytes: 40, inode: 2, want: []string{"free inodes below 10%"}},
		{name: "both", bytes: 0, inode: 0, want: []string{"free bytes below 10%", "free inodes below 10%"}},
		{name: "healthy", bytes: 10, inode: 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filesystemPressureReasons(tt.bytes, true, tt.inode, true)
			if len(got) != len(tt.want) {
				t.Fatalf("pressure reasons = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("pressure reasons = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestClassifyDatabaseDiagnosticsFailureProvidesSafeCause(t *testing.T) {
	tests := []struct {
		name, input, wantCode, wantDetail string
	}{
		{name: "connection refused", input: "dial tcp: connection refused", wantCode: "connection_refused", wantDetail: "connection was refused"},
		{name: "authentication", input: "Access denied for user secret-user password=do-not-show", wantCode: "authentication", wantDetail: "rejected during authentication"},
		{name: "socket unavailable", input: "open /run/mysql.sock: no such file", wantCode: "socket_unavailable", wantDetail: "socket or helper path"},
		{name: "unknown", input: "unexpected provider failure token=do-not-show", wantCode: "probe_failed", wantDetail: "failed before returning measurements"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, detail := classifyDatabaseDiagnosticsFailure(errors.New(tt.input))
			if code != tt.wantCode || !strings.Contains(detail, tt.wantDetail) {
				t.Fatalf("classification = %q, %q; want code %q and detail containing %q", code, detail, tt.wantCode, tt.wantDetail)
			}
			if strings.Contains(detail, "secret-user") || strings.Contains(detail, "do-not-show") {
				t.Fatalf("classification exposed raw helper detail: %q", detail)
			}
		})
	}
	code, detail := classifyDatabaseDiagnosticsFailure(context.DeadlineExceeded)
	if code != "timeout" || !strings.Contains(detail, "10-second deadline") {
		t.Fatalf("timeout classification = %q, %q", code, detail)
	}
}

func TestOpenManagedVhostRejectsPathAndSymlink(t *testing.T) {
	root := t.TempDir()
	name := "site-demo-example_test.conf"
	want := "example.test {\n}\n"
	if err := os.WriteFile(filepath.Join(root, name), []byte(want), 0600); err != nil {
		t.Fatal(err)
	}
	file, _, err := openManagedVhost(root, name)
	if err != nil {
		t.Fatalf("open managed vhost: %v", err)
	}
	got, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil || string(got) != want {
		t.Fatalf("read managed vhost: got %q, err %v", got, err)
	}
	if _, _, err := openManagedVhost(root, "../outside.conf"); err == nil {
		t.Fatal("path traversal name was accepted")
	}
	outside := filepath.Join(t.TempDir(), "outside.conf")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "site-demo-outside.conf")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openManagedVhost(root, "site-demo-outside.conf"); err == nil {
		t.Fatal("symlinked vhost was accepted")
	}
}
