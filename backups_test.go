package stepanel

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/backup"
)

func TestBackupStageIsRecoverableAfterProcessKill(t *testing.T) {
	if os.Getenv("STEPANEL_BACKUP_KILL_CHILD") == "1" {
		root := os.Getenv("STEPANEL_BACKUP_KILL_ROOT")
		webRoot := filepath.Join(root, "www")
		backupRoot := filepath.Join(root, "backups")
		writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")
		t.Setenv("STEPANEL_KILL_AT", "backup:archive")
		_, _ = CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "account"}, false)
		t.Fatal("backup process survived injected SIGKILL")
	}

	root := t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=TestBackupStageIsRecoverableAfterProcessKill", "-test.v")
	child.Env = append(os.Environ(),
		"STEPANEL_BACKUP_KILL_CHILD=1",
		"STEPANEL_BACKUP_KILL_ROOT="+root,
	)
	err := child.Run()
	if err == nil {
		t.Fatal("child process unexpectedly survived backup SIGKILL")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("child exit = %v, want SIGKILL", err)
	}
	status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("child exit = %v, want SIGKILL", err)
	}

	backupRoot := filepath.Join(root, "backups")
	entries, err := os.ReadDir(backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), ".backup-") {
		t.Fatalf("backup staging after crash = %#v, want one orphan stage", entries)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(backupRoot, entries[0].Name()), old, old); err != nil {
		t.Fatal(err)
	}
	if err := CleanupBackupStages(backupRoot, time.Hour); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(backupRoot); err != nil || len(entries) != 0 {
		t.Fatalf("backup staging after recovery cleanup = %#v, err=%v", entries, err)
	}
}

func TestCreateSiteBackupPublishesVerifiedManifest(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.php"), "<?php echo 'ok';")
	access := AuthorizedSite{site: "account"}
	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, access, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.ArchiveSHA256 == "" || result.Bytes == 0 || result.VerifiedAt.IsZero() {
		t.Fatalf("incomplete backup result: %#v", result)
	}
	manifest := readTestBackupManifest(t, result.Path)
	if err := VerifyBackupArchive(filepath.Join(result.Path, manifest.Archive), manifest); err != nil {
		t.Fatalf("published backup did not verify: %v", err)
	}
	if len(manifest.Entries) != 1 || manifest.Entries[0].Path != "site/public/index.php" {
		t.Fatalf("backup entries = %#v", manifest.Entries)
	}
	checksum, err := os.ReadFile(filepath.Join(result.Path, "backup.tar.gz.sha256"))
	if err != nil || string(checksum) != result.ArchiveSHA256+"  backup.tar.gz\n" {
		t.Fatalf("checksum file = %q, error = %v", checksum, err)
	}
}

func TestCreateSiteBackupContextCancellationDoesNotPublish(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CreateSiteBackupContext(ctx, Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "account"}, false); err == nil {
		t.Fatal("cancelled backup context unexpectedly completed")
	}
	if entries, err := os.ReadDir(backupRoot); err == nil && len(entries) != 0 {
		t.Fatalf("cancelled backup published artifacts: %#v", entries)
	}
}

func TestCreateSiteBackupFailureInjectionCleansTemporaryArchive(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")
	t.Setenv("STEPANEL_FAIL_AT", "backup:commit")

	if _, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "account"}, false); err == nil || !strings.Contains(err.Error(), "failure injection") {
		t.Fatalf("CreateSiteBackup error = %v, want injected failure", err)
	}
	entries, err := os.ReadDir(backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".backup-") {
			t.Fatalf("temporary backup survived injected failure: %s", entry.Name())
		}
	}
}

// TestBackupRecoversFromRealENOSPC is enabled only in the disposable QEMU
// acceptance guest. It requires a small dedicated ext4 filesystem so a bad
// invocation cannot fill the host or the guest's root filesystem.
func requireRealENOSPCFilesystem(t *testing.T, root string) syscall.Statfs_t {
	t.Helper()
	var fs syscall.Statfs_t
	if err := syscall.Statfs(root, &fs); err != nil {
		t.Fatal(err)
	}
	allowTmpfs := os.Getenv("STEPANEL_ENOSPC_ALLOW_TMPFS") == "1"
	if fs.Type != 0xef53 && !(allowTmpfs && fs.Type == 0x01021994) {
		t.Fatalf("ENOSPC target filesystem type = %#x, want ext4%s", fs.Type, func() string {
			if allowTmpfs {
				return " or tmpfs"
			}
			return ""
		}())
	}
	totalBytes := uint64(fs.Blocks) * uint64(fs.Bsize)
	if totalBytes < 48<<20 || totalBytes > 256<<20 {
		t.Fatalf("ENOSPC target filesystem size = %d bytes, want 48..256 MiB", totalBytes)
	}
	availableBytes := uint64(fs.Bavail) * uint64(fs.Bsize)
	if availableBytes < 32<<20 {
		t.Fatalf("ENOSPC target initially has only %d bytes available; refusing a non-isolated or prefilled target", availableBytes)
	}
	return fs
}

