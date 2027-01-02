package stepanel

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/operations"
)

// siteStateProcess is one process's view of the per-site settings, loaded
// from the shared database at its startup, as main does.
func siteStateProcess(t *testing.T, path string) (*App, *sql.DB) {
	t.Helper()
	db, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	root := t.TempDir()
	open := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	app := &App{}
	app.Access, err = OpenSiteAccessStore(filepath.Join(root, "access.json"))
	open(err)
	app.Workers, err = OpenWorkerStore(filepath.Join(root, "workers.json"))
	open(err)
	app.Tasks, err = OpenTaskStore(filepath.Join(root, "tasks.json"))
	open(err)
	app.Environments, err = OpenEnvironmentStore(filepath.Join(root, "environment.json"), "environment-secret-at-least-32-bytes-long")
	open(err)
	app.Routes, err = OpenRouteStore(filepath.Join(root, "routes.json"))
	open(err)
	app.Domains, err = OpenDomainClaimStore(filepath.Join(root, "domains.json"))
	open(err)
	app.Redis, err = OpenRedisAllocationStore(filepath.Join(root, "redis.json"))
	open(err)
	app.PHP, err = OpenPHPProfileStore(filepath.Join(root, "php.json"))
	open(err)
	app.Composer, err = OpenComposerStore(filepath.Join(root, "composer.json"))
	open(err)
	app.DNSDesired, err = OpenDNSDesiredStore(filepath.Join(root, "dns.json"))
	open(err)
	app.Resources, err = OpenResourceStore(filepath.Join(root, "resources.json"))
	open(err)
	app.Schedules, err = openBackupSchedules(filepath.Join(root, "schedules.json"))
	open(err)
	open(bindRedisAllocations(app.Redis, db))
	open(bindPHPProfiles(app.PHP, db))
	open(bindComposerOperations(app.Composer, db))
	open(bindDNSDesired(app.DNSDesired, db))
	open(bindResourceProfiles(app.Resources, db))
	open(bindBackupSchedules(app.Schedules, db))
	open(bindSiteAccess(app.Access, db))
	open(bindWorkers(app.Workers, db))
	open(bindScheduledTasks(app.Tasks, db))
	open(bindEnvironment(app.Environments, db))
	open(bindRoutes(app.Routes, db))
	open(bindDomainClaims(app.Domains, db))
	return app, db
}

// storeSiteSettings saves one record for site in every shared store.
func storeSiteSettings(t *testing.T, app *App, site string) {
	t.Helper()
	save := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	save(app.saveSiteAccess(SiteAccess{Site: site, SFTPEnabled: true, Keys: []SSHKey{{Label: "old", PublicKey: "ssh-ed25519 AAAA old", Fingerprint: "SHA256:old"}}}))
	save(persistMapKeyChange(app.Environments.values, site, &map[string]environmentValue{"API_KEY": {Value: "old"}}, app.Environments.persistLocked))
	save(persistMapKeyChange(app.Redis.values, site, &RedisAllocation{Site: site}, app.Redis.persistLocked))
	save(persistMapKeyChange(app.Resources.values, site, &ResourceProfile{Site: site, State: "applied"}, app.Resources.persistLocked))
	save(persistMapKeyChange(app.PHP.values, site, &PHPProfile{Site: site}, app.PHP.persistLocked))
	save(persistMapKeyChange(app.Composer.latest, site, &ComposerOperation{Site: site}, app.Composer.persistLocked))
	save(persistMapKeyChange(app.Workers.values, site+"/queue", &Worker{Site: site, Name: "queue"}, app.Workers.persistLocked))
	save(persistMapKeyChange(app.Tasks.values, site+"/cron", &ScheduledTask{Site: site, Name: "cron", Runtime: "php"}, app.Tasks.persistLocked))
	save(persistMapKeyChange(app.Schedules.items, site, &BackupSchedule{Site: site, IntervalMinutes: 60, KeepLast: 1}, app.Schedules.persistLocked))
	save(persistMapKeyChange(app.DNSDesired.values, site, &DNSDesiredRecord{}, app.DNSDesired.persistLocked))
	save(app.Routes.save(routeState("site-"+site+".caddy", site, site+".example.com", "applied")))
	save(persistMapKeyChange(app.Domains.values, site+".example.com", &DomainClaim{Site: site, Domain: site + ".example.com", Tenant: "alice", State: "verified", VerifiedAt: time.Now().UTC()}, app.Domains.persistLocked))
}

