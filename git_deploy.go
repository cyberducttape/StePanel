package stepanel

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
	"github.com/cyberducttape/StePanel/internal/sitelayout"
)

var gitRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@+-]{0,127}$`)
var gitCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var webhookDeliveryIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

const (
	gitCloneAddressSpaceBytes = uint64(2 << 30)
	gitCloneMemoryHeadroom    = uint64(512 << 20)
	gitCloneStageMultiplier   = uint64(3) // packed objects + checkout + filesystem metadata/headroom
	gitCloneMaxStageBytes     = int64(1 << 40)
)

// gitStageCapacityPath is where Git staging capacity is measured: the
// stage's parent directory. Once the stage has its project quota, statfs on
// the stage itself reports that quota's limit as the filesystem's size and
// free space (ext4 and XFS with project quotas), so the stage can never
// appear to have room for the quota plus the free-space reserve. The parent
// is on the same filesystem and outside the project.
func gitStageCapacityPath(stage string) string {
	return filepath.Dir(stage)
}

func gitCloneStageLimit(treeLimit int64) (int64, error) {
	if treeLimit < 1 || uint64(treeLimit) > uint64(gitCloneMaxStageBytes)/gitCloneStageMultiplier {
		return 0, errors.New("configured Git release limit cannot be safely admitted within the 1 TiB staging quota ceiling")
	}
	return int64(uint64(treeLimit) * gitCloneStageMultiplier), nil
}

// enableGitStageQuota installs the aggregate staging quota through the root
// broker. Development runs have no broker and no root helper, so they keep
// the capacity reservation and per-file limit only and report project ID 0;
// production and the lab broker always go through the broker and fail closed.
func (a *App) enableGitStageQuota(ctx context.Context, site, destination string, limit int64) (uint32, error) {
	if !a.Config.Production && !labDirectRootBrokerEnabled() {
		return 0, nil
	}
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
	if err != nil {
		return 0, err
	}
	return client.GitStageLimit(ctx, site, destination, limit)
}

func gitStageCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	// Cleanup must outlive ordinary request cancellation while retaining the
	// fencing token. The broker still rejects cleanup after lease takeover.
	return context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
}

func (a *App) disableGitStageQuota(ctx context.Context, site, destination string, projectID uint32) error {
	if projectID == 0 && !a.Config.Production && !labDirectRootBrokerEnabled() {
		return nil // enableGitStageQuota installed no quota in development.
	}
	ctx, cancel := gitStageCleanupContext(ctx)
	defer cancel()
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
	if err != nil {
		return err
	}
	return client.GitStageClear(ctx, site, destination, projectID)
}

func (a *App) acquireGitCloneAdmission(ctx context.Context) (func(), error) {
	available, err := availableSystemMemoryBytes()
	if err != nil {
		return nil, fmt.Errorf("inspect available memory before Git clone: %w", err)
	}
	if available < gitCloneAddressSpaceBytes+gitCloneMemoryHeadroom {
		return nil, fmt.Errorf("insufficient memory for Git clone: %d bytes available; need at least %d", available, gitCloneAddressSpaceBytes+gitCloneMemoryHeadroom)
	}
	if a.ResourceBudget != nil {
		if !a.ResourceBudget.AcquireSlotContext(ctx, "git_clone") {
			return nil, ctx.Err()
		}
		return func() { a.ResourceBudget.ReleaseSlot("git_clone") }, nil
	}
	return func() {}, nil
}

func availableSystemMemoryBytes() (uint64, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "MemAvailable:" {
			continue
		}
		kib, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || kib > ^uint64(0)/1024 {
			return 0, errors.New("invalid MemAvailable value")
		}
		available := kib * 1024
		if remaining, limited, limitErr := cgroupMemoryRemaining(); limitErr != nil {
			return 0, limitErr
		} else if limited {
			available = min(available, remaining)
		}
		return available, nil
	}
	return 0, errors.New("MemAvailable is missing from /proc/meminfo")
}

func cgroupMemoryRemaining() (uint64, bool, error) {
	memberships, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return 0, false, err
	}
	var unifiedPath, memoryPath string
	for _, line := range strings.Split(string(memberships), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		if parts[0] == "0" && parts[1] == "" {
			unifiedPath = parts[2]
		}
		for _, controller := range strings.Split(parts[1], ",") {
			if controller == "memory" {
				memoryPath = parts[2]
			}
		}
	}
	if unifiedPath != "" {
		return readCgroupMemoryAncestors("/sys/fs/cgroup", unifiedPath, "memory.max", "memory.current", true)
	}
	if memoryPath != "" {
		return readCgroupMemoryAncestors("/sys/fs/cgroup/memory", memoryPath, "memory.limit_in_bytes", "memory.usage_in_bytes", false)
	}
	// Hosts without a cgroup memory controller still use MemAvailable.
	return 0, false, nil
}

func readCgroupMemoryAncestors(base, groupPath, limitName, usageName string, supportsMax bool) (uint64, bool, error) {
	for _, component := range strings.Split(filepath.ToSlash(groupPath), "/") {
		if component == ".." {
			return 0, false, errors.New("invalid cgroup path")
		}
	}
	cleanGroup := filepath.Clean("/" + strings.TrimLeft(groupPath, "/"))
	currentDir := filepath.Join(base, strings.TrimLeft(cleanGroup, "/"))
	base = filepath.Clean(base)
	if rel, err := filepath.Rel(base, currentDir); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return 0, false, errors.New("invalid cgroup path")
	}
	var smallest uint64
	limited := false
	for dir := currentDir; ; {
		limit, limitErr := os.ReadFile(filepath.Join(dir, limitName))
		usage, usageErr := os.ReadFile(filepath.Join(dir, usageName))
		if limitErr == nil && usageErr == nil {
			remaining, applies, err := parseCgroupMemoryRemaining(string(limit), string(usage), supportsMax)
			if err != nil {
				return 0, false, err
			}
			if applies && (!limited || remaining < smallest) {
				smallest, limited = remaining, true
			}
		}
		if dir == base {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return smallest, limited, nil
}

func parseCgroupMemoryRemaining(limitText, currentText string, supportsMax bool) (uint64, bool, error) {
	limitText, currentText = strings.TrimSpace(limitText), strings.TrimSpace(currentText)
	if supportsMax && limitText == "max" {
		return 0, false, nil
	}
	limit, limitErr := strconv.ParseUint(limitText, 10, 64)
	current, currentErr := strconv.ParseUint(currentText, 10, 64)
	// The cgroup-v1 unlimited sentinel is close to MaxInt64 on 64-bit hosts.
	if !supportsMax && limitErr == nil && limit >= 1<<60 {
		return 0, false, nil
	}
	if limitErr != nil || currentErr != nil || current > limit {
		return 0, false, errors.New("invalid cgroup memory limit or usage")
	}
	return limit - current, true, nil
}

type gitDeployRequest struct {
	Site       string `json:"site"`
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
}

// gitRepository is deliberately narrower than Git's general URL syntax.  HTTPS
// remains available for public sources; SSH is available only as git@host:path
// and only after a per-site deploy key has been generated by the privileged
// helper.  Personal tokens, passwords, query strings, and arbitrary SSH users
// are never accepted.
type gitRepository struct {
	URL     string
	Host    string
	Private bool
}

var gitSSHRepositoryPattern = regexp.MustCompile(`^git@([A-Za-z0-9.-]+):([A-Za-z0-9._/-]+\.git)$`)

// canonicalGitRepositoryURL folds only the parts of a repository URL that are
// case-insensitive by definition: the HTTPS scheme and host, or the SSH host.
// Repository paths keep their case, because a Git server with case-sensitive
// paths treats acme/Shop.git and acme/shop.git as different repositories.
func canonicalGitRepositoryURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if match := gitSSHRepositoryPattern.FindStringSubmatch(raw); match != nil {
		return "git@" + strings.ToLower(match[1]) + ":" + match[2]
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return raw
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	return parsed.String()
}

// caseInsensitiveRepositoryHosts resolve repository paths without regard
// to case: a different-case path names the same repository there, so a
// case-insensitive match grants nothing more than an exact one.
var caseInsensitiveRepositoryHosts = map[string]bool{"github.com": true, "gitlab.com": true}

// gitRepositoryURLHost returns the lowercased host of an HTTPS or
// git@host:path repository URL, or "".
func gitRepositoryURLHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if match := gitSSHRepositoryPattern.FindStringSubmatch(raw); match != nil {
		return strings.ToLower(match[1])
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

// webhookRepositoryAllowed matches a delivery's repository against the
// webhook allowlist. Every entry matches exactly after canonicalization.
// Entries saved lowercased by earlier releases also match
// case-insensitively, but only on hosts whose repository paths are
// case-insensitive; elsewhere the case they were saved with is unknown, so
// they match exactly until the webhook is saved again
// (SitesWithUnrevalidatedRepositories lists them at startup).
func webhookRepositoryAllowed(auth authenticatedWebhook, repository string) bool {
	candidate := canonicalGitRepositoryURL(repository)
	for _, allowed := range auth.Repositories {
		if allowed == candidate {
			return true
		}
	}
	if !caseInsensitiveRepositoryHosts[gitRepositoryURLHost(candidate)] {
		return false
	}
	for _, legacy := range auth.legacyRepositories {
		if strings.EqualFold(legacy, candidate) {
			return true
		}
	}
	return false
}

// gitHTTPSRepositoryPattern is the HTTPS grammar stepanel-gitctl and the
// root broker accept; parseGitRepository applies it to the canonical URL so
// a repository it accepts is never refused later by the clone helper.
var gitHTTPSRepositoryPattern = regexp.MustCompile(`^https://([a-z0-9.-]+)/[A-Za-z0-9._~/-]+\.git$`)

