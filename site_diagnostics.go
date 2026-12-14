package stepanel

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/cyberducttape/StePanel/internal/diagnostics"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
	"github.com/cyberducttape/StePanel/internal/state"
)

type siteTLSDiagnostic struct {
	Domain          string    `json:"domain"`
	RouteState      string    `json:"route_state"`
	Status          string    `json:"status"`
	Renewal         string    `json:"renewal,omitempty"`
	RenewalJobID    string    `json:"renewal_job_id,omitempty"`
	RenewalAt       time.Time `json:"renewal_at,omitempty"`
	RenewalEvidence string    `json:"renewal_evidence,omitempty"`
	NotAfter        time.Time `json:"not_after,omitempty"`
	DaysLeft        int       `json:"days_left,omitempty"`
	Detail          string    `json:"detail,omitempty"`
	// Fingerprint is the leaf certificate's SHA-256 when it was inspected.
	// Domain-connection evidence uses it; the diagnostics API does not.
	Fingerprint string `json:"-"`
}

type siteWordPressDBProbe struct {
	Status      string    `json:"status"`
	CollectedAt time.Time `json:"collected_at"`
	Detail      string    `json:"detail"`
	expiresAt   time.Time
	generation  wordpressDBProbeGeneration
	// configStamp is the wp-config.php the probe ran against.
	configStamp string
	// uncacheable marks a result that says nothing about the site (no
	// probe slot was free, the probe timed out or the broker failed).
	uncacheable bool
}

// wordpressDBProbeTimeout bounds one WP-CLI run; waiting for a probe slot
// has its own bound, wordpressDBProbeSlotWait, so a probe that waited is
// not left with too little time to finish.
var wordpressDBProbeTimeout = 10 * time.Second
var wordpressDBProbeSlotWait = 10 * time.Second

const wordpressDBProbeCacheTTL = 20 * time.Second

