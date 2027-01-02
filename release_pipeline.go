package stepanel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
	siteauthority "github.com/cyberducttape/StePanel/internal/sites"
)

// ReleasePipelineRequest accepts a declarative build which must write the
// complete deployable tree to /artifact. The source checkout is read-only in
// the runner, so generated files cannot alter it before validation.
type ReleasePipelineRequest struct {
	Site       string   `json:"site"`
	Repository string   `json:"repository"`
	Ref        string   `json:"ref"`
	Image      string   `json:"image"`
	Commands   []string `json:"commands"`
	Backup     bool     `json:"backup_before_activate"`
}

func (a *App) releasePipeline(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", 403)
		return
	}
	var input ReleasePipelineRequest
	if err := decodeJSON(w, r, releasePipelineBodyLimit, &input); err != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	result, err := a.runReleasePipeline(r.Context(), httpSiteRequester{a, r}, input)
	if err != nil {
		writeSiteOperationError(w, r, err)
		return
	}
	writeJSON(w, 202, result)
}

const releasePipelineBodyLimit = 48 << 10

func validateReleasePipelinePayload(body []byte) error {
	var input ReleasePipelineRequest
	if err := decodeOperationBody(body, releasePipelineBodyLimit, &input); err != nil {
		return errors.New("invalid JSON")
	}
	return nil
}

// executeReleasePipelineCommand runs a queued release pipeline. The service
// re-checks the requester's ownership and scope against current state.
func executeReleasePipelineCommand(a *App, ctx context.Context, command siteOperationCommand, principal siteOperationPrincipal) ([]byte, error) {
	var input ReleasePipelineRequest
	if err := decodeOperationBody(command.Body, releasePipelineBodyLimit, &input); err != nil || safeUser(input.Site) != command.Site {
		return nil, errors.New("invalid release pipeline command")
	}
	return siteOperationResult(a.runReleasePipeline(ctx, durableSiteRequester{a: a, principal: principal, operation: command.Operation}, input))
}

