package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/sqliteutil"
)

// Lifetimes. Access tokens are short so a leaked one expires quickly;
// refresh tokens rotate on every use and lapse after a month unused.
const (
	AccessTokenTTL  = time.Hour
	RefreshTokenTTL = 30 * 24 * time.Hour
	CodeTTL         = 2 * time.Minute
)

// Secret prefixes. Access tokens are ordinary StePanel API tokens bound to
// their grant and audience; refresh tokens are only accepted by the token
// endpoint.
const (
	AccessTokenPrefix  = "stp_"
	RefreshTokenPrefix = "stpr_"
)

const (
	// maxDynamicClients bounds dynamically registered clients, so the open
	// registration endpoint cannot grow the table without limit.
	maxDynamicClients = 1000
	// Dynamic clients without a live grant are retained for 30 days after
	// their last authorization attempt, then reclaimed on the next register.
	dynamicClientRetention = 30 * 24 * time.Hour
	// usedCodeRetention keeps redeemed codes long enough to detect replay.
	usedCodeRetention = time.Hour
	// expiredAccessTokenRetention keeps expired access tokens so work queued
	// under one can still be traced to its grant (see Store.GrantActive).
	expiredAccessTokenRetention = 7 * 24 * time.Hour
	// spentRefreshRetention keeps rotated refresh tokens to detect reuse.
	spentRefreshRetention = 7 * 24 * time.Hour
)

// Errors the token endpoint maps to OAuth error codes.
var (
	ErrInvalidGrant       = errors.New("the authorization code or refresh token is invalid, expired, or was issued to another client")
	ErrRefreshTokenReused = errors.New("a refresh token was used twice; the connection was revoked")
	ErrGrantNotFound      = errors.New("connection not found")
	ErrTooManyClients     = errors.New("too many registered clients; try again later")
	// ErrInvalidClientMetadata wraps a registration the server refuses.
	ErrInvalidClientMetadata = errors.New("invalid client metadata")
)

// Grant is one connected agent: the user's approval for one client.
type Grant struct {
	ID         string   `json:"id"`
	Username   string   `json:"-"`
	ClientID   string   `json:"client_id"`
	ClientName string   `json:"client_name"`
	Scopes     []string `json:"scopes"`
	Resource   string   `json:"-"`
	CreatedAt  int64    `json:"created_at"`
	LastUsedAt *int64   `json:"last_used_at,omitempty"`
}

// TokenSet is a token endpoint response.
type TokenSet struct {
	AccessToken  string
	ExpiresIn    int64
	RefreshToken string
	Scopes       []string
}

// ScopeMapper turns the OAuth scopes of a grant into the API token scopes the
// user may hold now. It runs on every issue, so a role downgrade narrows the
// next token; an error (the account was removed or suspended) refuses it.
type ScopeMapper func(context.Context, sqliteutil.QueryRower, string, []string) ([]string, error)

// AuthorizationRequest is an approved authorization request, recorded with
// its authorization code.
type AuthorizationRequest struct {
	ClientID      string
	ClientName    string
	Username      string
	RedirectURI   string
	CodeChallenge string
	Resource      string
	Scopes        []string
}

// Store persists clients, codes, grants and refresh tokens in the
// control-plane database, and issues access tokens into api_tokens.
type Store struct {
	DB  *sql.DB
	Now func() time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) begin(ctx context.Context) (*sqliteutil.ImmediateTx, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("authorization store is unavailable")
	}
	return sqliteutil.BeginImmediate(ctx, s.DB)
}