// siteDiagnostics correlates host facts scoped to one authorized site. It is
// read-only and deliberately reports unknown where the host cannot establish
// an application's effective permissions or a live TLS handshake.
func (a *App) siteDiagnostics(w http.ResponseWriter, r *http.Request) {
	site := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/sites/diagnostics/"), "/")
	if safeUser(site) == "" || strings.Contains(site, "/") {
		http.Error(w, "invalid or inaccessible site", http.StatusForbidden)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, site, "invalid or inaccessible site", http.StatusForbidden); !ok {
		return
	}
	if !a.requireCustomerScope(w, r, "site:read") {
		return
	}

	result := map[string]any{"site": site, "collected_at": time.Now().UTC()}
	if location, err := siteLocationFor(a.Config, site); err == nil {
		storage := []map[string]any{inspectFilesystemCapacity("site files", location.Home)}
		if a.Config.BackupRoot != "" {
			storage = append(storage, inspectFilesystemCapacity("backup storage", a.Config.BackupRoot))
		}
		if a.Config.DBDataDir != "" {
			storage = append(storage, inspectFilesystemCapacity("database storage", a.Config.DBDataDir))
		}
		result["host_storage"] = storage
	} else {
		result["host_storage"] = []map[string]any{{"label": "site files", "status": "unknown", "detail": "The managed site filesystem could not be resolved safely."}}
	}
	location, err := siteLocationFor(a.Config, site)
	if err != nil {
		result["filesystem"] = map[string]any{"status": "unknown", "detail": "Managed site path could not be resolved safely."}
	} else if info, statErr := os.Lstat(location.DocRoot); statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		result["filesystem"] = map[string]any{"status": "failed", "detail": "The configured document root is missing or is not a real directory."}
	} else {
		filesystem := map[string]any{"status": "observed", "mode": fmt.Sprintf("%04o", info.Mode().Perm()), "detail": "Path mode and ownership are shown as evidence; this does not emulate the web-server service account's effective access."}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			filesystem["owner_uid"] = stat.Uid
			filesystem["owner_gid"] = stat.Gid
		}
		result["filesystem"] = filesystem
	}

	diagnostics := map[string]any{"available": false, "engine": a.Config.DBEngine, "databases": []string{}}
	if a.Config.DBEngine == "" {
		diagnostics["engine"] = "mysql"
	}
	if !a.Auth.HasRequiredCustomerScope(r, "database:read") {
		diagnostics["detail"] = "This identity does not have permission to inspect assigned database names."
	} else if snapshot, inventoryErr := a.cachedManagedDatabaseInventorySnapshotContext(r.Context()); inventoryErr == nil {
		names := make([]string, 0, len(snapshot.Items))
		for _, item := range snapshot.Items {
			if item.Site == site {
				names = append(names, item.Name)
			}
		}
		diagnostics["available"] = true
		diagnostics["databases"] = names
		diagnostics["inventory_stale"] = snapshot.Stale
		diagnostics["collected_at"] = snapshot.Collected
		if snapshot.Stale {
			diagnostics["detail"] = "The inventory refresh failed; these database names are from the last successful snapshot and may be stale."
		} else {
			diagnostics["detail"] = "The database helper completed an inventory query; this confirms engine and metadata access, not an application login using the site's credentials."
		}
	} else {
		diagnostics["detail"] = "The managed database inventory helper could not reach or inspect the configured database engine."
	}
	result["database"] = diagnostics
	engineProbe, _ := a.cachedDatabaseDiagnosticsContext(r.Context(), 15*time.Second)
	connection := map[string]any{"status": "unavailable", "engine": diagnostics["engine"], "failure_code": engineProbe.FailureCode, "collected_at": engineProbe.Collected, "detail": engineProbe.Detail}
	if engineProbe.Available {
		if engineProbe.Stale {
			connection["status"] = "stale"
			connection["detail"] = "Showing the last successful database connectivity snapshot; the latest refresh failed. " + engineProbe.RefreshError
		} else {
			connection["status"] = "connected"
			connection["detail"] = "The restricted host diagnostic query completed successfully. This verifies host-to-engine connectivity, not the site's application credentials or query behavior."
		}
	}
	result["database_connectivity"] = connection
	result["application_database_connectivity"] = a.siteWordPressDatabaseCheck(r.Context(), site, r.URL.Query().Get("refresh") == "database")

	if a.Schedules != nil {
		a.Schedules.mu.Lock()
		schedule, ok := a.Schedules.items[site]
		a.Schedules.mu.Unlock()
		if ok && schedule.Enabled {
			result["backup_schedule"] = map[string]any{"enabled": true, "interval_minutes": schedule.IntervalMinutes, "next_run": schedule.NextRun, "last_run": schedule.LastRun, "last_success": schedule.LastSuccess, "has_error_detail": schedule.LastError != "", "consecutive_failures": schedule.ConsecutiveFails}
		} else {
			result["backup_schedule"] = map[string]any{"enabled": false}
		}
	}

	tlsChecks := make([]siteTLSDiagnostic, 0)
	if a.Routes != nil {
		domains := []string{}
		for _, route := range a.Routes.list() {
			if route.Site != site {
				continue
			}
			domains = append(domains, route.Domain)
			check := siteTLSDiagnostic{Domain: route.Domain, RouteState: route.State, Status: "unknown"}
			if a.Config.WebServer != "apache" {
				check.Detail = "Caddy manages certificates automatically; this snapshot does not perform a live TLS handshake."
			} else {
				check = a.inspectSiteCertificate(r.Context(), site, route.Domain, route.State)
			}
			tlsChecks = append(tlsChecks, check)
		}
		if len(domains) > 0 {
			if a.Jobs == nil {
				for i := range tlsChecks {
					tlsChecks[i].Renewal = "unknown"
					tlsChecks[i].RenewalEvidence = "Certificate issuance history is unavailable because the durable job store is not configured."
				}
			} else if jobs, err := a.Jobs.LatestForOwnersSummaries("certificate.issue", domains); err == nil {
				latest := make(map[string]Job, len(domains))
				for _, job := range jobs {
					latest[job.User] = job
				}
				for i := range tlsChecks {
					job, ok := latest[tlsChecks[i].Domain]
					if ok {
						tlsChecks[i].Renewal, tlsChecks[i].RenewalAt, tlsChecks[i].RenewalJobID = job.State, job.StartedAt, job.ID
						if job.State == "failed" || job.State == "dead-letter" {
							tlsChecks[i].RenewalEvidence = fmt.Sprintf("Latest certificate issuance job %s for this domain is in %s state; it was created at %s. Its failure output is available in authorized job history.", job.ID, job.State, job.StartedAt.UTC().Format(time.RFC3339))
						}
					}
				}
			} else {
				for i := range tlsChecks {
					tlsChecks[i].Renewal = "unknown"
					tlsChecks[i].RenewalEvidence = "Certificate issuance history could not be read from the durable job store."
				}
			}
		}
	}
	result["tls"] = tlsChecks
	writeJSON(w, http.StatusOK, result)
}

