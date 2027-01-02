package stepanel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

func TestResourceProfileApplyRequiresFreshPreview(t *testing.T) {
	profile := ResourceProfile{Site: "demo", CPUPercent: 100, CPUWeight: 100, MemoryHighMB: 460, MemoryMB: 512, IOWeight: 100, TasksMax: 128, PHPWorkers: 8, DiskMB: 10240, Inodes: 200000, State: "applied", FilesystemQuotaState: "enforced"}
	store := &ResourceStore{values: map[string]ResourceProfile{"demo": profile}}
	app := &App{Auth: Auth{Username: "admin", Secret: "resource-preview-secret-at-least-32-bytes"}, Resources: store, Config: Config{WebRoot: siteWebRoot(t, "demo")}}
	request := func(method string, token string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{"cpu_percent": 100, "memory_mb": 512, "tasks_max": 128, "php_workers": 10, "disk_mb": 10240, "inodes": 200000, "preview_token": token})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/api/sites/resources/demo", bytes.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, "admin"))
		response := httptest.NewRecorder()
		app.siteResources(response, req)
		return response
	}
	if response := request(http.MethodPut, ""); response.Code != http.StatusConflict {
		t.Fatalf("unpreviewed resource update status=%d body=%s", response.Code, response.Body.String())
	}
	previewResponse := request(http.MethodPost, "")
	if previewResponse.Code != http.StatusOK {
		t.Fatalf("resource preview status=%d body=%s", previewResponse.Code, previewResponse.Body.String())
	}
	var preview ChangePreview
	if err := json.Unmarshal(previewResponse.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.PreviewToken == "" || len(preview.Effects) < 4 || !strings.Contains(strings.Join(preview.Effects, " "), "8 → 10") {
		t.Fatalf("preview lacks token or resource impact: %#v", preview)
	}
	changed := profile
	changed.PHPWorkers = 7
	store.values["demo"] = changed
	if response := request(http.MethodPut, preview.PreviewToken); response.Code != http.StatusConflict {
		t.Fatalf("stale resource preview status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestCustomerResourceResponseRedactsHostMemoryAndPreservesAdminCache(t *testing.T) {
	app := &App{
		Auth:      Auth{Username: "admin"},
		Accounts:  newMemoryAccountStore(map[string]HostingAccount{"customer": {Username: "customer", Sites: []string{"demo"}}}),
		Resources: &ResourceStore{values: map[string]ResourceProfile{}},
		fpmStatusCache: map[string]fpmStatusCacheEntry{"demo": {
			status: rootbroker.FPMStatus{
				Available:  true,
				HostMemory: &rootbroker.FPMHostMemory{AvailableBytes: 8 << 30},
				Pools: []rootbroker.FPMStatusPool{{PHPVersion: "8.3", State: "available", MaxChildren: 8,
					WorkerMemory: &rootbroker.FPMWorkerMemory{SampledWorkers: 4, P95RSSBytes: 64 << 20, EstimatedWorkerCeiling: 42, WorkerCeilingBasis: "host-secret-capacity-basis"}}},
				PerformanceGuidance: []rootbroker.FPMGuidance{{PHPVersion: "8.3", Title: "Host memory", Evidence: "host-secret-memavailable-value", Recommendation: "host-secret-capacity-basis"}},
			},
			expiresAt: time.Now().Add(time.Minute),
		}},
	}
	request := func(username string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/sites/resources/demo", nil)
		req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, username))
		response := httptest.NewRecorder()
		app.siteResources(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("resource status for %s = %d: %s", username, response.Code, response.Body.String())
		}
		return response
	}

	customer := request("customer")
	var customerBody struct {
		FPMStatus rootbroker.FPMStatus `json:"fpm_status"`
	}
	if err := json.Unmarshal(customer.Body.Bytes(), &customerBody); err != nil {
		t.Fatal(err)
	}
	if customerBody.FPMStatus.HostMemory != nil || len(customerBody.FPMStatus.Pools) != 1 || customerBody.FPMStatus.Pools[0].WorkerMemory.EstimatedWorkerCeiling != 0 {
		t.Fatalf("customer status retained structured host memory: %#v", customerBody.FPMStatus)
	}
	if strings.Contains(customer.Body.String(), "host-secret") || strings.Contains(customer.Body.String(), "available_bytes") {
		t.Fatalf("customer response disclosed host memory: %s", customer.Body.String())
	}
	if len(customerBody.FPMStatus.PerformanceGuidance) == 0 || strings.Contains(customerBody.FPMStatus.PerformanceGuidance[0].Evidence, "host-secret") {
		t.Fatalf("customer response lost generic guidance or retained host context: %#v", customerBody.FPMStatus.PerformanceGuidance)
	}

	admin := request("admin")
	if !strings.Contains(admin.Body.String(), "host-secret-memavailable-value") || !strings.Contains(admin.Body.String(), `"estimated_worker_ceiling":42`) {
		t.Fatalf("customer redaction changed cached admin status: %s", admin.Body.String())
	}
}

