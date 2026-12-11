package stepanel

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cyberducttape/StePanel/internal/backup"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

// Type aliases for backward compatibility
type BackupEntry = backup.BackupEntry
type BackupManifest = backup.BackupManifest
type BackupResult = backup.BackupResult

type SiteBackupSummary struct {
	Site               string               `json:"site"`
	BackupCount        int                  `json:"backup_count"`
	LatestBackup       *BackupBrief         `json:"latest_backup,omitempty"`
	LastVerifiedBackup *VerifiedBackupBrief `json:"last_verified_backup,omitempty"`
	VerificationState  string               `json:"verification_state"`
}

type BackupBrief struct {
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	VerifiedAt *time.Time `json:"verified_at,omitempty"`
}

type VerifiedBackupBrief struct {
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	VerifiedAt time.Time `json:"verified_at"`
}

const maxBackupBytes = backup.MaxBackupBytes

// Backup manifests contain one bounded record per archived path. Keep the
// verifier's memory contract aligned with retention and reject oversized
// metadata before JSON decoding.
const maxBackupManifestBytes = backup.MaxManifestBytes

// backupVerificationCache stores recent verification results for backup listing
// only. Restore and other trust-sensitive paths must use VerifySiteBackupStrict,
// which never consults this cache.
//
// Key: backup directory path
// Value: verification result + timestamp
// Cache TTL: 5 minutes
// Eviction: oldest entries when cache exceeds 1000 entries
type verificationCacheEntry struct {
	VerifiedAt  time.Time
	Consistency string
	Checksum    string
	CachedAt    time.Time
}

var (
	backupVerificationCache = make(map[string]verificationCacheEntry)
	backupCacheMu           sync.Mutex // Protects concurrent access to cache
	verificationCacheTTL    = 5 * time.Minute
	maxCacheEntries         = 1000
)

func (a *App) backups(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if !a.requireCustomerScope(w, r, "backup:read") {
			return
		}
		site := strings.TrimSpace(r.URL.Query().Get("site"))
		if site != "" {
			site = safeUser(site)
			if site == "" {
				http.Error(w, "invalid site", http.StatusUnprocessableEntity)
				return
			}
		}
		limit := 100
		if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
			parsed, parseErr := strconv.Atoi(rawLimit)
			if parseErr != nil || parsed < 1 || parsed > 500 {
				http.Error(w, "limit must be between 1 and 500", http.StatusUnprocessableEntity)
				return
			}
			limit = parsed
		}
		if !a.Auth.IsAdministrator(r) {
			username := a.Auth.UsernameForRequest(r)
			if site == "" {
				backups := []BackupResult{}
				if a.Accounts != nil {
					assignedSites, err := a.Accounts.GetSitesWithError(username)
					if err != nil {
						http.Error(w, "unable to inspect site assignments", http.StatusInternalServerError)
						return
					}
					// One scan, newest first across every site: listing each site
					// separately rescanned the whole backup root per site and let
					// one busy site push the others' newest backups off the page.
					authorized := make([]SiteCapability, 0, len(assignedSites))
					for _, assignedSite := range assignedSites {
						if access, ok := a.authorizeSite(r, assignedSite); ok {
							authorized = append(authorized, access)
						}
					}
					backups, err = listBackupsPageForSites(a.Config.BackupRoot, authorized, limit, a.Config.backupVerificationKeys()...)
					if err != nil {
						http.Error(w, "unable to inspect backups", http.StatusInternalServerError)
						return
					}
				}
				writeJSON(w, http.StatusOK, map[string]any{"backups": backups})
				return
			}
			access, ok := a.requireSiteAccess(w, r, site, "site is not assigned to this account", http.StatusForbidden)
			if !ok {
				return
			}
			manifests, err := listBackupsPage(a.Config.BackupRoot, access, limit, a.Config.backupVerificationKeys()...)
			if err != nil {
				http.Error(w, "unable to inspect backups", http.StatusInternalServerError)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"backups": manifests})
			return
		}
		manifests, err := listBackupsPageUnscoped(a.Config.BackupRoot, site, limit, a.Config.backupVerificationKeys()...)
		if err != nil {
			http.Error(w, "unable to inspect backups", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"backups": manifests})
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		var input struct {
			Site             string `json:"site"`
			IncludeDatabases bool   `json:"include_databases"`
		}
		if err := decodeJSON(w, r, 4096, &input); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		input.Site = safeUser(input.Site)
		if input.Site == "" {
			http.Error(w, "invalid site", http.StatusUnprocessableEntity)
			return
		}
		access, ok := a.requireSiteAccess(w, r, input.Site, "site is not assigned to this account", http.StatusForbidden)
		if !ok {
			return
		}
		if !a.Auth.HasRequiredCustomerScope(r, "backup:create") {
			http.Error(w, "API token lacks the backup:create scope", http.StatusForbidden)
			return
		}
		if input.IncludeDatabases && a.Config.DBCtl == "" {
			if !a.localPreview() {
				http.Error(w, "managed database backup requires the local database helper", http.StatusUnprocessableEntity)
				return
			}
			// The loopback preview has no database helper, so none of its
			// sites can have a managed database: record a files-only backup
			// rather than failing the first backup a new user tries.
			input.IncludeDatabases = false
		}
		publicRoot, pathErr := siteDocRoot(a.Config, input.Site)
		if pathErr != nil {
			http.Error(w, "invalid site", http.StatusUnprocessableEntity)
			return
		}
		if info, err := os.Stat(publicRoot); err != nil || !info.IsDir() {
			http.Error(w, "site document root does not exist", http.StatusUnprocessableEntity)
			return
		}
		if err := os.MkdirAll(a.Config.BackupRoot, 0750); err != nil {
			http.Error(w, "backup root is unavailable", http.StatusInternalServerError)
			return
		}
		if free, err := availableBytes(a.Config.BackupRoot); err == nil && free < a.Config.MinFreeBytes {
			http.Error(w, "insufficient free space for backup", http.StatusInsufficientStorage)
			return
		}
		payload, err := json.Marshal(durableBackupRequest{Site: input.Site, IncludeDatabases: input.IncludeDatabases, Actor: a.Auth.UsernameForRequest(r), TenantID: access.TenantID(), TenantBound: a.Accounts != nil})
		if err != nil {
			http.Error(w, "could not encode backup job", http.StatusInternalServerError)
			return
		}
		job, _, err := a.Jobs.EnqueueIdempotent("site.backup", input.Site, operationKey, payload, 3)
		if err != nil {
			writeJobEnqueueError(w, err, "could not persist backup job")
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": filepath.Join("/api/jobs", job.ID)})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *App) backupSummaries(w http.ResponseWriter, r *http.Request) {
	if !a.requireCustomerScope(w, r, "backup:read") {
		return
	}
	var sites []SiteCapability
	if a.Auth.IsAdministrator(r) {
		names, err := backup.SiteNames(a.Config.BackupRoot)
		if err != nil {
			http.Error(w, "unable to inspect backup sites", http.StatusInternalServerError)
			return
		}
		sites = make([]SiteCapability, 0, len(names))
		for _, name := range names {
			sites = append(sites, AuthorizedSite{site: name})
		}
	} else {
		names, err := a.Accounts.GetSitesWithError(a.Auth.UsernameForRequest(r))
		if err != nil {
			http.Error(w, "unable to inspect site assignments", http.StatusInternalServerError)
			return
		}
		sites = make([]SiteCapability, 0, len(names))
		for _, name := range names {
			if access, ok := a.authorizeSite(r, name); ok {
				sites = append(sites, access)
			}
		}
	}
	summaries, err := latestBackupSummariesForSites(a.Config.BackupRoot, sites, a.Config.backupVerificationKeys()...)
	if err != nil {
		http.Error(w, "unable to inspect backup summaries", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"summaries": summaries})
}