// runReleasePipeline checks out a ref, builds it in the sandboxed runner,
// validates the artifact and activates it. It is the service behind the HTTP
// handler and the durable worker.
func (a *App) runReleasePipeline(ctx context.Context, req siteRequester, input ReleasePipelineRequest) (*gitDeployResult, error) {
	input.Site = safeUser(input.Site)
	input.Repository = strings.TrimSpace(input.Repository)
	input.Ref = strings.TrimSpace(input.Ref)
	input.Image = strings.TrimSpace(input.Image)
	if input.Ref == "" {
		input.Ref = "main"
	}
	if input.Site == "" {
		return nil, operationFailure(422, "invalid release pipeline")
	}
	access, ok := req.siteAccess(input.Site)
	if !ok {
		return nil, operationFailure(422, "invalid release pipeline")
	}
	if !req.customerScope("site:deploy") {
		return nil, operationFailure(http.StatusForbidden, "insufficient token scope for release pipelines")
	}
	if !gitRefPattern.MatchString(input.Ref) || !runnerImagePattern.MatchString(input.Image) || len(input.Commands) == 0 || len(input.Commands) > 16 {
		return nil, operationFailure(422, "invalid release pipeline")
	}
	// The direct /api/runner/build path enforces the registry allowlist
	// and (when configured) the narrow image allowlist; the release
	// pipeline used to accept the pinned-digest regex alone, which let it
	// pull from any registry the runnerImagePattern happened to permit.
	// Apply the same two checks here so the two build paths cannot diverge.
	allowed := map[string]bool{}
	for _, registry := range strings.Split(a.Config.RunnerAllowedRegistries, ",") {
		allowed[strings.TrimSpace(registry)] = true
	}
	imageRef, err := ValidateContainerImageForSite(input.Image, allowed)
	if err != nil {
		return nil, operationFailure(403, "container image not allowed: "+err.Error())
	}
	if patterns := ParseImagePatternList(a.Config.RunnerAllowedImages); len(patterns) > 0 && !ImageAllowedByPatterns(imageRef, patterns) {
		return nil, operationFailure(403, "container image not in the configured STEPANEL_RUNNER_ALLOWED_IMAGES allowlist")
	}
	for _, line := range input.Commands {
		if len(line) == 0 || len(line) > 1024 || strings.ContainsAny(line, "\x00\r\n") {
			return nil, operationFailure(422, "invalid build command")
		}
	}
	repository, err := parseGitRepository(input.Repository, a.Config.GitAllowedHosts)
	if err != nil {
		return nil, operationFailure(422, err.Error())
	}
	siteRoot, err := existingManagedSiteState(a.Config, input.Site)
	if err != nil {
		return nil, operationFailure(422, "invalid site root")
	}
	if _, err := siteDocRoot(a.Config, input.Site); err != nil {
		return nil, operationFailure(422, "invalid site root")
	}
	operationCtx, releaseUnlock, lockErr := a.acquireRequesterSiteLock(ctx, req, input.Site)
	if lockErr != nil {
		return nil, operationFailure(siteLockFailure(lockErr, "site is busy"))
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		return nil, operationFailure(http.StatusConflict, "release cancelled because the mutation lock was lost")
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, req.actor(), "site.release.pipeline", input.Site, input.Repository+"@"+input.Ref)
	if err != nil {
		return nil, errAuditRefusal
	}
	var outcome string
	defer intent.Finish(&outcome, "pipeline did not activate a release")
	ctx, cancel := context.WithTimeout(operationCtx, 20*time.Minute)
	defer cancel()
	deploymentID, err := newJobID("deployment")
	if err != nil {
		return nil, operationFailure(http.StatusInternalServerError, "could not create deployment identity")
	}
	result := gitDeployResult{DeploymentID: deploymentID, Site: input.Site, Repository: input.Repository, Ref: input.Ref}
	if err := a.recordDeployment(input.Site, "checkout", "running", "pipeline checkout started", result, ""); err != nil {
		return nil, errDeploymentHistoryUnavailable
	}
	release, commit, releaseOwner, err := a.checkoutPipelineRelease(ctx, access, repository, input.Ref)
	if err != nil {
		_ = a.recordDeployment(input.Site, "checkout", "failed", err.Error(), result, "") // failure already marks readiness
		return nil, operationFailure(502, "Git checkout failed")
	}
	result.Commit = commit
	defer func() {
		logStagingDiscardFailure(release, a.discardSiteReleaseStaging(context.Background(), input.Site, release))
		if releaseOwner != nil {
			_ = releaseOwner.Close()
		}
	}()
	if input.Backup {
		if err := a.recordDeployment(input.Site, "backup", "running", "pre-activation backup started", result, ""); err != nil {
			return nil, errDeploymentHistoryUnavailable
		}
		if _, err := createSiteBackupContext(operationCtx, a.Config, access, true, a.capacityLedger()); err != nil {
			_ = a.recordDeployment(input.Site, "backup", "failed", err.Error(), result, "") // failure already marks readiness
			return nil, operationFailure(502, "pre-activation backup failed")
		}
		if err := a.recordDeployment(input.Site, "backup", "completed", "verified pre-activation backup", result, ""); err != nil {
			return nil, errDeploymentHistoryUnavailable
		}
	}
	if err := a.runPipelineBuild(ctx, input.Site, input.Image, input.Commands, release); err != nil {
		_ = a.recordDeployment(input.Site, "build", "failed", err.Error(), result, "") // failure already marks readiness
		return nil, operationFailure(502, "sandboxed build failed")
	}
	artifact := filepath.Join(siteRoot, ".stepanel-artifact")
	if err := validateGitRelease(artifact, a.Config.MaxEntries); err != nil {
		_ = a.recordDeployment(input.Site, "build", "failed", "artifact unsafe: "+err.Error(), result, artifact) // failure already marks readiness
		return nil, operationFailure(422, "build artifact is unsafe")
	}
	artifactBytes, err := gitReleaseTreeSize(artifact, a.Config.GitReleaseMaxTreeBytes)
	if err != nil {
		_ = a.recordDeployment(input.Site, "build", "failed", "artifact size limit exceeded", result, artifact) // failure already marks readiness
		return nil, operationFailure(422, "build artifact exceeds the release size limit")
	}
	if err := a.discardSiteReleaseStaging(operationCtx, input.Site, release); err != nil {
		log.Printf("release pipeline checkout cleanup failed for site %s: %v", input.Site, err)
		_ = a.recordDeployment(input.Site, "build", "failed", "could not discard Git checkout staging: "+err.Error(), result, release)
		return nil, operationFailure(500, "could not replace source with artifact")
	}
	_ = releaseOwner.Close()
	releaseOwner = nil
	// The runner artifact and Git checkout may be governed by different quota
	// identities. A rename can therefore fail even on the same filesystem. Copy
	// the validated artifact into a fresh manager-owned stage and reserve the
	// temporary duplicate space before writing it.
	release, releaseOwner, err = a.createSiteReleaseStaging(operationCtx, input.Site, ".stepanel-release-")
	if err != nil {
		log.Printf("release pipeline staging directory creation failed for site %s: %v", input.Site, err)
		_ = a.recordDeployment(input.Site, "build", "failed", "could not create artifact staging directory: "+err.Error(), result, artifact)
		return nil, operationFailure(500, "could not create release staging directory")
	}
	artifactReservation, err := a.capacityLedger().reserve(a.Config, "git-pipeline-artifact", release, []capacityDemand{{Path: gitStageCapacityPath(release), Bytes: uint64(artifactBytes)}})
	if err != nil {
		log.Printf("release pipeline artifact admission failed for site %s: %v", input.Site, err)
		_ = a.recordDeployment(input.Site, "build", "failed", err.Error(), result, artifact)
		return nil, operationFailure(http.StatusInsufficientStorage, "insufficient capacity to stage build artifact")
	}
	defer artifactReservation.release()
	if err := copyGitArtifactTree(operationCtx, artifact, release, a.Config.GitReleaseMaxTreeBytes, artifactBytes); err != nil {
		log.Printf("release pipeline artifact copy failed for site %s: %v", input.Site, err)
		_ = a.recordDeployment(input.Site, "build", "failed", err.Error(), result, artifact)
		return nil, operationFailure(500, "could not stage build artifact")
	}
	if err := runRunnerBuild(operationCtx, a.Config, rootbroker.RunnerRequest{Action: "artifact-cleanup", Site: input.Site}); err != nil {
		log.Printf("release pipeline artifact cleanup failed for site %s: %v", input.Site, err)
		_ = a.recordDeployment(input.Site, "build", "failed", err.Error(), result, artifact)
		return nil, operationFailure(500, "could not clean up build artifact")
	}
	if err := ctx.Err(); err != nil {
		_ = a.recordDeployment(input.Site, "build", "failed", err.Error(), result, release)
		return nil, operationFailure(http.StatusConflict, "release cancelled before activation")
	}
	if _, err := os.Stat(release); err != nil {
		log.Printf("release pipeline staged artifact disappeared for site %s: %v", input.Site, err)
		_ = a.recordDeployment(input.Site, "build", "failed", "staged artifact disappeared: "+err.Error(), result, release)
		return nil, operationFailure(500, "could not stage build artifact")
	}
	if err := validateGitRelease(release, a.Config.MaxEntries); err != nil {
		_ = a.recordDeployment(input.Site, "build", "failed", "staged artifact unsafe: "+err.Error(), result, release)
		return nil, operationFailure(422, "staged build artifact is unsafe")
	}
	if _, err := gitReleaseTreeSize(release, a.Config.GitReleaseMaxTreeBytes); err != nil {
		_ = a.recordDeployment(input.Site, "build", "failed", "staged artifact exceeded size limit: "+err.Error(), result, release)
		return nil, operationFailure(500, "could not stage build artifact")
	}
	if err := a.recordDeployment(input.Site, "build", "completed", "validated sandbox artifact", result, release); err != nil {
		return nil, errDeploymentHistoryUnavailable
	}
	previous, err := a.activatePipelineRelease(operationCtx, input.Site, release)
	if err != nil {
		log.Printf("release pipeline activation failed for site %s: %v", input.Site, err)
		_ = a.recordDeployment(input.Site, "activation", "failed", err.Error(), result, "") // failure already marks readiness
		return nil, operationFailure(503, "atomic activation failed")
	}
	outcome = input.Repository + "@" + commit
	result.Previous = previous
	a.finishCommittedRelease(operationCtx, "activation", "atomic built release activated", release, previous, &result, false)
	return &result, nil
}