func parseGitRepository(raw, allowedHosts string) (gitRepository, error) {
	raw = strings.TrimSpace(raw)
	if strings.ContainsAny(raw, "\x00\r\n") {
		return gitRepository{}, errors.New("repository must be an HTTPS .git URL without credentials or an SSH git@host:path.git URL")
	}
	// Scheme and host are case-insensitive; the canonical form lowercases
	// them, which is also the form the clone helper requires.
	canonical := canonicalGitRepositoryURL(raw)
	if match := gitSSHRepositoryPattern.FindStringSubmatch(canonical); match != nil {
		if !gitHostAllowed(allowedHosts, match[1]) {
			return gitRepository{}, errors.New("repository host is not in STEPANEL_GIT_ALLOWED_HOSTS")
		}
		return gitRepository{URL: canonical, Host: match[1], Private: true}, nil
	}
	repository, err := url.Parse(raw)
	if err != nil || repository.Scheme != "https" || repository.User != nil || repository.Host == "" || repository.Port() != "" || repository.RawQuery != "" || repository.ForceQuery || repository.Fragment != "" || !gitHTTPSRepositoryPattern.MatchString(canonical) || strings.Contains(canonical, "..") {
		return gitRepository{}, errors.New("repository must be an HTTPS .git URL without credentials or an SSH git@host:path.git URL")
	}
	if !gitHostAllowed(allowedHosts, repository.Hostname()) {
		return gitRepository{}, errors.New("repository host is not in STEPANEL_GIT_ALLOWED_HOSTS")
	}
	return gitRepository{URL: canonical, Host: strings.ToLower(repository.Hostname())}, nil
}

type gitDeployResult struct {
	DeploymentID string `json:"deployment_id,omitempty"`
	Site         string `json:"site"`
	Repository   string `json:"repository"`
	Ref          string `json:"ref"`
	Commit       string `json:"commit"`
	Previous     string `json:"previous_release,omitempty"`
	// Activated names the release directory that is live once activation
	// has committed.
	Activated string `json:"activated_release,omitempty"`
	// Outcome is releaseOutcomeActivated or
	// releaseOutcomeReconciliationPending once the release is live.
	Outcome string `json:"outcome,omitempty"`
	// HistoryError is set when the host change succeeded but its deployment
	// history record could not be persisted.
	HistoryError string `json:"history_error,omitempty"`
}

// Activation is the commit point of a deployment or rollback: once the site
// serves the new release, the operation must never be reported as failed or
// cancelled, or an operator could retry a change that is already live. If the
// mutation lock or request context is lost after activation, the release is
// still reported as committed, and lock-dependent follow-up work (release
// retention) is left for the next locked operation.
const (
	releaseOutcomeActivated             = "activated"
	releaseOutcomeReconciliationPending = "committed_reconciliation_pending"
)

// finishCommittedRelease records the outcome of a release that activation
// has already made live.
func (a *App) finishCommittedRelease(ctx context.Context, stage, detail, release, retained string, result *gitDeployResult, prune bool) {
	result.Activated = filepath.Base(release)
	result.Outcome = releaseOutcomeActivated
	if ctx.Err() != nil {
		result.Outcome = releaseOutcomeReconciliationPending
		detail += "; mutation lock lost after activation, release retention deferred"
	} else {
		// The release just retired is fixed from now on; record what it
		// holds so a rollback can prove it is unchanged.
		a.recordRetiredRelease(ctx, result.Site, retained)
		if prune {
			if err := pruneSiteReleases(a.Config, result.Site); err != nil {
				log.Printf("Git release retention for %s: %v", result.Site, err)
			}
		}
		a.forgetMissingReleaseDigests(result.Site)
	}
	if err := a.recordDeployment(result.Site, stage, "completed", detail, *result, release); err != nil {
		// The release is live; say so rather than reporting a failed deploy.
		result.HistoryError = "release activated but deployment history was not persisted: " + err.Error()
	}
}

