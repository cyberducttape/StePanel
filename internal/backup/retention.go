package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/cyberducttape/StePanel/internal/accounts"
	h "github.com/cyberducttape/StePanel/internal/helper"
)

// Backup retention and staging hygiene: the flock that marks a staging
// directory as owned by a running backup, removal of abandoned stages,
// per-site pruning, and crash-safe deletion through tombstones.

// MaxManifestBytes bounds every backup manifest read.
const MaxManifestBytes = 8 << 20

// StageLockName is the flock file inside a backup staging directory.
const StageLockName = ".stepanel-stage.lock"

// AcquireStageLock takes the exclusive lock that marks stage as active.
func AcquireStageLock(stage string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(stage, StageLockName), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

// ReleaseStageLock unlocks and closes a lock from AcquireStageLock; nil is a no-op.
func ReleaseStageLock(lock *os.File) error {
	if lock == nil {
		return nil
	}
	err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if closeErr := lock.Close(); err == nil {
		err = closeErr
	}
	return err
}

// CleanupStages removes abandoned backup staging directories left by a
// process crash. A completed backup is atomically renamed away from the
// .backup-* namespace, so an old directory in that namespace cannot represent
// a publishable backup. Keep recent directories to avoid racing an operation
// that started before a restart; the next startup will remove them once they
// exceed the retention window.
func CleanupStages(root string, maxAge time.Duration) error {
	if filepath.Clean(root) == "." || maxAge <= 0 {
		return errors.New("invalid backup stage cleanup policy")
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cutoff := time.Now().Add(-maxAge)
	removed := false
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), ".backup-") {
			continue
		}
		lockPath := filepath.Join(root, entry.Name(), StageLockName)
		var ownedLock *os.File
		lock, lockErr := os.OpenFile(lockPath, os.O_RDWR, 0600)
		if lockErr == nil {
			lockErr = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if lockErr != nil {
				_ = lock.Close()
				if errors.Is(lockErr, syscall.EWOULDBLOCK) || errors.Is(lockErr, syscall.EAGAIN) {
					continue // An active backup owns this stage.
				}
				return fmt.Errorf("inspect backup staging ownership %s: %w", entry.Name(), lockErr)
			}
			// The stage is not active. Keep the lock while removing it so a
			// concurrently starting cleanup/backup cannot race this decision.
			ownedLock = lock
		} else if !errors.Is(lockErr, os.ErrNotExist) {
			return fmt.Errorf("inspect backup staging ownership %s: %w", entry.Name(), lockErr)
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect backup staging directory %s: %w", entry.Name(), err)
		}
		if info.ModTime().After(cutoff) {
			_ = ReleaseStageLock(ownedLock)
			continue
		}
		removeErr := os.RemoveAll(filepath.Join(root, entry.Name()))
		if releaseErr := ReleaseStageLock(ownedLock); removeErr == nil {
			removeErr = releaseErr
		}
		if removeErr != nil {
			return fmt.Errorf("remove abandoned backup staging directory %s: %w", entry.Name(), removeErr)
		}
		removed = true
	}
	if removed {
		return syncDirectory(root)
	}
	return nil
}

// RetentionReport lists entries one retention run kept because their
// ownership could not be established. They are never deleted automatically.
type RetentionReport struct {
	// Unattributed holds the first MaxReportedUnattributed names.
	Unattributed []string
	// UnattributedCount counts every such entry.
	UnattributedCount int
	firstCause        error
}

// MaxReportedUnattributed bounds the names carried in a report and
// in its log line.
const MaxReportedUnattributed = 20

func (r *RetentionReport) addUnattributed(name string, cause error) {
	r.UnattributedCount++
	if r.firstCause == nil {
		r.firstCause = fmt.Errorf("%s: %w", name, cause)
	}
	if len(r.Unattributed) < MaxReportedUnattributed {
		r.Unattributed = append(r.Unattributed, name)
	}
}