func copyGitArtifactTree(ctx context.Context, source, destination string, maxBytes, expectedBytes int64) error {
	if maxBytes < 1 || expectedBytes < 0 || expectedBytes > maxBytes {
		return errors.New("invalid release artifact copy size")
	}
	rootInfo, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return errors.New("release artifact root is not a real directory")
	}
	destinationInfo, err := os.Lstat(destination)
	if err != nil {
		return err
	}
	if destinationInfo.Mode()&os.ModeSymlink != 0 || !destinationInfo.IsDir() {
		return errors.New("release staging root is not a real directory")
	}
	var total int64
	err = filepath.Walk(source, func(path string, info os.FileInfo, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("release artifact contains a symlink: %s", filepath.Base(path))
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(destination, rel)
		if err := rejectSymlinkParents(target, destination); err != nil {
			return err
		}
		if existing, statErr := os.Lstat(target); statErr == nil {
			if existing.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("release staging destination is a symlink: %s", filepath.Base(target))
			}
			return fmt.Errorf("release staging destination already exists: %s", filepath.Base(target))
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		if info.IsDir() {
			mode := (info.Mode().Perm() & 0555) | 0700
			if err := os.Mkdir(target, mode); err != nil {
				return err
			}
			return os.Chmod(target, mode)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("release artifact contains a special file: %s", filepath.Base(path))
		}
		if info.Size() < 0 || info.Size() > maxBytes-total {
			return errors.New("release artifact changed beyond its admitted size")
		}
		in, _, err := openRegularNoFollow(path, info)
		if err != nil {
			return err
		}
		mode := (info.Mode().Perm() & 0555) | 0600
		out, err := openWriteNoFollow(target, mode)
		if err != nil {
			_ = in.Close()
			return err
		}
		written, copyErr := io.CopyN(out, contextReader{ctx: ctx, reader: in}, info.Size())
		if copyErr == nil && written != info.Size() {
			copyErr = io.ErrUnexpectedEOF
		}
		if copyErr == nil {
			copyErr = out.Chmod(mode)
		}
		if copyErr == nil {
			copyErr = out.Sync()
		}
		closeOutErr := out.Close()
		closeInErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeOutErr != nil {
			return closeOutErr
		}
		if closeInErr != nil {
			return closeInErr
		}
		total += written
		return nil
	})
	if err != nil {
		return err
	}
	if total != expectedBytes {
		return fmt.Errorf("release artifact changed during staging: copied %d bytes, expected %d", total, expectedBytes)
	}
	return nil
}