// storedRecords counts each shared store's records in memory. Stores are found
// by their keyedRowState field, so a new store must be added to
// storeSiteSettings, refreshSharedState and sharedStateTables.
func storedRecords(app *App) map[string]int {
	counts := map[string]int{}
	value := reflect.ValueOf(app).Elem()
	for i := range value.NumField() {
		field := value.Field(i)
		if field.Kind() != reflect.Pointer || field.IsNil() || field.Elem().Kind() != reflect.Struct {
			continue
		}
		store := field.Elem()
		rows := store.FieldByName("rows")
		if !rows.IsValid() || !strings.Contains(rows.Type().String(), "keyedRowState[") {
			continue
		}
		for _, name := range []string{"values", "latest", "items"} {
			if records := store.FieldByName(name); records.IsValid() {
				counts[value.Type().Field(i).Name] = records.Len()
			}
		}
	}
	return counts
}

func assertRecords(t *testing.T, app *App, want int) {
	t.Helper()
	counts := storedRecords(app)
	if len(counts) != len(sharedStateTables) {
		t.Fatalf("found %d stores with a table, sharedStateTables lists %d: %v", len(counts), len(sharedStateTables), counts)
	}
	for store, count := range counts {
		if count != want {
			t.Errorf("%s holds %d records, want %d", store, count, want)
		}
	}
}

func TestSharedStateFollowsTheOtherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.db")
	panel, _ := siteStateProcess(t, path)
	worker, _ := siteStateProcess(t, path)
	storeSiteSettings(t, panel, "shop")
	if err := worker.refreshSharedState(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertRecords(t, worker, 1)
	if got := worker.Access.values["shop"]; len(got.Keys) != 1 || got.Keys[0].Label != "old" {
		t.Fatalf("worker's SSH keys = %+v", got)
	}

	// A row deleted and created again is back at revision 1.
	if err := persistMapKeyChange(panel.Access.values, "shop", nil, panel.Access.persistLocked); err != nil {
		t.Fatal(err)
	}
	if err := panel.saveSiteAccess(SiteAccess{Site: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := worker.refreshSharedState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := worker.Access.values["shop"]; len(got.Keys) != 0 {
		t.Fatalf("worker kept the keys of a replaced record: %+v", got)
	}
}

// A process must not reload a table, which can hold large task output, because
// of its own writes, but must still notice a peer's write in between.
func TestSharedStateCountsOnlyPeerWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.db")
	panel, db := siteStateProcess(t, path)
	worker, _ := siteStateProcess(t, path)
	for _, app := range []*App{panel, worker} {
		if err := app.refreshSharedState(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := panel.saveSiteAccess(SiteAccess{Site: "one"}); err != nil {
		t.Fatal(err)
	}
	durable, err := stateTableVersion(t.Context(), db, "site_access")
	if err != nil || panel.Access.rows.version != durable {
		t.Fatalf("after its own write the panel is at version %d, the table at %d, %v", panel.Access.rows.version, durable, err)
	}
	if err := worker.saveSiteAccess(SiteAccess{Site: "two"}); err != nil {
		t.Fatal(err)
	}
	if err := panel.saveSiteAccess(SiteAccess{Site: "three"}); err != nil {
		t.Fatal(err)
	}
	if err := panel.refreshSharedState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := panel.Access.values["two"]; !ok || len(panel.Access.values) != 3 {
		t.Fatalf("panel missed the worker's record: %v", panel.Access.values)
	}
}

// Settings saved in the panel after the worker started must not survive the
// site's deletion, which runs in the worker.
func TestDeletionRemovesSettingsSavedAfterTheWorkerStarted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.db")
	panel, _ := siteStateProcess(t, path)
	worker, workerDB := siteStateProcess(t, path)
	var err error
	if worker.dbLocks, err = operations.NewDBLocks(workerDB, "worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	storeSiteSettings(t, panel, "shop")
	ctx, release, err := worker.acquireSiteMutationLockContext(t.Context(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := worker.removeSiteState(ctx, AuthorizedDurableSite{site: "shop"}); err != nil {
		t.Fatal(err)
	}
	fresh, _ := siteStateProcess(t, path)
	for store, count := range storedRecords(fresh) {
		// The backup schedule goes in an earlier step; DNS records belong to
		// the zone, not the site.
		if count != 0 && !slices.Contains([]string{"Schedules", "DNSDesired"}, store) {
			t.Errorf("%s still holds the deleted site's record", store)
		}
	}
}

func TestEverySiteLockRefreshesSharedState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.db")
	panel, _ := siteStateProcess(t, path)
	for name, acquire := range map[string]func(*App) (func(), error){
		"one": func(a *App) (func(), error) {
			_, release, err := a.acquireSiteMutationLockContext(t.Context(), "shop")
			return release, err
		},
		"try": func(a *App) (func(), error) {
			_, release, err := a.tryAcquireSiteMutationLockContext(t.Context(), "shop")
			return release, err
		},
		"several": func(a *App) (func(), error) {
			_, release, err := a.acquireSiteMutationLocksContext(t.Context(), "shop", "vhost:x")
			return release, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			worker, db := siteStateProcess(t, path)
			site := "site-" + name
			if err := panel.saveSiteAccess(SiteAccess{Site: site}); err != nil {
				t.Fatal(err)
			}
			release, err := acquire(worker)
			if err != nil {
				t.Fatal(err)
			}
			release()
			if _, ok := worker.Access.values[site]; !ok {
				t.Fatal("the lock was granted on outdated settings")
			}
			// Without the change count the copies cannot be trusted.
			if _, err := db.Exec(`ALTER TABLE state_table_versions RENAME TO hidden`); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := db.Exec(`ALTER TABLE hidden RENAME TO state_table_versions`); err != nil {
					t.Fatal(err)
				}
			}()
			if release, err := acquire(worker); err == nil {
				release()
				t.Fatal("the lock was granted although the settings could not be refreshed")
			}
			if release, ok := worker.siteOperations.TryAcquire("shop"); !ok {
				t.Fatal("a refused lock stayed held")
			} else {
				release()
			}
		})
	}
}

func TestJobsAndAPIRequestsSeeThePeersChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.db")
	panel, _ := siteStateProcess(t, path)
	worker, _ := siteStateProcess(t, path)
	storeSiteSettings(t, panel, "shop")
	if _, err := worker.handleDurableJob(t.Context(), Job{Kind: "unknown"}); err == nil {
		t.Fatal("an unknown job ran")
	}
	if !worker.Domains.verifiedForTenant("shop", "shop.example.com", "alice") {
		t.Fatal("the job does not see the domain verified in the panel")
	}

	if err := worker.Routes.save(routeState("site-new.caddy", "new", "new.example.com", "applied")); err != nil {
		t.Fatal(err)
	}
	seen := 0
	handler := panel.refreshSharedStateBefore(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { seen = len(panel.Routes.list()) }))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/sites", nil))
	if seen != 2 {
		t.Fatalf("the request saw %d routes, want the worker's too", seen)
	}
}

