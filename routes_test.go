package stepanel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/operations"
)

func TestRouteFileMissingDistinguishesInspectionFailure(t *testing.T) {
	root := t.TempDir()
	missing, err := routeFileMissing(filepath.Join(root, "missing.conf"))
	if err != nil || !missing {
		t.Fatalf("missing route file = %t, %v; want absent without error", missing, err)
	}
	existingPath := filepath.Join(root, "existing.conf")
	if err := os.WriteFile(existingPath, []byte("route"), 0600); err != nil {
		t.Fatal(err)
	}
	missing, err = routeFileMissing(existingPath)
	if err != nil || missing {
		t.Fatalf("existing route file = %t, %v; want present without error", missing, err)
	}
	parentFile := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(parentFile, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	missing, err = routeFileMissing(filepath.Join(parentFile, "route.conf"))
	if err == nil || missing {
		t.Fatalf("uninspectable route path = %t, %v; want an inspection error", missing, err)
	}
}

func TestRouteReconcileLockFailureDoesNotPersistSnapshotDiagnostics(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "control-plane.db")
	busyDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer busyDB.Close()
	reconcileDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reconcileDB.Close()
	busyLocks, err := operations.NewDBLocks(busyDB, "route-mutation", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	reconcileLocks, err := operations.NewDBLocks(reconcileDB, "route-reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenRouteStore(filepath.Join(root, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "pending")
	if err := store.save(route); err != nil {
		t.Fatal(err)
	}
	busyApp := &App{dbLocks: busyLocks}
	_, releaseBusy, err := busyApp.acquireSiteMutationLocksContext(context.Background(), route.Site, "vhost:"+route.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseBusy()

	reconcileApp := &App{Config: Config{VHostRoot: filepath.Join(root, "vhosts")}, Routes: store, dbLocks: reconcileLocks}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	_, failures := reconcileApp.reconcileRoutes(ctx)
	if _, ok := failures[route.Name]; !ok {
		t.Fatalf("reconciliation failures = %#v, want lock failure for %s", failures, route.Name)
	}
	got, ok := store.get(route.Name)
	if !ok || got.State != "pending" || got.LastError != "" {
		t.Fatalf("failed lock acquisition persisted the stale route snapshot: %+v, present=%t", got, ok)
	}
}

func TestRouteBatchReconciliationRetainsGroupedSemanticsAfterRestart(t *testing.T) {
	for _, batchSize := range []int{2, 32} {
		t.Run(fmt.Sprintf("members_%d", batchSize), func(t *testing.T) {
			root := t.TempDir()
			callsPath := filepath.Join(root, "calls")
			domainsPath := filepath.Join(root, "domains")
			helper := filepath.Join(root, "vhostctl")
			script := "#!/usr/bin/env bash\nset -eu\nprintf '%s:%s\\n' \"$1\" \"$2\" >> \"$STEPANEL_TEST_CALLS\"\ncat > \"$STEPANEL_TEST_DOMAINS\"\n[[ $1 != verify-batch ]] || exit 1\nexit 1\n"
			if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("STEPANEL_TEST_CALLS", callsPath)
			t.Setenv("STEPANEL_TEST_DOMAINS", domainsPath)
			statePath := filepath.Join(root, "routes.json")
			store, err := OpenRouteStore(statePath)
			if err != nil {
				t.Fatal(err)
			}
			batchID := "batch-recovery-test"
			transitions := make([]routeTransition, batchSize)
			for index := range transitions {
				domain := fmt.Sprintf("route-%02d.example.test", index)
				name := siteVHostConfigName("caddy", "demo", domain)
				transitions[index] = routeTransition{name: name, site: "demo", domain: domain, state: "pending", lastError: "initial grouped activation failed", batchID: batchID, batchSize: batchSize}
			}
			if _, err := store.transitionMany(context.Background(), transitions); err != nil {
				t.Fatal(err)
			}
			// Reopen the file store to prove batch identity survives a daemon restart.
			store, err = OpenRouteStore(statePath)
			if err != nil {
				t.Fatal(err)
			}
			app := &App{Config: Config{VHostRoot: filepath.Join(root, "routes"), VHostCtl: helper, WebServer: "caddy"}, Routes: store}
			_, failures := app.reconcileRoutes(context.Background())
			if len(failures) != batchSize {
				t.Fatalf("failed members = %d, want all %d members retained in the failed group", len(failures), batchSize)
			}
			calls, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(calls); got != "verify-batch:demo\napply-batch:demo\n" {
				t.Fatalf("reconciliation split or duplicated the route batch: helper calls %q", got)
			}
			input, err := os.ReadFile(domainsPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(strings.Fields(string(input))); got != batchSize {
				t.Fatalf("reconciliation passed %d domains to grouped activation, want %d", got, batchSize)
			}
			for _, transition := range transitions {
				route, ok := store.get(transition.name)
				if !ok || route.BatchID != batchID || route.BatchSize != batchSize || route.State != "pending" {
					t.Fatalf("failed grouped route lost recovery identity: %+v, present=%t", route, ok)
				}
			}
			store, err = OpenRouteStore(statePath)
			if err != nil {
				t.Fatal(err)
			}
			app.Routes = store
			_, secondFailures := app.reconcileRoutes(context.Background())
			if len(secondFailures) != batchSize {
				t.Fatalf("second grouped recovery failures = %d, want %d", len(secondFailures), batchSize)
			}
			calls, err = os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(calls); got != "verify-batch:demo\napply-batch:demo\nverify-batch:demo\napply-batch:demo\n" {
				t.Fatalf("restarted reconciliation split the route batch: helper calls %q", got)
			}
		})
	}
}

func TestRouteBatchReconciliationRejectsChangedMemberSet(t *testing.T) {
	root := t.TempDir()
	store, err := OpenRouteStore(filepath.Join(root, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := routeTransition{name: "site-demo-one_example_test.caddy", site: "demo", domain: "one.example.test", state: "pending", batchID: "batch-changed", batchSize: 2}
	second := routeTransition{name: "site-demo-two_example_test.caddy", site: "demo", domain: "two.example.test", state: "pending", batchID: "batch-changed", batchSize: 2}
	if _, err := store.transitionMany(context.Background(), []routeTransition{first, second}); err != nil {
		t.Fatal(err)
	}
	// A separate desired-state operation detached one member after the batch
	// journal was written. Ordinary recovery must leave the remaining member
	// pending for review rather than applying it alone.
	if _, err := store.transition(first.name, first.site, first.domain, "pending", "operator changed member state"); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{VHostRoot: filepath.Join(root, "routes"), WebServer: "caddy"}, Routes: store}
	_, failures := app.reconcileRoutes(context.Background())
	if _, ok := failures[second.name]; !ok {
		t.Fatalf("changed batch member set was not reported: %#v", failures)
	}
	if route, _ := store.get(second.name); route.BatchID != first.batchID || route.State != "pending" {
		t.Fatalf("remaining grouped member changed during failed recovery: %#v", route)
	}
}

func TestRouteBatchReconciliationCompletesWholeGroup(t *testing.T) {
	root := t.TempDir()
	callsPath := filepath.Join(root, "calls")
	domainsPath := filepath.Join(root, "domains")
	helper := filepath.Join(root, "vhostctl")
	script := "#!/usr/bin/env bash\nset -eu\nprintf '%s:%s\\n' \"$1\" \"$2\" >> \"$STEPANEL_TEST_CALLS\"\ncat > \"$STEPANEL_TEST_DOMAINS\"\n[[ $1 != verify-batch ]] || exit 1\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEPANEL_TEST_CALLS", callsPath)
	t.Setenv("STEPANEL_TEST_DOMAINS", domainsPath)
	statePath := filepath.Join(root, "routes.json")
	store, err := OpenRouteStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	const batchID = "batch-recovery-success"
	domains := []string{"one.example.test", "two.example.test", "three.example.test"}
	transitions := make([]routeTransition, len(domains))
	for index, domain := range domains {
		transitions[index] = routeTransition{
			name: siteVHostConfigName("caddy", "demo", domain), site: "demo", domain: domain,
			state: "pending", lastError: "prior grouped activation failed", batchID: batchID, batchSize: len(domains),
		}
	}
	if _, err := store.transitionMany(context.Background(), transitions); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{VHostRoot: filepath.Join(root, "routes"), VHostCtl: helper, WebServer: "caddy"}, Routes: store}
	reconciled, failures := app.reconcileRoutes(context.Background())
	if len(failures) != 0 || len(reconciled) != len(domains) {
		t.Fatalf("group recovery reconciled=%v failures=%v", reconciled, failures)
	}
	if calls, err := os.ReadFile(callsPath); err != nil || string(calls) != "verify-batch:demo\napply-batch:demo\n" {
		t.Fatalf("group activation calls=%q err=%v", calls, err)
	}
	if input, err := os.ReadFile(domainsPath); err != nil || len(strings.Fields(string(input))) != len(domains) {
		t.Fatalf("group activation domains=%q err=%v", input, err)
	}
	for _, transition := range transitions {
		route, ok := store.get(transition.name)
		if !ok || route.State != "applied" || route.BatchID != "" || route.BatchSize != 0 {
			t.Fatalf("recovered route did not finalize grouped state: %+v present=%t", route, ok)
		}
	}
}

func TestRouteBatchReconciliationFinalizesAlreadyActiveGroupWithoutReapplying(t *testing.T) {
	root := t.TempDir()
	callsPath := filepath.Join(root, "calls")
	domainsPath := filepath.Join(root, "domains")
	helper := filepath.Join(root, "vhostctl")
	script := "#!/usr/bin/env bash\nset -eu\nprintf '%s:%s\\n' \"$1\" \"$2\" >> \"$STEPANEL_TEST_CALLS\"\ncat > \"$STEPANEL_TEST_DOMAINS\"\n[[ $1 == verify-batch ]] || { echo 'activation must not be repeated' >&2; exit 9; }\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEPANEL_TEST_CALLS", callsPath)
	t.Setenv("STEPANEL_TEST_DOMAINS", domainsPath)
	store, err := OpenRouteStore(filepath.Join(root, "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	const batchID = "batch-activation-persist-failure"
	domains := []string{"one.example.test", "two.example.test"}
	transitions := make([]routeTransition, len(domains))
	for index, domain := range domains {
		transitions[index] = routeTransition{name: siteVHostConfigName("caddy", "demo", domain), site: "demo", domain: domain, state: "pending", lastError: "host activated; durable commit was interrupted", batchID: batchID, batchSize: len(domains)}
	}
	if _, err := store.transitionMany(context.Background(), transitions); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: Config{VHostRoot: filepath.Join(root, "routes"), VHostCtl: helper, WebServer: "caddy"}, Routes: store}
	reconciled, failures := app.reconcileRoutes(context.Background())
	if len(failures) != 0 || len(reconciled) != len(domains) {
		t.Fatalf("reconciliation = %v, failures = %v", reconciled, failures)
	}
	if calls, err := os.ReadFile(callsPath); err != nil || string(calls) != "verify-batch:demo\n" {
		t.Fatalf("helper calls = %q, err=%v; want read-only verification without reactivation", calls, err)
	}
	if input, err := os.ReadFile(domainsPath); err != nil || len(strings.Fields(string(input))) != len(domains) {
		t.Fatalf("verified domains = %q, err=%v", input, err)
	}
	for _, transition := range transitions {
		route, ok := store.get(transition.name)
		if !ok || route.State != "applied" || route.BatchID != "" || route.BatchSize != 0 {
			t.Fatalf("already active route was not finalized: %+v present=%t", route, ok)
		}
	}
}

func BenchmarkRouteStateLookup(b *testing.B) {
	for _, count := range []int{100, 1_000, 10_000} {
		b.Run(fmt.Sprintf("routes_%d/direct_get", count), func(b *testing.B) {
			store := benchmarkRouteStore(b, count)
			app := &App{Routes: store}
			name := fmt.Sprintf("site-demo-route-%05d_example_com.caddy", count-1)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, ok := app.routeStateFor(name); !ok {
					b.Fatal("route not found")
				}
			}
		})
		b.Run(fmt.Sprintf("routes_%d/direct_get_parallel", count), func(b *testing.B) {
			store := benchmarkRouteStore(b, count)
			name := fmt.Sprintf("site-demo-route-%05d_example_com.caddy", count-1)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if _, ok := store.get(name); !ok {
						b.Error("route not found")
						return
					}
				}
			})
		})
		b.Run(fmt.Sprintf("routes_%d/list_scan_baseline", count), func(b *testing.B) {
			store := benchmarkRouteStore(b, count)
			name := fmt.Sprintf("site-demo-route-%05d_example_com.caddy", count-1)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				found := false
				for _, route := range store.list() {
					if route.Name == name {
						found = true
						break
					}
				}
				if !found {
					b.Fatal("route not found")
				}
			}
		})
	}
}