func fillRealENOSPCFilesystem(t *testing.T, root string, headroom uint64) string {
	t.Helper()
	fillPath := filepath.Join(root, ".enospc-fill")
	fill, err := os.OpenFile(fillPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1<<20)
	for {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(root, &fs); err != nil {
			_ = fill.Close()
			t.Fatal(err)
		}
		available := uint64(fs.Bavail) * uint64(fs.Bsize)
		if available <= headroom {
			break
		}
		if _, err := fill.Write(chunk); err != nil && !errors.Is(err, syscall.ENOSPC) {
			_ = fill.Close()
			t.Fatalf("fill dedicated filesystem: %v", err)
		}
		if err := fill.Sync(); err != nil && !errors.Is(err, syscall.ENOSPC) {
			_ = fill.Close()
			t.Fatalf("sync filesystem filler: %v", err)
		}
	}
	if err := fill.Close(); err != nil && !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("close filesystem filler: %v", err)
	}
	return fillPath
}

func TestBackupRecoversFromRealENOSPC(t *testing.T) {
	enospcRoot := os.Getenv("STEPANEL_ENOSPC_BACKUP_ROOT")
	if enospcRoot == "" {
		t.Skip("requires the dedicated ENOSPC acceptance filesystem")
	}
	_ = requireRealENOSPCFilesystem(t, enospcRoot)
	backupRoot, err := os.MkdirTemp(enospcRoot, "backup-enospc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(backupRoot) })

	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	public := filepath.Join(webRoot, "sites", "enospc", "public")
	if err := os.MkdirAll(public, 0750); err != nil {
		t.Fatal(err)
	}
	// Incompressible content ensures the archive needs substantially more than
	// the small amount of free space left below.
	payload := make([]byte, 24<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "payload.bin"), payload, 0600); err != nil {
		t.Fatal(err)
	}

	fillPath := fillRealENOSPCFilesystem(t, backupRoot, 4<<20)
	t.Cleanup(func() { _ = os.Remove(fillPath) })

	_, backupErr := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "enospc"}, false)
	if !errors.Is(backupErr, syscall.ENOSPC) {
		t.Fatalf("backup error = %v, want real ENOSPC", backupErr)
	}
	all, err := os.ReadDir(backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	// A dedicated ext4 filesystem carries mkfs's lost+found; it is not a
	// backup artifact.
	var entries []os.DirEntry
	for _, entry := range all {
		if entry.Name() != "lost+found" {
			entries = append(entries, entry)
		}
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(fillPath) {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("backup root after ENOSPC = %q, want only the filler (no partial publication)", names)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".backup-") {
			t.Fatalf("failed backup left staging directory %q", entry.Name())
		}
	}
	if err := os.Remove(fillPath); err != nil {
		t.Fatal(err)
	}

	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "enospc"}, false)
	if err != nil {
		t.Fatalf("backup retry after freeing space: %v", err)
	}
	manifest, err := VerifySiteBackupStrict(result.Path, "")
	if err != nil {
		t.Fatalf("verify backup retry: %v", err)
	}
	if manifest.Site != "enospc" || manifest.Bytes == 0 {
		t.Fatalf("recovered backup manifest = %#v", manifest)
	}
}

// TestRestoreFilesRecoversFromRealENOSPC runs extraction against a separate,
// small filesystem. The live site and verified backup remain on the normal
// test filesystem, so a failed restore must preserve the old site and clean
// its import stage before a retry can succeed.
func TestRestoreFilesRecoversFromRealENOSPC(t *testing.T) {
	enospcFilesystem := os.Getenv("STEPANEL_ENOSPC_RESTORE_ROOT")
	if enospcFilesystem == "" {
		t.Skip("requires the dedicated ENOSPC restore filesystem")
	}
	_ = requireRealENOSPCFilesystem(t, enospcFilesystem)
	enospcRoot, err := os.MkdirTemp(enospcFilesystem, "restore-enospc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(enospcRoot) })
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 32))
	f := crashDrillFixture(t.TempDir())
	f.cfg.ImportRoot = enospcRoot
	payload := incompressible(t, 24<<20)
	want := map[string]string{"index.html": "version one", "payload.bin": payload}
	f.writeSite(t, want)
	backup := f.backup(t)
	f.writeSite(t, map[string]string{"index.html": "version two"})

	fillPath := fillRealENOSPCFilesystem(t, enospcRoot, 4<<20)
	t.Cleanup(func() { _ = os.Remove(fillPath) })
	if _, err := backupRestoreFiles(context.Background(), f.cfg, backup, f.site); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("restore error = %v, want real ENOSPC", err)
	}
	f.assertSite(t, map[string]string{"index.html": "version two"})
	entries, err := os.ReadDir(enospcRoot)
	if err != nil {
		t.Fatal(err)
	}
	var artifacts []os.DirEntry
	for _, entry := range entries {
		if entry.Name() != "lost+found" {
			artifacts = append(artifacts, entry)
		}
	}
	wantArtifacts := map[string]bool{
		filepath.Base(fillPath):             true,
		".stepanel-stage-coordination.lock": true,
	}
	for _, entry := range artifacts {
		if !wantArtifacts[entry.Name()] {
			t.Errorf("unexpected restore staging artifact after ENOSPC: %q", entry.Name())
		}
		delete(wantArtifacts, entry.Name())
	}
	for name := range wantArtifacts {
		t.Errorf("restore staging after ENOSPC is missing expected artifact %q", name)
	}
	if err := os.Remove(fillPath); err != nil {
		t.Fatal(err)
	}
	// Keep this focused filesystem test independent of the host's privileged
	// site-snapshot broker. The failed attempt already proved that the existing
	// site's files survived ENOSPC; retry publication into an empty document
	// root exercises successful extraction and activation without snapshotting.
	if err := os.RemoveAll(f.public()); err != nil {
		t.Fatalf("prepare empty destination for restore retry: %v", err)
	}
	if _, err := backupRestoreFiles(context.Background(), f.cfg, backup, f.site); err != nil {
		t.Fatalf("restore retry after freeing space: %v", err)
	}
	f.assertSite(t, want)
}

