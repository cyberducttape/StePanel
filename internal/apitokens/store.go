// Package apitokens stores API tokens: the hashed bearer secrets users create
// for automation and the short-lived access tokens issued to AI agents, plus
// the sealed results that make token creation and revocation idempotent.
package apitokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/encryptionformat"
	"github.com/cyberducttape/StePanel/internal/secretbox"
	"github.com/cyberducttape/StePanel/internal/sqliteutil"
)

// Info describes a token as its owner sees it; the secret is never stored.
type Info struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Prefix          string   `json:"prefix"`
	CreatedAt       int64    `json:"created_at"`
	ExpiresAt       *int64   `json:"expires_at,omitempty"`
	RevokedAt       *int64   `json:"revoked_at,omitempty"`
	Scopes          []string `json:"scopes,omitempty"`
	LegacyUnscoped  bool     `json:"legacy_unscoped"`             // True for pre-scope tokens (god-mode for backward compat)
	DeprecatedAt    *int64   `json:"deprecated_at,omitempty"`     // When legacy status detected
	LegacyExpiresAt *int64   `json:"legacy_expires_at,omitempty"` // Host-wide hard cutoff for legacy tokens
}

// Store persists tokens in the control-plane database's api_tokens table.
type Store struct {
	DB             *sql.DB
	idempotencyBox *secretbox.Box
}

// ConfigureIdempotencyKey seals idempotent results under masterKey. Results
// sealed under a previous key (newest first) still open, and
// ResealRotatedIdempotencyResults re-seals them under masterKey.
func (s *Store) ConfigureIdempotencyKey(masterKey string, previous ...string) error {
	if strings.TrimSpace(masterKey) == "" {
		return errors.New("API token idempotency requires STEPANEL_ACCOUNT_KEY")
	}
	box, err := secretbox.NewWithPrevious([]byte(masterKey), encryptionformat.KeyBytes(previous), "api-token-idempotency")
	if err != nil {
		return err
	}
	s.idempotencyBox = box
	return nil
}

