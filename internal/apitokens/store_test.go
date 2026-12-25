package apitokens

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/oauth"
	_ "modernc.org/sqlite"
)

const tokenSchema = `
CREATE TABLE api_tokens (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    token_prefix TEXT NOT NULL,
    scopes TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    expires_at INTEGER,
    revoked_at INTEGER,
    oauth_grant_id TEXT NOT NULL DEFAULT '',
    audience TEXT NOT NULL DEFAULT ''
);
CREATE TABLE idempotency_records (
    principal       TEXT NOT NULL,
    operation       TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    state           TEXT NOT NULL,
    result          BLOB NOT NULL,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    PRIMARY KEY (principal, operation, idempotency_key)
);
`

func openStore(t *testing.T) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "tokens.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(oauth.Schema + tokenSchema); err != nil {
		t.Fatal(err)
	}
	return &Store{DB: db}
}

func TestCreateAuthenticateListRevoke(t *testing.T) {
	store := openStore(t)
	info, secret, err := store.CreateScoped("alice", " deploy ", nil, []string{"site:read", "deploy:write", "site:read", " "}, CustomerScopes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "stp_") || info.Prefix != secret[:12] || info.Name != "deploy" || strings.Join(info.Scopes, ",") != "deploy:write,site:read" {
		t.Fatalf("created %+v %q", info, secret)
	}
	username, scopes, legacy, ok := store.AuthenticateWithScopesAndLegacy(secret)
	if !ok || username != "alice" || legacy || strings.Join(scopes, ",") != "deploy:write,site:read" {
		t.Fatalf("authenticate = %q %v %v %v", username, scopes, legacy, ok)
	}
	if name, ok := store.Authenticate(secret); !ok || name != "alice" {
		t.Fatalf("Authenticate = %q %v", name, ok)
	}
	for _, bad := range []string{"", "stp_unknown", "nope_" + secret, "stp_" + strings.Repeat("a", 100)} {
		if _, ok := store.AuthenticateToken(bad); ok {
			t.Errorf("AuthenticateToken(%q) succeeded", bad)
		}
	}
	listed, err := store.List("alice")
	if err != nil || len(listed) != 1 || listed[0].ID != info.ID || listed[0].LegacyUnscoped {
		t.Fatalf("list = %+v %v", listed, err)
	}
	if err := store.Revoke("bob", info.ID); err == nil {
		t.Fatal("another user revoked the token")
	}
	if err := store.Revoke("alice", info.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Revoke("alice", info.ID); err == nil {
		t.Fatal("a revoked token was revoked again")
	}
	if _, ok := store.AuthenticateToken(secret); ok {
		t.Fatal("a revoked token authenticated")
	}
	if _, err := store.ActiveToken(info.ID); !errors.Is(err, ErrInactive) {
		t.Fatalf("ActiveToken after revoke = %v", err)
	}
	listed, err = store.List("alice")
	if err != nil || listed[0].RevokedAt == nil {
		t.Fatalf("list after revoke = %+v %v", listed, err)
	}
}

func TestCreateValidatesRequest(t *testing.T) {
	store := openStore(t)
	past := time.Now().Add(-time.Minute).Unix()
	future := time.Now().Add(time.Hour).Unix()
	for name, create := range map[string]func() error{
		"empty name":  func() error { _, _, err := store.Create("alice", "  ", nil); return err },
		"long name":   func() error { _, _, err := store.Create("alice", strings.Repeat("n", 81), nil); return err },
		"past expiry": func() error { _, _, err := store.Create("alice", "ci", &past); return err },
		"bad scope": func() error {
			_, _, err := store.CreateScoped("alice", "ci", nil, []string{"admin:operate"}, CustomerScopes)
			return err
		},
	} {
		if err := create(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	info, secret, err := store.CreateScoped("admin", "ops", &future, []string{"admin:read"}, AdminScopes)
	if err != nil || info.ExpiresAt == nil || *info.ExpiresAt != future {
		t.Fatalf("admin token = %+v %v", info, err)
	}
	if _, err := store.DB.Exec(`UPDATE api_tokens SET expires_at = ? WHERE id = ?`, past, info.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.AuthenticateToken(secret); ok {
		t.Fatal("an expired token authenticated")
	}
	listed, err := store.List("admin")
	if err != nil || listed[0].ExpiresAt == nil {
		t.Fatalf("list = %+v %v", listed, err)
	}
	var unavailable *Store
	if _, _, err := unavailable.CreateScoped("alice", "ci", nil, nil, CustomerScopes); err == nil {
		t.Fatal("a nil store created a token")
	}
	if _, _, err := unavailable.CreateScopedIdempotent("alice", "ci", nil, nil, CustomerScopes, "op", "key"); err == nil {
		t.Fatal("a nil store created an idempotent token")
	}
	if _, ok := unavailable.AuthenticateToken("stp_x"); ok {
		t.Fatal("a nil store authenticated a token")
	}
	if _, err := unavailable.ActiveToken("id"); err == nil {
		t.Fatal("a nil store returned an active token")
	}
	if err := unavailable.RevokeIdempotent("alice", "id", "op", "key"); err == nil {
		t.Fatal("a nil store revoked a token")
	}
	if err := unavailable.RevokeAll("alice"); err != nil {
		t.Fatal(err)
	}
	if count, err := unavailable.RevokeLegacyUnscoped(); err != nil || count != 0 {
		t.Fatalf("nil RevokeLegacyUnscoped = %d %v", count, err)
	}
	if _, err := store.ActiveToken(" "); !errors.Is(err, ErrInactive) {
		t.Fatalf("ActiveToken(blank) = %v", err)
	}
}

func TestIdempotentCreateAndRevoke(t *testing.T) {
	store := openStore(t)
	if _, _, err := store.CreateScopedIdempotent("alice", "ci", nil, []string{"site:read"}, CustomerScopes, "token.create", "k1"); err == nil {
		t.Fatal("an idempotent token was created without a sealing key")
	}
	if err := store.ConfigureIdempotencyKey(" "); err == nil {
		t.Fatal("an empty idempotency key was accepted")
	}
	if err := store.ConfigureIdempotencyKey("current-key-0123456789abcdef0123456789"); err != nil {
		t.Fatal(err)
	}
	first, secret, err := store.CreateScopedIdempotent("alice", "ci", nil, []string{"site:read"}, CustomerScopes, "token.create", "k1")
	if err != nil {
		t.Fatal(err)
	}
	replay, replaySecret, err := store.CreateScopedIdempotent("alice", " ci ", nil, []string{"site:read"}, CustomerScopes, "token.create", "k1")
	if err != nil || replay.ID != first.ID || replaySecret != secret {
		t.Fatalf("replay = %+v %q %v", replay, replaySecret, err)
	}
	if _, _, err := store.CreateScopedIdempotent("alice", "other", nil, nil, CustomerScopes, "token.create", "k1"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("reused key for another request = %v", err)
	}
	if _, _, err := store.CreateScopedIdempotent("alice", "", nil, nil, CustomerScopes, "token.create", "k2"); err == nil {
		t.Fatal("an invalid idempotent request was accepted")
	}
	if _, err := store.DB.Exec(`INSERT INTO idempotency_records VALUES ('alice', 'token.create', 'busy', ?, 'pending', X'', ?, ?)`, "hash", time.Now().Unix(), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	requestHash, err := store.idempotencyHash("token.create", "alice", struct {
		Name      string   `json:"name"`
		ExpiresAt *int64   `json:"expires_at"`
		Scopes    []string `json:"scopes"`
	}{"ci", nil, []string{"site:read"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.Exec(`UPDATE idempotency_records SET request_hash = ? WHERE idempotency_key = 'busy'`, requestHash); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateScopedIdempotent("alice", "ci", nil, []string{"site:read"}, CustomerScopes, "token.create", "busy"); !errors.Is(err, ErrIdempotencyInFlight) {
		t.Fatalf("in-flight key = %v", err)
	}

	if err := store.RevokeIdempotent("alice", first.ID, "token.revoke", "r1"); err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeIdempotent("alice", first.ID, "token.revoke", "r1"); err != nil {
		t.Fatalf("revocation replay = %v", err)
	}
	if err := store.RevokeIdempotent("alice", "other-id", "token.revoke", "r1"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("revocation key reuse = %v", err)
	}
	if err := store.RevokeIdempotent("alice", first.ID, "token.revoke", "r2"); err == nil {
		t.Fatal("an already revoked token was revoked again")
	}
}

func TestIdempotencyKeyRotationAndPruning(t *testing.T) {
	store := openStore(t)
	const oldKey, newKey = "old-key-0123456789abcdef0123456789abcd", "new-key-0123456789abcdef0123456789abcd"
	if err := store.ConfigureIdempotencyKey(oldKey); err != nil {
		t.Fatal(err)
	}
	if count, err := store.ResealRotatedIdempotencyResults(); err != nil || count != 0 {
		t.Fatalf("reseal without previous keys = %d %v", count, err)
	}
	_, secret, err := store.CreateScopedIdempotent("alice", "ci", nil, nil, CustomerScopes, "token.create", "k1")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ConfigureIdempotencyKey(newKey, oldKey); err != nil {
		t.Fatal(err)
	}
	if count, err := store.ResealRotatedIdempotencyResults(); err != nil || count != 1 {
		t.Fatalf("reseal = %d %v", count, err)
	}
	if err := store.ConfigureIdempotencyKey(newKey); err != nil {
		t.Fatal(err)
	}
	if _, replay, err := store.CreateScopedIdempotent("alice", "ci", nil, nil, CustomerScopes, "token.create", "k1"); err != nil || replay != secret {
		t.Fatalf("replay after rotation = %q %v", replay, err)
	}
	if err := store.ConfigureIdempotencyKey("unrelated-key-0123456789abcdef012345", "other-previous-key-0123456789abcdef01"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResealRotatedIdempotencyResults(); err == nil {
		t.Fatal("a result sealed under an unknown key was resealed")
	}
	if _, _, err := store.CreateScopedIdempotent("alice", "ci", nil, nil, CustomerScopes, "token.create", "k1"); err == nil {
		t.Fatal("a result sealed under an unknown key was opened")
	}

	old := time.Now().Add(-IdempotencyRetention - time.Hour).Unix()
	if _, err := store.DB.Exec(`UPDATE idempotency_records SET created_at = ?`, old); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneExpiredIdempotency(store.DB, time.Now())
	if err != nil || removed != 1 {
		t.Fatalf("prune = %d %v", removed, err)
	}
}

func TestAgentTokensFollowTheirConnection(t *testing.T) {
	store := openStore(t)
	now := time.Now().Unix()
	if _, err := store.DB.Exec(`INSERT INTO oauth_grants (id, username, client_id, client_name, scopes, resource, created_at, last_used_at) VALUES ('g1', 'alice', 'c', 'Claude', 'stepanel:read', 'https://panel.test/mcp', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	insert := func(id, hash, grant string, expires int64) {
		t.Helper()
		if _, err := store.DB.Exec(`INSERT INTO api_tokens (id, username, name, token_hash, token_prefix, scopes, created_at, expires_at, oauth_grant_id, audience) VALUES (?, 'alice', 'agent', ?, 'stp_', 'site:read', ?, ?, ?, ?)`,
			id, hash, now, expires, grant, map[bool]string{true: "https://panel.test/mcp"}[grant != ""]); err != nil {
			t.Fatal(err)
		}
	}
	insert("agent", "h1", "g1", now-60)
	insert("plain", "h2", "", now-60)
	token, err := store.ActiveToken("agent")
	if err != nil || token.GrantID != "g1" || token.Audience != "https://panel.test/mcp" || token.LegacyUnscoped() {
		t.Fatalf("expired agent token with a live connection = %+v %v", token, err)
	}
	if _, err := store.ActiveToken("plain"); !errors.Is(err, ErrInactive) {
		t.Fatalf("expired plain token = %v", err)
	}
	if listed, err := store.List("alice"); err != nil || len(listed) != 1 || listed[0].ID != "plain" {
		t.Fatalf("list shows agent tokens: %+v %v", listed, err)
	}
	if err := store.RevokeAll("alice"); err != nil {
		t.Fatal(err)
	}
	var revoked sql.NullInt64
	if err := store.DB.QueryRow(`SELECT revoked_at FROM oauth_grants WHERE id = 'g1'`).Scan(&revoked); err != nil || !revoked.Valid {
		t.Fatalf("connection after RevokeAll = %v %v", revoked, err)
	}
	if _, err := store.ActiveToken("agent"); !errors.Is(err, ErrInactive) {
		t.Fatalf("agent token after RevokeAll = %v", err)
	}
}

func TestRevokeLegacyUnscoped(t *testing.T) {
	store := openStore(t)
	legacy, secret, err := store.CreateScoped("alice", "old", nil, nil, CustomerScopes)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, legacyFlag, ok := store.AuthenticateWithScopesAndLegacy(secret); !ok || !legacyFlag {
		t.Fatal("an unscoped token was not reported as legacy")
	}
	if _, _, err := store.CreateScoped("alice", "new", nil, []string{"site:read"}, CustomerScopes); err != nil {
		t.Fatal(err)
	}
	count, err := store.RevokeLegacyUnscoped()
	if err != nil || count != 1 {
		t.Fatalf("RevokeLegacyUnscoped = %d %v", count, err)
	}
	if _, err := store.ActiveToken(legacy.ID); !errors.Is(err, ErrInactive) {
		t.Fatalf("legacy token after cutoff = %v", err)
	}
	if _, err := store.DB.Exec(`DROP TABLE api_tokens`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List("alice"); err == nil {
		t.Fatal("List succeeded without its table")
	}
	if _, err := store.ActiveToken("x"); err == nil || errors.Is(err, ErrInactive) {
		t.Fatalf("ActiveToken without its table = %v", err)
	}
}
