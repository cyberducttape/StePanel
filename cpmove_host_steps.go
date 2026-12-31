package stepanel

// cPanel restore host steps: site helper calls, mail restoration, archive
// extraction, SQL import, tree copies, and archive path helpers.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/archivesafe"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

func siteHelperContext(ctx context.Context, cfg Config, action, site string) error {
	if cfg.SiteCtl == "" {
		return nil
	}
	if cfg.Production || labDirectRootBrokerEnabled() {
		client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
		if err != nil {
			return err
		}
		resp, err := client.Execute(ctx, &rootbroker.Request{
			RequestType: "site",
			Site:        &rootbroker.SiteRequest{Action: action, Site: site},
		})
		if err != nil {
			return err
		}
		if !resp.OK {
			return errors.New(resp.Error)
		}
		return nil
	}
	if action == "prepare" {
		// Every prepare caller publishes the public tree through the site
		// manager afterwards, so ask the helper for the isolation contract
		// without creating public/ (the typed broker does the same).
		action = "prepare-root"
	}
	return runHelperCommand(ctx, cfg, cfg.SiteCtl, action, site)
}

// restoreMail preserves cPanel mailbox data and account mail metadata under a
// private StePanel root. Host-specific Exim/Dovecot configuration is not
// copied into /etc because it can break the destination mail server.
func restoreMail(cfg Config, stage, user string) (bool, []string, []string) {
	return restoreMailContext(context.Background(), cfg, stage, user)
}

func restoreMailContext(ctx context.Context, cfg Config, stage, user string) (bool, []string, []string) {
	if err := ctx.Err(); err != nil {
		return false, nil, []string{err.Error()}
	}
	sourceMail := filepath.Join(stage, "homedir", "mail")
	sourceEtc := filepath.Join(stage, "homedir", "etc")
	if _, err := os.Stat(sourceMail); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil, nil
		}
		return false, nil, []string{"inspect staged mail: " + err.Error()}
	}
	if cfg.MailRoot == "" {
		return false, nil, []string{"mail root is not configured; set STEPANEL_MAIL_ROOT"}
	}
	root, err := safePath(cfg.MailRoot, user)
	if err != nil {
		return false, nil, []string{"resolve mail root: " + err.Error()}
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return false, nil, []string{"create mail root: " + err.Error()}
	}
	if err := copyTreeContext(ctx, sourceMail, filepath.Join(root, "mail")); err != nil {
		return false, nil, []string{"copy mailbox data: " + err.Error()}
	}
	if _, err := os.Stat(sourceEtc); err == nil {
		if err := copyTreeContext(ctx, sourceEtc, filepath.Join(root, "etc")); err != nil {
			return false, nil, []string{"copy mail metadata: " + err.Error()}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, nil, []string{"inspect mail metadata: " + err.Error()}
	}
	mailboxes, walkErr := discoverCPMoveMailboxes(ctx, filepath.Join(root, "mail"))
	if walkErr != nil {
		return true, mailboxes, []string{"discover mailbox inventory: " + walkErr.Error()}
	}
	return true, mailboxes, nil
}

func extractArchive(archive, destination string) error {
	return extractArchiveContext(context.Background(), archive, destination)
}

func extractArchiveContext(ctx context.Context, archive, destination string) error {
	f, _, err := openRegularNoFollow(archive, nil)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractArchiveReaderContext(ctx, f, destination, archive)
}

// extractArchiveReaderContext extracts a cPanel or StePanel tar.gz into
// destination through internal/archivesafe: entries cannot escape it,
// collide with one another, or overwrite anything already there.
func extractArchiveReaderContext(ctx context.Context, input io.Reader, destination, archivePath string) error {
	return extractArchiveReaderContextWithLimits(ctx, input, destination, archivePath, archivesafe.ExtractorLimits{}, 20<<30, nil)
}

func extractCPMoveArchiveReaderContext(ctx context.Context, input io.Reader, destination, archivePath string, limits archivesafe.ExtractorLimits, reservation *capacityReservation) error {
	return extractArchiveReaderContextWithLimits(ctx, input, destination, archivePath, limits, maxCPMoveExpandedBytes, reservation)
}

