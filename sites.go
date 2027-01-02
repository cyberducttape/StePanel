package stepanel

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/sitelayout"
)

var siteVHostNamePattern = regexp.MustCompile(`^site-[a-z0-9_-]{1,32}-[a-z0-9_-]+\.(conf|caddy)$`)

type siteRoute struct {
	Site         string   `json:"site"`
	Domain       string   `json:"domain"`
	Domains      []string `json:"domains,omitempty"`
	PreviewToken string   `json:"preview_token,omitempty"`
}

const maxRouteBatchDomains = 32

type vhostSnapshot struct {
	Exists bool   `json:"exists"`
	SHA256 string `json:"sha256,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
}

const (
	maxVhostRecoverySnapshots = 256
	maxVhostRecoveryBytes     = int64(256 << 20)
)

func (a *App) snapshotVhost(name string) (vhostSnapshot, error) {
	file, info, err := openManagedVhost(a.Config.VHostRoot, name)
	if os.IsNotExist(err) {
		return vhostSnapshot{}, nil
	}
	if err != nil {
		return vhostSnapshot{}, err
	}
	defer file.Close()
	if info.Size() > 2<<20 {
		return vhostSnapshot{}, errors.New("managed vhost is not a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, (2<<20)+1))
	if err != nil {
		return vhostSnapshot{}, err
	}
	if len(data) > 2<<20 {
		return vhostSnapshot{}, errors.New("managed vhost exceeds 2 MiB")
	}
	digest := sha256.Sum256(data)
	return vhostSnapshot{Exists: true, SHA256: fmt.Sprintf("%x", digest), Bytes: info.Size()}, nil
}

func (a *App) preserveVhostForRecovery(name string, expected vhostSnapshot) (string, error) {
	if !expected.Exists {
		return "", nil
	}
	file, info, err := openManagedVhost(a.Config.VHostRoot, name)
	if err != nil || info.Size() > 2<<20 {
		return "", errors.New("current vhost is unavailable for recovery snapshot")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (2<<20)+1))
	if err != nil {
		return "", err
	}
	if len(data) > 2<<20 {
		return "", errors.New("current vhost exceeds 2 MiB")
	}
	digest := sha256.Sum256(data)
	if fmt.Sprintf("%x", digest) != expected.SHA256 {
		return "", errors.New("current vhost changed after preview")
	}
	root := a.Config.RecoveryRoot
	if root == "" {
		return "", errors.New("recovery root is not configured")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	rootInfo, err := os.Lstat(root)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("recovery root is not a real directory")
	}
	dir := filepath.Join(root, "webserver-config")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("web-server recovery directory is not a real directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var retainedBytes int64
	retainedCount := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".snapshot") {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, entry.Name()))
		if err != nil || !info.Mode().IsRegular() {
			return "", errors.New("web-server recovery directory contains an invalid snapshot entry")
		}
		retainedCount++
		retainedBytes += info.Size()
	}
	if retainedCount >= maxVhostRecoverySnapshots || retainedBytes+int64(len(data)) > maxVhostRecoveryBytes {
		return "", errors.New("web-server recovery snapshot capacity is full; archive or remove old snapshots before changing configuration")
	}
	random, err := randomSecret()
	if err != nil {
		return "", err
	}
	filename := fmt.Sprintf("%d-%s-%x-%s.snapshot", time.Now().UTC().UnixNano(), random[:12], digest[:6], name)
	if err := writeAtomic(filepath.Join(dir, filename), data, 0600); err != nil {
		return "", err
	}
	return filepath.Join("webserver-config", filename), nil
}

// openManagedVhost opens a single managed configuration file relative to the
// configured vhost directory, rejecting path components and replacement races.
func openManagedVhost(rootPath, name string) (*os.File, os.FileInfo, error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." || !siteVHostNamePattern.MatchString(name) {
		return nil, nil, errors.New("invalid managed vhost name")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	before, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 {
		return nil, nil, errors.New("managed vhost is not a regular file")
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	after, err := file.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		_ = file.Close()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, errors.New("managed vhost changed while opening")
	}
	return file, after, nil
}

func (a *App) routeStateFor(name string) (RouteDesired, bool) {
	if a.Routes == nil {
		return RouteDesired{}, false
	}
	return a.Routes.get(name)
}

// siteOverview is the read-only, site-centric view consumed by the dashboard
// and API clients. It deliberately reports paths and states, never credentials
// or environment values.
type siteOverview struct {
	Site                         string        `json:"site"`
	DocumentRoot                 string        `json:"document_root"`
	Routes                       []siteRoute   `json:"routes"`
	Applications                 []AppManifest `json:"applications"`
	Proxies                      []proxyInfo   `json:"proxies"`
	DatabaseCount                int           `json:"database_count"`
	DatabaseInventoryStale       bool          `json:"database_inventory_stale,omitempty"`
	DatabaseInventoryCollectedAt *time.Time    `json:"database_inventory_collected_at,omitempty"`
	DatabaseInventoryDetail      string        `json:"database_inventory_detail,omitempty"`
	Exists                       bool          `json:"exists"`
	// Account, Kind and Directory describe a site placed in a hosting
	// account (ADR-0007): its main public_html or an addon/subdomain root.
	Account   string `json:"account,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Directory string `json:"directory,omitempty"`
}

func (a *App) canAccessSite(r *http.Request, site string) bool {
	return a.Auth.IsAdministrator(r) || a.Accounts != nil && a.Accounts.OwnsSite(a.Auth.UsernameForRequest(r), site)
}

// siteAccessFilter answers canAccessSite for many sites at once: it reads
// the requester's assignments a single time instead of costing an account
// read and an ownership query per site. An unreadable assignment table is
// an error, never an empty list.
func (a *App) siteAccessFilter(r *http.Request) (func(site string) bool, error) {
	if a.Auth.IsAdministrator(r) {
		return func(string) bool { return true }, nil
	}
	if a.Accounts == nil {
		return func(string) bool { return false }, nil
	}
	assigned, err := a.Accounts.GetSitesWithError(a.Auth.UsernameForRequest(r))
	if err != nil {
		return nil, err
	}
	owned := make(map[string]struct{}, len(assigned))
	for _, site := range assigned {
		owned[site] = struct{}{}
	}
	return func(site string) bool {
		_, ok := owned[site]
		return ok
	}, nil
}

