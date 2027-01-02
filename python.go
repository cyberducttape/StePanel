package stepanel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

var pythonVersionPattern = regexp.MustCompile(`^3\.(12|13)$`)
var pythonEntryPattern = regexp.MustCompile(`^[A-Za-z0-9_./:-]{1,160}$`)
var pythonSitePattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

func normalizePythonApp(app PythonApp) (PythonApp, error) {
	app.Site = safeUser(app.Site)
	app.Version = strings.TrimPrefix(strings.TrimSpace(app.Version), "v")
	app.EntryPoint = strings.TrimSpace(app.EntryPoint)
	if app.Site == "" || !pythonVersionPattern.MatchString(app.Version) || !pythonEntryPattern.MatchString(app.EntryPoint) || app.Port < 1024 || app.Port > 65535 || app.Workers < 1 || app.Workers > 64 {
		return PythonApp{}, errors.New("invalid Python application definition")
	}
	// Root and lifecycle status are server-owned values, never caller intent.
	app.Root, app.State, app.LastError = "", "", ""
	app.PreviousPorts, app.PreviousPort = nil, 0
	return app, nil
}

func decodePythonApp(body []byte) (PythonApp, error) {
	if len(body) > 8192 {
		return PythonApp{}, errors.New("Python application request is too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var app PythonApp
	if err := decoder.Decode(&app); err != nil {
		return PythonApp{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return PythonApp{}, errors.New("request body must contain one JSON value")
	}
	return normalizePythonApp(app)
}

func validatePythonAppPayload(body []byte) error {
	_, err := decodePythonApp(body)
	return err
}

type pythonDeploymentFailure struct {
	status  int
	message string
}

func (e *pythonDeploymentFailure) Error() string { return e.message }

func pythonDeploymentStatus(err error) int {
	var failure *pythonDeploymentFailure
	if errors.As(err, &failure) {
		return failure.status
	}
	return http.StatusBadGateway
}

type PythonApp struct {
	Site       string `json:"site"`
	Version    string `json:"version"`
	EntryPoint string `json:"entrypoint"`
	Port       int    `json:"port"`
	// PreviousPorts keeps prior listeners reserved while a replacement
	// deployment is pending. A pending manifest can mean either runtime is
	// active after an interrupted state save, so retries may retain both.
	PreviousPorts []int  `json:"previous_ports,omitempty"`
	PreviousPort  int    `json:"previous_port,omitempty"` // legacy reservation field
	Workers       int    `json:"workers"`
	Root          string `json:"root"`
	State         string `json:"state"`
	LastError     string `json:"last_error,omitempty"`
}

// pythonManifestDir holds Python manifests apart from Node manifests. They
// were once kept beside them as <site>-python.json, which is also the Node
// manifest path of a site named <site>-python.
const pythonManifestDir = "python"

func pythonManifestPath(root, site string) (string, error) {
	// Keep request-derived names out of filesystem paths unless they match the
	// complete site-name allowlist. The same pattern is enforced when decoding
	// deployment requests, but this boundary also protects recovery callers.
	if !pythonSitePattern.MatchString(site) {
		return "", errors.New("invalid Python application site")
	}
	return safePath(filepath.Join(root, pythonManifestDir), site+".json")
}

// legacyPythonManifestSite reports the site of a manifest stored at the old
// <site>-python.json path. The file is a Python manifest only when its site
// field names the site the path implies; otherwise it is the Node manifest
// of a site whose name ends -python.
func legacyPythonManifestSite(name string, data []byte) (string, bool) {
	stem, ok := strings.CutSuffix(name, "-python.json")
	if !ok || stem == "" || strings.HasPrefix(name, ".") {
		return "", false
	}
	var manifest struct {
		Site string `json:"site"`
	}
	if json.Unmarshal(data, &manifest) != nil || manifest.Site != stem || safeUser(stem) != stem {
		return "", false
	}
	return stem, true
}

// migrateLegacyPythonManifest moves one Python manifest from the old
// <site>-python.json path into pythonManifestDir. The caller holds the site's
// lock. A manifest already at the new path was written later and wins.
func migrateLegacyPythonManifest(root, name string) (string, bool, error) {
	legacyPath, err := safePath(root, name)
	if err != nil {
		return "", false, err
	}
	data, err := readStateFile(legacyPath, maxAppStateFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read legacy Python manifest %s: %w", name, err)
	}
	site, ok := legacyPythonManifestSite(name, data)
	if !ok {
		return "", false, nil
	}
	newPath, err := pythonManifestPath(root, site)
	if err != nil {
		return "", false, err
	}
	if _, err := os.Lstat(newPath); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(newPath), 0750); err != nil {
			return "", false, fmt.Errorf("create Python manifest directory: %w", err)
		}
		if err := writeAtomic(newPath, data, 0600); err != nil {
			return "", false, fmt.Errorf("move Python manifest for %s: %w", site, err)
		}
	} else if err != nil {
		return "", false, fmt.Errorf("inspect Python manifest for %s: %w", site, err)
	}
	if err := os.Remove(legacyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("remove legacy Python manifest %s: %w", name, err)
	}
	return site, true, nil
}

// removePythonManifest forgets a site's Python application, at the current
// path and, if it is still there, the legacy one.
func removePythonManifest(root, site string) error {
	path, err := pythonManifestPath(root, site)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove Python manifest for %s: %w", site, err)
	}
	legacyPath, err := safePath(root, site+"-python.json")
	if err != nil {
		return err
	}
	data, err := readStateFile(legacyPath, maxAppStateFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read legacy Python manifest for %s: %w", site, err)
	}
	if owner, ok := legacyPythonManifestSite(site+"-python.json", data); !ok || owner != site {
		return nil
	}
	if err := os.Remove(legacyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove legacy Python manifest for %s: %w", site, err)
	}
	return nil
}