// siteWordPressDatabaseCheck verifies the configured application's database
// connection with the existing restricted WP-CLI action. It runs as the site
// identity through the root broker and is cached briefly to keep dashboard
// refreshes from repeatedly bootstrapping WordPress.
//
// Probes are coalesced per site: one runs at a time, and concurrent
// requests share it. An explicit refresh (?refresh=database, the "Retry the
// check" action after a repair) always gets an observation that started
// after it was asked for: it never reuses the cache or joins a probe that
// was already running. A cached result is also dropped when wp-config.php
// changes, and when this process releases a mutation lock on the site or
// changes a database. Such an invalidation also covers a probe that is
// running: every probe records the database generations (global and the
// site's) when it starts, and its result is neither cached nor shared with
// a request that arrives after a generation moved.
// At most wordpressDBProbeSlots probes run at once across all sites.
func (a *App) siteWordPressDatabaseCheck(parent context.Context, site string, refresh bool) siteWordPressDBProbe {
	requested := time.Now().UTC()
	for {
		config := a.wordpressConfigStamp(site)
		a.wordpressDBProbeMu.Lock()
		generation := a.wordpressDBProbeGenerationLocked(site)
		if !generation.valid {
			a.wordpressDBProbeMu.Unlock()
			return siteWordPressDBProbe{Status: "unknown", CollectedAt: requested, Detail: "Shared database observation state is unavailable; retry after control-plane storage recovers."}
		}
		if !refresh {
			if cached, ok := a.wordpressDBProbeCache[site]; ok && requested.Before(cached.expiresAt) && cached.configStamp == config && cached.generation == generation {
				a.wordpressDBProbeMu.Unlock()
				return cached
			}
		}
		flight := a.wordpressDBProbeFlights[site]
		if flight != nil && flight.generation != generation {
			// Started before an invalidation: it may describe the database
			// as it was. It finishes for the requests already waiting on it.
			flight = nil
		}
		if flight == nil {
			select {
			case wordpressDBProbeAdmission <- struct{}{}:
			default:
				a.wordpressDBProbeMu.Unlock()
				return siteWordPressDBProbe{Status: "unknown", CollectedAt: requested, Detail: "Application database checks are busy. Retry shortly."}
			}
			flight = &wordpressDBProbeFlight{done: make(chan struct{}), started: time.Now().UTC(), generation: generation}
			if a.wordpressDBProbeFlights == nil {
				a.wordpressDBProbeFlights = make(map[string]*wordpressDBProbeFlight)
			}
			a.wordpressDBProbeFlights[site] = flight
			// The probe belongs to the flight, not to this request: a caller
			// that goes away does not cancel it for the others sharing it.
			go a.runWordPressDBProbeFlight(context.WithoutCancel(parent), site, flight)
		}
		a.wordpressDBProbeMu.Unlock()
		select {
		case <-flight.done:
		case <-parent.Done():
			return siteWordPressDBProbe{Status: "unknown", CollectedAt: requested, Detail: "The application database probe was cancelled with the diagnostics request."}
		}
		if refresh && flight.started.Before(requested) {
			// That probe began before this refresh was asked for, so it may
			// predate the repair; wait for one that starts after.
			continue
		}
		a.wordpressDBProbeMu.Lock()
		current := a.wordpressDBProbeGenerationLocked(site)
		a.wordpressDBProbeMu.Unlock()
		if !current.valid || current != flight.generation {
			return siteWordPressDBProbe{Status: "unknown", CollectedAt: requested, Detail: "The database changed during this observation. Retry the check."}
		}
		return flight.result
	}
}

// wordpressDBProbeSlots bounds concurrent WP-CLI database probes across all
// sites; each bootstraps WordPress and opens a database connection.
var wordpressDBProbeSlots = make(chan struct{}, 4)

// Bound running and waiting flights before creating their goroutines.
var wordpressDBProbeAdmission = make(chan struct{}, 32)

type wordpressDBProbeFlight struct {
	done    chan struct{}
	started time.Time
	// generation is the database generation the probe started under.
	generation wordpressDBProbeGeneration
	result     siteWordPressDBProbe
}

// wordpressDBProbeGeneration identifies the database state a probe
// observed: global moves when any database changes, site when a mutation
// of that site finishes.
type wordpressDBProbeGeneration struct {
	global, site uint64
	shared       int64
	valid        bool
}

