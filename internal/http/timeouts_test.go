package http

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/sitefiles"
)

type writeDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *writeDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func TestTimeoutMiddlewareUsesRouteClass(t *testing.T) {
	tests := []struct {
		name   string
		path   string
		want   time.Duration
		margin time.Duration
	}{
		{name: "cpmove upload", path: "/api/cpmove/inspect", want: 60 * time.Minute, margin: 2 * time.Second},
		{name: "wpress upload", path: "/api/wpress/import", want: 60 * time.Minute, margin: 2 * time.Second},
		{name: "cpmove plan", path: "/api/cpmove/plan", want: 30 * time.Second, margin: 2 * time.Second},
		{name: "cpmove import confirmation", path: "/api/cpmove/import", want: 30 * time.Second, margin: 2 * time.Second},
		{name: "wpress preflight", path: "/api/wpress/preflight", want: 30 * time.Second, margin: 2 * time.Second},
		{name: "upload path prefix", path: "/api/cpmove/inspect/extra", want: 30 * time.Second, margin: 2 * time.Second},
		{name: "long poll", path: "/api/jobs/123", want: 45 * time.Second, margin: 2 * time.Second},
		{name: "file download", path: "/api/sites/files/alice/content?path=backup.zip&download=1", want: sitefiles.DownloadTimeout(sitefiles.MaxDownloadBytes), margin: 2 * time.Second},
		{name: "ordinary api", path: "/api/sites", want: 30 * time.Second, margin: 2 * time.Second},
	}

	tc := DefaultTimeouts()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var got time.Duration
			handler := tc.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				deadline, ok := r.Context().Deadline()
				if !ok {
					t.Fatal("request context has no deadline")
				}
				got = time.Until(deadline)
				w.WriteHeader(http.StatusNoContent)
			}))

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
			}
			if got < test.want-test.margin || got > test.want+test.margin {
				t.Fatalf("context deadline was %s from now, want about %s", got, test.want)
			}
		})
	}
}

func TestSiteFileDownloadTimeoutClassificationIsNarrow(t *testing.T) {
	for _, tc := range []struct {
		method string
		path   string
		want   bool
	}{
		{http.MethodGet, "/api/sites/files/alice/content?path=a&download=1", true},
		{http.MethodHead, "/api/sites/files/alice/content?path=a&download=1", true},
		{http.MethodGet, "/api/sites/files/alice/content?path=a", false},
		{http.MethodGet, "/api/sites/files/alice?download=1", false},
		{http.MethodPut, "/api/sites/files/alice/content?path=a&download=1", false},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		if got := IsSiteFileDownload(r); got != tc.want {
			t.Errorf("IsSiteFileDownload(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestResumableSiteFileTransferTimeoutClassificationIsNarrow(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPut, "/api/sites/files/shop/uploads/0123456789abcdef0123456789abcdef", true},
		{http.MethodPost, "/api/sites/files/shop/uploads/0123456789abcdef0123456789abcdef/complete", true},
		{http.MethodPost, "/api/sites/files/shop/uploads", false},
		{http.MethodGet, "/api/sites/files/shop/uploads/0123456789abcdef0123456789abcdef", false},
		{http.MethodPut, "/api/sites/files/shop/content", false},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		if got := IsSiteFileUpload(r); got != tc.want {
			t.Errorf("IsSiteFileUpload(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestCPMoveUploadChunkTimeoutIsMethodAware(t *testing.T) {
	tc := DefaultTimeouts()
	tc.APIRead = 30 * time.Second
	tc.UploadChunkRead = 12 * time.Minute
	for _, test := range []struct {
		name, method, path string
		want               time.Duration
	}{
		{"chunk body", http.MethodPut, "/api/cpmove/uploads/0123456789abcdef0123456789abcdef", 12 * time.Minute},
		{"resume request", http.MethodPost, "/api/cpmove/uploads", 30 * time.Second},
		{"list request", http.MethodGet, "/api/cpmove/uploads", 30 * time.Second},
		{"finalize request", http.MethodPost, "/api/cpmove/uploads/0123456789abcdef0123456789abcdef", 30 * time.Minute},
		{"unrelated put", http.MethodPut, "/api/cpmove/plan", 30 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got time.Duration
			handler := tc.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				deadline, ok := r.Context().Deadline()
				if !ok {
					t.Fatal("request context has no deadline")
				}
				got = time.Until(deadline)
				w.WriteHeader(http.StatusNoContent)
			}))
			response := &writeDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			handler.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
			if got < test.want-2*time.Second || got > test.want+2*time.Second {
				t.Fatalf("context deadline was %s from now, want about %s", got, test.want)
			}
			if test.name == "chunk body" || test.name == "finalize request" {
				if remaining := time.Until(response.deadline); remaining < test.want+time.Minute-2*time.Second {
					t.Fatalf("response write deadline was only %s from now, want at least timeout plus one minute", remaining)
				}
			}
		})
	}
}

func TestTimeoutMiddlewareLeavesEventStreamWithoutDeadline(t *testing.T) {
	handler := DefaultTimeouts().Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if deadline, ok := r.Context().Deadline(); ok {
			t.Fatalf("event stream context has deadline %s from now; it must manage its own write deadlines", time.Until(deadline))
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/jobs/events", nil))
	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNoContent)
	}
}