type gitRollbackRequest struct {
	Site         string `json:"site"`
	Confirm      string `json:"confirm"`
	PreviewToken string `json:"preview_token"`
	// AcceptUnverified is the operator's explicit consent to activate a
	// release whose contents cannot be verified (content_integrity
	// "unrecorded" or "unverified"). It is recorded in the audit event.
	AcceptUnverified bool `json:"accept_unverified"`
}

type gitRollbackPreview struct {
	Site           string `json:"site"`
	CurrentRelease string `json:"current_release"`
	TargetRelease  string `json:"target_release"`
	CurrentFiles   int64  `json:"current_files"`
	TargetFiles    int64  `json:"target_files"`
	CurrentBytes   int64  `json:"current_bytes"`
	TargetBytes    int64  `json:"target_bytes"`
	DocumentRoot   string `json:"document_root"`
	// ContentIntegrity compares the target's contents with the digest
	// recorded when it was retired: "verified", "modified" (rollback is
	// refused), "unrecorded" (retired before digests were recorded) or
	// "unverified" (hashing it at retirement failed). The last two need
	// accept_unverified. The rollback verifies the copy it activates again.
	ContentIntegrity       string        `json:"content_integrity"`
	ContentIntegrityDetail string        `json:"content_integrity_detail,omitempty"`
	ServiceEffect          string        `json:"service_effect"`
	PreservedRelease       string        `json:"preserved_release"`
	PreviewToken           string        `json:"preview_token"`
	ChangePlan             ChangePreview `json:"change_plan"`
}

// gitRollbackPreviewHandler describes the release swap and returns a token
// that the mutation endpoint rechecks while holding the site's mutation lock.
func (a *App) gitRollbackPreviewHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	site := safeUser(r.URL.Query().Get("site"))
	if site == "" {
		http.Error(w, "invalid site", http.StatusUnprocessableEntity)
		return
	}
	preview, err := a.buildGitRollbackPreview(r.Context(), site, true)
	if err != nil {
		http.Error(w, "Git rollback preview is unavailable", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

// buildGitRollbackPreview describes the rollback. With checkIntegrity it
// also hashes the target in place to report content_integrity; the token
// does not depend on that verdict, because the rollback verifies the copy
// it activates rather than trusting a hash taken earlier.
func (a *App) buildGitRollbackPreview(ctx context.Context, site string, checkIntegrity bool) (gitRollbackPreview, error) {
	location, err := siteLocationFor(a.Config, site)
	if err != nil {
		return gitRollbackPreview{}, err
	}
	current, err := existingManagedDocRoot(a.Config, site)
	if err != nil {
		return gitRollbackPreview{}, err
	}
	target, err := latestPreviousRelease(location.Home, location.PreviousPrefix)
	if err != nil {
		return gitRollbackPreview{}, err
	}
	maxBytes := a.Config.GitReleaseMaxTreeBytes
	if maxBytes <= 0 {
		maxBytes = 1 << 40
	}
	targetBytes, targetFiles, targetFingerprint, err := gitReleaseFingerprint(target, maxBytes, a.Config.MaxEntries, false)
	if err != nil {
		return gitRollbackPreview{}, err
	}
	currentBytes, currentFiles, _, err := gitReleaseFingerprint(current, 1<<62, a.Config.MaxEntries, true)
	if err != nil {
		return gitRollbackPreview{}, err
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		return gitRollbackPreview{}, err
	}
	var integrity releaseIntegrity
	if checkIntegrity {
		if integrity, err = a.retainedReleaseIntegrity(ctx, site, target); err != nil {
			return gitRollbackPreview{}, err
		}
	}
	// The metadata fingerprint is cheap and catches most edits made after
	// the preview; the content digest is checked on the activated copy.
	revision := fmt.Sprintf("%s:%d:%d:%s", filepath.Base(target), targetInfo.ModTime().UnixNano(), targetInfo.Size(), targetFingerprint)
	// The active release is bound by directory identity, not content: a live
	// application writing caches or uploads into it must not invalidate the
	// preview, while a deploy or rollback replaces the directory itself.
	currentInfo, err := os.Stat(current)
	if err != nil {
		return gitRollbackPreview{}, err
	}
	currentStat, ok := currentInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return gitRollbackPreview{}, errors.New("active release identity is unavailable")
	}
	revision += fmt.Sprintf("|%s:%d:%d", filepath.Base(current), currentStat.Dev, currentStat.Ino)
	token := sha256.Sum256([]byte(site + "\x00" + location.DocRoot + "\x00" + revision))
	before := map[string]any{"active_release": filepath.Base(current), "document_root": location.DocRoot, "files": currentFiles, "bytes": currentBytes, "directory_device": currentStat.Dev, "directory_inode": currentStat.Ino}
	proposed := map[string]any{"active_release": filepath.Base(target), "document_root": location.DocRoot, "files": targetFiles, "bytes": targetBytes, "retained_rollback_release": filepath.Base(current)}
	if checkIntegrity {
		proposed["content_integrity"] = integrity.Status
	}
	review, err := a.makeChangePreview("git.rollback:"+site, before, proposed,
		[]string{"Copy the selected retained release into panel-owned staging and verify the copy against the digest recorded when it was retired.", "Atomically switch the document root to the verified copy.", "Keep the current active release as the next rollback point; PHP-FPM and web-server configuration are not changed."},
		[]string{"If activation fails, the current release remains active.", "After success, the previously active release is retained for a subsequent rollback; verify the application before pruning releases."})
	if err != nil {
		return gitRollbackPreview{}, fmt.Errorf("create release rollback review plan: %w", err)
	}
	review.PreviewToken, review.ExpiresAt = "", ""
	return gitRollbackPreview{
		Site: site, CurrentRelease: filepath.Base(current), TargetRelease: filepath.Base(target),
		CurrentFiles: currentFiles, TargetFiles: targetFiles, CurrentBytes: currentBytes, TargetBytes: targetBytes,
		DocumentRoot:     location.DocRoot,
		ContentIntegrity: integrity.Status, ContentIntegrityDetail: integrity.Detail,
		ServiceEffect:    "The document root is atomically switched; PHP-FPM and web-server configuration are unchanged, and the service is not restarted.",
		PreservedRelease: "The currently active release is retained as the next rollback point.",
		PreviewToken:     hex.EncodeToString(token[:]), ChangePlan: review,
	}, nil
}

// gitReleaseFingerprint returns bounded tree size and regular-file count. It
// hashes metadata for an optimistic concurrency check without reading
// application file contents during a preview. Size and modification time
// alone are forgeable: a same-size edit followed by restoring the mtime
// (touch -d) leaves them unchanged. Each entry's inode and status-change
// time (ctime) are therefore included; the kernel updates ctime on every
// write, chmod, rename, or timestamp change, and no unprivileged call can
// set it back.
func gitReleaseFingerprint(root string, maxBytes int64, maxEntries int, allowSymlinks bool) (int64, int64, string, error) {
	if maxEntries < 1 {
		maxEntries = 100000
	}
	var total, files, entries int64
	digest := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == filepath.Join(root, ".git") || strings.HasPrefix(path, filepath.Join(root, ".git")+string(os.PathSeparator)) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		entries++
		if entries > int64(maxEntries) {
			return errors.New("release exceeds the configured entry limit")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		isSymlink := entry.Type()&os.ModeSymlink != 0
		if isSymlink && !allowSymlinks || !isSymlink && !entry.IsDir() && !info.Mode().IsRegular() {
			return errors.New("release contains an unsupported file type")
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.New("release file identity is unavailable")
		}
		if _, err := fmt.Fprintf(digest, "%s\x00%o\x00%d\x00%d\x00%d\x00%d.%09d\n", relative, info.Mode(), info.Size(), info.ModTime().UnixNano(), stat.Ino, stat.Ctim.Sec, stat.Ctim.Nsec); err != nil {
			return err
		}
		if isSymlink {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if _, err := io.WriteString(digest, linkTarget+"\x00"); err != nil {
				return err
			}
		}
		if info.Mode().IsRegular() {
			if info.Size() > maxBytes-total {
				return errors.New("release exceeds configured size limit")
			}
			total += info.Size()
			files++
		}
		return nil
	})
	return total, files, hex.EncodeToString(digest.Sum(nil)), err
}

