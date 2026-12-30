package stepanel

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/sitelayout"
	"modernc.org/sqlite"
)

type cpmoveSiteLookupFaultConnector struct{ dsn string }

func (c cpmoveSiteLookupFaultConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := (&sqlite.Driver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return cpmoveSiteLookupFaultConn{Conn: conn}, nil
}

func (c cpmoveSiteLookupFaultConnector) Driver() driver.Driver { return &sqlite.Driver{} }

type cpmoveSiteLookupFaultConn struct{ driver.Conn }

func (c cpmoveSiteLookupFaultConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM site_placements WHERE site = ?") {
		return nil, errors.New("injected site placement lookup failure")
	}
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return queryer.QueryContext(ctx, query, args)
}

type cpmoveInventoryWaitConnector struct {
	dsn     string
	started chan struct{}
}

func (c cpmoveInventoryWaitConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := (&sqlite.Driver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return cpmoveInventoryWaitConn{Conn: conn, started: c.started}, nil
}

func (c cpmoveInventoryWaitConnector) Driver() driver.Driver { return &sqlite.Driver{} }

type cpmoveInventoryWaitConn struct {
	driver.Conn
	started chan struct{}
}

func (c cpmoveInventoryWaitConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM site_placements ORDER BY site") {
		close(c.started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return queryer.QueryContext(ctx, query, args)
}

func TestCPMoveDestinationPlanStopsInventoryScanWhenContextIsCanceled(t *testing.T) {
	cfg := LoadConfig()
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites"), 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "control.db")
	setupDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sitelayout.AllocateAccount(setupDB, "alice"); err != nil {
		_ = setupDB.Close()
		t.Fatal(err)
	}
	if err := setupDB.Close(); err != nil {
		t.Fatal(err)
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	dsn := "file:" + absPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)"
	db := sql.OpenDB(cpmoveInventoryWaitConnector{dsn: dsn, started: started})
	t.Cleanup(func() { _ = db.Close() })
	app := &App{Config: cfg, Jobs: &Jobs{db: db}}
	upload := cpmoveUpload{Size: 1, ExpandedBytes: 1, DomainInventoryStatus: "complete", DomainMappings: []MigrationDomainMapping{
		{SourceDomain: "shop.example.org", Kind: "addon", Status: "planned"},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := app.makeCPMoveDestinationPlan(ctx, upload, "alice", false)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("destination planner did not start its placement inventory query")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled placement inventory returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("destination planner kept waiting after its context was canceled")
	}
}

func TestCPMoveDestinationPlanReportsResolvedNamesAndHonestCutover(t *testing.T) {
	cfg := LoadConfig()
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites"), 0700); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg}
	upload := cpmoveUpload{ID: "upload", Filename: "cpmove.tar.gz", Size: 1024, ExpandedBytes: 2048, DomainInventoryStatus: "complete", DomainMappings: []MigrationDomainMapping{
		{SourceDomain: "example.org", Kind: "main", Status: "planned"},
		{SourceDomain: "shop.example.org", Kind: "addon", Status: "planned"},
	}}
	plan, err := app.makeCPMoveDestinationPlan(context.Background(), upload, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "ready" || len(plan.Mappings) != 2 {
		t.Fatalf("plan=%+v", plan)
	}
	if !strings.Contains(plan.Mappings[0].Destination, "public_html") || !strings.Contains(plan.Mappings[1].Destination, "shop-example-org") {
		t.Fatalf("mapping=%+v", plan.Mappings)
	}
	if len(plan.RollbackPlan) == 0 || !strings.Contains(strings.Join(plan.RollbackPlan, " "), "DNS") {
		t.Fatalf("rollback/cutover guidance missing: %v", plan.RollbackPlan)
	}
}

func TestCPMoveDestinationPlanBlocksUnsupportedDatabaseRestore(t *testing.T) {
	cfg := LoadConfig()
	cfg.DBEngine = "postgresql"
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites"), 0700); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg}
	plan, err := app.makeCPMoveDestinationPlan(context.Background(), cpmoveUpload{Size: 1, ExpandedBytes: 1}, "alice", true)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "blocked" || len(plan.Blockers) == 0 {
		t.Fatalf("unsupported DB restore not blocked: %+v", plan)
	}
}

func TestCPMoveDestinationPlanRejectsEmptyDestinationAccount(t *testing.T) {
	app := &App{}
	if _, err := app.makeCPMoveDestinationPlan(context.Background(), cpmoveUpload{Size: 1}, "", false); err == nil {
		t.Fatal("empty destination account was accepted")
	}
}

func TestCPMoveDestinationPlanBlocksUnverifiableSiteName(t *testing.T) {
	cfg := LoadConfig()
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	sitesRoot := filepath.Join(cfg.WebRoot, "sites")
	if err := os.MkdirAll(sitesRoot, 0700); err != nil {
		t.Fatal(err)
	}
	foreignRoot := t.TempDir()
	if err := os.Symlink(foreignRoot, filepath.Join(sitesRoot, "shop-example-org")); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg}
	plan, err := app.makeCPMoveDestinationPlan(context.Background(), cpmoveUpload{
		Size: 1, ExpandedBytes: 1, DomainInventoryStatus: "complete",
		DomainMappings: []MigrationDomainMapping{{SourceDomain: "shop.example.org", Kind: "addon", Status: "planned"}},
	}, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "blocked" || len(plan.Blockers) != 1 || plan.Mappings[0].Status != "blocked" {
		t.Fatalf("unverifiable destination name was treated as free: %+v", plan)
	}
	if !strings.Contains(plan.Blockers[0], "could not verify existing site path") {
		t.Fatalf("blocker does not explain the inventory failure: %+v", plan.Blockers)
	}
}

func TestCPMoveDestinationPlanUsesWholePlacementInventory(t *testing.T) {
	cfg := LoadConfig()
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := sitelayout.AllocateAccount(db, "bob"); err != nil {
		t.Fatal(err)
	}
	if err := sitelayout.Place(db, sitelayout.Placement{Site: "shop-example-org", Account: "bob", UnixUser: "bob", Kind: sitelayout.KindAddon, Directory: "shop.example.org"}); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Jobs: &Jobs{db: db}}
	plan, err := app.makeCPMoveDestinationPlan(context.Background(), cpmoveUpload{
		Size: 1, ExpandedBytes: 1, DomainInventoryStatus: "complete",
		DomainMappings: []MigrationDomainMapping{{SourceDomain: "shop.example.org", Kind: "addon", Status: "planned"}},
	}, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "ready" || plan.Mappings[0].Destination != "site shop-example-org-2 (account alice)" {
		t.Fatalf("cross-account placement collision was not excluded from destination naming: %+v", plan)
	}
}

func TestCPMoveDestinationPlanDoesNotTreatPlacementQueryFailureAsFreeName(t *testing.T) {
	cfg := LoadConfig()
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites"), 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "control.db")
	setupDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sitelayout.AllocateAccount(setupDB, "bob"); err != nil {
		_ = setupDB.Close()
		t.Fatal(err)
	}
	if err := sitelayout.Place(setupDB, sitelayout.Placement{Site: "shop-example-org", Account: "bob", UnixUser: "bob", Kind: sitelayout.KindAddon, Directory: "shop.example.org"}); err != nil {
		_ = setupDB.Close()
		t.Fatal(err)
	}
	if err := setupDB.Close(); err != nil {
		t.Fatal(err)
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	dsn := "file:" + absPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)"
	faultDB := sql.OpenDB(cpmoveSiteLookupFaultConnector{dsn: dsn})
	t.Cleanup(func() { _ = faultDB.Close() })
	app := &App{Config: cfg, Jobs: &Jobs{db: faultDB}}
	plan, err := app.makeCPMoveDestinationPlan(context.Background(), cpmoveUpload{
		Size: 1, ExpandedBytes: 1, DomainInventoryStatus: "complete",
		DomainMappings: []MigrationDomainMapping{{SourceDomain: "shop.example.org", Kind: "addon", Status: "planned"}},
	}, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "ready" || plan.Mappings[0].Destination != "site shop-example-org-2 (account alice)" {
		t.Fatalf("site-placement query failure caused a false-free name: %+v", plan)
	}
}

func TestSiteNameForDomainCheckedPropagatesInventoryFailure(t *testing.T) {
	want := errors.New("placement database unavailable")
	name, err := siteNameForDomainChecked("shop.example.org", func(string) (bool, error) {
		return false, want
	})
	if name != "" || !errors.Is(err, want) {
		t.Fatalf("site name inventory error = %q, %v; want propagated failure", name, err)
	}
}

func TestCPMovePlanDoesNotIssueTokenForStaleInspection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.tar.gz")
	if err := os.WriteFile(path, []byte("changed archive"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{}
	response := httptest.NewRecorder()
	app.writeCPMoveDestinationPlan(context.Background(), response, cpmoveUpload{
		ID: "stale-plan", Path: path, Size: info.Size(), InspectionState: "ready",
		Inspection: &CPMoveInfo{}, FileModTimeUnixNano: info.ModTime().UnixNano() - 1,
	}, cpmovePlanRequest{UploadID: "stale-plan", User: "alice"})
	if response.Code != http.StatusConflict {
		t.Fatalf("stale inspection plan status=%d body=%s; want conflict", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "preview_token") {
		t.Fatalf("stale inspection unexpectedly received a signed plan: %s", response.Body.String())
	}
}

func TestCPMovePlanPreviewBindsDestinationState(t *testing.T) {
	app := &App{Auth: Auth{Secret: strings.Repeat("k", 32)}}
	upload := cpmoveUpload{ID: "abc", SHA256: strings.Repeat("a", 64), Size: 10}
	plan := cpmoveDestinationPlan{Status: "ready", TargetAccount: "alice", Mappings: []MigrationDomainMapping{{SourceDomain: "example.test", Destination: "account alice / public_html"}}}
	before := cpmovePlanPreviewState(upload, plan)
	proposed := map[string]any{"user": "alice", "restore_databases": false}
	preview, err := app.makeChangePreview("cpmove.import:abc", before, proposed, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !app.verifyChangePreview(preview.PreviewToken, "cpmove.import:abc", before, proposed) {
		t.Fatal("fresh destination plan token rejected")
	}
	plan.Mappings[0].Destination = "site example-test (account alice)"
	if app.verifyChangePreview(preview.PreviewToken, "cpmove.import:abc", cpmovePlanPreviewState(upload, plan), proposed) {
		t.Fatal("changed destination mapping accepted with stale token")
	}
}

func TestCPMoveDestinationPlanAdmitsReimportOfExistingAccountDomains(t *testing.T) {
	cfg := LoadConfig()
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := sitelayout.AllocateAccount(db, "alice"); err != nil {
		t.Fatal(err)
	}
	for _, placement := range []sitelayout.Placement{
		{Site: "alice", Account: "alice", UnixUser: "alice", Kind: sitelayout.KindMain, Directory: sitelayout.MainDirectory},
		{Site: "shop-example-org", Account: "alice", UnixUser: "alice", Kind: sitelayout.KindAddon, Directory: "shop.example.org"},
	} {
		if err := sitelayout.Place(db, placement); err != nil {
			t.Fatal(err)
		}
	}
	routes := &RouteStore{values: map[string]RouteDesired{
		"main": {Name: "main", Site: "alice", Domain: "example.org", State: "applied"},
		"shop": {Name: "shop", Site: "shop-example-org", Domain: "shop.example.org", State: "applied"},
	}}
	app := &App{Config: cfg, Jobs: &Jobs{db: db}, Routes: routes}
	upload := cpmoveUpload{ID: "upload", Size: 1024, ExpandedBytes: 2048, DomainInventoryStatus: "complete", DomainMappings: []MigrationDomainMapping{
		{SourceDomain: "example.org", Kind: "main", Status: "planned"},
		{SourceDomain: "shop.example.org", Kind: "addon", Status: "planned"},
	}}
	plan, err := app.makeCPMoveDestinationPlan(context.Background(), upload, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "ready" {
		t.Fatalf("re-import into the same account was blocked: %+v", plan.Blockers)
	}
	if plan.Mappings[1].Status != "warning" || !strings.Contains(plan.Mappings[1].Destination, "shop-example-org") {
		t.Fatalf("existing addon placement not reported as left unchanged: %+v", plan.Mappings[1])
	}

	routes.values["shop"] = RouteDesired{Name: "shop", Site: "someone-else", Domain: "shop.example.org", State: "applied"}
	plan, err = app.makeCPMoveDestinationPlan(context.Background(), upload, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "blocked" || len(plan.Blockers) != 1 || !strings.Contains(plan.Blockers[0], "someone-else") {
		t.Fatalf("route to a different site was not blocked: %+v", plan)
	}
}

func TestApprovedCPMovePlanMustNotChangeBeforeExecution(t *testing.T) {
	cfg := LoadConfig()
	cfg.MinFreeBytes = 1
	cfg.ImportRoot = t.TempDir()
	cfg.WebRoot = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.WebRoot, "sites"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := sitelayout.AllocateAccount(db, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := sitelayout.Place(db, sitelayout.Placement{Site: "alice", Account: "alice", UnixUser: "alice", Kind: sitelayout.KindMain, Directory: sitelayout.MainDirectory}); err != nil {
		t.Fatal(err)
	}
	app := &App{Config: cfg, Jobs: &Jobs{db: db}}
	upload := cpmoveUpload{ID: "upload", Size: 1024, ExpandedBytes: 2048, DomainInventoryStatus: "complete", DomainMappings: []MigrationDomainMapping{
		{SourceDomain: "example.org", Kind: "main", Status: "planned"},
		{SourceDomain: "shop.example.org", Kind: "addon", Status: "planned"},
	}}
	approved, err := app.makeCPMoveDestinationPlan(context.Background(), upload, "alice", false)
	if err != nil || approved.Status != "ready" {
		t.Fatalf("approved plan = %+v, %v", approved, err)
	}
	request := durableCPMoveRequest{User: "alice", PlanDigest: cpmovePlanDigest(approved)}
	if err := app.revalidateApprovedCPMovePlan(context.Background(), upload, request); err != nil {
		t.Fatalf("unchanged plan refused: %v", err)
	}
	if err := app.revalidateApprovedCPMovePlan(context.Background(), upload, durableCPMoveRequest{User: "alice"}); err == nil || !isNonRetryableJobError(err) {
		t.Fatalf("job without an approved plan digest = %v, want a non-retryable refusal", err)
	}
	if err := app.revalidateApprovedCPMovePlan(context.Background(), upload, durableCPMoveRequest{User: "alice", RestoreDBs: true, PlanDigest: request.PlanDigest}); err == nil {
		t.Fatal("a different database choice matched the approved plan")
	}

	// Another operation places the approved domain in a different site
	// before the worker runs: the destination changed, so the job must stop
	// for a fresh review instead of silently leaving the domain alone.
	if err := sitelayout.Place(db, sitelayout.Placement{Site: "storefront", Account: "alice", UnixUser: "alice", Kind: sitelayout.KindAddon, Directory: "shop.example.org"}); err != nil {
		t.Fatal(err)
	}
	err = app.revalidateApprovedCPMovePlan(context.Background(), upload, request)
	if err == nil || !isNonRetryableJobError(err) || !strings.Contains(err.Error(), "changed after it was approved") {
		t.Fatalf("changed destination = %v, want a non-retryable plan-changed refusal", err)
	}
}

func TestCPMovePlanDigestToleratesThisJobsOwnRetry(t *testing.T) {
	// The first attempt created shop-example-org; on retry the planner
	// reports the same destination as already served, which is not a change.
	planned := cpmoveDestinationPlan{TargetAccount: "alice", Mappings: []MigrationDomainMapping{
		{SourceDomain: "Shop.example.org", Kind: "addon", Destination: "site shop-example-org (account alice)", Status: "planned"},
		{SourceDomain: "example.org", Kind: "main", Destination: "account alice / public_html", Status: "planned"},
	}}
	retried := cpmoveDestinationPlan{TargetAccount: "alice", Mappings: []MigrationDomainMapping{
		{SourceDomain: "example.org", Kind: "main", Destination: "account alice / public_html", Status: "planned"},
		{SourceDomain: "shop.example.org", Kind: "addon", Destination: "site shop-example-org (account alice)", Status: "warning", Details: "Already served"},
	}}
	if cpmovePlanDigest(planned) != cpmovePlanDigest(retried) {
		t.Fatal("the same destinations produced different plan digests")
	}
	renamed := retried
	renamed.Mappings = append([]MigrationDomainMapping(nil), retried.Mappings...)
	renamed.Mappings[1].Destination = "site shop-example-org-2 (account alice)"
	if cpmovePlanDigest(planned) == cpmovePlanDigest(renamed) {
		t.Fatal("a renamed destination site kept the approved digest")
	}
}