// wordpressDBProbeGenerationLocked returns site's current generation.
// Caller holds wordpressDBProbeMu.
func (a *App) wordpressDBProbeGenerationLocked(site string) wordpressDBProbeGeneration {
	generation := wordpressDBProbeGeneration{global: a.wordpressDBProbeGlobalGen, site: a.wordpressDBProbeSiteGen[site], valid: true}
	if a.Jobs != nil && a.Jobs.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		value, err := diagnostics.Generation(ctx, a.Jobs.db)
		if err != nil {
			generation.valid = false
		} else {
			generation.shared = value
		}
	}
	return generation
}

// wordpressConfigStamp identifies the site's current wp-config.php (inode,
// size, modification time), or "" when it cannot be read. A cached probe
// counts only while the stamp is unchanged.
func (a *App) wordpressConfigStamp(site string) string {
	root, err := existingManagedDocRoot(a.Config, site)
	if err != nil {
		return ""
	}
	path, err := existingRegularEntry(root, "wp-config.php")
	if err != nil {
		return ""
	}
	info, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	stamp := fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		stamp = fmt.Sprintf("%d:%s", stat.Ino, stamp)
	}
	return stamp
}

// invalidateWordPressDBProbe drops the cached probe of site, and any probe
// of it already running.
func (a *App) invalidateWordPressDBProbe(site string) {
	a.persistWordPressDBInvalidation()
	a.wordpressDBProbeMu.Lock()
	defer a.wordpressDBProbeMu.Unlock()
	if a.wordpressDBProbeSiteGen == nil {
		a.wordpressDBProbeSiteGen = make(map[string]uint64)
	}
	// Counters only for sites that have a probe to invalidate keep the map
	// as small as the set of probed sites.
	if _, cached := a.wordpressDBProbeCache[site]; cached || a.wordpressDBProbeFlights[site] != nil || a.wordpressDBProbeSiteGen[site] != 0 {
		a.wordpressDBProbeSiteGen[site]++
	}
	delete(a.wordpressDBProbeCache, site)
}

// invalidateAllWordPressDBProbes drops every cached probe, and every probe
// already running.
func (a *App) invalidateAllWordPressDBProbes() {
	a.persistWordPressDBInvalidation()
	a.wordpressDBProbeMu.Lock()
	defer a.wordpressDBProbeMu.Unlock()
	a.wordpressDBProbeGlobalGen++
	a.wordpressDBProbeCache = nil
}

func (a *App) runWordPressDBProbeFlight(ctx context.Context, site string, flight *wordpressDBProbeFlight) {
	defer func() { <-wordpressDBProbeAdmission }()
	config := a.wordpressConfigStamp(site)
	probe := a.runWordPressDBProbe(ctx, site, flight.started)
	probe.configStamp = config
	probe.generation = flight.generation
	probe.expiresAt = flight.started.Add(wordpressDBProbeCacheTTL)
	a.wordpressDBProbeMu.Lock()
	defer a.wordpressDBProbeMu.Unlock()
	flight.result = probe
	if a.wordpressDBProbeFlights[site] == flight {
		delete(a.wordpressDBProbeFlights, site)
	}
	close(flight.done)
	if probe.uncacheable || flight.generation != a.wordpressDBProbeGenerationLocked(site) {
		// A database or the site changed while the probe ran: its result
		// answers the requests that were waiting, but is not reused.
		return
	}
	if a.wordpressDBProbeCache == nil {
		a.wordpressDBProbeCache = make(map[string]siteWordPressDBProbe)
	}
	// Never replace a newer observation with an older one.
	if cached, ok := a.wordpressDBProbeCache[site]; ok && cached.CollectedAt.After(probe.CollectedAt) {
		return
	}
	now := time.Now().UTC()
	for cachedSite, cached := range a.wordpressDBProbeCache {
		if !now.Before(cached.expiresAt) {
			delete(a.wordpressDBProbeCache, cachedSite)
		}
	}
	if len(a.wordpressDBProbeCache) >= 256 {
		oldestSite := ""
		var oldest time.Time
		for cachedSite, cached := range a.wordpressDBProbeCache {
			if oldestSite == "" || cached.CollectedAt.Before(oldest) {
				oldestSite, oldest = cachedSite, cached.CollectedAt
			}
		}
		delete(a.wordpressDBProbeCache, oldestSite)
	}
	a.wordpressDBProbeCache[site] = probe
}

