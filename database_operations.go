package stepanel

import (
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
	"strconv"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

type DatabaseResource struct {
	Name             string `json:"name"`
	Site             string `json:"site"`
	User             string `json:"user,omitempty"`
	Bytes            uint64 `json:"bytes"`
	Encoding         string `json:"encoding"`
	ConnectionEngine string `json:"connection_engine,omitempty"`
	ConnectionHost   string `json:"connection_host,omitempty"`
}

func databaseConnectionInfo(cfg Config) (engine, host string) {
	engine = strings.ToLower(strings.TrimSpace(cfg.DBEngine))
	if engine == "" {
		engine = "mysql"
	}
	host = strings.TrimSpace(cfg.DBHost)
	if host == "" {
		host = "localhost"
	}
	return engine, host
}

type databaseDeletionPreview struct {
	Database       DatabaseResource `json:"database"`
	Engine         string           `json:"engine"`
	DatabaseEffect string           `json:"database_effect"`
	BackupEffect   string           `json:"backup_effect"`
	ServiceEffect  string           `json:"service_effect"`
	PreviewToken   string           `json:"preview_token"`
}

func makeDatabaseDeletionPreview(item DatabaseResource, engine string) databaseDeletionPreview {
	if engine == "" {
		engine = "mysql"
	}
	// Bind what the deletion affects, not its live size: ordinary writes
	// change DATA_LENGTH between preview, safety backup, and DROP.
	identity := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s", engine, item.Name, item.Site, item.User, item.Encoding)
	token := sha256.Sum256([]byte(identity))
	databaseEffect := fmt.Sprintf("Drop database %s.", item.Name)
	if item.User != "" {
		databaseEffect = fmt.Sprintf("Drop database %s and its managed database user %s.", item.Name, item.User)
	}
	return databaseDeletionPreview{
		Database: item, Engine: engine,
		DatabaseEffect: databaseEffect,
		BackupEffect:   "Create and verify a safety backup before deletion; refuse deletion if backup creation or verification fails.",
		ServiceEffect:  "The database server and other databases remain running.",
		PreviewToken:   hex.EncodeToString(token[:]),
	}
}

type DatabaseDiagnostics struct {
	Available    bool              `json:"available"`
	Engine       string            `json:"engine"`
	Collected    time.Time         `json:"collected_at"`
	Values       map[string]uint64 `json:"values"`
	Warnings     []string          `json:"warnings"`
	FailureCode  string            `json:"failure_code,omitempty"`
	Detail       string            `json:"detail,omitempty"`
	Stale        bool              `json:"stale,omitempty"`
	RefreshError string            `json:"refresh_error,omitempty"`
}

type DatabaseSafetyBackup struct {
	Database string    `json:"database"`
	Created  time.Time `json:"created_at"`
	Path     string    `json:"path"`
	SHA256   string    `json:"sha256"`
}

type DatabaseSession struct {
	ID       uint64 `json:"id"`
	User     string `json:"user"`
	Database string `json:"database,omitempty"`
	State    string `json:"state"`
	Seconds  uint64 `json:"seconds"`
	Wait     string `json:"wait,omitempty"`
}

func runDatabaseHelper(cfg Config, timeout time.Duration, input string, args ...string) ([]byte, error) {
	return runDatabaseHelperContext(context.Background(), cfg, timeout, input, args...)
}

func runDatabaseHelperContext(parent context.Context, cfg Config, timeout time.Duration, input string, args ...string) ([]byte, error) {
	if cfg.DBCtl == "" {
		return nil, errors.New("local database lifecycle helper is unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if cfg.Production {
		// Route each supported production database action through the typed
		// broker contract. Any action not represented by DBRequest fails closed.
		if typedDatabaseAction(args) {
			return runTypedDatabaseMutation(ctx, cfg, input, args...)
		}
		return nil, errors.New("production database action has no typed root-broker operation")
	}
	cmd := helperCommandContext(ctx, cfg, cfg.DBCtl, args...)
	if input == "" {
		return runBoundedCommand(ctx, cmd)
	}
	return runBoundedCommandInput(ctx, cmd, strings.NewReader(input+"\n"))
}

func typedDatabaseAction(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "provision", "rotate", "drop", "drop-managed", "cleanup-wordpress", "inventory", "diagnostics", "sessions", "settings", "terminate", "reconcile", "suspend-logins", "resume-logins":
		return true
	default:
		return false
	}
}

func runTypedDatabaseMutation(ctx context.Context, cfg Config, input string, args ...string) ([]byte, error) {
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return nil, fmt.Errorf("create root broker client: %w", err)
	}
	if len(args) == 0 {
		return nil, errors.New("invalid typed database action")
	}
	req := &rootbroker.DBRequest{Action: args[0]}
	switch args[0] {
	case "reconcile", "inventory", "diagnostics", "sessions", "settings":
		if len(args) != 1 {
			return nil, errors.New("invalid database read arguments")
		}
	case "terminate":
		if len(args) != 2 {
			return nil, errors.New("invalid database session termination arguments")
		}
		req.SessionID = args[1]
	case "drop":
		if len(args) != 2 {
			return nil, errors.New("invalid database arguments")
		}
		req.Database = args[1]
	case "suspend-logins", "resume-logins":
		if len(args) != 3 {
			return nil, errors.New("invalid database login suspension arguments")
		}
		req.Database, req.Site = args[1], args[2]
	case "provision":
		if len(args) != 5 {
			return nil, errors.New("invalid database provision arguments")
		}
		req.Database = args[1]
		req.Username, req.Site, req.Encoding, req.Password = args[2], args[3], args[4], input
	case "rotate", "drop-managed", "cleanup-wordpress":
		if len(args) != 3 && !(args[0] == "drop-managed" && len(args) == 4) {
			return nil, errors.New("invalid managed database arguments")
		}
		req.Database = args[1]
		req.Username, req.Password = args[2], input
		if len(args) == 4 {
			req.Site = args[3]
		}
	}
	response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "db", DB: req})
	if err != nil {
		return nil, err
	}
	if !response.OK {
		return nil, errors.New(response.Error)
	}
	if len(response.Details) == 0 {
		return nil, nil
	}
	var details rootbroker.DBResponse
	if err := json.Unmarshal(response.Details, &details); err != nil {
		return nil, err
	}
	return []byte(details.Output), nil
}