func extractArchiveReaderContextWithLimits(ctx context.Context, input io.Reader, destination, archivePath string, limits archivesafe.ExtractorLimits, maxExpandedBytes int64, reservation *capacityReservation) error {
	gz, err := gzip.NewReader(input)
	if err != nil {
		return err
	}
	defer gz.Close()
	extractor, err := archivesafe.OpenExtractorWithLimits(destination, limits)
	if err != nil {
		return err
	}
	defer extractor.Close()
	// The staged upload may live in the destination; no entry may name it.
	stagedUpload := ""
	if archivePath != "" {
		if rel, relErr := filepath.Rel(destination, archivePath); relErr == nil && filepath.IsLocal(rel) {
			stagedUpload = filepath.ToSlash(rel)
			if err := extractor.Reserve(stagedUpload); err != nil {
				return err
			}
		}
	}
	tr := tar.NewReader(gz)
	var expandedHeaders int64
	var consumed uint64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Size < 0 || h.Size > 2<<30 || expandedHeaders > maxExpandedBytes-h.Size {
			return errors.New("archive contents exceed the extraction limit")
		}
		expandedHeaders += h.Size
		if !safeArchivePath(h.Name) {
			return errors.New("unsafe archive path")
		}
		if stagedUpload != "" {
			if clean, cleanErr := archivesafe.NormalizeName(h.Name); cleanErr == nil && clean == stagedUpload {
				return errors.New("archive entry conflicts with staged upload")
			}
		}
		kind, err := archivesafe.TarKind(h)
		if err != nil {
			return fmt.Errorf("unsupported archive entry type: %w", err)
		}
		if kind == archivesafe.Directory {
			before := extractor.CreatedObjects()
			if _, err := extractor.Dir(h.Name, 0o700); err != nil {
				return fmt.Errorf("unsafe archive path: %w", err)
			}
			if reservation != nil {
				consumed += uint64(extractor.CreatedObjects()-before) * maxCPMoveFilesystemObjectBytes
				if err := reservation.consume(int64(consumed)); err != nil {
					return fmt.Errorf("update cPanel restore capacity reservation: %w", err)
				}
			}
			continue
		}
		before := extractor.CreatedObjects()
		_, written, err := extractor.File(h.Name, 0o600, tr, h.Size)
		if err != nil {
			return fmt.Errorf("unsafe archive path: %w", err)
		}
		if reservation != nil {
			consumed += uint64(written) + uint64(extractor.CreatedObjects()-before)*maxCPMoveFilesystemObjectBytes
			if err := reservation.consume(int64(consumed)); err != nil {
				return fmt.Errorf("update cPanel restore capacity reservation: %w", err)
			}
		}
	}
}

func restoreSQL(cfg Config, stage, user string, txn *SiteTransaction, ledgers ...*capacityLedger) ([]string, []string) {
	return restoreSQLContext(context.Background(), cfg, stage, user, txn, ledgers...)
}

