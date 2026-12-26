package oauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/safehttp"
	"github.com/cyberducttape/StePanel/internal/sqliteutil"
	_ "modernc.org/sqlite"
)

const testResource = "https://panel.stepanel.test/mcp"

func openTestStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "oauth.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(Schema + `CREATE TABLE api_tokens (id TEXT PRIMARY KEY, username TEXT NOT NULL, name TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE, token_prefix TEXT NOT NULL, scopes TEXT, created_at INTEGER NOT NULL, expires_at INTEGER, revoked_at INTEGER, oauth_grant_id TEXT NOT NULL DEFAULT '', audience TEXT NOT NULL DEFAULT '');`); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	return &Store{DB: db, Now: func() time.Time { return now }}, &now
}

func allowAll(_ context.Context, _ sqliteutil.QueryRower, _ string, scopes []string) ([]string, error) {
	if len(scopes) == 2 {
		return []string{"site:read", "deploy:write"}, nil
	}
	return []string{"site:read"}, nil
}

func TestExchangeCodeHonorsCancellationWhilePoolConnectionIsUnavailable(t *testing.T) {
	store, _ := openTestStore(t)
	blocker, err := store.DB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	started := make(chan struct{})
	initialWaitCount := store.DB.Stats().WaitCount
	go func() {
		close(started)
		_, _, err := store.ExchangeCode(ctx, "code", "client", "redirect", "verifier", "", allowAll)
		done <- err
	}()
	<-started
	waitDeadline := time.Now().Add(time.Second)
	for store.DB.Stats().WaitCount == initialWaitCount && time.Now().Before(waitDeadline) {
		time.Sleep(time.Millisecond)
	}
	if store.DB.Stats().WaitCount == initialWaitCount {
		cancel()
		_ = blocker.Close()
		t.Fatal("exchange did not wait for the occupied single-connection pool")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled exchange error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled exchange remained blocked waiting for the pool connection")
	}
	if err := blocker.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.PingContext(context.Background()); err != nil {
		t.Fatalf("database connection remained unavailable after canceled exchange: %v", err)
	}
}