func TestResourceProfilePreviewQuantifiesMeasuredWorkerMemoryDelta(t *testing.T) {
	before := ResourceProfile{PHPWorkers: 8, MemoryMB: 512, CPUPercent: 100, TasksMax: 128}
	proposed := before
	proposed.PHPWorkers = 10
	status := rootbroker.FPMStatus{Available: true, Pools: []rootbroker.FPMStatusPool{{
		PHPVersion: "8.3", State: "available", MaxChildren: 8,
		WorkerMemory: &rootbroker.FPMWorkerMemory{SampledWorkers: 4, P95RSSBytes: 40 << 20, MaxRSSBytes: 48 << 20, EstimatedWorkerCeiling: 8, WorkerCeilingBasis: "test basis"},
	}}}
	effects := strings.Join(resourceProfileEffects(before, proposed, status), " ")
	if !strings.Contains(effects, "estimated pool RSS changes from 320.0 MiB at 8 workers to 400.0 MiB at 10 workers (change +80 MiB)") {
		t.Fatalf("resource preview omitted measured worker-memory delta: %s", effects)
	}
	if !strings.Contains(effects, "proposed worker count exceeds this conservative estimate") {
		t.Fatalf("resource preview omitted over-ceiling warning: %s", effects)
	}
}

func TestOpenResourceStoreNormalizesLegacyProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resources.json")
	data := `{"demo":{"cpu_percent":100,"memory_mb":512,"tasks_max":64,"php_workers":4,"state":"applied"}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenResourceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	profile := store.values["demo"]
	if profile.Site != "demo" || profile.CPUWeight != 100 || profile.MemoryHighMB != 460 || profile.IOWeight != 100 {
		t.Fatalf("normalized profile = %#v", profile)
	}
}

func TestOpenResourceStoreRejectsInvalidPersistedProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resources.json")
	data := `{"demo":{"site":"demo","cpu_percent":1,"memory_mb":512,"tasks_max":64,"php_workers":4,"state":"applied"}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenResourceStore(path); err == nil || !strings.Contains(err.Error(), "invalid resource profile") {
		t.Fatalf("expected invalid profile error, got %v", err)
	}
}

func TestClampResourceProfileToPlanNeverExceedsAccountEnvelope(t *testing.T) {
	profile := ResourceProfile{
		CPUPercent:   6400,
		MemoryHighMB: 4096,
		MemoryMB:     4096,
		TasksMax:     100000,
		PHPWorkers:   512,
	}
	clamped := clampResourceProfileToPlan(profile, hostingPlans["starter"])
	if clamped.CPUPercent != 100 || clamped.MemoryHighMB != 460 || clamped.MemoryMB != 512 || clamped.TasksMax != 128 || clamped.PHPWorkers != 8 {
		t.Fatalf("clamped profile = %#v", clamped)
	}
}

func TestEnsurePlanResourcesPersistsEnforcedEnvelopeAsPendingOnHelperFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resources.json")
	store, err := OpenResourceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Resources: store}
	pending, err := app.ensurePlanResources(HostingAccount{Username: "customer", Plan: "starter", Sites: []string{"demo"}})
	if err != nil || len(pending) != 1 || pending[0] != "demo" {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	profile, ok := store.values["demo"]
	if !ok || profile.Account != "customer" || profile.State != "pending" || profile.MemoryMB != 512 || profile.CPUPercent != 100 || profile.TasksMax != 128 || profile.PHPWorkers != 8 {
		t.Fatalf("plan profile = %#v", profile)
	}
}