// RegisterClient records a dynamically registered public client.
func (s *Store) RegisterClient(metadata ClientMetadata) (ClientMetadata, error) {
	if err := ValidateClientMetadata(&metadata); err != nil {
		return ClientMetadata{}, fmt.Errorf("%w: %w", ErrInvalidClientMetadata, err)
	}
	redirects, err := json.Marshal(metadata.RedirectURIs)
	if err != nil {
		return ClientMetadata{}, err
	}
	id, err := NewID()
	if err != nil {
		return ClientMetadata{}, err
	}
	metadata.ClientID = "dyn_" + id
	tx, err := s.begin(context.Background())
	if err != nil {
		return ClientMetadata{}, err
	}
	defer tx.Rollback()
	now := s.now().Unix()
	// Reclaim inactive registrations after the documented retention period.
	// A grant keeps its client only while a usable access or refresh token
	// remains. Revoked and token-expired grants cannot pin registrations.
	if _, err := tx.Exec(`DELETE FROM oauth_clients AS c
		WHERE COALESCE(c.last_used_at, c.created_at) < ?
		AND NOT EXISTS (
			SELECT 1 FROM oauth_grants g WHERE g.client_id = c.client_id AND g.revoked_at IS NULL
			AND (
				EXISTS (SELECT 1 FROM oauth_refresh_tokens rt WHERE rt.grant_id = g.id AND rt.used_at IS NULL AND rt.expires_at >= ?)
				OR EXISTS (SELECT 1 FROM api_tokens t WHERE t.oauth_grant_id = g.id AND t.revoked_at IS NULL AND (t.expires_at IS NULL OR t.expires_at >= ?))
			)
		)
		AND NOT EXISTS (SELECT 1 FROM oauth_authorization_codes ac WHERE ac.client_id = c.client_id AND ac.expires_at >= ?)`, now-int64(dynamicClientRetention.Seconds()), now, now, now); err != nil {
		return ClientMetadata{}, fmt.Errorf("prune inactive clients: %w", err)
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM oauth_clients`).Scan(&count); err != nil {
		return ClientMetadata{}, fmt.Errorf("count clients: %w", err)
	}
	if count >= maxDynamicClients {
		return ClientMetadata{}, ErrTooManyClients
	}
	if _, err := tx.Exec(`INSERT INTO oauth_clients (client_id, client_name, redirect_uris, created_at) VALUES (?, ?, ?, ?)`, metadata.ClientID, metadata.ClientName, string(redirects), now); err != nil {
		return ClientMetadata{}, fmt.Errorf("record client: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ClientMetadata{}, err
	}
	return metadata, nil
}

// RegistrationCapacity reports dynamic registration usage and whether the
// configured warning threshold has been reached.
func (s *Store) RegistrationCapacity() (used, limit int, warning bool, err error) {
	if s == nil || s.DB == nil {
		return 0, maxDynamicClients, false, errors.New("authorization store is unavailable")
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM oauth_clients`).Scan(&used); err != nil {
		return 0, maxDynamicClients, false, fmt.Errorf("count registered clients: %w", err)
	}
	return used, maxDynamicClients, used >= maxDynamicClients*80/100, nil
}

// RegisteredClient returns a dynamically registered client.
func (s *Store) RegisteredClient(clientID string) (ClientMetadata, bool, error) {
	if s == nil || s.DB == nil {
		return ClientMetadata{}, false, errors.New("authorization store is unavailable")
	}
	var metadata ClientMetadata
	var redirects string
	err := s.DB.QueryRow(`SELECT client_id, client_name, redirect_uris FROM oauth_clients WHERE client_id = ?`, clientID).Scan(&metadata.ClientID, &metadata.ClientName, &redirects)
	if errors.Is(err, sql.ErrNoRows) {
		return ClientMetadata{}, false, nil
	}
	if err != nil {
		return ClientMetadata{}, false, fmt.Errorf("read client: %w", err)
	}
	if err := json.Unmarshal([]byte(redirects), &metadata.RedirectURIs); err != nil {
		return ClientMetadata{}, false, fmt.Errorf("decode client redirect URIs: %w", err)
	}
	return metadata, true, nil
}