// runDatabaseRestoreFromPath keeps large SQL streams inside the privileged
// broker boundary. Native production installs send only the validated staging
// path; the root broker opens it and streams it to the fixed database helper.
// Development/lab callers retain the same helper ABI without requiring the
// production socket.
func runDatabaseRestoreFromPath(ctx context.Context, cfg Config, action, site, database, username, password, dumpPath string, ledgers ...*capacityLedger) error {
	if cfg.DBCtl == "" {
		return errors.New("local database lifecycle helper is unavailable")
	}
	input, _, err := openRegularNoFollow(dumpPath, nil)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 {
		return errors.New("cannot determine regular database dump size")
	}
	dumpBytes := strconv.FormatInt(info.Size(), 10)
	var ledger *capacityLedger
	if len(ledgers) > 0 {
		ledger = ledgers[0]
	}
	var liveDatabaseBytes uint64
	if cfg.Production && action == "restore-dump" && databaseServerIsLocal(cfg) {
		inventory, inventoryErr := managedDatabaseInventory(cfg)
		if inventoryErr != nil {
			return fmt.Errorf("inspect live database size for restore admission: %w", inventoryErr)
		}
		found := false
		for _, item := range inventory {
			if item.Name == database {
				liveDatabaseBytes, found = item.Bytes, true
				break
			}
		}
		if !found {
			return errors.New("restore target is missing from managed database inventory")
		}
	}
	releaseCapacity, err := reserveDatabaseRestoreCapacity(cfg, uint64(info.Size()), liveDatabaseBytes, ledger)
	if err != nil {
		return fmt.Errorf("database restore capacity admission failed: %w", err)
	}
	defer releaseCapacity()
	if cfg.Production {
		client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
		if err != nil {
			return err
		}
		response, err := client.DBRestoreFromPath(ctx, action, site, database, username, password, dumpPath)
		if err != nil {
			return err
		}
		if !response.OK {
			return errors.New(response.Error)
		}
		return nil
	}
	var stream io.Reader = input
	args := []string{action, database}
	switch action {
	case "restore", "restore-dump":
		args = append(args, site, dumpBytes)
	case "restore-wordpress":
		args = append(args, username, site, dumpBytes)
		stream = io.MultiReader(strings.NewReader(password+"\n"), input)
	default:
		return errors.New("unsupported database restore action")
	}
	output, err := runBoundedCommandInput(ctx, helperCommandContext(ctx, cfg, cfg.DBCtl, args...), stream)
	if err != nil {
		return fmt.Errorf("database restore failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func labDirectRootBrokerEnabled() bool {
	if os.Getenv("STEPANEL_LAB_DIRECT_ROOT_BROKER") == "1" && os.Getenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE") == "1" {
		return true
	}
	// The termination recovery smoke injects this boundary into the worker
	// drop-in. It is the one lab marker proven to survive the worker restart;
	// pair it with the lab-only startup skip so production cannot select this
	// direct execution path accidentally.
	if os.Getenv("STEPANEL_KILL_AT") == "terminate:site-state" && os.Getenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE") == "1" {
		return true
	}
	info, err := os.Stat("/run/stepanel-lab-direct-root-broker")
	if err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
		return true
	}
	info, err = os.Stat("/etc/stepanel-lab-direct-root-broker")
	if err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
		return true
	}
	return false
}