func savePythonApp(root string, app PythonApp) error {
	if err := os.MkdirAll(filepath.Join(root, pythonManifestDir), 0750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(app, "", "  ")
	if err != nil {
		return err
	}
	manifestPath, err := pythonManifestPath(root, app.Site)
	if err != nil {
		return err
	}
	return writeAtomic(manifestPath, append(data, '\n'), 0600)
}

func loadPythonApp(root, site string) (PythonApp, bool, error) {
	path, err := pythonManifestPath(root, site)
	if err != nil {
		return PythonApp{}, false, err
	}
	data, err := readStateFile(path, maxAppStateFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return PythonApp{}, false, nil
	}
	if err != nil {
		return PythonApp{}, false, err
	}
	var app PythonApp
	if err := json.Unmarshal(data, &app); err != nil {
		return PythonApp{}, false, err
	}
	if app.Site != site || app.Port < 1024 || app.Port > 65535 || app.PreviousPort < 0 || app.PreviousPort > 65535 {
		return PythonApp{}, false, errors.New("Python manifest has invalid site or port ownership")
	}
	for _, port := range app.PreviousPorts {
		if port < 1024 || port > 65535 {
			return PythonApp{}, false, errors.New("Python manifest has invalid previous port ownership")
		}
	}
	return app, true, nil
}

func (a *App) pythonDeploy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", 403)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if err != nil {
		http.Error(w, "invalid JSON", 400)
		return
	}
	app, err := decodePythonApp(body)
	if err != nil {
		http.Error(w, "invalid Python application definition", 422)
		return
	}
	access, ok := a.requireSiteAccess(w, r, app.Site, "site is not assigned to this account", 403)
	if !ok {
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "deploy:write") {
		http.Error(w, "API token lacks the deploy:write scope", 403)
		return
	}
	app, err = a.applyPythonDeployment(r.Context(), a.Auth.AuditActor(r), access, app)
	if err != nil {
		http.Error(w, err.Error(), pythonDeploymentStatus(err))
		return
	}
	writeJSON(w, http.StatusAccepted, app)
}

