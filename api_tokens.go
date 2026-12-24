package stepanel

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
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/secretbox"
)

type apiTokenInfo struct {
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

type apiTokenStore struct {
	db             *sql.DB
	idempotencyBox *secretbox.Box
}

// configureIdempotencyKey seals idempotent results under masterKey. Results
// sealed under a previous key (newest first) still open, and
// resealRotatedIdempotencyResults re-seals them under masterKey.
func (s *apiTokenStore) configureIdempotencyKey(masterKey string, previous ...string) error {
	if strings.TrimSpace(masterKey) == "" {
		return errors.New("API token idempotency requires STEPANEL_ACCOUNT_KEY")
	}
	box, err := secretbox.NewWithPrevious([]byte(masterKey), keyBytes(previous), "api-token-idempotency")
	if err != nil {
		return err
	}
	s.idempotencyBox = box
	return nil
}

// resealRotatedIdempotencyResults re-seals, under the current key, every
// stored idempotent result that opens only with a previous key. Records are
// kept indefinitely, so a retry of a request first sent before the rotation
// must still find its result after the previous key is retired.
func (s *apiTokenStore) resealRotatedIdempotencyResults() (int, error) {
	if s.idempotencyBox == nil || !s.idempotencyBox.HasPrevious() {
		return 0, nil
	}
	tx, err := beginImmediate(context.Background(), s.db)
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

// apiTokenIdempotencyRetention bounds how long an idempotent token result is
// kept. A completed result holds the issued token secret (sealed); tokens are
// otherwise stored only as hashes, so the replay window is kept to what a
// client retry needs rather than kept forever.
const apiTokenIdempotencyRetention = 24 * time.Hour

// pruneExpiredIdempotency deletes idempotency records older than the
// retention window, so their sealed token secrets do not outlive it.
func pruneExpiredIdempotency(execer interface {
	Exec(string, ...any) (sql.Result, error)
}, now time.Time) (int64, error) {
	result, err := execer.Exec(`DELETE FROM idempotency_records WHERE created_at < ?`, now.Add(-apiTokenIdempotencyRetention).Unix())
	if err != nil {
		return 0, fmt.Errorf("prune expired idempotency records: %w", err)
	}
	return result.RowsAffected()
}

var (
	errIdempotencyConflict = errors.New("idempotency key was reused for a different request")
	errIdempotencyInFlight = errors.New("idempotent operation is already in progress")
)

type apiTokenIdempotencyResult struct {
	Item   apiTokenInfo `json:"metadata"`
	Secret string       `json:"token"`
}

func (s *apiTokenStore) idempotencyHash(operation, principal string, request any) (string, error) {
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

func (s *apiTokenStore) sealIdempotencyResult(result []byte, principal, operation, key string) ([]byte, error) {
	if s.idempotencyBox == nil {
		return nil, errors.New("idempotent API token mutations require STEPANEL_ACCOUNT_KEY")
	}
	return s.idempotencyBox.Seal(result, principal, operation, key)
}

func (s *apiTokenStore) openIdempotencyResult(result []byte, principal, operation, key string) ([]byte, error) {
	if s.idempotencyBox == nil {
		return nil, errors.New("idempotent API token result key is unavailable")
	}
	return s.idempotencyBox.Open(result, principal, operation, key)
}

func (s *apiTokenStore) lookupIdempotency(tx *sql.Tx, principal, operation, key, requestHash string) (bool, []byte, error) {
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
		return true, nil, errIdempotencyConflict
	}
	if state != "completed" {
		return true, nil, errIdempotencyInFlight
	}
	return true, result, nil
}

func (s *apiTokenStore) beginIdempotency(tx *sql.Tx, principal, operation, key, requestHash string) (bool, error) {
	// An expired record no longer replays: the key starts a new request.
	if _, err := pruneExpiredIdempotency(tx, time.Now()); err != nil {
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

func (s *apiTokenStore) create(username, name string, expiresAt *int64) (apiTokenInfo, string, error) {
	return s.createScoped(username, name, expiresAt, nil, customerAPIScopes)
}

var adminAPIScopes = map[string]bool{"admin:read": true, "admin:operate": true}

// customerAPIScopes are the capabilities a customer automation token (a
// CI/CD pipeline, a deploy script) can be granted. They are deliberately
// narrower than what a logged-in customer browser session can do: a leaked
// deploy token should not, for example, carry the ability to restore a
// backup or rewrite a database.
var customerAPIScopes = map[string]bool{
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

func (s *apiTokenStore) createScoped(username, name string, expiresAt *int64, scopes []string, allowed map[string]bool) (apiTokenInfo, string, error) {
	if s == nil || s.db == nil {
		return apiTokenInfo{}, "", errors.New("API token store is unavailable")
	}
	name = strings.TrimSpace(name)
	scopeText, normalizedScopes, err := validateTokenRequest(name, expiresAt, scopes, allowed)
	if err != nil {
		return apiTokenInfo{}, "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return apiTokenInfo{}, "", err
	}
	secret := "stp_" + base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(secret))
	hash := hex.EncodeToString(digest[:])
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return apiTokenInfo{}, "", err
	}
	id := hex.EncodeToString(idBytes)
	now := time.Now().Unix()
	_, err = s.db.Exec(`INSERT INTO api_tokens (id, username, name, token_hash, token_prefix, scopes, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, username, name, hash, secret[:12], scopeText, now, expiresAt)
	if err != nil {
		return apiTokenInfo{}, "", err
	}
	return apiTokenInfo{ID: id, Name: name, Prefix: secret[:12], CreatedAt: now, ExpiresAt: expiresAt, Scopes: normalizedScopes}, secret, nil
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

func (s *apiTokenStore) createScopedIdempotent(username, name string, expiresAt *int64, scopes []string, allowed map[string]bool, operation, key string) (apiTokenInfo, string, error) {
	if s == nil || s.db == nil {
		return apiTokenInfo{}, "", errors.New("API token store is unavailable")
	}
	name = strings.TrimSpace(name)
	scopeText, normalizedScopes, err := validateTokenRequest(name, expiresAt, scopes, allowed)
	if err != nil {
		return apiTokenInfo{}, "", err
	}
	requestHash, err := s.idempotencyHash(operation, username, struct {
		Name      string   `json:"name"`
		ExpiresAt *int64   `json:"expires_at"`
		Scopes    []string `json:"scopes"`
	}{name, expiresAt, normalizedScopes})
	if err != nil {
		return apiTokenInfo{}, "", err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return apiTokenInfo{}, "", err
	}
	defer tx.Rollback()
	inserted, err := s.beginIdempotency(tx, username, operation, key, requestHash)
	if err != nil {
		return apiTokenInfo{}, "", err
	}
	if inserted {
		// The record was created by this transaction; it is not a replay.
	} else {
		existing, storedResult, err := s.lookupIdempotency(tx, username, operation, key, requestHash)
		if err != nil {
			return apiTokenInfo{}, "", err
		}
		if existing {
			plain, err := s.openIdempotencyResult(storedResult, username, operation, key)
			if err != nil {
				return apiTokenInfo{}, "", fmt.Errorf("open idempotent token result: %w", err)
			}
			var response apiTokenIdempotencyResult
			if err := json.Unmarshal(plain, &response); err != nil {
				return apiTokenInfo{}, "", fmt.Errorf("decode idempotent token result: %w", err)
			}
			return response.Item, response.Secret, nil
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return apiTokenInfo{}, "", err
	}
	secret := "stp_" + base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(secret))
	hash := hex.EncodeToString(digest[:])
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return apiTokenInfo{}, "", err
	}
	id := hex.EncodeToString(idBytes)
	now := time.Now().Unix()
	item := apiTokenInfo{ID: id, Name: name, Prefix: secret[:12], CreatedAt: now, ExpiresAt: expiresAt, Scopes: normalizedScopes}
	if _, err := tx.Exec(`INSERT INTO api_tokens (id, username, name, token_hash, token_prefix, scopes, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, username, name, hash, secret[:12], scopeText, now, expiresAt); err != nil {
		return apiTokenInfo{}, "", err
	}
	plain, err := json.Marshal(apiTokenIdempotencyResult{Item: item, Secret: secret})
	if err != nil {
		return apiTokenInfo{}, "", err
	}
	sealed, err := s.sealIdempotencyResult(plain, username, operation, key)
	if err != nil {
		return apiTokenInfo{}, "", err
	}
	if _, err := tx.Exec(`UPDATE idempotency_records SET state = 'completed', result = ?, updated_at = ? WHERE principal = ? AND operation = ? AND idempotency_key = ? AND request_hash = ?`, sealed, time.Now().Unix(), username, operation, key, requestHash); err != nil {
		return apiTokenInfo{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return apiTokenInfo{}, "", err
	}
	return item, secret, nil
}

func (s *apiTokenStore) authenticate(secret string) (string, bool) {
	username, _, ok := s.authenticateWithScopes(secret)
	return username, ok
}

func (s *apiTokenStore) authenticateWithScopes(secret string) (string, []string, bool) {
	username, scopes, _, ok := s.authenticateWithScopesAndLegacy(secret)
	return username, scopes, ok
}

// apiTokenIdentity is an authenticated, currently valid API token.
type apiTokenIdentity struct {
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

// legacyUnscoped reports a pre-scope-enforcement token with no scopes.
func (t apiTokenIdentity) legacyUnscoped() bool { return len(t.Scopes) == 0 }

// errAPITokenInactive reports that a token no longer exists, was revoked, or
// has expired.
var errAPITokenInactive = errors.New("API token is revoked, expired, or no longer exists")

// authenticateWithScopesAndLegacy returns username, scopes, isLegacyUnscoped, and whether auth succeeded
func (s *apiTokenStore) authenticateWithScopesAndLegacy(secret string) (string, []string, bool, bool) {
	token, ok := s.authenticateToken(secret)
	return token.Username, token.Scopes, token.legacyUnscoped(), ok
}

func (s *apiTokenStore) authenticateToken(secret string) (apiTokenIdentity, bool) {
	if s == nil || s.db == nil || !strings.HasPrefix(secret, "stp_") || len(secret) > 100 {
		return apiTokenIdentity{}, false
	}
	digest := sha256.Sum256([]byte(secret))
	token, err := s.activeTokenWhere(`token_hash = ?`, hex.EncodeToString(digest[:]), false)
	return token, err == nil
}

// activeToken re-reads a token by ID, so work authorized by a token (such as
// a queued site operation) can be refused after the token is revoked. An AI
// agent's access token lives an hour; work it queued stays authorized after
// that while the agent's connection is still in place, and stops when the
// connection is revoked.
func (s *apiTokenStore) activeToken(id string) (apiTokenIdentity, error) {
	if s == nil || s.db == nil {
		return apiTokenIdentity{}, errors.New("API token store is unavailable")
	}
	if strings.TrimSpace(id) == "" {
		return apiTokenIdentity{}, errAPITokenInactive
	}
	return s.activeTokenWhere(`id = ?`, id, true)
}

func (s *apiTokenStore) activeTokenWhere(condition, value string, grantExtendsExpiry bool) (apiTokenIdentity, error) {
	var token apiTokenIdentity
	var scopeText string
	var expiresAt, revokedAt sql.NullInt64
	var grantLive bool
	err := s.db.QueryRow(`SELECT t.id, t.username, t.scopes, t.expires_at, t.revoked_at, t.oauth_grant_id, t.audience, g.id IS NOT NULL AND g.revoked_at IS NULL
		FROM api_tokens t LEFT JOIN oauth_grants g ON t.oauth_grant_id <> '' AND g.id = t.oauth_grant_id WHERE t.`+condition, value).
		Scan(&token.ID, &token.Username, &scopeText, &expiresAt, &revokedAt, &token.GrantID, &token.Audience, &grantLive)
	if errors.Is(err, sql.ErrNoRows) {
		return apiTokenIdentity{}, errAPITokenInactive
	}
	if err != nil {
		return apiTokenIdentity{}, fmt.Errorf("read API token: %w", err)
	}
	if revokedAt.Valid || token.GrantID != "" && !grantLive {
		return apiTokenIdentity{}, errAPITokenInactive
	}
	if expiresAt.Valid && expiresAt.Int64 <= time.Now().Unix() && !(grantExtendsExpiry && token.GrantID != "") {
		return apiTokenIdentity{}, errAPITokenInactive
	}
	for _, scope := range strings.Split(scopeText, ",") {
		if strings.TrimSpace(scope) != "" {
			token.Scopes = append(token.Scopes, strings.TrimSpace(scope))
		}
	}
	return token, nil
}

func (s *apiTokenStore) list(username string) ([]apiTokenInfo, error) {
	// AI agents' short-lived access tokens are managed as connections
	// (oauth_grants), not listed one by one.
	rows, err := s.db.Query(`SELECT id, name, token_prefix, scopes, created_at, expires_at, revoked_at FROM api_tokens WHERE username = ? AND oauth_grant_id = '' ORDER BY created_at DESC`, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []apiTokenInfo
	for rows.Next() {
		var item apiTokenInfo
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

func (a Auth) adminAPITokens(w http.ResponseWriter, r *http.Request) {
	if !a.IsAdministrator(r) || a.IsAPITokenRequest(r) || a.apiTokens == nil {
		http.Error(w, "administrator browser session required", http.StatusForbidden)
		return
	}
	username := a.UsernameForRequest(r)
	switch r.Method {
	case http.MethodGet:
		items, err := a.apiTokens.list(username)
		if err != nil {
			http.Error(w, "API token state is unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tokens": items})
	case http.MethodPost:
		if !a.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		var request struct {
			Name      string   `json:"name"`
			ExpiresAt *int64   `json:"expires_at"`
			Scopes    []string `json:"scopes"`
		}
		if err := decodeJSON(w, r, 16<<10, &request); err != nil {
			http.Error(w, "invalid token request", http.StatusBadRequest)
			return
		}
		if len(request.Scopes) == 0 {
			http.Error(w, "at least one administrator scope is required", http.StatusUnprocessableEntity)
			return
		}
		intent, err := BeginSecurityAudit(a.AuditLog, username, "auth.admin_api_token.created", username, "scopes="+strings.Join(request.Scopes, ","))
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		var item apiTokenInfo
		var secret string
		if operationKey != "" {
			item, secret, err = a.apiTokens.createScopedIdempotent(username, request.Name, request.ExpiresAt, request.Scopes, adminAPIScopes, "auth.admin_api_token.create", operationKey)
		} else {
			item, secret, err = a.apiTokens.createScoped(username, request.Name, request.ExpiresAt, request.Scopes, adminAPIScopes)
		}
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) || errors.Is(err, errIdempotencyInFlight) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		intent.Completed("token=" + item.ID + " scopes=" + strings.Join(item.Scopes, ","))
		if operationKey == "" && r.Context().Err() != nil {
			http.Error(w, "administrator token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"token": secret, "metadata": item})
	case http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/api/admin/tokens/")
		if id == "" || strings.Contains(id, "/") || !a.CSRF(r) {
			http.Error(w, "invalid token request", http.StatusBadRequest)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if operationKey != "" {
			err = a.apiTokens.revokeIdempotent(username, id, "auth.admin_api_token.revoke", operationKey)
		} else {
			err = a.apiTokens.revoke(username, id)
		}
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) || errors.Is(err, errIdempotencyInFlight) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		RevocationAudit(a.AuditLog, username, "auth.admin_api_token.revoked", id, "administrator token revoked")
		if operationKey == "" && r.Context().Err() != nil {
			http.Error(w, "administrator token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// adminAPITokens serializes administrator token mutations with other account
// control-plane changes. The legacy Auth receiver remains focused on token
// storage and validation; the App wrapper owns the durable mutation fence.
func (a *App) adminAPITokens(w http.ResponseWriter, r *http.Request) {
	username := a.Auth.UsernameForRequest(r)
	operationCtx, release, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "administrator token mutation is busy", http.StatusConflict)
		return
	}
	defer release()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "administrator token mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	a.Auth.adminAPITokens(w, r.WithContext(operationCtx))
}

func (s *apiTokenStore) revoke(username, id string) error {
	result, err := s.db.Exec(`UPDATE api_tokens SET revoked_at = unixepoch() WHERE id = ? AND username = ? AND revoked_at IS NULL`, id, username)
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

func (s *apiTokenStore) revokeIdempotent(username, id, operation, key string) error {
	if s == nil || s.db == nil {
		return errors.New("API token store is unavailable")
	}
	requestHash, err := s.idempotencyHash(operation, username, struct {
		ID string `json:"id"`
	}{id})
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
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

func (s *apiTokenStore) revokeAll(username string) error {
	if s == nil || s.db == nil {
		return nil
	}
	// One transaction: a removed login keeps neither its tokens nor its AI
	// agent connections (whose refresh tokens could otherwise mint more).
	tx, err := s.db.Begin()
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

// revokeLegacyUnscoped revokes every active token without scopes. It is used
// only after the legacy-token hard cutoff has passed.
func (s *apiTokenStore) revokeLegacyUnscoped() (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	result, err := s.db.Exec(`UPDATE api_tokens SET revoked_at = unixepoch() WHERE (scopes IS NULL OR TRIM(scopes) = '') AND revoked_at IS NULL`)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (a *App) apiTokens(w http.ResponseWriter, r *http.Request) {
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.APITokens == nil {
		http.Error(w, "customer API tokens are unavailable", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		if _, bearer := r.Context().Value(apiTokenUsernameKey{}).(string); bearer {
			http.Error(w, "token management requires the customer session", http.StatusForbidden)
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		items, err := a.APITokens.list(username)
		if err != nil {
			http.Error(w, "API token state is unavailable", 503)
			return
		}
		legacyDeadline := a.Auth.legacyTokenDeadline().Unix()
		for i := range items {
			if items[i].LegacyUnscoped && items[i].RevokedAt == nil {
				items[i].LegacyExpiresAt = &legacyDeadline
			}
		}
		// Compute legacy token warnings for security center
		hasLegacyTokens := false
		legacyCount := 0
		for _, token := range items {
			if token.LegacyUnscoped && token.RevokedAt == nil {
				hasLegacyTokens = true
				legacyCount++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"tokens":            items,
			"has_legacy_tokens": hasLegacyTokens,
			"legacy_count":      legacyCount,
		})
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		var request struct {
			Name      string   `json:"name"`
			ExpiresAt *int64   `json:"expires_at"`
			Scopes    []string `json:"scopes"`
		}
		if err := decodeJSON(w, r, 16<<10, &request); err != nil {
			http.Error(w, "invalid token request", 400)
			return
		}
		if len(request.Scopes) == 0 {
			http.Error(w, "at least one scope is required; a token with no scopes can perform no actions", http.StatusUnprocessableEntity)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if a.Accounts != nil {
			account, exists := a.Accounts.Get(username)
			if !exists || a.Accounts.TenantSuspended(username) {
				http.Error(w, "customer tenant is unavailable", http.StatusForbidden)
				return
			}
			for _, scope := range request.Scopes {
				if !roleAllowsCustomerScope(accountRole(account), scope) {
					http.Error(w, "API token scope exceeds the member role", http.StatusForbidden)
					return
				}
			}
		}
		operationCtx, release, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "API token mutation is busy", http.StatusConflict)
			return
		}
		defer release()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "API token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, username, "auth.api_token.created", username, "scopes="+strings.Join(request.Scopes, ","))
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		var item apiTokenInfo
		var secret string
		if operationKey != "" {
			item, secret, err = a.APITokens.createScopedIdempotent(username, request.Name, request.ExpiresAt, request.Scopes, customerAPIScopes, "auth.api_token.create", operationKey)
		} else {
			item, secret, err = a.APITokens.createScoped(username, request.Name, request.ExpiresAt, request.Scopes, customerAPIScopes)
		}
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) || errors.Is(err, errIdempotencyInFlight) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			intent.Failed(err.Error())
			http.Error(w, err.Error(), 422)
			return
		}
		intent.Completed("token=" + item.ID + " scopes=" + strings.Join(item.Scopes, ","))
		if operationKey == "" && operationCtx.Err() != nil {
			http.Error(w, "API token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"token": secret, "metadata": item})
	case http.MethodDelete:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/account/tokens/")
		if id == "" || strings.Contains(id, "/") {
			http.Error(w, "token ID is required", 400)
			return
		}
		operationKey, err := requestOperationKey(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		operationCtx, release, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "API token mutation is busy", http.StatusConflict)
			return
		}
		defer release()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "API token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if operationKey != "" {
			err = a.APITokens.revokeIdempotent(username, id, "auth.api_token.revoke", operationKey)
		} else {
			err = a.APITokens.revoke(username, id)
		}
		if err != nil {
			if errors.Is(err, errIdempotencyConflict) || errors.Is(err, errIdempotencyInFlight) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), 404)
			return
		}
		RevocationAudit(a.Config.AuditLog, username, "auth.api_token.revoked", id, "customer token revoked")
		if operationKey == "" && operationCtx.Err() != nil {
			http.Error(w, "API token mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// customerSecurityCenter returns token security warnings for the customer dashboard
func (a *App) customerSecurityCenter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.APITokens == nil {
		http.Error(w, "security center is unavailable", http.StatusForbidden)
		return
	}

	items, err := a.APITokens.list(username)
	if err != nil {
		http.Error(w, "API token state is unavailable", 503)
		return
	}

	// Identify legacy unscoped tokens requiring migration
	type LegacyTokenWarning struct {
		TokenID     string `json:"token_id"`
		TokenName   string `json:"token_name"`
		TokenPrefix string `json:"token_prefix"`
		CreatedAt   int64  `json:"created_at"`
		AccessLevel string `json:"access_level"`
		RiskLevel   string `json:"risk_level"`
		Action      string `json:"action"`
	}

	var legacyTokens []LegacyTokenWarning
	// Calculate days until deadline dynamically (not a hardcoded constant that becomes wrong every day)
	deadline := a.Auth.legacyTokenDeadline()
	daysUntilDeadline := int64(time.Until(deadline).Hours() / 24)
	if daysUntilDeadline < 0 {
		daysUntilDeadline = 0 // Deadline has passed
	}

	for _, token := range items {
		if token.LegacyUnscoped && token.RevokedAt == nil {
			legacyTokens = append(legacyTokens, LegacyTokenWarning{
				TokenID:     token.ID,
				TokenName:   token.Name,
				TokenPrefix: token.Prefix,
				CreatedAt:   token.CreatedAt,
				AccessLevel: "Full account access (all scopes)",
				RiskLevel:   "High",
				Action:      "Regenerate with specific scopes required by " + deadline.Format("2006-01-02"),
			})
		}
	}

	// Phase 2 status: notify user about migration timeline
	migrationStatus := "warning"
	if len(legacyTokens) == 0 {
		migrationStatus = "compliant"
	} else if daysUntilDeadline < 7 {
		migrationStatus = "urgent"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"has_legacy_tokens":   len(legacyTokens) > 0,
		"legacy_count":        len(legacyTokens),
		"legacy_tokens":       legacyTokens,
		"migration_deadline":  deadline.Format(time.RFC3339),
		"days_until_deadline": daysUntilDeadline,
		"migration_status":    migrationStatus,
		"phase":               2,
		"notification_status": "audit_required_external_delivery",
		"warning_message":     "Legacy API tokens with unlimited access were created before scope-based access control was introduced. Regenerate them with specific scopes to limit what they can do.",
		"notification_sent":   false, // Phase 2: email notifications not yet implemented
	})
}
