package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
	"golang.org/x/sys/unix"
)

type AppManifest struct {
	Site    string `json:"site"`
	Domain  string `json:"domain"`
	Version string `json:"node_version"`
	Port    int    `json:"port"`
	Root    string `json:"root"`
	State   string `json:"state"`
}

func (a *App) appList(w http.ResponseWriter, r *http.Request) {
	apps, err := managedAppsWithError(a.Config.AppRoot)
	if err != nil {
		http.Error(w, "unable to inspect application manifests", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": apps})
}

func (a *App) appDeploy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var app AppManifest
	if err := decodeJSON(w, r, 8192, &app); err != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	app.Domain = strings.ToLower(strings.TrimSpace(app.Domain))
	if safeUser(app.Site) == "" || len(app.Domain)+len(app.Site) > 220 || !domainname.Valid(app.Domain) || !nodeVersionPattern.MatchString(app.Version) || app.Port < 1024 || app.Port > 65535 {
		http.Error(w, "invalid site, Node version, or port", 422)
		return
	}
	if _, err := localBackend("http://127.0.0.1:" + strconv.Itoa(app.Port)); err != nil {
		writePublicError(w, r, http.StatusUnprocessableEntity, publicError("invalid_backend", "the application backend is invalid", err))
		return
	}
	if _, ok := a.requireSiteAccess(w, r, app.Site, "site is not assigned to this account", http.StatusForbidden); !ok {
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
		http.Error(w, "insufficient token scope for app deployment", http.StatusForbidden)
		return
	}
	if _, err := existingManagedDocRoot(a.Config, app.Site); err != nil {
		http.Error(w, "site document root does not exist", 422)
		return
	}
	operationCtx := r.Context()
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(operationCtx, app.Site)
	if lockErr != nil {
		http.Error(w, "app deployment is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "app deployment cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	principal := siteOperationPrincipalFromRequest(a.Auth, r)
	app, status, message, err := a.applyAppDeployment(operationCtx, principal, app)
	if err != nil {
		http.Error(w, message, status)
		return
	}
	writeJSON(w, http.StatusAccepted, app)
}

func (a *App) applyAppDeployment(operationCtx context.Context, principal siteOperationPrincipal, app AppManifest) (AppManifest, int, string, error) {
	if !a.durableSiteOperationScopeAllowed(principal, "site:deploy") {
		return AppManifest{}, http.StatusForbidden, "app deployment is not authorized for this principal", errors.New("app deployment is not authorized for this principal")
	}
	// Discover the document root beneath the managed roots rather than
	// stat a path built from the (request or job payload) site name; this
	// also refuses a symlinked root.
	root, rootErr := existingManagedDocRoot(a.Config, app.Site)
	if rootErr != nil {
		return AppManifest{}, http.StatusUnprocessableEntity, "site document root does not exist", rootErr
	}
	app.Root = root
	if err := operationCtx.Err(); err != nil {
		return AppManifest{}, http.StatusConflict, "app deployment cancelled because the mutation lock was lost", err
	}
	if err := os.MkdirAll(a.Config.AppRoot, 0750); err != nil {
		return AppManifest{}, http.StatusInternalServerError, "unable to create app state directory", err
	}
	previous, hadPrevious, previousErr := readAppStateFile(a.Config, app.Site, ".json")
	if previousErr != nil {
		return AppManifest{}, http.StatusInternalServerError, "unable to read existing app manifest", previousErr
	}
	var previousManifest *AppManifest
	if hadPrevious {
		var parsed AppManifest
		if err := json.Unmarshal(previous, &parsed); err != nil || !validAppManifest(a.Config, parsed, app.Site) {
			return AppManifest{}, http.StatusConflict, "existing app manifest is invalid; refusing to replace unmanaged runtime state", errors.New("existing app manifest is invalid")
		}
		previousManifest = &parsed
	}
	operationCtx, releasePorts, err := a.acquireAppPortLock(operationCtx)
	if err != nil {
		return AppManifest{}, http.StatusConflict, "application port check is busy", err
	}
	defer releasePorts()
	if err := requireAppPortRouting(operationCtx, a.Config); err != nil {
		log.Printf("app deploy %s: application port routing is unavailable: %v", app.Site, err)
		return AppManifest{}, http.StatusServiceUnavailable, "application port routing is unavailable; deployment refused", err
	}
	if err := appPortConflict(a.Config, app.Site, appPortKindNode, app.Port); err != nil {
		if errors.Is(err, errAppPortTaken) {
			return AppManifest{}, http.StatusConflict, err.Error(), err
		}
		return AppManifest{}, http.StatusInternalServerError, "unable to check the application port", err
	}
	previousBackup, hadPreviousBackup, backupReadErr := readAppStateFile(a.Config, app.Site, ".json.bak")
	if backupReadErr != nil {
		return AppManifest{}, http.StatusInternalServerError, "unable to read existing app rollback state", backupReadErr
	}
	if err := operationCtx.Err(); err != nil {
		return AppManifest{}, http.StatusConflict, "app deployment cancelled because the mutation lock was lost", err
	}
	deployment := app.Domain + " on port " + strconv.Itoa(app.Port)
	intent, err := BeginSecurityAudit(a.Config.AuditLog, principal.Actor, "app.deployed", app.Site, deployment)
	if err != nil {
		return AppManifest{}, http.StatusServiceUnavailable, "security audit unavailable; app deployment refused", err
	}
	var outcome string
	defer intent.Finish(&outcome, "application service was not applied; previous configuration kept")
	app.State = "running"
	cleanupPending, err := activateAppManifest(operationCtx, a.Config, "app-deploy", app, previous, previousManifest, previousBackup, hadPreviousBackup)
	if err != nil {
		var activationErr *appActivationFailure
		if errors.As(err, &activationErr) && activationErr.RecoveryErr != nil {
			outcome = deployment + "; rollback incomplete: " + activationErr.RecoveryErr.Error()
			log.Printf("app deploy %s: activation failed and recovery is pending: %v", app.Site, err)
			return AppManifest{}, http.StatusServiceUnavailable, "application activation failed and rollback is incomplete; operator recovery is required", err
		}
		log.Printf("app deploy %s: activation failed; previous generation restored: %v", app.Site, err)
		return AppManifest{}, http.StatusBadGateway, "application service could not be applied; the previous configuration was restored", err
	}
	if cleanupPending {
		log.Printf("app deploy %s: committed activation journal cleanup is pending startup recovery", app.Site)
	}
	outcome = deployment
	a.invalidateAppsCache()
	return app, http.StatusAccepted, "", nil
}

func restoreAppActivation(cfg Config, ctx context.Context, journal *appActivationJournal) error {
	if journal == nil {
		return errors.New("application activation journal is missing")
	}
	manifestPath, err := safePath(cfg.AppRoot, journal.Site+".json")
	if err != nil || filepath.Clean(journal.ManifestPath) != filepath.Clean(manifestPath) {
		return errors.New("application activation journal contains an invalid manifest path")
	}
	if journal.HadPrevious && journal.RestoreManifest != nil {
		err = restoreAppProcess(ctx, cfg, *journal.RestoreManifest)
	} else if !journal.HadPrevious {
		err = runAppLifecycle(ctx, cfg, "stop", journal.Site)
	}
	if err != nil {
		return err
	}
	if journal.HadPrevious {
		if err := writeAtomic(manifestPath, journal.Previous, 0600); err != nil {
			return err
		}
	} else if err := removeAppManifest(cfg, journal.Site, manifestPath); err != nil {
		return err
	}
	if journal.Version >= 2 {
		if err := restoreAppBackup(cfg, journal.Site, journal.PreviousBackup, journal.HadPreviousBackup); err != nil {
			return err
		}
	}
	if err := reconcileAppRollbackProxy(ctx, cfg, journal, false); err != nil {
		return err
	}
	return journal.cleanup()
}

type appActivationFailure struct {
	Cause       error
	RecoveryErr error
}

func (e *appActivationFailure) Error() string {
	if e.RecoveryErr != nil {
		return fmt.Sprintf("activation failed: %v; recovery failed: %v", e.Cause, e.RecoveryErr)
	}
	return fmt.Sprintf("activation failed and previous state was restored: %v", e.Cause)
}

func (e *appActivationFailure) Unwrap() error { return e.Cause }

// compensateAppActivation must outlive cancellation of the operation being
// compensated. Preserve the context values (including the mutation fencing
// token), but give restoration its own bounded deadline. The broker still
// rejects the compensation if the lease has actually been lost.
func compensateAppActivation(ctx context.Context, cfg Config, journal *appActivationJournal) error {
	recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), helperServiceLifecycleTimeout)
	defer cancel()
	return restoreAppActivation(cfg, recoveryCtx, journal)
}

// activateAppManifest journals both runtime activation and manifest/rollback
// metadata publication. The committed state is durable before journal cleanup,
// so startup can distinguish a completed activation from work to compensate.
// operation names its lab kill points (app-deploy or app-rollback).
func activateAppManifest(ctx context.Context, cfg Config, operation string, target AppManifest, previous []byte, previousManifest *AppManifest, previousBackup []byte, hadPreviousBackup bool) (bool, error) {
	return activateAppManifestWithHook(ctx, cfg, operation, target, previous, previousManifest, previousBackup, hadPreviousBackup, nil)
}

func activateAppManifestWithHook(ctx context.Context, cfg Config, operation string, target AppManifest, previous []byte, previousManifest *AppManifest, previousBackup []byte, hadPreviousBackup bool, beforeCommit func(context.Context) error) (bool, error) {
	manifestPath, err := safePath(cfg.AppRoot, target.Site+".json")
	if err != nil {
		return false, err
	}
	target.State = "running"
	data, err := json.MarshalIndent(target, "", "  ")
	if err != nil {
		return false, err
	}
	targetBytes := append(data, '\n')
	journal, err := newAppActivationJournalWithBackup(cfg, target.Site, manifestPath, previous, previousManifest, previousBackup, hadPreviousBackup)
	if err != nil {
		return false, err
	}
	journal.ProxyRollback = operation == "app-rollback" && beforeCommit != nil
	if err := journal.setTarget(targetBytes, previous, previousManifest != nil); err != nil {
		return false, err
	}
	if err := journal.setState("runtime_applying"); err != nil {
		return false, err
	}
	compensate := func(cause error) (bool, error) {
		recoveryErr := compensateAppActivation(ctx, cfg, journal)
		return false, &appActivationFailure{Cause: cause, RecoveryErr: recoveryErr}
	}
	if err := ctx.Err(); err != nil {
		return compensate(err)
	}
	if err := applyAppProcess(ctx, cfg, target); err != nil {
		return compensate(err)
	}
	if err := journal.setState("runtime_applied"); err != nil {
		return compensate(err)
	}
	// The runtime runs the target but neither manifest has moved: startup
	// recovery restores the previous generation from the journal.
	processKillInjection(operation, "runtime-applied")
	if err := ctx.Err(); err != nil {
		return compensate(err)
	}
	backupPath, err := safePath(cfg.AppRoot, target.Site+".json.bak")
	if err != nil {
		return compensate(err)
	}
	if previousManifest != nil {
		if err := writeAtomic(backupPath, previous, 0600); err != nil {
			return compensate(err)
		}
	} else if err := removeAppBackup(cfg, target.Site); err != nil {
		return compensate(err)
	}
	if err := ctx.Err(); err != nil {
		return compensate(err)
	}
	if err := writeAtomic(manifestPath, targetBytes, 0600); err != nil {
		return compensate(err)
	}
	// Both manifests name the target but the journal is not committed:
	// startup recovery must put back the previous manifest and backup too.
	processKillInjection(operation, "manifest-written")
	if err := ctx.Err(); err != nil {
		return compensate(err)
	}
	if beforeCommit != nil {
		if err := beforeCommit(ctx); err != nil {
			return compensate(err)
		}
		processKillInjection(operation, "proxy-applied")
	}
	if err := journal.setState("committed"); err != nil {
		return compensate(err)
	}
	// Committed but not cleaned up: startup recovery keeps the target.
	processKillInjection(operation, "committed")
	if err := journal.cleanup(); err != nil {
		return true, nil
	}
	return false, nil
}

const maxAppStateFileBytes = 1 << 20

func readAppStateFile(cfg Config, site, suffix string) ([]byte, bool, error) {
	if safeUser(site) == "" || (suffix != ".json" && suffix != ".json.bak") {
		return nil, false, errors.New("invalid application state path")
	}
	path, err := safePath(cfg.AppRoot, site+suffix)
	if err != nil {
		return nil, false, err
	}
	f, _, err := openRegularNoFollow(path, nil)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxAppStateFileBytes+1))
	closeErr := f.Close()
	if readErr != nil {
		return nil, false, readErr
	}
	if closeErr != nil {
		return nil, false, closeErr
	}
	if len(data) > maxAppStateFileBytes {
		return nil, false, errors.New("application state file exceeds size limit")
	}
	return data, true, nil
}