// executePythonDeploymentCommand is the durable worker adapter. It repeats
// authorization and command validation at execution time, then invokes the
// same lifecycle service as the HTTP adapter without replaying an HTTP route.
func executePythonDeploymentCommand(a *App, ctx context.Context, command siteOperationCommand, principal siteOperationPrincipal) ([]byte, error) {
	app, err := decodePythonApp(command.Body)
	if err != nil || app.Site != command.Site {
		return nil, errors.New("invalid Python deployment command")
	}
	access, err := a.authorizeDurableSiteJob(app.Site, principal.Actor, false)
	if err != nil {
		return nil, fmt.Errorf("Python deployment authorization: %w", err)
	}
	if !a.durableSiteOperationScopeAllowed(principal, "deploy:write") {
		return nil, errors.New("Python deployment authorization: required deploy:write permission is no longer active")
	}
	app, err = a.applyPythonDeployment(ctx, principal.Actor, access, app)
	if err != nil {
		return nil, err
	}
	return json.Marshal(app)
}

func (a *App) applyPythonDeployment(ctx context.Context, actor string, access SiteCapability, app PythonApp) (PythonApp, error) {
	if err := ctx.Err(); err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusConflict, "Python application mutation cancelled because the mutation lock was lost"}
	}
	root, err := siteDocRoot(a.Config, access.Site())
	if err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusUnprocessableEntity, "invalid site root"}
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusUnprocessableEntity, "site document root does not exist"}
	}
	operationCtx, release, err := a.acquireAuthorizedSiteLock(ctx, actor, access)
	if err != nil {
		status, message := siteLockFailure(err, "Python application mutation is busy")
		return PythonApp{}, &pythonDeploymentFailure{status, message}
	}
	defer release()
	if err := operationCtx.Err(); err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusConflict, "Python application mutation cancelled because the mutation lock was lost"}
	}
	// The port lock covers the check and the pending manifest that claims the
	// port, not the long dependency install that follows.
	_, releasePorts, err := a.acquireAppPortLock(operationCtx)
	if err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusConflict, "application port check is busy"}
	}
	portsHeld := true
	unlockPorts := func() {
		if portsHeld {
			portsHeld = false
			releasePorts()
		}
	}
	defer unlockPorts()
	if err := requireAppPortRouting(operationCtx, a.Config); err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusServiceUnavailable, "application port routing is unavailable; deployment refused"}
	}
	if err := appPortConflict(a.Config, app.Site, appPortKindPython, app.Port); err != nil {
		if errors.Is(err, errAppPortTaken) {
			return PythonApp{}, &pythonDeploymentFailure{http.StatusConflict, "the application port is already in use; stop the conflicting service or choose another port before retrying"}
		}
		return PythonApp{}, &pythonDeploymentFailure{http.StatusInternalServerError, "unable to check the application port"}
	}
	previous, exists, err := loadPythonApp(a.Config.AppRoot, app.Site)
	if err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusServiceUnavailable, "could not read the existing Python application state"}
	}
	if exists {
		reservations := append([]int(nil), previous.PreviousPorts...)
		if previous.PreviousPort != 0 {
			reservations = append(reservations, previous.PreviousPort)
		}
		// Pending is ambiguous after a crash: the helper may have switched
		// the listener before the final state write. Keep both claims.
		reservations = append(reservations, previous.Port)
		seen := map[int]bool{app.Port: true}
		for _, port := range reservations {
			if port >= 1024 && port <= 65535 && !seen[port] {
				app.PreviousPorts = append(app.PreviousPorts, port)
				seen[port] = true
			}
		}
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, actor, "python.deployed", app.Site, app.EntryPoint)
	if err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusServiceUnavailable, "Python deployment refused because the security audit could not be recorded"}
	}
	var outcome string
	defer intent.Finish(&outcome, "desired Python application was not persisted")
	app.Root, app.State, app.LastError = root, "pending", ""
	if err := savePythonApp(a.Config.AppRoot, app); err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusServiceUnavailable, "could not persist desired Python application"}
	}
	outcome = app.EntryPoint + "; persisted, reconciliation pending"
	unlockPorts()
	if err := a.applyPythonApp(operationCtx, app); err != nil {
		app.LastError = err.Error()
		if saveErr := savePythonApp(a.Config.AppRoot, app); saveErr != nil {
			TelemetryAudit(a.Config.AuditLog, actor, "python.state_save_failed", app.Site, saveErr.Error())
		}
		return PythonApp{}, &pythonDeploymentFailure{http.StatusBadGateway, "Python application is pending reconciliation"}
	}
	if err := operationCtx.Err(); err != nil {
		app.State, app.LastError = "pending", err.Error()
		if saveErr := savePythonApp(a.Config.AppRoot, app); saveErr != nil {
			TelemetryAudit(a.Config.AuditLog, actor, "python.state_save_failed", app.Site, saveErr.Error())
		}
		return PythonApp{}, &pythonDeploymentFailure{http.StatusConflict, "Python application is pending reconciliation"}
	}
	app.State, app.LastError = "running", ""
	app.PreviousPorts, app.PreviousPort = nil, 0
	if err := savePythonApp(a.Config.AppRoot, app); err != nil {
		return PythonApp{}, &pythonDeploymentFailure{http.StatusServiceUnavailable, "Python application applied but state update is pending"}
	}
	outcome = app.EntryPoint
	return app, nil
}