// removeSiteBuildArtifactFor removes the build artifact from the site's
// private state: the legacy site root, or a placed site's private directory
// (ADR-0007). Deletion is rooted at an opened handle on that directory.
func removeSiteBuildArtifactFor(cfg Config, site string) error {
	location, err := siteLocationFor(cfg, site)
	if err != nil {
		return err
	}
	if !location.Placed {
		return removeSiteBuildArtifact(cfg.WebRoot, site)
	}
	private, err := os.OpenRoot(location.Private)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer private.Close()
	artifact, err := private.Lstat(".stepanel-artifact")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if artifact.Mode()&os.ModeSymlink != 0 || !artifact.IsDir() {
		return errors.New("release artifact changed to a non-directory")
	}
	return private.RemoveAll(".stepanel-artifact")
}

func removeSiteBuildArtifact(webRoot, site string) error {
	web, err := os.OpenRoot(webRoot)
	if err != nil {
		return err
	}
	defer web.Close()
	sites, err := openChildRoot(web, "sites")
	if err != nil {
		return err
	}
	defer sites.Close()
	siteRoot, err := openChildRoot(sites, site)
	if err != nil {
		return err
	}
	defer siteRoot.Close()
	artifact, err := siteRoot.Lstat(".stepanel-artifact")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if artifact.Mode()&os.ModeSymlink != 0 || !artifact.IsDir() {
		return errors.New("release artifact changed to a non-directory")
	}
	return siteRoot.RemoveAll(".stepanel-artifact")
}