func restoreAppBackup(cfg Config, site string, previous []byte, existed bool) error {
	if safeUser(site) == "" {
		return errors.New("application rollback site is invalid")
	}
	path, err := safePath(cfg.AppRoot, site+".json.bak")
	if err != nil {
		return err
	}
	if existed {
		return writeAtomic(path, previous, 0600)
	}
	return removeAppBackup(cfg, site)
}

func removeAppBackup(cfg Config, site string) error {
	if strings.TrimSpace(cfg.AppRoot) == "" || safeUser(site) == "" {
		return errors.New("application rollback site is invalid")
	}
	root, err := filepath.Abs(cfg.AppRoot)
	if err != nil {
		return err
	}
	dirFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dirFD)
	err = unix.Unlinkat(dirFD, site+".json.bak", 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

// moveAppProxyAfterRollback points the site's proxy at the rolled-back
// release when the rollback changed the port and the proxy served the
// release it replaced, on loopback and that release's port. A proxy an
// administrator pointed elsewhere, one for a different domain, or one this
// web server's configuration cannot be read back from is left alone. The
// caller runs it while the activation journal is still uncommitted so startup
// recovery can move the proxy with whichever generation it keeps.
func (a *App) moveAppProxyAfterRollback(ctx context.Context, principal siteOperationPrincipal, from, to AppManifest) (bool, error) {
	request, err := appRollbackProxyRequest(a.Config, from, to)
	if err != nil {
		return false, err
	}
	if request == nil {
		return false, nil
	}
	if _, err := a.applyProxyDeployment(ctx, principal, *request); err != nil {
		return false, fmt.Errorf("move the proxy to port %d: %w", to.Port, err)
	}
	return true, nil
}

func appRollbackProxyRequest(cfg Config, from, to AppManifest) (*proxyRequest, error) {
	if from.Port == to.Port || !strings.EqualFold(from.Domain, to.Domain) {
		return nil, nil
	}
	path, err := safePath(cfg.ProxyRoot, proxyConfigName(cfg.WebServer, from.Site, from.Domain))
	if err != nil {
		return nil, fmt.Errorf("locate the proxy configuration: %w", err)
	}
	config, hadProxy, err := readOptionalFile(path, maxProxyConfigFileBytes)
	if err != nil {
		return nil, fmt.Errorf("read the proxy configuration: %w", err)
	}
	if !hadProxy {
		return nil, nil
	}
	backend, err := previousNodeProxyBackend(cfg.WebServer, config)
	if err != nil {
		log.Printf("app rollback %s: leaving the proxy in place: %v", from.Site, err)
		return nil, nil
	}
	if customerNodeBackendAllowed("http://"+backend, from.Port) != nil {
		return nil, nil
	}
	host, _, err := net.SplitHostPort(backend)
	if err != nil {
		return nil, nil
	}
	target := "http://" + net.JoinHostPort(host, strconv.Itoa(to.Port))
	return &proxyRequest{Site: from.Site, Domain: from.Domain, Backend: target}, nil
}

// reconcileAppRollbackProxy follows the activation journal's decision: a
// committed rollback points its loopback proxy at the target generation; an
// interrupted rollback restores the proxy to the generation recovery kept.
// It runs before journal cleanup, making each direction safe to retry.
func reconcileAppRollbackProxy(ctx context.Context, cfg Config, journal *appActivationJournal, committed bool) error {
	if journal == nil || !journal.ProxyRollback {
		return nil
	}
	if journal.RestoreManifest == nil {
		return errors.New("application proxy rollback has no source generation")
	}
	var target AppManifest
	if err := json.Unmarshal(journal.TargetManifest, &target); err != nil || !validAppManifest(cfg, target, journal.Site) {
		return errors.New("application proxy rollback target is invalid")
	}
	from, to := *journal.RestoreManifest, target
	if !committed {
		from, to = target, *journal.RestoreManifest
	}
	request, err := appRollbackProxyRequest(cfg, from, to)
	if err != nil || request == nil {
		return err
	}
	backend, err := localBackend(request.Backend)
	if err != nil {
		return fmt.Errorf("validate recovered proxy backend: %w", err)
	}
	return runProxyMutation(ctx, cfg, "apply", request.Site, request.Domain, backend)
}

// removeSiteAppState removes a deleted site's Node manifest, Node rollback
// manifest and Python manifest.
func removeSiteAppState(cfg Config, site string) error {
	manifestPath, err := safePath(cfg.AppRoot, site+".json")
	if err != nil {
		return err
	}
	if err := removeAppManifest(cfg, site, manifestPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove Node manifest: %w", err)
	}
	if err := removeAppBackup(cfg, site); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove Node rollback manifest: %w", err)
	}
	return removePythonManifest(cfg.AppRoot, site)
}