func TestEnsurePlanResourcesRestoresPendingMemoryWhenAppliedStateCannotPersist(t *testing.T) {
	dir := t.TempDir()
	resourcePath := filepath.Join(dir, "resources.json")
	store, err := OpenResourceStore(resourcePath)
	if err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(dir, "helper")
	script := "#!/bin/sh\nif [ \"$1\" = resource-apply ]; then rm -f '" + resourcePath + "'; mkdir '" + resourcePath + "'; fi\nexit 0\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	app := &App{Resources: store, Config: Config{AppCtl: helper, SiteCtl: helper}}
	pending, err := app.ensurePlanResources(HostingAccount{Username: "customer", Plan: "starter", Sites: []string{"demo"}})
	if err != nil || len(pending) != 1 || pending[0] != "demo" {
		t.Fatalf("pending=%v err=%v, want profile pending after applied-state persistence failure", pending, err)
	}
	profile := store.values["demo"]
	if profile.State != "pending" || profile.FilesystemQuotaState != "apply-pending" {
		t.Fatalf("in-memory state = %#v, want durable pending profile", profile)
	}
}

func TestEnsurePlanResourcesSkipsEmptyAccount(t *testing.T) {
	store, err := OpenResourceStore(filepath.Join(t.TempDir(), "resources.json"))
	if err != nil {
		t.Fatal(err)
	}
	store.path = t.TempDir() // An empty account must not write the store.

	app := &App{Resources: store}
	if pending, err := app.ensurePlanResources(HostingAccount{Username: "customer", Plan: "starter"}); err != nil || len(pending) != 0 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
}

func TestReconcileAccountResourcePlanRollsBackMemoryOnPersistFailure(t *testing.T) {
	path := t.TempDir() // Deliberately unwritable as a file target.
	store, err := OpenResourceStore(filepath.Join(path, "resources.json"))
	if err != nil {
		t.Fatal(err)
	}
	original := ResourceProfile{
		Account:    "customer",
		Site:       "demo",
		CPUPercent: 200,
		MemoryMB:   1024,
		TasksMax:   256,
		PHPWorkers: 16,
		State:      "applied",
	}
	store.values["demo"] = original
	store.path = path // writeAtomic must fail because this is a directory.

	app := &App{Resources: store}
	_, err = app.reconcileAccountResourcePlan(
		context.Background(),
		HostingAccount{Username: "customer", Plan: "agency", Sites: []string{"demo"}},
		HostingAccount{Username: "customer", Plan: "starter", Sites: []string{"demo"}},
	)
	if err == nil {
		t.Fatal("expected desired-state persistence failure")
	}
	if got := store.values["demo"]; got != original {
		t.Fatalf("resource profile changed after failed persistence: got %#v want %#v", got, original)
	}
}

func TestResourceProfileSaveKeepsRefreshedPeerStateAfterCASConflict(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "control-plane.db")
	firstDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer firstDB.Close()
	secondDB, err := openControlPlaneDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer secondDB.Close()

	first := &ResourceStore{values: map[string]ResourceProfile{}}
	if err := bindResourceProfiles(first, firstDB); err != nil {
		t.Fatalf("first resource profile binding: %v", err)
	}
	original := ResourceProfile{Site: "demo", CPUPercent: 100, MemoryMB: 512, State: "pending"}
	first.values[original.Site] = original
	if err := first.persistLocked(); err != nil {
		t.Fatal(err)
	}

	second := &ResourceStore{values: map[string]ResourceProfile{}}
	if err := bindResourceProfiles(second, secondDB); err != nil || len(second.values) != 1 {
		t.Fatalf("second resource profile binding = %d profiles, %v", len(second.values), err)
	}

	committed := original
	committed.State = "applied"
	first.mu.Lock()
	err = first.saveProfileLocked(committed)
	first.mu.Unlock()
	if err != nil {
		t.Fatalf("first resource profile save: %v", err)
	}

	stale := original
	stale.CPUPercent = 400
	second.mu.Lock()
	err = second.saveProfileLocked(stale)
	second.mu.Unlock()
	if err == nil {
		t.Fatal("conflicting stale resource profile write unexpectedly succeeded")
	}
	if got := second.values["demo"]; got != committed {
		t.Fatalf("stale resource cache = %#v, want refreshed durable peer value %#v", got, committed)
	}
}