// BenchmarkRouteBatchStateChecks isolates the store lookups performed while
// validating a 32-domain deployment. Incoming domains are absent from the
// store, matching the normal batch-create path. The list-scan baseline retains
// the old full-store-copy cost for comparison with the keyed lookup path.
func BenchmarkRouteBatchStateChecks(b *testing.B) {
	const batchSize = 32
	for _, count := range []int{100, 1_000, 10_000} {
		b.Run(fmt.Sprintf("routes_%d/direct_get", count), func(b *testing.B) {
			store := benchmarkRouteStore(b, count)
			app := &App{Routes: store}
			names := make([]string, batchSize)
			for i := range names {
				names[i] = fmt.Sprintf("site-demo-incoming-%02d_example_net.caddy", i)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, name := range names {
					if _, exists := app.routeStateFor(name); exists {
						b.Fatal("incoming route unexpectedly exists")
					}
				}
			}
		})
		b.Run(fmt.Sprintf("routes_%d/list_scan_baseline", count), func(b *testing.B) {
			store := benchmarkRouteStore(b, count)
			names := make([]string, batchSize)
			for i := range names {
				names[i] = fmt.Sprintf("site-demo-incoming-%02d_example_net.caddy", i)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, name := range names {
					for _, route := range store.list() {
						if route.Name == name {
							b.Fatal("incoming route unexpectedly exists")
						}
					}
				}
			}
		})
	}
}