func CreateSiteBackup(cfg Config, site SiteCapability, includeDatabases bool) (result BackupResult, returnErr error) {
	return CreateSiteBackupContext(context.Background(), cfg, site, includeDatabases)
}

// CreateSiteBackupContext creates a verified backup while honoring ctx at
// every filesystem and publication boundary. Lock-protected callers must use
// this form so a fenced mutation lease cannot continue publishing a backup
// after another process has taken over the resource.
func CreateSiteBackupContext(ctx context.Context, cfg Config, site SiteCapability, includeDatabases bool) (result BackupResult, returnErr error) {
	return createSiteBackupContext(ctx, cfg, site, includeDatabases, nil)
}

func createSiteBackupContext(ctx context.Context, cfg Config, site SiteCapability, includeDatabases bool, ledger *capacityLedger) (result BackupResult, returnErr error) {
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if cfg.Production && includeDatabases && (ledger == nil || ledger.db == nil) {
		return result, errors.New("production database backups require the durable capacity ledger")
	}
	siteName := site.Site()
	if safeUser(siteName) == "" {
		return result, errors.New("invalid backup site")
	}
	publicRoot, err := siteDocRoot(cfg, siteName)
	if err != nil {
		return result, err
	}
	siteBytes, err := backup.ValidateTree(publicRoot, maxBackupBytes)
	if err != nil {
		return result, fmt.Errorf("validate backup tree: %w", err)
	}
	if err := os.MkdirAll(cfg.BackupRoot, 0750); err != nil {
		return result, err
	}
	tempDir, err := os.MkdirTemp(cfg.BackupRoot, ".backup-")
	if err != nil {
		return result, err
	}
	defer func() {
		if returnErr != nil {
			_ = os.RemoveAll(tempDir)
		}
	}()
	if err := os.Chmod(tempDir, 0700); err != nil {
		return result, err
	}
	stageLock, err := acquireBackupStageLock(tempDir)
	if err != nil {
		return result, fmt.Errorf("lock backup staging directory: %w", err)
	}
	defer func() { _ = releaseBackupStageLock(stageLock) }()
	reservation, err := reserveBackupCapacity(cfg, tempDir, ledger, siteBytes)
	if err != nil {
		return result, err
	}
	defer reservation.release()
	quiesced, resume, err := quiesceWordPressForBackup(ctx, cfg, siteName, publicRoot)
	if err != nil {
		return result, err
	}
	defer func() {
		// A site left in maintenance mode is an outage, so the failure is
		// reported even when the backup itself already failed. The durable
		// maintenance record stays, and recoverWordPressMaintenance retries.
		if resumeErr := resume(); resumeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("WordPress site %s is still in maintenance mode after the backup: %w", siteName, resumeErr))
		}
	}()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := failureInjection("backup", "init"); err != nil {
		return result, err
	}
	processKillInjection("backup", "init")
	archivePath := filepath.Join(tempDir, "backup.tar.gz")
	archive, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return result, err
	}
	gz := gzip.NewWriter(archive)
	tw := tar.NewWriter(gz)
	consistency := backup.ConsistencyCrashConsistent
	applicationConsistency := backup.ApplicationConsistencyNotVerified
	if quiesced {
		// WordPress maintenance mode controls ordinary web requests only. It
		// does not stop cron, WP-CLI, PHP workers, or independent database
		// writers, so it must not be advertised as application-quiesced.
		consistency = backup.ConsistencyWebRequestsQuiesced
		applicationConsistency = backup.ApplicationConsistencyWebQuiesced
	}
	manifest := BackupManifest{Version: 1, Site: siteName, CreatedAt: time.Now().UTC(), Archive: "backup.tar.gz", Databases: []string{}, Entries: []BackupEntry{}, Consistency: consistency, FilesystemConsistency: backup.FilesystemConsistencyCrashConsistent, DatabaseConsistency: backup.DatabaseConsistencyNotIncluded, ApplicationConsistency: applicationConsistency, WebRequestsQuiesced: quiesced}
	var uncompressedBytes int64
	closeArchive := func() error {
		if err := tw.Close(); err != nil {
			_ = gz.Close()
			_ = archive.Close()
			return err
		}
		if err := gz.Close(); err != nil {
			_ = archive.Close()
			return err
		}
		if err := archive.Sync(); err != nil {
			_ = archive.Close()
			return err
		}
		return archive.Close()
	}
	abortArchive := func(cause error) error {
		if closeErr := closeArchive(); closeErr != nil {
			return errors.Join(cause, fmt.Errorf("finalize backup archive: %w", closeErr))
		}
		return cause
	}
	maxEntries := cfg.MaxEntries
	if maxEntries <= 0 {
		maxEntries = 1000000
	}
	if err := addBackupTreeContext(ctx, tw, publicRoot, "site/public", maxEntries, &uncompressedBytes, &manifest); err != nil {
		return result, abortArchive(err)
	}
	if includeDatabases {
		if err := ctx.Err(); err != nil {
			return result, abortArchive(err)
		}
		databases, err := managedDatabasesForSiteContext(ctx, cfg, siteName)
		if err != nil {
			return result, abortArchive(err)
		}
		dumpEstimates, err := managedDatabaseDumpEstimatesContext(ctx, cfg, siteName, databases)
		if err != nil {
			return result, abortArchive(err)
		}
		for dbIndex, database := range databases {
			if err := ctx.Err(); err != nil {
				return result, abortArchive(err)
			}
			if len(manifest.Entries) >= maxEntries {
				return result, abortArchive(errors.New("backup contains too many entries"))
			}
			// Database identifiers belong in the archive manifest, not in a
			// filesystem path. Use a locally generated ordinal for staging.
			dumpPath := filepath.Join(tempDir, fmt.Sprintf("database-%06d.dump", dbIndex))
			predicted := dumpEstimates[database]
			if predicted == 0 {
				predicted = backupDatabaseReservation
			}
			// The SQL dump and its archive representation coexist until the
			// dump file is removed. Reserve both before invoking the dump helper.
			if err := reservation.grow(tempDir, backupDatabasePeakReservation(predicted)); err != nil {
				return result, abortArchive(fmt.Errorf("reserve database dump %s: %w", database, err))
			}
			streamingReserved, err := dumpManagedDatabaseContext(ctx, cfg, database, dumpPath, reservation, predicted)
			if err != nil {
				return result, abortArchive(err)
			}
			info, statErr := os.Stat(dumpPath)
			if statErr != nil {
				return result, abortArchive(statErr)
			}
			measured := uint64(info.Size())
			if measured > predicted && !streamingReserved {
				delta := measured - predicted
				if err := reservation.grow(tempDir, saturatingAdd(delta, delta)); err != nil {
					return result, abortArchive(fmt.Errorf("adjust database dump %s capacity: %w", database, err))
				}
			} else if measured < predicted {
				delta := predicted - measured
				if err := reservation.shrink(tempDir, saturatingAdd(delta, delta)); err != nil {
					return result, abortArchive(fmt.Errorf("release database dump %s capacity: %w", database, err))
				}
			}
			if err := addBackupFileExpectedContext(ctx, tw, dumpPath, "databases/"+database+".dump", &uncompressedBytes, &manifest, nil); err != nil {
				return result, abortArchive(err)
			}
			if err := os.Remove(dumpPath); err != nil {
				return result, abortArchive(err)
			}
			// The dump file is gone, so retain only the archive-side hold for
			// this database until the archive itself is published or discarded.
			if err := reservation.shrink(tempDir, measured); err != nil {
				return result, abortArchive(fmt.Errorf("release database dump %s staging capacity: %w", database, err))
			}
			manifest.Databases = append(manifest.Databases, database)
		}
		if len(manifest.Databases) > 0 {
			manifest.DatabaseConsistency = backup.DatabaseConsistencyLogicalDump
		}
	}
	if err := ctx.Err(); err != nil {
		return result, abortArchive(err)
	}
	if err := closeArchive(); err != nil {
		return result, err
	}
	processKillInjection("backup", "archive")
	if err := failureInjection("backup", "archive"); err != nil {
		return result, err
	}
	archiveInfo, err := os.Stat(archivePath)
	if err != nil {
		return result, err
	}
	manifest.Bytes = archiveInfo.Size()
	manifest.ArchiveSHA256, err = fileSHA256(archivePath)
	if err != nil {
		return result, err
	}
	if err := failureInjection("backup", "verify"); err != nil {
		return result, err
	}
	processKillInjection("backup", "verify")
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := VerifyBackupArchive(archivePath, manifest); err != nil {
		return result, fmt.Errorf("verify completed backup: %w", err)
	}
	if cfg.BackupEncryptionKey != "" {
		encryptedPath := filepath.Join(tempDir, "backup.tar.gz.enc")
		keyID, err := backup.EncryptArchive(archivePath, encryptedPath, cfg.BackupEncryptionKey)
		if err != nil {
			return result, fmt.Errorf("encrypt backup archive: %w", err)
		}
		if err := os.Remove(archivePath); err != nil {
			return result, fmt.Errorf("remove plaintext backup archive: %w", err)
		}
		archivePath = encryptedPath
		manifest.Archive = "backup.tar.gz.enc"
		manifest.Encryption = backup.EncryptionScheme
		manifest.EncryptionKeyID = keyID
		archiveInfo, err = os.Stat(archivePath)
		if err != nil {
			return result, err
		}
		manifest.Bytes = archiveInfo.Size()
		manifest.ArchiveSHA256, err = fileSHA256(archivePath)
		if err != nil {
			return result, err
		}
		if err := VerifyBackupArchiveWithKey(archivePath, manifest, cfg.backupDecryptionKeys()); err != nil {
			return result, fmt.Errorf("verify encrypted backup: %w", err)
		}
	}
	manifest.VerifiedAt = time.Now().UTC()
	manifest.ArchiveVerified = true
	manifest.DatabaseDumpVerified = len(manifest.Databases) > 0
	if err := writeBackupManifest(tempDir, manifest, cfg.BackupSigningKey); err != nil {
		return result, err
	}
	if err := writeSyncedFile(tempDir, manifest.Archive+".sha256", []byte(manifest.ArchiveSHA256+"  "+manifest.Archive+"\n"), 0600); err != nil {
		return result, err
	}
	if err := syncDirectory(tempDir); err != nil {
		return result, err
	}
	finalName := manifest.CreatedAt.Format("20060102-150405.000000000") + "-" + siteName
	siteDirectory, err := ensureBackupSiteDirectory(cfg.BackupRoot, siteName)
	if err != nil {
		return result, fmt.Errorf("prepare site backup directory: %w", err)
	}
	finalPath := filepath.Join(siteDirectory, finalName)
	if err := failureInjection("backup", "commit"); err != nil {
		return result, err
	}
	processKillInjection("backup", "commit")
	if err := ctx.Err(); err != nil {
		return result, err
	}
	// The stage is in BACKUP_ROOT and the site directory below it, so the
	// publication is one rename on one filesystem.
	if err := publishStagedDirectory(tempDir, finalPath, siteDirectory); err != nil {
		return result, fmt.Errorf("publish backup: %w", err)
	}
	if err := os.Remove(filepath.Join(finalPath, backupStageLockName)); err != nil {
		return result, fmt.Errorf("remove backup staging lock after publish: %w", err)
	}
	if err := syncDirectory(finalPath); err != nil {
		return result, fmt.Errorf("persist backup staging lock removal: %w", err)
	}
	result = BackupResult{Site: siteName, Path: finalPath, ArchiveSHA256: manifest.ArchiveSHA256, Bytes: manifest.Bytes, Databases: manifest.Databases, CreatedAt: manifest.CreatedAt, VerifiedAt: manifest.VerifiedAt, Consistency: manifest.Consistency, ManifestSigned: cfg.BackupSigningKey != "", Encrypted: manifest.Encryption != ""}
	return result, nil
}