// Releases without the refresh could leave a deleted site's settings behind.
func TestNewSiteDoesNotInheritSettingsOfItsName(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	stores, _ := siteStateProcess(t, filepath.Join(t.TempDir(), "control.db"))
	storeSiteSettings(t, stores, "shop")
	storeSiteSettings(t, stores, "other")
	schedules := f.app.Schedules
	f.app.Access, f.app.Environments, f.app.Redis, f.app.PHP = stores.Access, stores.Environments, stores.Redis, stores.PHP
	f.app.Composer, f.app.Workers, f.app.Tasks, f.app.Resources = stores.Composer, stores.Workers, stores.Tasks, stores.Resources
	schedules.items["shop"] = BackupSchedule{Site: "shop", IntervalMinutes: 60}
	if _, err := f.run(t, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, ok := schedules.items["shop"]; ok {
		t.Error("the new site inherited a backup schedule")
	}
	if !strings.Contains(f.helperCalls(t), "task-delete shop cron") {
		t.Errorf("the inherited timer was left on the host: %s", f.helperCalls(t))
	}
	for store, count := range storedRecords(f.app) {
		if want := map[string]int{"Resources": 2, "Schedules": 0}; store == "Resources" || store == "Schedules" {
			if count != want[store] {
				t.Errorf("%s holds %d records, want %d", store, count, want[store])
			}
		} else if count != 1 {
			t.Errorf("%s holds %d records, want only the other site's", store, count)
		}
	}
	// An existing site keeps its settings when its name is asked for again.
	if err := f.app.saveSiteAccess(SiteAccess{Site: "shop", SFTPEnabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.handleSiteCreation(context.Background(), Job{ID: "again", Kind: "site.create", StartedAt: time.Now().UTC(), Payload: []byte(`{"site":"shop","template":"php","actor":"admin"}`)}); err == nil {
		t.Fatal("an existing site was created again")
	}
	if _, ok := f.app.Access.values["shop"]; !ok {
		t.Fatal("a refused creation cleared an existing site's settings")
	}
}

// A store may replace its map, as a grouped route change does, so a refresh
// must read the map only under the store's lock. Run with -race.
func TestSharedStateRefreshDuringRouteChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control.db")
	panel, _ := siteStateProcess(t, path)
	worker, _ := siteStateProcess(t, path)
	done := make(chan error, 1)
	go func() {
		for range 50 {
			if err := worker.refreshSharedState(context.Background()); err != nil {
				done <- err
				return
			}
			if _, err := panel.Routes.transitionMany(context.Background(), []routeTransition{
				{name: "a.caddy", site: "shop", domain: "a.example.com", state: "applied"},
				{name: "b.caddy", site: "shop", domain: "b.example.com", state: "applied"},
			}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for range 50 {
		if err := panel.refreshSharedState(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := worker.refreshSharedState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := len(worker.Routes.list()); got != 2 {
		t.Fatalf("worker sees %d routes, want 2", got)
	}
}