func issue(t *testing.T, store *Store, clientID, redirect string, scopes []string) (code, verifier string) {
	t.Helper()
	verifier = strings.Repeat("v", 50)
	code, err := store.IssueCode(AuthorizationRequest{ClientID: clientID, ClientName: "Agent", Username: "alice", RedirectURI: redirect, CodeChallenge: challengeFor(verifier), Resource: testResource, Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	return code, verifier
}

func TestStoreAuthorizationLifecycle(t *testing.T) {
	store, now := openTestStore(t)
	client, err := store.RegisterClient(ClientMetadata{ClientName: "Agent", RedirectURIs: []string{"https://agent.stepanel.test/cb"}})
	if err != nil || !strings.HasPrefix(client.ClientID, "dyn_") {
		t.Fatalf("RegisterClient = %+v %v", client, err)
	}
	if _, err := store.RegisterClient(ClientMetadata{ClientName: "Agent", RedirectURIs: []string{"ftp://x"}}); err == nil {
		t.Fatal("an invalid client registered")
	}
	found, ok, err := store.RegisteredClient(client.ClientID)
	if err != nil || !ok || found.RedirectURIs[0] != "https://agent.stepanel.test/cb" {
		t.Fatalf("RegisteredClient = %+v %v %v", found, ok, err)
	}
	if _, ok, err := store.RegisteredClient("dyn_missing"); ok || err != nil {
		t.Fatalf("missing client = %v %v", ok, err)
	}

	redirect := "https://agent.stepanel.test/cb"
	code, verifier := issue(t, store, client.ClientID, redirect, []string{ScopeRead, ScopeManage})
	if _, _, err := store.ExchangeCode(context.Background(), code, "dyn_other", redirect, verifier, "", allowAll); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("exchange by another client = %v", err)
	}
	// The failed attempt spent the code.
	if _, _, err := store.ExchangeCode(context.Background(), code, client.ClientID, redirect, verifier, "", allowAll); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("spent code = %v", err)
	}

	code, verifier = issue(t, store, client.ClientID, redirect, []string{ScopeRead, ScopeManage})
	grant, tokens, err := store.ExchangeCode(context.Background(), code, client.ClientID, redirect, verifier, testResource+"/", allowAll)
	if err != nil || grant.Username != "alice" || !strings.HasPrefix(tokens.AccessToken, AccessTokenPrefix) || !strings.HasPrefix(tokens.RefreshToken, RefreshTokenPrefix) {
		t.Fatalf("ExchangeCode = %+v %+v %v", grant, tokens, err)
	}
	var scopes, audience string
	if err := store.DB.QueryRow(`SELECT scopes, audience FROM api_tokens WHERE oauth_grant_id = ?`, grant.ID).Scan(&scopes, &audience); err != nil || scopes != "deploy:write,site:read" || audience != testResource {
		t.Fatalf("access token row = %q %q %v", scopes, audience, err)
	}
	// Replaying a redeemed code revokes the grant it produced.
	if _, _, err := store.ExchangeCode(context.Background(), code, client.ClientID, redirect, verifier, "", allowAll); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("code replay = %v", err)
	}
	if active, err := store.GrantActive(grant.ID); err != nil || active {
		t.Fatalf("grant after code replay active=%v err=%v", active, err)
	}

	// A fresh connection: refresh rotation, expiry, and reuse detection.
	code, verifier = issue(t, store, client.ClientID, redirect, []string{ScopeRead})
	grant, tokens, err = store.ExchangeCode(context.Background(), code, client.ClientID, redirect, verifier, "", allowAll)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Refresh(context.Background(), tokens.RefreshToken, client.ClientID, "https://other.stepanel.test/mcp", allowAll); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("refresh for another resource = %v", err)
	}
	if _, _, err := store.Refresh(context.Background(), "not-a-refresh-token", client.ClientID, "", allowAll); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("malformed refresh = %v", err)
	}
	*now = now.Add(time.Hour)
	_, rotated, err := store.Refresh(context.Background(), tokens.RefreshToken, client.ClientID, "", allowAll)
	if err != nil || rotated.RefreshToken == tokens.RefreshToken {
		t.Fatalf("Refresh = %+v %v", rotated, err)
	}
	if _, _, err := store.Refresh(context.Background(), rotated.RefreshToken, "dyn_other", "", allowAll); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("refresh by another client = %v", err)
	}
	if _, _, err := store.Refresh(context.Background(), rotated.RefreshToken, client.ClientID, "", func(context.Context, sqliteutil.QueryRower, string, []string) ([]string, error) {
		return nil, errors.New("suspended")
	}); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("refresh for a suspended account = %v", err)
	}
	reused, _, err := store.Refresh(context.Background(), tokens.RefreshToken, client.ClientID, "", allowAll)
	if !errors.Is(err, ErrRefreshTokenReused) || reused.ID != grant.ID {
		t.Fatalf("refresh reuse = %+v %v", reused, err)
	}
	if active, _ := store.GrantActive(grant.ID); active {
		t.Fatal("grant survived refresh token reuse")
	}

	// Listing and revocation.
	code, verifier = issue(t, store, client.ClientID, redirect, []string{ScopeRead})
	grant, _, err = store.ExchangeCode(context.Background(), code, client.ClientID, redirect, verifier, "", allowAll)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := store.Grants("alice")
	if err != nil || len(grants) != 1 || grants[0].ID != grant.ID || grants[0].LastUsedAt == nil {
		t.Fatalf("Grants = %+v %v", grants, err)
	}
	if _, err := store.RevokeGrant("mallory", grant.ID); !errors.Is(err, ErrGrantNotFound) {
		t.Fatalf("revoking another user's grant = %v", err)
	}
	if _, err := store.RevokeGrant("alice", grant.ID); err != nil {
		t.Fatal(err)
	}
	var revoked int
	if err := store.DB.QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE oauth_grant_id = ? AND revoked_at IS NOT NULL`, grant.ID).Scan(&revoked); err != nil || revoked != 1 {
		t.Fatalf("revoked access tokens = %d %v", revoked, err)
	}
	code, verifier = issue(t, store, client.ClientID, redirect, []string{ScopeRead})
	if _, _, err := store.ExchangeCode(context.Background(), code, client.ClientID, redirect, verifier, "", allowAll); err != nil {
		t.Fatal(err)
	}
	if count, err := store.RevokeUser("alice"); err != nil || count != 1 {
		t.Fatalf("RevokeUser = %d %v", count, err)
	}
	if grants, err := store.Grants("alice"); err != nil || len(grants) != 0 {
		t.Fatalf("grants after RevokeUser = %+v %v", grants, err)
	}

	// Codes expire.
	code, verifier = issue(t, store, client.ClientID, redirect, []string{ScopeRead})
	*now = now.Add(CodeTTL + time.Second)
	if _, _, err := store.ExchangeCode(context.Background(), code, client.ClientID, redirect, verifier, "", allowAll); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("expired code = %v", err)
	}
	// A mapper that grants nothing refuses the exchange.
	code, verifier = issue(t, store, client.ClientID, redirect, []string{ScopeRead})
	if _, _, err := store.ExchangeCode(context.Background(), code, client.ClientID, redirect, verifier, "", func(context.Context, sqliteutil.QueryRower, string, []string) ([]string, error) { return nil, nil }); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("exchange with no scopes = %v", err)
	}
}

func TestStoreUnavailable(t *testing.T) {
	var store *Store
	if _, err := store.GrantActive("x"); err == nil {
		t.Fatal("nil store answered")
	}
	if _, err := store.Grants("x"); err == nil {
		t.Fatal("nil store listed")
	}
	if _, _, err := store.RegisteredClient("x"); err == nil {
		t.Fatal("nil store read a client")
	}
	if _, err := store.RevokeUser("x"); err == nil {
		t.Fatal("nil store revoked")
	}
}

func TestRegisterClientPrunesStaleRegistrationsButKeepsLiveGrants(t *testing.T) {
	store, clock := openTestStore(t)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	*clock = now
	stale := int64(now.Add(-dynamicClientRetention - time.Second).Unix())
	if _, err := store.DB.Exec(`INSERT INTO oauth_clients (client_id, client_name, redirect_uris, created_at, last_used_at) VALUES
		('stale', 'Old app', '["https://agent.test/cb"]', ?, ?),
		('active', 'Active app', '["https://agent.test/cb"]', ?, ?),
		('expired', 'Expired app', '["https://agent.test/cb"]', ?, ?),
		('recent', 'Recent app', '["https://agent.test/cb"]', ?, ?)`, stale, stale, stale, stale,
		stale, stale, now.Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.Exec(`INSERT INTO oauth_grants (id, username, client_id, client_name, scopes, resource, created_at, last_used_at) VALUES ('g-live', 'alice', 'active', 'Active app', 'stepanel:read', ?, ?, ?)`, testResource, stale, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.Exec(`INSERT INTO oauth_refresh_tokens (token_hash, grant_id, expires_at) VALUES ('r-live', 'g-live', ?)`, now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.Exec(`INSERT INTO oauth_grants (id, username, client_id, client_name, scopes, resource, created_at, last_used_at) VALUES ('g-expired', 'alice', 'expired', 'Expired app', 'stepanel:read', ?, ?, ?)`, testResource, stale, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.Exec(`INSERT INTO oauth_refresh_tokens (token_hash, grant_id, expires_at) VALUES ('r-expired', 'g-expired', ?)`, now.Add(-time.Second).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.Exec(`INSERT INTO oauth_authorization_codes (code_hash, client_id, client_name, username, redirect_uri, code_challenge, scopes, resource, expires_at) VALUES ('pending', 'recent', 'Recent app', 'alice', 'https://agent.test/cb', 'challenge', 'stepanel:read', ?, ?)`, testResource, now.Add(time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	used, limit, warning, err := store.RegistrationCapacity()
	if err != nil || used != 4 || limit != maxDynamicClients || warning {
		t.Fatalf("capacity = %d/%d warning=%t err=%v", used, limit, warning, err)
	}
	if _, err := store.RegisterClient(ClientMetadata{ClientName: "New app", RedirectURIs: []string{"https://agent.test/cb"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"stale", "active", "expired", "recent"} {
		_, ok, err := store.RegisteredClient(id)
		want := id == "active" || id == "recent"
		if err != nil || ok != want {
			t.Errorf("client %s present=%t, want %t (err %v)", id, ok, want, err)
		}
	}
}

func TestMetadataFetcherFetchesAndCaches(t *testing.T) {
	requests := 0
	var clientID string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch r.URL.Path {
		case "/client.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"client_id":"` + clientID + `","client_name":"Remote Agent","redirect_uris":["https://agent.stepanel.test/cb"]}`))
		case "/html.json":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`{}`))
		case "/big.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(strings.Repeat(" ", maxClientMetadataBytes+1)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	clientID = server.URL + "/client.json"
	// Approve loopback for the test server and use its trusted client to
	// exercise parsing and caching.
	fetcher := NewMetadataFetcher(safehttp.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}})
	fetcher.client = server.Client()
	fetch := func(id string) (ClientMetadata, error) {
		return fetcher.fetchURL(context.Background(), id)
	}
	metadata, err := fetch(clientID)
	if err != nil || metadata.ClientName != "Remote Agent" {
		t.Fatalf("fetch = %+v %v", metadata, err)
	}
	if _, err := fetch(clientID); err != nil || requests != 1 {
		t.Fatalf("cached fetch made %d requests, err %v", requests, err)
	}
	for _, path := range []string{"/html.json", "/big.json", "/missing.json"} {
		if _, err := fetch(server.URL + path); err == nil {
			t.Errorf("%s was accepted", path)
		}
	}
}