const backupDatabaseReservation = 64 << 20
const backupDatabaseArchiveOverhead = 1 << 20

func backupDatabasePeakReservation(dumpBytes uint64) uint64 {
	// Reserve the temporary dump and a second copy in the archive, with room
	// for gzip's bounded expansion and tar metadata.
	return saturatingAdd(saturatingAdd(dumpBytes, dumpBytes), backupDatabaseArchiveOverhead)
}

func reserveBackupCapacity(cfg Config, stagingPath string, ledger *capacityLedger, siteBytes int64) (*capacityReservation, error) {
	if ledger == nil {
		return nil, nil
	}
	estimate := saturatingAdd(uint64(siteBytes), 1<<20)
	if cfg.BackupEncryptionKey != "" {
		estimate = saturatingAdd(estimate, uint64(siteBytes))
	}
	// Database dumps are reserved individually immediately before each dump,
	// using inventory estimates. Do not reserve one shared allowance here: it
	// undercounts several smaller databases and permits aggregate overcommit.
	return ledger.reserve(cfg, "backup", stagingPath, []capacityDemand{{Path: stagingPath, Bytes: estimate}})
}

// quiesceWordPressForBackup uses the site's existing mutation lock together
// with WordPress maintenance mode when both wp-cli and WordPress are present.
// Non-WordPress sites retain the explicit crash-consistent contract. wp-cli
// runs as the site's isolated user (see runWordPress).
func quiesceWordPressForBackup(parent context.Context, cfg Config, site, publicRoot string) (bool, func() error, error) {
	noop := func() error { return nil }
	if cfg.WPCLI == "" || !commandAvailable(cfg.WPCLI) {
		return false, noop, nil
	}
	if _, err := os.Stat(filepath.Join(publicRoot, "wp-config.php")); err != nil {
		if os.IsNotExist(err) {
			return false, noop, nil
		}
		return false, noop, err
	}
	status, err := runWordPress(parent, cfg, rootbroker.WordPressRequest{Action: "maintenance-status", Site: site})
	if err != nil {
		// A broken WordPress install must not block its own backup; the
		// manifest records the weaker crash-consistent guarantee instead.
		log.Printf("backup of %s is crash-consistent: WordPress maintenance-mode state unavailable: %v", site, err)
		return false, noop, nil
	}
	if status.Active {
		// Maintenance mode was already on and is not ours to turn off.
		return true, noop, nil
	}
	// Record ownership durably before activating, so an interrupted backup
	// can never leave the site down without a record to recover from.
	if err := recordWordPressMaintenance(cfg, site); err != nil {
		log.Printf("backup of %s is crash-consistent: cannot record WordPress maintenance ownership: %v", site, err)
		return false, noop, nil
	}
	resume := func() error { return endWordPressMaintenance(parent, cfg, site) }
	if _, err := runWordPress(parent, cfg, rootbroker.WordPressRequest{Action: "maintenance-activate", Site: site}); err != nil {
		// Activation may have taken effect before the error; undo it.
		if resumeErr := resume(); resumeErr != nil {
			return false, noop, fmt.Errorf("WordPress maintenance activation failed and could not be undone: %w", errors.Join(err, resumeErr))
		}
		log.Printf("backup of %s is crash-consistent: %v", site, err)
		return false, noop, nil
	}
	return true, resume, nil
}

