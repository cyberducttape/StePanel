package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

func TestOpenFencingDatabaseDoesNotCreateMissingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-initialized.db")
	if db, err := openFencingDatabase(path); err == nil {
		_ = db.Close()
		t.Fatal("opening a missing fencing database unexpectedly succeeded")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing fencing database was created: stat error = %v", err)
	}
}

func TestOpenFencingDatabaseOpensInitializedDatabaseReadWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state with spaces", "control-plane.db")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	seed, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Exec("PRAGMA journal_mode=WAL"); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := createFencingSchemaForTest(seed); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := openFencingDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO resource_locks(resource_key,owner_id,lease_until,generation,acquired_at) VALUES ('test','broker-write',1,1,1)`); err != nil {
		t.Fatalf("broker could not write initialized database: %v", err)
	}
}

func TestOpenIdentityRepairDatabaseReservesWriteLockAtTransactionStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control-plane.db")
	seed, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Exec("PRAGMA journal_mode=WAL"); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := createFencingSchemaForTest(seed); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	lockDB, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer lockDB.Close()
	lockConn, err := lockDB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Close()
	if _, err := lockConn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer lockConn.ExecContext(context.Background(), "ROLLBACK")

	db, err := openIdentityRepairDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.BeginTx(context.Background(), nil); err == nil {
		t.Fatal("identity repair began a deferred transaction while another writer held SQLite")
	} else if !strings.Contains(strings.ToLower(err.Error()), "locked") {
		t.Fatalf("identity repair transaction failed for an unexpected reason: %v", err)
	}
}

func TestOpenFencingDatabaseRejectsUnrelatedSQLiteDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unrelated.db")
	seed, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Exec(`CREATE TABLE unrelated(value TEXT)`); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err := openFencingDatabase(path); err == nil {
		_ = db.Close()
		t.Fatal("broker accepted an unrelated SQLite database")
	}
}

func TestValidateFencingDatabaseSchemaRejectsMissingIdentitySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "incomplete.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE control_plane_migrations(version INTEGER PRIMARY KEY); INSERT INTO control_plane_migrations VALUES(20); CREATE TABLE resource_locks(resource_key TEXT, owner_id TEXT, lease_until INTEGER, generation INTEGER, acquired_at INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := validateFencingDatabaseSchema(db); err == nil {
		t.Fatal("incomplete fencing schema unexpectedly passed validation")
	}
}

func TestValidateFencingDatabaseSchemaRejectsTextLeaseDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wrong-types.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE control_plane_migrations(version INTEGER PRIMARY KEY); INSERT INTO control_plane_migrations VALUES(20);
		CREATE TABLE resource_locks(resource_key TEXT PRIMARY KEY, owner_id TEXT NOT NULL, lease_until TEXT NOT NULL, generation INTEGER NOT NULL, acquired_at INTEGER NOT NULL);
		CREATE TABLE site_identities(site TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	if err := validateFencingDatabaseSchema(db); err == nil {
		t.Fatal("TEXT lease deadline unexpectedly passed fencing schema validation")
	}
}

func TestValidateFencingDatabaseSchemaRequiresUniqueSiteIdentityUsername(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nonunique-identities.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE control_plane_migrations(version INTEGER PRIMARY KEY); INSERT INTO control_plane_migrations VALUES(20);
		CREATE TABLE resource_locks(resource_key TEXT PRIMARY KEY, owner_id TEXT NOT NULL, lease_until INTEGER NOT NULL, generation INTEGER NOT NULL, acquired_at INTEGER NOT NULL);
		CREATE TABLE site_identities(site TEXT PRIMARY KEY, username TEXT NOT NULL, created_at INTEGER NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	if err := validateFencingDatabaseSchema(db); err == nil {
		t.Fatal("site identities without a unique username index unexpectedly passed validation")
	}
}

func TestOpenFencingDatabaseBusyWaitFitsLeaseSafetyMargin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control-plane.db")
	seed, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if err := createFencingSchemaForTest(seed); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := openFencingDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	locker, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	lockConn, err := locker.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Close()
	if _, err := lockConn.ExecContext(context.Background(), `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	defer lockConn.ExecContext(context.Background(), `ROLLBACK`)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	var value string
	err = db.QueryRowContext(ctx, `SELECT owner_id FROM resource_locks WHERE resource_key='missing'`).Scan(&value)
	if err == nil {
		t.Fatal("query unexpectedly succeeded while another connection held an exclusive lock")
	}
	if elapsed := time.Since(started); elapsed > rootbroker.FencingDatabaseBusyTimeout+500*time.Millisecond {
		t.Fatalf("SQLite lock wait took %s, exceeding configured busy timeout %s", elapsed, rootbroker.FencingDatabaseBusyTimeout)
	}
}

func createFencingSchemaForTest(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE control_plane_migrations(version INTEGER PRIMARY KEY);
		INSERT INTO control_plane_migrations(version) VALUES(20);
		CREATE TABLE resource_locks(resource_key TEXT PRIMARY KEY, owner_id TEXT NOT NULL, lease_until INTEGER NOT NULL, generation INTEGER NOT NULL, acquired_at INTEGER NOT NULL);
		CREATE TABLE site_identities(site TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL);
		CREATE TABLE tenant_sites(site TEXT PRIMARY KEY, username TEXT NOT NULL, updated_at INTEGER NOT NULL);`)
	return err
}