func benchmarkRouteStore(b *testing.B, count int) *RouteStore {
	b.Helper()
	values := make(map[string]RouteDesired, count)
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("site-demo-route-%05d_example_com.caddy", i)
		values[name] = RouteDesired{Name: name, Site: "demo", Domain: fmt.Sprintf("route-%05d.example.com", i), State: "applied"}
	}
	return &RouteStore{values: values}
}

func TestRouteStoreTransitionManyPersistsBatchTogether(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routes.json")
	store, err := OpenRouteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	transitions := []routeTransition{
		{name: "site-demo-one_example_com.caddy", site: "demo", domain: "one.example.com", state: "pending", batchID: "batch-test-1", batchSize: 2},
		{name: "site-demo-two_example_com.caddy", site: "demo", domain: "two.example.com", state: "pending", batchID: "batch-test-1", batchSize: 2},
	}
	got, err := store.transitionMany(context.Background(), transitions)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(transitions) {
		t.Fatalf("transition result count = %d, want %d", len(got), len(transitions))
	}
	reopened, err := OpenRouteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, transition := range transitions {
		route, ok := reopened.get(transition.name)
		if !ok || route.State != "pending" || route.Site != "demo" || route.Domain != transition.domain || route.BatchID != "batch-test-1" || route.BatchSize != 2 {
			t.Fatalf("persisted route %q = %#v, present=%t", transition.name, route, ok)
		}
	}
	applied := []routeTransition{
		{name: transitions[0].name, site: "demo", domain: "one.example.com", state: "applied"},
		{name: transitions[1].name, site: "demo", domain: "two.example.com", state: "applied"},
	}
	if _, err := reopened.transitionMany(context.Background(), applied); err != nil {
		t.Fatal(err)
	}
	for _, transition := range applied {
		route, _ := reopened.get(transition.name)
		if route.State != "applied" || route.BatchID != "" || route.BatchSize != 0 {
			t.Fatalf("completed route batch metadata was retained: %#v", route)
		}
	}
	if _, err := store.transitionMany(context.Background(), []routeTransition{transitions[0], transitions[0]}); err == nil {
		t.Fatal("duplicate route transition was accepted")
	}
}