func addBackupTreeContext(ctx context.Context, tw *tar.Writer, root, prefix string, maxEntries int, totalBytes *int64, manifest *BackupManifest) error {
	entries := 0
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		entries++
		if entries > maxEntries {
			return errors.New("backup contains too many filesystem entries")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("backup refuses symlink %s", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := prefix
		if rel != "." {
			name = filepath.ToSlash(filepath.Join(prefix, rel))
		}
		if info.IsDir() {
			header, err := tar.FileInfoHeader(info, "")
			if err != nil {
				return err
			}
			header.Name = name + "/"
			header.Uid, header.Gid, header.Uname, header.Gname = 0, 0, "", ""
			return tw.WriteHeader(header)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup refuses special file %s", path)
		}
		// Keep the directory walk's inode identity through to the open. Site
		// files can be changed by their owning account while a backup is in
		// progress; accepting a replacement here would defeat the no-follow
		// validation performed above.
		return addBackupFileExpectedContext(ctx, tw, path, name, totalBytes, manifest, info)
	})
}

func addBackupFileExpectedContext(ctx context.Context, tw *tar.Writer, source, name string, totalBytes *int64, manifest *BackupManifest, expected os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, info, err := openRegularNoFollow(source, expected)
	if err != nil {
		return err
	}
	defer file.Close()
	if info.Size() < 0 || info.Size() > 2<<30 {
		return fmt.Errorf("backup entry %s exceeds the 2 GiB restore limit", name)
	}
	if *totalBytes+info.Size() > maxBackupBytes {
		return errors.New("backup exceeds the 20 GiB restore limit")
	}
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	header.Name = filepath.ToSlash(name)
	header.Uid, header.Gid, header.Uname, header.Gname = 0, 0, "", ""
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	hash := sha256.New()
	written, err := io.CopyN(io.MultiWriter(tw, hash), contextReader{ctx: ctx, reader: file}, info.Size())
	if err != nil {
		return err
	}
	manifest.Entries = append(manifest.Entries, BackupEntry{Path: header.Name, Size: written, SHA256: hex.EncodeToString(hash.Sum(nil))})
	*totalBytes += written
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func managedDatabasesForSiteContext(parent context.Context, cfg Config, site string) ([]string, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, helperConfigMutationTimeout)
	defer cancel()
	var output []byte
	var err error
	if cfg.Production {
		client, clientErr := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
		if clientErr != nil {
			return nil, fmt.Errorf("create database broker client: %w", clientErr)
		}
		response, executeErr := client.DBInventory(ctx)
		if executeErr != nil {
			return nil, fmt.Errorf("database inventory through root broker: %w", executeErr)
		}
		if !response.OK {
			return nil, errors.New(response.Error)
		}
		var details rootbroker.DBResponse
		if decodeErr := json.Unmarshal(response.Details, &details); decodeErr != nil {
			return nil, fmt.Errorf("decode database inventory response: %w", decodeErr)
		}
		output = []byte(details.Output)
	} else {
		output, err, _ = runAllowlistedHelperOutput(ctx, cfg, nil, cfg.DBCtl, "list", site)
	}
	if err != nil {
		return nil, fmt.Errorf("list managed databases: %w: %s", err, strings.TrimSpace(string(output)))
	}
	databases := []string{}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		name := fields[0]
		if cfg.Production && (len(fields) < 2 || fields[1] != site) {
			continue
		}
		if !validManagedDatabaseIdentifier(name, 64) {
			return nil, errors.New("database helper returned an invalid managed database")
		}
		databases = append(databases, name)
	}
	sort.Strings(databases)
	return databases, nil
}

// managedDatabaseDumpEstimatesContext returns a planning size for every
// database in a backup. The inventory reports current data/index bytes; a 2x
// factor allows for SQL serialization expansion and a fixed allowance covers
// schema and dump overhead. Production fails closed if inventory is incomplete.
func managedDatabaseDumpEstimatesContext(parent context.Context, cfg Config, site string, databases []string) (map[string]uint64, error) {
	estimates := make(map[string]uint64, len(databases))
	for _, database := range databases {
		estimates[database] = backupDatabaseReservation
	}
	if len(databases) == 0 {
		return estimates, nil
	}
	ctx, cancel := context.WithTimeout(parent, helperConfigMutationTimeout)
	defer cancel()
	var output []byte
	var err error
	if cfg.Production {
		client, clientErr := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
		if clientErr != nil {
			return nil, fmt.Errorf("create database broker client: %w", clientErr)
		}
		response, executeErr := client.DBInventory(ctx)
		if executeErr != nil {
			return nil, fmt.Errorf("database inventory through root broker: %w", executeErr)
		}
		if !response.OK {
			return nil, errors.New(response.Error)
		}
		var details rootbroker.DBResponse
		if decodeErr := json.Unmarshal(response.Details, &details); decodeErr != nil {
			return nil, fmt.Errorf("decode database inventory response: %w", decodeErr)
		}
		output = []byte(details.Output)
	} else {
		output, err, _ = runAllowlistedHelperOutput(ctx, cfg, nil, cfg.DBCtl, "inventory")
	}
	if err != nil {
		if !cfg.Production {
			// Development/test helpers may implement only list and dump. Keep
			// the per-database conservative allowance in that mode; production
			// installations must provide the authoritative inventory.
			return estimates, nil
		}
		return nil, fmt.Errorf("read managed database size inventory: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return parseManagedDatabaseDumpEstimates(site, databases, string(output), cfg.Production)
}

func parseManagedDatabaseDumpEstimates(site string, databases []string, output string, requireComplete bool) (map[string]uint64, error) {
	estimates := make(map[string]uint64, len(databases))
	allowed := make(map[string]struct{}, len(databases))
	for _, database := range databases {
		allowed[database] = struct{}{}
		estimates[database] = backupDatabaseReservation
	}
	seen := make(map[string]struct{}, len(databases))
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) == 0 {
			continue
		}
		if _, ok := allowed[fields[0]]; !ok {
			continue
		}
		if _, duplicate := seen[fields[0]]; duplicate && requireComplete {
			return nil, fmt.Errorf("managed database inventory duplicated %s", fields[0])
		}
		if len(fields) < 4 || fields[1] != site {
			if requireComplete {
				return nil, fmt.Errorf("managed database inventory has an invalid row for %s", fields[0])
			}
			continue
		}
		size, parseErr := strconv.ParseUint(fields[3], 10, 64)
		if parseErr != nil {
			if requireComplete {
				return nil, fmt.Errorf("managed database inventory has invalid size for %s", fields[0])
			}
			continue
		}
		estimates[fields[0]] = saturatingAdd(saturatingAdd(size, size), backupDatabaseArchiveOverhead)
		seen[fields[0]] = struct{}{}
	}
	if requireComplete {
		for database := range allowed {
			if _, ok := seen[database]; !ok {
				return nil, fmt.Errorf("managed database inventory omitted %s; refusing an unverified capacity estimate", database)
			}
		}
	}
	return estimates, nil
}