// runWordPressDBProbe performs one observation, timestamped when it started.
func (a *App) runWordPressDBProbe(parent context.Context, site string, started time.Time) siteWordPressDBProbe {
	probe := siteWordPressDBProbe{Status: "unknown", CollectedAt: started, Detail: "The application's database connection could not be verified."}
	root, err := existingManagedDocRoot(a.Config, site)
	if err != nil {
		probe.Detail = "WordPress configuration could not be safely inspected; no application database claim is made."
		return probe
	}
	if _, err := existingRegularEntry(root, "wp-config.php"); errors.Is(err, os.ErrNotExist) {
		probe.Status = "not_applicable"
		probe.Detail = "No regular wp-config.php was found; the application-specific database check does not apply."
		return probe
	} else if err != nil {
		probe.Detail = "wp-config.php could not be verified as a regular file; no application database probe was run."
		return probe
	}
	if a.Config.WPCLI == "" {
		probe.Detail = "WordPress is present, but WP-CLI is not configured for a credential-safe database check."
		return probe
	}
	if !commandAvailable(a.Config.WPCLI) {
		probe.Detail = "WordPress is present, but the configured WP-CLI executable is unavailable."
		return probe
	}
	slotCtx, cancelSlot := context.WithTimeout(parent, wordpressDBProbeSlotWait)
	select {
	case wordpressDBProbeSlots <- struct{}{}:
		cancelSlot()
		defer func() { <-wordpressDBProbeSlots }()
	case <-slotCtx.Done():
		cancelSlot()
		probe.Detail = "Too many application database checks are running on this server, so this one did not run; this says nothing about the database. Retry the check in a moment."
		probe.uncacheable = true
		return probe
	}
	// The WP-CLI deadline starts once a slot is held.
	ctx, cancel := context.WithTimeout(parent, wordpressDBProbeTimeout)
	defer cancel()
	_, err = runWordPressDBCheck(ctx, a.Config, rootbroker.WordPressRequest{Action: "db-check", Site: site})
	status, detail := classifyWordPressDBProbe(ctx, err)
	probe.Status, probe.Detail = status, detail
	// Only an answer from WP-CLI about the database is reused.
	probe.uncacheable = status == "unknown"
	return probe
}

// runWordPressDBCheck runs the WP-CLI database check. Tests replace it.
var runWordPressDBCheck = runWordPress

// classifyWordPressDBProbe turns the outcome of a WP-CLI db check into a
// status. Only an answer from WP-CLI that the database check failed is
// "failed"; a probe that ran out of time, or a broker that could not run
// it, is inconclusive ("unknown"), so it never suggests changing database
// credentials that may be fine.
func classifyWordPressDBProbe(ctx context.Context, err error) (string, string) {
	switch {
	case err == nil:
		return "connected", "Tenant WP-CLI reported a successful connection and table check using this site's database configuration; this observation is not independent database verification."
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return "unknown", "The application database check did not finish in time, so it is inconclusive: this does not mean the database or its credentials are wrong. The server may be busy; retry the check in a moment."
	case errors.Is(err, errWordPressBrokerUnavailable):
		return "unknown", "StePanel could not run the application database check on this server, so it is inconclusive: this does not mean the database or its credentials are wrong. Retry the check; if it keeps failing, check the StePanel service logs."
	}
	return "failed", classifyWordPressDBCheckFailure(err)
}

func classifyWordPressDBCheckFailure(err error) string {
	if err == nil {
		return "WP-CLI db check failed; raw helper output is withheld from this diagnostic."
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "access denied"), strings.Contains(message, "authentication failed"), strings.Contains(message, "password authentication failed"):
		return "WP-CLI db check failed with a database authentication error. Verify the site's managed database username and password through the credential rotation workflow; raw output is withheld."
	case strings.Contains(message, "connection refused"), strings.Contains(message, "could not connect"), strings.Contains(message, "can't connect"), strings.Contains(message, "connection timed out"):
		return "WP-CLI db check could not connect to the configured database host. Verify database service availability and the host/socket setting; raw output is withheld."
	case strings.Contains(message, "unknown database"), strings.Contains(message, "does not exist"):
		return "WP-CLI db check reports that the configured database is missing. Verify database ownership and restore state; raw output is withheld."
	default:
		return "WP-CLI db check returned a failure while using this site's configured credentials. Review the authorized job and site logs for details; raw helper output is withheld here."
	}
}

