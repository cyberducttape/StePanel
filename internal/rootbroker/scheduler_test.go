package rootbroker

import (
	"context"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// blockingExecutor records which requests started and holds each one until
// the test releases it by key.
type blockingExecutor struct {
	mu       sync.Mutex
	started  chan string
	releases map[string]chan struct{}
	deadline map[string]time.Duration
}

func newBlockingExecutor() *blockingExecutor {
	return &blockingExecutor{started: make(chan string, 16), releases: make(map[string]chan struct{}), deadline: make(map[string]time.Duration)}
}

func (e *blockingExecutor) release(name string) {
	close(e.gate(name))
}

func (e *blockingExecutor) gate(name string) chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.releases[name]; !ok {
		e.releases[name] = make(chan struct{})
	}
	return e.releases[name]
}

func (e *blockingExecutor) execute(ctx context.Context, req *Request) (*Response, error) {
	name := testRequestName(req)
	if deadline, ok := ctx.Deadline(); ok {
		e.mu.Lock()
		e.deadline[name] = time.Until(deadline)
		e.mu.Unlock()
	}
	e.started <- name
	if req.RequestType == "health" {
		return &Response{OK: true}, nil
	}
	<-e.gate(name)
	return &Response{OK: true}, nil
}

// testRequestName identifies a test request by its site or helper name.
func testRequestName(req *Request) string {
	switch {
	case req.RequestType == "health":
		return "health"
	case req.App != nil:
		return req.App.Site + "/" + req.App.Action
	case req.Proxy != nil:
		return "proxy"
	}
	return req.RequestType
}

func appRequest(site, action string) *Request {
	return &Request{RequestType: "app", App: &AppRequest{Action: action, Site: site}}
}

func newTestScheduler(t *testing.T, limit int) (*Scheduler, *blockingExecutor) {
	t.Helper()
	exec := newBlockingExecutor()
	scheduler, err := newScheduler(exec.execute, func(*Request) error { return nil }, limit)
	if err != nil {
		t.Fatal(err)
	}
	return scheduler, exec
}

func runAsync(scheduler *Scheduler, ctx context.Context, req *Request) <-chan *Response {
	done := make(chan *Response, 1)
	go func() {
		resp, _ := scheduler.Execute(ctx, req)
		done <- resp
	}()
	return done
}