// removeAppManifest removes only the manifest for a validated site identity.
// Opening the configured app directory without following symlinks and unlinking
// by basename prevents a persisted journal from turning recovery into a
// pathname-based delete outside the app root.
func removeAppManifest(cfg Config, site, expectedPath string) error {
	if safeUser(site) == "" {
		return errors.New("application manifest site is invalid")
	}
	manifestPath, err := safePath(cfg.AppRoot, site+".json")
	if err != nil || filepath.Clean(manifestPath) != filepath.Clean(expectedPath) {
		return errors.New("application manifest path is invalid")
	}
	root, err := filepath.Abs(cfg.AppRoot)
	if err != nil {
		return err
	}
	dirFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dirFD)
	err = unix.Unlinkat(dirFD, site+".json", 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

func (a *App) appAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/apps/"), "/")
	allowed := map[string]bool{"start": true, "stop": true, "restart": true, "rollback": true}
	if len(parts) != 2 || safeUser(parts[0]) == "" || !allowed[parts[1]] {
		http.Error(w, "invalid app action", 422)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, parts[0], "site is not assigned to this account", http.StatusForbidden); !ok {
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
		http.Error(w, "insufficient token scope for app operations", http.StatusForbidden)
		return
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), parts[0])
	if lockErr != nil {
		http.Error(w, "app operation is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if parts[1] != "stop" {
		if err := requireAppPortRouting(operationCtx, a.Config); err != nil {
			http.Error(w, "application port routing is unavailable; app operation refused", http.StatusServiceUnavailable)
			return
		}
	}
	if parts[1] == "rollback" {
		backup, hadBackup, err := readAppStateFile(a.Config, parts[0], ".json.bak")
		if err != nil || !hadBackup {
			http.Error(w, "no previous app release is available", 409)
			return
		}
		var previous AppManifest
		if json.Unmarshal(backup, &previous) != nil || !validAppManifest(a.Config, previous, parts[0]) {
			http.Error(w, "invalid previous app release", 500)
			return
		}
		current, hadCurrent, err := readAppStateFile(a.Config, parts[0], ".json")
		if err != nil || !hadCurrent {
			http.Error(w, "current app manifest is unavailable", 500)
			return
		}
		var currentManifest AppManifest
		if json.Unmarshal(current, &currentManifest) != nil || !validAppManifest(a.Config, currentManifest, parts[0]) {
			http.Error(w, "current app manifest is invalid", 500)
			return
		}
		portCtx, releasePorts, err := a.acquireAppPortLock(operationCtx)
		if err != nil {
			http.Error(w, "application port check is busy", http.StatusConflict)
			return
		}
		defer releasePorts()
		operationCtx = portCtx
		if err := appPortConflict(a.Config, parts[0], appPortKindNode, previous.Port); err != nil {
			log.Printf("app rollback %s: %v", parts[0], err)
			if errors.Is(err, errAppPortTaken) {
				http.Error(w, "the previous release's port is no longer available", http.StatusConflict)
			} else {
				http.Error(w, "unable to check the previous release's port", http.StatusInternalServerError)
			}
			return
		}
		// Applying a release always leaves the service enabled and running.
		previous.State = "running"
		var proxyMoved bool
		principal := siteOperationPrincipalFromRequest(a.Auth, r)
		cleanupPending, activationErr := activateAppManifestWithHook(operationCtx, a.Config, "app-rollback", previous, current, &currentManifest, backup, hadBackup, func(ctx context.Context) error {
			var err error
			proxyMoved, err = a.moveAppProxyAfterRollback(ctx, principal, currentManifest, previous)
			return err
		})
		if activationErr != nil {
			log.Printf("app rollback %s: %v", parts[0], activationErr)
			var rollbackErr *appActivationFailure
			if errors.As(activationErr, &rollbackErr) && rollbackErr.RecoveryErr != nil {
				http.Error(w, "app rollback failed and recovery is incomplete; operator intervention is required", http.StatusServiceUnavailable)
			} else {
				http.Error(w, "app rollback failed; previous runtime and manifests were restored", http.StatusBadGateway)
			}
			return
		}
		if cleanupPending {
			log.Printf("app rollback %s: committed activation journal cleanup is pending startup recovery", parts[0])
		}
		a.invalidateAppsCache()
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "app.rollback", parts[0], "systemd action")
		writeJSON(w, http.StatusAccepted, map[string]any{"site": parts[0], "action": parts[1], "proxy_moved": proxyMoved})
		return
	} else if status, message, err := a.runAppStateAction(operationCtx, parts[0], parts[1]); err != nil {
		log.Printf("app %s %s: %v", parts[1], parts[0], err)
		a.invalidateAppsCache()
		http.Error(w, message, status)
		return
	}
	a.invalidateAppsCache()
	TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "app."+parts[1], parts[0], "systemd action")
	writeJSON(w, http.StatusAccepted, map[string]string{"site": parts[0], "action": parts[1]})
}