func (a *App) siteOverviewList(w http.ResponseWriter, r *http.Request) {
	if !a.requireCustomerScope(w, r, "site:read") {
		return
	}
	var result []siteOverview
	var err error
	if a.MetadataCache != nil {
		result, err = a.MetadataCache.GetOrBuildSiteOverviews(r.Context(), a.buildSiteOverviewSnapshotContext)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), overviewBuildTimeout)
		defer cancel()
		result, err = a.buildSiteOverviewSnapshotContext(ctx)
	}
	if err != nil {
		http.Error(w, "unable to inspect managed site overview", http.StatusInternalServerError)
		return
	}

	// The cached snapshot is deliberately unscoped. Apply the current principal's
	// authorization on every request; never cache tenant access decisions.
	allowed, err := a.siteAccessFilter(r)
	if err != nil {
		http.Error(w, "unable to read site assignments", http.StatusInternalServerError)
		return
	}
	authorized := make([]siteOverview, 0, len(result))
	for _, site := range result {
		if allowed(site.Site) {
			authorized = append(authorized, site)
		}
	}

	response := map[string]any{
		"sites":                  authorized,
		"wordpress_provisioning": a.wordpressProvisioningCapability(),
		"time":                   time.Now().UTC(),
	}
	if a.MetadataCache != nil {
		response["metadata_age_sec"] = a.MetadataCache.StalenessSeconds() // How many seconds old the cached metadata is
	}
	writeJSON(w, http.StatusOK, response)
}

func (a *App) buildSiteOverviewSnapshot() ([]siteOverview, error) {
	ctx, cancel := context.WithTimeout(context.Background(), overviewBuildTimeout)
	defer cancel()
	return a.buildSiteOverviewSnapshotContext(ctx)
}

func (a *App) buildSiteOverviewSnapshotContext(ctx context.Context) ([]siteOverview, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sites := make(map[string]*siteOverview)
	databaseSnapshot := databaseInventorySnapshot{}
	var siteNames []string
	if a.MetadataCache != nil {
		if cached, ok := a.MetadataCache.GetSites(); ok {
			siteNames = cached
		} else {
			var err error
			siteNames, err = allManagedSiteNamesContext(ctx, a.Config)
			if err != nil {
				return nil, fmt.Errorf("inspect managed sites: %w", err)
			}
			a.MetadataCache.SetSites(siteNames)
		}
	} else {
		var err error
		siteNames, err = allManagedSiteNamesContext(ctx, a.Config)
		if err != nil {
			return nil, fmt.Errorf("inspect managed sites: %w", err)
		}
	}

	siteRoots, rootProblems, rootsErr := existingManagedSiteRootsContext(ctx, a.Config.WebRoot)
	if rootsErr != nil && !errors.Is(rootsErr, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect managed sites: %w", rootsErr)
	}
	for _, siteName := range siteNames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		siteRoot, resolveErr := siteRoots[siteName], rootProblems[siteName]
		if siteRoot == "" && resolveErr == nil {
			resolveErr = os.ErrNotExist
		}
		overview, err := siteOverviewAtContext(ctx, a.Config, siteName, siteRoot, resolveErr)
		if err != nil {
			return nil, fmt.Errorf("inspect managed site document roots: %w", err)
		}
		sites[siteName] = overview
	}

	var apps []AppManifest
	if a.MetadataCache != nil {
		if cached, ok := a.MetadataCache.GetApps(); ok {
			apps = cached
		} else {
			var err error
			apps, err = managedAppsWithErrorContext(ctx, a.Config.AppRoot)
			if err != nil {
				return nil, fmt.Errorf("inspect application manifests: %w", err)
			}
			a.MetadataCache.SetApps(apps)
		}
	} else {
		var err error
		apps, err = managedAppsWithErrorContext(ctx, a.Config.AppRoot)
		if err != nil {
			return nil, fmt.Errorf("inspect application manifests: %w", err)
		}
	}
	for _, app := range apps {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if sites[app.Site] == nil {
			overview, err := newSiteOverviewContext(ctx, a.Config, app.Site)
			if err != nil {
				return nil, fmt.Errorf("inspect managed site document roots: %w", err)
			}
			sites[app.Site] = overview
		}
		sites[app.Site].Applications = append(sites[app.Site].Applications, app)
	}

	if strings.TrimSpace(a.Config.DBCtl) != "" {
		var err error
		databaseSnapshot, err = a.cachedManagedDatabaseInventorySnapshotContext(ctx)
		if err != nil {
			return nil, fmt.Errorf("inspect managed database inventory: %w", err)
		}
		for _, database := range databaseSnapshot.Items {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if sites[database.Site] == nil {
				overview, err := newSiteOverviewContext(ctx, a.Config, database.Site)
				if err != nil {
					return nil, fmt.Errorf("inspect managed site document roots: %w", err)
				}
				sites[database.Site] = overview
			}
			sites[database.Site].DatabaseCount++
		}
	}

	// List the route and proxy directories at most once per rebuild; per-site
	// lookups then binary-search the sorted listing instead of rescanning a
	// directory that grows with the site count.
	var routeEntries, proxyEntries []os.DirEntry
	routesListed, proxiesListed := false, false
	routesFor := func(site string) ([]siteRoute, error) {
		if !routesListed {
			var err error
			if routeEntries, err = readManagedConfigDir(a.Config.VHostRoot); err != nil {
				return nil, err
			}
			routesListed = true
		}
		return siteRoutesFromEntries(a.Config.VHostRoot, routeEntries, site)
	}
	proxiesFor := func(site string) ([]proxyInfo, error) {
		if !proxiesListed {
			var err error
			if proxyEntries, err = readManagedConfigDir(a.Config.ProxyRoot); err != nil {
				return nil, err
			}
			proxiesListed = true
		}
		return siteProxiesFromEntries(a.Config.ProxyRoot, proxyEntries, site)
	}

	result := make([]siteOverview, 0, len(sites))
	for _, site := range sites {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if databaseSnapshot.Stale {
			site.DatabaseInventoryStale = true
			collected := databaseSnapshot.Collected
			site.DatabaseInventoryCollectedAt = &collected
			site.DatabaseInventoryDetail = databaseSnapshot.RefreshErr
		}
		if a.MetadataCache != nil {
			if cached, ok := a.MetadataCache.GetRoutes(site.Site); ok {
				site.Routes = cached
			} else {
				routes, err := routesFor(site.Site)
				if err != nil {
					return nil, fmt.Errorf("inspect managed site routes: %w", err)
				}
				site.Routes = routes
				a.MetadataCache.SetRoutes(site.Site, routes)
			}
			if cached, ok := a.MetadataCache.GetProxies(site.Site); ok {
				site.Proxies = cached
			} else {
				proxies, err := proxiesFor(site.Site)
				if err != nil {
					return nil, fmt.Errorf("inspect proxy configurations: %w", err)
				}
				site.Proxies = proxies
				a.MetadataCache.SetProxies(site.Site, proxies)
			}
		} else {
			var err error
			site.Routes, err = routesFor(site.Site)
			if err != nil {
				return nil, fmt.Errorf("inspect managed site routes: %w", err)
			}
			site.Proxies, err = proxiesFor(site.Site)
			if err != nil {
				return nil, fmt.Errorf("inspect proxy configurations: %w", err)
			}
		}
		sort.Slice(site.Routes, func(i, j int) bool { return site.Routes[i].Domain < site.Routes[j].Domain })
		sort.Slice(site.Applications, func(i, j int) bool { return site.Applications[i].Domain < site.Applications[j].Domain })
		result = append(result, *site)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Site < result[j].Site })
	return result, nil
}