func TestSignedBackupManifestRequiresValidExternalKey(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "signed")
	access := AuthorizedSite{site: "account"}
	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot, BackupSigningKey: "a-secret-key-with-enough-entropy"}, access, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(result.Path, "manifest.sig")); err != nil {
		t.Fatalf("manifest signature missing: %v", err)
	}
	if _, err := VerifySiteBackupStrict(result.Path, "a-secret-key-with-enough-entropy"); err != nil {
		t.Fatalf("signed backup did not verify: %v", err)
	}
	if _, err := VerifySiteBackupStrict(result.Path, "wrong-key"); err == nil {
		t.Fatal("backup verified with the wrong signing key")
	}
}

func TestCreateSiteBackupEncryptsArchivePayload(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "secret.txt"), "customer secret")
	key := "backup-encryption-key-that-is-long-enough-123456"
	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot, BackupEncryptionKey: key}, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}
	manifest := readTestBackupManifest(t, result.Path)
	if manifest.Archive != "backup.tar.gz.enc" || manifest.Encryption != backup.EncryptionScheme || manifest.EncryptionKeyID != backup.KeyID(key) {
		t.Fatalf("encrypted manifest = %#v", manifest)
	}
	if _, err := os.Stat(filepath.Join(result.Path, "backup.tar.gz")); !os.IsNotExist(err) {
		t.Fatalf("plaintext archive remains: %v", err)
	}
	if err := VerifyBackupArchive(filepath.Join(result.Path, manifest.Archive), manifest); err == nil {
		t.Fatal("encrypted archive verified without an encryption key")
	}
	if _, err := VerifySiteBackupStrict(result.Path, "", key); err != nil {
		t.Fatalf("encrypted backup verification failed: %v", err)
	}
	// After rotation the backup is still restorable with the old key listed
	// as a previous key.
	rotated := "rotated-backup-encryption-key-that-is-long-enough"
	if _, err := VerifySiteBackupStrict(result.Path, "", rotated); err == nil {
		t.Fatal("encrypted backup verified after rotation without the previous key")
	}
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "secret.txt"), "changed live data")
	if _, err := backupRestoreFiles(context.Background(), Config{
		WebRoot: webRoot, BackupRoot: backupRoot, BackupEncryptionKey: rotated, BackupPreviousEncryptionKeys: []string{key},
		ImportRoot: filepath.Join(root, "imports"), RecoveryRoot: filepath.Join(root, "recovery"),
	}, filepath.Base(result.Path), AuthorizedSite{site: "account"}); err != nil {
		t.Fatalf("encrypted backup restore failed: %v", err)
	}
	restored, err := os.ReadFile(filepath.Join(webRoot, "sites", "account", "public", "secret.txt"))
	if err != nil || string(restored) != "customer secret" {
		t.Fatalf("encrypted restore data = %q, error = %v", restored, err)
	}
	entries, err := os.ReadDir(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".backup-decrypt-") {
			t.Fatalf("decrypted temporary archive remains: %s", entry.Name())
		}
	}
	archive, err := os.ReadFile(filepath.Join(result.Path, manifest.Archive))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(archive), "customer secret") {
		t.Fatal("encrypted archive contains plaintext customer data")
	}
}

func TestWriteSyncedFileRejectsNonLocalName(t *testing.T) {
	directory := t.TempDir()
	if err := writeSyncedFile(directory, "../outside", []byte("unexpected"), 0600); err == nil {
		t.Fatal("writeSyncedFile accepted a parent-traversal name")
	}
}