// IssueCode records an approved request and returns its authorization code.
func (s *Store) IssueCode(request AuthorizationRequest) (string, error) {
	code, hash, err := NewSecret("")
	if err != nil {
		return "", err
	}
	tx, err := s.begin(context.Background())
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := s.now()
	if _, err := tx.Exec(`DELETE FROM oauth_authorization_codes WHERE expires_at < ?`, now.Add(-usedCodeRetention).Unix()); err != nil {
		return "", fmt.Errorf("prune authorization codes: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO oauth_authorization_codes (code_hash, client_id, client_name, username, redirect_uri, code_challenge, scopes, resource, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		hash, request.ClientID, request.ClientName, request.Username, request.RedirectURI, request.CodeChallenge, strings.Join(request.Scopes, " "), request.Resource, now.Add(CodeTTL).Unix()); err != nil {
		return "", fmt.Errorf("record authorization code: %w", err)
	}
	if _, err := tx.Exec(`UPDATE oauth_clients SET last_used_at = ? WHERE client_id = ?`, now.Unix(), request.ClientID); err != nil {
		return "", fmt.Errorf("mark client used: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return code, nil
}

// ExchangeCode redeems an authorization code once: it checks the client,
// redirect URI, PKCE verifier and resource, then creates the grant and its
// first tokens. A second redemption of the same code revokes the grant the
// first one created (OAuth 2.1 section 4.1.3).
func (s *Store) ExchangeCode(ctx context.Context, code, clientID, redirectURI, verifier, resource string, mapScopes ScopeMapper) (Grant, TokenSet, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return Grant{}, TokenSet{}, err
	}
	defer tx.Rollback()
	now := s.now()
	var stored AuthorizationRequest
	var scopes string
	var expiresAt int64
	var usedAt sql.NullInt64
	var previousGrant string
	err = tx.QueryRow(`SELECT client_id, client_name, username, redirect_uri, code_challenge, scopes, resource, expires_at, used_at, grant_id FROM oauth_authorization_codes WHERE code_hash = ?`, HashSecret(code)).
		Scan(&stored.ClientID, &stored.ClientName, &stored.Username, &stored.RedirectURI, &stored.CodeChallenge, &scopes, &stored.Resource, &expiresAt, &usedAt, &previousGrant)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, TokenSet{}, ErrInvalidGrant
	}
	if err != nil {
		return Grant{}, TokenSet{}, fmt.Errorf("read authorization code: %w", err)
	}
	if usedAt.Valid {
		if previousGrant != "" {
			if err := revokeGrantTx(tx, previousGrant, now.Unix()); err != nil {
				return Grant{}, TokenSet{}, err
			}
			if err := tx.Commit(); err != nil {
				return Grant{}, TokenSet{}, err
			}
		}
		return Grant{}, TokenSet{}, ErrInvalidGrant
	}
	// Spend the code before checking it, so a wrong verifier cannot be
	// retried against the same code.
	if _, err := tx.Exec(`UPDATE oauth_authorization_codes SET used_at = ? WHERE code_hash = ?`, now.Unix(), HashSecret(code)); err != nil {
		return Grant{}, TokenSet{}, fmt.Errorf("spend authorization code: %w", err)
	}
	valid := now.Unix() < expiresAt && stored.ClientID == clientID && stored.RedirectURI == redirectURI &&
		VerifyPKCE(verifier, stored.CodeChallenge) && (resource == "" || CanonicalResource(resource, stored.Resource))
	if !valid {
		if err := tx.Commit(); err != nil {
			return Grant{}, TokenSet{}, err
		}
		return Grant{}, TokenSet{}, ErrInvalidGrant
	}
	grantID, err := NewID()
	if err != nil {
		return Grant{}, TokenSet{}, err
	}
	grant := Grant{ID: grantID, Username: stored.Username, ClientID: stored.ClientID, ClientName: stored.ClientName, Scopes: strings.Fields(scopes), Resource: stored.Resource, CreatedAt: now.Unix()}
	apiScopes, err := mapScopes(ctx, tx, grant.Username, grant.Scopes)
	if err != nil {
		if commitErr := tx.Commit(); commitErr != nil {
			return Grant{}, TokenSet{}, commitErr
		}
		return Grant{}, TokenSet{}, fmt.Errorf("%w: %v", ErrInvalidGrant, err)
	}
	if _, err := tx.Exec(`INSERT INTO oauth_grants (id, username, client_id, client_name, scopes, resource, created_at, last_used_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		grant.ID, grant.Username, grant.ClientID, grant.ClientName, scopes, grant.Resource, grant.CreatedAt, grant.CreatedAt); err != nil {
		return Grant{}, TokenSet{}, fmt.Errorf("record connection: %w", err)
	}
	if _, err := tx.Exec(`UPDATE oauth_authorization_codes SET grant_id = ? WHERE code_hash = ?`, grant.ID, HashSecret(code)); err != nil {
		return Grant{}, TokenSet{}, fmt.Errorf("link authorization code: %w", err)
	}
	tokens, err := s.issueTokens(tx, grant, apiScopes, now)
	if err != nil {
		return Grant{}, TokenSet{}, err
	}
	if err := tx.Commit(); err != nil {
		return Grant{}, TokenSet{}, err
	}
	lastUsed := grant.CreatedAt
	grant.LastUsedAt = &lastUsed
	return grant, tokens, nil
}

// Refresh rotates a refresh token: the presented token is spent and a new
// access and refresh token are issued. Presenting a spent refresh token
// again revokes the whole grant and returns ErrRefreshTokenReused with it.
func (s *Store) Refresh(ctx context.Context, refreshToken, clientID, resource string, mapScopes ScopeMapper) (Grant, TokenSet, error) {
	if !strings.HasPrefix(refreshToken, RefreshTokenPrefix) || len(refreshToken) > 100 {
		return Grant{}, TokenSet{}, ErrInvalidGrant
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return Grant{}, TokenSet{}, err
	}
	defer tx.Rollback()
	now := s.now()
	var grantID string
	var expiresAt int64
	var usedAt sql.NullInt64
	err = tx.QueryRow(`SELECT grant_id, expires_at, used_at FROM oauth_refresh_tokens WHERE token_hash = ?`, HashSecret(refreshToken)).Scan(&grantID, &expiresAt, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, TokenSet{}, ErrInvalidGrant
	}
	if err != nil {
		return Grant{}, TokenSet{}, fmt.Errorf("read refresh token: %w", err)
	}
	grant, active, err := readGrant(tx, grantID)
	if err != nil {
		return Grant{}, TokenSet{}, err
	}
	if !active || grant.ClientID != clientID {
		return Grant{}, TokenSet{}, ErrInvalidGrant
	}
	if usedAt.Valid {
		if err := revokeGrantTx(tx, grantID, now.Unix()); err != nil {
			return Grant{}, TokenSet{}, err
		}
		if err := tx.Commit(); err != nil {
			return Grant{}, TokenSet{}, err
		}
		return grant, TokenSet{}, ErrRefreshTokenReused
	}
	if now.Unix() >= expiresAt || (resource != "" && !CanonicalResource(resource, grant.Resource)) {
		return Grant{}, TokenSet{}, ErrInvalidGrant
	}
	if _, err := tx.Exec(`UPDATE oauth_refresh_tokens SET used_at = ? WHERE token_hash = ?`, now.Unix(), HashSecret(refreshToken)); err != nil {
		return Grant{}, TokenSet{}, fmt.Errorf("spend refresh token: %w", err)
	}
	apiScopes, err := mapScopes(ctx, tx, grant.Username, grant.Scopes)
	if err != nil {
		return Grant{}, TokenSet{}, fmt.Errorf("%w: %v", ErrInvalidGrant, err)
	}
	tokens, err := s.issueTokens(tx, grant, apiScopes, now)
	if err != nil {
		return Grant{}, TokenSet{}, err
	}
	if err := tx.Commit(); err != nil {
		return Grant{}, TokenSet{}, err
	}
	lastUsed := now.Unix()
	grant.LastUsedAt = &lastUsed
	return grant, tokens, nil
}

// issueTokens writes a new access token (an API token bound to the grant and
// its resource) and refresh token, and prunes the grant's spent ones.
func (s *Store) issueTokens(tx *sqliteutil.ImmediateTx, grant Grant, apiScopes []string, now time.Time) (TokenSet, error) {
	if len(apiScopes) == 0 {
		return TokenSet{}, fmt.Errorf("%w: no permissions remain for this account", ErrInvalidGrant)
	}
	scopes := slices.Clone(apiScopes)
	slices.Sort(scopes)
	scopes = slices.Compact(scopes)
	access, accessHash, err := NewSecret(AccessTokenPrefix)
	if err != nil {
		return TokenSet{}, err
	}
	refresh, refreshHash, err := NewSecret(RefreshTokenPrefix)
	if err != nil {
		return TokenSet{}, err
	}
	tokenID, err := NewID()
	if err != nil {
		return TokenSet{}, err
	}
	// Spent refresh tokens are kept for a while so that presenting one again
	// is recognized as reuse (and revokes the grant) rather than as unknown.
	if _, err := tx.Exec(`DELETE FROM oauth_refresh_tokens WHERE grant_id = ? AND (expires_at < ? OR used_at < ?)`, grant.ID, now.Unix(), now.Add(-spentRefreshRetention).Unix()); err != nil {
		return TokenSet{}, fmt.Errorf("prune refresh tokens: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM api_tokens WHERE oauth_grant_id = ? AND expires_at < ?`, grant.ID, now.Add(-expiredAccessTokenRetention).Unix()); err != nil {
		return TokenSet{}, fmt.Errorf("prune access tokens: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO api_tokens (id, username, name, token_hash, token_prefix, scopes, created_at, expires_at, oauth_grant_id, audience) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tokenID, grant.Username, "AI agent: "+grant.ClientName, accessHash, access[:12], strings.Join(scopes, ","), now.Unix(), now.Add(AccessTokenTTL).Unix(), grant.ID, grant.Resource); err != nil {
		return TokenSet{}, fmt.Errorf("record access token: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO oauth_refresh_tokens (token_hash, grant_id, expires_at) VALUES (?, ?, ?)`, refreshHash, grant.ID, now.Add(RefreshTokenTTL).Unix()); err != nil {
		return TokenSet{}, fmt.Errorf("record refresh token: %w", err)
	}
	if _, err := tx.Exec(`UPDATE oauth_grants SET last_used_at = ? WHERE id = ?`, now.Unix(), grant.ID); err != nil {
		return TokenSet{}, fmt.Errorf("record connection use: %w", err)
	}
	return TokenSet{AccessToken: access, ExpiresIn: int64(AccessTokenTTL.Seconds()), RefreshToken: refresh, Scopes: grant.Scopes}, nil
}

type queryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

func readGrant(q queryRower, id string) (Grant, bool, error) {
	var grant Grant
	var scopes string
	var lastUsed, revoked sql.NullInt64
	err := q.QueryRow(`SELECT id, username, client_id, client_name, scopes, resource, created_at, last_used_at, revoked_at FROM oauth_grants WHERE id = ?`, id).
		Scan(&grant.ID, &grant.Username, &grant.ClientID, &grant.ClientName, &scopes, &grant.Resource, &grant.CreatedAt, &lastUsed, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, false, nil
	}
	if err != nil {
		return Grant{}, false, fmt.Errorf("read connection: %w", err)
	}
	grant.Scopes = strings.Fields(scopes)
	if lastUsed.Valid {
		grant.LastUsedAt = &lastUsed.Int64
	}
	return grant, !revoked.Valid, nil
}

// GrantActive reports whether a grant exists and has not been revoked. Work
// queued under one of its access tokens stays authorized while it is.
func (s *Store) GrantActive(id string) (bool, error) {
	if s == nil || s.DB == nil {
		return false, errors.New("authorization store is unavailable")
	}
	_, active, err := readGrant(s.DB, id)
	return active, err
}

// Grants lists a user's active connections, newest first.
func (s *Store) Grants(username string) ([]Grant, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("authorization store is unavailable")
	}
	rows, err := s.DB.Query(`SELECT id, username, client_id, client_name, scopes, resource, created_at, last_used_at FROM oauth_grants WHERE username = ? AND revoked_at IS NULL ORDER BY created_at DESC, id`, username)
	if err != nil {
		return nil, fmt.Errorf("list connections: %w", err)
	}
	defer rows.Close()
	grants := make([]Grant, 0)
	for rows.Next() {
		var grant Grant
		var scopes string
		var lastUsed sql.NullInt64
		if err := rows.Scan(&grant.ID, &grant.Username, &grant.ClientID, &grant.ClientName, &scopes, &grant.Resource, &grant.CreatedAt, &lastUsed); err != nil {
			return nil, fmt.Errorf("read connection: %w", err)
		}
		grant.Scopes = strings.Fields(scopes)
		if lastUsed.Valid {
			grant.LastUsedAt = &lastUsed.Int64
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list connections: %w", err)
	}
	return grants, nil
}

// RevokeGrant disconnects one of username's agents: the grant, its access
// tokens and its refresh tokens stop working at once.
func (s *Store) RevokeGrant(username, id string) (Grant, error) {
	tx, err := s.begin(context.Background())
	if err != nil {
		return Grant{}, err
	}
	defer tx.Rollback()
	grant, active, err := readGrant(tx, id)
	if err != nil {
		return Grant{}, err
	}
	if !active || grant.Username != username {
		return Grant{}, ErrGrantNotFound
	}
	if err := revokeGrantTx(tx, id, s.now().Unix()); err != nil {
		return Grant{}, err
	}
	if err := tx.Commit(); err != nil {
		return Grant{}, err
	}
	return grant, nil
}

// RevokeUser disconnects every agent of username, returning how many.
func (s *Store) RevokeUser(username string) (int, error) {
	tx, err := s.begin(context.Background())
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM oauth_grants WHERE username = ? AND revoked_at IS NULL`, username)
	if err != nil {
		return 0, fmt.Errorf("list connections: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() // best-effort: the scan error is returned
			return 0, fmt.Errorf("read connection: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("list connections: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("list connections: %w", err)
	}
	now := s.now().Unix()
	for _, id := range ids {
		if err := revokeGrantTx(tx, id, now); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids), nil
}

func revokeGrantTx(tx *sqliteutil.ImmediateTx, id string, now int64) error {
	if _, err := tx.Exec(`UPDATE oauth_grants SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, now, id); err != nil {
		return fmt.Errorf("revoke connection: %w", err)
	}
	if _, err := tx.Exec(`UPDATE api_tokens SET revoked_at = ? WHERE oauth_grant_id = ? AND revoked_at IS NULL`, now, id); err != nil {
		return fmt.Errorf("revoke connection access tokens: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM oauth_refresh_tokens WHERE grant_id = ?`, id); err != nil {
		return fmt.Errorf("revoke connection refresh tokens: %w", err)
	}
	return nil
}

// Schema is the DDL for the authorization tables, applied by the
// control-plane migration that introduces them.
const Schema = `
CREATE TABLE IF NOT EXISTS oauth_clients (
    client_id TEXT PRIMARY KEY,
    client_name TEXT NOT NULL,
    redirect_uris TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    last_used_at INTEGER
);
CREATE TABLE IF NOT EXISTS oauth_authorization_codes (
    code_hash TEXT PRIMARY KEY,
    client_id TEXT NOT NULL,
    client_name TEXT NOT NULL,
    username TEXT NOT NULL,
    redirect_uri TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    scopes TEXT NOT NULL,
    resource TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at INTEGER,
    grant_id TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS oauth_grants (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    client_id TEXT NOT NULL,
    client_name TEXT NOT NULL,
    scopes TEXT NOT NULL,
    resource TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    last_used_at INTEGER,
    revoked_at INTEGER
);
CREATE INDEX IF NOT EXISTS oauth_grants_user_idx ON oauth_grants(username, revoked_at);
CREATE TABLE IF NOT EXISTS oauth_refresh_tokens (
    token_hash TEXT PRIMARY KEY,
    grant_id TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at INTEGER
);
CREATE INDEX IF NOT EXISTS oauth_refresh_tokens_grant_idx ON oauth_refresh_tokens(grant_id);
`