func (a *App) applyPythonApp(ctx context.Context, app PythonApp) error {
	// Python setup can take 10-30 minutes depending on dependencies.
	// Note: reconciliation context may have shorter deadline; consider moving
	// to async jobs for long-running operations (see docs/STARTUP_READINESS.md).
	if a.Config.Production {
		return runTypedAppOperation(ctx, a.Config, rootbroker.AppRequest{Action: "python-apply", Site: app.Site, Version: app.Version, Root: app.Root, EntryPoint: app.EntryPoint, Port: app.Port, Workers: app.Workers})
	}
	return runHelperCommandWithTimeout(ctx, a.Config, helperPackageBuildTimeout, a.Config.AppCtl, "python-apply", app.Site, app.Version, app.Root, app.EntryPoint, strconv.Itoa(app.Port), strconv.Itoa(app.Workers))
}

func (a *App) reconcilePythonApps(ctx context.Context) (reconciled []string, failed map[string]string) {
	failed = map[string]string{}
	rootEntries, err := os.ReadDir(a.Config.AppRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, failed
		}
		return nil, map[string]string{"state": err.Error()}
	}
	for _, entry := range rootEntries {
		stem, ok := strings.CutSuffix(entry.Name(), "-python.json")
		if !entry.Type().IsRegular() || !ok || safeUser(stem) != stem || stem == "" {
			continue
		}
		_, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, stem)
		if lockErr != nil {
			failed[entry.Name()] = lockErr.Error()
			continue
		}
		if site, moved, err := migrateLegacyPythonManifest(a.Config.AppRoot, entry.Name()); err != nil {
			failed[entry.Name()] = err.Error()
		} else if moved {
			log.Printf("moved the Python manifest of %s to %s/", site, pythonManifestDir)
		}
		releaseUnlock()
	}
	manifestDir := filepath.Join(a.Config.AppRoot, pythonManifestDir)
	entries, err := os.ReadDir(manifestDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, failed
		}
		failed["state"] = err.Error()
		return nil, failed
	}
	for _, entry := range entries {
		site, ok := strings.CutSuffix(entry.Name(), ".json")
		if !entry.Type().IsRegular() || strings.HasPrefix(entry.Name(), ".") || !ok {
			continue
		}
		if safeUser(site) != site || site == "" {
			failed[entry.Name()] = "Python manifest has an invalid site"
			continue
		}
		applied, err := a.reconcilePythonApp(ctx, site)
		if err != nil {
			failed[site] = err.Error()
			continue
		}
		if applied {
			reconciled = append(reconciled, site)
		}
	}
	return reconciled, failed
}