func TestWriteBackupManifestDoesNotFollowManifestSymlink(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "backup")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.json")
	const outsideContents = "leave this file untouched"
	if err := os.WriteFile(outside, []byte(outsideContents), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(directory, "manifest.json")); err != nil {
		t.Fatal(err)
	}

	manifest := BackupManifest{Version: 1, Archive: "backup.tar.gz"}
	if err := writeBackupManifest(directory, manifest); err != nil {
		t.Fatalf("write backup manifest: %v", err)
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != outsideContents {
		t.Fatalf("manifest publication changed symlink target: %q", got)
	}
	info, err := os.Lstat(filepath.Join(directory, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("manifest publication left the symlink in place")
	}
}

func TestReadBackupManifestRejectsOversizedMetadata(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), []byte(strings.Repeat("x", maxBackupManifestBytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readBackupManifestData(root); err == nil || !strings.Contains(err.Error(), "bounded") {
		t.Fatalf("oversized manifest error = %v", err)
	}
}

func TestWriteBackupManifestRejectsOversizedMetadataBeforePublishing(t *testing.T) {
	root := t.TempDir()
	manifest := BackupManifest{
		Version: 1,
		Site:    "account",
		Entries: []BackupEntry{{Path: strings.Repeat("a", maxBackupManifestBytes)}},
	}
	if err := writeBackupManifest(root, manifest); err == nil || !strings.Contains(err.Error(), "exceeds size limit") {
		t.Fatalf("write oversized manifest error = %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("oversized manifest left publication artifacts: %#v", entries)
	}
}

func TestBackupManifestSignatureDoesNotFollowSymlink(t *testing.T) {
	root := t.TempDir()
	manifest := BackupManifest{
		Version:       1,
		Site:          "account",
		Archive:       "backup.tar.gz",
		ArchiveSHA256: strings.Repeat("0", sha256.Size*2),
		VerifiedAt:    time.Now().UTC(),
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "signature")
	if err := os.WriteFile(target, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "manifest.sig")); err != nil {
		t.Fatal(err)
	}
	if err := verifyBackupManifestSignature(root, data, manifest, "signing-key-that-is-long-enough"); err == nil {
		t.Fatal("signature verification followed a symlink")
	}
}

func TestBackupManifestSignatureRejectsOversizedMetadata(t *testing.T) {
	root := t.TempDir()
	manifest := BackupManifest{Version: 1, Site: "account", Archive: "backup.tar.gz"}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.sig"), []byte(strings.Repeat("a", 4097)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyBackupManifestSignature(root, data, manifest, "signing-key-that-is-long-enough"); err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("oversized signature error = %v", err)
	}
}

func TestBackupManifestReportsLogicalConsistency(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "www", "sites", "account", "public", "index.html"), "logical")
	access := AuthorizedSite{site: "account"}
	result, err := CreateSiteBackup(Config{WebRoot: filepath.Join(root, "www"), BackupRoot: filepath.Join(root, "backups")}, access, false)
	if err != nil {
		t.Fatal(err)
	}
	manifest := readTestBackupManifest(t, result.Path)
	if manifest.Consistency != "crash-consistent / logical backup" || !manifest.ArchiveVerified || manifest.ApplicationQuiesced || manifest.FilesystemSnapshot {
		t.Fatalf("unexpected consistency metadata: %#v", manifest)
	}
}

func TestCreateSiteBackupRejectsSymlinkBeforeStaging(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	publicRoot := filepath.Join(webRoot, "sites", "account", "public")
	if err := os.MkdirAll(publicRoot, 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(publicRoot, "storage")); err != nil {
		t.Fatal(err)
	}
	_, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: filepath.Join(root, "backups")}, AuthorizedSite{site: "account"}, false)
	if err == nil || !strings.Contains(err.Error(), "must not contain symlinks") {
		t.Fatalf("CreateSiteBackup error = %v, want explicit symlink policy", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "backups")); !os.IsNotExist(statErr) {
		t.Fatalf("backup root stat error = %v, want no staging before validation", statErr)
	}
}

func TestBackupManifestReportsWordPressQuiesce(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	publicRoot := filepath.Join(webRoot, "sites", "account", "public")
	writeTestFile(t, filepath.Join(publicRoot, "wp-config.php"), "<?php")
	writeTestFile(t, filepath.Join(publicRoot, "index.php"), "<?php echo 'ok';")
	logPath := filepath.Join(root, "wp-actions.log")
	wp := filepath.Join(root, "wp")
	if err := os.WriteFile(wp, []byte("#!/bin/sh\nfor arg; do last=$arg; done\nif [ \"$last\" = is-active ]; then exit 1; fi\nprintf '%s\\n' \"$last\" >> \"$WP_ACTION_LOG\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WP_ACTION_LOG", logPath)
	result, err := CreateSiteBackupContext(context.Background(), Config{WebRoot: webRoot, BackupRoot: filepath.Join(root, "backups"), WPCLI: wp, ControlPlaneDB: filepath.Join(root, "state", "control.db")}, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}
	manifest := readTestBackupManifest(t, result.Path)
	if manifest.Consistency != "web-requests-quiesced" || manifest.ApplicationQuiesced || !manifest.WebRequestsQuiesced || manifest.ApplicationConsistency != "web-requests-quiesced" {
		t.Fatalf("manifest consistency = %#v", manifest)
	}
	actions, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(actions) != "activate\ndeactivate\n" {
		t.Fatalf("WordPress maintenance actions = %q", actions)
	}
}

// TestBackupWordPressQuiesceUsesExitStatus guards against treating wp-cli
// output text as maintenance-mode state, and against a broken WordPress
// install blocking its own backup.
func TestBackupWordPressQuiesceUsesExitStatus(t *testing.T) {
	for _, tc := range []struct {
		name, isActive, wantConsistency, wantActions string
	}{
		{"not active with message", "echo 'Maintenance mode is not active.'; exit 1", "web-requests-quiesced", "activate\ndeactivate\n"},
		{"already active", "exit 0", "web-requests-quiesced", ""},
		{"wp-cli broken", "echo 'Error: Error establishing a database connection. active'; exit 255", "crash-consistent / logical backup", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			webRoot := filepath.Join(root, "www")
			publicRoot := filepath.Join(webRoot, "sites", "account", "public")
			writeTestFile(t, filepath.Join(publicRoot, "wp-config.php"), "<?php")
			logPath := filepath.Join(root, "wp-actions.log")
			wp := filepath.Join(root, "wp")
			script := "#!/bin/sh\nfor arg; do last=$arg; done\nif [ \"$last\" = is-active ]; then " + tc.isActive + "; fi\nprintf '%s\\n' \"$last\" >> \"$WP_ACTION_LOG\"\n"
			if err := os.WriteFile(wp, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WP_ACTION_LOG", logPath)
			result, err := CreateSiteBackupContext(context.Background(), Config{WebRoot: webRoot, BackupRoot: filepath.Join(root, "backups"), WPCLI: wp, ControlPlaneDB: filepath.Join(root, "state", "control.db")}, AuthorizedSite{site: "account"}, false)
			if err != nil {
				t.Fatal(err)
			}
			manifest := readTestBackupManifest(t, result.Path)
			if manifest.Consistency != tc.wantConsistency || manifest.ApplicationQuiesced || manifest.WebRequestsQuiesced != (tc.wantConsistency == "web-requests-quiesced") {
				t.Fatalf("manifest consistency = %q quiesced = %v, want %q", manifest.Consistency, manifest.ApplicationQuiesced, tc.wantConsistency)
			}
			actions, err := os.ReadFile(logPath)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if string(actions) != tc.wantActions {
				t.Fatalf("WordPress maintenance actions = %q, want %q", actions, tc.wantActions)
			}
		})
	}
}

func TestVerifyBackupArchiveRejectsTampering(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "original")
	access := AuthorizedSite{site: "account"}
	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: filepath.Join(root, "backups")}, access, false)
	if err != nil {
		t.Fatal(err)
	}
	manifest := readTestBackupManifest(t, result.Path)
	archive := filepath.Join(result.Path, manifest.Archive)
	file, err := os.OpenFile(archive, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("tampered")); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := VerifyBackupArchive(archive, manifest); err == nil {
		t.Fatal("tampered backup passed verification")
	}
}