func TestRouteStoreTransitionManyDoesNotPartiallyApplyAfterPersistenceFailure(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(parent, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	first := routeState("site-demo-one_example_com.caddy", "demo", "one.example.com", "pending")
	second := routeState("site-demo-two_example_com.caddy", "demo", "two.example.com", "pending")
	store := &RouteStore{path: filepath.Join(parent, "routes.json"), values: map[string]RouteDesired{first.Name: first, second.Name: second}}
	_, err := store.transitionMany(context.Background(), []routeTransition{
		{name: first.Name, site: first.Site, domain: first.Domain, state: "applied"},
		{name: second.Name, site: second.Site, domain: second.Domain, state: "applied"},
	})
	if err == nil {
		t.Fatal("transition batch unexpectedly persisted")
	}
	if store.values[first.Name].State != "pending" || store.values[second.Name].State != "pending" {
		t.Fatalf("failed transition partially changed in-memory state: %#v", store.values)
	}
}

func TestRouteStoreTransitionManyRollsBackDatabaseBatchOnRevisionConflict(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "control-plane.db")
	panelDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer panelDB.Close()
	workerDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer workerDB.Close()
	panel := &RouteStore{values: map[string]RouteDesired{}}
	worker := &RouteStore{values: map[string]RouteDesired{}}
	if err := bindRoutes(panel, panelDB); err != nil {
		t.Fatal(err)
	}
	first := routeTestValue("site-demo-one_example_com.caddy", "demo", "one.example.com", "pending")
	second := routeTestValue("site-demo-two_example_com.caddy", "demo", "two.example.com", "pending")
	if _, err := panel.transitionMany(context.Background(), []routeTransition{
		{name: first.Name, site: first.Site, domain: first.Domain, state: first.State},
		{name: second.Name, site: second.Site, domain: second.Domain, state: second.State},
	}); err != nil {
		t.Fatal(err)
	}
	if err := bindRoutes(worker, workerDB); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.transition(first.Name, first.Site, first.Domain, "delete-pending", "operator requested deletion"); err != nil {
		t.Fatal(err)
	}
	_, err = panel.transitionMany(context.Background(), []routeTransition{
		{name: first.Name, site: first.Site, domain: first.Domain, state: "applied"},
		{name: second.Name, site: second.Site, domain: second.Domain, state: "applied"},
	})
	if !errors.Is(err, errControlPlaneStateRefreshed) {
		t.Fatalf("batch write conflict = %v, want refreshed-state conflict", err)
	}
	if panel.values[first.Name].State != "delete-pending" || panel.values[second.Name].State != "pending" {
		t.Fatalf("revision conflict exposed a partial batch: %#v", panel.values)
	}
}