func validAppManifest(cfg Config, app AppManifest, site string) bool {
	if app.Site != site || safeUser(app.Site) == "" || !domainname.Valid(strings.ToLower(app.Domain)) || !nodeVersionPattern.MatchString(app.Version) || app.Port < 1024 || app.Port > 65535 {
		return false
	}
	expected, err := siteDocRoot(cfg, site)
	if err != nil {
		return false
	}
	return filepath.Clean(app.Root) == filepath.Clean(expected)
}

// applyAppProcess publishes the Node process configuration for app.
func applyAppProcess(ctx context.Context, cfg Config, app AppManifest) error {
	version := strings.TrimPrefix(app.Version, "v")
	if handled, err := runAppBroker(ctx, cfg, rootbroker.AppRequest{Action: "apply", Site: app.Site, Version: version, Root: app.Root, Port: app.Port}); handled {
		return err
	}
	return runHelperCommandWithTimeout(ctx, cfg, helperServiceLifecycleTimeout, cfg.AppCtl, "apply", app.Site, version, app.Root, strconv.Itoa(app.Port))
}

// restoreAppProcess re-applies manifest after a failed rollback and returns the
// service to the recorded state, since apply always leaves it running.
func restoreAppProcess(ctx context.Context, cfg Config, manifest AppManifest) error {
	if err := applyAppProcess(ctx, cfg, manifest); err != nil {
		return err
	}
	if manifest.State == "stopped" {
		return runAppLifecycle(ctx, cfg, "stop", manifest.Site)
	}
	return nil
}