func TestServiceOperationPathsGetServiceDeadline(t *testing.T) {
	tc := DefaultTimeouts()
	for path, long := range map[string]bool{
		"/api/python/shop/restart": true, "/api/python/shop/stop": true,
		// Route, proxy and app changes reload the web server in the request.
		"/api/sites/deploy": true, "/api/proxy/deploy": true, "/api/apps/shop/restart": true,
		"/api/caddy/htaccess": true, "/api/sites/git-rollback": true,
		// Builds and deployments are durable jobs: the request only queues them.
		"/api/deployments/run": false, "/api/runner/build": false, "/api/sites/git-deploy": false,
		"/api/composer/shop/install": false, "/api/node/tooling": false, "/api/staging": false,
		"/api/backups/restore-to-staging": false, "/api/pythonx": false,
	} {
		if got := IsServiceOperationPath(path); got != long {
			t.Errorf("IsServiceOperationPath(%q) = %v, want %v", path, got, long)
		}
		var deadline time.Time
		handler := tc.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			deadline, _ = r.Context().Deadline()
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, nil))
		remaining := time.Until(deadline)
		if long && remaining < tc.ServiceOperation-time.Minute {
			t.Errorf("%s deadline %s, want the service-operation class", path, remaining)
		}
		if !long && remaining > tc.LongPoll {
			t.Errorf("%s deadline %s, want an ordinary API deadline", path, remaining)
		}
	}
}

// A versioned path reaches the same handler and needs the same deadline.
func TestTimeoutClassesIgnoreAPIVersionAndMatchRouteDeletion(t *testing.T) {
	tc := DefaultTimeouts()
	for _, test := range []struct {
		method, path string
		want         time.Duration
	}{
		{http.MethodDelete, "/api/sites/site-shop-example_org.caddy", tc.ServiceOperation},
		{http.MethodDelete, "/api/v1/sites/site-shop-example_org.caddy", tc.ServiceOperation},
		{http.MethodDelete, "/api/sites/redis/shop", tc.APIRead},
		{http.MethodGet, "/api/sites/overview", tc.APIRead},
		{http.MethodPost, "/api/v1/sites/deploy", tc.ServiceOperation},
		{http.MethodPost, "/api/v1/python/shop/restart", tc.ServiceOperation},
		{http.MethodPost, "/api/v1/cpmove/inspect", tc.UploadRead},
		{http.MethodGet, "/api/v1/jobs/42", tc.LongPoll},
		{http.MethodGet, "/api/v1/jobs/events", 0},
	} {
		var remaining time.Duration
		var seen string
		tc.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			seen = r.URL.Path
			if deadline, ok := r.Context().Deadline(); ok {
				remaining = time.Until(deadline)
			}
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(test.method, test.path, nil))
		if seen != test.path {
			t.Errorf("%s: handler saw path %q", test.path, seen)
		}
		if remaining > test.want || remaining < test.want-10*time.Second {
			t.Errorf("%s %s: deadline %s, want %s", test.method, test.path, remaining, test.want)
		}
	}
}