func managedDatabaseInventory(cfg Config) ([]DatabaseResource, error) {
	return managedDatabaseInventoryContext(context.Background(), cfg)
}

func managedDatabaseInventoryContext(parent context.Context, cfg Config) ([]DatabaseResource, error) {
	output, err := runDatabaseHelperContext(parent, cfg, 15*time.Second, "", "inventory")
	if err != nil {
		return nil, err
	}
	connectionEngine, connectionHost := databaseConnectionInfo(cfg)
	items := []DatabaseResource{}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 5 || !validManagedDatabaseIdentifier(fields[0], databaseNameLimit(cfg)) || safeUser(fields[1]) == "" || fields[2] != "" && !validManagedDatabaseIdentifier(fields[2], 32) {
			return nil, errors.New("database helper returned invalid inventory")
		}
		bytes, err := strconv.ParseUint(fields[3], 10, 64)
		if err != nil {
			return nil, errors.New("database helper returned invalid database size")
		}
		items = append(items, DatabaseResource{
			Name: fields[0], Site: fields[1], User: fields[2], Bytes: bytes, Encoding: fields[4],
			ConnectionEngine: connectionEngine, ConnectionHost: connectionHost,
		})
	}
	return items, nil
}

func databaseNameLimit(cfg Config) int {
	if cfg.DBEngine == "postgresql" {
		return 63
	}
	return 64
}

func collectDatabaseDiagnosticsContext(ctx context.Context, cfg Config) (DatabaseDiagnostics, error) {
	engine := cfg.DBEngine
	if engine == "" {
		engine = "mysql"
	}
	d := DatabaseDiagnostics{Engine: engine, Collected: time.Now().UTC(), Values: map[string]uint64{}, Warnings: []string{}}
	output, err := runDatabaseHelperContext(ctx, cfg, 10*time.Second, "", "diagnostics")
	if err != nil {
		d.FailureCode, d.Detail = classifyDatabaseDiagnosticsFailure(err)
		if ctx.Err() != nil {
			return DatabaseDiagnostics{}, ctx.Err()
		}
		return d, nil
	}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 2 {
			continue
		}
		value, parseErr := strconv.ParseUint(strings.TrimSpace(fields[1]), 10, 64)
		if parseErr == nil {
			d.Values[fields[0]] = value
		}
	}
	d.Available = len(d.Values) > 0
	if d.Values["blocked_sessions"] > 0 {
		d.Warnings = append(d.Warnings, "blocked database sessions require investigation")
	}
	if d.Values["long_transactions"] > 0 {
		d.Warnings = append(d.Warnings, "transactions older than five minutes were detected")
	}
	return d, nil
}

// classifyDatabaseDiagnosticsFailure turns helper errors into bounded,
// non-secret operator evidence. Raw command output can contain host details or
// credentials, so it must never be copied into diagnostics responses.
func classifyDatabaseDiagnosticsFailure(err error) (code, detail string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", "The restricted database health query exceeded its 10-second deadline. Check database load, service responsiveness, and the helper timeout logs."
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled", "The restricted database health query was cancelled before it completed. Retry the diagnostic when the request context is stable."
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "connection refused"):
		return "connection_refused", "The database helper reported that the local database connection was refused. Check that the configured database service is running and that its socket or listener matches the helper configuration."
	case strings.Contains(message, "access denied"), strings.Contains(message, "authentication failed"), strings.Contains(message, "password authentication failed"):
		return "authentication", "The database health query was rejected during authentication. Verify the restricted helper's managed credentials and database grants; secret values are withheld."
	case strings.Contains(message, "no such file"), strings.Contains(message, "socket"):
		return "socket_unavailable", "The configured local database socket or helper path could not be opened. Verify the database socket location and service configuration."
	case strings.Contains(message, "not found"), strings.Contains(message, "executable"):
		return "helper_unavailable", "The configured database diagnostic helper or client executable is unavailable. Verify the installed helper and database client package."
	default:
		return "probe_failed", "The restricted database health query failed before returning measurements. Check the database service and its restricted helper logs for the underlying error."
	}
}