func TestVerifyBackupArchiveRejectsOversizedTarEntry(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "backup.tar.gz")
	file, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	oversized := maxBackupBytes + 1
	if err := tw.WriteHeader(&tar.Header{Name: "oversized", Typeflag: tar.TypeReg, Size: oversized}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err == nil {
		t.Fatal("tar writer unexpectedly accepted an unwritten oversized entry")
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}
	checksum, err := fileSHA256(archive)
	if err != nil {
		t.Fatal(err)
	}
	manifest := BackupManifest{
		Version:       1,
		Site:          "oversized",
		Archive:       "backup.tar.gz",
		Bytes:         info.Size(),
		ArchiveSHA256: checksum,
		Entries: []BackupEntry{{
			Path:   "oversized",
			Size:   oversized,
			SHA256: strings.Repeat("0", sha256.Size*2),
		}},
	}
	if err := VerifyBackupArchive(archive, manifest); err == nil {
		t.Fatal("oversized tar entry passed verification")
	}
}

func TestStrictBackupVerificationBypassesListingCache(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "original")
	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: filepath.Join(root, "backups")}, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := VerifySiteBackupForListing(result.Path, ""); err != nil {
		t.Fatalf("initial listing verification: %v", err)
	}
	archive := filepath.Join(result.Path, "backup.tar.gz")
	contents, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(contents) == 0 {
		t.Fatal("backup archive is empty")
	}
	contents[len(contents)-1] ^= 0xff
	if err := os.WriteFile(archive, contents, 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := VerifySiteBackupStrict(result.Path, ""); err == nil {
		t.Fatal("strict verification accepted same-size archive replacement from listing cache")
	}
}

func TestBackupListingOmitsUnverifiableArchives(t *testing.T) {
	root := t.TempDir()
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(root, "www", "sites", "account", "public", "index.html"), "listed")
	access := AuthorizedSite{site: "account"}
	result, err := CreateSiteBackup(Config{WebRoot: filepath.Join(root, "www"), BackupRoot: backupRoot}, access, false)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(result.Path, "backup.tar.gz")
	file, err := os.OpenFile(archive, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("corrupt"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	backups, err := listBackups(backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 0 {
		t.Fatalf("unverifiable backup was listed: %#v", backups)
	}
}

func TestSiteBackupListingVerifiesOnlyMatchingSiteArtifacts(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "target", "public", "index.html"), "target")
	writeTestFile(t, filepath.Join(webRoot, "sites", "unrelated", "public", "index.html"), "unrelated")

	olderTarget, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "target"}, false)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(olderTarget.Path, "manifest.json")
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var olderManifest BackupManifest
	if err := json.Unmarshal(manifestData, &olderManifest); err != nil {
		t.Fatal(err)
	}
	olderManifest.CreatedAt = time.Now().UTC().Add(-time.Hour)
	manifestData, err = json.Marshal(olderManifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, manifestData, 0600); err != nil {
		t.Fatal(err)
	}
	target, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "target"}, false)
	if err != nil {
		t.Fatal(err)
	}
	unrelated, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "unrelated"}, false)
	if err != nil {
		t.Fatal(err)
	}
	backupCacheMu.Lock()
	previousCache := backupVerificationCache
	backupVerificationCache = make(map[string]verificationCacheEntry)
	backupCacheMu.Unlock()
	t.Cleanup(func() {
		backupCacheMu.Lock()
		backupVerificationCache = previousCache
		backupCacheMu.Unlock()
	})

	items, err := listBackupsPage(backupRoot, AuthorizedSite{site: "target"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Site != "target" {
		t.Fatalf("site-scoped listing = %#v, want only target backup", items)
	}
	targetArchive := filepath.Join(target.Path, "backup.tar.gz")
	olderTargetArchive := filepath.Join(olderTarget.Path, "backup.tar.gz")
	unrelatedArchive := filepath.Join(unrelated.Path, "backup.tar.gz")
	if _, ok := getBackupVerificationFromCache(targetArchive); !ok {
		t.Fatal("newest matching site backup was not verified for listing")
	}
	if _, ok := getBackupVerificationFromCache(olderTargetArchive); ok {
		t.Fatal("site-scoped listing verified an older artifact beyond the requested page limit")
	}
	if _, ok := getBackupVerificationFromCache(unrelatedArchive); ok {
		t.Fatal("site-scoped listing unnecessarily read and verified another site's archive")
	}
}

func TestCreateSiteBackupIncludesManagedDatabaseDump(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "site")
	helper := filepath.Join(root, "dbctl")
	script := "#!/bin/sh\ncase \"$1\" in\n  list) printf 'account_blog\\tcpmove:account\\n';;\n  dump) printf '%s\\n' 'CREATE TABLE posts (id INT);';;\n  *) exit 1;;\nesac\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	access := AuthorizedSite{site: "account"}
	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: filepath.Join(root, "backups"), DBCtl: helper}, access, true)
	if err != nil {
		t.Fatal(err)
	}
	manifest := readTestBackupManifest(t, result.Path)
	if len(manifest.Databases) != 1 || manifest.Databases[0] != "account_blog" {
		t.Fatalf("managed databases = %#v", manifest.Databases)
	}
	found := false
	for _, entry := range manifest.Entries {
		if entry.Path == "databases/account_blog.dump" {
			found = true
		}
	}
	if !found {
		t.Fatalf("database dump is absent from manifest: %#v", manifest.Entries)
	}
}