// reconcilePythonApp applies one site's pending Python application. The
// manifest is read again under the site's lock, so a deploy that changed it
// meanwhile is never overwritten with stale state, and the lock refuses a
// suspended site. The site must still have its document root, and the port
// is checked again under the host-wide port lock: a manifest that was valid
// when it was written is not necessarily valid when it is recovered.
func (a *App) reconcilePythonApp(ctx context.Context, site string) (bool, error) {
	operationCtx, releaseUnlock, err := a.acquireSiteMutationLockContext(ctx, site)
	if err != nil {
		return false, err
	}
	defer releaseUnlock()
	path, err := pythonManifestPath(a.Config.AppRoot, site)
	if err != nil {
		return false, err
	}
	data, err := readStateFile(path, maxAppStateFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var app PythonApp
	if err := json.Unmarshal(data, &app); err != nil {
		return false, fmt.Errorf("decode Python manifest: %w", err)
	}
	if app.Site != site {
		return false, errors.New("Python manifest has an invalid site")
	}
	if app.State != "pending" {
		return false, nil
	}
	fail := func(cause error) (bool, error) {
		app.LastError = cause.Error()
		if saveErr := savePythonApp(a.Config.AppRoot, app); saveErr != nil {
			return false, fmt.Errorf("%v; state save failed: %v", cause, saveErr)
		}
		return false, cause
	}
	// The document root is resolved now, as a deploy does, rather than
	// trusted from the manifest: the site may have moved or gone.
	root, err := siteDocRoot(a.Config, site)
	if err != nil {
		return fail(fmt.Errorf("site document root is invalid: %w", err))
	}
	if info, statErr := os.Stat(root); statErr != nil || !info.IsDir() {
		return fail(errors.New("site document root does not exist"))
	}
	app.Root = root
	_, releasePorts, err := a.acquireAppPortLock(operationCtx)
	if err != nil {
		return fail(fmt.Errorf("application port check is busy: %w", err))
	}
	portErr := appPortConflict(a.Config, site, appPortKindPython, app.Port)
	releasePorts()
	if portErr != nil {
		return fail(fmt.Errorf("Python application port %d: %w", app.Port, portErr))
	}
	if err := a.applyPythonApp(operationCtx, app); err != nil {
		return fail(err)
	}
	if err := operationCtx.Err(); err != nil {
		return fail(fmt.Errorf("Python reconciliation cancelled because the mutation lock was lost: %w", err))
	}
	app.State, app.LastError = "running", ""
	app.PreviousPorts, app.PreviousPort = nil, 0
	if err := savePythonApp(a.Config.AppRoot, app); err != nil {
		return false, err
	}
	return true, nil
}

func (a *App) pythonAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", 403)
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/python/"), "/"), "/")
	if len(parts) != 2 || safeUser(parts[0]) == "" || (parts[1] != "start" && parts[1] != "stop" && parts[1] != "restart") {
		http.Error(w, "invalid Python action", 422)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, parts[0], "site is not assigned to this account", 403); !ok {
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
		http.Error(w, "insufficient token scope for Python operations", http.StatusForbidden)
		return
	}
	operationCtx, releaseUnlock, lockErr := a.acquireRequestSiteLock(r.Context(), r, parts[0])
	if lockErr != nil {
		writeSiteLockError(w, lockErr, "Python operation is busy")
		return
	}
	defer releaseUnlock()
	if parts[1] != "stop" {
		if err := requireAppPortRouting(operationCtx, a.Config); err != nil {
			http.Error(w, "application port routing is unavailable; Python app operation refused", http.StatusServiceUnavailable)
			return
		}
	}
	var actionErr error
	if a.Config.Production {
		actionErr = runTypedAppOperation(operationCtx, a.Config, rootbroker.AppRequest{Action: "python-" + parts[1], Site: parts[0]})
	} else {
		actionErr = runHelperCommandWithTimeout(operationCtx, a.Config, helperServiceLifecycleTimeout, a.Config.AppCtl, "python-"+parts[1], parts[0])
	}
	if err := actionErr; err != nil {
		http.Error(w, "Python action failed", 502)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "Python action cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "python."+parts[1], parts[0], "systemd action")
	writeJSON(w, 202, map[string]string{"site": parts[0], "action": parts[1]})
}