// A peer process (the worker) writing the resource store between this
// process's read and write must not fail account creation: the refreshed
// state is re-read and the plan profiles are applied to it.
func TestEnsurePlanResourcesRetriesAfterAPeerWrite(t *testing.T) {
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 32))
	root := t.TempDir()
	dbPath := filepath.Join(root, "control-plane.db")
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
	panel := &ResourceStore{values: map[string]ResourceProfile{}}
	if err := bindResourceProfiles(panel, panelDB); err != nil {
		t.Fatal(err)
	}
	worker := &ResourceStore{values: map[string]ResourceProfile{}}
	if err := bindResourceProfiles(worker, workerDB); err != nil {
		t.Fatal(err)
	}
	// The worker records the site's own profile (as site creation does) after
	// the panel last read, so the panel's write collides on the same key.
	worker.mu.Lock()
	worker.values["shop"] = ResourceProfile{Site: "shop", Account: "alice", CPUPercent: 100, MemoryMB: 512, TasksMax: 128, PHPWorkers: 8, State: "applied"}
	err = worker.persistLocked()
	worker.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	appctl := filepath.Join(root, "fake-appctl")
	if err := os.WriteFile(appctl, []byte("#!/usr/bin/env bash\n[[ $1 == resource-status ]] && echo ActiveState=active\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "www", "sites", "shop", "public"), 0750); err != nil {
		t.Fatal(err)
	}
	app := &App{Resources: panel, Config: Config{AppCtl: appctl, WebRoot: filepath.Join(root, "www"), AuditLog: filepath.Join(root, "audit.jsonl")}}
	account := HostingAccount{Username: "alice", TenantID: "alice", Plan: "starter", Sites: []string{"shop"}}
	if _, err := app.ensurePlanResourcesContext(context.Background(), account); err != nil {
		t.Fatalf("account resources after a peer write: %v", err)
	}
	panel.mu.Lock()
	defer panel.mu.Unlock()
	if profile, ok := panel.values["shop"]; !ok || profile.State != "applied" {
		t.Fatalf("the site's profile after the refresh = %#v, %v; want the peer's applied profile kept", profile, ok)
	}
}