// sanitizeGitError returns a customer-safe error message without leaking infrastructure details
func sanitizeGitError(output string) string {
	output = strings.ToLower(output)
	switch {
	case strings.Contains(output, "repository not found"):
		return "Repository not found. Check your repository URL."
	case strings.Contains(output, "permission denied"), strings.Contains(output, "authentication failed"):
		return "Authentication failed. Check your repository credentials."
	case strings.Contains(output, "could not read"):
		return "Could not read repository. Check your credentials and try again."
	case strings.Contains(output, "not a git repository"):
		return "Invalid Git repository. Check your repository URL."
	case strings.Contains(output, "timed out"), strings.Contains(output, "connection timeout"):
		return "Repository connection timed out. The server may be temporarily unavailable."
	case strings.Contains(output, "connection refused"):
		return "Could not connect to repository server. Check that the repository is accessible."
	case strings.Contains(output, "no such file"):
		return "Repository or branch not found."
	default:
		return "Git operation failed. Please check your repository details and try again."
	}
}

// gitDeploy intentionally does not evaluate repository-provided build scripts.
// Build execution belongs in a separately sandboxed runner.
//
// SECURITY: Webhook requests bypass CSRF and per-site HTTP-auth checks because
// the webhook signature verification already binds the request to a specific
// site (the one whose per-site HMAC secret validated the body). That binding
// is only meaningful if the deploy actually targets *that* site — so when a
// webhook-authenticated site is present in the context we treat it as the
// only trusted deploy target and refuse any body claim that disagrees.
func (a *App) gitDeploy(w http.ResponseWriter, r *http.Request) {
	webhookAuth, isWebhook := webhookAuthorization(r)
	if r.Method != http.MethodPost || (!a.Auth.CSRF(r) && !isWebhook) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var input gitDeployRequest
	if err := decodeJSON(w, r, gitDeployBodyLimit, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	var webhook *authenticatedWebhook
	if isWebhook {
		webhook = &webhookAuth
	}
	result, err := a.deployGit(r.Context(), httpSiteRequester{a, r}, webhook, input)
	if err != nil {
		writeSiteOperationError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, result)
}

const gitDeployBodyLimit = 16 << 10

func validateGitDeployPayload(body []byte) error {
	var input gitDeployRequest
	if err := decodeOperationBody(body, gitDeployBodyLimit, &input); err != nil {
		return errors.New("invalid JSON")
	}
	return nil
}

// executeGitDeployCommand runs a queued Git deployment. A webhook delivery
// deploys only to the site its signature authorized, under the policy
// re-read when the job started; any other requester's ownership and scope
// are re-checked against current state.
func executeGitDeployCommand(a *App, ctx context.Context, command siteOperationCommand, principal siteOperationPrincipal) ([]byte, error) {
	var input gitDeployRequest
	if err := decodeOperationBody(command.Body, gitDeployBodyLimit, &input); err != nil {
		return nil, errors.New("invalid Git deployment command")
	}
	if principal.Webhook != nil {
		if principal.Webhook.Site != command.Site {
			return nil, errors.New("invalid Git deployment command")
		}
	} else if safeUser(input.Site) != command.Site {
		return nil, errors.New("invalid Git deployment command")
	}
	requester := durableSiteRequester{a: a, principal: principal, operation: command.Operation}
	return siteOperationResult(a.deployGit(ctx, requester, principal.Webhook, input))
}

// deployGit clones a repository ref into release staging, validates it and
// activates it. webhook is non-nil for a signed webhook delivery, which may
// deploy only to its authorized site and within its allowlists. It is the
// service behind the HTTP handler and the durable worker.
func (a *App) deployGit(ctx context.Context, req siteRequester, webhook *authenticatedWebhook, input gitDeployRequest) (*gitDeployResult, error) {
	isWebhook := webhook != nil
	var webhookAuth authenticatedWebhook
	if isWebhook {
		webhookAuth = *webhook
	}
	webhookSite := webhookAuth.Site
	input.Site = safeUser(input.Site)
	input.Repository = strings.TrimSpace(input.Repository)
	input.Ref = strings.TrimSpace(input.Ref)
	if input.Ref == "" {
		input.Ref = "main"
	}
	if isWebhook {
		// The signature only proved authority over webhookSite. Any body value
		// that disagrees is a cross-site attempt: 403, audited. An absent body
		// site is fine — we substitute the authenticated one — so payload
		// formats that omit "site" continue to work.
		if input.Site != "" && input.Site != webhookSite {
			TelemetryAudit(a.Config.AuditLog, "webhook", "webhook.site.mismatch", webhookSite, fmt.Sprintf("body claimed site %q", input.Site))
			return nil, operationFailure(http.StatusForbidden, "webhook body targets a different site than the URL signature authorized")
		}
		input.Site = webhookSite
	}
	if input.Site == "" || !gitRefPattern.MatchString(input.Ref) {
		return nil, operationFailure(http.StatusUnprocessableEntity, "invalid site or Git ref")
	}
	if !isWebhook {
		if _, ok := req.siteAccess(input.Site); !ok {
			return nil, operationFailure(http.StatusForbidden, "site is not assigned to this account")
		}
	}
	if !isWebhook && !req.customerScope("deploy:write") {
		return nil, operationFailure(http.StatusForbidden, "API token lacks the deploy:write scope")
	}

	if isWebhook {
		// Enforce the allowlists gitWebhook loaded alongside the secret that
		// authenticated this request. Re-reading them here would fail open on
		// a transient store error and race configuration changes.
		if len(webhookAuth.Repositories) == 0 || !webhookRepositoryAllowed(webhookAuth, input.Repository) {
			TelemetryAudit(a.Config.AuditLog, "webhook", "webhook.deploy.unauthorized", input.Site, fmt.Sprintf("repository not in whitelist: %s", input.Repository))
			return nil, operationFailure(http.StatusForbidden, "repository is not authorized for this webhook")
		}
		if len(webhookAuth.AllowedRefs) == 0 || !matchRefPattern(input.Ref, webhookAuth.AllowedRefs) {
			TelemetryAudit(a.Config.AuditLog, "webhook", "webhook.deploy.unauthorized", input.Site, fmt.Sprintf("ref not in whitelist: %s", input.Ref))
			return nil, operationFailure(http.StatusForbidden, "ref is not authorized for this webhook")
		}
	}
	actor := req.actor()
	if isWebhook {
		actor = "webhook"
	}
	// A deployment changes the code a site serves: Class A. Record the intent
	// before any host state changes (webhook deploys are not routed through
	// Auth.Require's request audit, so this is their only pre-mutation
	// record), and record an outcome on every path.
	intent, err := BeginSecurityAudit(a.Config.AuditLog, actor, "site.git-deployed", input.Site, input.Repository+"@"+input.Ref)
	if err != nil {
		return nil, errAuditRefusal
	}
	deployed := false
	defer func() {
		if !deployed {
			intent.Failed("deployment did not activate a release")
		}
	}()
	operationCtx, releaseUnlock, lockErr := a.acquireRequesterSiteLock(ctx, req, input.Site)
	if lockErr != nil {
		return nil, operationFailure(siteLockFailure(lockErr, "site is busy"))
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		return nil, operationFailure(http.StatusConflict, "Git deployment cancelled because the mutation lock was lost")
	}
	repository, err := parseGitRepository(input.Repository, a.Config.GitAllowedHosts)
	if err != nil {
		return nil, operationFailure(http.StatusUnprocessableEntity, err.Error())
	}
	if _, err := existingManagedDocRoot(a.Config, input.Site); err != nil {
		return nil, operationFailure(http.StatusUnprocessableEntity, "invalid site root")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return nil, operationFailure(http.StatusServiceUnavailable, "Git is not installed")
	}
	releaseGitSlot, err := a.acquireGitCloneAdmission(operationCtx)
	if err != nil {
		return nil, operationFailure(http.StatusInsufficientStorage, "Git deployment rejected by host memory admission: "+err.Error())
	}
	defer releaseGitSlot()
	release, releaseOwner, err := a.createSiteReleaseStaging(operationCtx, input.Site, ".stepanel-release-")
	if err != nil {
		return nil, operationFailure(http.StatusInternalServerError, "unable to create release staging directory")
	}
	defer func() {
		logStagingDiscardFailure(release, a.discardSiteReleaseStaging(context.Background(), input.Site, release))
		_ = releaseOwner.Close()
	}()
	stageLimit, err := gitCloneStageLimit(a.Config.GitReleaseMaxTreeBytes)
	if err != nil {
		return nil, operationFailure(http.StatusInsufficientStorage, err.Error())
	}
	// A host without enforceable project quotas can never run a Git deploy;
	// report that before the capacity reservation, whose outcome depends on
	// how full the disk happens to be.
	projectID, err := a.enableGitStageQuota(operationCtx, input.Site, release, stageLimit)
	if err != nil {
		return nil, operationFailure(http.StatusServiceUnavailable, "Git deployment requires enforceable project quotas on its staging filesystem: "+err.Error())
	}
	quotaActive := true
	defer func() {
		if quotaActive {
			if clearErr := a.disableGitStageQuota(operationCtx, input.Site, release, projectID); clearErr != nil {
				log.Printf("failed to clear Git staging project quota for %s: %v", filepath.Base(release), clearErr)
			}
		}
	}()
	reservation, err := a.capacityLedger().reserve(a.Config, "git-release-staging", release, []capacityDemand{{Path: gitStageCapacityPath(release), Bytes: uint64(stageLimit)}})
	if err != nil {
		// The detail names host paths and byte counts; log it for the
		// operator and give the requester the generic refusal.
		log.Printf("Git clone staging admission refused for site %s: %v", input.Site, err)
		return nil, operationFailure(http.StatusInsufficientStorage, "insufficient capacity for aggregate Git clone staging")
	}
	defer reservation.release()
	ctx, cancel := context.WithTimeout(operationCtx, 10*time.Minute)
	defer cancel()
	cloneOutput, err := cloneGitRepository(ctx, a.Config, input.Site, repository.URL, input.Ref, release, a.Config.GitReleaseMaxTreeBytes, projectID)
	if err != nil {
		log.Printf("Git clone failed for site %s (repo %s): %v\nOutput: %s", input.Site, input.Repository, err, strings.TrimSpace(string(cloneOutput)))
		return nil, operationFailure(http.StatusBadGateway, sanitizeGitError(string(cloneOutput)))
	}
	commit, err := identifyGitCommit(ctx, gitPath, release)
	if err != nil {
		log.Printf("Git checkout commit identification failed for site %s: %v", input.Site, err)
		return nil, operationFailure(http.StatusBadGateway, "unable to identify checked-out commit")
	}
	if err := validateGitRelease(release, a.Config.MaxEntries); err != nil {
		return nil, operationFailure(http.StatusUnprocessableEntity, "repository contains an unsafe release tree: "+err.Error())
	}
	if err := validateGitReleaseSize(release, a.Config.GitReleaseMaxTreeBytes); err != nil {
		return nil, operationFailure(http.StatusRequestEntityTooLarge, "repository exceeds the configured release size limit")
	}
	if err := os.RemoveAll(filepath.Join(release, ".git")); err != nil {
		return nil, operationFailure(http.StatusInternalServerError, "unable to remove Git metadata from release")
	}
	if err := a.disableGitStageQuota(operationCtx, input.Site, release, projectID); err != nil {
		return nil, operationFailure(http.StatusServiceUnavailable, "unable to remove temporary Git staging quota before activation: "+err.Error())
	}
	quotaActive = false
	if err := operationCtx.Err(); err != nil {
		return nil, operationFailure(http.StatusConflict, "Git activation cancelled because the mutation lock was lost")
	}
	deploymentID, err := newJobID("deployment")
	if err != nil {
		return nil, operationFailure(http.StatusInternalServerError, "could not create deployment identity")
	}
	result := gitDeployResult{DeploymentID: deploymentID, Site: input.Site, Repository: input.Repository, Ref: input.Ref, Commit: commit}
	if err := a.recordDeployment(input.Site, "activation", "running", "atomic Git release activation started", result, ""); err != nil {
		return nil, errDeploymentHistoryUnavailable
	}
	previous, err := a.activatePipelineRelease(operationCtx, input.Site, release)
	if err != nil {
		_ = a.recordDeployment(input.Site, "activation", "failed", err.Error(), result, "") // failure already marks readiness
		return nil, operationFailure(http.StatusInternalServerError, "unable to activate the new release")
	}
	// The release is live from here on; record that before any later check
	// can return early.
	deployed = true
	intent.Completed(input.Repository + "@" + commit)
	result.Previous = previous
	a.finishCommittedRelease(operationCtx, "activation", "atomic Git release activated", release, previous, &result, true)
	return &result, nil
}

func (a *App) gitRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var input gitRollbackRequest
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(input.Site)
	if input.Site == "" || input.Confirm != "ROLLBACK "+input.Site {
		http.Error(w, "confirmation must exactly match ROLLBACK <site>", http.StatusUnprocessableEntity)
		return
	}
	location, err := siteLocationFor(a.Config, input.Site)
	if err != nil {
		http.Error(w, "invalid site root", http.StatusUnprocessableEntity)
		return
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), input.Site)
	if lockErr != nil {
		http.Error(w, "site is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "Git rollback cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	preview, err := a.buildGitRollbackPreview(operationCtx, input.Site, false)
	if err != nil {
		http.Error(w, "Git rollback preview is unavailable; refresh the preview before retrying", http.StatusConflict)
		return
	}
	if input.PreviewToken == "" || !hmac.Equal([]byte(input.PreviewToken), []byte(preview.PreviewToken)) {
		http.Error(w, "site releases changed after preview; refresh and confirm the updated rollback plan", http.StatusConflict)
		return
	}
	target := filepath.Join(location.Home, preview.TargetRelease)
	// The retained release stays writable by the site account, so it is
	// never activated itself. Its bytes are copied into a panel-owned stage
	// that the account cannot reach, the copy is verified against the
	// digest recorded at retirement, and the copy is what goes live.
	stage, stageOwner, err := a.createSiteReleaseStaging(operationCtx, input.Site, ".stepanel-release-")
	if err != nil {
		http.Error(w, "unable to create release staging directory", http.StatusInternalServerError)
		return
	}
	defer func() {
		logStagingDiscardFailure(stage, a.discardSiteReleaseStaging(context.Background(), input.Site, stage))
		_ = stageOwner.Close()
	}()
	// The copy reads at most what is reserved for it: the size measured
	// under the lock just now, with a little slack. A retained release that
	// grows past that while it is copied is refused as unreadable instead
	// of filling the disk beyond the reservation.
	copyLimit := rollbackCopyLimit(preview.TargetBytes, a.releaseDigestLimit())
	// The reservation also covers the filesystem's allocation overhead:
	// each file occupies whole blocks plus its inode and directory entry.
	// The ledger checks it against free space on top of the host's
	// STEPANEL_MIN_FREE_BYTES reserve; writers outside the ledger (sites,
	// databases) can still fill the disk, and the copy then fails cleanly
	// with nothing activated.
	reservation, err := a.capacityLedger().reserve(a.Config, "git-rollback-staging", stage, []capacityDemand{{Path: gitStageCapacityPath(stage), Bytes: rollbackCopyReservation(copyLimit, preview.TargetFiles)}})
	if err != nil {
		log.Printf("Git rollback staging admission refused for site %s: %v", input.Site, err)
		http.Error(w, "insufficient capacity to stage the rollback release", http.StatusInsufficientStorage)
		return
	}
	defer reservation.release()
	// The copy takes the group of the active release, which the site helper
	// sealed to the web group, so it is servable as soon as it is renamed
	// into place.
	group := -1
	if active, statErr := os.Stat(location.DocRoot); statErr == nil {
		if stat, ok := active.Sys().(*syscall.Stat_t); ok {
			group = int(stat.Gid)
		}
	}
	if rollbackTestHook != nil {
		rollbackTestHook("copy", target)
	}
	integrity, err := a.copyVerifiedRelease(operationCtx, input.Site, target, stage, group, copyLimit)
	if err != nil {
		switch {
		case operationCtx.Err() != nil:
			http.Error(w, "Git rollback cancelled because the mutation lock was lost", http.StatusConflict)
		case isReleaseDestinationError(err):
			// Staging failed; the retained release is not implicated.
			log.Printf("Git rollback of site %s could not stage a copy of %s: %v", input.Site, preview.TargetRelease, err)
			if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
				http.Error(w, "insufficient space to stage the rollback release", http.StatusInsufficientStorage)
			} else {
				http.Error(w, "unable to stage the rollback release", http.StatusInternalServerError)
			}
		default:
			log.Printf("Git rollback of site %s could not read %s: %v", input.Site, preview.TargetRelease, err)
			http.Error(w, "the retained release could not be read for copying", http.StatusConflict)
		}
		return
	}
	switch integrity.Status {
	case releaseIntegrityVerified:
	case releaseIntegrityModified, releaseIntegrityUnreadable:
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.git-rollback.refused", input.Site, preview.TargetRelease+" ("+integrity.Status+"): "+integrity.Detail)
		if integrity.Status == releaseIntegrityModified {
			http.Error(w, "the retained release was modified after it was retired and cannot be rolled back to; deploy the commit again instead", http.StatusConflict)
		} else {
			http.Error(w, "the retained release can no longer be read within the release limits ("+integrity.Detail+"); deploy the commit again instead", http.StatusConflict)
		}
		return
	default:
		if !input.AcceptUnverified {
			http.Error(w, "the retained release's contents cannot be verified ("+integrity.Status+": "+integrity.Detail+"); confirm again with accept_unverified to activate it anyway", http.StatusConflict)
			return
		}
	}
	if rollbackTestHook != nil {
		rollbackTestHook("verified", target)
	}
	auditDetail := preview.TargetRelease + " (content " + integrity.Status
	if integrity.Status != releaseIntegrityVerified {
		auditDetail += ", activated on operator override: " + integrity.Detail
	}
	auditDetail += ")"
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.git-rolled-back", input.Site, auditDetail)
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	deploymentID, err := newJobID("deployment")
	if err != nil {
		intent.Failed("could not create deployment identity")
		http.Error(w, "could not create deployment identity", http.StatusInternalServerError)
		return
	}
	replaced, err := a.activatePipelineRelease(operationCtx, input.Site, stage)
	if err != nil {
		intent.Failed(err.Error())
		http.Error(w, "unable to preserve the active release", http.StatusInternalServerError)
		return
	}
	intent.Completed(preview.TargetRelease)
	// The retained release has been consumed: its verified copy is live.
	if err := removeRetainedRelease(location.Home, location.PreviousPrefix, target); err != nil {
		log.Printf("Git rollback of site %s left the consumed release %s in place: %v", input.Site, preview.TargetRelease, err)
	}
	result := gitDeployResult{DeploymentID: deploymentID, Site: input.Site, Previous: filepath.Base(replaced)}
	a.finishCommittedRelease(operationCtx, "rollback", "rolled back to the verified copy of "+preview.TargetRelease, stage, replaced, &result, true)
	response := map[string]string{"site": input.Site, "activated": result.Activated, "restored_release": preview.TargetRelease, "content_integrity": integrity.Status, "replaced_release": filepath.Base(replaced), "deployment_id": deploymentID, "outcome": result.Outcome}
	if result.HistoryError != "" {
		response["history_error"] = result.HistoryError
	}
	writeJSON(w, http.StatusOK, response)
}

