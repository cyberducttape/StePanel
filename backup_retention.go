package stepanel

import (
	"os"
	"time"

	"github.com/cyberducttape/StePanel/internal/backup"
)

// Backup retention and staging hygiene live in internal/backup
// (retention.go). These bridges keep root callers unchanged while the
// backup domain is extracted.

const (
	backupStageLockName            = backup.StageLockName
	backupPruneTombstonePrefix     = backup.PruneTombstonePrefix
	maxReportedUnattributedBackups = backup.MaxReportedUnattributed
)

type backupRetentionReport = backup.RetentionReport

func acquireBackupStageLock(stage string) (*os.File, error) { return backup.AcquireStageLock(stage) }

func releaseBackupStageLock(lock *os.File) error { return backup.ReleaseStageLock(lock) }

// CleanupBackupStages removes abandoned backup staging directories; see
// backup.CleanupStages.
func CleanupBackupStages(root string, maxAge time.Duration) error {
	return backup.CleanupStages(root, maxAge)
}

// pruneSiteBackups applies backup.PruneSite to an authorized site. The crash
// drills stop the process between a backup's retirement and its deletion
// with STEPANEL_KILL_AT=backup:prune.
func pruneSiteBackups(root string, site SiteCapability, keep int, protectedVerifiedName string) (backupRetentionReport, error) {
	return backup.PruneSite(root, site.Site(), keep, protectedVerifiedName, func() { processKillInjection("backup", "prune") })
}

func removePruneTombstones(root string) error { return backup.RemovePruneTombstones(root) }

func removeDirectoryPruneTombstones(directory string, entries []os.DirEntry) error {
	return backup.RemoveDirectoryPruneTombstones(directory, entries)
}