// allManagedSiteNames lists legacy sites under the web root and sites placed
// in hosting accounts (ADR-0007), without duplicates.
func allManagedSiteNames(cfg Config) ([]string, error) {
	return allManagedSiteNamesContext(context.Background(), cfg)
}

func allManagedSiteNamesContext(ctx context.Context, cfg Config) ([]string, error) {
	names, err := managedSiteNamesContext(ctx, filepath.Join(cfg.WebRoot, "sites"))
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db := sitePlacementDB.Load()
	if db == nil {
		return names, nil
	}
	placements, err := sitelayout.AllSitesContext(ctx, db)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		seen[name] = true
	}
	for _, placement := range placements {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !seen[placement.Site] {
			names = append(names, placement.Site)
			seen[placement.Site] = true
		}
	}
	return names, nil
}

func managedSiteNamesContext(ctx context.Context, root string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []string{}, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.IsDir() && safeUser(entry.Name()) != "" {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func (a *App) siteOverviewResource(w http.ResponseWriter, r *http.Request) {
	if !a.requireCustomerScope(w, r, "site:read") {
		return
	}
	site := strings.TrimPrefix(r.URL.Path, "/api/sites/overview/")
	if site == "" || strings.Contains(site, "/") || safeUser(site) == "" {
		http.Error(w, "invalid site", http.StatusUnprocessableEntity)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, site, "site is not assigned to this account", http.StatusForbidden); !ok {
		return
	}
	overview, err := newSiteOverview(a.Config, site)
	if err != nil {
		http.Error(w, "unable to inspect managed site document root", http.StatusInternalServerError)
		return
	}
	overview.Routes, err = siteRoutesForWithError(a.Config.VHostRoot, site)
	if err != nil {
		http.Error(w, "unable to inspect managed site routes", http.StatusInternalServerError)
		return
	}
	overview.Proxies, err = siteProxiesForWithError(a.Config.ProxyRoot, site)
	if err != nil {
		http.Error(w, "unable to inspect proxy configurations", http.StatusInternalServerError)
		return
	}
	apps, err := managedAppsWithError(a.Config.AppRoot)
	if err != nil {
		http.Error(w, "unable to inspect application manifests", http.StatusInternalServerError)
		return
	}
	for _, app := range apps {
		if app.Site == site {
			overview.Applications = append(overview.Applications, app)
		}
	}
	if strings.TrimSpace(a.Config.DBCtl) != "" {
		snapshot, err := a.cachedManagedDatabaseInventorySnapshotContext(r.Context())
		if err != nil {
			http.Error(w, "unable to inspect managed database inventory", http.StatusInternalServerError)
			return
		}
		overview.DatabaseInventoryStale = snapshot.Stale
		if snapshot.Stale {
			collected := snapshot.Collected
			overview.DatabaseInventoryCollectedAt = &collected
			overview.DatabaseInventoryDetail = snapshot.RefreshErr
		}
		for _, database := range snapshot.Items {
			if database.Site == site {
				overview.DatabaseCount++
			}
		}
	}
	if !overview.Exists && len(overview.Routes) == 0 && len(overview.Applications) == 0 && len(overview.Proxies) == 0 {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, overview)
}

func newSiteOverview(cfg Config, site string) (*siteOverview, error) {
	return newSiteOverviewContext(context.Background(), cfg, site)
}

func newSiteOverviewContext(ctx context.Context, cfg Config, site string) (*siteOverview, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	siteRoot, err := existingManagedSiteRoot(cfg.WebRoot, site)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	return siteOverviewAtContext(ctx, cfg, site, siteRoot, err)
}

// siteOverviewAtContext builds an overview from an already resolved site root
// (or the error resolving it), so the list handler can resolve every site
// from one directory scan instead of rescanning the sites directory per site.
func siteOverviewAtContext(ctx context.Context, cfg Config, site, siteRoot string, err error) (*siteOverview, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if location, locationErr := siteLocationForContext(ctx, cfg, site); locationErr != nil {
		return nil, locationErr
	} else if location.Placed {
		info, statErr := os.Lstat(location.DocRoot)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
		return &siteOverview{
			Site: site, DocumentRoot: location.DocRoot, Routes: []siteRoute{}, Applications: []AppManifest{}, Proxies: []proxyInfo{},
			Exists:  statErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0,
			Account: location.Placement.Account, Kind: string(location.Placement.Kind), Directory: location.Placement.Directory,
		}, nil
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			missingRoot, pathErr := siteDocRoot(cfg, site)
			if pathErr != nil {
				return &siteOverview{Site: site, Routes: []siteRoute{}, Applications: []AppManifest{}, Proxies: []proxyInfo{}}, pathErr
			}
			return &siteOverview{Site: site, DocumentRoot: missingRoot, Routes: []siteRoute{}, Applications: []AppManifest{}, Proxies: []proxyInfo{}, Exists: false}, nil
		}
		return nil, err
	}
	root, pathErr := safePath(siteRoot, "public")
	if pathErr != nil {
		return &siteOverview{Site: site, Routes: []siteRoute{}, Applications: []AppManifest{}, Proxies: []proxyInfo{}}, pathErr
	}
	info, err := os.Stat(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	exists := err == nil && info.IsDir()
	return &siteOverview{Site: site, DocumentRoot: root, Routes: []siteRoute{}, Applications: []AppManifest{}, Proxies: []proxyInfo{}, Exists: exists}, nil
}

// readManagedConfigDir lists a managed route or proxy directory once. A
// missing directory has no entries. os.ReadDir returns names sorted, which
// entriesWithPrefix relies on.
func readManagedConfigDir(root string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

// entriesWithPrefix returns the contiguous run of sorted entries whose names
// start with prefix, so per-site lookups do not rescan the whole directory.
func entriesWithPrefix(entries []os.DirEntry, prefix string) []os.DirEntry {
	start := sort.Search(len(entries), func(i int) bool { return entries[i].Name() >= prefix })
	end := start
	for end < len(entries) && strings.HasPrefix(entries[end].Name(), prefix) {
		end++
	}
	return entries[start:end]
}

func siteRoutesForWithError(root, site string) ([]siteRoute, error) {
	entries, err := readManagedConfigDir(root)
	if err != nil {
		return nil, err
	}
	return siteRoutesFromEntries(root, entries, site)
}

// siteRoutesFromEntries matches one site's managed routes in a sorted
// listing of root.
func siteRoutesFromEntries(root string, entries []os.DirEntry, site string) ([]siteRoute, error) {
	routes := []siteRoute{}
	prefix := "site-" + site + "-"
	for _, entry := range entriesWithPrefix(entries, prefix) {
		name := entry.Name()
		if entry.IsDir() || !siteVHostNamePattern.MatchString(name) || !strings.HasPrefix(name, prefix) {
			continue
		}
		// The prefix also matches another site's routes (site-alice-
		// matches alice-shop's): a route is this site's only when its name
		// is exactly the one the site's apply writes for the domain it
		// serves.
		domain, err := managedRouteServedDomain(filepath.Join(root, name))
		if err != nil {
			return nil, fmt.Errorf("identify managed route %s: %w", name, err)
		}
		stem := strings.TrimSuffix(strings.TrimSuffix(name, ".conf"), ".caddy")
		if stem != "site-"+site+"-"+strings.ReplaceAll(domain, ".", "_") {
			continue
		}
		routes = append(routes, siteRoute{Site: site, Domain: domain})
	}
	return routes, nil
}

func siteProxiesForWithError(root, site string) ([]proxyInfo, error) {
	entries, err := readManagedConfigDir(root)
	if err != nil {
		return nil, err
	}
	return siteProxiesFromEntries(root, entries, site)
}

// siteProxiesFromEntries matches one site's managed proxies in a sorted
// listing of root.
func siteProxiesFromEntries(root string, entries []os.DirEntry, site string) ([]proxyInfo, error) {
	proxies := []proxyInfo{}
	prefix := site + "-"
	for _, entry := range entriesWithPrefix(entries, prefix) {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".conf") && !strings.HasSuffix(name, ".caddy") {
			continue
		}
		// The prefix also matches another site's proxies (alice- matches
		// alice-shop's): a proxy is this site's only when its name is
		// exactly the one the site's apply writes for the domain it serves.
		path := filepath.Join(root, name)
		domain, err := managedRouteServedDomain(path)
		if err != nil {
			return nil, fmt.Errorf("identify managed proxy %s: %w", name, err)
		}
		stem := strings.TrimSuffix(strings.TrimSuffix(name, ".conf"), ".caddy")
		if stem != site+"-"+strings.ReplaceAll(domain, ".", "_") {
			continue
		}
		proxies = append(proxies, proxyInfo{Name: stem, Domain: domain, Config: path})
	}
	sort.Slice(proxies, func(i, j int) bool { return proxies[i].Name < proxies[j].Name })
	return proxies, nil
}

func managedAppsWithError(root string) ([]AppManifest, error) {
	return managedAppsWithErrorContext(context.Background(), root)
}

func managedAppsWithErrorContext(ctx context.Context, root string) ([]AppManifest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []AppManifest{}, nil
		}
		return nil, err
	}
	apps := []AppManifest{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Only <site>.json is a Node manifest: activation journals are
		// dotfiles, and a legacy <site>-python.json whose site field is
		// <site> is a Python manifest.
		stem, ok := strings.CutSuffix(entry.Name(), ".json")
		if entry.IsDir() || !ok || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		data, err := readStateFile(filepath.Join(root, entry.Name()), maxAppStateFileBytes)
		if err != nil {
			return nil, fmt.Errorf("read application manifest %s: %w", entry.Name(), err)
		}
		var app AppManifest
		if err := json.Unmarshal(data, &app); err != nil {
			return nil, fmt.Errorf("decode application manifest %s: %w", entry.Name(), err)
		}
		if safeUser(app.Site) == "" {
			return nil, fmt.Errorf("application manifest %s has an invalid site", entry.Name())
		}
		if app.Site != stem {
			if _, legacyPython := legacyPythonManifestSite(entry.Name(), data); !legacyPython {
				log.Printf("application list: skipping %s, which names site %s", entry.Name(), app.Site)
			}
			continue
		}
		apps = append(apps, app)
	}
	return apps, nil
}