// rollbackTestHook lets tests change the retained release just before it is
// copied ("copy") and between verification and activation ("verified").
var rollbackTestHook func(point, retained string)

// rollbackCopyBlockOverhead is the space reserved per copied file beyond
// its bytes: rounding to a 4 KiB block, plus its inode and directory entry.
const rollbackCopyBlockOverhead = 4 << 10

// rollbackCopyReservation is the disk space a copy of at most copyLimit
// bytes in files files may need.
func rollbackCopyReservation(copyLimit, files int64) uint64 {
	if files < 0 {
		files = 0
	}
	overhead := uint64(files+1) * rollbackCopyBlockOverhead
	return uint64(copyLimit) + overhead
}

// rollbackCopyLimit is how much a rollback may copy: the
// target's measured size plus 1% and 1 MiB of slack, within the release
// limit.
func rollbackCopyLimit(measured, limit int64) int64 {
	if measured < 0 {
		measured = 0
	}
	reserved := measured + measured/100 + 1<<20
	if reserved > limit || reserved < measured {
		reserved = limit
	}
	return reserved
}

// removeRetainedRelease deletes a retained release that a rollback copied
// into place. It must be a real directory directly in home carrying the
// site's retained-release prefix.
func removeRetainedRelease(home, prefix, release string) error {
	name := filepath.Base(release)
	if filepath.Dir(release) != home || !strings.HasPrefix(name, prefix) {
		return errors.New("not a retained release of this site")
	}
	info, err := os.Lstat(release)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("retained release is not a directory")
	}
	return os.RemoveAll(release)
}