// resourceRaceApp holds one site whose helpers succeed.
func resourceRaceApp(t *testing.T, profile ResourceProfile, plan string) *App {
	t.Helper()
	root := t.TempDir()
	helper := filepath.Join(root, "helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := OpenResourceStore(filepath.Join(root, "resources.json"))
	if err != nil {
		t.Fatal(err)
	}
	store.values[profile.Site] = profile
	return &App{
		Auth:      Auth{Username: "admin", Secret: "resource-preview-secret-at-least-32-bytes"},
		Accounts:  newMemoryAccountStore(map[string]HostingAccount{"customer": {Username: "customer", Plan: plan, Sites: []string{profile.Site}}}),
		Resources: store,
		Config:    Config{AppCtl: helper, SiteCtl: helper, WebRoot: siteWebRoot(t, profile.Site), AuditLog: filepath.Join(root, "audit.jsonl")},
	}
}

// An apply that waited for another change must be checked against the profile
// that change left, not the one it replaced.
func TestResourceProfileApplyRefusesProfileChangedWhileWaiting(t *testing.T) {
	profile := ResourceProfile{Account: "customer", Site: "demo", CPUPercent: 50, CPUWeight: 100, MemoryHighMB: 230, MemoryMB: 256, IOWeight: 100, TasksMax: 64, PHPWorkers: 4, State: "applied", FilesystemQuotaState: "none"}
	app := resourceRaceApp(t, profile, "starter")
	request := func(method, token string) *httptest.ResponseRecorder {
		body := `{"cpu_percent":50,"memory_mb":256,"tasks_max":64,"php_workers":3,"preview_token":"` + token + `"}`
		req := httptest.NewRequest(method, "/api/sites/resources/demo", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, "admin"))
		response := httptest.NewRecorder()
		app.siteResources(response, req)
		return response
	}
	var preview ChangePreview
	if err := json.Unmarshal(request(http.MethodPost, "").Body.Bytes(), &preview); err != nil || preview.PreviewToken == "" {
		t.Fatalf("no preview token: %v", err)
	}
	release := app.siteOperations.Acquire("demo")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request(http.MethodPut, preview.PreviewToken) }()
	time.Sleep(50 * time.Millisecond)
	newer := profile
	newer.PHPWorkers = 2
	app.Resources.mu.Lock()
	app.Resources.values["demo"] = newer
	app.Resources.mu.Unlock()
	release()
	select {
	case response := <-done:
		if response.Code != http.StatusConflict {
			t.Fatalf("status %d, want conflict: %s", response.Code, response.Body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("request did not finish")
	}
	if got := app.Resources.values["demo"]; got != newer {
		t.Fatalf("the newer profile was overwritten: %+v", got)
	}
}

// A site change that finishes while a plan change waits for the site is kept,
// under the new plan's limits.
func TestAccountPlanChangeKeepsProfileChangedWhileWaiting(t *testing.T) {
	plan := hostingPlans["starter"]
	profile := resourceProfileForPlan("customer", "demo", plan)
	profile.State = "applied"
	app := resourceRaceApp(t, profile, "starter")
	release := app.siteOperations.Acquire("demo")
	done := make(chan error, 1)
	go func() {
		pending, err := app.reconcileAccountResourcePlan(context.Background(),
			HostingAccount{Username: "customer", Plan: "agency", Sites: []string{"demo"}},
			HostingAccount{Username: "customer", Plan: "starter", Sites: []string{"demo"}})
		if err == nil && len(pending) != 0 {
			err = errors.New("pending: " + strings.Join(pending, ","))
		}
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	newer := profile
	newer.PHPWorkers = 1
	newer.MemoryMB = plan.MemoryMB * 4
	app.Resources.mu.Lock()
	app.Resources.values["demo"] = newer
	app.Resources.mu.Unlock()
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("plan change did not finish")
	}
	got := app.Resources.values["demo"]
	if got.PHPWorkers != 1 || got.MemoryMB != plan.MemoryMB || got.State != "applied" {
		t.Fatalf("profile after the plan change = %+v", got)
	}
}

// When the host step fails, the corrected limits must be stored as pending:
// reconciliation skips applied profiles.
func TestAccountPlanChangeStoresChangedProfileAsPendingWhenHostFails(t *testing.T) {
	plan := hostingPlans["starter"]
	profile := resourceProfileForPlan("customer", "demo", plan)
	app := resourceRaceApp(t, profile, "starter")
	app.Config.AppCtl = filepath.Join(t.TempDir(), "missing")
	release := app.siteOperations.Acquire("demo")
	type result struct {
		pending []string
		err     error
	}
	done := make(chan result, 1)
	go func() {
		account := HostingAccount{Username: "customer", Plan: "starter", Sites: []string{"demo"}}
		pending, err := app.reconcileAccountResourcePlan(context.Background(), account, account)
		done <- result{pending, err}
	}()
	time.Sleep(50 * time.Millisecond)
	newer := profile
	newer.MemoryMB = plan.MemoryMB * 4
	newer.State = "applied"
	app.Resources.mu.Lock()
	app.Resources.values["demo"] = newer
	app.Resources.mu.Unlock()
	release()
	select {
	case got := <-done:
		if got.err != nil || len(got.pending) != 1 {
			t.Fatalf("pending=%v err=%v, want demo pending", got.pending, got.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("plan change did not finish")
	}
	if got := app.Resources.values["demo"]; got.State != "pending" || got.MemoryMB != plan.MemoryMB {
		t.Fatalf("stored profile = %+v, want pending within the plan", got)
	}
}