func (a *App) cachedDatabaseDiagnostics(maxAge time.Duration) DatabaseDiagnostics {
	diagnostics, err := a.cachedDatabaseDiagnosticsContext(context.Background(), maxAge)
	if err != nil {
		return DatabaseDiagnostics{Engine: a.Config.DBEngine, FailureCode: "cancelled", Detail: "The database health query was cancelled."}
	}
	return diagnostics
}

type databaseDiagnosticsFlight struct{ done chan struct{} }

func (a *App) cachedDatabaseDiagnosticsContext(ctx context.Context, maxAge time.Duration) (DatabaseDiagnostics, error) {
	for {
		a.databaseDiagnosticsMu.Lock()
		now := time.Now()
		if !a.databaseDiagnosticsCache.Collected.IsZero() {
			if now.Sub(a.databaseDiagnosticsCache.Collected) < maxAge {
				diagnostics := a.databaseDiagnosticsCache
				a.databaseDiagnosticsMu.Unlock()
				return diagnostics, nil
			}
		}
		if flight := a.databaseDiagnosticsFlight; flight != nil {
			a.databaseDiagnosticsMu.Unlock()
			select {
			case <-ctx.Done():
				return DatabaseDiagnostics{}, ctx.Err()
			case <-flight.done:
				continue
			}
		}
		if !a.databaseDiagnosticsCache.Collected.IsZero() && !a.databaseDiagnosticsAttemptAt.IsZero() && now.Sub(a.databaseDiagnosticsAttemptAt) < maxAge {
			diagnostics := a.databaseDiagnosticsCache
			diagnostics.Stale = true
			if diagnostics.RefreshError == "" {
				diagnostics.RefreshError = "The latest database diagnostics refresh failed; showing the last successful snapshot."
			}
			a.databaseDiagnosticsMu.Unlock()
			return diagnostics, nil
		}
		flight := &databaseDiagnosticsFlight{done: make(chan struct{})}
		a.databaseDiagnosticsFlight = flight
		hasPrevious := !a.databaseDiagnosticsCache.Collected.IsZero()
		previous := a.databaseDiagnosticsCache
		a.databaseDiagnosticsAttemptAt = now
		a.databaseDiagnosticsMu.Unlock()

		current, err := collectDatabaseDiagnosticsContext(ctx, a.Config)

		a.databaseDiagnosticsMu.Lock()
		if err == nil {
			if !current.Available && previous.Available {
				previous.Stale = true
				previous.RefreshError = current.Detail
				a.databaseDiagnosticsCache = previous
			} else {
				a.databaseDiagnosticsCache = current
			}
		} else {
			a.databaseDiagnosticsAttemptAt = time.Time{}
		}
		if a.databaseDiagnosticsFlight == flight {
			a.databaseDiagnosticsFlight = nil
		}
		close(flight.done)
		a.databaseDiagnosticsMu.Unlock()
		if err != nil {
			return DatabaseDiagnostics{}, err
		}
		if !current.Available && hasPrevious && previous.Available {
			return previous, nil
		}
		return current, nil
	}
}

// overviewInventoryMaxAge bounds how stale the database counts on the site
// overview pages may be. Database mutations through the API invalidate the
// cache immediately; other paths (restores, terminations) show up within it.
const overviewInventoryMaxAge = 5 * time.Second

type databaseInventoryFlight struct {
	done  chan struct{}
	epoch uint64
}

type databaseInventorySnapshot struct {
	Items      []DatabaseResource
	Stale      bool
	Collected  time.Time
	RefreshErr string
}