func TestRouteConfirmationInvalidationReappliesOnPeerSnapshotAfterConflict(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "control-plane.db")
	panelDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer panelDB.Close()
	workerDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer workerDB.Close()
	panel := &RouteStore{values: map[string]RouteDesired{}}
	worker := &RouteStore{values: map[string]RouteDesired{}}
	if err := bindRoutes(panel, panelDB); err != nil {
		t.Fatal(err)
	}
	route := routeTestValue("site-demo-example_com.caddy", "demo", "example.com", "applied")
	route.VisitorAccessVerifiedAt = time.Now().UTC().Add(-time.Hour)
	route.VisitorAccessEvidence = "previously-confirmed"
	if err := panel.save(route); err != nil {
		t.Fatal(err)
	}
	if err := bindRoutes(worker, workerDB); err != nil {
		t.Fatal(err)
	}
	// A peer refreshes the row after panel loaded its revision. The stale
	// panel invalidation must reload and apply to the peer's latest settings.
	if _, err := worker.updateSettings(route.Name, route.Site, route.Domain, func(current *RouteDesired) error {
		current.NetworkMode = domainNetworkProxy
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count, err := panel.invalidateVisitorConfirmations(); err != nil || count != 1 {
		t.Fatalf("invalidate confirmations = %d, %v; want one refreshed row", count, err)
	}
	if got := panel.values[route.Name]; got.NetworkMode != domainNetworkProxy || !got.VisitorAccessVerifiedAt.IsZero() || got.VisitorAccessEvidence != "" {
		t.Fatalf("panel did not preserve peer settings and clear stale confirmation: %#v", got)
	}
	reopened := &RouteStore{values: map[string]RouteDesired{}}
	if err := bindRoutes(reopened, panelDB); err != nil {
		t.Fatal(err)
	}
	if got := reopened.values[route.Name]; got.NetworkMode != domainNetworkProxy || !got.VisitorAccessVerifiedAt.IsZero() || got.VisitorAccessEvidence != "" {
		t.Fatalf("durable row lost peer settings or retained confirmation: %#v", got)
	}
}

func TestRouteStorePersistsDesiredLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routes.json")
	store, err := OpenRouteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "pending")
	if err := store.save(route); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRouteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	items := reopened.list()
	if len(items) != 1 || items[0].State != "pending" || items[0].Site != "demo" {
		t.Fatalf("reopened routes = %#v", items)
	}
	items[0].State = "applied"
	if err := reopened.save(items[0]); err != nil {
		t.Fatal(err)
	}
	if err := reopened.removeSite(AuthorizedSite{site: "demo"}); err != nil {
		t.Fatal(err)
	}
	if len(reopened.list()) != 0 {
		t.Fatal("site route remained after site removal")
	}
}