func TestDatabaseBackupCapacityAccountsForDumpAndArchiveCopies(t *testing.T) {
	const inventoryBytes = uint64(48 << 20)
	estimates, err := parseManagedDatabaseDumpEstimates(
		"account",
		[]string{"account_blog", "account_store"},
		"account_blog\taccount\tblog_user\t50331648\tutf8mb4\naccount_store\taccount\tstore_user\t50331648\tutf8mb4\n",
		true,
	)
	if err != nil {
		t.Fatal(err)
	}
	wantDumpEstimate := inventoryBytes*2 + backupDatabaseArchiveOverhead
	for _, database := range []string{"account_blog", "account_store"} {
		if estimates[database] != wantDumpEstimate {
			t.Errorf("estimate for %s = %d, want %d", database, estimates[database], wantDumpEstimate)
		}
		wantPeak := wantDumpEstimate*2 + backupDatabaseArchiveOverhead
		if got := backupDatabasePeakReservation(estimates[database]); got != wantPeak {
			t.Errorf("peak reservation for %s = %d, want %d", database, got, wantPeak)
		}
	}
	if _, err := parseManagedDatabaseDumpEstimates("account", []string{"account_blog"}, "", true); err == nil {
		t.Fatal("production capacity planning accepted an omitted database inventory row")
	}
	duplicate := "account_blog\taccount\tblog_user\t1\tutf8mb4\naccount_blog\taccount\tblog_user\t1\tutf8mb4\n"
	if _, err := parseManagedDatabaseDumpEstimates("account", []string{"account_blog"}, duplicate, true); err == nil {
		t.Fatal("production capacity planning accepted duplicate inventory rows")
	}
	devEstimates, err := parseManagedDatabaseDumpEstimates("account", []string{"account_blog"}, "", false)
	if err != nil || devEstimates["account_blog"] != backupDatabaseReservation {
		t.Fatalf("development fallback = %#v, err = %v", devEstimates, err)
	}
}

func TestBackupRestoreFilesPreservesExistingDatabaseBoundary(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "restored")
	access := AuthorizedSite{site: "account"}
	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, access, false)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "live")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "keep.txt"), "keep")

	access = AuthorizedSite{site: "account"}
	restored, err := backupRestoreFiles(context.Background(), Config{WebRoot: webRoot, BackupRoot: backupRoot, ImportRoot: filepath.Join(root, "imports"), RecoveryRoot: filepath.Join(root, "recovery")}, filepath.Base(result.Path), access)
	if err != nil {
		t.Fatal(err)
	}
	if !restored.FilesRestored || !restored.DatabasePreserved || restored.Mode != "files-only" {
		t.Fatalf("restore result = %#v", restored)
	}
	data, err := os.ReadFile(filepath.Join(webRoot, "sites", "account", "public", "index.html"))
	if err != nil || string(data) != "restored" {
		t.Fatalf("restored file = %q, error = %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(webRoot, "sites", "account", "public", "keep.txt")); !os.IsNotExist(err) {
		t.Fatalf("restore unexpectedly preserved live-only file: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(webRoot, "sites"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".stepanel-backup-") {
			t.Fatalf("backup manager staging tree was not consumed: %s", entry.Name())
		}
	}
}