// cachedManagedDatabaseInventorySnapshotContext serves read-only site
// overviews and diagnostics. Every uncached inventory is a helper call (a
// root broker round trip in production). Concurrent callers share one
// cancellable refresh; read-only callers get a marked last-known snapshot if a
// refresh fails. Callers get their own copy and may filter it in place.
func (a *App) cachedManagedDatabaseInventorySnapshotContext(ctx context.Context) (databaseInventorySnapshot, error) {
	if err := ctx.Err(); err != nil {
		return databaseInventorySnapshot{}, err
	}
	for {
		a.databaseInventoryMu.Lock()
		if flight := a.databaseInventoryFlight; flight != nil {
			a.databaseInventoryMu.Unlock()
			select {
			case <-ctx.Done():
				return databaseInventorySnapshot{}, ctx.Err()
			case <-flight.done:
				continue
			}
		}
		if !a.databaseInventoryAt.IsZero() && time.Since(a.databaseInventoryAt) < overviewInventoryMaxAge {
			snapshot := databaseInventorySnapshot{Items: append([]DatabaseResource{}, a.databaseInventoryCache...), Collected: a.databaseInventoryAt}
			a.databaseInventoryMu.Unlock()
			return snapshot, nil
		}
		if !a.databaseInventoryAttemptAt.IsZero() && time.Since(a.databaseInventoryAttemptAt) < overviewInventoryMaxAge {
			previous := append([]DatabaseResource(nil), a.databaseInventoryCache...)
			previousAt := a.databaseInventoryAt
			refreshErr := a.databaseInventoryRefreshErr
			a.databaseInventoryMu.Unlock()
			if !previousAt.IsZero() {
				return databaseInventorySnapshot{Items: previous, Stale: true, Collected: previousAt, RefreshErr: refreshErr}, nil
			}
			return databaseInventorySnapshot{}, errors.New("database inventory refresh is temporarily unavailable")
		}
		flight := &databaseInventoryFlight{done: make(chan struct{}), epoch: a.databaseInventoryEpoch}
		a.databaseInventoryFlight = flight
		a.databaseInventoryAttemptAt = time.Now()
		previous := append([]DatabaseResource(nil), a.databaseInventoryCache...)
		previousAt := a.databaseInventoryAt
		a.databaseInventoryMu.Unlock()

		items, err := managedDatabaseInventoryContext(ctx, a.Config)

		a.databaseInventoryMu.Lock()
		invalidated := flight.epoch != a.databaseInventoryEpoch
		if err == nil && !invalidated {
			a.databaseInventoryCache = append([]DatabaseResource{}, items...)
			a.databaseInventoryAt = time.Now()
			a.databaseInventoryAttemptAt = time.Time{}
			a.databaseInventoryRefreshErr = ""
		} else if err != nil && !invalidated {
			if ctx.Err() != nil {
				a.databaseInventoryAttemptAt = time.Time{}
			} else {
				a.databaseInventoryRefreshErr = "database inventory refresh failed; showing the last successful snapshot"
			}
		}
		if a.databaseInventoryFlight == flight {
			a.databaseInventoryFlight = nil
		}
		close(flight.done)
		if invalidated {
			a.databaseInventoryAttemptAt = time.Time{}
			a.databaseInventoryMu.Unlock()
			if err != nil && ctx.Err() != nil {
				return databaseInventorySnapshot{}, ctx.Err()
			}
			continue
		}
		a.databaseInventoryMu.Unlock()
		if err != nil {
			if ctx.Err() != nil {
				return databaseInventorySnapshot{}, ctx.Err()
			}
			if !previousAt.IsZero() {
				return databaseInventorySnapshot{Items: previous, Stale: true, Collected: previousAt, RefreshErr: "database inventory refresh failed; showing the last successful snapshot"}, nil
			}
			return databaseInventorySnapshot{}, err
		}
		return databaseInventorySnapshot{Items: append([]DatabaseResource{}, items...), Collected: time.Now()}, nil
	}
}

func (a *App) invalidateDatabaseInventory() {
	a.databaseInventoryMu.Lock()
	a.databaseInventoryEpoch++
	a.databaseInventoryCache = nil
	a.databaseInventoryAt = time.Time{}
	a.databaseInventoryAttemptAt = time.Time{}
	a.databaseInventoryRefreshErr = ""
	a.databaseInventoryMu.Unlock()
	// A database changed: application probes cached before it no longer
	// describe it.
	a.invalidateAllWordPressDBProbes()
	if a.MetadataCache != nil {
		a.MetadataCache.invalidateSiteOverviews()
	}
}

