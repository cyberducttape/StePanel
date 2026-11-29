package stepanel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
	"github.com/cyberducttape/StePanel/internal/secretbox"
)

func (a *App) applyEnvironment(ctx context.Context, access SiteCapability, vars map[string]environmentValue) error {
	return a.applyEnvironmentLocked(ctx, access.Site(), vars)
}

// applyEnvironmentLocked is an internal method for background reconciliation loops
// that operate on already-persisted desired state. This is intentionally excluded
// from the capability model since reconciliation has no request/job context.
func (a *App) applyEnvironmentLocked(ctx context.Context, site string, vars map[string]environmentValue) error {
	lines := make([]string, 0, len(vars))
	for name, value := range vars {
		if strings.ContainsAny(value.Value, "\x00\r\n") {
			return errors.New("environment values may not contain NUL or newlines")
		}
		lines = append(lines, name+"="+encodeSystemdEnvironmentValue(value.Value))
	}
	sort.Strings(lines)
	commandCtx, cancel := context.WithTimeout(ctx, helperConfigMutationTimeout)
	defer cancel()
	content := strings.Join(lines, "\n") + "\n"
	if a.Config.Production {
		client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
		if err != nil {
			return err
		}
		response, err := client.Execute(commandCtx, &rootbroker.Request{RequestType: "environment", Environment: &rootbroker.EnvironmentRequest{Action: "apply", Site: site, Content: content}})
		if err != nil {
			return err
		}
		if !response.OK {
			return errors.New(response.Error)
		}
		return nil
	}
	_, err, _ := runAllowlistedHelperOutput(commandCtx, a.Config, []byte(content), a.Config.AppCtl, "env-apply", site)
	return err
}

