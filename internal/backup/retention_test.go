package backup

import (
	"encoding/json"
	"errors"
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

func TestCleanupStagesRemovesAnOldStageWhoseLockIsNotHeld(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, ".backup-crashed")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireStageLock(stage)
	if err != nil {
		t.Fatal(err)
	}
	// The process that held the lock is gone; its lock file remains.
	if err := ReleaseStageLock(lock); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stage, old, old); err != nil {
		t.Fatal(err)
	}
	if err := CleanupStages(root, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("abandoned stage with a released lock was kept: %v", err)
	}
}

func TestCleanupStagesReportsUnreadableOwnershipAndRoot(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, ".backup-odd")
	// A directory where the lock file belongs cannot be opened for locking;
	// cleanup must stop rather than guess whether the stage is active.
	if err := os.MkdirAll(filepath.Join(stage, StageLockName), 0700); err != nil {
		t.Fatal(err)
	}
	if err := CleanupStages(root, time.Hour); err == nil {
		t.Fatal("cleanup ignored a stage whose ownership it could not inspect")
	}
	if _, err := os.Stat(stage); err != nil {
		t.Fatalf("stage with unreadable ownership was removed: %v", err)
	}

	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := CleanupStages(file, time.Hour); err == nil {
		t.Fatal("cleanup accepted a root that is not a directory")
	}
}

func TestAcquireStageLockFailsForAMissingStage(t *testing.T) {
	if lock, err := AcquireStageLock(filepath.Join(t.TempDir(), "missing")); err == nil {
		_ = ReleaseStageLock(lock)
		t.Fatal("locked a stage that does not exist")
	}
}

func TestPruneSiteWithoutASiteDirectory(t *testing.T) {
	root := t.TempDir()
	report, err := PruneSite(root, "demo", 1, "", nil)
	if err != nil || report.UnattributedCount != 0 {
		t.Fatalf("PruneSite on a site without backups = %+v, %v", report, err)
	}
	if _, err := PruneSite(root, "demo", 1, "20260101-000000.000000000-demo", nil); err == nil {
		t.Fatal("a missing site directory satisfied a verified backup")
	}
}