func expectStarted(t *testing.T, exec *blockingExecutor, want string) {
	t.Helper()
	select {
	case got := <-exec.started:
		if got != want {
			t.Fatalf("started %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("%q did not start", want)
	}
}

func expectNotStarted(t *testing.T, exec *blockingExecutor) {
	t.Helper()
	select {
	case got := <-exec.started:
		t.Fatalf("%q started while it should be waiting", got)
	case <-time.After(50 * time.Millisecond):
	}
}

// waitForExclusiveWaiter blocks until an exclusive request is queued at the
// gate, so tests can order a following shared request deterministically.
func waitForExclusiveWaiter(t *testing.T, scheduler *Scheduler) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		scheduler.gate.mu.Lock()
		waiting := scheduler.gate.waitingExclusive
		scheduler.gate.mu.Unlock()
		if waiting > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("exclusive request never queued")
}

func TestSchedulerRunsUnrelatedSitesConcurrently(t *testing.T) {
	scheduler, exec := newTestScheduler(t, 4)
	ctx := context.Background()
	first := runAsync(scheduler, ctx, appRequest("alpha", "apply"))
	expectStarted(t, exec, "alpha/apply")
	second := runAsync(scheduler, ctx, appRequest("beta", "restart"))
	expectStarted(t, exec, "beta/restart")
	exec.release("beta/restart")
	if resp := <-second; !resp.OK {
		t.Fatalf("beta response = %+v", resp)
	}
	exec.release("alpha/apply")
	<-first
}

func TestSchedulerSerializesSameSite(t *testing.T) {
	scheduler, exec := newTestScheduler(t, 4)
	ctx := context.Background()
	first := runAsync(scheduler, ctx, appRequest("alpha", "apply"))
	expectStarted(t, exec, "alpha/apply")
	second := runAsync(scheduler, ctx, appRequest("alpha", "restart"))
	expectNotStarted(t, exec)
	exec.release("alpha/apply")
	<-first
	expectStarted(t, exec, "alpha/restart")
	exec.release("alpha/restart")
	<-second
}

func TestSchedulerBoundsConcurrentExecution(t *testing.T) {
	scheduler, exec := newTestScheduler(t, 1)
	ctx := context.Background()
	first := runAsync(scheduler, ctx, appRequest("alpha", "apply"))
	expectStarted(t, exec, "alpha/apply")
	second := runAsync(scheduler, ctx, appRequest("beta", "apply"))
	expectNotStarted(t, exec)
	exec.release("alpha/apply")
	<-first
	expectStarted(t, exec, "beta/apply")
	exec.release("beta/apply")
	<-second
}

func TestSchedulerHealthBypassesBusyBroker(t *testing.T) {
	scheduler, exec := newTestScheduler(t, 1)
	ctx := context.Background()
	busy := runAsync(scheduler, ctx, appRequest("alpha", "apply"))
	expectStarted(t, exec, "alpha/apply")
	healthCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	resp, err := scheduler.Execute(healthCtx, &Request{RequestType: "health"})
	if err != nil || !resp.OK {
		t.Fatalf("health while busy = %+v, %v", resp, err)
	}
	expectStarted(t, exec, "health")
	exec.release("alpha/apply")
	<-busy
}

func TestSchedulerUnscopedRequestRunsExclusively(t *testing.T) {
	scheduler, exec := newTestScheduler(t, 4)
	ctx := context.Background()
	running := runAsync(scheduler, ctx, appRequest("alpha", "apply"))
	expectStarted(t, exec, "alpha/apply")
	// Proxy requests carry no resource, so they must wait for all running
	// operations and hold back new ones.
	exclusive := runAsync(scheduler, ctx, &Request{RequestType: "proxy", Proxy: &ProxyRequest{Action: "reload"}})
	waitForExclusiveWaiter(t, scheduler)
	expectNotStarted(t, exec)
	queued := runAsync(scheduler, ctx, appRequest("beta", "apply"))
	expectNotStarted(t, exec)

	exec.release("alpha/apply")
	<-running
	expectStarted(t, exec, "proxy")
	expectNotStarted(t, exec)
	exec.release("proxy")
	<-exclusive
	expectStarted(t, exec, "beta/apply")
	exec.release("beta/apply")
	<-queued
}

func TestSchedulerWaitIsBoundedByContext(t *testing.T) {
	scheduler, exec := newTestScheduler(t, 4)
	running := runAsync(scheduler, context.Background(), appRequest("alpha", "apply"))
	expectStarted(t, exec, "alpha/apply")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	resp, err := scheduler.Execute(ctx, appRequest("alpha", "restart"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.OK || !strings.Contains(resp.Error, "root broker is busy") || !strings.Contains(resp.Error, "site:alpha") {
		t.Fatalf("queued response = %+v, want busy error naming the resource", resp)
	}
	expectNotStarted(t, exec)

	// The abandoned waiter must not leave the resource locked.
	exec.release("alpha/apply")
	<-running
	next := runAsync(scheduler, context.Background(), appRequest("alpha", "stop"))
	expectStarted(t, exec, "alpha/stop")
	exec.release("alpha/stop")
	<-next
}

func TestSchedulerAbandonedExclusiveWaiterUnblocksSharedRequests(t *testing.T) {
	scheduler, exec := newTestScheduler(t, 4)
	running := runAsync(scheduler, context.Background(), appRequest("alpha", "apply"))
	expectStarted(t, exec, "alpha/apply")
	ctx, cancel := context.WithCancel(context.Background())
	exclusive := runAsync(scheduler, ctx, &Request{RequestType: "proxy", Proxy: &ProxyRequest{Action: "reload"}})
	waitForExclusiveWaiter(t, scheduler)
	queued := runAsync(scheduler, context.Background(), appRequest("beta", "apply"))
	expectNotStarted(t, exec)
	cancel()
	if resp := <-exclusive; resp.OK {
		t.Fatal("cancelled exclusive request reported success")
	}
	expectStarted(t, exec, "beta/apply")
	exec.release("beta/apply")
	<-queued
	exec.release("alpha/apply")
	<-running
}

func TestSchedulerQueueTimeDoesNotShortenExecutionBudget(t *testing.T) {
	scheduler, exec := newTestScheduler(t, 4)
	running := runAsync(scheduler, context.Background(), appRequest("alpha", "apply"))
	expectStarted(t, exec, "alpha/apply")
	queued := runAsync(scheduler, context.Background(), appRequest("alpha", "restart"))
	time.Sleep(200 * time.Millisecond)
	exec.release("alpha/apply")
	<-running
	expectStarted(t, exec, "alpha/restart")
	exec.mu.Lock()
	remaining := exec.deadline["alpha/restart"]
	exec.mu.Unlock()
	budget := RequestTimeout(appRequest("alpha", "restart"))
	if remaining < budget-100*time.Millisecond {
		t.Fatalf("execution budget = %v after queueing, want about %v", remaining, budget)
	}
	exec.release("alpha/restart")
	<-queued
}

func TestNewSchedulerRejectsInvalidLimit(t *testing.T) {
	if _, err := newScheduler(nil, nil, 0); err == nil {
		t.Fatal("zero concurrency limit accepted")
	}
}

func TestRequestLockKeys(t *testing.T) {
	cases := []struct {
		name string
		req  *Request
		want []string
	}{
		{"site", &Request{RequestType: "site", Site: &SiteRequest{Action: "create", Site: "alpha"}}, []string{"site:alpha"}},
		{"task", &Request{RequestType: "task", Task: &TaskRequest{Action: "apply", Site: "alpha"}}, []string{"site:alpha"}},
		{"task pending inventory is global", &Request{RequestType: "task", Task: &TaskRequest{Action: "pending-list"}}, nil},
		{"task reconciliation is site scoped", &Request{RequestType: "task", Task: &TaskRequest{Action: "reconcile-pending", Site: "alpha", Name: "nightly"}}, []string{"site:alpha"}},
		{"vhost", &Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "apply", Site: "alpha"}}, []string{"site:alpha"}},
		{"db with site", &Request{RequestType: "db", DB: &DBRequest{Action: "provision", Site: "alpha", Database: "alpha_db"}}, []string{"site:alpha", "database:alpha_db"}},
		{"db inventory", &Request{RequestType: "db", DB: &DBRequest{Action: "inventory"}}, []string{"dbctl:engine"}},
		{"db inventory placeholders", &Request{RequestType: "db", DB: &DBRequest{Action: "inventory", Site: "inventory", Database: "inventory"}}, []string{"dbctl:engine"}},
		{"db dump ignores placeholder site", &Request{RequestType: "db", DB: &DBRequest{Action: "dump", Site: "dump", Database: "alpha_db"}}, []string{"database:alpha_db"}},
		{"git site", &Request{RequestType: "git", Git: &GitRequest{Action: "delete", Site: "alpha"}}, []string{"site:alpha"}},
		{"git clone", &Request{RequestType: "git", Git: &GitRequest{Action: "clone", Destination: "/var/www/sites/alpha/.stepanel-release-1"}}, []string{"git:/var/www/sites/alpha/.stepanel-release-1"}},
		{"certificate", &Request{RequestType: "certificate", Certificate: &CertificateRequest{Action: "issue", Domain: "example.org"}}, []string{"certificate:example.org"}},
		{"proxy is exclusive", &Request{RequestType: "proxy", Proxy: &ProxyRequest{Action: "reload"}}, nil},
		{"proxy apply", &Request{RequestType: "proxy", Proxy: &ProxyRequest{Action: "apply", Site: "alpha"}}, []string{"site:alpha"}},
		{"proxy delete", &Request{RequestType: "proxy", Proxy: &ProxyRequest{Action: "delete", Name: "alpha-example.conf"}}, []string{"proxyctl:host"}},
		{"vhost delete", &Request{RequestType: "vhost", Vhost: &VhostRequest{Action: "delete", Name: "site-alpha-example.conf"}}, []string{"vhostctl:host"}},
		{"worker", &Request{RequestType: "worker", Worker: &WorkerRequest{Action: "restart", Site: "alpha", Name: "queue"}}, []string{"site:alpha"}},
		{"runner build is site scoped", &Request{RequestType: "runner", Runner: &RunnerRequest{Action: "build", Site: "alpha"}}, []string{"site:alpha"}},
		{"resource account", &Request{RequestType: "resource", Resource: &ResourceRequest{Action: "apply-account", Account: "acme"}}, []string{"account:acme"}},
		{"files read", &Request{RequestType: "files", Files: &FilesRequest{Action: "read", Site: "alpha", TenantID: "acme", Path: "index.php"}}, []string{"files-read-tenant:acme"}},
		{"files read tenant scope", &Request{RequestType: "files", Files: &FilesRequest{Action: "list", Site: "bravo", TenantID: "acme"}}, []string{"files-read-tenant:acme"}},
		{"files read separate tenant", &Request{RequestType: "files", Files: &FilesRequest{Action: "list", Site: "alpha", TenantID: "other"}}, []string{"files-read-tenant:other"}},
		{"files write", &Request{RequestType: "files", Files: &FilesRequest{Action: "write", Site: "alpha", Path: "index.php"}}, []string{"site:alpha"}},
		{"database restore", &Request{RequestType: "db", DB: &DBRequest{Action: "restore-dump", Site: "alpha", Database: "alpha_db"}}, []string{"site:alpha", "database:alpha_db"}},
		{"database engine", &Request{RequestType: "db", DB: &DBRequest{Action: "terminate", SessionID: "42"}}, []string{"dbctl:engine"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestLockKeys(tc.req); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("keys = %v, want %v", got, tc.want)
			}
		})
	}
}