func TestBackupRestoreFilesFailureBeforeActivationRollsBack(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")
	result, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "live")
	t.Setenv("STEPANEL_FAIL_AT", "restore:activate")

	_, err = backupRestoreFiles(context.Background(), Config{
		WebRoot:      webRoot,
		BackupRoot:   backupRoot,
		ImportRoot:   filepath.Join(root, "imports"),
		RecoveryRoot: filepath.Join(root, "recovery"),
	}, filepath.Base(result.Path), AuthorizedSite{site: "account"})
	if err == nil || !strings.Contains(err.Error(), "failure injection") {
		t.Fatalf("restore error = %v, want injected activation failure", err)
	}
	data, readErr := os.ReadFile(filepath.Join(webRoot, "sites", "account", "public", "index.html"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(data) != "live" {
		t.Fatalf("failed restore changed live site to %q", data)
	}
}

func TestBackupRestoreFilesEveryTransitionRollsBack(t *testing.T) {
	for _, boundary := range []string{"verify", "extract", "activate", "commit"} {
		t.Run(boundary, func(t *testing.T) {
			root := t.TempDir()
			webRoot := filepath.Join(root, "www")
			backupRoot := filepath.Join(root, "backups")
			recoveryRoot := filepath.Join(root, "recovery")
			writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")
			created, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "account"}, false)
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "live")
			t.Setenv("STEPANEL_FAIL_AT", "restore:"+boundary)

			_, err = backupRestoreFiles(context.Background(), Config{
				WebRoot: webRoot, BackupRoot: backupRoot,
				ImportRoot: filepath.Join(root, "imports"), RecoveryRoot: recoveryRoot,
			}, filepath.Base(created.Path), AuthorizedSite{site: "account"})
			if err == nil || !strings.Contains(err.Error(), "failure injection") {
				t.Fatalf("restore error = %v, want injected %s failure", err, boundary)
			}

			data, readErr := os.ReadFile(filepath.Join(webRoot, "sites", "account", "public", "index.html"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(data) != "live" {
				t.Fatalf("failed %s restore changed live site to %q", boundary, data)
			}
			entries, readErr := os.ReadDir(filepath.Join(webRoot, "sites"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".stepanel-backup-") {
					t.Fatalf("failed %s restore left manager staging tree %s", boundary, entry.Name())
				}
			}
		})
	}
}