func (a *App) siteList(w http.ResponseWriter, r *http.Request) {
	if !a.Auth.IsAdministrator(r) {
		if a.Accounts == nil {
			http.Error(w, "shared-hosting accounts are unavailable", http.StatusServiceUnavailable)
			return
		}
		account, ok := a.Accounts.Get(a.Auth.UsernameForRequest(r))
		if !ok || a.Accounts.TenantSuspended(account.Username) {
			http.Error(w, "account is unavailable", http.StatusForbidden)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sites": append([]string(nil), account.Sites...)})
		return
	}
	entries, err := os.ReadDir(a.Config.VHostRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		http.Error(w, "unable to inspect managed site routes", http.StatusInternalServerError)
		return
	}
	routes := []string{}
	for _, entry := range entries {
		if !entry.IsDir() && siteVHostNamePattern.MatchString(entry.Name()) {
			routes = append(routes, entry.Name())
		}
	}
	sort.Strings(routes)
	writeJSON(w, http.StatusOK, map[string]any{"sites": routes})
}

func (a *App) siteDeploy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var input siteRoute
	if err := decodeJSON(w, r, 16<<10, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if len(input.Domains) != 0 {
		a.siteDeployBatch(w, r, input)
		return
	}
	input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
	if safeUser(input.Site) == "" || len(input.Domain)+len(input.Site) > 220 || !domainname.Valid(input.Domain) {
		http.Error(w, "invalid site or domain", http.StatusUnprocessableEntity)
		return
	}
	access, ok := a.requireSiteAccess(w, r, input.Site, "site is not assigned to this account", http.StatusForbidden)
	if !ok {
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
		http.Error(w, "insufficient token scope for site deployment", http.StatusForbidden)
		return
	}
	if !a.Auth.IsAdministrator(r) {
		if a.Domains == nil {
			http.Error(w, "domain ownership must be verified before route activation", http.StatusConflict)
			return
		}
		verifyCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		verifyErr := a.verifyCustomerDomain(verifyCtx, input.Site, input.Domain, access.TenantID())
		cancel()
		if verifyErr != nil {
			http.Error(w, "domain ownership must be verified before route activation", http.StatusConflict)
			return
		}
	}
	publicRoot, err := siteDocRoot(a.Config, input.Site)
	if err != nil {
		http.Error(w, "invalid site root", http.StatusUnprocessableEntity)
		return
	}
	if info, err := os.Stat(publicRoot); err != nil || !info.IsDir() {
		http.Error(w, "site document root does not exist", http.StatusUnprocessableEntity)
		return
	}
	name := siteVHostConfigName(a.Config.WebServer, input.Site, input.Domain)
	// Route publication changes both site-owned state and the vhost helper
	// boundary.  Use the same compound lock set as route reconciliation and
	// deletion so publication cannot race a concurrent route removal.
	operationCtx, releaseUnlock, lockErr := a.acquireRequestSiteLock(r.Context(), r, input.Site, "vhost:"+name)
	if lockErr != nil {
		writeSiteLockError(w, lockErr, "site is busy")
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "route publication cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if !a.customerRouteStillAuthorized(r, input.Site, input.Domain) {
		http.Error(w, "site access or domain ownership changed before the route could be published", http.StatusConflict)
		return
	}
	beforeFile, err := a.snapshotVhost(name)
	if err != nil {
		http.Error(w, "could not safely inspect current web-server configuration", http.StatusServiceUnavailable)
		return
	}
	previousRoute, hasPreviousRoute := a.routeStateFor(name)
	if hasPreviousRoute && previousRoute.BatchID != "" {
		http.Error(w, "this route belongs to a pending grouped deployment; reconcile or resolve the complete batch before changing one member", http.StatusConflict)
		return
	}
	if beforeFile.Exists && !hasPreviousRoute {
		http.Error(w, "a vhost file already exists without managed route state; refusing to overwrite it", http.StatusConflict)
		return
	}
	before := struct {
		File  vhostSnapshot `json:"vhost"`
		Route *RouteDesired `json:"route,omitempty"`
	}{File: beforeFile}
	if hasPreviousRoute {
		before.Route = &previousRoute
	}
	proposedChange := struct {
		Site      string `json:"site"`
		Domain    string `json:"domain"`
		WebServer string `json:"web_server"`
		VHostPath string `json:"vhost_path"`
	}{input.Site, input.Domain, a.Config.WebServer, filepath.Join(a.Config.VHostRoot, name)}
	if r.Method == http.MethodPost && input.PreviewToken == "" {
		recovery := []string{"If activation fails, inspect the route's pending state and web-server error log before retrying."}
		if hasPreviousRoute {
			recovery = append(recovery, "A mode-0600 copy of the prior vhost will be saved under STEPANEL_RECOVERY_ROOT/webserver-config before mutation; restore that file, validate the web server, and reload it to roll back.")
		} else {
			recovery = append(recovery, "Roll back by deleting this route; DNS and the site files remain unchanged.")
		}
		preview, err := a.makeChangePreview("domain.route.apply:"+name, before, proposedChange,
			[]string{"Write the managed virtual-host file for this site and domain.", "Validate and reload the selected web server; the domain may begin serving this site.", "DNS records are not changed by this operation."}, recovery)
		if err != nil {
			http.Error(w, "could not create domain change preview", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, preview)
		return
	}
	if err := changePreviewRequired(input.PreviewToken); err != nil || !a.verifyChangePreview(input.PreviewToken, "domain.route.apply:"+name, before, proposedChange) {
		http.Error(w, "route configuration changed or its preview expired; generate a new preview", http.StatusConflict)
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.deployed", input.Site, input.Domain)
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	var outcome string
	defer intent.Finish(&outcome, "route was not published")
	recoverySnapshot, err := a.preserveVhostForRecovery(name, beforeFile)
	if err != nil {
		intent.Failed("prior vhost recovery snapshot could not be created")
		http.Error(w, "could not preserve the prior vhost for recovery; route was not changed", http.StatusServiceUnavailable)
		return
	}
	if a.Routes != nil {
		if _, err := a.Routes.transition(name, input.Site, input.Domain, "pending", ""); err != nil {
			http.Error(w, "could not persist route desired state", http.StatusServiceUnavailable)
			return
		}
	}
	if err := runVhostMutation(operationCtx, a.Config, "apply", input.Site, input.Domain); err != nil {
		requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
		log.Printf(`{"level":"error","request_id":%q,"path":"/api/sites/deploy","site":%q,"domain":%q,"operation_error":%q}`, requestID, input.Site, input.Domain, err.Error())
		if a.Routes != nil {
			if _, persistErr := a.Routes.transition(name, input.Site, input.Domain, "pending", err.Error()); persistErr != nil {
				log.Printf("route helper failed and desired-state update failed: %v", persistErr)
			}
		}
		http.Error(w, "site helper rejected the route or webserver reload failed", http.StatusServiceUnavailable)
		return
	}
	outcome = input.Domain + " config=" + name
	if recoverySnapshot != "" {
		outcome += " recovery_snapshot=" + recoverySnapshot
	}
	recordCtx, cancelRecord := siteRecordContext(operationCtx)
	defer cancelRecord()
	if err := recordCtx.Err(); err != nil {
		http.Error(w, "route publication cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Routes != nil {
		if _, err := a.Routes.transition(name, input.Site, input.Domain, "applied", ""); err != nil {
			http.Error(w, "route applied but desired-state persistence failed", http.StatusServiceUnavailable)
			return
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"site": input.Site, "domain": input.Domain, "config": filepath.Join(a.Config.VHostRoot, name), "recovery_snapshot": recoverySnapshot,
		"verification": map[string]any{"desired_state": "applied", "verified_at": time.Now().UTC(), "checks": []string{"Managed web-server validation/reload succeeded", "Applied route state was persisted"}},
	})
}

// siteDeployBatch publishes a bounded group of new routes for one site with
// one web-server activation. Existing routes are deliberately excluded from
// this path: the batch is an all-or-nothing create operation, while updates
// continue through siteDeploy's per-route recovery transaction.
func (a *App) siteDeployBatch(w http.ResponseWriter, r *http.Request, input siteRoute) {
	if input.Domain != "" {
		http.Error(w, "specify either domain or domains, not both", http.StatusUnprocessableEntity)
		return
	}
	if safeUser(input.Site) == "" || len(input.Domains) < 2 || len(input.Domains) > maxRouteBatchDomains {
		http.Error(w, fmt.Sprintf("a route batch requires 2 to %d domains and a valid site", maxRouteBatchDomains), http.StatusUnprocessableEntity)
		return
	}
	domains := make([]string, len(input.Domains))
	seenDomains := make(map[string]struct{}, len(input.Domains))
	for index, domain := range input.Domains {
		domain = strings.ToLower(strings.TrimSpace(domain))
		if len(domain)+len(input.Site) > 220 || !domainname.Valid(domain) {
			http.Error(w, "route batch contains an invalid domain", http.StatusUnprocessableEntity)
			return
		}
		if _, duplicate := seenDomains[domain]; duplicate {
			http.Error(w, "route batch contains a duplicate domain", http.StatusUnprocessableEntity)
			return
		}
		seenDomains[domain] = struct{}{}
		domains[index] = domain
	}
	access, ok := a.requireSiteAccess(w, r, input.Site, "site is not assigned to this account", http.StatusForbidden)
	if !ok {
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
		http.Error(w, "insufficient token scope for site deployment", http.StatusForbidden)
		return
	}
	if !a.Auth.IsAdministrator(r) {
		if a.Domains == nil {
			http.Error(w, "domain ownership must be verified before route activation", http.StatusConflict)
			return
		}
		verifyCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		for _, domain := range domains {
			if err := a.verifyCustomerDomain(verifyCtx, input.Site, domain, access.TenantID()); err != nil {
				http.Error(w, "domain ownership must be verified for every route before batch activation", http.StatusConflict)
				return
			}
		}
	}
	publicRoot, err := siteDocRoot(a.Config, input.Site)
	if err != nil {
		http.Error(w, "invalid site root", http.StatusUnprocessableEntity)
		return
	}
	if info, err := os.Stat(publicRoot); err != nil || !info.IsDir() {
		http.Error(w, "site document root does not exist", http.StatusUnprocessableEntity)
		return
	}
	names := make([]string, len(domains))
	lockKeys := make([]string, 0, len(domains)+1)
	lockKeys = append(lockKeys, input.Site)
	for index, domain := range domains {
		names[index] = siteVHostConfigName(a.Config.WebServer, input.Site, domain)
		lockKeys = append(lockKeys, "vhost:"+names[index])
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLocksContext(r.Context(), lockKeys...)
	if lockErr != nil {
		http.Error(w, "site routes are busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "route batch cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if !a.Auth.IsAdministrator(r) {
		for _, domain := range domains {
			if !a.customerRouteStillAuthorized(r, input.Site, domain) {
				http.Error(w, "site access or domain ownership changed before batch activation", http.StatusConflict)
				return
			}
		}
	}
	beforeFiles := make(map[string]vhostSnapshot, len(names))
	proposedRoutes := make([]siteRoute, len(names))
	for index, name := range names {
		beforeFile, err := a.snapshotVhost(name)
		if err != nil {
			http.Error(w, "could not safely inspect current web-server configuration", http.StatusServiceUnavailable)
			return
		}
		if beforeFile.Exists {
			http.Error(w, "route batch includes an existing web-server configuration; publish existing routes individually", http.StatusConflict)
			return
		}
		if _, exists := a.routeStateFor(name); exists {
			http.Error(w, "route batch includes a route with existing desired state; publish existing routes individually", http.StatusConflict)
			return
		}
		beforeFiles[name] = beforeFile
		proposedRoutes[index] = siteRoute{Site: input.Site, Domain: domains[index]}
	}
	if a.Routes == nil {
		http.Error(w, "durable route state is unavailable; no web-server changes were made", http.StatusServiceUnavailable)
		return
	}
	proposedChange := struct {
		Site      string      `json:"site"`
		WebServer string      `json:"web_server"`
		Routes    []siteRoute `json:"routes"`
	}{input.Site, a.Config.WebServer, proposedRoutes}
	previewAction := "domain.route.apply-batch:" + input.Site
	if input.PreviewToken == "" {
		preview, err := a.makeChangePreview(previewAction, beforeFiles, proposedChange,
			[]string{fmt.Sprintf("Stage %d new managed route files.", len(domains)), "Validate and activate the combined web-server configuration once; DNS records are not changed."},
			[]string{"If activation fails, the helper removes all newly staged routes and restores service availability. If the helper is interrupted, pending desired state can be reconciled from the site Domains page."})
		if err != nil {
			http.Error(w, "could not create route batch preview", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, preview)
		return
	}
	if err := changePreviewRequired(input.PreviewToken); err != nil || !a.verifyChangePreview(input.PreviewToken, previewAction, beforeFiles, proposedChange) {
		http.Error(w, "route batch changed or its preview expired; generate a new preview", http.StatusConflict)
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.routes.batch-deployed", input.Site, fmt.Sprintf("%d domains", len(domains)))
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	// Empty until the helper confirms activation, so every earlier return is
	// recorded as a failure.
	var outcome string
	defer intent.Finish(&outcome, "route batch was not published")
	for _, name := range names {
		if _, err := a.preserveVhostForRecovery(name, beforeFiles[name]); err != nil {
			intent.Failed("route batch recovery snapshot could not be created")
			http.Error(w, "could not preserve route recovery state; no routes were changed", http.StatusServiceUnavailable)
			return
		}
	}
	batchID := newRequestID()
	transitions := make([]routeTransition, len(domains))
	for index, domain := range domains {
		transitions[index] = routeTransition{name: names[index], site: input.Site, domain: domain, state: "pending", batchID: batchID, batchSize: len(domains)}
	}
	if _, err := a.Routes.transitionMany(operationCtx, transitions); err != nil {
		http.Error(w, "could not persist pending route batch state", http.StatusServiceUnavailable)
		return
	}
	mutationErr := runVhostBatchMutation(operationCtx, a.Config, input.Site, domains)
	recordCtx, cancelRecord := siteRecordContext(operationCtx)
	defer cancelRecord()
	if err := mutationErr; err != nil {
		requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
		log.Printf(`{"level":"error","request_id":%q,"path":"/api/sites/deploy","site":%q,"route_count":%d,"operation_error":%q}`, requestID, input.Site, len(domains), err.Error())
		failed := make([]routeTransition, len(transitions))
		copy(failed, transitions)
		for index := range failed {
			failed[index].lastError = err.Error()
		}
		if _, persistErr := a.Routes.transitionMany(recordCtx, failed); persistErr != nil {
			log.Printf("route batch helper failed and desired-state update failed: %v", persistErr)
		}
		intent.Failed("combined web-server route activation failed")
		http.Error(w, "route batch activation failed; desired state is pending reconciliation. Inspect web-server diagnostics before retrying.", http.StatusServiceUnavailable)
		return
	}
	// Host activation is now confirmed by the helper. Keep the audit outcome
	// truthful if lock fencing or the subsequent durable transition fails.
	outcome = fmt.Sprintf("%d routes activated; durable applied state requires reconciliation", len(domains))
	if err := recordCtx.Err(); err != nil {
		http.Error(w, "route batch activation finished after its mutation lock was lost; desired state remains pending for reconciliation", http.StatusConflict)
		return
	}
	for index := range transitions {
		transitions[index].state = "applied"
		transitions[index].batchID = ""
		transitions[index].batchSize = 0
	}
	if _, err := a.Routes.transitionMany(recordCtx, transitions); err != nil {
		http.Error(w, "routes activated but durable applied state could not be recorded; reconciliation is required", http.StatusServiceUnavailable)
		return
	}
	outcome = fmt.Sprintf("%d routes activated", len(domains))
	writeJSON(w, http.StatusAccepted, map[string]any{"site": input.Site, "domains": domains, "verification": map[string]any{"desired_state": "applied", "verified_at": time.Now().UTC(), "checks": []string{"Combined web-server configuration activation succeeded", "Applied route states were persisted"}}})
}

func siteVHostConfigName(webserver, site, domain string) string {
	extension := ".conf"
	if webserver == "caddy" {
		extension = ".caddy"
	}
	return "site-" + site + "-" + strings.ReplaceAll(strings.ToLower(domain), ".", "_") + extension
}

func (a *App) siteManage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/sites/")
	if !siteVHostNamePattern.MatchString(name) {
		http.Error(w, "invalid site route", http.StatusUnprocessableEntity)
		return
	}
	path, err := safePath(a.Config.VHostRoot, name)
	if err != nil {
		http.Error(w, "invalid site route", http.StatusUnprocessableEntity)
		return
	}
	if _, err := os.Stat(path); err != nil {
		http.Error(w, "site route not found", http.StatusNotFound)
		return
	}
	desired, hasDesired := a.routeStateFor(name)
	if hasDesired {
		if _, ok := a.requireSiteAccess(w, r, desired.Site, "site route is not assigned to this account", http.StatusForbidden); !ok {
			return
		}
	} else if !a.Auth.IsAdministrator(r) {
		http.Error(w, "site route is not assigned to this account", http.StatusForbidden)
		return
	}
	var input struct {
		PreviewToken string `json:"preview_token"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "a current route deletion preview is required", http.StatusConflict)
		return
	}
	lockKeys := []string{"vhost:" + name}
	if hasDesired {
		lockKeys = append(lockKeys, desired.Site)
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLocksContext(r.Context(), lockKeys...)
	if lockErr != nil {
		http.Error(w, "route is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "route deletion cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	// The site may have changed hands while this waited for the lock.
	if hasDesired && !a.canAccessSite(r, desired.Site) {
		http.Error(w, "site route is not assigned to this account", http.StatusForbidden)
		return
	}
	if !hasDesired {
		http.Error(w, "route has no durable ownership record; deletion preview is unavailable", http.StatusConflict)
		return
	}
	currentFile, snapshotErr := a.snapshotVhost(name)
	if snapshotErr != nil {
		http.Error(w, "could not safely inspect current web-server configuration", http.StatusServiceUnavailable)
		return
	}
	currentRoute, routeExists := a.routeStateFor(name)
	if routeExists && currentRoute.BatchID != "" {
		http.Error(w, "this route belongs to a pending grouped deployment; reconcile or resolve the complete batch before deleting one member", http.StatusConflict)
		return
	}
	before := struct {
		File  vhostSnapshot `json:"vhost"`
		Route *RouteDesired `json:"route,omitempty"`
	}{File: currentFile}
	if routeExists {
		before.Route = &currentRoute
	}
	proposed := struct {
		Action    string `json:"action"`
		Name      string `json:"name"`
		WebServer string `json:"web_server"`
		VHostPath string `json:"vhost_path"`
	}{"delete", name, a.Config.WebServer, filepath.Join(a.Config.VHostRoot, name)}
	if !routeExists || !a.verifyChangePreview(input.PreviewToken, "domain.route.delete:"+name, before, proposed) {
		http.Error(w, "route changed or its preview expired; generate a new preview", http.StatusConflict)
		return
	}
	// Route removal is Class A. The intent is recorded immediately before
	// the first mutation, which differs between managed and unmanaged routes.
	var intent *SecurityAudit
	var outcome string
	beginDeletion := func() bool {
		if intent != nil {
			return true
		}
		var err error
		if intent, err = BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.deleted", name, "managed PHP vhost removal"); err != nil {
			refuseWithoutSecurityAudit(w)
			return false
		}
		return true
	}
	defer func() {
		if intent != nil {
			intent.Finish(&outcome, "route was not removed")
		}
	}()
	if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
		http.Error(w, "insufficient token scope for site deployment", http.StatusForbidden)
		return
	}
	if !beginDeletion() {
		return
	}
	recoverySnapshot, err := a.preserveVhostForRecovery(name, currentFile)
	if err != nil {
		intent.Failed("prior vhost recovery snapshot could not be created")
		http.Error(w, "could not preserve the prior vhost for recovery; route was not removed", http.StatusServiceUnavailable)
		return
	}
	if a.Routes != nil {
		if hasDesired {
			if _, ok := a.requireSiteAccess(w, r, desired.Site, "site route is not assigned to this account", http.StatusForbidden); !ok {
				return
			}
			if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
				http.Error(w, "insufficient token scope for site deployment", http.StatusForbidden)
				return
			}
			desired.State, desired.LastError = "delete-pending", ""
			if _, err := a.Routes.transition(desired.Name, desired.Site, desired.Domain, desired.State, desired.LastError); err != nil {
				http.Error(w, "could not persist route deletion state", http.StatusServiceUnavailable)
				return
			}
		}
	}
	if !a.Auth.IsAdministrator(r) && !hasDesired {
		http.Error(w, "site route is not assigned to this account", http.StatusForbidden)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, desired.Site, "site route is not assigned to this account", http.StatusForbidden); !ok {
		return
	}
	if err := runVhostMutation(operationCtx, a.Config, "delete", name); err != nil {
		requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
		log.Printf(`{"level":"error","request_id":%q,"path":"/api/sites/routes/delete","route":%q,"operation_error":%q}`, requestID, name, err.Error())
		if hasDesired {
			desired.LastError = err.Error()
			if saveErr := a.TransitionRouteState(desired); saveErr != nil {
				http.Error(w, "site route removal failed and pending state could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		http.Error(w, "site route was not removed because validation or webserver reload failed", http.StatusServiceUnavailable)
		return
	}
	outcome = "managed PHP vhost removed recovery_snapshot=" + recoverySnapshot
	recordCtx, cancelRecord := siteRecordContext(operationCtx)
	defer cancelRecord()
	if err := recordCtx.Err(); err != nil {
		if hasDesired {
			desired.LastError = err.Error()
			if saveErr := a.TransitionRouteState(desired); saveErr != nil {
				http.Error(w, "route deletion was cancelled and pending state could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		http.Error(w, "route deletion cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if hasDesired {
		if err := a.Routes.remove(name); err != nil {
			http.Error(w, "site route removed but desired-state cleanup failed", http.StatusServiceUnavailable)
			return
		}
	}
	if err := recordCtx.Err(); err != nil {
		http.Error(w, "route deletion cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": name, "recovery_snapshot": recoverySnapshot,
		"verification": map[string]any{"desired_state": "removed", "verified_at": time.Now().UTC(), "checks": []string{"Managed web-server validation/reload succeeded", "Route desired state was removed"}},
	})
}

func (a *App) siteRouteDeletePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil || !siteVHostNamePattern.MatchString(input.Name) {
		http.Error(w, "invalid site route", http.StatusUnprocessableEntity)
		return
	}
	route, ok := a.routeStateFor(input.Name)
	if !ok {
		http.Error(w, "route has no durable ownership record", http.StatusConflict)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, route.Site, "site route is not assigned to this account", http.StatusForbidden); !ok {
		return
	}
	if !a.Auth.HasRequiredCustomerScope(r, "site:deploy") && !a.Auth.IsAdministrator(r) {
		http.Error(w, "insufficient token scope for site deployment", http.StatusForbidden)
		return
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLocksContext(r.Context(), route.Site, "vhost:"+input.Name)
	if lockErr != nil {
		http.Error(w, "route is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	file, err := a.snapshotVhost(input.Name)
	if err != nil {
		http.Error(w, "could not safely inspect current web-server configuration", http.StatusServiceUnavailable)
		return
	}
	if !file.Exists {
		http.Error(w, "route configuration is missing", http.StatusConflict)
		return
	}
	current, ok := a.routeStateFor(input.Name)
	if !ok {
		http.Error(w, "route changed during preview", http.StatusConflict)
		return
	}
	before := struct {
		File  vhostSnapshot `json:"vhost"`
		Route RouteDesired  `json:"route"`
	}{file, current}
	proposed := struct {
		Action    string `json:"action"`
		Name      string `json:"name"`
		WebServer string `json:"web_server"`
		VHostPath string `json:"vhost_path"`
	}{"delete", input.Name, a.Config.WebServer, filepath.Join(a.Config.VHostRoot, input.Name)}
	preview, err := a.makeChangePreview("domain.route.delete:"+input.Name, before, proposed,
		[]string{"Remove the managed virtual-host configuration and reload the web server.", "DNS, site files, databases, and the domain registration are unchanged."},
		[]string{"A mode-0600 copy of the prior vhost is saved under STEPANEL_RECOVERY_ROOT/webserver-config before removal; restore it, validate the web server, and reload it to roll back.", "The route desired-state record is removed only after the web-server change succeeds."})
	if err != nil {
		http.Error(w, "could not create route deletion preview", http.StatusInternalServerError)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "route preview cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, preview)
}
