package stepanel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func cpmoveRoutePlanApp(t testing.TB, routes map[string]RouteDesired) *App {
	t.Helper()
	cfg := LoadConfig()
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &App{Config: cfg, Routes: &RouteStore{values: routes}}
}

// Conflict messages keep route-name order for several owners of one domain,
// and folded domain matching still finds mixed-case routes.
func TestCPMovePlanRouteConflictsAreDeterministicAndCaseInsensitive(t *testing.T) {
	routes := map[string]RouteDesired{
		"b-route": {Name: "b-route", Site: "beta", Domain: "Shop.Example.ORG"},
		"a-route": {Name: "a-route", Site: "alpha", Domain: "shop.example.org"},
		"c-route": {Name: "c-route", Site: "shop-example-org", Domain: "SHOP.example.org"},
		"d-route": {Name: "d-route", Site: "delta", Domain: "other.example.org"},
	}
	app := cpmoveRoutePlanApp(t, routes)
	plan, err := app.makeCPMoveDestinationPlan(context.Background(), cpmoveUpload{
		Size: 1, ExpandedBytes: 1, DomainInventoryStatus: "complete",
		DomainMappings: []MigrationDomainMapping{{SourceDomain: "shop.EXAMPLE.org", Kind: "addon", Status: "planned"}},
	}, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Domain shop.EXAMPLE.org is already routed to site alpha (planned destination shop-example-org).",
		"Domain shop.EXAMPLE.org is already routed to site beta (planned destination shop-example-org).",
	}
	if !reflect.DeepEqual(plan.Blockers, want) || plan.Status != "blocked" {
		t.Fatalf("blockers = %q, want %q", plan.Blockers, want)
	}
}

// Every cancellation check point returns the caller's cancellation instead
// of a ready plan, including those after inventory and during the route scan.
func TestCPMovePlanStopsOnCancellationAtEveryCheckPoint(t *testing.T) {
	routes := map[string]RouteDesired{}
	mappings := []MigrationDomainMapping{}
	for i := 0; i < 5; i++ {
		domain := fmt.Sprintf("d%d.example.org", i)
		mappings = append(mappings, MigrationDomainMapping{SourceDomain: domain, Kind: "addon", Status: "planned"})
		routes[domain] = RouteDesired{Name: domain, Site: "elsewhere", Domain: domain}
	}
	app := cpmoveRoutePlanApp(t, routes)
	upload := cpmoveUpload{Size: 1, ExpandedBytes: 1, DomainInventoryStatus: "complete", DomainMappings: mappings}
	seen := map[string]bool{}
	for budget := 0; budget < 1000; budget++ {
		ctx := &countdownContext{Context: context.Background(), remaining: budget}
		plan, err := app.makeCPMoveDestinationPlan(ctx, upload, "alice", false)
		if err == nil {
			if len(plan.Blockers) != len(mappings) {
				t.Fatalf("completed plan has %d blockers, want %d", len(plan.Blockers), len(mappings))
			}
			break
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("budget %d: error = %v, want cancellation", budget, err)
		}
		for _, stage := range []string{"plan destination sites", "check existing routes", "plan import"} {
			if strings.Contains(err.Error(), stage) {
				seen[stage] = true
			}
		}
	}
	for _, stage := range []string{"plan destination sites", "check existing routes", "plan import"} {
		if !seen[stage] {
			t.Errorf("no cancellation observed at %q", stage)
		}
	}
}

// BenchmarkCPMovePlanRouteConflicts plans 1,000 mappings against 10,000
// routes.
func BenchmarkCPMovePlanRouteConflicts(b *testing.B) {
	routes := make(map[string]RouteDesired, 10000)
	for i := 0; i < 10000; i++ {
		name := fmt.Sprintf("route-%05d", i)
		routes[name] = RouteDesired{Name: name, Site: fmt.Sprintf("site%d", i), Domain: fmt.Sprintf("r%d.example.net", i)}
	}
	mappings := make([]MigrationDomainMapping, 1000)
	for i := range mappings {
		mappings[i] = MigrationDomainMapping{SourceDomain: fmt.Sprintf("r%d.example.net", i*10), Kind: "addon", Status: "planned"}
	}
	app := cpmoveRoutePlanApp(b, routes)
	upload := cpmoveUpload{Size: 1, ExpandedBytes: 1, DomainInventoryStatus: "complete", DomainMappings: mappings}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := app.makeCPMoveDestinationPlan(context.Background(), upload, "alice", false); err != nil {
			b.Fatal(err)
		}
	}
}