func createDatabaseSafetyBackupContext(ctx context.Context, cfg Config, database string, ledger *capacityLedger) (DatabaseSafetyBackup, error) {
	result := DatabaseSafetyBackup{Database: database, Created: time.Now().UTC()}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	root := filepath.Join(cfg.BackupRoot, ".database-deletions")
	if err := os.MkdirAll(root, 0700); err != nil {
		return result, err
	}
	temp, err := os.MkdirTemp(root, ".pending-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(temp)
	var reservation *capacityReservation
	if ledger != nil {
		reservation, err = ledger.reserve(cfg, "backup", temp, []capacityDemand{{Path: temp, Bytes: backupDatabasePeakReservation(backupDatabaseReservation)}})
		if err != nil {
			return result, err
		}
		defer reservation.release()
	} else if cfg.Production {
		return result, errors.New("production database safety backups require the durable capacity ledger")
	}
	// Keep externally sourced database identifiers out of staging paths.
	dump := filepath.Join(temp, "database.dump")
	if _, err := dumpManagedDatabaseContext(ctx, cfg, database, dump, reservation, backupDatabaseReservation); err != nil {
		return result, err
	}
	result.SHA256, err = fileSHA256(dump)
	if err != nil {
		return result, err
	}
	if err := writeSyncedFile(temp, "database.dump.sha256", []byte(result.SHA256+"  database.dump\n"), 0600); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	// The database name remains in the signed result metadata. Keep it out of
	// the filesystem destination name so the final rename depends only on a
	// timestamp and a locally generated request identifier.
	finalName := result.Created.Format("20060102-150405.000000000") + "-" + newRequestID()
	final, err := safePath(root, finalName)
	if err != nil {
		return result, fmt.Errorf("invalid database safety backup path: %w", err)
	}
	if err := syncDirectory(temp); err != nil {
		return result, err
	}
	if err := publishStagedDirectory(temp, final, root); err != nil {
		return result, fmt.Errorf("publish database safety backup: %w", err)
	}
	result.Path = final
	return result, nil
}

func dumpManagedDatabaseContext(parent context.Context, cfg Config, database, destination string, reservation *capacityReservation, expectedBytes uint64) (bool, error) {
	if !validManagedDatabaseIdentifier(database, 64) {
		return false, errors.New("invalid managed database")
	}
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(parent, helperBackupRestoreTimeout)
	defer cancel()
	if cfg.Production {
		if reservation == nil || reservation.id == "" || reservation.ledger == nil || reservation.ledger.db == nil {
			_ = out.Close()
			return false, errors.New("production database dump requires a durable capacity reservation")
		}
		// Production has no sudo: the root broker streams the dump into the
		// empty file created above, which it verifies before writing.
		if err := out.Close(); err != nil {
			return false, err
		}
		destination, err := filepath.Abs(destination)
		if err != nil {
			return false, err
		}
		client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
		if err != nil {
			return false, err
		}
		response, err := client.DBDumpToPath(ctx, database, destination, reservation.id, reservation.stagingPath, expectedBytes, reservation.reserve)
		if err != nil {
			return false, fmt.Errorf("dump managed database %s: %w", database, err)
		}
		if !response.OK {
			return false, fmt.Errorf("dump managed database %s: %s", database, response.Error)
		}
		var details rootbroker.DBResponse
		if err := json.Unmarshal(response.Details, &details); err != nil {
			return false, fmt.Errorf("decode database dump capacity result: %w", err)
		}
		if err := reservation.recordExternalGrowth(reservation.stagingPath, details.CapacityAddedBytes); err != nil {
			return false, err
		}
		return true, nil
	}
	cmd := helperCommandContext(ctx, cfg, cfg.DBCtl, "dump", database)
	var stderr strings.Builder
	cmd.Stdout = out
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr == nil {
		runErr = out.Sync()
	}
	if closeErr := out.Close(); runErr == nil {
		runErr = closeErr
	}
	if runErr != nil {
		return false, fmt.Errorf("dump managed database %s: %w: %s", database, runErr, strings.TrimSpace(stderr.String()))
	}
	return false, nil
}

func fileSHA256(path string) (string, error) {
	file, _, err := openRegularNoFollow(path, nil)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// getBackupVerificationFromCache returns cached verification result if valid
func getBackupVerificationFromCache(path string) (verificationCacheEntry, bool) {
	backupCacheMu.Lock()
	defer backupCacheMu.Unlock()

	entry, ok := backupVerificationCache[path]
	if !ok {
		return entry, false
	}
	// Check if cache entry is still valid (TTL)
	if time.Since(entry.CachedAt) > verificationCacheTTL {
		delete(backupVerificationCache, path)
		return entry, false
	}
	return entry, true
}

// setBackupVerificationCache stores verification result in cache
func setBackupVerificationCache(path, consistency, checksum string) {
	backupCacheMu.Lock()
	defer backupCacheMu.Unlock()

	// Simple LRU-ish eviction: delete oldest if cache is full
	if len(backupVerificationCache) >= maxCacheEntries {
		var oldest string
		var oldestTime time.Time
		for k, v := range backupVerificationCache {
			if oldestTime.IsZero() || v.CachedAt.Before(oldestTime) {
				oldest = k
				oldestTime = v.CachedAt
			}
		}
		if oldest != "" {
			delete(backupVerificationCache, oldest)
		}
	}

	backupVerificationCache[path] = verificationCacheEntry{
		VerifiedAt:  time.Now(),
		Consistency: consistency,
		Checksum:    checksum,
		CachedAt:    time.Now(),
	}
}

func VerifyBackupArchive(path string, manifest BackupManifest) error {
	return VerifyBackupArchiveWithKey(path, manifest, nil)
}

// VerifyBackupArchiveWithKey verifies an archive against its manifest. keys
// holds every configured backup encryption key, current first; encrypted
// archives are decrypted with whichever one the archive names.
func VerifyBackupArchiveWithKey(path string, manifest BackupManifest, keys []string) error {
	if manifest.Version != 1 || safeUser(manifest.Site) == "" || (manifest.Archive != "backup.tar.gz" && manifest.Archive != "backup.tar.gz.enc") || len(manifest.ArchiveSHA256) != sha256.Size*2 {
		return errors.New("invalid backup manifest metadata")
	}
	if manifest.Archive == "backup.tar.gz.enc" {
		if !backup.IsEncryptionScheme(manifest.Encryption) || !backup.HasKey(keys) {
			return errors.New("encrypted backup requires its encryption key")
		}
	} else if manifest.Encryption != "" || manifest.EncryptionKeyID != "" {
		return errors.New("plaintext backup has unexpected encryption metadata")
	}
	file, info, err := openRegularNoFollow(path, nil)
	if err != nil {
		return err
	}
	defer file.Close()
	if !info.Mode().IsRegular() || info.Size() != manifest.Bytes {
		return errors.New("archive size does not match manifest")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return fmt.Errorf("hash backup archive: %w", err)
	}
	archiveHash := hex.EncodeToString(hash.Sum(nil))
	if archiveHash != manifest.ArchiveSHA256 {
		return errors.New("archive checksum does not match manifest")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind backup archive: %w", err)
	}
	if manifest.Archive == "backup.tar.gz.enc" {
		return backup.WithDecryptedArchiveReader(file, keys, manifest.Encryption, func(archivePath string) error {
			plaintext, _, err := openRegularNoFollow(archivePath, nil)
			if err != nil {
				return err
			}
			defer plaintext.Close()
			return verifyBackupArchiveContents(plaintext, manifest)
		})
	}
	return verifyBackupArchiveContents(file, manifest)
}

func verifyBackupArchiveContents(input io.Reader, manifest BackupManifest) error {
	gz, err := gzip.NewReader(input)
	if err != nil {
		return err
	}
	defer gz.Close()
	expected := make(map[string]BackupEntry, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		if _, err := hex.DecodeString(entry.SHA256); err != nil || len(entry.SHA256) != sha256.Size*2 {
			return errors.New("manifest contains an invalid entry checksum")
		}
		if _, exists := expected[entry.Path]; exists || !safeArchivePath(entry.Path) || entry.Size < 0 || entry.Size > maxBackupBytes {
			return errors.New("manifest contains a duplicate or unsafe entry")
		}
		expected[entry.Path] = entry
	}
	seen := make(map[string]bool, len(expected))
	tr := tar.NewReader(gz)
	var total int64
	for count := 0; ; count++ {
		if count > 1000000 {
			return errors.New("backup archive contains too many entries")
		}
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if !safeArchivePath(header.Name) {
			return errors.New("backup archive contains an unsafe path")
		}
		if header.FileInfo().IsDir() {
			continue
		}
		//lint:ignore SA1019 legacy V7 archives use TypeRegA; accept it explicitly rather than relying on reader normalization.
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
			return errors.New("backup archive contains an unsupported entry type")
		}
		if header.Size < 0 || header.Size > maxBackupBytes {
			return errors.New("backup archive exceeds the verification limit")
		}
		entry, ok := expected[header.Name]
		if !ok || seen[header.Name] || entry.Size != header.Size {
			return fmt.Errorf("backup entry %s is unexpected or has the wrong size", header.Name)
		}
		if total > maxBackupBytes-header.Size {
			return errors.New("backup archive exceeds the verification limit")
		}
		total += header.Size
		hash := sha256.New()
		if copied, err := io.Copy(hash, tr); err != nil {
			return fmt.Errorf("read backup entry %s: %w", header.Name, err)
		} else if copied != header.Size {
			return fmt.Errorf("read backup entry %s: short entry (got %d bytes, want %d)", header.Name, copied, header.Size)
		}
		if hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
			return fmt.Errorf("backup entry %s checksum mismatch", header.Name)
		}
		seen[header.Name] = true
	}
	if len(seen) != len(expected) {
		return errors.New("backup archive is missing manifest entries")
	}
	return nil
}