func (a *App) checkoutPipelineRelease(ctx context.Context, site SiteCapability, repository gitRepository, ref string) (string, string, *os.File, error) {
	releaseGitSlot, err := a.acquireGitCloneAdmission(ctx)
	if err != nil {
		return "", "", nil, fmt.Errorf("Git pipeline rejected by host memory admission: %w", err)
	}
	defer releaseGitSlot()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return "", "", nil, err
	}
	release, releaseOwner, err := a.createSiteReleaseStaging(ctx, site.Site(), ".stepanel-release-")
	if err != nil {
		return "", "", nil, err
	}
	transferred := false
	defer func() {
		if !transferred {
			logStagingDiscardFailure(release, a.discardSiteReleaseStaging(context.Background(), site.Site(), release))
			_ = releaseOwner.Close()
		}
	}()
	stageLimit, err := gitCloneStageLimit(a.Config.GitReleaseMaxTreeBytes)
	if err != nil {
		return "", "", nil, err
	}
	// A host without enforceable project quotas can never run a Git deploy;
	// report that before the capacity reservation, whose outcome depends on
	// how full the disk happens to be.
	projectID, err := a.enableGitStageQuota(ctx, site.Site(), release, stageLimit)
	if err != nil {
		return "", "", nil, fmt.Errorf("Git pipeline requires enforceable project quotas: %w", err)
	}
	quotaActive := true
	defer func() {
		if quotaActive {
			if clearErr := a.disableGitStageQuota(ctx, site.Site(), release, projectID); clearErr != nil {
				log.Printf("failed to clear Git pipeline project quota for %s: %v", filepath.Base(release), clearErr)
			}
		}
	}()
	reservation, err := a.capacityLedger().reserve(a.Config, "git-pipeline-checkout", release, []capacityDemand{{Path: gitStageCapacityPath(release), Bytes: uint64(stageLimit)}})
	if err != nil {
		return "", "", nil, fmt.Errorf("admit aggregate Git clone staging: %w", err)
	}
	defer reservation.release()
	output, err := cloneGitRepository(ctx, a.Config, site.Site(), repository.URL, ref, release, a.Config.GitReleaseMaxTreeBytes, projectID)
	if err != nil {
		return "", "", nil, err
	}
	commit, err := identifyGitCommit(ctx, gitPath, release)
	if err != nil {
		return "", "", nil, err
	}
	if validateGitRelease(release, a.Config.MaxEntries) != nil || validateGitReleaseSize(release, a.Config.GitReleaseMaxTreeBytes) != nil || os.RemoveAll(filepath.Join(release, ".git")) != nil {
		return "", "", nil, fmt.Errorf("invalid checked-out release: %s", strings.TrimSpace(string(output)))
	}
	if err := a.disableGitStageQuota(ctx, site.Site(), release, projectID); err != nil {
		return "", "", nil, fmt.Errorf("clear temporary Git staging quota: %w", err)
	}
	quotaActive = false
	transferred = true
	return release, commit, releaseOwner, nil
}

func (a *App) runPipelineBuild(ctx context.Context, site, image string, commands []string, root string) error {
	script, err := os.CreateTemp(a.Config.AppRoot, "pipeline-*.sh")
	if err != nil {
		return err
	}
	defer os.Remove(script.Name())
	if _, err = script.WriteString("set -eu\n" + strings.Join(commands, "\n") + "\n"); err == nil {
		err = script.Close()
	}
	if err != nil {
		return err
	}
	if err = os.Chmod(script.Name(), 0600); err != nil {
		return err
	}
	args := a.pipelineBuildArgs(site, image, root, script.Name())
	request, err := runnerRequestFromArgs(args)
	if err != nil {
		return err
	}
	return runRunnerBuild(ctx, a.Config, request)
}