func pruneGitReleases(siteRoot string, retain int) error {
	return pruneGitReleasesWithPolicy(siteRoot, retain, 0, 0)
}

func pruneGitReleasesWithPolicy(siteRoot string, retain int, maxAge time.Duration, maxBytes int64) error {
	return pruneReleasesWithPrefix(siteRoot, ".stepanel-previous-", retain, maxAge, maxBytes)
}

// pruneSiteReleases applies the configured retention to one site's preserved
// releases. A site placed in a hosting account prunes only its own prefix in
// the shared home (ADR-0007).
func pruneSiteReleases(cfg Config, site string) error {
	location, err := siteLocationFor(cfg, site)
	if err != nil {
		return err
	}
	return pruneReleasesWithPrefix(location.Home, location.PreviousPrefix, cfg.GitReleaseRetention, time.Duration(cfg.GitReleaseMaxAgeHours)*time.Hour, cfg.GitReleaseMaxBytes)
}

func pruneReleasesWithPrefix(siteRoot, prefix string, retain int, maxAge time.Duration, maxBytes int64) error {
	if retain < 1 {
		return errors.New("release retention must preserve at least one rollback release")
	}
	entries, err := os.ReadDir(siteRoot)
	if err != nil {
		return err
	}
	type candidate struct {
		path     string
		modified time.Time
	}
	items := []candidate{}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		releasePath, err := safePath(siteRoot, entry.Name())
		if err != nil {
			return err
		}
		items = append(items, candidate{releasePath, info.ModTime()})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].modified.After(items[j].modified) })
	if len(items) == 0 {
		return nil
	}
	// Items are newest first, and the count and age rules each remove an
	// oldest suffix, so they keep a newest prefix. The newest previous tree
	// is the immediate rollback target and is never removed, even when it
	// exceeds age or storage policy.
	keep := 1
	for keep < len(items) && keep < retain && (maxAge <= 0 || time.Since(items[keep].modified) <= maxAge) {
		keep++
	}
	// The storage rule then trims that prefix from its oldest end. Only the
	// trees that may be kept are sized; trees already removed by count or
	// age are not walked for their size.
	if maxBytes > 0 {
		sizes := make([]int64, keep)
		var total int64
		for i := 0; i < keep; i++ {
			size, err := gitReleaseSize(items[i].path)
			if err != nil {
				return err
			}
			sizes[i] = size
			if total > (1<<63-1)-size {
				return errors.New("Git release size overflow")
			}
			total += size
		}
		for keep > 1 && total > maxBytes {
			keep--
			total -= sizes[keep]
		}
	}
	for _, item := range items[keep:] {
		if err := validateGitRelease(item.path, 1000000); err != nil {
			return fmt.Errorf("refuse to prune invalid release: %w", err)
		}
		if err := os.RemoveAll(item.path); err != nil {
			return err
		}
	}
	return nil
}