// The browser must not abort a service action before the server's deadline.
func TestServiceOperationPathsMatchClient(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "web", "static", "api.js"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)const SERVICE_OPERATION_PATHS = \[(.*?)\];`).FindSubmatch(source)
	if block == nil {
		t.Fatal("web/static/api.js does not define SERVICE_OPERATION_PATHS")
	}
	var client []string
	for _, match := range regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(block[1], -1) {
		client = append(client, string(match[1]))
	}
	if strings.Join(client, ",") != strings.Join(ServiceOperationPaths, ",") {
		t.Fatalf("client service-operation paths %q differ from server %q", client, ServiceOperationPaths)
	}
	timeout := regexp.MustCompile(`SERVICE_OPERATION_TIMEOUT_MS = (\d+) \* 60 \* 1000`).FindSubmatch(source)
	if timeout == nil {
		t.Fatal("web/static/api.js does not define SERVICE_OPERATION_TIMEOUT_MS in minutes")
	}
	if minutes, _ := strconv.Atoi(string(timeout[1])); time.Duration(minutes)*time.Minute <= DefaultTimeouts().ServiceOperation {
		t.Fatalf("client service-operation timeout %d minutes must exceed the server's %s", minutes, DefaultTimeouts().ServiceOperation)
	}
}

func TestUploadReadForCoversLargestArchiveAt50Mbps(t *testing.T) {
	for _, tc := range []struct {
		bytes int64
		want  time.Duration
	}{
		{0, 60 * time.Minute},
		{20 << 30, 60 * time.Minute},  // ~57.3 min at 50 Mbps
		{40 << 30, 115 * time.Minute}, // ~114.5 min at 50 Mbps
		{1 << 50, 4 * time.Hour},
	} {
		if got := UploadReadFor(tc.bytes); got != tc.want {
			t.Errorf("UploadReadFor(%d) = %s, want %s", tc.bytes, got, tc.want)
		}
	}
}

// TestSmallCPMoveRequestsCannotTrickleBodies drives a real connection: a
// client that sends a small-route body slower than the API read deadline is
// cut off at that deadline instead of the multi-hour upload window, while an
// archive upload route keeps the long server read timeout.
func TestSmallCPMoveRequestsCannotTrickleBodies(t *testing.T) {
	tc := DefaultTimeouts()
	tc.APIRead = 300 * time.Millisecond
	tc.UploadRead = time.Hour
	type outcome struct {
		err     error
		elapsed time.Duration
	}
	results := make(chan outcome, 1)
	handler := tc.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		_, err := io.Copy(io.Discard, r.Body)
		results <- outcome{err: err, elapsed: time.Since(started)}
		w.WriteHeader(http.StatusNoContent)
	}))
	server := httptest.NewUnstartedServer(handler)
	server.Config.ReadTimeout = tc.UploadRead
	server.Start()
	defer server.Close()

	trickle := func(path string, total time.Duration) outcome {
		t.Helper()
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		const chunks = 10
		if _, err := io.WriteString(conn, "POST "+path+" HTTP/1.1\r\nHost: test\r\nContent-Type: application/json\r\nContent-Length: "+strconv.Itoa(chunks)+"\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		go func() {
			for i := 0; i < chunks; i++ {
				time.Sleep(total / chunks)
				if _, err := conn.Write([]byte("x")); err != nil {
					return
				}
			}
		}()
		select {
		case result := <-results:
			return result
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: handler never returned", path)
			return outcome{}
		}
	}

	for _, path := range []string{"/api/cpmove/plan", "/api/cpmove/import"} {
		result := trickle(path, 2*time.Second)
		if result.err == nil {
			t.Fatalf("%s: a body trickled past the API read deadline was accepted", path)
		}
		if result.elapsed > time.Second {
			t.Fatalf("%s: trickled body held the handler for %s, want about %s", path, result.elapsed, tc.APIRead)
		}
	}
	if result := trickle("/api/cpmove/inspect", time.Second); result.err != nil {
		t.Fatalf("archive upload route was cut off by the API read deadline: %v", result.err)
	}
}