func restoreSQLContext(parent context.Context, cfg Config, stage, user string, txn *SiteTransaction, ledgers ...*capacityLedger) ([]string, []string) {
	if cfg.Production && cfg.DBCtl != "" {
		var ledger *capacityLedger
		if len(ledgers) > 0 {
			ledger = ledgers[0]
		}
		if err := requireDatabaseRestoreAdmission(cfg, ledger); err != nil {
			return nil, []string{"restore SQL dumps: " + err.Error()}
		}
	}
	matches, discoveryErr := sqlDumps(filepath.Join(stage, "mysql"))
	restored, failures := []string{}, []string{}
	if discoveryErr != nil {
		failures = append(failures, "discover SQL dumps: "+discoveryErr.Error())
		return restored, failures
	}
	if cfg.Production && cfg.DBCtl == "" && len(matches) > 0 {
		return restored, []string{"restore SQL dumps: production database restores require STEPANEL_DBCTL and the root broker"}
	}
	for _, dump := range matches {
		if err := parent.Err(); err != nil {
			failures = append(failures, err.Error())
			break
		}
		db := strings.TrimSuffix(filepath.Base(dump), ".sql")
		name, nameErr := cpmoveDatabaseName(user, db, databaseNameLimit(cfg))
		if nameErr != nil {
			failures = append(failures, filepath.Base(dump)+": invalid database name")
			continue
		}
		quotedName, quoteErr := managedDatabaseSQLIdentifier(name, databaseNameLimit(cfg))
		if quoteErr != nil {
			failures = append(failures, filepath.Base(dump)+": invalid database name")
			continue
		}
		ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
		if cfg.DBCtl != "" {
			if txn != nil {
				if err := txn.TrackDatabase(ManagedDatabase{Name: name, Kind: "cpmove"}); err != nil {
					failures = append(failures, name+": record recovery state: "+err.Error())
					cancel()
					continue
				}
			}
			restoreErr := runDatabaseRestoreFromPath(ctx, cfg, "restore", user, name, user, "", dump, ledgers...)
			cancel()
			if restoreErr != nil {
				failures = append(failures, name+": restore failed: "+restoreErr.Error())
				continue
			}
			restored = append(restored, name)
			continue
		}
		exists, existsErr := mysqlObjectExists(cfg, "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME="+sqlString(name))
		if existsErr != nil {
			failures = append(failures, name+": existence check failed: "+existsErr.Error())
			cancel()
			continue
		}
		if exists {
			failures = append(failures, name+": database already exists")
			cancel()
			continue
		}
		if txn != nil {
			if err := txn.TrackDatabase(ManagedDatabase{Name: name, Kind: "cpmove"}); err != nil {
				failures = append(failures, name+": record recovery state: "+err.Error())
				cancel()
				continue
			}
		}
		cmd, cleanupCommand, commandErr := newMySQLCommand(ctx, cfg, "--batch")
		if commandErr != nil {
			failures = append(failures, name+": create command failed: "+commandErr.Error())
			cancel()
			continue
		}
		cmd.Stdin = strings.NewReader("CREATE DATABASE " + quotedName + ";\n")
		output, err := runMySQLCommand(ctx, cfg, cmd)
		if cleanupErr := cleanupCommand(); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove private MySQL credential directory: %w", cleanupErr))
		}
		if err != nil {
			failures = append(failures, name+": create failed: "+strings.TrimSpace(string(output)))
			cancel()
			continue
		}
		input, err := os.Open(dump)
		if err != nil {
			failures = append(failures, name+": open failed: "+err.Error())
			cancel()
			continue
		}
		cmd, cleanupCommand, commandErr = newMySQLCommand(ctx, cfg, name)
		if commandErr != nil {
			_ = input.Close()
			failures = append(failures, name+": import command failed: "+commandErr.Error())
			cancel()
			continue
		}
		cmd.Stdin = input
		output, err = runMySQLCommand(ctx, cfg, cmd)
		if cleanupErr := cleanupCommand(); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove private MySQL credential directory: %w", cleanupErr))
		}
		closeErr := input.Close()
		if closeErr != nil {
			failures = append(failures, name+": close dump failed: "+closeErr.Error())
		}
		cancel()
		if err != nil {
			failures = append(failures, name+": import failed: "+strings.TrimSpace(string(output)))
			if cleanupErr := dropDatabase(parent, cfg, name); cleanupErr != nil {
				failures = append(failures, name+": cleanup failed: "+cleanupErr.Error())
			}
			continue
		}
		restored = append(restored, name)
	}
	return restored, failures
}

// dropDatabase removes a managed database. parent must carry the site lease
// (its fencing token) when the drop goes through the root broker.
func dropDatabase(parent context.Context, cfg Config, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 2*time.Minute)
	defer cancel()
	quotedName, err := managedDatabaseSQLIdentifier(name, databaseNameLimit(cfg))
	if err != nil {
		return err
	}
	if cfg.DBCtl != "" {
		output, err := runDatabaseHelperContext(ctx, cfg, 2*time.Minute, "", "drop", name)
		if err != nil {
			return fmt.Errorf("drop database: %w: %s", err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	output, err := runMySQLQuery(ctx, cfg, "DROP DATABASE IF EXISTS "+quotedName+";", "--batch")
	if err != nil {
		return fmt.Errorf("drop database: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func mysqlArgs(cfg Config) []string {
	args := []string{}
	if cfg.DBHost != "" {
		args = append(args, "--host", cfg.DBHost)
	}
	if cfg.DBUser != "" {
		args = append(args, "--user", cfg.DBUser)
	}
	return args
}

func sqlDumps(root string) ([]string, error) {
	matches := []string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(info.Name(), ".sql") {
			matches = append(matches, path)
		}
		return nil
	})
	sort.Strings(matches)
	return matches, err
}

func databaseName(user, db string) string {
	user = strings.ReplaceAll(user, "-", "_")
	db = strings.ReplaceAll(db, "-", "_")
	if strings.HasPrefix(db, user+"_") {
		return db
	}
	return user + "_" + db
}

func cpmoveDatabaseName(user, db string, max int) (string, error) {
	if safeUser(user) != user || safeUser(db) != db {
		return "", errors.New("invalid cPanel database identity")
	}
	name := databaseName(user, db)
	if !validManagedDatabaseIdentifier(name, max) {
		return "", errors.New("invalid cPanel database identity")
	}
	return name, nil
}

func copyTreeContext(ctx context.Context, src, dst string) error {
	return copyTreeExcludingContext(ctx, src, dst, nil)
}

// copyTreeExcludingContext copies src into dst, skipping the directories
// whose path relative to src is in exclude. A cPanel backup's addon and
// subdomain document roots nested in public_html are restored as their own
// sites instead of a second copy inside the main site.
func copyTreeExcludingContext(ctx context.Context, src, dst string, exclude map[string]bool) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink is not allowed: %s", path)
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if info.IsDir() && exclude[rel] {
			return filepath.SkipDir
		}
		target := filepath.Join(dst, rel)
		if err := rejectSymlinkParents(target, dst); err != nil {
			return err
		}
		if existing, statErr := os.Lstat(target); statErr == nil && existing.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("destination symlink is not allowed: %s", target)
		}
		if info.IsDir() {
			if existing, statErr := os.Lstat(target); statErr == nil && existing.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("destination symlink is not allowed: %s", target)
			}
			return os.MkdirAll(target, 0750)
		}
		in, _, err := openRegularNoFollow(path, info)
		if err != nil {
			return err
		}
		out, err := openWriteNoFollow(target, 0640)
		if err != nil {
			_ = in.Close()
			return err
		}
		_, err = io.Copy(out, in)
		inErr := in.Close()
		closeErr := out.Close()
		if err == nil {
			err = inErr
		}
		if err == nil {
			err = closeErr
		}
		return err
	})
}
func firstExisting(paths ...string) string {
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return path
		}
	}
	return ""
}
func safeArchivePath(path string) bool {
	clean := filepath.Clean(path)
	return path != "" && !strings.Contains(path, "\\") && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../") && !filepath.IsAbs(path)
}