// runAppStateAction starts, stops or restarts a deployed application. A
// durable activation journal keeps the runtime and manifest generation
// recoverable if the process exits between the service action and state write.
func (a *App) runAppStateAction(ctx context.Context, site, action string) (int, string, error) {
	current, exists, err := readAppStateFile(a.Config, site, ".json")
	if errors.Is(err, os.ErrNotExist) || (err == nil && !exists) {
		return http.StatusConflict, "application is not deployed", os.ErrNotExist
	}
	if err != nil {
		return http.StatusInternalServerError, "current app manifest is unavailable", err
	}
	var manifest AppManifest
	if err := json.Unmarshal(current, &manifest); err != nil {
		return http.StatusInternalServerError, "current app manifest is invalid", err
	}
	if !validAppManifest(a.Config, manifest, site) {
		return http.StatusInternalServerError, "current app manifest is invalid", errors.New("manifest failed validation")
	}
	previousManifest := manifest
	previousBackup, hadPreviousBackup, err := readAppStateFile(a.Config, site, ".json.bak")
	if err != nil {
		return http.StatusInternalServerError, "app rollback state is unavailable", err
	}
	manifest.State = "running"
	if action == "stop" {
		manifest.State = "stopped"
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return http.StatusInternalServerError, "unable to encode app manifest", err
	}
	cleanupPending, transitionErr := applyAppStateTransition(ctx, a.Config, manifest, current, &previousManifest, previousBackup, hadPreviousBackup, append(data, '\n'), action)
	if transitionErr != nil {
		var activationErr *appActivationFailure
		if errors.As(transitionErr, &activationErr) && activationErr.RecoveryErr != nil {
			return http.StatusServiceUnavailable, "app action failed and recovery is incomplete; operator intervention is required", transitionErr
		}
		return http.StatusBadGateway, "app action failed; prior runtime and state were restored", transitionErr
	}
	if cleanupPending {
		log.Printf("app action %s %s: committed activation journal cleanup is pending startup recovery", action, site)
	}
	return 0, "", nil
}