func downloadRequest(tenant string) *Request {
	return &Request{RequestType: "files", Files: &FilesRequest{Action: "download", Site: tenant, TenantID: tenant, Path: "big.tar", StreamResponse: true}}
}

// startBlockingDownload streams a download that holds its admission until
// the returned release function is called.
func startBlockingDownload(t *testing.T, scheduler *Scheduler, tenant string, started chan<- string, hold <-chan struct{}) <-chan *Response {
	t.Helper()
	done := make(chan *Response, 1)
	go func() {
		var refused *Response
		_ = scheduler.StreamFileDownload(context.Background(), downloadRequest(tenant), func(resp *Response) error {
			if !resp.OK {
				refused = resp
			}
			return nil
		}, io.Discard)
		done <- refused
	}()
	return done
}

func newDownloadScheduler(t *testing.T, limit int) (*Scheduler, *blockingExecutor, chan string, chan struct{}) {
	t.Helper()
	scheduler, exec := newTestScheduler(t, limit)
	started := make(chan string, 16)
	hold := make(chan struct{})
	scheduler.download = func(ctx context.Context, req *Request, publish func(*Response) error, _ io.Writer) error {
		if err := publish(&Response{OK: true}); err != nil {
			return err
		}
		started <- req.Files.TenantID
		select {
		case <-hold:
		case <-ctx.Done():
		}
		return nil
	}
	return scheduler, exec, started, hold
}