// logSummary writes one bounded line per run, however many entries were
// kept, so a damaged inventory cannot grow the log by its size every run.
func (r *RetentionReport) logSummary(site string) {
	if r.UnattributedCount == 0 {
		return
	}
	log.Printf("backup retention for %s kept %d entries whose ownership could not be established (first %d: %s; first cause: %v)", site, r.UnattributedCount, len(r.Unattributed), strings.Join(r.Unattributed, ", "), r.firstCause)
}

// PruneSite retains the newest manifest-dated backups and explicitly
// protects protectedVerifiedName, which must be the basename of the backup
// that just passed archive verification. The protected artifact takes one
// slot within keep, regardless of host clock ordering.
//
// Retention reads only the site's own backup directory, so its cost does not
// grow with other sites' backups, and one site's damaged backup cannot stop
// retention for any other site. Only entries whose manifest proves they
// belong to this site are ever deleted; entries whose owner cannot be read,
// or that name another site, are kept and returned in the report.
func PruneSite(root, siteName string, keep int, protectedVerifiedName string, afterRetire func()) (RetentionReport, error) {
	var report RetentionReport
	if accounts.SafeName(siteName) == "" || keep < 1 || (protectedVerifiedName != "" && !ValidName(protectedVerifiedName)) {
		return report, errors.New("invalid backup retention policy")
	}
	// From here on root is the site's backup directory.
	root, err := SiteDirectory(root, siteName)
	if err != nil {
		return report, err
	}
	// One listing of the site's directory serves both steps.
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) && protectedVerifiedName == "" {
		return report, nil
	}
	if err != nil {
		return report, err
	}
	defer report.logSummary(siteName)
	if err := RemoveDirectoryPruneTombstones(root, entries); err != nil {
		return report, err
	}
	type candidate struct {
		name, path string
		createdAt  time.Time
	}
	items := []candidate{}
	protectedFound := protectedVerifiedName == ""
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name()[0] == '.' {
			continue
		}
		namedFor := NameSite(entry.Name())
		if namedFor != "" && namedFor != siteName {
			report.addUnattributed(entry.Name(), fmt.Errorf("named for site %q in %s's backup directory", namedFor, siteName))
			continue
		}
		path := filepath.Join(root, entry.Name())
		// Retention must still be able to remove stale artifacts when their
		// archive is damaged; full manifest/archive validation belongs to the
		// inventory and restore paths.
		manifestPath, pathErr := h.SafePath(path, "manifest.json")
		var manifestFile *os.File
		var openErr error
		if pathErr == nil {
			manifestFile, _, openErr = h.OpenRegularNoFollow(manifestPath, nil)
		} else {
			openErr = pathErr
		}
		var data []byte
		var readErr error
		if openErr == nil {
			data, readErr = io.ReadAll(io.LimitReader(manifestFile, MaxManifestBytes+1))
			if closeErr := manifestFile.Close(); readErr == nil {
				readErr = closeErr
			}
			if readErr == nil && len(data) > MaxManifestBytes {
				readErr = errors.New("backup manifest exceeds size limit")
			}
		} else {
			readErr = openErr
		}
		var manifest struct {
			Site      string    `json:"site"`
			CreatedAt time.Time `json:"created_at"`
		}
		if readErr == nil {
			readErr = json.Unmarshal(data, &manifest)
		}
		if readErr != nil {
			report.addUnattributed(entry.Name(), readErr)
			continue
		}
		if accounts.SafeName(manifest.Site) == "" {
			report.addUnattributed(entry.Name(), errors.New("manifest has no valid site"))
			continue
		}
		if namedFor != "" && manifest.Site != namedFor {
			report.addUnattributed(entry.Name(), fmt.Errorf("named for site %q but manifest names %q", namedFor, manifest.Site))
			continue
		}
		if manifest.Site == siteName {
			if manifest.CreatedAt.IsZero() {
				return report, fmt.Errorf("backup retention cannot establish creation order for %q: manifest has no created_at; operator review required", entry.Name())
			}
			items = append(items, candidate{name: entry.Name(), path: path, createdAt: manifest.CreatedAt})
			if entry.Name() == protectedVerifiedName {
				protectedFound = true
			}
		}
	}
	if !protectedFound {
		return report, fmt.Errorf("verified backup %q for site %s is missing from retention inventory; no backups pruned", protectedVerifiedName, siteName)
	}
	sort.Slice(items, func(i, j int) bool {
		// The just-created artifact has already passed strict verification in
		// the backup workflow. Protect it independently of wall-clock ordering:
		// host clock corrections must not make retention delete its own recovery
		// point.
		if items[i].name == protectedVerifiedName {
			return items[j].name != protectedVerifiedName
		}
		if items[j].name == protectedVerifiedName {
			return false
		}
		if !items[i].createdAt.Equal(items[j].createdAt) {
			return items[i].createdAt.After(items[j].createdAt)
		}
		if items[i].name != items[j].name {
			return items[i].name > items[j].name
		}
		return false
	})
	if len(items) <= keep {
		return report, syncDirectory(root)
	}
	for _, item := range items[keep:] {
		if err := Discard(root, item.name, afterRetire); err != nil {
			return report, err
		}
	}
	return report, syncDirectory(root)
}