// encodeSystemdEnvironmentValue quotes a value for systemd EnvironmentFile=
// so the process sees it byte-for-byte. Inside double quotes systemd strips
// one backslash before ", \, ` and $ and keeps every other byte literally,
// including spaces, '#', and single quotes. NUL, CR, and LF are rejected
// before encoding.
func encodeSystemdEnvironmentValue(value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	b.WriteByte('"')
	for i := 0; i < len(value); i++ {
		switch c := value[i]; c {
		case '"', '\\', '`', '$':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func (a *App) reconcileEnvironments(ctx context.Context) (reconciled []string, failed map[string]string) {
	failed = map[string]string{}
	a.Environments.mu.RLock()
	sites := make([]string, 0, len(a.Environments.values))
	for site := range a.Environments.values {
		sites = append(sites, site)
	}
	a.Environments.mu.RUnlock()
	for _, site := range sites {
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, site)
		if lockErr != nil {
			failed[site] = lockErr.Error()
			continue
		}
		// Read the desired state only under the site's lock: a snapshot taken
		// before it could be older than an update that completed meanwhile,
		// and applying it would put the host back on the old variables.
		a.Environments.mu.RLock()
		vars, exists := a.Environments.values[site]
		vars = cloneEnvironmentValues(vars)
		a.Environments.mu.RUnlock()
		if !exists {
			releaseUnlock()
			continue
		}
		if err := a.applyEnvironmentLocked(operationCtx, site, vars); err != nil {
			failed[site] = err.Error()
			releaseUnlock()
			continue
		}
		if err := operationCtx.Err(); err != nil {
			failed[site] = "apply cancelled; reconciliation remains pending"
			releaseUnlock()
			continue
		}
		reconciled = append(reconciled, site)
		releaseUnlock()
	}
	return reconciled, failed
}

type environmentValue struct {
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

// environmentUpdate is one entry of a PUT request. Secrets are redacted on
// read, so a client cannot round-trip them; the operation states intent
// explicitly instead of letting a blank value imply deletion.
type environmentUpdate struct {
	Operation string `json:"operation,omitempty"`
	Value     string `json:"value"`
	Secret    bool   `json:"secret"`
}

const (
	environmentOperationSet      = "set"
	environmentOperationPreserve = "preserve"
	environmentOperationDelete   = "delete"
)

// mergeEnvironmentUpdate applies updates on top of the current variables.
// Variables omitted from the update are kept unchanged, "preserve" keeps an
// existing variable's stored value, and "delete" is the only way to remove one.
// A blank secret without an explicit operation is rejected because it is
// indistinguishable from a redacted secret echoed back by a client.
func mergeEnvironmentUpdate(current map[string]environmentValue, updates map[string]environmentUpdate) (map[string]environmentValue, error) {
	next := cloneEnvironmentValues(current)
	if next == nil {
		next = map[string]environmentValue{}
	}
	for name, update := range updates {
		if !validEnvName(name) {
			return nil, fmt.Errorf("invalid environment variable name %q", name)
		}
		if reservedEnvName(name) {
			return nil, fmt.Errorf("environment variable %s is reserved", name)
		}
		if !utf8.ValidString(update.Value) {
			return nil, fmt.Errorf("value for %s is not valid UTF-8", name)
		}
		// Checked here, before anything is stored: the host file holds one
		// variable per line, so these could never be applied.
		if strings.ContainsAny(update.Value, "\x00\r\n") {
			return nil, fmt.Errorf("value for %s may not contain NUL or line breaks", name)
		}
		switch update.Operation {
		case "", environmentOperationSet:
			if update.Secret && update.Value == "" && update.Operation == "" {
				return nil, fmt.Errorf("secret %s has a blank value; use operation \"preserve\" to keep it or \"delete\" to remove it", name)
			}
			next[name] = environmentValue{Value: update.Value, Secret: update.Secret}
		case environmentOperationPreserve:
			if _, ok := next[name]; !ok {
				return nil, fmt.Errorf("cannot preserve %s: variable does not exist", name)
			}
		case environmentOperationDelete:
			delete(next, name)
		default:
			return nil, fmt.Errorf("unsupported operation %q for %s", update.Operation, name)
		}
	}
	// The rendered file must fit the root broker's 1 MiB limit, or the merged
	// state could be stored but never applied.
	rendered := 0
	for name, value := range next {
		rendered += len(name) + 1 + len(encodeSystemdEnvironmentValue(value.Value)) + 1
	}
	if rendered > maxRenderedEnvironmentBytes {
		return nil, fmt.Errorf("environment is too large: %d bytes once rendered, limit %d", rendered, maxRenderedEnvironmentBytes)
	}
	return next, nil
}

// maxRenderedEnvironmentBytes stays below the root broker's 1 MiB content
// limit for an environment request.
const maxRenderedEnvironmentBytes = 1<<20 - 4096

// reservedEnvName reports names a site may not set: variables that steer the
// dynamic loader, the C library or a shell before any program code runs, the
// ones systemd itself passes to services, and StePanel's own. Site variables
// reach only the site's own processes (stepanel-env-exec), so this is defense
// in depth; stepanel-appctl env-apply refuses the same names.
func reservedEnvName(name string) bool {
	switch name {
	case "GLIBC_TUNABLES", "GCONV_PATH", "LOCPATH", "NLSPATH", "HOSTALIASES", "RES_OPTIONS", "LOCALDOMAIN",
		"BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS", "PS4", "IFS", "NOTIFY_SOCKET", "INVOCATION_ID", "CREDENTIALS_DIRECTORY":
		return true
	}
	for _, prefix := range []string{"LD_", "MALLOC_", "SYSTEMD_", "LISTEN_", "STEPANEL_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

type EnvironmentStore struct {
	mu   sync.RWMutex
	path string
	// key is the pre-v2 key (SHA-256 of the secret); box seals secrets bound
	// to their site and variable name.
	key    []byte
	box    *secretbox.Box
	values map[string]map[string]environmentValue
	// legacyAllowed permits reading secrets sealed without context binding
	// until the store has been migrated; legacySeen records that one was read.
	legacyAllowed bool
	legacySeen    bool
	// rows, when bound (bindEnvironment), makes the environment tables the
	// store's persistence.
	rows *keyedRowState[map[string]environmentValue]
}

// environmentSecretPrefix marks secrets sealed by secretbox. It cannot occur
// in the legacy format, which is plain base64.
const environmentSecretPrefix = "v2:"
const maxEnvironmentStateBytes = 4 << 20

// OpenEnvironmentStore opens the store sealed with secret. previous lists
// retired keys (newest first) that still open secrets sealed before a key
// rotation; completeKeyRotation re-seals them under secret.
func OpenEnvironmentStore(path, secret string, previous ...string) (*EnvironmentStore, error) {
	store := &EnvironmentStore{path: path, values: map[string]map[string]environmentValue{}, legacyAllowed: true}
	if strings.TrimSpace(secret) == "" && len(previous) > 0 {
		return nil, errors.New("previous environment keys require STEPANEL_ENVIRONMENT_KEY")
	}
	if strings.TrimSpace(secret) != "" {
		h := sha256.Sum256([]byte(secret))
		store.key = h[:]
		box, err := secretbox.NewWithPrevious([]byte(secret), keyBytes(previous), "environment")
		if err != nil {
			return nil, err
		}
		store.box = box
	}
	data, err := readStateFile(path, maxEnvironmentStateBytes)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	values, err := store.decodePersisted(data)
	if err != nil {
		return nil, err
	}
	store.values = values
	return store, nil
}

// decodePersisted converts the durable representation (secrets encrypted)
// into a fresh runtime map (secrets in plaintext). It is the only path from
// persisted bytes to live environment state.
func (s *EnvironmentStore) decodePersisted(data []byte) (map[string]map[string]environmentValue, error) {
	values := map[string]map[string]environmentValue{}
	if err := json.Unmarshal(data, &values); err != nil {
		return nil, fmt.Errorf("decode environment state: %w", err)
	}
	for site, vars := range values {
		if vars == nil {
			vars = map[string]environmentValue{}
			values[site] = vars
		}
		for name, value := range vars {
			if !value.Secret {
				continue
			}
			if len(s.key) == 0 {
				return nil, errors.New("environment encryption key is required to read secret values")
			}
			plain, err := s.decrypt(site, name, value.Value)
			if err != nil {
				return nil, fmt.Errorf("decrypt %s/%s: %w", site, name, err)
			}
			value.Value = plain
			vars[name] = value
		}
	}
	return values, nil
}

// encodePersisted converts runtime state into its durable representation
// without mutating the live map.
func (s *EnvironmentStore) encodePersisted() ([]byte, error) {
	out := make(map[string]map[string]environmentValue, len(s.values))
	for site, vars := range s.values {
		out[site] = map[string]environmentValue{}
		for name, value := range vars {
			if value.Secret {
				encrypted, err := s.encrypt(site, name, value.Value)
				if err != nil {
					return nil, err
				}
				value.Value = encrypted
			}
			out[site][name] = value
		}
	}
	return json.MarshalIndent(out, "", "  ")
}

func (s *EnvironmentStore) encrypt(site, name, value string) (string, error) {
	if s.box == nil {
		return "", errors.New("environment encryption key is not configured")
	}
	sealed, err := s.box.Seal([]byte(value), site, name)
	if err != nil {
		return "", err
	}
	return environmentSecretPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *EnvironmentStore) decrypt(site, name, value string) (string, error) {
	if s.box == nil {
		return "", errors.New("environment encryption key is not configured")
	}
	if encoded, ok := strings.CutPrefix(value, environmentSecretPrefix); ok {
		raw, err := base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return "", errors.New("invalid encrypted value")
		}
		plain, err := s.box.Open(raw, site, name)
		return string(plain), err
	}
	if !s.legacyAllowed {
		return "", errors.New("secret is not bound to its site and variable; legacy ciphertexts are no longer accepted")
	}
	raw, err := base64.RawStdEncoding.DecodeString(value)
	if err != nil {
		return "", errors.New("invalid encrypted value")
	}
	plain, err := secretbox.OpenLegacyWithKey(s.key, raw)
	if err != nil {
		return "", err
	}
	s.legacySeen = true
	return string(plain), nil
}

// setLegacyCiphertextAllowed applies the store's migration state before the
// durable state is loaded.
func (s *EnvironmentStore) setLegacyCiphertextAllowed(allowed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.legacyAllowed = allowed
}

// completeKeyRotation re-seals every secret under the current key when any
// secret loaded so far opened only with a previous key.
func (s *EnvironmentStore) completeKeyRotation() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.box == nil {
		return 0, nil
	}
	opened := s.box.OpenedWithPrevious()
	if opened == 0 {
		return 0, nil
	}
	if s.rows.bound() {
		s.rows.rewriteAll()
	}
	if err := s.persistLocked(); err != nil {
		return 0, fmt.Errorf("re-seal environment secrets under the current STEPANEL_ENVIRONMENT_KEY: %w", err)
	}
	return opened, nil
}

// completeEncryptionMigration re-seals any legacy secret in the
// context-bound format, records the migration, and from then on refuses
// legacy ciphertexts.
func (s *EnvironmentStore) completeEncryptionMigration(db *sql.DB) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.legacyAllowed {
		return nil
	}
	if s.legacySeen {
		if s.rows.bound() {
			s.rows.rewriteAll()
		}
		if err := s.persistLocked(); err != nil {
			return fmt.Errorf("re-seal environment secrets: %w", err)
		}
	}
	if err := markContextBoundEncryption(db, encryptionStoreEnvironment); err != nil {
		return err
	}
	if db != nil {
		s.legacyAllowed, s.legacySeen = false, false
	}
	return nil
}

func (s *EnvironmentStore) persistLocked() error {
	if s.rows.bound() {
		return s.environmentRows().persist(s.rows, s.values)
	}
	data, err := s.encodePersisted()
	if err != nil {
		return err
	}
	return writeAtomic(s.path, append(data, '\n'), 0600)
}

func cloneEnvironmentValues(values map[string]environmentValue) map[string]environmentValue {
	if values == nil {
		return nil
	}
	copy := make(map[string]environmentValue, len(values))
	for name, value := range values {
		copy[name] = value
	}
	return copy
}

// replaceSiteValues publishes one site's environment state only if its durable
// representation is persisted. On failure, restore the last in-memory state so
// callers never observe an uncommitted desired-state change.
func (s *EnvironmentStore) replaceSiteValues(site string, values map[string]environmentValue, exists bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = make(map[string]map[string]environmentValue)
	}
	var next *map[string]environmentValue
	if exists {
		copy := cloneEnvironmentValues(values)
		next = &copy
	}
	return persistMapKeyChange(s.values, site, next, s.persistLocked)
}

func (a *App) removeEnvironment(ctx context.Context, access SiteCapability) error {
	return a.removeEnvironmentLocked(ctx, access.Site())
}

// removeEnvironmentLocked is an internal method for background reconciliation
// and site lifecycle operations. This is intentionally excluded from the
// capability model for internal cleanup operations.
func (a *App) removeEnvironmentLocked(ctx context.Context, site string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	empty := map[string]environmentValue{}
	// Persist the empty desired state before changing the host. If the process
	// stops after this point, startup reconciliation will still remove the host
	// environment instead of restoring stale values from an older snapshot.
	a.Environments.mu.Lock()
	if err := ctx.Err(); err != nil {
		a.Environments.mu.Unlock()
		return err
	}
	err := persistMapKeyChange(a.Environments.values, site, &empty, a.Environments.persistLocked)
	a.Environments.mu.Unlock()
	if err != nil {
		return fmt.Errorf("environment desired state save failed: %w", err)
	}
	if err := a.applyEnvironmentLocked(ctx, site, empty); err != nil {
		return fmt.Errorf("remove environment from host: %w", err)
	}
	a.Environments.mu.Lock()
	if err := ctx.Err(); err != nil {
		a.Environments.mu.Unlock()
		return fmt.Errorf("environment removal completed but reconciliation is pending: %w", err)
	}
	if err := persistMapKeyChange(a.Environments.values, site, (*map[string]environmentValue)(nil), a.Environments.persistLocked); err != nil {
		// The durable empty map is already the desired state. Retain it in
		// memory so a later reconciliation can safely repeat the cleanup.
		a.Environments.mu.Unlock()
		return fmt.Errorf("environment metadata cleanup pending: %w", err)
	}
	a.Environments.mu.Unlock()
	return nil
}

func (a *App) siteEnvironment(w http.ResponseWriter, r *http.Request) {
	site := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/sites/environment/"), "/")
	if site == "" || strings.Contains(site, "/") || safeUser(site) == "" {
		http.Error(w, "invalid site", 422)
		return
	}
	access, ok := a.requireSiteAccess(w, r, site, "site is not assigned to this account", 403)
	if !ok {
		return
	}
	if a.Environments == nil || len(a.Environments.key) == 0 {
		http.Error(w, "environment management is not configured", 503)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if !a.Auth.HasRequiredCustomerScope(r, "environment:read") {
			http.Error(w, "API token lacks the environment:read scope", 403)
			return
		}
		a.Environments.mu.RLock()
		vars := a.Environments.values[site]
		result := map[string]any{}
		for name, value := range vars {
			if value.Secret {
				result[name] = map[string]any{"secret": true, "configured": value.Value != ""}
			} else {
				result[name] = value.Value
			}
		}
		a.Environments.mu.RUnlock()
		writeJSON(w, 200, map[string]any{"site": site, "environment": result})
	case http.MethodPut:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", 403)
			return
		}
		if !a.Auth.HasRequiredCustomerScope(r, "environment:write") {
			http.Error(w, "API token lacks the environment:write scope", 403)
			return
		}
		var updates map[string]environmentUpdate
		if err := decodeJSON(w, r, 64<<10, &updates); err != nil {
			http.Error(w, "invalid JSON", 400)
			return
		}
		for name := range updates {
			if !validEnvName(name) {
				http.Error(w, "invalid environment variable name", 422)
				return
			}
		}
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
		if lockErr != nil {
			http.Error(w, "environment mutation is busy", http.StatusConflict)
			return
		}
		defer releaseUnlock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "environment mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, auditErr := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.environment.updated", site, fmt.Sprintf("%d variable change(s)", len(updates)))
		if auditErr != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		a.Environments.mu.Lock()
		previous := a.Environments.values[site]
		input, mergeErr := mergeEnvironmentUpdate(previous, updates)
		if mergeErr != nil {
			a.Environments.mu.Unlock()
			intent.Failed(mergeErr.Error())
			http.Error(w, mergeErr.Error(), 422)
			return
		}
		err := persistMapKeyChange(a.Environments.values, site, &input, a.Environments.persistLocked)
		a.Environments.mu.Unlock()
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, "environment state could not be saved", 503)
			return
		}
		if err := a.applyEnvironment(operationCtx, access, input); err != nil {
			intent.Completed(fmt.Sprintf("%d variables; persisted, host reconciliation pending", len(input)))
			http.Error(w, "environment is pending host reconciliation", 502)
			return
		}
		intent.Completed(fmt.Sprintf("%d variables", len(input)))
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "environment update cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		w.WriteHeader(204)
	case http.MethodDelete:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", 403)
			return
		}
		if !a.Auth.HasRequiredCustomerScope(r, "environment:write") {
			http.Error(w, "API token lacks the environment:write scope", 403)
			return
		}
		operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(r.Context(), site)
		if lockErr != nil {
			http.Error(w, "environment mutation is busy", http.StatusConflict)
			return
		}
		defer releaseUnlock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "environment mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.environment.deleted", site, "removal of all variables")
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		if err := a.removeEnvironment(operationCtx, access); err != nil {
			if strings.Contains(err.Error(), "metadata cleanup pending") {
				intent.Completed("all variables removed; metadata cleanup pending")
			} else {
				intent.Failed(err.Error())
			}
			if strings.Contains(err.Error(), "desired state save failed") {
				http.Error(w, "environment state could not be saved", 503)
			} else if strings.Contains(err.Error(), "metadata cleanup pending") {
				http.Error(w, "environment removed but metadata cleanup is pending", 503)
			} else {
				http.Error(w, "environment could not be removed from site services", 502)
			}
			return
		}
		intent.Completed("all variables removed")
		w.WriteHeader(204)
	}
}

// validEnvName must accept exactly what stepanel-appctl env-apply accepts
// (^[A-Za-z_][A-Za-z0-9_]*=); a name the host rejects would otherwise become
// desired state that reconciliation can never apply.
func validEnvName(name string) bool {
	if name == "" || len(name) > 128 || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for _, c := range name {
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