func writeBackupManifest(root string, manifest BackupManifest, signingKey ...string) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open backup manifest directory: %w", err)
	}
	defer dir.Close()
	key := ""
	if len(signingKey) > 0 {
		key = signingKey[0]
	}
	if key != "" {
		manifest.SignatureAlgorithm = "HMAC-SHA256"
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > maxBackupManifestBytes {
		return fmt.Errorf("backup manifest exceeds size limit of %d bytes", maxBackupManifestBytes)
	}
	temp, err := os.CreateTemp(root, ".manifest-*.tmp")
	if err != nil {
		return err
	}
	tempName := filepath.Base(temp.Name())
	defer dir.Remove(tempName)
	// Set restrictive permissions immediately to protect backup manifest
	if err = temp.Chmod(0600); err != nil {
		temp.Close()
		return fmt.Errorf("secure backup manifest file permissions: %w", err)
	}
	// Write manifest data with proper permissions guaranteed
	payload := append(data, '\n')
	if written, writeErr := temp.Write(payload); writeErr != nil {
		temp.Close()
		return fmt.Errorf("write backup manifest: %w", writeErr)
	} else if written != len(payload) {
		temp.Close()
		return fmt.Errorf("write backup manifest: %w", io.ErrShortWrite)
	}
	if err = temp.Sync(); err != nil {
		temp.Close()
		return fmt.Errorf("sync backup manifest: %w", err)
	}
	if err = temp.Close(); err != nil {
		return fmt.Errorf("close backup manifest: %w", err)
	}
	if err := dir.Rename(tempName, "manifest.json"); err != nil {
		return err
	}
	if key != "" {
		signedData := append(append([]byte(nil), data...), '\n')
		if err := writeSyncedFile(root, "manifest.sig", []byte(backupManifestSignature(signedData, key)+"\n"), 0600); err != nil {
			return err
		}
	}
	return nil
}