func gitReleaseSize(root string) (int64, error) {
	var total int64
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return filepath.SkipDir
		}
		if info.Mode().IsRegular() {
			if info.Size() < 0 || total > (1<<63-1)-info.Size() {
				return errors.New("Git release size overflow")
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

func pruneAllGitReleases(cfg Config) error {
	root := filepath.Join(cfg.WebRoot, "sites")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || safeUser(entry.Name()) == "" {
			continue
		}
		if err := pruneGitReleasesWithPolicy(filepath.Join(root, entry.Name()), cfg.GitReleaseRetention, time.Duration(cfg.GitReleaseMaxAgeHours)*time.Hour, cfg.GitReleaseMaxBytes); err != nil {
			return fmt.Errorf("%s: %w", entry.Name(), err)
		}
	}
	// Sites placed in hosting accounts keep releases in the account home.
	if db := sitePlacementDB.Load(); db != nil {
		placements, err := sitelayout.AllSites(db)
		if err != nil {
			return err
		}
		for _, placement := range placements {
			if err := pruneSiteReleases(cfg, placement.Site); err != nil {
				return fmt.Errorf("%s: %w", placement.Site, err)
			}
		}
	}
	return nil
}

func latestPreviousRelease(siteRoot, prefix string) (string, error) {
	entries, err := os.ReadDir(siteRoot)
	if err != nil {
		return "", err
	}
	type candidate struct {
		path string
		time time.Time
	}
	var latest candidate
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if latest.path == "" || info.ModTime().After(latest.time) || info.ModTime().Equal(latest.time) && entry.Name() > filepath.Base(latest.path) {
			latest = candidate{path: filepath.Join(siteRoot, entry.Name()), time: info.ModTime()}
		}
	}
	if latest.path == "" {
		return "", errors.New("no previous release")
	}
	return latest.path, nil
}