// slowExecutor blocks site requests until released and answers health
// immediately, standing in for a long privileged operation.
type slowExecutor struct {
	started chan struct{}
	release chan struct{}
}

func (e *slowExecutor) Execute(_ context.Context, req *rootbroker.Request) (*rootbroker.Response, error) {
	if req.RequestType == "health" {
		return &rootbroker.Response{OK: true}, nil
	}
	close(e.started)
	<-e.release
	return &rootbroker.Response{OK: true}, nil
}

func roundTrip(t *testing.T, socketPath string, req *rootbroker.Request, timeout time.Duration) (*rootbroker.Response, error) {
	t.Helper()
	conn, err := net.DialTimeout("unix", socketPath, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		return nil, err
	}
	var resp rootbroker.Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func startTestSocket(t *testing.T, broker executor) string {
	t.Helper()
	socketPath := filepath.Join(t.TempDir(), "broker.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	logger := log.New(io.Discard, "", 0)
	go func() {
		_ = acceptConnections(listener, broker, func(net.Conn) error { return nil }, logger)
	}()
	return socketPath
}

func TestSocketServesHealthWhileOperationRuns(t *testing.T) {
	exec := &slowExecutor{started: make(chan struct{}), release: make(chan struct{})}
	socketPath := startTestSocket(t, exec)

	slow := make(chan error, 1)
	go func() {
		_, err := roundTrip(t, socketPath, &rootbroker.Request{RequestType: "site", Site: &rootbroker.SiteRequest{Action: "delete", Site: "alpha"}}, 10*time.Second)
		slow <- err
	}()
	select {
	case <-exec.started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow operation did not start")
	}

	resp, err := roundTrip(t, socketPath, &rootbroker.Request{RequestType: "health"}, 2*time.Second)
	if err != nil || !resp.OK {
		t.Fatalf("health behind a running operation = %+v, %v", resp, err)
	}

	close(exec.release)
	if err := <-slow; err != nil {
		t.Fatalf("slow operation: %v", err)
	}
}

func TestHealthCommandUsesConfiguredBrokerSocket(t *testing.T) {
	socketPath := startTestSocket(t, healthExecutor{})
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_ROOT_BROKER_SOCKET", socketPath)
	if err := runHealthCheck(); err != nil {
		t.Fatalf("root broker health check: %v", err)
	}
}

func TestSocketClosesStalledConnection(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() {
		serveConn(&slowExecutor{}, server, connLimits{read: 50 * time.Millisecond, write: 50 * time.Millisecond}, log.New(io.Discard, "", 0))
		close(done)
	}()
	// The peer connects and never sends a request.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stalled connection was not closed by the read deadline")
	}
}

func TestSocketRejectsMalformedRequestAndCloses(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	done := make(chan struct{})
	go func() {
		serveConn(&slowExecutor{}, server, defaultConnLimits, log.New(io.Discard, "", 0))
		close(done)
	}()
	go func() { _, _ = client.Write([]byte("{not json\n")) }()
	var resp rootbroker.Response
	if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(client).Decode(&resp); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if resp.OK || resp.Error == "" {
		t.Fatalf("malformed request response = %+v", resp)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("connection stayed open after a malformed request")
	}
}

type fileStreamCaptureExecutor struct{ content chan []byte }

type fileDownloadExecutor struct{}

func (fileDownloadExecutor) Execute(context.Context, *rootbroker.Request) (*rootbroker.Response, error) {
	return nil, errors.New("ordinary execution should not receive a streamed download")
}

func (fileDownloadExecutor) StreamFileDownload(_ context.Context, req *rootbroker.Request, publish func(*rootbroker.Response) error, dst io.Writer) error {
	if req.Files == nil || req.Files.Action != "download" {
		return errors.New("download request was not preserved")
	}
	details, _ := json.Marshal(rootbroker.FilesResponse{Size: int64(len("streamed file"))})
	if err := publish(&rootbroker.Response{OK: true, Details: details}); err != nil {
		return err
	}
	_, err := io.WriteString(dst, "streamed file")
	return err
}

func TestClientStreamsFileDownloadOverBrokerSocket(t *testing.T) {
	socketPath := startTestSocket(t, fileDownloadExecutor{})
	t.Setenv("STEPANEL_ROOT_BROKER_SOCKET", socketPath)
	client, err := rootbroker.NewClient("unused", "/var/www")
	if err != nil {
		t.Fatal(err)
	}
	reader, size, err := client.FilesOpen(context.Background(), "alice", "alice", "archive.tar")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	content, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if size != int64(len("streamed file")) || string(content) != "streamed file" {
		t.Fatalf("streamed download = size %d, bytes %q", size, content)
	}
}

func (e fileStreamCaptureExecutor) Execute(_ context.Context, req *rootbroker.Request) (*rootbroker.Response, error) {
	if req.Files == nil || req.Files.ContentReader == nil {
		return nil, errors.New("stream reader was not attached to the broker request")
	}
	content, err := io.ReadAll(req.Files.ContentReader)
	if err != nil {
		return nil, err
	}
	e.content <- content
	return &rootbroker.Response{OK: true}, nil
}

func TestSocketAttachesExplicitlyTerminatedFileStream(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	content := make(chan []byte, 1)
	go serveConn(fileStreamCaptureExecutor{content: content}, server, defaultConnLimits, log.New(io.Discard, "", 0))
	req := &rootbroker.Request{RequestType: "files", Files: &rootbroker.FilesRequest{Action: "write", Site: "alice", TenantID: "alice", Path: "file", StreamContent: true}}
	if err := json.NewEncoder(client).Encode(req); err != nil {
		t.Fatal(err)
	}
	const want = "complete file content over broker stream"
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(want)))
	if _, err := client.Write(header[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write([]byte(want)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write(make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	var resp rootbroker.Response
	if err := json.NewDecoder(client).Decode(&resp); err != nil || !resp.OK {
		t.Fatalf("stream response = %+v, %v", resp, err)
	}
	select {
	case got := <-content:
		if string(got) != want {
			t.Fatalf("captured stream = %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("broker did not consume the streamed body")
	}
}

type healthExecutor struct{}

func (healthExecutor) Execute(context.Context, *rootbroker.Request) (*rootbroker.Response, error) {
	return &rootbroker.Response{OK: true}, nil
}

func TestSocketRejectsOversizedRequest(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	go serveConn(healthExecutor{}, server, defaultConnLimits, log.New(io.Discard, "", 0))
	go func() {
		payload := strings.Repeat("A", maxRequestBytes)
		_, _ = client.Write([]byte(`{"type":"db","db":{"action":"restore-dump","dump_data":"` + payload + `"}}` + "\n"))
	}()
	if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var resp rootbroker.Response
	if err := json.NewDecoder(client).Decode(&resp); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	if resp.OK || !strings.Contains(resp.Error, "request limit") {
		t.Fatalf("oversized request response = %+v", resp)
	}
	if used := brokerRequestBudget.used.Load(); used != 0 {
		// serveConn may still be returning; give it a moment to release.
		time.Sleep(100 * time.Millisecond)
		if used = brokerRequestBudget.used.Load(); used != 0 {
			t.Fatalf("budget still holds %d bytes after the connection closed", used)
		}
	}
}

// The per-request limit restarts for each request: a long-lived connection
// is not cut off by the cumulative size of many small requests.
func TestRequestLimitAppliesPerRequest(t *testing.T) {
	budget := &requestBudget{limit: 1 << 20}
	var input strings.Builder
	for range 100 {
		input.WriteString(`{"type":"health"}` + "\n")
	}
	reader := newBudgetedReader(strings.NewReader(input.String()), budget, 64)
	decoder := json.NewDecoder(reader)
	for i := range 100 {
		var req rootbroker.Request
		if err := decoder.Decode(&req); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		reader.nextRequest()
	}
	if budget.used.Load() != 0 {
		t.Fatalf("budget holds %d bytes after all requests were served", budget.used.Load())
	}
}

func TestRequestBudgetIsSharedAcrossConnections(t *testing.T) {
	budget := &requestBudget{limit: 1024}
	first := newBudgetedReader(strings.NewReader(strings.Repeat("x", 1024)), budget, 4096)
	if _, err := io.ReadAll(io.LimitReader(first, 1024)); err != nil {
		t.Fatal(err)
	}
	second := newBudgetedReader(strings.NewReader("y"), budget, 4096)
	if _, err := second.Read(make([]byte, 1)); !errors.Is(err, errRequestBudgetExhausted) {
		t.Fatalf("read beyond the shared budget error = %v", err)
	}
	first.nextRequest()
	if n, err := second.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatalf("read after release = %d, %v", n, err)
	}
}

func TestStdinTransportRejectsOversizedRequest(t *testing.T) {
	payload := strings.Repeat("A", maxRequestBytes)
	input := strings.NewReader(`{"type":"db","db":{"dump_data":"` + payload + `"}}` + "\n" + `{"type":"health"}` + "\n")
	var output strings.Builder
	serveRequests(healthExecutor{}, input, &output, log.New(io.Discard, "", 0))
	decoder := json.NewDecoder(strings.NewReader(output.String()))
	var resp rootbroker.Response
	if err := decoder.Decode(&resp); err != nil || resp.OK || !strings.Contains(resp.Error, "request limit") {
		t.Fatalf("oversized stdin request response = %+v, %v", resp, err)
	}
	if decoder.More() {
		t.Fatal("transport kept reading after an oversized request")
	}
}

type drainFileStreamExecutor struct{ bytes int64 }

func (e *drainFileStreamExecutor) Execute(_ context.Context, req *rootbroker.Request) (*rootbroker.Response, error) {
	if req.Files == nil || req.Files.ContentReader == nil {
		return nil, errors.New("streamed content is missing")
	}
	n, err := io.Copy(io.Discard, req.Files.ContentReader)
	e.bytes = n
	if err != nil {
		return nil, err
	}
	return &rootbroker.Response{OK: true}, nil
}

type zeroBytesReader struct{}

func (zeroBytesReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestStdinTransportStreamsFileBeyondMemoryBudget(t *testing.T) {
	contentSize := int64(maxBufferedRequestBytes) + 1
	reader, writer := io.Pipe()
	producerDone := make(chan error, 1)
	go func() {
		encoder := json.NewEncoder(writer)
		err := encoder.Encode(rootbroker.Request{RequestType: "files", Files: &rootbroker.FilesRequest{Action: "write-large", Site: "alice", TenantID: "alice", Path: "large.bin", StreamContent: true}})
		if err == nil {
			remaining := contentSize
			buffer := make([]byte, 32<<10)
			for remaining > 0 {
				n := int64(len(buffer))
				if n > remaining {
					n = remaining
				}
				var header [4]byte
				binary.BigEndian.PutUint32(header[:], uint32(n))
				if _, err = writer.Write(header[:]); err != nil {
					break
				}
				if _, err = io.CopyN(writer, zeroBytesReader{}, n); err != nil {
					break
				}
				remaining -= n
			}
			if err == nil {
				var end [4]byte
				_, err = writer.Write(end[:])
			}
		}
		_ = writer.CloseWithError(err)
		producerDone <- err
	}()
	executor := &drainFileStreamExecutor{}
	var output strings.Builder
	serveRequests(executor, reader, &output, log.New(io.Discard, "", 0))
	_ = reader.Close()
	if err := <-producerDone; err != nil {
		t.Fatal(err)
	}
	if executor.bytes != contentSize {
		t.Fatalf("streamed %d bytes, want %d", executor.bytes, contentSize)
	}
	var response rootbroker.Response
	if err := json.NewDecoder(strings.NewReader(output.String())).Decode(&response); err != nil || !response.OK {
		t.Fatalf("stream response = %+v, %v", response, err)
	}
	if used := brokerRequestBudget.used.Load(); used != 0 {
		t.Fatalf("broker retained %d streamed bytes in its memory budget", used)
	}
}