type filesystemCapacity struct {
	Label                  string    `json:"label"`
	Status                 string    `json:"status"`
	AvailableBytes         uint64    `json:"available_bytes,omitempty"`
	TotalBytes             uint64    `json:"total_bytes,omitempty"`
	AvailableBytesPercent  uint64    `json:"available_bytes_percent,omitempty"`
	AvailableInodes        uint64    `json:"available_inodes,omitempty"`
	TotalInodes            uint64    `json:"total_inodes,omitempty"`
	AvailableInodesPercent uint64    `json:"available_inodes_percent,omitempty"`
	PressureReasons        []string  `json:"pressure_reasons,omitempty"`
	CollectedAt            time.Time `json:"collected_at"`
	Detail                 string    `json:"detail"`
}

func inspectFilesystemCapacity(label, path string) map[string]any {
	check := filesystemCapacity{Label: label, Status: "unknown", CollectedAt: time.Now().UTC(), Detail: "Filesystem capacity could not be measured."}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return map[string]any{"label": check.Label, "status": check.Status, "collected_at": check.CollectedAt, "detail": check.Detail}
	}
	check.AvailableBytes = stat.Bavail * uint64(stat.Bsize)
	check.TotalBytes = stat.Blocks * uint64(stat.Bsize)
	check.AvailableInodes, check.TotalInodes = stat.Ffree, stat.Files
	check.Status = "healthy"
	check.AvailableBytesPercent = capacityPercent(check.AvailableBytes, check.TotalBytes)
	check.AvailableInodesPercent = capacityPercent(check.AvailableInodes, check.TotalInodes)
	check.PressureReasons = filesystemPressureReasons(check.AvailableBytesPercent, check.TotalBytes > 0, check.AvailableInodesPercent, check.TotalInodes > 0)
	if len(check.PressureReasons) > 0 {
		check.Status = "pressure"
		check.Detail = "Filesystem headroom is below 10% for: " + strings.Join(check.PressureReasons, ", ") + "."
	} else {
		check.Detail = "Filesystem available bytes and inodes were measured from the host."
	}
	return map[string]any{"label": check.Label, "status": check.Status, "available_bytes": check.AvailableBytes, "total_bytes": check.TotalBytes, "available_bytes_percent": check.AvailableBytesPercent, "available_inodes": check.AvailableInodes, "total_inodes": check.TotalInodes, "available_inodes_percent": check.AvailableInodesPercent, "pressure_reasons": check.PressureReasons, "collected_at": check.CollectedAt, "detail": check.Detail}
}

func capacityPercent(available, total uint64) uint64 {
	if total == 0 {
		return 0
	}
	return uint64(float64(available) * 100 / float64(total))
}

func filesystemPressureReasons(bytesPercent uint64, hasBytes bool, inodesPercent uint64, hasInodes bool) []string {
	var reasons []string
	if hasBytes && bytesPercent < 10 {
		reasons = append(reasons, "free bytes below 10%")
	}
	if hasInodes && inodesPercent < 10 {
		reasons = append(reasons, "free inodes below 10%")
	}
	return reasons
}

// inspectSiteCertificate reads route certificate metadata. The Certbot store
// is root-only, so production hosts ask the broker; the direct read serves
// development hosts. Broker errors name host paths and go to the log only.
func (a *App) inspectSiteCertificate(ctx context.Context, site, domain, routeState string) siteTLSDiagnostic {
	var status rootbroker.CertificateStatus
	if a.Config.Production || labDirectRootBrokerEnabled() {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
		if err == nil {
			status, err = client.SiteCertificateStatus(ctx, site, domain)
		}
		if err != nil {
			log.Printf("certificate status for site %s route %s: %v", site, domain, err)
			return siteTLSDiagnostic{Domain: domain, RouteState: routeState, Status: "unknown", Detail: "The local certificate could not be inspected; an administrator can find the cause in the panel log."}
		}
	} else {
		status = rootbroker.InspectCertificate(rootbroker.CertbotStoreRoot, domain, time.Now())
	}
	return siteTLSDiagnostic{Domain: domain, RouteState: routeState, Status: status.Status, NotAfter: status.NotAfter, DaysLeft: status.DaysLeft, Detail: status.Detail, Fingerprint: status.SHA256}
}

func (a *App) persistWordPressDBInvalidation() {
	if a.Jobs == nil || a.Jobs.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := diagnostics.Invalidate(ctx, a.Jobs.db); err != nil {
		a.observeStateError(state.NewPersistenceError("diagnostic_generation", err, "database observations may be stale until shared invalidation can be persisted"))
	}
}