func readTestBackupManifest(t *testing.T, root string) BackupManifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestBackupRehearsalValidatesAndCleansTemporaryExtraction(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	importRoot := filepath.Join(root, "imports")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")
	created, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{
		Auth:   Auth{Username: "admin"},
		Jobs:   NewJobs(),
		Config: Config{BackupRoot: backupRoot, ImportRoot: importRoot},
	}
	payload, err := json.Marshal(durableBackupRehearsalRequest{Site: "account", Backup: filepath.Base(created.Path), Actor: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	output, err := app.handleBackupRehearsalJob(context.Background(), Job{ID: "rehearsal-test", Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	var result backupRehearsalResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatal(err)
	}
	if result.EntriesVerified != 1 || result.FilesExtracted != 1 || result.BytesExtracted != int64(len("backup")) {
		t.Fatalf("unexpected rehearsal result: %#v", result)
	}
	if entries, err := os.ReadDir(importRoot); err != nil || len(entries) != 1 || entries[0].Name() != ".stepanel-stage-coordination.lock" {
		t.Fatalf("rehearsal staging was not cleaned: entries=%#v err=%v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(webRoot, "sites", "account", "public", "index.html"))
	if err != nil || string(data) != "backup" {
		t.Fatalf("rehearsal changed live site: data=%q err=%v", data, err)
	}
}

func TestBackupRehearsalReservesExpandedSpaceBeforeExtraction(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	importRoot := filepath.Join(root, "imports")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "backup")
	created, err := CreateSiteBackup(Config{WebRoot: webRoot, BackupRoot: backupRoot}, AuthorizedSite{site: "account"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(importRoot, 0700); err != nil {
		t.Fatal(err)
	}
	const minFreeBytes = uint64(1 << 20)
	const admissionMargin = uint64(16 << 20)
	free, err := availableBytes(importRoot)
	if err != nil {
		t.Fatal(err)
	}
	if free <= minFreeBytes+admissionMargin {
		t.Fatalf("test filesystem has insufficient free space for reservation scenario: %d", free)
	}
	ledger := &capacityLedger{}
	// Leave only half the margin as available headroom. The rehearsal's larger
	// configured minimum-free requirement must be rejected even if its archive
	// expands to zero bytes, without relying on equality at the admission
	// boundary or on identical free-byte samples.
	_, err = ledger.reserve(Config{MinFreeBytes: minFreeBytes}, "competing-operation", importRoot, []capacityDemand{{Path: importRoot, Bytes: free - minFreeBytes - admissionMargin/2}})
	if err != nil {
		t.Fatal(err)
	}
	app := &App{
		Auth:     Auth{Username: "admin"},
		Jobs:     NewJobs(),
		capacity: ledger,
		Config:   Config{BackupRoot: backupRoot, ImportRoot: importRoot, MinFreeBytes: minFreeBytes + admissionMargin},
	}
	payload, err := json.Marshal(durableBackupRehearsalRequest{Site: "account", Backup: filepath.Base(created.Path), Actor: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.handleBackupRehearsalJob(context.Background(), Job{ID: "rehearsal-capacity-test", Payload: payload}); err == nil || !strings.Contains(err.Error(), "admit backup rehearsal extraction") {
		t.Fatalf("rehearsal error = %v; want capacity admission failure", err)
	}
	entries, err := os.ReadDir(importRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("capacity-rejected rehearsal created staging entries: %#v", entries)
	}
}

// TestCreateSiteBackupCancelsInFlightDatabaseDump verifies the job context
// reaches the database dump helper, so cancelling a backup stops a slow dump
// instead of waiting for the helper's own timeout.
func TestCreateSiteBackupCancelsInFlightDatabaseDump(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	writeTestFile(t, filepath.Join(webRoot, "sites", "account", "public", "index.html"), "site")
	helper := filepath.Join(root, "dbctl")
	script := "#!/bin/sh\ncase \"$1\" in\n  list) printf 'account_blog\\tcpmove:account\\n';;\n  dump) exec sleep 30;;\n  *) exit 1;;\nesac\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := CreateSiteBackupContext(ctx, Config{WebRoot: webRoot, BackupRoot: filepath.Join(root, "backups"), DBCtl: helper}, AuthorizedSite{site: "account"}, true)
	if err == nil {
		t.Fatal("backup succeeded although its context was cancelled during the dump")
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("backup ignored cancellation for %s", elapsed)
	}
}

func TestListBackupsForSitesIsNewestFirstAcrossSites(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	cfg := Config{WebRoot: webRoot, BackupRoot: backupRoot}
	for _, site := range []string{"alpha", "beta", "gamma"} {
		writeTestFile(t, filepath.Join(webRoot, "sites", site, "public", "index.html"), site)
	}
	// alpha has the most backups, but beta's single backup is newer than all
	// but alpha's last one; gamma is not listed.
	var created []string
	for _, site := range []string{"alpha", "alpha", "gamma", "beta", "alpha"} {
		result, err := CreateSiteBackup(cfg, AuthorizedSite{site: site}, false)
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, filepath.Base(result.Path))
		time.Sleep(2 * time.Millisecond)
	}
	listed, err := listBackupsPageForSites(backupRoot, []SiteCapability{AuthorizedSite{site: "alpha"}, AuthorizedSite{site: "beta"}}, 2)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(listed))
	for _, item := range listed {
		got = append(got, filepath.Base(item.Path))
	}
	if want := []string{created[4], created[3]}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("newest two backups across alpha and beta = %v, want %v", got, want)
	}
	if empty, err := listBackupsPageForSites(backupRoot, nil, 10); err != nil || len(empty) != 0 {
		t.Fatalf("listing for no sites = %v, %v", empty, err)
	}
}

func TestBackupSummariesAreNotTruncatedByGlobalBackupPage(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	backupRoot := filepath.Join(root, "backups")
	cfg := Config{WebRoot: webRoot, BackupRoot: backupRoot}
	for _, site := range []string{"quiet", "busy"} {
		writeTestFile(t, filepath.Join(webRoot, "sites", site, "public", "index.html"), site)
	}
	if _, err := CreateSiteBackup(cfg, AuthorizedSite{site: "quiet"}, false); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 101; i++ {
		if _, err := CreateSiteBackup(cfg, AuthorizedSite{site: "busy"}, false); err != nil {
			t.Fatalf("create busy backup %d: %v", i, err)
		}
		time.Sleep(time.Millisecond)
	}

	summaries, err := latestBackupSummariesForSites(backupRoot, []SiteCapability{
		AuthorizedSite{site: "quiet"}, AuthorizedSite{site: "busy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bySite := make(map[string]SiteBackupSummary, len(summaries))
	for _, summary := range summaries {
		bySite[summary.Site] = summary
	}
	if got := bySite["quiet"]; got.BackupCount != 1 || got.LastVerifiedBackup == nil {
		t.Fatalf("quiet summary = %+v, want its verified backup despite busy-site history", got)
	}
	if got := bySite["busy"]; got.BackupCount != 101 || got.LastVerifiedBackup == nil {
		t.Fatalf("busy summary = %+v, want 101 backups and a verified latest backup", got)
	}
}

// The loopback preview has no database helper. Its first backup must succeed
// as a files-only backup; any other panel without the helper still refuses a
// database-inclusive request instead of silently dropping the databases.
func TestBackupWithoutDatabaseHelperIsFilesOnlyOnlyInLocalPreview(t *testing.T) {
	root := t.TempDir()
	webRoot := filepath.Join(root, "www")
	writeTestFile(t, filepath.Join(webRoot, "sites", "demo", "public", "index.html"), "demo")
	post := func(app *App) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/backups", strings.NewReader(`{"site":"demo","include_databases":true}`))
		r.Header.Set("Content-Type", "application/json")
		if app.Auth.DevelopmentAdmin {
			app.backups(w, r)
		} else {
			app.backups(w, asCustomer(r, "admin"))
		}
		return w
	}
	newApp := func(auth Auth) *App {
		return &App{Auth: auth, Jobs: NewJobs(), Config: Config{WebRoot: webRoot, BackupRoot: filepath.Join(root, "backups")}}
	}

	refusing := newApp(Auth{Username: "admin"})
	if w := post(refusing); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "requires the local database helper") {
		t.Fatalf("panel without database helper = %d %s, want the helper refusal", w.Code, w.Body)
	}

	preview := newApp(Auth{Username: "admin", DevelopmentAdmin: true})
	db, err := openControlPlaneDB(filepath.Join(root, "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	preview.Jobs = newJobsWithDB(db, 1)
	w := post(preview)
	if w.Code != http.StatusAccepted {
		t.Fatalf("preview backup = %d %s, want accepted", w.Code, w.Body)
	}
	var accepted struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil || accepted.JobID == "" {
		t.Fatalf("preview backup response = %s (%v)", w.Body, err)
	}
	job, ok := preview.Jobs.Get(accepted.JobID)
	if !ok {
		t.Fatalf("queued preview backup %s not found", accepted.JobID)
	}
	var request durableBackupRequest
	if err := json.Unmarshal(job.Payload, &request); err != nil {
		t.Fatal(err)
	}
	if request.IncludeDatabases {
		t.Fatal("preview backup still asks for databases it cannot have")
	}
}