func TestMetadataFetcherCoalescesAndBoundsConcurrentFetches(t *testing.T) {
	store, _ := openTestStore(t)
	var requests atomic.Int32
	entered := make(chan struct{}, 16)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandlers := func() { releaseOnce.Do(func() { close(release) }) }
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		entered <- struct{}{}
		<-release
		clientID := "https://" + r.Host + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_id":"` + clientID + `","client_name":"Agent","redirect_uris":["https://agent.stepanel.test/cb"]}`))
	}))
	defer server.Close()
	defer releaseHandlers()
	fetcher := NewMetadataFetcher(safehttp.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}})
	fetcher.client = server.Client()
	// This URL returns a valid document and concurrent calls should share one
	// outbound request.
	sharedID := server.URL + "/shared.json"
	sharedResults := make(chan error, 12)
	for i := 0; i < cap(sharedResults); i++ {
		go func() { _, err := fetcher.fetchURL(context.Background(), sharedID); sharedResults <- err }()
	}
	<-entered
	if got := requests.Load(); got != 1 {
		t.Fatalf("coalesced fetches sent %d requests", got)
	}
	releaseHandlers()
	for i := 0; i < cap(sharedResults); i++ {
		if err := <-sharedResults; err != nil {
			t.Fatal(err)
		}
	}

	// Use a fresh fetcher and block distinct metadata IDs. At most eight
	// outbound requests may execute; further unique work fails promptly.
	releaseDistinct := make(chan struct{})
	var releaseDistinctOnce sync.Once
	releaseDistinctHandlers := func() { releaseDistinctOnce.Do(func() { close(releaseDistinct) }) }
	var distinctRequests atomic.Int32
	distinctServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		distinctRequests.Add(1)
		entered <- struct{}{}
		<-releaseDistinct
		clientID := "https://" + r.Host + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_id":"` + clientID + `","client_name":"Agent","redirect_uris":["https://agent.stepanel.test/cb"]}`))
	}))
	defer distinctServer.Close()
	defer releaseDistinctHandlers()
	bounded := NewMetadataFetcher(safehttp.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}})
	bounded.client = distinctServer.Client()
	results := make(chan error, 9)
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("%s/%d.json", distinctServer.URL, i)
		go func(id string) { _, err := bounded.fetchURL(context.Background(), id); results <- err }(id)
	}
	for i := 0; i < 8; i++ {
		<-entered
	}
	if distinctRequests.Load() != 8 {
		t.Fatalf("active metadata requests = %d, want 8", distinctRequests.Load())
	}
	// An unavailable metadata service must not hold or exhaust the separate
	// single-connection control-plane pool while authorization handlers wait.
	databaseRead := make(chan error, 1)
	go func() { databaseRead <- store.DB.PingContext(context.Background()) }()
	select {
	case err := <-databaseRead:
		if err != nil {
			t.Fatalf("control-plane database access during metadata outage: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked metadata fetches prevented control-plane database access")
	}
	if _, err := bounded.fetchURL(context.Background(), distinctServer.URL+"/overflow.json"); err == nil {
		t.Fatal("metadata fetch beyond concurrency bound was accepted")
	}
	releaseDistinctHandlers()
	for i := 0; i < 8; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}
