package stepanel

// Git deployment webhooks: the delivery replay cache, webhook
// authentication and signature checks, the webhook configuration endpoint,
// the webhook receiver, and the per-site webhook configuration store.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"reflect"
	"strings"
	"sync"
	"time"
)

// WebhookReplayCache prevents replay attacks on webhook deliveries
type WebhookReplayCache struct {
	mu     sync.RWMutex
	db     *sql.DB
	cache  map[string]time.Time // legacy in-memory fallback for isolated tests
	maxAge time.Duration
}

// NewWebhookReplayCache creates a cache with bounded lifetime
func NewWebhookReplayCache(maxAge time.Duration) *WebhookReplayCache {
	rc := &WebhookReplayCache{
		cache:  make(map[string]time.Time),
		maxAge: maxAge,
	}
	return rc
}

func NewDurableWebhookReplayCache(db *sql.DB, maxAge time.Duration) *WebhookReplayCache {
	rc := NewWebhookReplayCache(maxAge)
	rc.db = db
	return rc
}

// Accept atomically admits a delivery ID for one site. The database primary
// key is the replay gate, so concurrent requests and process restarts cannot
// accept the same delivery twice.
func (rc *WebhookReplayCache) Accept(site, deliveryID string, timestamp time.Time) (bool, error) {
	if rc == nil || strings.TrimSpace(site) == "" || !webhookDeliveryIDPattern.MatchString(deliveryID) {
		return false, errors.New("webhook replay protection requires site and delivery ID")
	}
	now := time.Now().UTC()
	if timestamp.Before(now.Add(-rc.maxAge)) {
		return false, errors.New("webhook timestamp too old")
	}
	if timestamp.After(now.Add(rc.maxAge)) {
		return false, errors.New("webhook timestamp is too far in the future")
	}
	expiresAt := rc.validUntil(timestamp)
	if rc.db != nil {
		_, err := rc.db.Exec(`DELETE FROM webhook_deliveries WHERE expires_at <= ?`, now.UnixNano())
		if err != nil {
			return false, fmt.Errorf("prune webhook deliveries: %w", err)
		}
		result, err := rc.db.Exec(`INSERT INTO webhook_deliveries(site, delivery_id, received_at, expires_at) VALUES (?, ?, ?, ?) ON CONFLICT(site, delivery_id) DO NOTHING`, site, deliveryID, now.UnixNano(), expiresAt.UnixNano())
		if err != nil {
			return false, fmt.Errorf("record webhook delivery: %w", err)
		}
		count, err := result.RowsAffected()
		return count == 1, err
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	key := site + "\x00" + deliveryID
	if previous, exists := rc.cache[key]; exists && previous.After(now) {
		return false, nil
	}
	for existingKey, expiresAt := range rc.cache {
		if !expiresAt.After(now) {
			delete(rc.cache, existingKey)
		}
	}
	if len(rc.cache) >= 10000 {
		var oldestKey string
		var oldest time.Time
		for existingKey, expiresAt := range rc.cache {
			if oldestKey == "" || expiresAt.Before(oldest) {
				oldestKey, oldest = existingKey, expiresAt
			}
		}
		if oldestKey != "" {
			delete(rc.cache, oldestKey)
		}
	}
	rc.cache[key] = expiresAt
	return true, nil
}

// webhookReplayClockMargin covers the small gap between the timestamp check
// and the replay record, and minor clock adjustments while a record is held.
const webhookReplayClockMargin = time.Minute

// validUntil is when a delivery signed at timestamp stops passing the
// timestamp check: maxAge after the signed time, which for a future-dated
// delivery is later than maxAge after receipt. A replay record must last at
// least that long, or the same signed delivery could be accepted again.
func (rc *WebhookReplayCache) validUntil(timestamp time.Time) time.Time {
	return timestamp.UTC().Add(rc.maxAge + webhookReplayClockMargin)
}

// webhookDeliveryOperationKey is the durable job idempotency key for one
// signed delivery. Delivery IDs may be 128 characters, the operation-key
// limit, so the key is a fixed-length digest.
func webhookDeliveryOperationKey(deliveryID string) string {
	digest := sha256.Sum256([]byte(deliveryID))
	return "webhook:" + hex.EncodeToString(digest[:16])
}

// gitWebhookSiteKey carries the authenticatedWebhook for a request that
// passed webhook signature verification. The site is derived from the URL
// path (/api/sites/git-webhook/:site) and validated against that site's
// per-site HMAC secret, so an authenticated webhook proves authority over
// exactly one site and no other. gitDeploy uses the value in this key —
// never input.Site from the body — as the trusted deploy target when the
// request came in via the webhook path.
type gitWebhookSiteKey struct{}

// authenticatedWebhook is the immutable authorization that gitWebhook
// verified: the site whose secret validated the signature and the
// repository/ref allowlists loaded in that same configuration read.
// gitDeploy enforces exactly this policy and never re-reads it, so a failed
// or changed second lookup can neither skip nor alter the restrictions.
type authenticatedWebhook struct {
	Site         string
	Repositories []string
	AllowedRefs  []string
	// legacyRepositories were stored lowercased by earlier releases and
	// match case-insensitively; see webhookRepositoryAllowed.
	legacyRepositories []string
	// secretGeneration identifies the signing secret that was current.
	secretGeneration int64
}

// webhookUnchanged reports whether the site's stored webhook is still the one
// that authorized a delivery: same secret, same allowlists, not disabled.
func (a *App) webhookUnchanged(authorized authenticatedWebhook) bool {
	if a.Webhooks == nil {
		return false
	}
	config, err := a.Webhooks.GetWebhookConfig(authorized.Site)
	if err != nil || config == nil || config.WebhookSecret == "" || config.SecretShared {
		return false
	}
	config.Site = authorized.Site
	return reflect.DeepEqual(newAuthenticatedWebhook(config), authorized)
}

func newAuthenticatedWebhook(config *GitWebhookConfig) authenticatedWebhook {
	return authenticatedWebhook{
		Site:               config.Site,
		Repositories:       append([]string(nil), config.Repositories...),
		AllowedRefs:        append([]string(nil), config.AllowedRefs...),
		legacyRepositories: append([]string(nil), config.legacyRepositories...),
		secretGeneration:   config.SecretGeneration,
	}
}

// webhookAuthorization returns the verified webhook authorization if the
// request came in through the webhook path and passed signature
// verification.
func webhookAuthorization(r *http.Request) (authenticatedWebhook, bool) {
	auth, ok := r.Context().Value(gitWebhookSiteKey{}).(authenticatedWebhook)
	return auth, ok && auth.Site != ""
}

// GitWebhookConfig stores per-site webhook configuration.
// Each site can have its own webhook secret, allowed repositories, and allowed refs.
// This prevents a single leaked secret from compromising all sites.
type GitWebhookConfig struct {
	Site          string   `json:"site"`
	Repositories  []string `json:"repositories"` // allowed repository URLs
	AllowedRefs   []string `json:"allowed_refs"` // allowed Git refs (branches/tags)
	WebhookSecret string   `json:"webhook_secret"`
	// SecretGeneration advances whenever the signing secret changes or a
	// disabled webhook is configured again. A queued delivery records the
	// generation it was authenticated under and runs only if it is still
	// current, so rotating a secret revokes deliveries accepted under the
	// old one.
	SecretGeneration int64 `json:"secret_generation"`
	// SecretShared reports that another enabled site holds the same secret
	// (configured before reuse was refused). Deliveries are refused until
	// it is rotated, because the signature does not name the site.
	SecretShared  bool      `json:"secret_shared,omitempty"`
	EnabledAt     time.Time `json:"enabled_at"`
	LastWebhookAt time.Time `json:"last_webhook_at,omitempty"`
	// legacyRepositories lists Repositories entries stored lowercased before
	// allowlists kept path case; they match case-insensitively.
	legacyRepositories []string
}

type webhookConfigRequest struct {
	Secret       string   `json:"secret,omitempty"`
	Repositories []string `json:"repositories"`
	AllowedRefs  []string `json:"allowed_refs"`
}

// webhookConfig manages the per-site authorization material used by the
// signed webhook endpoint. A shared global secret is deliberately not an
// alternative: each site must have its own secret and explicit repository/ref
// allowlists.
func (a *App) webhookConfig(w http.ResponseWriter, r *http.Request) {
	if !a.Auth.CSRF(r) || !a.Auth.IsAdministrator(r) {
		http.Error(w, "administrator CSRF request required", http.StatusForbidden)
		return
	}
	prefix := "/api/admin/webhooks/"
	site := strings.TrimPrefix(r.URL.Path, prefix)
	if site == r.URL.Path || strings.ContainsAny(site, "/?") {
		http.Error(w, "site name required", http.StatusBadRequest)
		return
	}
	site = safeUser(site)
	if site == "" {
		http.Error(w, "invalid site", http.StatusUnprocessableEntity)
		return
	}
	if a.Webhooks == nil {
		http.Error(w, "webhook configuration unavailable", http.StatusServiceUnavailable)
		return
	}
	actor := a.Auth.AuditActor(r)
	operationCtx, release, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
	if lockErr != nil {
		http.Error(w, "webhook configuration is busy", http.StatusConflict)
		return
	}
	defer release()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "webhook configuration cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	switch r.Method {
	case http.MethodDelete:
		// Disabling only removes deploy authority: a revocation, which the
		// audit ledger never blocks.
		if err := a.Webhooks.DisableWebhookConfig(site); err != nil {
			http.Error(w, "could not disable webhook", http.StatusInternalServerError)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "webhook configuration cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		RevocationAudit(a.Config.AuditLog, actor, "webhook.config.disabled", site, "per-site webhook disabled")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodPost, http.MethodPut:
		// Deploy authority is issued only to a site that exists now, under
		// its mutation lock, so no credential waits for a name to be
		// allocated later. Disabling (above) works for any name.
		if exists, err := a.siteExists(site); err != nil {
			http.Error(w, "could not verify the site", http.StatusServiceUnavailable)
			return
		} else if !exists {
			http.Error(w, "site does not exist", http.StatusNotFound)
			return
		}
		var input webhookConfigRequest
		if err := decodeJSON(w, r, 8192, &input); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		secret := strings.TrimSpace(input.Secret)
		generated := false
		if secret == "" {
			var err error
			secret, err = randomSecret()
			if err != nil {
				http.Error(w, "could not generate webhook secret", http.StatusInternalServerError)
				return
			}
			generated = true
		}
		if len(secret) < 32 || strings.ContainsAny(secret, "\x00\r\n") {
			http.Error(w, "webhook secret must contain at least 32 characters", http.StatusUnprocessableEntity)
			return
		}
		if len(input.Repositories) == 0 || len(input.AllowedRefs) == 0 {
			http.Error(w, "at least one repository and ref pattern are required", http.StatusUnprocessableEntity)
			return
		}
		for _, repository := range input.Repositories {
			if _, err := parseGitRepository(repository, a.Config.GitAllowedHosts); err != nil {
				http.Error(w, "invalid webhook repository: "+err.Error(), http.StatusUnprocessableEntity)
				return
			}
		}
		for _, pattern := range input.AllowedRefs {
			pattern = strings.TrimSpace(pattern)
			if pattern == "" || len(pattern) > 128 || strings.ContainsAny(pattern, "\x00\r\n") || strings.Contains(pattern, "..") || !strings.HasPrefix(pattern, "refs/") && !gitRefPattern.MatchString(pattern) {
				http.Error(w, "invalid webhook ref pattern", http.StatusUnprocessableEntity)
				return
			}
		}
		detail := fmt.Sprintf("repositories=%d refs=%d", len(input.Repositories), len(input.AllowedRefs))
		intent, err := BeginSecurityAudit(a.Config.AuditLog, actor, "webhook.config.updated", site, detail)
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		change, err := a.Webhooks.ConfigureWebhook(site, secret, input.Repositories, input.AllowedRefs)
		if err != nil {
			intent.Failed(err.Error())
			if errors.Is(err, ErrWebhookSecretReused) {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			http.Error(w, "could not persist webhook configuration", http.StatusInternalServerError)
			return
		}
		// A re-enable or secret rotation revokes every delivery accepted
		// under the previous configuration; record which one this was.
		intent.Completed(detail + " change=" + string(change))
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "webhook configuration cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"site": site, "secret": secret, "generated": generated, "repositories": input.Repositories, "allowed_refs": input.AllowedRefs})
		return
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// gitWebhookSitePath extracts site from webhook URL: /api/sites/git-webhook/:site
func gitWebhookSitePath(path string) string {
	// Path format: /api/sites/git-webhook/:site
	prefix := "/api/sites/git-webhook/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	site := strings.TrimPrefix(path, prefix)
	// Remove any trailing slashes or query parameters
	if idx := strings.IndexAny(site, "/?"); idx >= 0 {
		site = site[:idx]
	}
	return site
}

func webhookSignatureMessage(timestamp, deliveryID string, body []byte) []byte {
	message := make([]byte, 0, len(timestamp)+len(deliveryID)+len(body)+2)
	message = append(message, timestamp...)
	message = append(message, '\n')
	message = append(message, deliveryID...)
	message = append(message, '\n')
	return append(message, body...)
}

// verifyWebhookSignature verifies HMAC-SHA256 over the exact replay metadata
// and body using the per-site webhook secret.
func verifyWebhookSignature(body []byte, timestamp, deliveryID, signature string, webhookSecret string) bool {
	provided, err := hex.DecodeString(strings.TrimSpace(strings.TrimPrefix(signature, "sha256=")))
	if err != nil {
		return false
	}
	digest := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = digest.Write(webhookSignatureMessage(timestamp, deliveryID, body))
	return hmac.Equal(provided, digest.Sum(nil))
}

// verifyWebhookTimestamp checks if the timestamp is recent (prevents stale/old replays)
func verifyWebhookTimestamp(timestamp string, maxAge time.Duration) (time.Time, error) {
	ts, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		return time.Time{}, err
	}
	now := time.Now()
	if ts.Before(now.Add(-maxAge)) {
		return time.Time{}, errors.New("webhook timestamp too old")
	}
	if ts.After(now.Add(maxAge)) {
		return time.Time{}, errors.New("webhook timestamp is too far in the future")
	}
	return ts, nil
}

// matchRefPattern reports whether the Git ref ref is authorized by any of
// the configured patterns. Matching is anchored (whole-ref) and
// case-sensitive, mirroring Git's own ref semantics on case-sensitive
// filesystems.
//
// Supported pattern forms:
//
//   - Exact ref:  "refs/heads/main"
//   - Glob:       "refs/heads/release/*"  (path.Match: '*' does not cross '/')
//   - Recursive:  "refs/heads/release/**" (matches "refs/heads/release" and
//     everything nested underneath it)
//   - Bare branch/tag shorthand: "main", "release/*", "v1.*" — matched
//     against ref stripped of a "refs/heads/" or "refs/tags/" prefix. Kept
//     for backward compatibility with configs that pre-date full-ref
//     patterns; new patterns should be written in full-ref form.
//
// This replaces the previous implementation which stripped '*' from the
// pattern and did a substring match, so "refs/heads/release/*" effectively
// authorized any ref containing the substring "refs/heads/release/" —
// including unrelated branches like "refs/heads/other-release/main".
func matchRefPattern(ref string, patterns []string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	shortHead, shortHeadOK := "", false
	shortTag, shortTagOK := "", false
	if strings.HasPrefix(ref, "refs/heads/") {
		shortHead = strings.TrimPrefix(ref, "refs/heads/")
		shortHeadOK = shortHead != ""
	}
	if strings.HasPrefix(ref, "refs/tags/") {
		shortTag = strings.TrimPrefix(ref, "refs/tags/")
		shortTagOK = shortTag != ""
	}
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if refMatchesPattern(ref, pattern) {
			return true
		}
		// Backward-compat: a bare pattern (no "refs/..." prefix) matches
		// against the short ref name. This lets a config that says just
		// "main" authorize a ref of "refs/heads/main".
		if strings.HasPrefix(pattern, "refs/") {
			continue
		}
		if shortHeadOK && refMatchesPattern(shortHead, pattern) {
			return true
		}
		if shortTagOK && refMatchesPattern(shortTag, pattern) {
			return true
		}
	}
	return false
}

// refMatchesPattern is the single-pattern anchored-glob primitive.
//   - '**' as a suffix matches the base and every descendant.
//   - Otherwise path.Match is used: '*' does not cross '/', '?' matches one
//     non-'/' rune, character classes are supported.
//   - A pattern with no glob metacharacters is treated as an exact match.
func refMatchesPattern(ref, pattern string) bool {
	if pattern == ref {
		return true
	}
	if strings.HasSuffix(pattern, "/**") {
		prefix := strings.TrimSuffix(pattern, "/**")
		return ref == prefix || strings.HasPrefix(ref, prefix+"/")
	}
	if !strings.ContainsAny(pattern, "*?[") {
		return false
	}
	matched, err := path.Match(pattern, ref)
	return err == nil && matched
}

func (a *App) gitWebhook(w http.ResponseWriter, r *http.Request) {
	site := gitWebhookSitePath(r.URL.Path)
	if site == "" {
		http.Error(w, "site name required in webhook URL path", http.StatusBadRequest)
		return
	}
	site = safeUser(site)

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		http.Error(w, "invalid webhook body", 400)
		return
	}

	if a.Webhooks == nil {
		http.Error(w, "per-site webhook configuration is unavailable", http.StatusNotFound)
		return
	}
	config, err := a.Webhooks.GetWebhookConfig(site)
	if err != nil {
		http.Error(w, "webhook configuration error", http.StatusInternalServerError)
		TelemetryAudit(a.Config.AuditLog, "webhook", "webhook.auth.error", site, fmt.Sprintf("get webhook config: %v", err))
		return
	}
	if config == nil || config.WebhookSecret == "" {
		http.Error(w, "webhook not configured for this site", http.StatusNotFound)
		return
	}
	// The signature does not name the site, so a secret another site also
	// holds would let one site's delivery authorize the other. Secrets
	// shared before reuse was refused stop working until rotated.
	if config.SecretShared {
		TelemetryAudit(a.Config.AuditLog, "webhook", "webhook.auth.shared-secret", site, "delivery refused: signing secret is shared with another site")
		http.Error(w, ErrWebhookSecretShared.Error(), http.StatusForbidden)
		return
	}
	webhookSecret := config.WebhookSecret

	deliveryID := r.Header.Get("X-StePanel-Delivery-ID")
	timestamp := r.Header.Get("X-StePanel-Delivery-Timestamp")
	if !webhookDeliveryIDPattern.MatchString(deliveryID) || timestamp == "" {
		http.Error(w, "missing or invalid delivery ID or timestamp", 400)
		return
	}
	ts, err := verifyWebhookTimestamp(timestamp, 5*time.Minute)
	if err != nil {
		http.Error(w, "invalid or stale webhook timestamp", 400)
		return
	}

	signature := r.Header.Get("X-StePanel-Signature")
	if !verifyWebhookSignature(body, timestamp, deliveryID, signature, webhookSecret) {
		http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
		TelemetryAudit(a.Config.AuditLog, "webhook", "webhook.auth.failed", site, "invalid signature")
		return
	}

	// Carry the site the signature actually authorized, and the policy loaded
	// with it, into gitDeploy's context.
	// gitDeploy treats that value — not input.Site from the body — as the
	// trusted deploy target, so a valid signature for siteA can never trigger a
	// deploy on siteB regardless of what the body claims.
	//
	// The deployment runs as a durable job (see site_operations.go), which
	// re-reads this site's webhook policy before it starts. The sender gets
	// 202 and the job ID instead of waiting on a checkout and build.
	if input := siteFromBody("", body); input != "" && input != site {
		TelemetryAudit(a.Config.AuditLog, "webhook", "webhook.site.mismatch", site, fmt.Sprintf("body claimed site %q", input))
		http.Error(w, "webhook body targets a different site than the URL signature authorized", http.StatusForbidden)
		return
	}
	if a.webhookReplayCache == nil {
		http.Error(w, "webhook replay protection unavailable", http.StatusServiceUnavailable)
		return
	}
	// The durable job is the replay gate: it is keyed by the signed delivery
	// ID for the whole time the signature is valid, so a delivery is queued
	// at most once. Nothing is recorded before the job commits, so a sender
	// whose delivery failed to queue can retry the same signed delivery; a
	// crash after the commit leaves the job queued and a retry finds it.
	//
	// Record the secret generation this delivery was authenticated under; the
	// worker refuses it if the secret was rotated while it was queued.
	tenantID := ""
	if a.Accounts != nil {
		owner, owned, ownerErr := a.Accounts.OwnerOfSiteWithError(site)
		if ownerErr != nil {
			http.Error(w, "site ownership state is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		if owned {
			tenantID = owner
		}
	}
	payload, err := json.Marshal(siteOperationPayload{Operation: "git.deploy", Path: "/api/sites/git-deploy", Body: body, Site: site, Actor: "webhook", TenantID: tenantID, TenantBound: a.Accounts != nil, Webhook: true, WebhookGeneration: config.SecretGeneration})
	if err != nil {
		http.Error(w, "could not encode operation", http.StatusInternalServerError)
		return
	}
	job, existing, err := a.Jobs.EnqueueIdempotentWithExpiry(siteOperationKind, site, webhookDeliveryOperationKey(deliveryID), payload, 1, a.webhookReplayCache.validUntil(ts))
	if err != nil {
		if errors.Is(err, ErrIdempotencyConflict) {
			http.Error(w, "duplicate or stale webhook delivery", http.StatusConflict)
			return
		}
		http.Error(w, "could not queue webhook deployment; retry the same delivery", http.StatusServiceUnavailable)
		return
	}
	if existing {
		http.Error(w, "duplicate or stale webhook delivery", http.StatusConflict)
		return
	}
	// The replay record is the delivery history; the job above already
	// guarantees at-most-once queueing, so a failure here does not undo it.
	if accepted, err := a.webhookReplayCache.Accept(site, deliveryID, ts); err != nil || !accepted {
		log.Printf("record webhook delivery %s for %s after queueing job %s: accepted=%v err=%v", deliveryID, site, job.ID, accepted, err)
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": job.ID, "status_url": "/api/jobs/" + job.ID, "operation": "git.deploy", "site": site})
}

// NewWebhookConfigStore creates a webhook configuration manager
func NewWebhookConfigStore(database *sql.DB) *WebhookConfigStore {
	return &WebhookConfigStore{db: database}
}

// InitializeSchema creates the webhook configuration tables
func (wcs *WebhookConfigStore) InitializeSchema() error {
	// The panel and worker open the same control-plane database in separate
	// processes during service activation. Keep table creation, column
	// inspection, and ALTER TABLE operations under one SQLite write lock so
	// both processes cannot observe a missing column and add it concurrently.
	tx, err := beginImmediate(context.Background(), wcs.db)
	if err != nil {
		return fmt.Errorf("begin webhook schema migration: %w", err)
	}
	defer tx.Rollback()

	schema := `
	CREATE TABLE IF NOT EXISTS webhook_configs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		site TEXT NOT NULL UNIQUE,
		webhook_secret TEXT NOT NULL,
		enabled BOOLEAN DEFAULT 1,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS webhook_allowed_repos (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		webhook_id INTEGER NOT NULL,
		repository_url TEXT NOT NULL,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (webhook_id) REFERENCES webhook_configs(id) ON DELETE CASCADE,
		UNIQUE(webhook_id, repository_url)
	);

	CREATE TABLE IF NOT EXISTS webhook_allowed_refs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		webhook_id INTEGER NOT NULL,
		ref_pattern TEXT NOT NULL,
		pattern_type TEXT DEFAULT 'glob',
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (webhook_id) REFERENCES webhook_configs(id) ON DELETE CASCADE,
		UNIQUE(webhook_id, ref_pattern)
	);

	CREATE INDEX IF NOT EXISTS idx_webhook_site ON webhook_configs(site);
	`

	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	// Databases created before secret generations existed gain the column;
	// their webhooks start at generation 1.
	var columns int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('webhook_configs') WHERE name = 'secret_generation'`).Scan(&columns); err != nil {
		return fmt.Errorf("inspect webhook schema: %w", err)
	}
	if columns == 0 {
		if _, err := tx.Exec(`ALTER TABLE webhook_configs ADD COLUMN secret_generation INTEGER NOT NULL DEFAULT 1`); err != nil {
			return fmt.Errorf("add webhook secret generation: %w", err)
		}
	}
	for _, column := range []struct{ name, definition string }{
		// secret_sealed, not the stored value's prefix, says whether a
		// secret is sealed; PrepareSecrets fills it for existing rows.
		{"secret_sealed", "INTEGER NOT NULL DEFAULT 0"},
		{"secret_fingerprint", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('webhook_configs') WHERE name = ?`, column.name).Scan(&columns); err != nil {
			return fmt.Errorf("inspect webhook schema: %w", err)
		}
		if columns == 0 {
			if _, err := tx.Exec(`ALTER TABLE webhook_configs ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
				return fmt.Errorf("add webhook %s: %w", column.name, err)
			}
		}
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_webhook_secret_fingerprint ON webhook_configs(secret_fingerprint)`); err != nil {
		return fmt.Errorf("index webhook secret fingerprints: %w", err)
	}
	// Rows written before allowlists kept path case were lowercased; they
	// gain case_sensitive = 0 and keep matching case-insensitively until
	// the webhook is saved again.
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('webhook_allowed_repos') WHERE name = 'case_sensitive'`).Scan(&columns); err != nil {
		return fmt.Errorf("inspect webhook repository schema: %w", err)
	}
	if columns == 0 {
		if _, err := tx.Exec(`ALTER TABLE webhook_allowed_repos ADD COLUMN case_sensitive INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add webhook repository case sensitivity: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit webhook schema migration: %w", err)
	}
	return nil
}

// SetWebhookConfig creates or updates a webhook configuration for a site
// WebhookConfigChange reports what SetWebhookConfig changed, for the audit
// record.
type WebhookConfigChange string

const (
	WebhookConfigCreated   WebhookConfigChange = "created"
	WebhookConfigReenabled WebhookConfigChange = "re-enabled"
	WebhookSecretRotated   WebhookConfigChange = "secret-rotated"
	WebhookPolicyUpdated   WebhookConfigChange = "policy-updated"
)

// SetWebhookConfig creates, re-enables, or updates a site's webhook and
// enables it. A new secret or a re-enable advances the secret generation.
func (wcs *WebhookConfigStore) SetWebhookConfig(site, secret string, repos, refPatterns []string) error {
	_, err := wcs.ConfigureWebhook(site, secret, repos, refPatterns)
	return err
}

// ConfigureWebhook is SetWebhookConfig that also reports what changed.
func (wcs *WebhookConfigStore) ConfigureWebhook(site, secret string, repos, refPatterns []string) (change WebhookConfigChange, err error) {
	wcs.mu.Lock()
	defer wcs.mu.Unlock()

	tx, err := beginImmediate(context.Background(), wcs.db)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	storedSecret, sealed, err := sealWebhookSecret(wcs.box, site, secret)
	if err != nil {
		return "", err
	}
	fingerprint := wcs.fingerprintLocked(secret)
	if fingerprint != "" {
		if err := wcs.refuseSecretReuseLocked(tx, site, fingerprint); err != nil {
			return "", err
		}
	}
	var id int64
	var previousSecret string
	var previousSealed, enabled bool
	err = tx.QueryRow("SELECT id, webhook_secret, secret_sealed, enabled FROM webhook_configs WHERE site = ?", site).Scan(&id, &previousSecret, &previousSealed, &enabled)
	if err != nil && err != sql.ErrNoRows {
		return "", err
	}
	if err == nil {
		if previousSecret, err = wcs.openSecretLocked(site, previousSecret, previousSealed); err != nil {
			return "", err
		}
	}

	if err == sql.ErrNoRows {
		result, err := tx.Exec(
			"INSERT INTO webhook_configs (site, webhook_secret, secret_sealed, secret_fingerprint, secret_generation) VALUES (?, ?, ?, ?, 1)",
			site, storedSecret, sealed, fingerprint,
		)
		if err != nil {
			return "", err
		}
		change = WebhookConfigCreated
		if id, err = result.LastInsertId(); err != nil {
			return "", err
		}
	} else {
		// A new secret, or re-enabling a disabled webhook, revokes every
		// delivery accepted before it. Configuring a webhook also enables it.
		advance := 0
		change = WebhookPolicyUpdated
		switch {
		case !enabled:
			advance, change = 1, WebhookConfigReenabled
		case subtle.ConstantTimeCompare([]byte(previousSecret), []byte(secret)) != 1:
			advance, change = 1, WebhookSecretRotated
		}
		_, err := tx.Exec(
			"UPDATE webhook_configs SET webhook_secret = ?, secret_sealed = ?, secret_fingerprint = ?, enabled = 1, secret_generation = secret_generation + ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?",
			storedSecret, sealed, fingerprint, advance, id,
		)
		if err != nil {
			return "", err
		}
	}

	if _, err := tx.Exec("DELETE FROM webhook_allowed_repos WHERE webhook_id = ?", id); err != nil {
		return "", err
	}

	for _, repo := range repos {
		if repo == "" {
			continue
		}
		_, err := tx.Exec(
			"INSERT INTO webhook_allowed_repos (webhook_id, repository_url, case_sensitive) VALUES (?, ?, 1)",
			id, canonicalGitRepositoryURL(repo),
		)
		if err != nil {
			return "", err
		}
	}

	if _, err := tx.Exec("DELETE FROM webhook_allowed_refs WHERE webhook_id = ?", id); err != nil {
		return "", err
	}

	for _, pattern := range refPatterns {
		if pattern == "" {
			continue
		}
		_, err := tx.Exec(
			"INSERT INTO webhook_allowed_refs (webhook_id, ref_pattern) VALUES (?, ?)",
			id, strings.TrimSpace(pattern),
		)
		if err != nil {
			return "", err
		}
	}

	if err := tx.Commit(); err != nil {
		return "", err
	}
	return change, nil
}

// GetWebhookConfig retrieves the webhook configuration for a site
func (wcs *WebhookConfigStore) GetWebhookConfig(site string) (*GitWebhookConfig, error) {
	wcs.mu.RLock()
	defer wcs.mu.RUnlock()

	var id int64
	var secret, fingerprint string
	var sealed bool
	var generation int64
	var enabledAt time.Time

	err := wcs.db.QueryRow(
		"SELECT id, webhook_secret, secret_sealed, secret_fingerprint, secret_generation, created_at FROM webhook_configs WHERE site = ? AND enabled = 1",
		site,
	).Scan(&id, &secret, &sealed, &fingerprint, &generation, &enabledAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if secret, err = wcs.openSecretLocked(site, secret, sealed); err != nil {
		return nil, err
	}
	shared, err := wcs.secretSharedLocked(site, fingerprint)
	if err != nil {
		return nil, err
	}

	config := &GitWebhookConfig{
		Site:             site,
		WebhookSecret:    secret,
		SecretShared:     shared,
		SecretGeneration: generation,
		EnabledAt:        enabledAt,
		Repositories:     []string{},
		AllowedRefs:      []string{},
	}

	rows, err := wcs.db.Query(
		"SELECT repository_url, case_sensitive FROM webhook_allowed_repos WHERE webhook_id = ? ORDER BY repository_url",
		id,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var repo string
		var caseSensitive bool
		if err := rows.Scan(&repo, &caseSensitive); err != nil {
			return nil, err
		}
		config.Repositories = append(config.Repositories, repo)
		if !caseSensitive {
			config.legacyRepositories = append(config.legacyRepositories, repo)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}

	rows, err = wcs.db.Query(
		"SELECT ref_pattern FROM webhook_allowed_refs WHERE webhook_id = ? ORDER BY ref_pattern",
		id,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var pattern string
		if err := rows.Scan(&pattern); err != nil {
			return nil, err
		}
		config.AllowedRefs = append(config.AllowedRefs, pattern)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}

	return config, nil
}

// RevokeWebhookConfig removes every webhook authorization a site name holds:
// it disables the webhook, discards its secret and allowlists, and advances
// its secret generation so no delivery queued under it can run. The row is
// kept so generations never restart for a reused site name. It is idempotent
// and a no-op for a site that never had a webhook.
func (wcs *WebhookConfigStore) RevokeWebhookConfig(site string) error {
	wcs.mu.Lock()
	defer wcs.mu.Unlock()

	tx, err := beginImmediate(context.Background(), wcs.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	var secret string
	var enabled bool
	err = tx.QueryRow("SELECT id, webhook_secret, enabled FROM webhook_configs WHERE site = ?", site).Scan(&id, &secret, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if enabled || secret != "" {
		if _, err := tx.Exec("UPDATE webhook_configs SET enabled = 0, webhook_secret = '', secret_generation = secret_generation + 1, updated_at = CURRENT_TIMESTAMP WHERE id = ?", id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("DELETE FROM webhook_allowed_repos WHERE webhook_id = ?", id); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM webhook_allowed_refs WHERE webhook_id = ?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// DisableWebhookConfig disables webhooks for a site
func (wcs *WebhookConfigStore) DisableWebhookConfig(site string) error {
	wcs.mu.Lock()
	defer wcs.mu.Unlock()

	_, err := wcs.db.Exec(
		"UPDATE webhook_configs SET enabled = 0, updated_at = CURRENT_TIMESTAMP WHERE site = ?",
		site,
	)
	return err
}