func TestRouteStorePersistsDomainNetworkModeAndVisitorAttestation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routes.json")
	store, err := OpenRouteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	route.NetworkMode = domainNetworkProxy
	route.VisitorAccessVerifiedAt = time.Date(2026, 12, 8, 18, 30, 0, 0, time.UTC)
	if err := store.save(route); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRouteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.list()
	if len(got) != 1 || got[0].NetworkMode != domainNetworkProxy || !got[0].VisitorAccessVerifiedAt.Equal(route.VisitorAccessVerifiedAt) {
		t.Fatalf("reopened domain access settings = %#v", got)
	}
}

func TestRouteLifecycleTransitionsKeepCustomerNetworkSettings(t *testing.T) {
	store, err := OpenRouteStore(filepath.Join(t.TempDir(), "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	verified := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	route.NetworkMode, route.VisitorAccessVerifiedAt, route.VisitorAccessEvidence = domainNetworkNAT, verified, "evidence"
	if err := store.save(route); err != nil {
		t.Fatal(err)
	}
	// Re-applying a published route keeps both the setting and the evidence.
	got, err := store.transition(route.Name, "demo", "EXAMPLE.com", "applied", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.NetworkMode != domainNetworkNAT || !got.VisitorAccessVerifiedAt.Equal(verified) || got.VisitorAccessEvidence != "evidence" {
		t.Fatalf("applied re-application lost customer settings: %+v", got)
	}
	// A pending or failed publication keeps the network mode but withdraws
	// the visitor confirmation; republishing does not bring it back.
	for _, step := range []struct{ state, lastError string }{{"pending", ""}, {"pending", "reload failed"}, {"applied", ""}} {
		got, err := store.transition(route.Name, "demo", "example.com", step.state, step.lastError)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != step.state || got.LastError != step.lastError || got.NetworkMode != domainNetworkNAT {
			t.Fatalf("transition to %s lost the network mode: %+v", step.state, got)
		}
		if !got.VisitorAccessVerifiedAt.IsZero() || got.VisitorAccessEvidence != "" {
			t.Fatalf("transition to %s kept a visitor confirmation: %+v", step.state, got)
		}
	}
	// A route record reused for another site is a routing change and starts fresh.
	got, err = store.transition(route.Name, "other", "example.com", "pending", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.NetworkMode != domainNetworkDirect || !got.VisitorAccessVerifiedAt.IsZero() {
		t.Fatalf("route for a different site inherited settings: %+v", got)
	}
}

func TestRouteSettingsUpdateDoesNotOverwriteLifecycleState(t *testing.T) {
	store, err := OpenRouteStore(filepath.Join(t.TempDir(), "routes.json"))
	if err != nil {
		t.Fatal(err)
	}
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	if err := store.save(route); err != nil {
		t.Fatal(err)
	}
	if _, err := store.transition(route.Name, "demo", "example.com", "pending", "reload failed"); err != nil {
		t.Fatal(err)
	}
	got, err := store.updateSettings(route.Name, "demo", "example.com", func(r *RouteDesired) error {
		r.NetworkMode = domainNetworkProxy
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "pending" || got.LastError != "reload failed" || got.NetworkMode != domainNetworkProxy {
		t.Fatalf("settings update clobbered lifecycle state: %+v", got)
	}
	if _, err := store.updateSettings(route.Name, "other", "example.com", func(*RouteDesired) error { return nil }); err != errRouteNotConnected {
		t.Fatalf("settings update for another site err = %v", err)
	}
}