// clonePrivateRepository clones a repository that needs the site's deploy
// key. Production (and the direct lab broker) use the typed root-broker clone,
// which binds the destination to the site's release staging directory;
// development runs the helper directly.
// cloneGitRepository clones a public (HTTPS) or private (SSH, with the
// site's deploy key) repository into a quota-limited release stage through
// stepanel-gitctl, which runs Git as the dedicated unprivileged stepanel-git
// identity, never as root and never as the panel's own service account.
func cloneGitRepository(ctx context.Context, cfg Config, site, repositoryURL, ref, release string, maxFileBytes int64, projectID uint32) ([]byte, error) {
	if !cfg.Production && !labDirectRootBrokerEnabled() {
		output, err, _ := runAllowlistedHelperOutput(ctx, cfg, nil, cfg.GitCtl, "clone", site, repositoryURL, ref, release, cfg.GitAllowedHosts, strconv.FormatInt(maxFileBytes, 10), strconv.FormatUint(uint64(projectID), 10))
		return output, err
	}
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return nil, fmt.Errorf("root broker is unavailable: %w", err)
	}
	allowedHosts := strings.FieldsFunc(cfg.GitAllowedHosts, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	response, err := client.GitClone(ctx, site, repositoryURL, ref, release, maxFileBytes, projectID, allowedHosts)
	if err != nil {
		return nil, err
	}
	if !response.OK {
		return nil, errors.New(response.Error)
	}
	return nil, nil
}

// gitCommandEnv deliberately does not inherit the panel process environment.
// Git gives a large set of GIT_*, proxy, credential, and askpass variables
// process-wide meaning; inheriting them would let deployment behavior change
// with an operator's environment or a service-manager environment file. The
// public clone path needs only a stable executable search path and locale,
// while Git configuration is supplied explicitly on the command line.
func gitCommandEnv() []string {
	pathValue := os.Getenv("PATH")
	if pathValue == "" {
		pathValue = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	return []string{
		"PATH=" + pathValue,
		"LANG=C",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=/bin/false",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
	}
}

func gitCommitInspectionArgs(repositoryPath string) ([]string, error) {
	absolutePath, err := filepath.Abs(repositoryPath)
	if err != nil {
		return nil, fmt.Errorf("resolve Git checkout path: %w", err)
	}
	checkoutPath, err := filepath.EvalSymlinks(absolutePath)
	if err != nil {
		return nil, fmt.Errorf("resolve Git checkout path: %w", err)
	}
	// Staged releases are intentionally owned by the target site account, not
	// the panel process. Trust only this exact, already-resolved checkout path;
	// never inherit a user's global safe.directory wildcard or bless all repos.
	return []string{"-c", "safe.directory=" + checkoutPath, "-C", checkoutPath, "rev-parse", "HEAD"}, nil
}

func identifyGitCommit(ctx context.Context, gitPath, repositoryPath string) (string, error) {
	args, err := gitCommitInspectionArgs(repositoryPath)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, gitPath, args...)
	cmd.Env = gitCommandEnv()
	output, err := runBoundedCommand(ctx, cmd)
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail != "" {
			return "", fmt.Errorf("git rev-parse HEAD: %w: %s", err, detail)
		}
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	commit := strings.TrimSpace(string(output))
	if !gitCommitPattern.MatchString(commit) {
		return "", errors.New("git rev-parse HEAD returned an invalid commit identifier")
	}
	return commit, nil
}

func validateGitAllowedHosts(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("STEPANEL_GIT_ALLOWED_HOSTS must contain at least one hostname")
	}
	for _, host := range strings.Split(value, ",") {
		host = strings.TrimSpace(strings.ToLower(host))
		if host == "" || strings.ContainsAny(host, "\x00\r\n:/") || net.ParseIP(host) != nil || !domainname.Valid(host) {
			return fmt.Errorf("STEPANEL_GIT_ALLOWED_HOSTS contains invalid hostname %q", host)
		}
	}
	return nil
}

func gitHostAllowed(allowed, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, candidate := range strings.Split(allowed, ",") {
		if host == strings.TrimSpace(strings.ToLower(candidate)) {
			return true
		}
	}
	return false
}

func validateGitRelease(root string, maxEntries int) error {
	if maxEntries < 1 {
		maxEntries = 100000
	}
	entries := 0
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		entries++
		if entries > maxEntries {
			return errors.New("release exceeds the configured entry limit")
		}
		if path == root || strings.HasPrefix(path, filepath.Join(root, ".git")+string(os.PathSeparator)) || path == filepath.Join(root, ".git") {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file or directory", filepath.Base(path))
		}
		return nil
	})
}

func validateGitReleaseSize(root string, maxBytes int64) error {
	_, err := gitReleaseTreeSize(root, maxBytes)
	return err
}

func gitReleaseTreeSize(root string, maxBytes int64) (int64, error) {
	if maxBytes < 1 {
		return 0, errors.New("release size limit must be positive")
	}
	var total int64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == filepath.Join(root, ".git") || strings.HasPrefix(path, filepath.Join(root, ".git")+string(os.PathSeparator)) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", filepath.Base(path))
		}
		if info.Size() > maxBytes-total {
			return errors.New("release exceeds the configured byte limit")
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

func newRequestID() string {
	id, err := randomSecret()
	if err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return id
}