func TestSchedulerDownloadDoesNotBlockExclusiveOrTenantFileOperations(t *testing.T) {
	scheduler, exec, started, hold := newDownloadScheduler(t, 1)
	download := startBlockingDownload(t, scheduler, "alice", started, hold)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("download did not start")
	}
	// An exclusive request and the same tenant's file listing both proceed
	// while the long transfer is still streaming.
	exclusive := runAsync(scheduler, context.Background(), &Request{RequestType: "proxy", Proxy: &ProxyRequest{Action: "reload"}})
	expectStarted(t, exec, "proxy")
	exec.release("proxy")
	<-exclusive
	listing := runAsync(scheduler, context.Background(), &Request{RequestType: "files", Files: &FilesRequest{Action: "list", Site: "alice", TenantID: "alice"}})
	expectStarted(t, exec, "files")
	exec.release("files")
	<-listing
	close(hold)
	if refused := <-download; refused != nil {
		t.Fatalf("download refused: %+v", refused)
	}
}

func TestSchedulerBoundsDownloadsPerTenantAndHost(t *testing.T) {
	scheduler, _, started, hold := newDownloadScheduler(t, 1)
	var running []<-chan *Response
	start := func(tenant string) {
		running = append(running, startBlockingDownload(t, scheduler, tenant, started, hold))
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("download for %s did not start", tenant)
		}
	}
	for i := 0; i < MaxConcurrentDownloadsPerTenant; i++ {
		start("alice")
	}
	if refused := <-startBlockingDownload(t, scheduler, "alice", started, hold); refused == nil || !strings.HasPrefix(refused.Error, ErrDownloadBusyPrefix) {
		t.Fatalf("tenant download over its limit was not refused as busy: %+v", refused)
	}
	for i := MaxConcurrentDownloadsPerTenant; i < MaxConcurrentDownloads; i++ {
		start("tenant" + string(rune('a'+i)))
	}
	if refused := <-startBlockingDownload(t, scheduler, "zed", started, hold); refused == nil || !strings.HasPrefix(refused.Error, ErrDownloadBusyPrefix) {
		t.Fatalf("host download over its limit was not refused as busy: %+v", refused)
	}
	close(hold)
	for _, done := range running {
		if refused := <-done; refused != nil {
			t.Fatalf("admitted download refused: %+v", refused)
		}
	}
	scheduler.downloadMu.Lock()
	defer scheduler.downloadMu.Unlock()
	if scheduler.downloadsActive != 0 || len(scheduler.tenantDownloads) != 0 {
		t.Fatalf("download admission leaked: active=%d tenants=%v", scheduler.downloadsActive, scheduler.tenantDownloads)
	}
}