func (a *App) databaseCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		defer a.invalidateDatabaseInventory()
	}
	switch r.Method {
	case http.MethodGet:
		if !a.requireCustomerScope(w, r, "database:read") {
			return
		}
		items, err := managedDatabaseInventory(a.Config)
		if err != nil {
			http.Error(w, "managed database inventory is unavailable", http.StatusServiceUnavailable)
			return
		}
		if a.Accounts != nil && !a.Auth.IsAdministrator(r) {
			allowed, err := a.siteAccessFilter(r)
			if err != nil {
				http.Error(w, "site assignments are unavailable", http.StatusServiceUnavailable)
				return
			}
			filtered := items[:0]
			for _, item := range items {
				if allowed(item.Site) {
					filtered = append(filtered, item)
				}
			}
			items = filtered
		}
		writeJSON(w, http.StatusOK, map[string]any{"databases": items, "engine": a.Config.DBEngine})
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		var in struct {
			Name, User, Site, Password, Encoding string
		}
		if err := decodeJSON(w, r, 4096, &in); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		in.Name, in.User, in.Site = strings.ToLower(strings.TrimSpace(in.Name)), strings.ToLower(strings.TrimSpace(in.User)), strings.ToLower(strings.TrimSpace(in.Site))
		if !validManagedDatabaseIdentifier(in.Name, databaseNameLimit(a.Config)) || !validManagedDatabaseIdentifier(in.User, 32) || in.User[0] < 'a' || in.User[0] > 'z' || safeUser(in.Site) == "" || !validDatabasePassword(in.Password) {
			http.Error(w, "invalid database, user, site, or password; passwords must be 20-128 supported characters", http.StatusUnprocessableEntity)
			return
		}
		if _, err := existingManagedDocRoot(a.Config, in.Site); err != nil {
			http.Error(w, "owning site document root does not exist", http.StatusUnprocessableEntity)
			return
		}
		lockKeys := []string{in.Site, databaseLockKey(in.Name)}
		if !a.Auth.IsAdministrator(r) {
			lockKeys = append(lockKeys, a.customerTenantLockKey(r))
		}
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLocksContext(r.Context(), lockKeys...)
		if lockErr != nil {
			http.Error(w, "database mutation is busy", http.StatusConflict)
			return
		}
		defer releaseUnlock()
		if a.Accounts != nil && !a.Auth.IsAdministrator(r) {
			if _, ok := a.requireSiteAccess(w, r, in.Site, "site is not assigned to this account", http.StatusForbidden); !ok {
				return
			}
			if !a.Auth.HasRequiredCustomerScope(r, "database:write") {
				http.Error(w, "API token lacks the database:write scope", http.StatusForbidden)
				return
			}
			account, ok := a.Accounts.Get(a.Auth.UsernameForRequest(r))
			plan := hostingPlans[account.Plan]
			if !ok || plan.DatabaseLimit < 1 {
				http.Error(w, "database entitlement is unavailable", http.StatusForbidden)
				return
			}
			current, inventoryErr := managedDatabaseInventory(a.Config)
			if inventoryErr != nil {
				http.Error(w, "managed database inventory is unavailable", http.StatusServiceUnavailable)
				return
			}
			count := 0
			for _, item := range current {
				if a.canAccessSite(r, item.Site) {
					count++
				}
			}
			if count >= plan.DatabaseLimit {
				http.Error(w, "database plan limit reached", http.StatusConflict)
				return
			}
		}
		if in.Encoding == "" {
			if a.Config.DBEngine == "postgresql" {
				in.Encoding = "UTF8"
			} else {
				in.Encoding = "utf8mb4"
			}
		}
		if a.Config.DBEngine == "postgresql" && in.Encoding != "UTF8" || a.Config.DBEngine != "postgresql" && in.Encoding != "utf8mb4" {
			http.Error(w, "encoding must be UTF8 for PostgreSQL or utf8mb4 for MySQL/MariaDB", http.StatusUnprocessableEntity)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "database mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		provision := fmt.Sprintf("site=%s user=%s encoding=%s", in.Site, in.User, in.Encoding)
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "database.provisioned", in.Name, provision)
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		if _, err := runDatabaseHelperContext(operationCtx, a.Config, time.Minute, in.Password, "provision", in.Name, in.User, in.Site, in.Encoding); err != nil {
			intent.Failed(err.Error())
			log.Printf("database provision rejected for %s: %v", in.Name, err)
			http.Error(w, "database or user already exists, or provisioning failed", http.StatusConflict)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "database provisioning cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent.Completed(provision)
		connectionEngine, connectionHost := databaseConnectionInfo(a.Config)
		writeJSON(w, http.StatusCreated, DatabaseResource{
			Name: in.Name, Site: in.Site, User: in.User, Encoding: in.Encoding,
			ConnectionEngine: connectionEngine, ConnectionHost: connectionHost,
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func validDatabasePassword(password string) bool {
	if len(password) < 20 || len(password) > 128 {
		return false
	}
	for _, char := range password {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#%^*_=+.,:-", char) {
			return false
		}
	}
	return true
}

func (a *App) databaseResource(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		defer a.invalidateDatabaseInventory()
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/databases/")
	credentialRotation := strings.HasSuffix(path, "/credentials")
	deletionPreview := strings.HasSuffix(path, "/deletion-preview")
	name := strings.TrimSuffix(strings.TrimSuffix(path, "/credentials"), "/deletion-preview")
	if !validManagedDatabaseIdentifier(name, databaseNameLimit(a.Config)) || strings.Contains(name, "/") {
		http.Error(w, "invalid database", http.StatusUnprocessableEntity)
		return
	}
	items, inventoryErr := managedDatabaseInventory(a.Config)
	customerRequest := a.Accounts != nil && !a.Auth.IsAdministrator(r)
	if inventoryErr != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead || customerRequest || a.Accounts != nil) {
		http.Error(w, "managed database inventory is unavailable", http.StatusServiceUnavailable)
		return
	}
	var owned DatabaseResource
	found := false
	for _, item := range items {
		if item.Name == name {
			owned, found = item, true
			break
		}
	}
	if !found && inventoryErr == nil {
		http.NotFound(w, r)
		return
	}
	if customerRequest {
		if _, ok := a.requireSiteAccess(w, r, owned.Site, "database is not assigned to this account", http.StatusForbidden); !ok {
			return
		}
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !credentialRotation {
		scope := "database:read"
		if deletionPreview {
			scope = "database:write"
		}
		if !a.requireCustomerScope(w, r, scope) {
			return
		}
		for _, item := range items {
			if item.Name == name {
				if deletionPreview {
					writeJSON(w, http.StatusOK, makeDatabaseDeletionPreview(item, a.Config.DBEngine))
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"database": item, "engine": a.Config.DBEngine})
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "database:write") {
		http.Error(w, "API token lacks the database:write scope", http.StatusForbidden)
		return
	}
	var in struct {
		User         string `json:"user"`
		Password     string `json:"password"`
		Confirm      string `json:"confirm"`
		PreviewToken string `json:"preview_token"`
	}
	if err := decodeJSON(w, r, 4096, &in); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	in.User = strings.ToLower(strings.TrimSpace(in.User))
	if !validManagedDatabaseIdentifier(in.User, 32) || in.User[0] < 'a' || in.User[0] > 'z' {
		http.Error(w, "invalid database user", http.StatusUnprocessableEntity)
		return
	}
	switch {
	case r.Method == http.MethodPatch && credentialRotation:
		if !validDatabasePassword(in.Password) {
			http.Error(w, "password must contain 20-128 supported characters", http.StatusUnprocessableEntity)
			return
		}
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), databaseLockKey(name))
		if lockErr != nil {
			http.Error(w, "database mutation is busy", http.StatusConflict)
			return
		}
		defer releaseUnlock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "database credential rotation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "database.credentials_rotated", name, "user="+in.User)
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		if _, err := runDatabaseHelperContext(operationCtx, a.Config, 30*time.Second, in.Password, "rotate", name, in.User); err != nil {
			intent.Failed(err.Error())
			http.Error(w, "credential rotation failed", http.StatusConflict)
			return
		}
		intent.Completed("user=" + in.User)
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "database credential rotation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete && !credentialRotation:
		if in.Confirm != "DROP "+name {
			http.Error(w, "confirmation must exactly match DROP "+name, http.StatusUnprocessableEntity)
			return
		}
		// drop-managed treats a database without a registry record as already
		// gone, which keeps lifecycle cleanup idempotent. A deletion request
		// must therefore name a database the inventory currently reports, with
		// its registered user, or it would be recorded as deleted when nothing
		// was dropped.
		if !found {
			http.Error(w, "database inventory is unavailable; deletion refused", http.StatusServiceUnavailable)
			return
		}
		if owned.User != "" && owned.User != in.User {
			http.Error(w, "database user does not match the registered owner", http.StatusUnprocessableEntity)
			return
		}
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), databaseLockKey(name))
		if lockErr != nil {
			http.Error(w, "database mutation is busy", http.StatusConflict)
			return
		}
		defer releaseUnlock()
		if in.PreviewToken == "" {
			http.Error(w, "database deletion requires a current deletion preview", http.StatusConflict)
			return
		}
		currentItems, inventoryErr := managedDatabaseInventory(a.Config)
		if inventoryErr != nil {
			http.Error(w, "database inventory is unavailable; deletion refused", http.StatusServiceUnavailable)
			return
		}
		var current DatabaseResource
		currentFound := false
		for _, item := range currentItems {
			if item.Name == name {
				current, currentFound = item, true
				break
			}
		}
		if !currentFound || current.User != "" && current.User != in.User || !hmac.Equal([]byte(in.PreviewToken), []byte(makeDatabaseDeletionPreview(current, a.Config.DBEngine).PreviewToken)) {
			http.Error(w, "database inventory changed after preview; refresh and confirm the updated deletion plan", http.StatusConflict)
			return
		}
		safetyBackup, err := createDatabaseSafetyBackupContext(operationCtx, a.Config, name, a.capacityLedger())
		if err != nil {
			log.Printf("database safety backup failed for %s: %v", name, err)
			http.Error(w, "database deletion refused because its safety backup failed", http.StatusServiceUnavailable)
			return
		}
		// The live database may have changed while its safety dump was being
		// created. Recheck the preview-bound inventory before issuing DROP.
		latestItems, inventoryErr := managedDatabaseInventory(a.Config)
		if inventoryErr != nil {
			http.Error(w, "database inventory became unavailable after the safety backup; deletion refused", http.StatusServiceUnavailable)
			return
		}
		var latest DatabaseResource
		latestFound := false
		for _, item := range latestItems {
			if item.Name == name {
				latest, latestFound = item, true
				break
			}
		}
		if !latestFound || latest.User != "" && latest.User != in.User || !hmac.Equal([]byte(in.PreviewToken), []byte(makeDatabaseDeletionPreview(latest, a.Config.DBEngine).PreviewToken)) {
			http.Error(w, "database changed during its safety backup; the verified backup was retained and deletion was refused", http.StatusConflict)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "database deletion cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		deletion := "user=" + in.User + " safety_backup=" + safetyBackup.Path + " sha256=" + safetyBackup.SHA256
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "database.deleted", name, deletion)
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		if _, err := runDatabaseHelperContext(operationCtx, a.Config, time.Minute, "", "drop-managed", name, in.User); err != nil {
			intent.Failed(err.Error())
			http.Error(w, "database deletion failed", http.StatusConflict)
			return
		}
		intent.Completed(deletion)
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "database deletion cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": name, "safety_backup": safetyBackup})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *App) databaseDiagnostics(w http.ResponseWriter, r *http.Request) {
	diagnostics, err := a.cachedDatabaseDiagnosticsContext(r.Context(), 5*time.Second)
	if err != nil {
		http.Error(w, "database diagnostics request was cancelled", http.StatusServiceUnavailable)
		return
	}
	status := http.StatusOK
	if !diagnostics.Available {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, diagnostics)
}

