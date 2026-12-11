package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func writeRetentionBackup(t *testing.T, root, site, name string, createdAt time.Time) string {
	t.Helper()
	directory := filepath.Join(SitesRoot(root), site, name)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"site": site, "created_at": createdAt})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return directory
}

func siteBackupNames(t *testing.T, root, site string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(SitesRoot(root), site))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestCleanupStagesRemovesOnlyOldInactiveStages(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	for _, name := range []string{".backup-old", ".backup-active", ".backup-recent", "not-a-stage"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	active, err := AcquireStageLock(filepath.Join(root, ".backup-active"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ReleaseStageLock(active); err != nil {
			t.Error(err)
		}
	}()
	for _, name := range []string{".backup-old", ".backup-active", "not-a-stage"} {
		if err := os.Chtimes(filepath.Join(root, name), old, old); err != nil {
			t.Fatal(err)
		}
	}

	if err := CleanupStages(root, time.Hour); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if want := []string{".backup-active", ".backup-recent", "not-a-stage"}; !slices.Equal(got, want) {
		t.Fatalf("after cleanup = %v, want %v", got, want)
	}
}

func TestCleanupStagesRejectsInvalidPolicyAndToleratesMissingRoot(t *testing.T) {
	if err := CleanupStages(".", time.Hour); err == nil {
		t.Error("cleanup accepted the current directory as its root")
	}
	if err := CleanupStages(t.TempDir(), 0); err == nil {
		t.Error("cleanup accepted a zero retention window")
	}
	if err := CleanupStages(filepath.Join(t.TempDir(), "missing"), time.Hour); err != nil {
		t.Errorf("missing root: %v", err)
	}
}

func TestReleaseStageLockAcceptsNil(t *testing.T) {
	if err := ReleaseStageLock(nil); err != nil {
		t.Fatal(err)
	}
}

func TestPruneSiteKeepsNewestAndProtectedBackups(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	oldest := "20260101-000000.000000000-demo"
	middle := "20260102-000000.000000000-demo"
	newest := "20260103-000000.000000000-demo"
	writeRetentionBackup(t, root, "demo", oldest, base)
	writeRetentionBackup(t, root, "demo", middle, base.Add(24*time.Hour))
	// The protected backup has the oldest manifest time, as after a host
	// clock correction, and must still keep its slot.
	protected := "20260104-000000.000000000-demo"
	writeRetentionBackup(t, root, "demo", protected, base.Add(-time.Hour))
	writeRetentionBackup(t, root, "demo", newest, base.Add(48*time.Hour))

	retired := 0
	report, err := PruneSite(root, "demo", 2, protected, func() { retired++ })
	if err != nil {
		t.Fatal(err)
	}
	if report.UnattributedCount != 0 {
		t.Fatalf("unexpected unattributed entries: %v", report.Unattributed)
	}
	if got, want := siteBackupNames(t, root, "demo"), []string{newest, protected}; !slices.Equal(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}
	if retired != 2 {
		t.Fatalf("afterRetire ran %d times, want 2", retired)
	}
}

func TestPruneSiteKeepsAndReportsEntriesWithoutProvenOwner(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeRetentionBackup(t, root, "demo", "20260101-000000.000000000-demo", base)
	writeRetentionBackup(t, root, "demo", "20260102-000000.000000000-demo", base.Add(time.Hour))
	damaged := filepath.Join(SitesRoot(root), "demo", "damaged-backup")
	if err := os.Mkdir(damaged, 0700); err != nil {
		t.Fatal(err)
	}
	// A backup named for another site in demo's directory is never deleted.
	misplaced := writeRetentionBackup(t, root, "demo", "20251231-000000.000000000-other", base.Add(-time.Hour))
	if err := os.WriteFile(filepath.Join(misplaced, "manifest.json"), []byte(`{"site":"other","created_at":"2025-12-31T00:00:00Z"}`), 0600); err != nil {
		t.Fatal(err)
	}

	report, err := PruneSite(root, "demo", 1, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if report.UnattributedCount != 2 || !slices.Contains(report.Unattributed, "damaged-backup") || !slices.Contains(report.Unattributed, "20251231-000000.000000000-other") {
		t.Fatalf("report = %+v", report)
	}
	want := []string{"20251231-000000.000000000-other", "20260102-000000.000000000-demo", "damaged-backup"}
	if got := siteBackupNames(t, root, "demo"); !slices.Equal(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}
}

func TestPruneSiteBoundsReportedNames(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(SitesRoot(root), "demo"), 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxReportedUnattributed+3; i++ {
		if err := os.Mkdir(filepath.Join(SitesRoot(root), "demo", "damaged-"+time.Duration(i).String()), 0700); err != nil {
			t.Fatal(err)
		}
	}
	report, err := PruneSite(root, "demo", 1, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if report.UnattributedCount != MaxReportedUnattributed+3 || len(report.Unattributed) != MaxReportedUnattributed {
		t.Fatalf("counted %d, listed %d", report.UnattributedCount, len(report.Unattributed))
	}
}

func TestPruneSiteRefusesUnsafeOrUnprovableWork(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		site, protected string
		keep            int
	}{
		{site: "", keep: 1},
		{site: "Bad Site", keep: 1},
		{site: "demo", keep: 0},
		{site: "demo", keep: 1, protected: "../escape"},
	} {
		if _, err := PruneSite(root, tc.site, tc.keep, tc.protected, nil); err == nil {
			t.Errorf("PruneSite(%q, keep=%d, protected=%q) succeeded", tc.site, tc.keep, tc.protected)
		}
	}

	// A protected backup missing from the inventory stops all pruning.
	writeRetentionBackup(t, root, "demo", "20260101-000000.000000000-demo", time.Unix(1, 0))
	writeRetentionBackup(t, root, "demo", "20260102-000000.000000000-demo", time.Unix(2, 0))
	if _, err := PruneSite(root, "demo", 1, "20260109-000000.000000000-demo", nil); err == nil {
		t.Fatal("pruning continued without the verified backup")
	}
	if got := siteBackupNames(t, root, "demo"); len(got) != 2 {
		t.Fatalf("backups pruned despite the missing verified backup: %v", got)
	}

	// A manifest without created_at cannot be ordered and needs review.
	undated := filepath.Join(SitesRoot(root), "demo", "20260103-000000.000000000-demo")
	if err := os.Mkdir(undated, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(undated, "manifest.json"), []byte(`{"site":"demo"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := PruneSite(root, "demo", 1, "", nil); err == nil {
		t.Fatal("pruning ordered a backup without created_at")
	}
	if got := siteBackupNames(t, root, "demo"); len(got) != 3 {
		t.Fatalf("backups pruned despite an undated manifest: %v", got)
	}
}

func TestDiscardRunsAfterRetireBetweenRetirementAndDeletion(t *testing.T) {
	root := t.TempDir()
	name := "20260101-000000.000000000-demo"
	if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
		t.Fatal(err)
	}
	called := false
	err := Discard(root, name, func() {
		called = true
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Errorf("backup still listed when afterRetire ran: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, PruneTombstonePrefix+name)); err != nil {
			t.Errorf("tombstone missing when afterRetire ran: %v", err)
		}
	})
	if err != nil || !called {
		t.Fatalf("Discard = %v, afterRetire called = %v", err, called)
	}
	if _, err := os.Stat(filepath.Join(root, PruneTombstonePrefix+name)); !os.IsNotExist(err) {
		t.Fatalf("tombstone left after Discard: %v", err)
	}
	if err := Discard(root, "../escape", nil); err == nil {
		t.Fatal("Discard accepted an unsafe name")
	}
}

func TestRemovePruneTombstonesFinishesInterruptedDeletions(t *testing.T) {
	root := t.TempDir()
	kept := writeRetentionBackup(t, root, "demo", "20260101-000000.000000000-demo", time.Unix(1, 0))
	tombstones := []string{
		filepath.Join(root, PruneTombstonePrefix+"legacy"),
		filepath.Join(SitesRoot(root), "demo", PruneTombstonePrefix+"20251231-000000.000000000-demo"),
	}
	for _, tombstone := range tombstones {
		if err := os.MkdirAll(filepath.Join(tombstone, "data"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemovePruneTombstones(root); err != nil {
		t.Fatal(err)
	}
	for _, tombstone := range tombstones {
		if _, err := os.Stat(tombstone); !os.IsNotExist(err) {
			t.Errorf("tombstone %s remains: %v", tombstone, err)
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("live backup removed: %v", err)
	}
}