func applyAppStateTransition(ctx context.Context, cfg Config, target AppManifest, previous []byte, previousManifest *AppManifest, previousBackup []byte, hadPreviousBackup bool, targetBytes []byte, action string) (bool, error) {
	manifestPath, err := safePath(cfg.AppRoot, target.Site+".json")
	if err != nil {
		return false, err
	}
	journal, err := newAppActivationJournalWithBackup(cfg, target.Site, manifestPath, previous, previousManifest, previousBackup, hadPreviousBackup)
	if err != nil {
		return false, err
	}
	if err := journal.setTarget(targetBytes, previousBackup, hadPreviousBackup); err != nil {
		return false, err
	}
	if err := journal.setState("runtime_applying"); err != nil {
		return false, err
	}
	compensate := func(cause error) (bool, error) {
		recoveryErr := compensateAppActivation(ctx, cfg, journal)
		return false, &appActivationFailure{Cause: cause, RecoveryErr: recoveryErr}
	}
	if err := ctx.Err(); err != nil {
		return compensate(err)
	}
	if err := runAppLifecycle(ctx, cfg, action, target.Site); err != nil {
		return compensate(err)
	}
	if err := journal.setState("runtime_applied"); err != nil {
		return compensate(err)
	}
	// The runtime has changed but the manifest has not: startup recovery
	// restores the previous generation from the journal.
	processKillInjection("app-"+action, "runtime-applied")
	if err := ctx.Err(); err != nil {
		return compensate(err)
	}
	if err := writeAtomic(manifestPath, targetBytes, 0600); err != nil {
		return compensate(err)
	}
	// The manifest names the target but the journal is not committed:
	// startup recovery must put back the previous manifest too.
	processKillInjection("app-"+action, "manifest-written")
	if err := ctx.Err(); err != nil {
		return compensate(err)
	}
	if err := journal.setState("committed"); err != nil {
		return compensate(err)
	}
	// Committed but not cleaned up: startup recovery keeps the target.
	processKillInjection("app-"+action, "committed")
	if err := journal.cleanup(); err != nil {
		return true, nil
	}
	return false, nil
}

func (a *App) invalidateAppsCache() {
	if a.MetadataCache != nil {
		a.MetadataCache.InvalidateApps()
	}
}

// runAppLifecycle performs a start, stop, restart or delete of a site's Node process.
func runAppLifecycle(ctx context.Context, cfg Config, action, site string) error {
	if handled, err := runAppBroker(ctx, cfg, rootbroker.AppRequest{Action: action, Site: site}); handled {
		return err
	}
	return runHelperCommandWithTimeout(ctx, cfg, helperServiceLifecycleTimeout, cfg.AppCtl, action, site)
}

// runAppBroker routes an application operation through the typed root broker
// in production and direct-broker lab installs. It reports handled=false when
// the legacy helper path should be used instead.
func runAppBroker(ctx context.Context, cfg Config, app rootbroker.AppRequest) (bool, error) {
	if !cfg.Production && !labDirectRootBrokerEnabled() {
		return false, nil
	}
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return true, err
	}
	operationCtx, cancel := context.WithTimeout(ctx, helperServiceLifecycleTimeout)
	defer cancel()
	resp, err := client.AppOperation(operationCtx, app)
	if err != nil {
		return true, err
	}
	if !resp.OK {
		return true, errors.New(resp.Error)
	}
	return true, nil
}