// ResealRotatedIdempotencyResults re-seals, under the current key, every
// stored idempotent result that opens only with a previous key. Records are
// kept indefinitely, so a retry of a request first sent before the rotation
// must still find its result after the previous key is retired.
func (s *Store) ResealRotatedIdempotencyResults() (int, error) {
	if s.idempotencyBox == nil || !s.idempotencyBox.HasPrevious() {
		return 0, nil
	}
	tx, err := sqliteutil.BeginImmediate(context.Background(), s.DB)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT principal, operation, idempotency_key, result FROM idempotency_records WHERE state = 'completed' AND length(result) > 0`)
	if err != nil {
		return 0, fmt.Errorf("read idempotency records: %w", err)
	}
	type record struct {
		principal, operation, key string
		result                    []byte
	}
	var stale []record
	for rows.Next() {
		var item record
		if err := rows.Scan(&item.principal, &item.operation, &item.key, &item.result); err != nil {
			rows.Close()
			return 0, err
		}
		plain, previous, err := s.idempotencyBox.OpenReportingPrevious(item.result, item.principal, item.operation, item.key)
		if err != nil {
			rows.Close()
			return 0, fmt.Errorf("idempotent result for %s/%s opens with neither the current nor a previous key: %w", item.principal, item.operation, err)
		}
		if previous {
			item.result = plain
			stale = append(stale, item)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read idempotency records: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, item := range stale {
		sealed, err := s.idempotencyBox.Seal(item.result, item.principal, item.operation, item.key)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE idempotency_records SET result = ? WHERE principal = ? AND operation = ? AND idempotency_key = ?`, sealed, item.principal, item.operation, item.key); err != nil {
			return 0, fmt.Errorf("re-seal idempotent result: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(stale), nil
}

// IdempotencyRetention bounds how long an idempotent token result is
// kept. A completed result holds the issued token secret (sealed); tokens are
// otherwise stored only as hashes, so the replay window is kept to what a
// client retry needs rather than kept forever.
const IdempotencyRetention = 24 * time.Hour

// PruneExpiredIdempotency deletes idempotency records older than the
// retention window, so their sealed token secrets do not outlive it.
func PruneExpiredIdempotency(execer interface {
	Exec(string, ...any) (sql.Result, error)
}, now time.Time) (int64, error) {
	result, err := execer.Exec(`DELETE FROM idempotency_records WHERE created_at < ?`, now.Add(-IdempotencyRetention).Unix())
	if err != nil {
		return 0, fmt.Errorf("prune expired idempotency records: %w", err)
	}
	return result.RowsAffected()
}

var (
	ErrIdempotencyConflict = errors.New("idempotency key was reused for a different request")
	ErrIdempotencyInFlight = errors.New("idempotent operation is already in progress")
)

type idempotencyResult struct {
	Item   Info   `json:"metadata"`
	Secret string `json:"token"`
}

func (s *Store) idempotencyHash(operation, principal string, request any) (string, error) {
	data, err := json.Marshal(struct {
		Operation string `json:"operation"`
		Principal string `json:"principal"`
		Request   any    `json:"request"`
	}{operation, principal, request})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func (s *Store) sealIdempotencyResult(result []byte, principal, operation, key string) ([]byte, error) {
	if s.idempotencyBox == nil {
		return nil, errors.New("idempotent API token mutations require STEPANEL_ACCOUNT_KEY")
	}
	return s.idempotencyBox.Seal(result, principal, operation, key)
}

func (s *Store) openIdempotencyResult(result []byte, principal, operation, key string) ([]byte, error) {
	if s.idempotencyBox == nil {
		return nil, errors.New("idempotent API token result key is unavailable")
	}
	return s.idempotencyBox.Open(result, principal, operation, key)
}

func (s *Store) lookupIdempotency(tx *sql.Tx, principal, operation, key, requestHash string) (bool, []byte, error) {
	var storedHash, state string
	var result []byte
	err := tx.QueryRow(`SELECT request_hash, state, result FROM idempotency_records WHERE principal = ? AND operation = ? AND idempotency_key = ?`, principal, operation, key).Scan(&storedHash, &state, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if storedHash != requestHash {
		return true, nil, ErrIdempotencyConflict
	}
	if state != "completed" {
		return true, nil, ErrIdempotencyInFlight
	}
	return true, result, nil
}

func (s *Store) beginIdempotency(tx *sql.Tx, principal, operation, key, requestHash string) (bool, error) {
	// An expired record no longer replays: the key starts a new request.
	if _, err := PruneExpiredIdempotency(tx, time.Now()); err != nil {
		return false, err
	}
	now := time.Now().Unix()
	result, err := tx.Exec(`INSERT INTO idempotency_records (principal, operation, idempotency_key, request_hash, state, result, created_at, updated_at) VALUES (?, ?, ?, ?, 'pending', X'', ?, ?) ON CONFLICT(principal, operation, idempotency_key) DO NOTHING`, principal, operation, key, requestHash, now, now)
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	return inserted == 1, err
}

// Create issues a customer token with no scopes (legacy full access).
func (s *Store) Create(username, name string, expiresAt *int64) (Info, string, error) {
	return s.CreateScoped(username, name, expiresAt, nil, CustomerScopes)
}

// AdminScopes are the capabilities an administrator token can carry.
var AdminScopes = map[string]bool{"admin:read": true, "admin:operate": true}

// CustomerScopes are the capabilities a customer automation token (a
// CI/CD pipeline, a deploy script) can be granted. They are deliberately
// narrower than what a logged-in customer browser session can do: a leaked
// deploy token should not, for example, carry the ability to restore a
// backup or rewrite a database.
var CustomerScopes = map[string]bool{
	"site:read":         true,
	"site:deploy":       true,
	"deploy:write":      true,
	"environment:read":  true,
	"environment:write": true,
	"backup:read":       true,
	"backup:create":     true,
	"backup:restore":    true,
	"database:read":     true,
	"database:write":    true,
	"redis:read":        true,
	"redis:write":       true,
	"ssh:read":          true,
	"ssh:write":         true,
	"logs:read":         true,
	"files:read":        true,
	"files:write":       true,
}

func normalizeTokenScopes(scopes []string, allowed map[string]bool) (string, []string, error) {
	set := map[string]bool{}
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if !allowed[scope] {
			return "", nil, errors.New("unsupported API token scope")
		}
		set[scope] = true
	}
	normalized := make([]string, 0, len(set))
	for scope := range set {
		normalized = append(normalized, scope)
	}
	sort.Strings(normalized)
	return strings.Join(normalized, ","), normalized, nil
}

// CreateScoped issues a token limited to scopes, each of which must be in
// allowed, and returns its metadata and the one-time secret.
func (s *Store) CreateScoped(username, name string, expiresAt *int64, scopes []string, allowed map[string]bool) (Info, string, error) {
	if s == nil || s.DB == nil {
		return Info{}, "", errors.New("API token store is unavailable")
	}
	name = strings.TrimSpace(name)
	scopeText, normalizedScopes, err := validateTokenRequest(name, expiresAt, scopes, allowed)
	if err != nil {
		return Info{}, "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Info{}, "", err
	}
	secret := "stp_" + base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(secret))
	hash := hex.EncodeToString(digest[:])
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return Info{}, "", err
	}
	id := hex.EncodeToString(idBytes)
	now := time.Now().Unix()
	_, err = s.DB.Exec(`INSERT INTO api_tokens (id, username, name, token_hash, token_prefix, scopes, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, username, name, hash, secret[:12], scopeText, now, expiresAt)
	if err != nil {
		return Info{}, "", err
	}
	return Info{ID: id, Name: name, Prefix: secret[:12], CreatedAt: now, ExpiresAt: expiresAt, Scopes: normalizedScopes}, secret, nil
}

func validateTokenRequest(name string, expiresAt *int64, scopes []string, allowed map[string]bool) (string, []string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return "", nil, errors.New("token name must be 1-80 characters")
	}
	if expiresAt != nil && *expiresAt <= time.Now().Unix() {
		return "", nil, errors.New("token expiry must be in the future")
	}
	scopeText, normalizedScopes, err := normalizeTokenScopes(scopes, allowed)
	if err != nil {
		return "", nil, err
	}
	return scopeText, normalizedScopes, nil
}

// CreateScopedIdempotent is CreateScoped keyed by an idempotency key: a
// retry of the same request returns the original token and secret.
func (s *Store) CreateScopedIdempotent(username, name string, expiresAt *int64, scopes []string, allowed map[string]bool, operation, key string) (Info, string, error) {
	if s == nil || s.DB == nil {
		return Info{}, "", errors.New("API token store is unavailable")
	}
	name = strings.TrimSpace(name)
	scopeText, normalizedScopes, err := validateTokenRequest(name, expiresAt, scopes, allowed)
	if err != nil {
		return Info{}, "", err
	}
	requestHash, err := s.idempotencyHash(operation, username, struct {
		Name      string   `json:"name"`
		ExpiresAt *int64   `json:"expires_at"`
		Scopes    []string `json:"scopes"`
	}{name, expiresAt, normalizedScopes})
	if err != nil {
		return Info{}, "", err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return Info{}, "", err
	}
	defer tx.Rollback()
	inserted, err := s.beginIdempotency(tx, username, operation, key, requestHash)
	if err != nil {
		return Info{}, "", err
	}
	if inserted {
		// The record was created by this transaction; it is not a replay.
	} else {
		existing, storedResult, err := s.lookupIdempotency(tx, username, operation, key, requestHash)
		if err != nil {
			return Info{}, "", err
		}
		if existing {
			plain, err := s.openIdempotencyResult(storedResult, username, operation, key)
			if err != nil {
				return Info{}, "", fmt.Errorf("open idempotent token result: %w", err)
			}
			var response idempotencyResult
			if err := json.Unmarshal(plain, &response); err != nil {
				return Info{}, "", fmt.Errorf("decode idempotent token result: %w", err)
			}
			return response.Item, response.Secret, nil
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Info{}, "", err
	}
	secret := "stp_" + base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(secret))
	hash := hex.EncodeToString(digest[:])
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return Info{}, "", err
	}
	id := hex.EncodeToString(idBytes)
	now := time.Now().Unix()
	item := Info{ID: id, Name: name, Prefix: secret[:12], CreatedAt: now, ExpiresAt: expiresAt, Scopes: normalizedScopes}
	if _, err := tx.Exec(`INSERT INTO api_tokens (id, username, name, token_hash, token_prefix, scopes, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, username, name, hash, secret[:12], scopeText, now, expiresAt); err != nil {
		return Info{}, "", err
	}
	plain, err := json.Marshal(idempotencyResult{Item: item, Secret: secret})
	if err != nil {
		return Info{}, "", err
	}
	sealed, err := s.sealIdempotencyResult(plain, username, operation, key)
	if err != nil {
		return Info{}, "", err
	}
	if _, err := tx.Exec(`UPDATE idempotency_records SET state = 'completed', result = ?, updated_at = ? WHERE principal = ? AND operation = ? AND idempotency_key = ? AND request_hash = ?`, sealed, time.Now().Unix(), username, operation, key, requestHash); err != nil {
		return Info{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return Info{}, "", err
	}
	return item, secret, nil
}

// Authenticate returns the username of an active token.
func (s *Store) Authenticate(secret string) (string, bool) {
	username, _, ok := s.AuthenticateWithScopes(secret)
	return username, ok
}

// AuthenticateWithScopes returns the username and scopes of an active token.
func (s *Store) AuthenticateWithScopes(secret string) (string, []string, bool) {
	username, scopes, _, ok := s.AuthenticateWithScopesAndLegacy(secret)
	return username, scopes, ok
}

// Identity is an authenticated, currently valid API token.
type Identity struct {
	ID       string
	Username string
	Scopes   []string
	// GrantID names the OAuth connection that issued an AI agent's access
	// token; empty for tokens a user created.
	GrantID string
	// Audience is the only resource an agent's access token is valid for
	// (the MCP endpoint); empty for tokens a user created.
	Audience string
}

// LegacyUnscoped reports a pre-scope-enforcement token with no scopes.
func (t Identity) LegacyUnscoped() bool { return len(t.Scopes) == 0 }

// ErrInactive reports that a token no longer exists, was revoked, or
// has expired.
var ErrInactive = errors.New("API token is revoked, expired, or no longer exists")

// AuthenticateWithScopesAndLegacy returns username, scopes, isLegacyUnscoped, and whether auth succeeded
func (s *Store) AuthenticateWithScopesAndLegacy(secret string) (string, []string, bool, bool) {
	token, ok := s.AuthenticateToken(secret)
	return token.Username, token.Scopes, token.LegacyUnscoped(), ok
}

// AuthenticateToken resolves a bearer secret to an active token.
func (s *Store) AuthenticateToken(secret string) (Identity, bool) {
	if s == nil || s.DB == nil || !strings.HasPrefix(secret, "stp_") || len(secret) > 100 {
		return Identity{}, false
	}
	digest := sha256.Sum256([]byte(secret))
	token, err := s.activeTokenWhere(`token_hash = ?`, hex.EncodeToString(digest[:]), false)
	return token, err == nil
}

// ActiveToken re-reads a token by ID, so work authorized by a token (such as
// a queued site operation) can be refused after the token is revoked. An AI
// agent's access token lives an hour; work it queued stays authorized after
// that while the agent's connection is still in place, and stops when the
// connection is revoked.
func (s *Store) ActiveToken(id string) (Identity, error) {
	if s == nil || s.DB == nil {
		return Identity{}, errors.New("API token store is unavailable")
	}
	if strings.TrimSpace(id) == "" {
		return Identity{}, ErrInactive
	}
	return s.activeTokenWhere(`id = ?`, id, true)
}

func (s *Store) activeTokenWhere(condition, value string, grantExtendsExpiry bool) (Identity, error) {
	var token Identity
	var scopeText string
	var expiresAt, revokedAt sql.NullInt64
	var grantLive bool
	err := s.DB.QueryRow(`SELECT t.id, t.username, t.scopes, t.expires_at, t.revoked_at, t.oauth_grant_id, t.audience, g.id IS NOT NULL AND g.revoked_at IS NULL
		FROM api_tokens t LEFT JOIN oauth_grants g ON t.oauth_grant_id <> '' AND g.id = t.oauth_grant_id WHERE t.`+condition, value).
		Scan(&token.ID, &token.Username, &scopeText, &expiresAt, &revokedAt, &token.GrantID, &token.Audience, &grantLive)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrInactive
	}
	if err != nil {
		return Identity{}, fmt.Errorf("read API token: %w", err)
	}
	if revokedAt.Valid || token.GrantID != "" && !grantLive {
		return Identity{}, ErrInactive
	}
	if expiresAt.Valid && expiresAt.Int64 <= time.Now().Unix() && !(grantExtendsExpiry && token.GrantID != "") {
		return Identity{}, ErrInactive
	}
	for _, scope := range strings.Split(scopeText, ",") {
		if strings.TrimSpace(scope) != "" {
			token.Scopes = append(token.Scopes, strings.TrimSpace(scope))
		}
	}
	return token, nil
}

// List returns the tokens a user created, newest first.
func (s *Store) List(username string) ([]Info, error) {
	// AI agents' short-lived access tokens are managed as connections
	// (oauth_grants), not listed one by one.
	rows, err := s.DB.Query(`SELECT id, name, token_prefix, scopes, created_at, expires_at, revoked_at FROM api_tokens WHERE username = ? AND oauth_grant_id = '' ORDER BY created_at DESC`, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Info
	for rows.Next() {
		var item Info
		var scopeText string
		var expiresAt, revokedAt sql.NullInt64
		if err := rows.Scan(&item.ID, &item.Name, &item.Prefix, &scopeText, &item.CreatedAt, &expiresAt, &revokedAt); err != nil {
			return nil, err
		}
		for _, scope := range strings.Split(scopeText, ",") {
			if strings.TrimSpace(scope) != "" {
				item.Scopes = append(item.Scopes, strings.TrimSpace(scope))
			}
		}
		// Mark tokens created before scope enforcement was added (empty scopes = full access)
		item.LegacyUnscoped = len(item.Scopes) == 0
		if expiresAt.Valid {
			item.ExpiresAt = &expiresAt.Int64
		}
		if revokedAt.Valid {
			item.RevokedAt = &revokedAt.Int64
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// Revoke revokes one of username's active tokens.
func (s *Store) Revoke(username, id string) error {
	result, err := s.DB.Exec(`UPDATE api_tokens SET revoked_at = unixepoch() WHERE id = ? AND username = ? AND revoked_at IS NULL`, id, username)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("token not found or already revoked")
	}
	return nil
}

// RevokeIdempotent is Revoke keyed by an idempotency key.
func (s *Store) RevokeIdempotent(username, id, operation, key string) error {
	if s == nil || s.DB == nil {
		return errors.New("API token store is unavailable")
	}
	requestHash, err := s.idempotencyHash(operation, username, struct {
		ID string `json:"id"`
	}{id})
	if err != nil {
		return err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	inserted, err := s.beginIdempotency(tx, username, operation, key, requestHash)
	if err != nil {
		return err
	}
	if !inserted {
		existing, storedResult, err := s.lookupIdempotency(tx, username, operation, key, requestHash)
		if err != nil {
			return err
		}
		if existing {
			if _, err := s.openIdempotencyResult(storedResult, username, operation, key); err != nil {
				return fmt.Errorf("open idempotent revocation result: %w", err)
			}
			return nil
		}
	}
	execResult, err := tx.Exec(`UPDATE api_tokens SET revoked_at = unixepoch() WHERE id = ? AND username = ? AND revoked_at IS NULL`, id, username)
	if err != nil {
		return err
	}
	count, err := execResult.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("token not found or already revoked")
	}
	sealed, err := s.sealIdempotencyResult([]byte(`{}`), username, operation, key)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE idempotency_records SET state = 'completed', result = ?, updated_at = ? WHERE principal = ? AND operation = ? AND idempotency_key = ? AND request_hash = ?`, sealed, time.Now().Unix(), username, operation, key, requestHash); err != nil {
		return err
	}
	return tx.Commit()
}

// RevokeAll revokes every token and AI agent connection of username.
func (s *Store) RevokeAll(username string) error {
	if s == nil || s.DB == nil {
		return nil
	}
	// One transaction: a removed login keeps neither its tokens nor its AI
	// agent connections (whose refresh tokens could otherwise mint more).
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE api_tokens SET revoked_at = unixepoch() WHERE username = ? AND revoked_at IS NULL`, username); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM oauth_refresh_tokens WHERE grant_id IN (SELECT id FROM oauth_grants WHERE username = ?)`, username); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE oauth_grants SET revoked_at = unixepoch() WHERE username = ? AND revoked_at IS NULL`, username); err != nil {
		return err
	}
	return tx.Commit()
}

// RevokeLegacyUnscoped revokes every active token without scopes. It is used
// only after the legacy-token hard cutoff has passed.
func (s *Store) RevokeLegacyUnscoped() (int64, error) {
	if s == nil || s.DB == nil {
		return 0, nil
	}
	result, err := s.DB.Exec(`UPDATE api_tokens SET revoked_at = unixepoch() WHERE (scopes IS NULL OR TRIM(scopes) = '') AND revoked_at IS NULL`)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