// pipelineBuildArgs constructs the argument list for the stepanel-runnerctl
// build command. It exists as a separate function so the number and order of
// arguments — which must match the helper's fixed positional signature at
// deploy/integrations/stepanel-runnerctl — can be asserted from a unit test
// without invoking the real helper.
func (a *App) pipelineBuildArgs(site, image, root, scriptPath string) []string {
	cpuPercent, memoryMB, tasksMax := a.pipelineResourceLimits(site)
	maxImageBytes := a.Config.RunnerMaxImageBytes
	if maxImageBytes <= 0 {
		maxImageBytes = defaultRunnerMaxImageBytes
	}
	return []string{
		"build",
		site,
		image,
		root,
		scriptPath,
		strconv.Itoa(cpuPercent),
		strconv.Itoa(memoryMB),
		strconv.Itoa(tasksMax),
		a.Config.RunnerNetworkMode,
		strconv.FormatInt(maxImageBytes, 10),
	}
}

func (a *App) pipelineResourceLimits(site string) (cpuPercent, memoryMB, tasksMax int) {
	// Keep builds bounded even for sites created before resource profiles were
	// introduced. A persisted site profile overrides these conservative
	// defaults and remains the source of truth for the application envelope.
	cpuPercent, memoryMB, tasksMax = 100, 512, 128
	if a.Resources == nil {
		return cpuPercent, memoryMB, tasksMax
	}
	a.Resources.mu.RLock()
	profile, ok := a.Resources.values[site]
	a.Resources.mu.RUnlock()
	if ok && validResourceProfile(profile) {
		return profile.CPUPercent, profile.MemoryMB, profile.TasksMax
	}
	return cpuPercent, memoryMB, tasksMax
}
func (a *App) activatePipelineRelease(ctx context.Context, site, release string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	recoveryRoot := a.Config.RecoveryRoot
	if recoveryRoot == "" {
		recoveryRoot = filepath.Join(a.Config.WebRoot, "sites", ".stepanel-recovery")
	}
	journal, err := newReleaseActivationJournal(recoveryRoot, site, release)
	if err != nil {
		return "", err
	}
	if docRoot, docErr := siteDocRoot(a.Config, site); docErr != nil {
		return "", docErr
	} else if err := journal.recordLive(docRoot); err != nil {
		return "", err
	}
	if err := journal.persist(); err != nil {
		return "", fmt.Errorf("persist release activation journal: %w", err)
	}
	a.gitActivationMu.Lock()
	defer a.gitActivationMu.Unlock()
	if err := failureInjection("deploy", "activate"); err != nil {
		_ = journal.cleanup()
		return "", err
	}
	previous, err := a.activateReplacingSite(ctx, site, release)
	if err != nil {
		if errors.Is(err, siteauthority.ErrActivationIndeterminate) {
			// Which tree each path holds is not known. The journal says how
			// to reconcile it; do that now, and leave the journal (and the
			// stage, which may hold the previous release) for startup
			// recovery if it cannot be done.
			recovered, recoverErr := recoverReleaseActivationJournalsFor(recoveryConfig(a.Config, recoveryRoot), site)
			if recoverErr != nil || len(recovered) == 0 {
				return "", errors.Join(err, fmt.Errorf("reconcile interrupted activation (startup recovery will retry): %v", recoverErr))
			}
			return "", fmt.Errorf("activation failed and was reconciled: %w", err)
		}
		_ = journal.cleanup()
		return "", err
	}
	processKillInjection("deploy", "activate")
	if err := journal.markActivated(previous); err != nil {
		if rollbackErr := a.rollbackReplacingSite(ctx, site, previous); rollbackErr != nil {
			return "", fmt.Errorf("persist release activation state: %w; rollback failed: %v", err, rollbackErr)
		}
		_ = journal.cleanup()
		return "", fmt.Errorf("persist release activation state: %w", err)
	}
	if err := siteHelperContext(ctx, a.Config, "seal", site); err != nil {
		if rollbackErr := a.rollbackReplacingSite(ctx, site, previous); rollbackErr != nil {
			return "", fmt.Errorf("seal site after release activation: %w; rollback failed: %v", err, rollbackErr)
		}
		_ = journal.cleanup()
		return "", err
	}
	if err := journal.markCommitted(); err != nil {
		return "", fmt.Errorf("commit release activation journal: %w", err)
	}
	if err := journal.cleanup(); err != nil {
		return "", err
	}
	return previous, nil
}

// recoveryConfig is cfg with the recovery root activation journals use.
func recoveryConfig(cfg Config, recoveryRoot string) Config {
	cfg.RecoveryRoot = recoveryRoot
	return cfg
}