func normalizeCPMovePath(path string) cpmovePathInfo {
	name := strings.Trim(filepath.ToSlash(path), "/")
	parts := strings.Split(name, "/")
	if len(parts) >= 2 && isCPMoveRoot(parts[0]) && (parts[1] == "homedir" || parts[1] == "mysql" || parts[1] == "dnszones" || parts[1] == "cron" || parts[1] == "userdata") {
		return cpmovePathInfo{Path: strings.Join(parts[1:], "/"), User: userFromArchiveName(parts[0])}
	}
	return cpmovePathInfo{Path: name}
}

func isCPMoveRoot(name string) bool {
	return strings.HasPrefix(name, "cpmove-") || strings.HasPrefix(name, "backup-")
}

func userFromArchiveName(name string) string {
	base := filepath.Base(strings.TrimSuffix(strings.TrimSuffix(name, ".gz"), ".tar"))
	if strings.HasPrefix(base, "cpmove-") {
		candidate := strings.TrimPrefix(base, "cpmove-")
		if i := strings.Index(candidate, "."); i > 0 {
			candidate = candidate[:i]
		}
		if safeUser(candidate) != "" && !isRecoveryProofSiteName(candidate) {
			return candidate
		}
	}
	if strings.HasPrefix(base, "backup-") {
		candidate := strings.TrimPrefix(base, "backup-")
		if i := strings.LastIndex(candidate, "_"); i >= 0 && i < len(candidate)-1 {
			candidate = candidate[i+1:]
		} else {
			return ""
		}
		if safeUser(candidate) != "" && !isRecoveryProofSiteName(candidate) {
			return candidate
		}
	}
	return ""
}

func cpmoveRoot(stage string) (string, error) {
	if firstExisting(filepath.Join(stage, "homedir"), filepath.Join(stage, "mysql")) != "" {
		return stage, nil
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() && firstExisting(filepath.Join(stage, entry.Name(), "homedir"), filepath.Join(stage, entry.Name(), "mysql")) != "" {
			return filepath.Join(stage, entry.Name()), nil
		}
	}
	return "", errors.New("backup does not contain a cPanel homedir or mysql directory")
}

// discoverCPMoveMailboxes lists the mailbox directories (domain/user) under
// mailRoot in sorted order. On error, including cancellation, it returns what
// it found so far with the error, which callers report as a discovery failure
// rather than a complete inventory.
func discoverCPMoveMailboxes(ctx context.Context, mailRoot string) ([]string, error) {
	mailboxes := []string{}
	// Mailboxes are directories exactly two levels below mail/ (domain/user).
	// Their message trees are irrelevant to the inventory, so discovery stops
	// descending there; a cancelled worker stops between entries.
	walkErr := filepath.WalkDir(mailRoot, func(path string, entry fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if !entry.IsDir() || path == mailRoot {
			return nil
		}
		rel, relErr := filepath.Rel(mailRoot, path)
		if relErr != nil {
			return relErr
		}
		if strings.Count(filepath.ToSlash(rel), "/") == 1 {
			mailboxes = append(mailboxes, filepath.ToSlash(rel))
			return filepath.SkipDir
		}
		return nil
	})
	sort.Strings(mailboxes)
	return mailboxes, walkErr
}