func TestPruneSiteReportsManifestsThatProveNoOwner(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(SitesRoot(root), "demo")
	write := func(name, manifest string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(directory, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, name, "manifest.json"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("legacy-invalid-site", `{"site":"Bad Site","created_at":"2026-01-01T00:00:00Z"}`)
	write("20260101-000000.000000000-demo", `{"site":"other","created_at":"2026-01-01T00:00:00Z"}`)
	write("legacy-oversized", `{"site":"demo","pad":"`+string(make([]byte, MaxManifestBytes))+`"}`)
	// Hidden entries and plain files are not backups.
	if err := os.WriteFile(filepath.Join(directory, "notes.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(directory, ".scratch"), 0700); err != nil {
		t.Fatal(err)
	}

	report, err := PruneSite(root, "demo", 1, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"20260101-000000.000000000-demo", "legacy-invalid-site", "legacy-oversized"}
	got := slices.Clone(report.Unattributed)
	slices.Sort(got)
	if report.UnattributedCount != 3 || !slices.Equal(got, want) {
		t.Fatalf("unattributed = %v (%d), want %v", got, report.UnattributedCount, want)
	}
	if names := siteBackupNames(t, root, "demo"); len(names) != 5 {
		t.Fatalf("entries were removed: %v", names)
	}
}

func TestPruneSiteOrdersEqualTimesByName(t *testing.T) {
	root := t.TempDir()
	same := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"20260101-000000.000000001-demo", "20260101-000000.000000003-demo", "20260101-000000.000000002-demo"} {
		writeRetentionBackup(t, root, "demo", name, same)
	}
	if _, err := PruneSite(root, "demo", 1, "20260101-000000.000000001-demo", nil); err != nil {
		t.Fatal(err)
	}
	if got := siteBackupNames(t, root, "demo"); !slices.Equal(got, []string{"20260101-000000.000000001-demo"}) {
		t.Fatalf("kept %v, want only the protected backup", got)
	}
	writeRetentionBackup(t, root, "demo", "20260101-000000.000000004-demo", same)
	writeRetentionBackup(t, root, "demo", "20260101-000000.000000005-demo", same)
	if _, err := PruneSite(root, "demo", 2, "", nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"20260101-000000.000000004-demo", "20260101-000000.000000005-demo"}
	if got := siteBackupNames(t, root, "demo"); !slices.Equal(got, want) {
		t.Fatalf("kept %v, want the two greatest names %v", got, want)
	}
}

func TestDiscardReportsAMissingBackup(t *testing.T) {
	called := false
	if err := Discard(t.TempDir(), "20260101-000000.000000000-demo", func() { called = true }); err == nil {
		t.Fatal("discarded a backup that does not exist")
	}
	if called {
		t.Fatal("afterRetire ran although nothing was retired")
	}
}

func TestRemovePruneTombstonesReportsAMissingRoot(t *testing.T) {
	// Startup treats a missing backup root as nothing to finish; the error
	// must stay recognizable for it to do so.
	err := RemovePruneTombstones(filepath.Join(t.TempDir(), "missing"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RemovePruneTombstones on a missing root = %v, want a not-exist error", err)
	}
}

// writeDatedBackups writes count backups for site, one second apart, and
// returns their names from oldest to newest.
func writeDatedBackups(t *testing.T, root, site string, count int) []string {
	t.Helper()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	names := make([]string, 0, count)
	for i := 0; i < count; i++ {
		created := base.Add(time.Duration(i) * time.Second)
		name := created.Format(nameTimestampFormat) + "-" + site
		writeRetentionBackup(t, root, site, name, created)
		names = append(names, name)
	}
	return names
}

// STP-1210-019: retention running concurrently with itself and beside an
// active backup never removes the newest backups or the active stage, and
// leaves a consistent inventory.
func TestConcurrentPruningKeepsTheNewestBackupsAndActiveStages(t *testing.T) {
	root := t.TempDir()
	names := writeDatedBackups(t, root, "demo", 12)
	stage := filepath.Join(root, ".backup-running")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireStageLock(stage)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ReleaseStageLock(lock); err != nil {
			t.Error(err)
		}
	}()
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stage, old, old); err != nil {
		t.Fatal(err)
	}

	const keep = 3
	start := make(chan struct{})
	errs := make(chan error, 16)
	for i := 0; i < 8; i++ {
		go func() {
			<-start
			_, err := PruneSite(root, "demo", keep, "", nil)
			errs <- err
		}()
		go func() {
			<-start
			errs <- CleanupStages(root, time.Hour)
		}()
	}
	close(start)
	for i := 0; i < 16; i++ {
		// Two prunes can race to retire the same backup; the loser reports
		// it. What must never happen is losing a backup that should stay.
		if err := <-errs; err != nil {
			t.Logf("concurrent retention reported: %v", err)
		}
	}
	if _, err := PruneSite(root, "demo", keep, "", nil); err != nil {
		t.Fatalf("retention after the concurrent runs: %v", err)
	}
	if got, want := siteBackupNames(t, root, "demo"), names[len(names)-keep:]; !slices.Equal(got, want) {
		t.Fatalf("kept %v, want the newest %v", got, want)
	}
	if _, err := os.Stat(stage); err != nil {
		t.Fatalf("an active backup stage was removed: %v", err)
	}
}

// A crash between a backup's retirement and its deletion leaves only a
// tombstone, which is out of the inventory; the next run finishes it.
func TestInterruptedDeletionIsFinishedByTheNextRun(t *testing.T) {
	root := t.TempDir()
	names := writeDatedBackups(t, root, "demo", 4)
	crashed := errors.New("simulated crash after retirement")
	func() {
		defer func() {
			if recovered := recover(); recovered != crashed {
				panic(recovered)
			}
		}()
		_, _ = PruneSite(root, "demo", 2, "", func() { panic(crashed) })
	}()
	// The excess is retired newest first, so the crash hit the second
	// oldest backup; the oldest was not reached.
	tombstone := filepath.Join(SitesRoot(root), "demo", PruneTombstonePrefix+names[1])
	if _, err := os.Stat(tombstone); err != nil {
		t.Fatalf("the interrupted deletion left no tombstone: %v", err)
	}
	if got, want := siteBackupNames(t, root, "demo"), []string{PruneTombstonePrefix + names[1], names[0], names[2], names[3]}; !slices.Equal(got, want) {
		t.Fatalf("after the crash the directory holds %v, want %v", got, want)
	}
	if _, err := PruneSite(root, "demo", 2, "", nil); err != nil {
		t.Fatal(err)
	}
	if got, want := siteBackupNames(t, root, "demo"), names[2:]; !slices.Equal(got, want) {
		t.Fatalf("after recovery kept %v, want %v", got, want)
	}
}

// Unreadable or read-only storage stops retention with an error and
// removes nothing.
func TestInaccessibleStorageStopsRetentionWithoutLoss(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}
	root := t.TempDir()
	names := writeDatedBackups(t, root, "demo", 4)
	directory := filepath.Join(SitesRoot(root), "demo")
	restore := func() {
		if err := os.Chmod(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Chmod(directory, 0); err != nil {
		t.Fatal(err)
	}
	_, err := PruneSite(root, "demo", 1, "", nil)
	restore()
	if err == nil {
		t.Fatal("retention succeeded on an unreadable backup directory")
	}
	if got := siteBackupNames(t, root, "demo"); !slices.Equal(got, names) {
		t.Fatalf("unreadable storage lost backups: %v", got)
	}

	// Readable but not writable: nothing can be retired.
	if err := os.Chmod(directory, 0500); err != nil {
		t.Fatal(err)
	}
	_, err = PruneSite(root, "demo", 1, "", nil)
	restore()
	if err == nil {
		t.Fatal("retention succeeded on a read-only backup directory")
	}
	if got := siteBackupNames(t, root, "demo"); !slices.Equal(got, names) {
		t.Fatalf("read-only storage lost backups: %v", got)
	}

	// One unreadable manifest is kept and reported; the others are pruned.
	manifest := filepath.Join(directory, names[0], "manifest.json")
	if err := os.Chmod(manifest, 0); err != nil {
		t.Fatal(err)
	}
	report, err := PruneSite(root, "demo", 1, "", nil)
	if chmodErr := os.Chmod(manifest, 0600); chmodErr != nil {
		t.Fatal(chmodErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if report.UnattributedCount != 1 || report.Unattributed[0] != names[0] {
		t.Fatalf("report = %+v, want the unreadable backup", report)
	}
	if got, want := siteBackupNames(t, root, "demo"), []string{names[0], names[3]}; !slices.Equal(got, want) {
		t.Fatalf("kept %v, want the unreadable backup and the newest %v", got, want)
	}
}

// Property: for any inventory, keep and protected backup, retention keeps
// the protected verified backup and the newest others, and nothing else.
func TestRetentionAlwaysKeepsTheVerifiedAndNewestBackups(t *testing.T) {
	random := uint64(20261210)
	next := func(n int) int {
		random = random*6364136223846793005 + 1442695040888963407
		return int(random>>33) % n
	}
	for trial := 0; trial < 60; trial++ {
		root := t.TempDir()
		count := 1 + next(9)
		keep := 1 + next(4)
		base := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
		type backup struct {
			name    string
			created time.Time
		}
		backups := []backup{}
		for i := 0; i < count; i++ {
			// Names follow creation order, but manifest times may not
			// (host clock corrections), and equal times are allowed.
			created := base.Add(time.Duration(next(5)) * time.Hour)
			name := base.Add(time.Duration(i)*time.Second).Format(nameTimestampFormat) + "-demo"
			writeRetentionBackup(t, root, "demo", name, created)
			backups = append(backups, backup{name, created})
		}
		protected := ""
		if next(2) == 0 {
			protected = backups[next(count)].name
		}
		if _, err := PruneSite(root, "demo", keep, protected, nil); err != nil {
			t.Fatalf("trial %d: %v", trial, err)
		}
		// Expected: the protected backup, then the newest others by
		// manifest time and then by name, up to keep in total.
		others := []backup{}
		for _, b := range backups {
			if b.name != protected {
				others = append(others, b)
			}
		}
		slices.SortFunc(others, func(a, b backup) int {
			if c := b.created.Compare(a.created); c != 0 {
				return c
			}
			if a.name > b.name {
				return -1
			}
			return 1
		})
		want := []string{}
		if protected != "" {
			want = append(want, protected)
		}
		for _, b := range others {
			if len(want) == keep {
				break
			}
			want = append(want, b.name)
		}
		slices.Sort(want)
		if got := siteBackupNames(t, root, "demo"); !slices.Equal(got, want) {
			t.Fatalf("trial %d (count=%d keep=%d protected=%q): kept %v, want %v", trial, count, keep, protected, got, want)
		}
	}
}