// PruneTombstonePrefix names a backup that retention has taken out of
// the inventory but not yet finished deleting. The leading dot keeps it out
// of every backup listing.
const PruneTombstonePrefix = ".pruning-"

// Discard removes one backup so that a crash or power loss at any
// point leaves either the whole backup or none of it in the inventory: it is
// renamed to a tombstone (one atomic, durable step), then deleted. Deleting
// in place could leave a backup without its manifest, and retention refuses
// to prune a directory whose owner it cannot read.
func Discard(root, name string, afterRetire func()) error {
	if !ValidName(name) {
		return fmt.Errorf("refusing to discard invalid backup name %q", name)
	}
	tombstone := filepath.Join(root, PruneTombstonePrefix+name)
	if err := os.Rename(filepath.Join(root, name), tombstone); err != nil {
		return fmt.Errorf("retire backup %s: %w", name, err)
	}
	if err := syncDirectory(root); err != nil {
		return fmt.Errorf("record retirement of backup %s: %w", name, err)
	}
	if afterRetire != nil {
		afterRetire()
	}
	if err := os.RemoveAll(tombstone); err != nil {
		return fmt.Errorf("delete retired backup %s: %w", name, err)
	}
	return nil
}

// RemovePruneTombstones finishes every deletion an interrupted retention
// left, for all sites, including tombstones an earlier release left in the
// backup root itself. Startup runs it once; retention runs finish only their
// own site's directory.
func RemovePruneTombstones(root string) error {
	directories := []string{root}
	sites, err := SiteNames(root)
	if err != nil {
		return err
	}
	for _, site := range sites {
		directory, err := SiteDirectory(root, site)
		if err != nil {
			return err
		}
		directories = append(directories, directory)
	}
	for _, directory := range directories {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		if err := RemoveDirectoryPruneTombstones(directory, entries); err != nil {
			return err
		}
	}
	return nil
}

// RemoveDirectoryPruneTombstones finishes the deletions an interrupted
// retention left in one directory.
func RemoveDirectoryPruneTombstones(directory string, entries []os.DirEntry) error {
	removed := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), PruneTombstonePrefix) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(directory, entry.Name())); err != nil {
			return fmt.Errorf("finish deleting retired backup %s: %w", entry.Name(), err)
		}
		removed = true
	}
	if removed {
		return syncDirectory(directory)
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	err = directory.Sync()
	if closeErr := directory.Close(); err == nil {
		err = closeErr
	}
	return err
}