func (a *App) databaseSessions(w http.ResponseWriter, _ *http.Request) {
	output, err := runDatabaseHelper(a.Config, 10*time.Second, "", "sessions")
	if err != nil {
		http.Error(w, "database sessions are unavailable", http.StatusServiceUnavailable)
		return
	}
	sessions := []DatabaseSession{}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 6 {
			continue
		}
		id, idErr := strconv.ParseUint(fields[0], 10, 64)
		seconds, secondsErr := strconv.ParseUint(fields[4], 10, 64)
		if idErr == nil && secondsErr == nil {
			sessions = append(sessions, DatabaseSession{ID: id, User: fields[1], Database: fields[2], State: fields[3], Seconds: seconds, Wait: fields[5]})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions, "query_text_included": false})
}

func (a *App) databaseSettings(w http.ResponseWriter, _ *http.Request) {
	output, err := runDatabaseHelper(a.Config, 10*time.Second, "", "settings")
	if err != nil {
		http.Error(w, "database settings are unavailable", http.StatusServiceUnavailable)
		return
	}
	settings := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		fields := strings.SplitN(line, "\t", 2)
		if len(fields) == 2 {
			settings[fields[0]] = fields[1]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": settings, "read_only": true, "detail": "Effective values are shown for review; StePanel does not auto-tune production databases."})
}

func (a *App) databaseSessionTerminate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/database/sessions/")
	if r.Method != http.MethodDelete || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	if _, err := strconv.ParseUint(id, 10, 64); err != nil || id == "0" {
		http.Error(w, "invalid session ID", http.StatusUnprocessableEntity)
		return
	}
	var in struct{ Confirm string }
	if err := decodeJSON(w, r, 1024, &in); err != nil || in.Confirm != "TERMINATE "+id {
		http.Error(w, "confirmation must exactly match TERMINATE "+id, http.StatusUnprocessableEntity)
		return
	}
	// Terminating a session mutates through the root broker, which requires
	// a lease's fencing token.
	operationCtx, release, lockErr := a.acquireSiteMutationLockContext(r.Context(), "database:session:"+id)
	if lockErr != nil {
		http.Error(w, "session termination is busy", http.StatusConflict)
		return
	}
	defer release()
	if _, err := runDatabaseHelperContext(operationCtx, a.Config, 15*time.Second, "", "terminate", id); err != nil {
		http.Error(w, "session termination failed", http.StatusConflict)
		return
	}
	RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "database.session_terminated", id, "explicit operator confirmation")
	w.WriteHeader(http.StatusNoContent)
}