func writeSyncedFile(directory, name string, data []byte, mode os.FileMode) error {
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return fmt.Errorf("refusing non-local synced file name %q", name)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return fmt.Errorf("open synced-file directory: %w", err)
	}
	defer root.Close()
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if written, writeErr := file.Write(data); writeErr != nil {
		err = writeErr
	} else if written != len(data) {
		err = io.ErrShortWrite
	} else {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// publishSyncDirectory is the parent-directory fsync used by
// publishStagedDirectory; tests replace it to inject I/O failures.
var publishSyncDirectory = syncDirectory

// PublishIndeterminateError reports that a staged directory was renamed to
// its final name, the parent directory could not be fsynced, and the rename
// could not be reversed. The published content is complete and still present
// at Path, but its directory entry may not survive power loss. Callers must
// surface this state instead of reporting a clean failure.
type PublishIndeterminateError struct {
	Path        string
	SyncErr     error
	RollbackErr error
}

func (e *PublishIndeterminateError) Error() string {
	return fmt.Sprintf("%s was published but is not durable (parent sync: %v) and could not be withdrawn (rollback: %v)", e.Path, e.SyncErr, e.RollbackErr)
}

func (e *PublishIndeterminateError) Unwrap() []error {
	return []error{e.SyncErr, e.RollbackErr}
}

// publishStagedDirectory renames a fully synced staged directory to final
// and fsyncs parent so the new directory entry is durable. When the parent
// fsync fails the rename is reversed so a failed result never leaves a
// half-committed publication behind; if the reversal itself fails, a
// *PublishIndeterminateError names the path that remains published.
func publishStagedDirectory(staged, final, parent string) error {
	if err := os.Rename(staged, final); err != nil {
		return err
	}
	syncErr := publishSyncDirectory(parent)
	if syncErr == nil {
		return nil
	}
	if rollbackErr := os.Rename(final, staged); rollbackErr != nil {
		return &PublishIndeterminateError{Path: final, SyncErr: syncErr, RollbackErr: rollbackErr}
	}
	if err := publishSyncDirectory(parent); err != nil {
		return fmt.Errorf("sync parent directory: %w (rollback rename is also not durable: %v)", syncErr, err)
	}
	return fmt.Errorf("sync parent directory: %w", syncErr)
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

func readBackupManifestData(root string) (BackupManifest, []byte, error) {
	path, err := safePath(root, "manifest.json")
	if err != nil {
		return BackupManifest{}, nil, err
	}
	file, info, err := openRegularNoFollow(path, nil)
	if err != nil {
		return BackupManifest{}, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxBackupManifestBytes {
		_ = file.Close()
		return BackupManifest{}, nil, errors.New("backup manifest is not a bounded regular file")
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxBackupManifestBytes+1))
	closeErr := file.Close()
	if readErr == nil {
		readErr = closeErr
	}
	if readErr != nil {
		return BackupManifest{}, nil, readErr
	}
	if len(data) > maxBackupManifestBytes {
		return BackupManifest{}, nil, errors.New("backup manifest exceeds size limit")
	}
	var manifest BackupManifest
	if err := json.Unmarshal(data, &manifest); err != nil || manifest.Version != 1 || safeUser(manifest.Site) == "" || (manifest.Archive != "backup.tar.gz" && manifest.Archive != "backup.tar.gz.enc") || manifest.VerifiedAt.IsZero() || manifest.Bytes < 0 || len(manifest.ArchiveSHA256) != sha256.Size*2 {
		return BackupManifest{}, nil, errors.New("invalid backup manifest")
	}
	if _, err := hex.DecodeString(manifest.ArchiveSHA256); err != nil {
		return BackupManifest{}, nil, errors.New("invalid backup archive checksum")
	}
	archivePath, err := safePath(root, manifest.Archive)
	if err != nil {
		return BackupManifest{}, nil, errors.New("backup archive path escapes backup root")
	}
	archiveInfo, err := os.Stat(archivePath)
	if err != nil || !archiveInfo.Mode().IsRegular() || archiveInfo.Size() != manifest.Bytes {
		return BackupManifest{}, nil, errors.New("backup archive is missing or does not match its manifest")
	}
	return manifest, data, nil
}

func backupManifestSignature(data []byte, key string) string {
	derived := sha256.Sum256([]byte(key))
	h := hmac.New(sha256.New, derived[:])
	_, _ = h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func verifyBackupManifestSignature(root string, data []byte, manifest BackupManifest, signingKey string) error {
	signaturePath, err := safePath(root, "manifest.sig")
	if err != nil {
		return err
	}
	signatureFile, _, err := openRegularNoFollow(signaturePath, nil)
	if errors.Is(err, os.ErrNotExist) {
		if signingKey != "" || manifest.SignatureAlgorithm != "" {
			return errors.New("backup manifest signature is missing")
		}
		return nil
	}
	if err != nil {
		return err
	}
	signature, readErr := io.ReadAll(io.LimitReader(signatureFile, 4096+1))
	closeErr := signatureFile.Close()
	if readErr == nil {
		readErr = closeErr
	}
	if readErr != nil {
		return readErr
	}
	if len(signature) > 4096 {
		return errors.New("backup manifest signature exceeds limit")
	}
	if signingKey == "" {
		return errors.New("backup manifest is signed but STEPANEL_BACKUP_SIGNING_KEY is unavailable")
	}
	provided, err := hex.DecodeString(strings.TrimSpace(string(signature)))
	if err != nil || len(provided) != sha256.Size {
		return errors.New("backup manifest signature is malformed")
	}
	expected, _ := hex.DecodeString(backupManifestSignature(data, signingKey))
	if !hmac.Equal(provided, expected) {
		return errors.New("backup manifest signature does not verify")
	}
	return nil
}

// VerifySiteBackupForListing verifies a backup for display in a backup listing.
// The archive verification result may be cached briefly to avoid re-hashing
// large archives on every list request. Call VerifySiteBackupStrict before any
// restore, rehearsal, migration, staging, or other operation that consumes the
// archive contents.
func VerifySiteBackupForListing(root string, signingKey string, encryptionKeys ...string) (BackupManifest, error) {
	return verifySiteBackup(root, true, signingKey, encryptionKeys...)
}

// VerifySiteBackupStrict always re-hashes and fully validates the archive. It
// deliberately bypasses the listing cache because a path-only cache cannot
// establish that the bytes being consumed are the bytes that were verified.
// claimedBackupSite reads the site an unverified backup manifest names. It is
// a cheap pre-check, never an authorization: handlers use it to refuse a
// backup of another site before the expensive strict verification, with the
// response a failed verification gets, so the check costs nothing and does
// not reveal whether another tenant's backup exists. Strict verification
// still authenticates the manifest before anything trusts it.
func claimedBackupSite(root string) string {
	manifest, _, err := readBackupManifestData(root)
	if err != nil {
		return ""
	}
	return manifest.Site
}

func VerifySiteBackupStrict(root string, signingKey string, encryptionKeys ...string) (BackupManifest, error) {
	return verifySiteBackup(root, false, signingKey, encryptionKeys...)
}

func verifySiteBackup(root string, allowCache bool, signingKey string, encryptionKeys ...string) (BackupManifest, error) {
	manifest, data, err := readBackupManifestData(root)
	if err != nil {
		return BackupManifest{}, err
	}
	archivePath, err := safePath(root, manifest.Archive)
	if err != nil {
		return BackupManifest{}, err
	}

	if allowCache {
		// This cache is intentionally not keyed by file identity. It is safe only
		// for listing results and must never authorize archive consumption.
		if cached, ok := getBackupVerificationFromCache(archivePath); ok {
			manifest.Consistency = cached.Consistency
			manifest.ArchiveSHA256 = cached.Checksum
		} else {
			if err := VerifyBackupArchiveWithKey(archivePath, manifest, encryptionKeys); err != nil {
				return BackupManifest{}, err
			}
			setBackupVerificationCache(archivePath, manifest.Consistency, manifest.ArchiveSHA256)
		}
	} else if err := VerifyBackupArchiveWithKey(archivePath, manifest, encryptionKeys); err != nil {
		return BackupManifest{}, err
	}
	if err := verifyBackupManifestSignature(root, data, manifest, signingKey); err != nil {
		return BackupManifest{}, err
	}
	return manifest, nil
}

func firstOptional(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// backupKeysFromOptional returns the encryption keys that follow the signing
// key in the listing helpers' optional key arguments.
func backupKeysFromOptional(values []string) []string {
	if len(values) < 2 {
		return nil
	}
	return values[1:]
}

func listBackups(root string, signingKey ...string) ([]BackupResult, error) {
	return listBackupsPageUnscoped(root, "", 0, signingKey...)
}

// listBackupsPageUnscoped is an internal helper for listing backups without
// tenant scoping, used by the unscoped listBackups wrapper (test-only today)
// and by admin routes that need to list all sites' backups or an unscoped
// admin listing. Not exported; scoped listing uses listBackupsPage.
func listBackupsPageUnscoped(root, site string, limit int, signingKey ...string) ([]BackupResult, error) {
	return listBackupsForSite(root, site, limit, signingKey...)
}

// listBackupsForSite first reads bounded manifests and filters/sorts candidates,
// then verifies archive contents only for results that can appear on this page.
// Verifying every archive before applying the site filter and limit made a
// routine site-specific listing scale with the entire host's retained data.
// An empty site lists every site's backups.
func listBackupsForSite(root, site string, limit int, signingKey ...string) ([]BackupResult, error) {
	if site == "" {
		return listBackupsMatching(root, nil, limit, signingKey...)
	}
	return listBackupsMatching(root, []string{site}, limit, signingKey...)
}

// listBackupsMatching lists the backups of sites (every site when nil),
// newest first across them. Only those sites' backup directories are read.
func listBackupsMatching(root string, sites []string, limit int, signingKey ...string) ([]BackupResult, error) {
	allowed := make(map[string]bool, len(sites))
	for _, site := range sites {
		allowed[site] = true
	}
	matches := func(site string) bool { return sites == nil || allowed[site] }
	// Site directories are discovered by listing the sites directory, so
	// requested names select entries but never form a path. That listing
	// holds one name per site, not per backup.
	discovered, err := backup.SiteNames(root)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		path      string
		site      string
		createdAt time.Time
	}
	var candidates []candidate
	for _, site := range discovered {
		if !matches(site) {
			continue
		}
		directory := filepath.Join(backup.SitesRoot(root), site)
		entries, err := os.ReadDir(directory)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			path, err := safePath(directory, entry.Name())
			if err != nil {
				log.Printf("skip backup entry outside backup root %s", entry.Name())
				continue
			}
			manifest, data, err := readBackupManifestData(path)
			if err != nil {
				log.Printf("skip invalid backup manifest %s: %v", entry.Name(), err)
				continue
			}
			if err := verifyBackupManifestSignature(path, data, manifest, firstOptional(signingKey)); err != nil {
				log.Printf("skip unauthenticated backup manifest %s: %v", entry.Name(), err)
				continue
			}
			// A backup counts only in the directory of the site its
			// manifest names.
			if manifest.Site != site {
				log.Printf("skip backup %s in %s's directory: manifest names site %q", entry.Name(), site, manifest.Site)
				continue
			}
			// Do not retain manifest.Entries while scanning: a valid
			// manifest can itself be several MiB for a large site.
			candidates = append(candidates, candidate{path: path, site: manifest.Site, createdAt: manifest.CreatedAt})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].createdAt.After(candidates[j].createdAt)
	})

	capacity := len(candidates)
	if limit > 0 && limit < capacity {
		capacity = limit
	}
	backups := make([]BackupResult, 0, capacity)
	for _, item := range candidates {
		if limit > 0 && len(backups) >= limit {
			break
		}
		manifest, data, err := readBackupManifestData(item.path)
		if err != nil || manifest.Site != item.site || !manifest.CreatedAt.Equal(item.createdAt) || !matches(manifest.Site) {
			if err == nil {
				err = errors.New("backup manifest changed during listing")
			}
			log.Printf("skip changed backup manifest %s: %v", filepath.Base(item.path), err)
			continue
		}
		if err := verifyBackupManifestSignature(item.path, data, manifest, firstOptional(signingKey)); err != nil {
			log.Printf("skip unauthenticated backup manifest %s: %v", filepath.Base(item.path), err)
			continue
		}
		archivePath, err := safePath(item.path, manifest.Archive)
		if err != nil {
			log.Printf("skip backup archive outside backup root %s", filepath.Base(item.path))
			continue
		}
		if cached, ok := getBackupVerificationFromCache(archivePath); ok {
			manifest.Consistency = cached.Consistency
			manifest.ArchiveSHA256 = cached.Checksum
		} else {
			if err := VerifyBackupArchiveWithKey(archivePath, manifest, backupKeysFromOptional(signingKey)); err != nil {
				log.Printf("skip unverifiable backup %s: %v", filepath.Base(item.path), err)
				continue
			}
			setBackupVerificationCache(archivePath, manifest.Consistency, manifest.ArchiveSHA256)
		}
		backups = append(backups, BackupResult{Site: manifest.Site, Path: item.path, ArchiveSHA256: manifest.ArchiveSHA256, Bytes: manifest.Bytes, Databases: manifest.Databases, CreatedAt: manifest.CreatedAt, VerifiedAt: manifest.VerifiedAt, Consistency: manifest.Consistency, ManifestSigned: manifest.SignatureAlgorithm != "", Encrypted: manifest.Encryption != ""})
	}
	return backups, nil
}

type backupSummaryCandidate struct {
	path       string
	site       string
	createdAt  time.Time
	verifiedAt time.Time
	archive    string
	bytes      int64
}

// latestBackupSummariesForSites scans signed manifests once and checks only
// the newest previously verified candidate archive per site. It does not read
// archive contents during a dashboard request; restore still performs strict
// archive verification before using backup data. A busy site's history cannot
// hide another site's latest recovery point behind a global page limit.
func latestBackupSummariesForSites(root string, sites []SiteCapability, signingKey ...string) ([]SiteBackupSummary, error) {
	allowed := make(map[string]bool, len(sites))
	summariesBySite := make(map[string]*SiteBackupSummary, len(sites))
	for _, site := range sites {
		if site == nil || site.Site() == "" {
			return nil, errors.New("site capability is required to summarize backups")
		}
		if !allowed[site.Site()] {
			allowed[site.Site()] = true
			summariesBySite[site.Site()] = &SiteBackupSummary{Site: site.Site(), VerificationState: "no_backups"}
		}
	}
	if len(allowed) == 0 {
		return []SiteBackupSummary{}, nil
	}
	discovered, err := backup.SiteNames(root)
	if err != nil {
		return nil, err
	}
	candidates := make([]backupSummaryCandidate, 0)
	for _, site := range discovered {
		if !allowed[site] {
			continue
		}
		directory := filepath.Join(backup.SitesRoot(root), site)
		entries, err := os.ReadDir(directory)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			path, err := safePath(directory, entry.Name())
			if err != nil {
				continue
			}
			manifest, data, err := readBackupManifestData(path)
			if err != nil || manifest.Site != site {
				continue
			}
			if err := verifyBackupManifestSignature(path, data, manifest, firstOptional(signingKey)); err != nil {
				continue
			}
			summary := summariesBySite[site]
			summary.BackupCount++
			if summary.LatestBackup == nil || manifest.CreatedAt.After(summary.LatestBackup.CreatedAt) {
				var verifiedAt *time.Time
				if !manifest.VerifiedAt.IsZero() {
					verified := manifest.VerifiedAt
					verifiedAt = &verified
				}
				summary.LatestBackup = &BackupBrief{Name: entry.Name(), CreatedAt: manifest.CreatedAt, VerifiedAt: verifiedAt}
			}
			if !manifest.VerifiedAt.IsZero() {
				archivePath, pathErr := safePath(path, manifest.Archive)
				if pathErr != nil {
					archivePath = ""
				}
				candidates = append(candidates, backupSummaryCandidate{path: path, site: site, createdAt: manifest.CreatedAt, verifiedAt: manifest.VerifiedAt, archive: archivePath, bytes: manifest.Bytes})
			} else {
				summariesBySite[site].VerificationState = "verification_pending"
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].verifiedAt.Equal(candidates[j].verifiedAt) {
			return candidates[i].createdAt.After(candidates[j].createdAt)
		}
		return candidates[i].verifiedAt.After(candidates[j].verifiedAt)
	})
	for _, candidate := range candidates {
		summary := summariesBySite[candidate.site]
		if summary.LastVerifiedBackup != nil {
			continue
		}
		manifest, data, err := readBackupManifestData(candidate.path)
		if err != nil || manifest.Site != candidate.site || !manifest.CreatedAt.Equal(candidate.createdAt) || !manifest.VerifiedAt.Equal(candidate.verifiedAt) {
			continue
		}
		if err := verifyBackupManifestSignature(candidate.path, data, manifest, firstOptional(signingKey)); err != nil {
			continue
		}
		info, statErr := os.Stat(candidate.archive)
		state := "verified"
		if statErr != nil || !info.Mode().IsRegular() || info.Size() != candidate.bytes || info.ModTime().After(candidate.verifiedAt) {
			state = "verification_failed"
		} else if time.Since(candidate.verifiedAt) > 30*24*time.Hour {
			state = "verification_expired"
		}
		summary.VerificationState = state
		summary.LastVerifiedBackup = &VerifiedBackupBrief{
			Name: filepath.Base(candidate.path), CreatedAt: manifest.CreatedAt, VerifiedAt: manifest.VerifiedAt,
		}
	}
	for site, summary := range summariesBySite {
		if summary.LatestBackup == nil {
			continue
		}
		if summary.LatestBackup.VerifiedAt == nil {
			summary.VerificationState = "verification_pending"
			continue
		}
		state := "verification_failed"
		for _, candidate := range candidates {
			if candidate.site != site || filepath.Base(candidate.path) != summary.LatestBackup.Name {
				continue
			}
			info, statErr := os.Stat(candidate.archive)
			state = "verified"
			if statErr != nil || !info.Mode().IsRegular() || info.Size() != candidate.bytes || info.ModTime().After(*summary.LatestBackup.VerifiedAt) {
				state = "verification_failed"
			} else if time.Since(*summary.LatestBackup.VerifiedAt) > 30*24*time.Hour {
				state = "verification_expired"
			}
			break
		}
		summary.VerificationState = state
	}
	result := make([]SiteBackupSummary, 0, len(summariesBySite))
	seen := make(map[string]bool, len(summariesBySite))
	for _, site := range sites {
		if summary := summariesBySite[site.Site()]; summary != nil {
			if !seen[summary.Site] {
				seen[summary.Site] = true
				result = append(result, *summary)
			}
		}
	}
	return result, nil
}

// listBackupsPage lists backups for a specific site using a SiteCapability to
// enforce tenant scoping. Call this from scoped request handlers; use
// listBackupsPageUnscoped for admin unscoped listing (not exported).
func listBackupsPage(root string, site SiteCapability, limit int, signingKey ...string) ([]BackupResult, error) {
	if site == nil || site.Site() == "" {
		return nil, errors.New("site capability is required to list backups")
	}
	return listBackupsForSite(root, site.Site(), limit, signingKey...)
}

// listBackupsPageForSites lists the newest backups across several authorized
// sites, reading only their backup directories.
func listBackupsPageForSites(root string, sites []SiteCapability, limit int, signingKey ...string) ([]BackupResult, error) {
	names := make([]string, 0, len(sites))
	seen := make(map[string]bool, len(sites))
	for _, site := range sites {
		if site == nil || site.Site() == "" {
			return nil, errors.New("site capability is required to list backups")
		}
		if !seen[site.Site()] {
			seen[site.Site()] = true
			names = append(names, site.Site())
		}
	}
	if len(names) == 0 {
		return []BackupResult{}, nil
	}
	return listBackupsMatching(root, names, limit, signingKey...)
}
