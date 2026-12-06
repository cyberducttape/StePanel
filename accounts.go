package stepanel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cyberducttape/StePanel/internal/accounts"
	passwordvalidation "github.com/cyberducttape/StePanel/internal/password"
	"github.com/cyberducttape/StePanel/internal/secretbox"
	"github.com/skip2/go-qrcode"
	"golang.org/x/crypto/bcrypt"
)

// The account model lives in internal/accounts; these names keep the root
// package's callers unchanged while the store is extracted incrementally.
type (
	HostingPlan           = accounts.HostingPlan
	HostingAccount        = accounts.HostingAccount
	HostingAccountSummary = accounts.Summary
)

// hostingPlans is the built-in plan table (the same map as accounts.Plans).
var hostingPlans = accounts.Plans

func publicHostingAccount(account HostingAccount) HostingAccountSummary {
	return accounts.Public(account)
}

func accountTenantID(account HostingAccount) string { return accounts.TenantID(account) }

func accountRole(account HostingAccount) string { return accounts.Role(account) }

// AccountStore holds customer identities and site assignments. Administrator
// credentials remain environment-managed and are deliberately never copied to
// this file.
type AccountStore struct {
	mu       sync.RWMutex
	path     string
	db       *sql.DB
	key      []byte // pre-v2 key: SHA-256 of the account key
	box      *secretbox.Box
	accounts map[string]HostingAccount
	// rows records, per account, the exact durable payload this process last
	// read or wrote and the plaintext image it decoded to. Mutations write
	// only accounts whose image changed, and only while the durable row still
	// holds that payload, so a concurrent change made by another StePanel
	// process is detected instead of overwritten.
	rows                  map[string]accountRow
	administratorUsername string
	// legacyTOTP permits reading TOTP seeds sealed without binding to their
	// username until the store has been migrated; legacyTOTPSeen records
	// that one was read.
	legacyTOTP     atomic.Bool
	legacyTOTPSeen atomic.Bool
}

// accountTOTPPrefix marks TOTP seeds sealed by secretbox. It cannot occur in
// the legacy format, which is plain base32.
const accountTOTPPrefix = "v2:"

// configureAccountKey derives both the legacy key and the context-bound box.
// accountKey is the current key followed by previous keys (newest first)
// that still open seeds sealed before a key rotation.
func (s *AccountStore) configureAccountKey(accountKey []string) error {
	s.legacyTOTP.Store(true)
	if len(accountKey) == 0 || strings.TrimSpace(accountKey[0]) == "" {
		if len(accountKey) > 1 {
			return errors.New("previous account keys require STEPANEL_ACCOUNT_KEY")
		}
		return nil
	}
	h := sha256.Sum256([]byte(accountKey[0]))
	s.key = h[:]
	box, err := secretbox.NewWithPrevious([]byte(accountKey[0]), keyBytes(accountKey[1:]), "account-totp")
	if err != nil {
		return err
	}
	s.box = box
	return nil
}

// sealTOTP seals a TOTP seed bound to its username, so it cannot be moved
// onto another account to bypass MFA.
func (s *AccountStore) sealTOTP(username, secret string) (string, error) {
	if s.box == nil {
		return "", errors.New("account TOTP encryption key is not configured")
	}
	sealed, err := s.box.Seal([]byte(secret), username)
	if err != nil {
		return "", err
	}
	return accountTOTPPrefix + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sealed), nil
}

func (s *AccountStore) openTOTP(username, value string) (string, error) {
	if s.box == nil {
		return "", errors.New("encrypted account TOTP requires STEPANEL_ACCOUNT_KEY")
	}
	if encoded, ok := strings.CutPrefix(value, accountTOTPPrefix); ok {
		raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(encoded)
		if err != nil {
			return "", errors.New("invalid encrypted TOTP")
		}
		plain, err := s.box.Open(raw, username)
		return string(plain), err
	}
	if !s.legacyTOTP.Load() {
		return "", errors.New("TOTP seed is not bound to its account; legacy ciphertexts are no longer accepted")
	}
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(value)
	if err != nil {
		return "", errors.New("invalid encrypted TOTP")
	}
	plain, err := secretbox.OpenLegacyWithKey(s.key, raw)
	if err != nil {
		return "", err
	}
	s.legacyTOTPSeen.Store(true)
	return string(plain), nil
}

func OpenAccountStore(path string, accountKey ...string) (*AccountStore, error) {
	store := &AccountStore{path: path, accounts: make(map[string]HostingAccount), administratorUsername: "admin"}
	if err := store.configureAccountKey(accountKey); err != nil {
		return nil, err
	}
	data, err := readStateFile(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if errors.Is(err, errStateFileTooLarge) {
		return nil, errors.New("account state exceeds 1 MiB")
	}
	if err != nil {
		return nil, fmt.Errorf("read account state: %w", err)
	}
	var accounts []HostingAccount
	if err := json.Unmarshal(data, &accounts); err != nil {
		return nil, fmt.Errorf("decode account state: %w", err)
	}
	if err := store.loadAccounts(accounts); err != nil {
		return nil, err
	}
	return store, nil
}

// OpenAccountStoreDB uses the control-plane database as the authoritative
// account and site-ownership store. legacyPath is imported only when the
// database has no account rows.
func OpenAccountStoreDB(db *sql.DB, legacyPath string, accountKey ...string) (*AccountStore, error) {
	store := &AccountStore{db: db, accounts: make(map[string]HostingAccount), rows: make(map[string]accountRow), administratorUsername: "admin"}
	if err := store.configureAccountKey(accountKey); err != nil {
		return nil, err
	}
	legacyAllowed, err := legacyCiphertextAllowed(db, encryptionStoreAccountTOTP)
	if err != nil {
		return nil, err
	}
	store.legacyTOTP.Store(legacyAllowed)
	rows, err := db.Query(`SELECT payload FROM accounts ORDER BY username`)
	if err != nil {
		return nil, fmt.Errorf("read durable account state: %w", err)
	}
	var payloads [][]byte
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("read durable account row: %w", err)
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close durable account state: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate durable account state: %w", err)
	}
	if len(payloads) == 0 && legacyPath != "" {
		legacy, legacyErr := OpenAccountStore(legacyPath, accountKey...)
		if legacyErr != nil && !errors.Is(legacyErr, os.ErrNotExist) {
			return nil, fmt.Errorf("load legacy account state: %w", legacyErr)
		}
		if legacyErr == nil {
			for username, account := range legacy.accounts {
				store.accounts[username] = account
			}
			if len(store.accounts) > 0 {
				if err := store.persistAllLocked(); err != nil {
					return nil, fmt.Errorf("migrate legacy account state: %w", err)
				}
			}
		}
	} else {
		for _, payload := range payloads {
			if len(payload) > 1<<20 {
				return nil, errors.New("account payload exceeds 1 MiB")
			}
			var account HostingAccount
			if err := json.Unmarshal(payload, &account); err != nil {
				return nil, fmt.Errorf("decode durable account state: %w", err)
			}
			if account.TOTPEncrypted {
				if len(store.key) == 0 {
					return nil, errors.New("encrypted account TOTP requires STEPANEL_ACCOUNT_KEY")
				}
				plain, err := store.openTOTP(account.Username, account.TOTPSecret)
				if err != nil {
					return nil, fmt.Errorf("decrypt account TOTP: %w", err)
				}
				account.TOTPSecret, account.TOTPEncrypted = plain, false
			}
			if err := store.addLoadedAccount(account); err != nil {
				return nil, err
			}
			image, err := accountImage(store.accounts[account.Username])
			if err != nil {
				return nil, err
			}
			store.rows[account.Username] = accountRow{payload: payload, image: image}
		}
	}
	if len(store.accounts) > 0 {
		var ownershipCount int
		if err := db.QueryRow(`SELECT COUNT(*) FROM tenant_sites`).Scan(&ownershipCount); err != nil {
			return nil, fmt.Errorf("inspect durable site ownership: %w", err)
		}
		if ownershipCount == 0 {
			if err := store.persistAllLocked(); err != nil {
				return nil, fmt.Errorf("migrate durable site ownership: %w", err)
			}
		}
	}
	if store.box != nil && store.box.OpenedWithPrevious() > 0 {
		// A key rotation: seal every seed under the current key so the
		// previous key can be retired.
		if err := store.persistAllLocked(); err != nil {
			return nil, fmt.Errorf("re-seal account TOTP seeds under the current STEPANEL_ACCOUNT_KEY: %w", err)
		}
		log.Printf("key rotation: re-sealed %d account TOTP seed(s) opened with a previous STEPANEL_ACCOUNT_KEY", store.box.OpenedWithPrevious())
	}
	if store.legacyTOTP.Load() {
		// Re-seal legacy TOTP seeds bound to their usernames, then refuse the
		// legacy format from now on.
		if store.legacyTOTPSeen.Load() {
			if err := store.persistAllLocked(); err != nil {
				return nil, fmt.Errorf("re-seal account TOTP seeds: %w", err)
			}
		}
		if err := markContextBoundEncryption(db, encryptionStoreAccountTOTP); err != nil {
			return nil, err
		}
		store.legacyTOTP.Store(false)
		store.legacyTOTPSeen.Store(false)
	}
	return store, nil
}

func (s *AccountStore) addLoadedAccount(account HostingAccount) error {
	if account.TenantID == "" {
		account.TenantID = account.Username
	}
	if account.Role == "" {
		account.Role = "owner"
	}
	if err := validateHostingAccount(account, false); err != nil {
		return fmt.Errorf("invalid account state: %w", err)
	}
	for _, assigned := range account.Sites {
		for username, existing := range s.accounts {
			for _, site := range existing.Sites {
				if site == assigned {
					return fmt.Errorf("invalid account state: site %q is assigned to both %q and %q", site, username, account.Username)
				}
			}
		}
	}
	if _, exists := s.accounts[account.Username]; exists {
		return fmt.Errorf("duplicate account %q", account.Username)
	}
	s.accounts[account.Username] = account
	return nil
}

func (s *AccountStore) loadAccounts(accounts []HostingAccount) error {
	for _, account := range accounts {
		if account.TOTPEncrypted {
			if len(s.key) == 0 {
				return errors.New("encrypted account TOTP requires STEPANEL_ACCOUNT_KEY")
			}
			plain, err := s.openTOTP(account.Username, account.TOTPSecret)
			if err != nil {
				return fmt.Errorf("decrypt account TOTP: %w", err)
			}
			account.TOTPSecret = plain
			account.TOTPEncrypted = false
		}
		if account.TenantID == "" {
			account.TenantID = account.Username
		}
		if account.Role == "" {
			account.Role = "owner"
		}
		if err := validateHostingAccount(account, false); err != nil {
			return fmt.Errorf("invalid account state: %w", err)
		}
		if err := s.addLoadedAccount(account); err != nil {
			return err
		}
	}
	return nil
}

// refreshFromDBLocked makes a mutating operation start from the durable
// account image. The process-local map is only a cache; trusting it for
// ownership or plan changes would allow a second panel process to overwrite
// newer assignments.
func (s *AccountStore) refreshFromDBLocked() error {
	if s.db == nil {
		return nil
	}
	rows, err := s.db.Query(`SELECT payload FROM accounts ORDER BY username`)
	if err != nil {
		return fmt.Errorf("read durable account state: %w", err)
	}
	defer rows.Close()
	refreshed := make(map[string]HostingAccount)
	refreshedRows := make(map[string]accountRow)
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return fmt.Errorf("read durable account row: %w", err)
		}
		var account HostingAccount
		if err := json.Unmarshal(payload, &account); err != nil {
			return fmt.Errorf("decode durable account state: %w", err)
		}
		if account.TOTPEncrypted {
			if len(s.key) == 0 {
				return errors.New("encrypted account TOTP requires STEPANEL_ACCOUNT_KEY")
			}
			plain, err := s.openTOTP(account.Username, account.TOTPSecret)
			if err != nil {
				return fmt.Errorf("decrypt account TOTP: %w", err)
			}
			account.TOTPSecret, account.TOTPEncrypted = plain, false
		}
		if account.TenantID == "" {
			account.TenantID = account.Username
		}
		if account.Role == "" {
			account.Role = "owner"
		}
		if err := validateHostingAccount(account, false); err != nil {
			return fmt.Errorf("invalid durable account state: %w", err)
		}
		if _, exists := refreshed[account.Username]; exists {
			return fmt.Errorf("duplicate durable account %q", account.Username)
		}
		refreshed[account.Username] = account
		image, err := accountImage(account)
		if err != nil {
			return err
		}
		refreshedRows[account.Username] = accountRow{payload: payload, image: image}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate durable account state: %w", err)
	}
	// Validate ownership uniqueness before replacing the cache.
	owned := make(map[string]string)
	for username, account := range refreshed {
		for _, site := range account.Sites {
			if previous, exists := owned[site]; exists && previous != username {
				return fmt.Errorf("durable site %q is assigned to both %q and %q", site, previous, username)
			}
			owned[site] = username
		}
	}
	s.accounts = refreshed
	s.rows = refreshedRows
	return nil
}

func validateHostingAccount(account HostingAccount, requireCreated bool) error {
	return accounts.Validate(account, requireCreated)
}

func bcryptCost(hash string) (int, error) { return bcrypt.Cost([]byte(hash)) }

func (s *AccountStore) Get(username string) (HostingAccount, bool) {
	if s.db != nil {
		var payload []byte
		if err := s.db.QueryRow(`SELECT payload FROM accounts WHERE username = ?`, username).Scan(&payload); err != nil {
			return HostingAccount{}, false
		}
		var account HostingAccount
		if err := json.Unmarshal(payload, &account); err != nil || account.Username != username {
			return HostingAccount{}, false
		}
		if account.TenantID == "" {
			account.TenantID = account.Username
		}
		if account.Role == "" {
			account.Role = "owner"
		}
		if account.TOTPEncrypted {
			if len(s.key) == 0 {
				return HostingAccount{}, false
			}
			plain, err := s.openTOTP(account.Username, account.TOTPSecret)
			if err != nil {
				return HostingAccount{}, false
			}
			account.TOTPSecret, account.TOTPEncrypted = plain, false
		}
		account.MFAConfigured = account.MFAConfigured || account.TOTPSecret != ""
		return account, true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	account, ok := s.accounts[username]
	if ok {
		account.MFAConfigured = account.MFAConfigured || account.TOTPSecret != ""
	}
	return account, ok
}

func (s *AccountStore) TenantSuspended(username string) bool {
	account, ok := s.Get(username)
	if !ok || account.Suspended {
		return account.Suspended
	}
	tenant, ok := s.Get(accountTenantID(account))
	return ok && tenant.Suspended
}

func (s *AccountStore) OwnsSite(username, site string) bool {
	account, ok := s.Get(username)
	if !ok {
		return false
	}
	tenantID := accountTenantID(account)
	if s.db != nil {
		var owner string
		if err := s.db.QueryRow(`SELECT username FROM tenant_sites WHERE site = ?`, site).Scan(&owner); err == nil {
			return owner == tenantID
		}
		return false
	}
	owner, ok := s.Get(tenantID)
	if !ok {
		return false
	}
	for _, candidate := range owner.Sites {
		if candidate == site {
			return true
		}
	}
	return false
}

// OwnerOfSite reads the durable ownership boundary used by destructive
// lifecycle operations. An empty owner means the site is not assigned.
func (s *AccountStore) OwnerOfSite(site string) (string, bool) {
	owner, ok, err := s.OwnerOfSiteWithError(site)
	if err != nil {
		return "", false
	}
	return owner, ok
}

// OwnerOfSiteWithError distinguishes an unassigned site from an unreadable
// durable ownership table. Destructive lifecycle code must not treat a
// database failure as proof that a site has no owner.
func (s *AccountStore) OwnerOfSiteWithError(site string) (string, bool, error) {
	if s.db != nil {
		var username string
		err := s.db.QueryRow(`SELECT username FROM tenant_sites WHERE site = ?`, site).Scan(&username)
		if err == nil {
			return username, true, nil
		}
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read owner for site %q: %w", site, err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for username, account := range s.accounts {
		for _, assigned := range account.Sites {
			if assigned == site {
				return username, true, nil
			}
		}
	}
	return "", false, nil
}

func (s *AccountStore) GetSites(username string) []string {
	sites, err := s.GetSitesWithError(username)
	if err != nil {
		return nil
	}
	return sites
}

// GetSitesWithError returns the durable site assignments without hiding query,
// row-scan, or iteration failures as an empty assignment list.
func (s *AccountStore) GetSitesWithError(username string) ([]string, error) {
	account, ok := s.Get(username)
	if !ok {
		return nil, nil
	}
	tenantID := accountTenantID(account)
	if s.db != nil {
		rows, err := s.db.Query(`SELECT site FROM tenant_sites WHERE username = ? ORDER BY site`, tenantID)
		if err != nil {
			return nil, fmt.Errorf("query sites for account %q: %w", username, err)
		}
		defer rows.Close()
		var sites []string
		for rows.Next() {
			var site string
			if err := rows.Scan(&site); err != nil {
				return nil, fmt.Errorf("scan site for account %q: %w", tenantID, err)
			}
			sites = append(sites, site)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate sites for account %q: %w", tenantID, err)
		}
		return sites, nil
	}
	owner, ok := s.Get(tenantID)
	if !ok {
		return nil, nil
	}
	return append([]string(nil), owner.Sites...), nil
}

// SetSuspended changes the account lifecycle state atomically and persists it
// before returning. Suspended accounts remain recoverable and retain their
// assignments; hosting termination is intentionally a separate destructive
// workflow.
func (s *AccountStore) SetSuspended(username string, suspended bool) (HostingAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, err
	}
	account, ok := s.accounts[username]
	if !ok {
		return HostingAccount{}, errors.New("account not found")
	}
	previous := account
	account.Suspended = suspended
	if previous.Suspended != suspended {
		// A failed session-registry write must not make an old cookie valid
		// again if the account is later unsuspended.
		account.SessionGeneration++
	}
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return HostingAccount{}, err
	}
	account.PasswordHash = ""
	account.TOTPSecret = ""
	account.RecoveryCodeHashes = nil
	return account, nil
}

// RemoveLogin deletes only the customer identity. It deliberately does not
// touch assigned sites or any hosting workload.
func (s *AccountStore) RemoveLogin(username string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return err
	}
	account, ok := s.accounts[username]
	if !ok {
		return errors.New("account not found")
	}
	delete(s.accounts, username)
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = account
		return err
	}
	return nil
}

// Update changes the non-credential account configuration atomically. Site
// ownership is checked against every other account while holding the store
// lock, so reassignment cannot create overlapping tenant access.
func (s *AccountStore) Update(username, plan string, sites []string) (HostingAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, err
	}
	account, ok := s.accounts[username]
	if !ok {
		return HostingAccount{}, errors.New("account not found")
	}
	if accountRole(account) != "owner" {
		return HostingAccount{}, errors.New("tenant member plan and assignments are inherited from the owner")
	}
	updated := account
	updated.Plan = strings.ToLower(strings.TrimSpace(plan))
	updated.Sites = append([]string(nil), sites...)
	if err := validateHostingAccount(updated, true); err != nil {
		return HostingAccount{}, err
	}
	for otherUsername, other := range s.accounts {
		if otherUsername == username {
			continue
		}
		for _, assigned := range other.Sites {
			for _, requested := range updated.Sites {
				if assigned == requested {
					return HostingAccount{}, fmt.Errorf("site %q is already assigned to account %q", requested, otherUsername)
				}
			}
		}
	}
	s.accounts[username] = updated
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = account
		return HostingAccount{}, err
	}
	updated.PasswordHash = ""
	updated.TOTPSecret = ""
	updated.RecoveryCodeHashes = nil
	return updated, nil
}

// AssignSite adds one previously unassigned site to a tenant without
// replacing the owner's existing plan or assignments. The ownership check
// and plan limit are performed under the same store lock as persistence so
// concurrent customer provisioning cannot oversubscribe or cross-assign a
// site.
func (s *AccountStore) AssignSite(username, site string) (HostingAccount, error) {
	account, _, err := s.ensureSiteAssigned(username, site, false)
	return account, err
}

// EnsureSiteAssigned reserves a site for a tenant, treating an existing
// reservation by that same tenant as an idempotent success. Retryable
// provisioning requests reserve ownership before queueing their durable job,
// so a client retry must not become a false ownership conflict.
func (s *AccountStore) EnsureSiteAssigned(username, site string) (HostingAccount, bool, error) {
	return s.ensureSiteAssigned(username, site, true)
}

func (s *AccountStore) ensureSiteAssigned(username, site string, idempotent bool) (HostingAccount, bool, error) {
	username, site = safeUser(username), safeUser(site)
	if username == "" || site == "" {
		return HostingAccount{}, false, errors.New("account and site are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, false, err
	}
	account, ok := s.accounts[username]
	if !ok {
		return HostingAccount{}, false, errors.New("account not found")
	}
	if accountRole(account) != "owner" {
		return HostingAccount{}, false, errors.New("only a tenant owner may assign sites")
	}
	if account.Suspended {
		return HostingAccount{}, false, errors.New("account is suspended")
	}
	for _, assigned := range account.Sites {
		if assigned == site {
			if idempotent {
				account.PasswordHash, account.TOTPSecret, account.RecoveryCodeHashes = "", "", nil
				return account, false, nil
			}
			return HostingAccount{}, false, errors.New("site is already assigned to this account")
		}
	}
	for otherUsername, other := range s.accounts {
		if otherUsername == username {
			continue
		}
		for _, assigned := range other.Sites {
			if assigned == site {
				return HostingAccount{}, false, fmt.Errorf("site %q is already assigned to account %q", site, otherUsername)
			}
		}
	}
	previous := account
	account.Sites = append(append([]string(nil), account.Sites...), site)
	if err := validateHostingAccount(account, true); err != nil {
		return HostingAccount{}, false, err
	}
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return HostingAccount{}, false, err
	}
	account.PasswordHash, account.TOTPSecret, account.RecoveryCodeHashes = "", "", nil
	return account, true, nil
}

// UnassignSite removes a site from a tenant. It is intentionally separate
// from RemoveLogin so failed provisioning can release a reservation without
// deleting the customer identity.
func (s *AccountStore) UnassignSite(username, site string) error {
	username, site = safeUser(username), safeUser(site)
	if username == "" || site == "" {
		return errors.New("account and site are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return err
	}
	account, ok := s.accounts[username]
	if !ok {
		return errors.New("account not found")
	}
	previous := account
	found := false
	filtered := make([]string, 0, len(account.Sites))
	for _, assigned := range account.Sites {
		if assigned == site {
			found = true
			continue
		}
		filtered = append(filtered, assigned)
	}
	if !found {
		return nil
	}
	account.Sites = filtered
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return err
	}
	return nil
}

func (s *AccountStore) List() []HostingAccount {
	accounts, err := s.ListWithError()
	if err != nil {
		return nil
	}
	return accounts
}

// ListWithError returns the durable account inventory without converting a
// database or decode failure into an empty, apparently healthy list.
func (s *AccountStore) ListWithError() ([]HostingAccount, error) {
	if s.db != nil {
		rows, err := s.db.Query(`SELECT username FROM accounts ORDER BY username`)
		if err != nil {
			return nil, fmt.Errorf("query accounts: %w", err)
		}
		usernames := make([]string, 0)
		for rows.Next() {
			var username string
			if err := rows.Scan(&username); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan account username: %w", err)
			}
			usernames = append(usernames, username)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate accounts: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("close account inventory: %w", err)
		}
		accounts := make([]HostingAccount, 0, len(usernames))
		for _, username := range usernames {
			if account, ok := s.Get(username); ok {
				account.PasswordHash = ""
				account.TOTPSecret = ""
				account.RecoveryCodeHashes = nil
				accounts = append(accounts, account)
			} else {
				return nil, fmt.Errorf("load account %q", username)
			}
		}
		return accounts, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	accounts := make([]HostingAccount, 0, len(s.accounts))
	for _, account := range s.accounts {
		account.MFAConfigured = account.MFAConfigured || account.TOTPSecret != ""
		account.PasswordHash = ""
		account.TOTPSecret = ""
		account.RecoveryCodeHashes = nil
		accounts = append(accounts, account)
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Username < accounts[j].Username })
	return accounts, nil
}

func decodeTOTPSecret(value string) ([]byte, error) { return accounts.DecodeTOTPSecret(value) }

func (s *AccountStore) Create(username, password, totpSecret, plan string, sites []string) (HostingAccount, error) {
	username, plan = safeUser(username), strings.ToLower(strings.TrimSpace(plan))
	if username == "" {
		return HostingAccount{}, errors.New("username is required")
	}
	if err := passwordvalidation.Validate(password, 20); err != nil {
		return HostingAccount{}, err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return HostingAccount{}, err
	}
	account := HostingAccount{Username: username, TenantID: username, Role: "owner", PasswordHash: hash, TOTPSecret: totpSecret, Plan: plan, Sites: sites, CreatedAt: time.Now().UTC()}
	if totpSecret == "" {
		if len(sites) > 0 {
			return HostingAccount{}, errors.New("complete MFA setup before assigning sites to a new account")
		}
		account.PasswordResetRequired = true
		account.MFAEnrollmentRequired = true
	}
	if err := validateHostingAccount(account, true); err != nil {
		return HostingAccount{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, err
	}
	reservedAdministrator := s.administratorUsername
	if reservedAdministrator == "" {
		reservedAdministrator = "admin"
	}
	if username == reservedAdministrator {
		return HostingAccount{}, errors.New("customer username is reserved for the administrator")
	}
	if _, exists := s.accounts[username]; exists {
		return HostingAccount{}, errors.New("account already exists")
	}
	owned := make(map[string]string)
	for existingUsername, existing := range s.accounts {
		for _, site := range existing.Sites {
			owned[site] = existingUsername
		}
	}
	for _, site := range account.Sites {
		if existingUsername, exists := owned[site]; exists {
			return HostingAccount{}, fmt.Errorf("site %q is already assigned to account %q", site, existingUsername)
		}
	}
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		delete(s.accounts, username)
		return HostingAccount{}, err
	}
	account.PasswordHash = ""
	account.TOTPSecret = ""
	account.RecoveryCodeHashes = nil
	return account, nil
}

const accountInvitationLifetime = 72 * time.Hour

type accountInvitation struct {
	Username string
	Email    string
	Plan     string
	Expires  time.Time
}

func invitationTokenHash(token string) string {
	digest := sha256.Sum256([]byte(token))
	return fmt.Sprintf("%x", digest[:])
}

func (s *AccountStore) CreateInvitation(username, email, plan, createdBy string) (string, time.Time, error) {
	username, plan = safeUser(username), strings.ToLower(strings.TrimSpace(plan))
	trimmedEmail := strings.TrimSpace(email)
	parsed, err := mail.ParseAddress(trimmedEmail)
	if username == "" || len(trimmedEmail) > 254 || err != nil || parsed.Address != trimmedEmail {
		return "", time.Time{}, errors.New("a valid customer username and email are required")
	}
	if _, ok := hostingPlans[plan]; !ok {
		return "", time.Time{}, errors.New("unknown hosting plan")
	}
	if s.db == nil {
		return "", time.Time{}, errors.New("customer invitations require durable account storage")
	}
	token, err := randomSecret()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("generate invitation token: %w", err)
	}
	now := time.Now().UTC()
	expires := now.Add(accountInvitationLifetime)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return "", time.Time{}, err
	}
	if _, exists := s.accounts[username]; exists {
		return "", time.Time{}, errors.New("account already exists")
	}
	tx, err := beginImmediate(context.Background(), s.db)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("begin invitation update: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM account_invitations WHERE expires_at <= ? AND redeemed_at IS NULL`, now.Unix()); err != nil {
		return "", time.Time{}, fmt.Errorf("expire old account invitations: %w", err)
	}
	// Creating a replacement link invalidates any earlier unused link so an
	// operator can safely resend an invitation that was lost.
	if _, err := tx.Exec(`DELETE FROM account_invitations WHERE username=? AND redeemed_at IS NULL`, username); err != nil {
		return "", time.Time{}, fmt.Errorf("replace pending customer invitation: %w", err)
	}
	_, err = tx.Exec(`INSERT INTO account_invitations (token_hash, username, email, plan, created_by, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, invitationTokenHash(token), username, parsed.Address, plan, createdBy, now.Unix(), expires.Unix())
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return "", time.Time{}, errors.New("an invitation is already pending for this username")
		}
		return "", time.Time{}, fmt.Errorf("save customer invitation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", time.Time{}, fmt.Errorf("commit customer invitation: %w", err)
	}
	return token, expires, nil
}

func (s *AccountStore) LookupInvitation(token string) (accountInvitation, bool, error) {
	if s.db == nil || len(token) < 32 || len(token) > 256 {
		return accountInvitation{}, false, nil
	}
	var invitation accountInvitation
	var expires int64
	err := s.db.QueryRow(`SELECT username, email, plan, expires_at FROM account_invitations
		WHERE token_hash=? AND redeemed_at IS NULL AND expires_at>?`, invitationTokenHash(token), time.Now().UTC().Unix()).
		Scan(&invitation.Username, &invitation.Email, &invitation.Plan, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return accountInvitation{}, false, nil
	}
	if err != nil {
		return accountInvitation{}, false, err
	}
	invitation.Expires = time.Unix(expires, 0).UTC()
	return invitation, true, nil
}

func (s *AccountStore) RedeemInvitation(token string, now time.Time) (accountInvitation, error) {
	if s.db == nil {
		return accountInvitation{}, errors.New("customer invitations require durable account storage")
	}
	hash := invitationTokenHash(token)
	var invitation accountInvitation
	var expires int64
	err := s.db.QueryRow(`SELECT username, email, plan, expires_at FROM account_invitations
		WHERE token_hash=? AND redeemed_at IS NULL AND expires_at>?`, hash, now.UTC().Unix()).
		Scan(&invitation.Username, &invitation.Email, &invitation.Plan, &expires)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return accountInvitation{}, errors.New("invitation is invalid, expired, or already used")
		}
		return accountInvitation{}, err
	}
	result, err := s.db.Exec(`UPDATE account_invitations SET redeemed_at=? WHERE token_hash=? AND redeemed_at IS NULL AND expires_at>?`, now.UTC().Unix(), hash, now.UTC().Unix())
	if err != nil {
		return accountInvitation{}, err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return accountInvitation{}, errors.New("invitation is invalid, expired, or already used")
	}
	invitation.Expires = time.Unix(expires, 0).UTC()
	return invitation, nil
}

// CreateMember adds a login to an existing tenant without creating a second
// site owner. Members inherit the tenant plan and site assignments and are
// constrained by their role at the request authorization boundary.
func (s *AccountStore) CreateMember(tenantID, username, password, totpSecret, role string) (HostingAccount, error) {
	tenantID, username, role = safeUser(tenantID), safeUser(username), strings.ToLower(strings.TrimSpace(role))
	if tenantID == "" || username == "" {
		return HostingAccount{}, errors.New("tenant and username are required")
	}
	if err := passwordvalidation.Validate(password, 20); err != nil {
		return HostingAccount{}, err
	}
	if role == "owner" || role == "" {
		return HostingAccount{}, errors.New("member role must be manager, developer, or viewer")
	}
	hash, err := hashPassword(password)
	if err != nil {
		return HostingAccount{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, err
	}
	owner, ok := s.accounts[tenantID]
	if !ok || accountTenantID(owner) != tenantID || accountRole(owner) != "owner" {
		return HostingAccount{}, errors.New("tenant owner not found")
	}
	if _, exists := s.accounts[username]; exists {
		return HostingAccount{}, errors.New("account already exists")
	}
	member := HostingAccount{Username: username, TenantID: tenantID, Role: role, PasswordHash: hash, TOTPSecret: totpSecret, Plan: owner.Plan, CreatedAt: time.Now().UTC()}
	if err := validateHostingAccount(member, true); err != nil {
		return HostingAccount{}, err
	}
	reservedAdministrator := s.administratorUsername
	if reservedAdministrator == "" {
		reservedAdministrator = "admin"
	}
	if username == reservedAdministrator {
		return HostingAccount{}, errors.New("customer username is reserved for the administrator")
	}
	s.accounts[username] = member
	if err := s.persistLocked(); err != nil {
		delete(s.accounts, username)
		return HostingAccount{}, err
	}
	member.PasswordHash, member.TOTPSecret, member.RecoveryCodeHashes = "", "", nil
	return member, nil
}

func (s *AccountStore) SetMemberRole(username, role string) (HostingAccount, error) {
	return s.UpdateMember(username, &role, nil)
}

// UpdateMember applies a tenant member's role and suspension changes as one
// validated mutation and one durable write: either both take effect or
// neither does. A nil role or suspended leaves that attribute unchanged.
func (s *AccountStore) UpdateMember(username string, role *string, suspended *bool) (HostingAccount, error) {
	username = safeUser(username)
	if role != nil {
		normalized := strings.ToLower(strings.TrimSpace(*role))
		if normalized != "manager" && normalized != "developer" && normalized != "viewer" {
			return HostingAccount{}, errors.New("member role must be manager, developer, or viewer")
		}
		role = &normalized
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, err
	}
	account, ok := s.accounts[username]
	if !ok || accountRole(account) == "owner" {
		return HostingAccount{}, errors.New("tenant member not found")
	}
	previous := account
	if role != nil {
		account.Role = *role
	}
	if suspended != nil && account.Suspended != *suspended {
		account.Suspended = *suspended
		// A failed session-registry write must not make an old cookie valid
		// again if the account is later unsuspended.
		account.SessionGeneration++
	}
	if err := validateHostingAccount(account, true); err != nil {
		return HostingAccount{}, err
	}
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return HostingAccount{}, err
	}
	account.PasswordHash, account.TOTPSecret, account.RecoveryCodeHashes = "", "", nil
	return account, nil
}

func (s *AccountStore) ListMembers(tenantID string) ([]HostingAccount, error) {
	tenantID = safeUser(tenantID)
	if tenantID == "" {
		return nil, errors.New("tenant ID is invalid")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return nil, err
	}
	members := make([]HostingAccount, 0)
	for _, account := range s.accounts {
		if accountTenantID(account) == tenantID && accountRole(account) != "owner" {
			account.PasswordHash, account.TOTPSecret, account.RecoveryCodeHashes = "", "", nil
			members = append(members, account)
		}
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Username < members[j].Username })
	return members, nil
}

// SetAdministratorUsername establishes the identity that must never be
// represented by a customer account. Startup validates existing durable state
// before accepting requests, so a configuration change cannot create an
// administrator/customer identity collision.
func (s *AccountStore) SetAdministratorUsername(username string) error {
	username = safeUser(username)
	if username == "" {
		return errors.New("administrator username is invalid")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return err
	}
	if _, exists := s.accounts[username]; exists {
		return fmt.Errorf("administrator username %q is already assigned to a customer account", username)
	}
	s.administratorUsername = username
	return nil
}

func (s *AccountStore) ResetTOTP(username string) (HostingAccount, string, error) {
	secretBytes := make([]byte, 20)
	if _, err := io.ReadFull(rand.Reader, secretBytes); err != nil {
		return HostingAccount{}, "", err
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secretBytes)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, "", err
	}
	account, ok := s.accounts[username]
	if !ok {
		return HostingAccount{}, "", errors.New("account not found")
	}
	previous := account
	account.TOTPSecret, account.TOTPEncrypted, account.MFAEnrollmentRequired = secret, false, true
	account.SessionGeneration++
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return HostingAccount{}, "", err
	}
	response := account
	response.PasswordHash, response.TOTPSecret, response.TOTPEncrypted, response.RecoveryCodeHashes = "", "", false, nil
	return response, secret, nil
}

func (s *AccountStore) GenerateRecoveryCodes(username string) (HostingAccount, []string, error) {
	codes := make([]string, 10)
	hashes := make([]string, len(codes))
	for i := range codes {
		buf := make([]byte, 8)
		if _, err := io.ReadFull(rand.Reader, buf); err != nil {
			return HostingAccount{}, nil, err
		}
		codes[i] = fmt.Sprintf("%x", buf)
		hash, err := hashPassword(codes[i])
		if err != nil {
			return HostingAccount{}, nil, err
		}
		hashes[i] = hash
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, nil, err
	}
	account, ok := s.accounts[username]
	if !ok {
		return HostingAccount{}, nil, errors.New("account not found")
	}
	previous := account
	account.RecoveryCodeHashes = hashes
	account.SessionGeneration++
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return HostingAccount{}, nil, err
	}
	account.PasswordHash, account.TOTPSecret, account.RecoveryCodeHashes = "", "", nil
	return account, codes, nil
}

func (s *AccountStore) ConsumeRecoveryCode(username, code string) (bool, error) {
	if len(code) < 8 || len(code) > 128 {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return false, err
	}
	account, ok := s.accounts[username]
	if !ok {
		return false, nil
	}
	for i, hash := range account.RecoveryCodeHashes {
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(code)) != nil {
			continue
		}
		previous := append([]string(nil), account.RecoveryCodeHashes...)
		account.RecoveryCodeHashes = append(account.RecoveryCodeHashes[:i], account.RecoveryCodeHashes[i+1:]...)
		s.accounts[username] = account
		if err := s.persistLocked(); err != nil {
			account.RecoveryCodeHashes = previous
			s.accounts[username] = account
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func (s *AccountStore) RecoverCredentials(username string) (HostingAccount, string, string, []string, error) {
	passwordBytes := make([]byte, 18)
	if _, err := io.ReadFull(rand.Reader, passwordBytes); err != nil {
		return HostingAccount{}, "", "", nil, err
	}
	temporaryPassword := base64.RawURLEncoding.EncodeToString(passwordBytes)
	totpBytes := make([]byte, 20)
	if _, err := io.ReadFull(rand.Reader, totpBytes); err != nil {
		return HostingAccount{}, "", "", nil, err
	}
	totpSecret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(totpBytes)
	recoveryCodes := make([]string, 10)
	recoveryHashes := make([]string, len(recoveryCodes))
	for i := range recoveryCodes {
		buf := make([]byte, 8)
		if _, err := io.ReadFull(rand.Reader, buf); err != nil {
			return HostingAccount{}, "", "", nil, err
		}
		recoveryCodes[i] = fmt.Sprintf("%x", buf)
		hash, err := hashPassword(recoveryCodes[i])
		if err != nil {
			return HostingAccount{}, "", "", nil, err
		}
		recoveryHashes[i] = hash
	}
	passwordHash, err := hashPassword(temporaryPassword)
	if err != nil {
		return HostingAccount{}, "", "", nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, "", "", nil, err
	}
	account, ok := s.accounts[username]
	if !ok {
		return HostingAccount{}, "", "", nil, errors.New("account not found")
	}
	previous := account
	account.PasswordHash = passwordHash
	account.TOTPSecret = totpSecret
	account.TOTPEncrypted = false
	account.RecoveryCodeHashes = recoveryHashes
	account.PasswordResetRequired = true
	account.MFAEnrollmentRequired = true
	account.SessionGeneration++
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return HostingAccount{}, "", "", nil, err
	}
	response := account
	response.PasswordHash, response.TOTPSecret, response.TOTPEncrypted, response.RecoveryCodeHashes = "", "", false, nil
	return response, temporaryPassword, totpSecret, recoveryCodes, nil
}

func (s *AccountStore) SetPassword(username, password string) (HostingAccount, error) {
	if err := passwordvalidation.Validate(password, 20); err != nil {
		return HostingAccount{}, err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return HostingAccount{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, err
	}
	account, ok := s.accounts[username]
	if !ok {
		return HostingAccount{}, errors.New("account not found")
	}
	previous := account
	account.PasswordHash, account.PasswordResetRequired = hash, false
	account.SessionGeneration++
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return HostingAccount{}, err
	}
	account.PasswordHash, account.TOTPSecret, account.RecoveryCodeHashes = "", "", nil
	return account, nil
}

func (s *AccountStore) SetTOTP(username, secret string) (HostingAccount, error) {
	if _, err := decodeTOTPSecret(secret); err != nil {
		return HostingAccount{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshFromDBLocked(); err != nil {
		return HostingAccount{}, err
	}
	account, ok := s.accounts[username]
	if !ok {
		return HostingAccount{}, errors.New("account not found")
	}
	previous := account
	account.TOTPSecret, account.TOTPEncrypted, account.MFAEnrollmentRequired = secret, false, false
	account.SessionGeneration++
	s.accounts[username] = account
	if err := s.persistLocked(); err != nil {
		s.accounts[username] = previous
		return HostingAccount{}, err
	}
	account.PasswordHash, account.TOTPSecret, account.RecoveryCodeHashes = "", "", nil
	return account, nil
}

// errAccountStateConflict reports that another StePanel process changed an
// account row after this process read it. The mutation is not applied; the
// caller's next operation starts from the refreshed durable image.
var errAccountStateConflict = errors.New("account state was changed by another StePanel process; retry the operation")

type accountRow struct {
	payload []byte
	image   []byte
}

// accountImage is the canonical plaintext encoding used to detect whether a
// cached account differs from its durable row. The durable payload cannot be
// compared directly: sealing a TOTP seed uses a fresh nonce each time.
func accountImage(account HostingAccount) ([]byte, error) {
	image, err := json.Marshal(account)
	if err != nil {
		return nil, fmt.Errorf("encode account %s: %w", account.Username, err)
	}
	return image, nil
}

func (s *AccountStore) sealedAccounts() ([]HostingAccount, error) {
	accounts := make([]HostingAccount, 0, len(s.accounts))
	for _, account := range s.accounts {
		persisted, err := s.sealedAccount(account)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, persisted)
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Username < accounts[j].Username })
	return accounts, nil
}

func (s *AccountStore) sealedAccount(account HostingAccount) (HostingAccount, error) {
	if len(s.key) > 0 && account.TOTPSecret != "" {
		encrypted, err := s.sealTOTP(account.Username, account.TOTPSecret)
		if err != nil {
			return HostingAccount{}, err
		}
		account.TOTPSecret, account.TOTPEncrypted = encrypted, true
	}
	return account, nil
}

// persistLocked makes the cached account changes durable. With a control
// plane database, only changed accounts and their site assignments are
// written, each guarded by the row payload this process last observed.
func (s *AccountStore) persistLocked() error {
	if s.db == nil {
		return s.persistAllLocked()
	}
	return s.persistChangedLocked()
}

func (s *AccountStore) persistChangedLocked() error {
	type change struct {
		username    string
		previous    *HostingAccount
		next        *HostingAccount
		previousRow accountRow
	}
	var changes []change
	for username, account := range s.accounts {
		image, err := accountImage(account)
		if err != nil {
			return err
		}
		row, existed := s.rows[username]
		if existed && string(row.image) == string(image) {
			continue
		}
		next := account
		item := change{username: username, next: &next, previousRow: row}
		if existed {
			var previous HostingAccount
			if err := json.Unmarshal(row.image, &previous); err != nil {
				return fmt.Errorf("decode cached account %s: %w", username, err)
			}
			item.previous = &previous
		}
		changes = append(changes, item)
	}
	for username, row := range s.rows {
		if _, exists := s.accounts[username]; exists {
			continue
		}
		var previous HostingAccount
		if err := json.Unmarshal(row.image, &previous); err != nil {
			return fmt.Errorf("decode cached account %s: %w", username, err)
		}
		changes = append(changes, change{username: username, previous: &previous, previousRow: row})
	}
	if len(changes) == 0 {
		return nil
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].username < changes[j].username })

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin durable account transaction: %w", err)
	}
	fail := func(err error) error {
		_ = tx.Rollback()
		return err
	}
	expectOne := func(result sql.Result, err error, what string) error {
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if changed != 1 {
			return errAccountStateConflict
		}
		return nil
	}
	// Release site assignments before claiming new ones, so a site moved
	// between two accounts in one operation does not collide with itself.
	for _, item := range changes {
		if item.previous == nil {
			continue
		}
		kept := map[string]bool{}
		if item.next != nil && accountTenantID(*item.next) == accountTenantID(*item.previous) {
			for _, site := range item.next.Sites {
				kept[site] = true
			}
		}
		for _, site := range item.previous.Sites {
			if kept[site] {
				continue
			}
			// The guarded account write below detects a concurrent change to
			// this account; a missing assignment row needs no release.
			if _, err := tx.Exec(`DELETE FROM tenant_sites WHERE site = ? AND username = ?`, site, accountTenantID(*item.previous)); err != nil {
				return fail(fmt.Errorf("release durable site ownership %s: %w", site, err))
			}
		}
	}
	written := make(map[string]accountRow, len(changes))
	for _, item := range changes {
		if item.next == nil {
			result, err := tx.Exec(`DELETE FROM accounts WHERE username = ? AND payload = ?`, item.username, item.previousRow.payload)
			if err := expectOne(result, err, "remove durable account "+item.username); err != nil {
				return fail(err)
			}
			continue
		}
		sealed, err := s.sealedAccount(*item.next)
		if err != nil {
			return fail(err)
		}
		payload, err := json.Marshal(sealed)
		if err != nil {
			return fail(fmt.Errorf("encode durable account %s: %w", item.username, err))
		}
		var result sql.Result
		if item.previous == nil {
			result, err = tx.Exec(`INSERT INTO accounts (username, payload, updated_at) VALUES (?, ?, unixepoch()) ON CONFLICT(username) DO NOTHING`, item.username, payload)
		} else {
			result, err = tx.Exec(`UPDATE accounts SET payload = ?, updated_at = unixepoch() WHERE username = ? AND payload = ?`, payload, item.username, item.previousRow.payload)
		}
		if err := expectOne(result, err, "write durable account "+item.username); err != nil {
			return fail(err)
		}
		held := map[string]bool{}
		if item.previous != nil && accountTenantID(*item.previous) == accountTenantID(*item.next) {
			for _, site := range item.previous.Sites {
				held[site] = true
			}
		}
		for _, site := range item.next.Sites {
			if held[site] {
				continue
			}
			result, err := tx.Exec(`INSERT INTO tenant_sites (site, username, updated_at) VALUES (?, ?, unixepoch()) ON CONFLICT(site) DO NOTHING`, site, accountTenantID(*item.next))
			if err := expectOne(result, err, "write durable site ownership "+site); err != nil {
				return fail(err)
			}
		}
		image, err := accountImage(*item.next)
		if err != nil {
			return fail(err)
		}
		written[item.username] = accountRow{payload: payload, image: image}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit durable account state: %w", err)
	}
	if s.rows == nil {
		s.rows = make(map[string]accountRow)
	}
	for _, item := range changes {
		if item.next == nil {
			delete(s.rows, item.username)
		} else {
			s.rows[item.username] = written[item.username]
		}
	}
	return nil
}

// persistAllLocked rewrites the complete account state. It is used for the
// file-backed store and for one-time database migrations at startup, before
// any other process can be serving mutations from this state.
func (s *AccountStore) persistAllLocked() error {
	accounts, err := s.sealedAccounts()
	if err != nil {
		return err
	}
	if s.db != nil {
		rows := make(map[string]accountRow, len(accounts))
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("begin durable account transaction: %w", err)
		}
		if _, err := tx.Exec(`DELETE FROM accounts`); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("clear durable account state: %w", err)
		}
		if _, err := tx.Exec(`DELETE FROM tenant_sites`); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("clear durable site ownership: %w", err)
		}
		for _, account := range accounts {
			data, err := json.Marshal(account)
			if err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("encode durable account %s: %w", account.Username, err)
			}
			if _, err := tx.Exec(`INSERT INTO accounts (username, payload, updated_at) VALUES (?, ?, unixepoch())`, account.Username, data); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("write durable account %s: %w", account.Username, err)
			}
			for _, site := range account.Sites {
				if _, err := tx.Exec(`INSERT INTO tenant_sites (site, username, updated_at) VALUES (?, ?, unixepoch())`, site, accountTenantID(account)); err != nil {
					_ = tx.Rollback()
					return fmt.Errorf("write durable site ownership %s: %w", site, err)
				}
			}
			image, err := accountImage(s.accounts[account.Username])
			if err != nil {
				_ = tx.Rollback()
				return err
			}
			rows[account.Username] = accountRow{payload: data, image: image}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit durable account state: %w", err)
		}
		s.rows = rows
		return nil
	}
	data, err := json.MarshalIndent(accounts, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.path, append(data, '\n'), 0600)
}

func (a *App) accounts(w http.ResponseWriter, r *http.Request) {
	if a.Accounts == nil {
		http.Error(w, "shared-hosting accounts are unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/mfa") {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if actor := a.Auth.UsernameForRequest(r); !a.Auth.RecoveryActionAllowed(actor) {
			TelemetryAudit(a.Config.AuditLog, actor, "hosting.account.mfa-reset.throttled", actor, "account-recovery rate limit exceeded")
			http.Error(w, "too many account-recovery actions; try again later", http.StatusTooManyRequests)
			return
		}
		path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/mfa")
		username := safeUser(strings.Trim(path, "/"))
		if username == "" || strings.Contains(path, "/") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account recovery mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.mfa-reset", username, "TOTP regeneration and session revocation")
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		account, secret, err := a.Accounts.ResetTOTP(username)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if a.Auth.sessions != nil {
			if err := a.Auth.sessions.revokeUser(username); err != nil {
				intent.Completed("TOTP regenerated; session revocation failed: " + err.Error())
				http.Error(w, "MFA reset saved but session revocation could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		intent.Completed("TOTP regenerated and sessions revoked")
		writeJSON(w, http.StatusOK, map[string]any{"account": publicHostingAccount(account), "totp_secret": secret})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/recover") {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if actor := a.Auth.UsernameForRequest(r); !a.Auth.RecoveryActionAllowed(actor) {
			TelemetryAudit(a.Config.AuditLog, actor, "hosting.account.credentials-recovered.throttled", actor, "account-recovery rate limit exceeded")
			http.Error(w, "too many account-recovery actions; try again later", http.StatusTooManyRequests)
			return
		}
		path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/recover")
		username := safeUser(strings.Trim(path, "/"))
		if username == "" || strings.Contains(path, "/") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account recovery mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.credentials-recovered", username, "temporary password, new MFA, recovery codes, and session revocation")
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		account, password, totpSecret, recoveryCodes, err := a.Accounts.RecoverCredentials(username)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if a.Auth.sessions != nil {
			if err := a.Auth.sessions.revokeUser(username); err != nil {
				intent.Completed("credentials reset; session revocation failed: " + err.Error())
				http.Error(w, "credentials reset but session revocation could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		intent.Completed("temporary password, new MFA, recovery codes, and session revocation")
		writeJSON(w, http.StatusOK, map[string]any{"account": publicHostingAccount(account), "temporary_password": password, "totp_secret": totpSecret, "recovery_codes": recoveryCodes})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/recovery-codes") {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if actor := a.Auth.UsernameForRequest(r); !a.Auth.RecoveryActionAllowed(actor) {
			TelemetryAudit(a.Config.AuditLog, actor, "hosting.account.recovery-codes-generated.throttled", actor, "account-recovery rate limit exceeded")
			http.Error(w, "too many account-recovery actions; try again later", http.StatusTooManyRequests)
			return
		}
		path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/recovery-codes")
		username := safeUser(strings.Trim(path, "/"))
		if username == "" || strings.Contains(path, "/") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account recovery mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.recovery-codes-generated", username, "one-time recovery codes and session revocation")
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		account, codes, err := a.Accounts.GenerateRecoveryCodes(username)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account recovery mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if a.Auth.sessions != nil {
			if err := a.Auth.sessions.revokeUser(username); err != nil {
				intent.Completed("recovery codes generated; session revocation failed: " + err.Error())
				http.Error(w, "recovery codes saved but session revocation could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		intent.Completed("one-time recovery codes generated and sessions revoked")
		writeJSON(w, http.StatusOK, map[string]any{"account": publicHostingAccount(account), "recovery_codes": codes})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/sessions/revoke") {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if actor := a.Auth.UsernameForRequest(r); !a.Auth.RecoveryActionAllowed(actor) {
			TelemetryAudit(a.Config.AuditLog, actor, "hosting.account.sessions-revoked-by-admin.throttled", actor, "account-recovery rate limit exceeded")
			http.Error(w, "too many account-recovery actions; try again later", http.StatusTooManyRequests)
			return
		}
		path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/accounts/"), "/sessions/revoke")
		username := safeUser(strings.Trim(path, "/"))
		if username == "" || strings.Contains(path, "/") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account session mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account session mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if _, exists := a.Accounts.Get(username); !exists {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		if a.Auth.sessions != nil {
			if err := a.Auth.sessions.revokeUser(username); err != nil {
				http.Error(w, "session revocation could not be persisted", http.StatusServiceUnavailable)
				return
			}
		}
		RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.sessions-revoked-by-admin", username, "administrator forced logout")
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account session mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method == http.MethodPatch || r.Method == http.MethodDelete {
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		username := strings.TrimPrefix(r.URL.Path, "/api/accounts/")
		username = safeUser(username)
		if username == "" || strings.Contains(r.URL.Path, "//") {
			http.Error(w, "invalid account", http.StatusBadRequest)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
		if lockErr != nil {
			http.Error(w, "account mutation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account mutation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if r.Method == http.MethodDelete {
			if account, exists := a.Accounts.Get(username); exists && len(account.Sites) > 0 {
				http.Error(w, "account still owns managed sites; detach or terminate workloads before removing the login", http.StatusConflict)
				return
			}
			intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.login-removed", username, "customer identity removal")
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			if a.APITokens != nil {
				if err := a.APITokens.revokeAll(username); err != nil {
					intent.Failed("API token revocation: " + err.Error())
					http.Error(w, "customer API token revocation could not be persisted", http.StatusServiceUnavailable)
					return
				}
			}
			if err := a.Accounts.RemoveLogin(username); err != nil {
				intent.Failed("API tokens revoked; login removal: " + err.Error())
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			if err := operationCtx.Err(); err != nil {
				http.Error(w, "account deletion cancelled because the mutation lock was lost", http.StatusConflict)
				return
			}
			if a.Auth.sessions != nil {
				if err := a.Auth.sessions.revokeUser(username); err != nil {
					intent.Completed("customer identity removed; session revocation failed: " + err.Error())
					http.Error(w, "customer removed but session revocation could not be persisted", http.StatusServiceUnavailable)
					return
				}
			}
			intent.Completed("customer identity removed after site ownership was cleared")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input struct {
			Suspended *bool    `json:"suspended"`
			Plan      string   `json:"plan"`
			Sites     []string `json:"sites"`
		}
		if err := decodeJSON(w, r, 8192, &input); err != nil {
			http.Error(w, "invalid account update", http.StatusBadRequest)
			return
		}
		if input.Suspended == nil && strings.TrimSpace(input.Plan) == "" && input.Sites == nil {
			http.Error(w, "suspended, plan, or sites is required", http.StatusBadRequest)
			return
		}
		if input.Suspended == nil {
			account, existing := a.Accounts.Get(username)
			if !existing {
				http.Error(w, "account not found", http.StatusNotFound)
				return
			}
			plan := account.Plan
			if strings.TrimSpace(input.Plan) != "" {
				plan = input.Plan
			}
			sites := account.Sites
			if input.Sites != nil {
				sites = input.Sites
			}
			for _, site := range sites {
				site = safeUser(site)
				root, pathErr := siteDocRoot(a.Config, site)
				if site == "" || pathErr != nil {
					http.Error(w, "invalid assigned site", http.StatusUnprocessableEntity)
					return
				}
				if info, statErr := os.Stat(root); statErr != nil || !info.IsDir() {
					http.Error(w, "assigned site document root does not exist", http.StatusUnprocessableEntity)
					return
				}
			}
			intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.updated", username, fmt.Sprintf("plan=%s sites=%s", plan, strings.Join(sites, ",")))
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			updated, err := a.Accounts.Update(username, plan, sites)
			if err != nil {
				intent.Failed(err.Error())
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			intent.Completed("plan or site assignments changed")
			if err := operationCtx.Err(); err != nil {
				if suspendErr := a.suspendAccountForPendingResources(operationCtx, username); suspendErr != nil {
					TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", username, "account update was interrupted and suspension failed: "+suspendErr.Error())
					http.Error(w, "account resource enforcement was interrupted and suspension could not be persisted", http.StatusServiceUnavailable)
					return
				}
				RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", username, "resource enforcement interrupted during account update")
				http.Error(w, "account suspended because resource enforcement was interrupted", http.StatusServiceUnavailable)
				return
			}
			pendingResources, resourceErr := a.reconcileAccountResourcePlan(operationCtx, account, updated)
			if resourceErr != nil {
				if suspendErr := a.suspendAccountForPendingResources(operationCtx, username); suspendErr != nil {
					resourceErr = fmt.Errorf("%w; account suspension failed: %v", resourceErr, suspendErr)
					TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", username, resourceErr.Error())
					http.Error(w, "account resource enforcement failed and suspension could not be persisted", http.StatusServiceUnavailable)
					return
				}
				RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", username, "resource reconciliation failed: "+resourceErr.Error())
				TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", username, resourceErr.Error())
				http.Error(w, "account suspended because resource enforcement could not be persisted", http.StatusServiceUnavailable)
				return
			}
			if len(pendingResources) > 0 {
				if suspendErr := a.suspendAccountForPendingResources(operationCtx, username); suspendErr != nil {
					TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", username, "resource enforcement is pending and account suspension failed: "+suspendErr.Error())
					http.Error(w, "resource enforcement is pending and account suspension could not be persisted", http.StatusServiceUnavailable)
					return
				}
				RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", username, "resource enforcement pending for: "+strings.Join(pendingResources, ","))
				http.Error(w, "account suspended until resource enforcement is applied", http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, http.StatusOK, publicHostingAccount(updated))
			return
		}
		// Unsuspending restores access and is recorded intent-first;
		// suspending is a revocation and is never blocked by the ledger.
		var unsuspend *SecurityAudit
		if !*input.Suspended {
			intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.unsuspended", username, "account lifecycle change")
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			unsuspend = intent
		}
		account, err := a.setAccountSuspended(operationCtx, username, *input.Suspended)
		if err != nil {
			unsuspend.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if account.Suspended {
			RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", username, "account lifecycle changed")
		} else {
			unsuspend.Completed("account lifecycle changed")
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account update cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		if account.Suspended {
			if a.Auth.sessions != nil {
				if err := a.Auth.sessions.revokeUser(username); err != nil {
					// Account state is already safely suspended and validSession also
					// checks it, so panel access is denied even if session cleanup
					// cannot be persisted. Surface the reconciliation failure.
					http.Error(w, "account suspended but session revocation could not be persisted", http.StatusServiceUnavailable)
					return
				}
			}
		}
		writeJSON(w, http.StatusOK, publicHostingAccount(account))
		return
	}
	switch r.Method {
	case http.MethodGet:
		accounts, err := a.Accounts.ListWithError()
		if err != nil {
			http.Error(w, "unable to inspect account inventory", http.StatusInternalServerError)
			return
		}
		summaries := a.adminAccountInventory(r.Context(), accounts)
		writeJSON(w, http.StatusOK, map[string]any{"accounts": summaries, "plans": hostingPlans})
	case http.MethodPost:
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		var input struct {
			Username   string   `json:"username"`
			Password   string   `json:"password"`
			TOTPSecret string   `json:"totp_secret"`
			Plan       string   `json:"plan"`
			Sites      []string `json:"sites"`
			Email      string   `json:"email"`
			Invite     bool     `json:"invite"`
		}
		if err := decodeJSON(w, r, 8192, &input); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if input.Invite {
			username := safeUser(input.Username)
			intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.invited", username, "single-use customer activation link")
			if err != nil {
				refuseWithoutSecurityAudit(w)
				return
			}
			token, expires, err := a.Accounts.CreateInvitation(username, input.Email, input.Plan, a.Auth.AuditActor(r))
			if err != nil {
				intent.Failed(err.Error())
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			intent.Completed("expires=" + expires.Format(time.RFC3339))
			writeJSON(w, http.StatusCreated, map[string]any{
				"username":   username,
				"email":      input.Email,
				"expires_at": expires,
				"invite_url": "/invite#" + token,
			})
			return
		}
		accountUsername := safeUser(input.Username)
		if accountUsername == "" {
			http.Error(w, "invalid account username", http.StatusUnprocessableEntity)
			return
		}
		operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+accountUsername)
		if lockErr != nil {
			http.Error(w, "account creation is busy", http.StatusConflict)
			return
		}
		defer releaseAccountLock()
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account creation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		for _, site := range input.Sites {
			site = safeUser(site)
			root, pathErr := siteDocRoot(a.Config, site)
			if site == "" || pathErr != nil {
				http.Error(w, "invalid assigned site", http.StatusUnprocessableEntity)
				return
			}
			if info, statErr := os.Stat(root); statErr != nil || !info.IsDir() {
				http.Error(w, "assigned site document root does not exist", http.StatusUnprocessableEntity)
				return
			}
		}
		intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.created", input.Username, fmt.Sprintf("plan=%s sites=%s", input.Plan, strings.Join(input.Sites, ",")))
		if err != nil {
			refuseWithoutSecurityAudit(w)
			return
		}
		account, err := a.Accounts.Create(input.Username, input.Password, input.TOTPSecret, input.Plan, input.Sites)
		if err != nil {
			intent.Failed(err.Error())
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if err := operationCtx.Err(); err != nil {
			suspendErr := a.suspendAccountForPendingResources(operationCtx, account.Username)
			if suspendErr != nil {
				intent.Failed("account creation was interrupted and suspension failed: " + suspendErr.Error())
				http.Error(w, "account resource enforcement was interrupted and suspension could not be persisted", http.StatusServiceUnavailable)
				return
			} else {
				intent.Completed("account created and suspended because resource enforcement was interrupted")
				RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", account.Username, "resource enforcement interrupted during account creation")
			}
			http.Error(w, "account suspended because resource enforcement was interrupted", http.StatusServiceUnavailable)
			return
		}
		pendingResources, resourceErr := a.ensurePlanResourcesContext(operationCtx, account)
		if resourceErr != nil {
			if removeErr := a.Accounts.RemoveLogin(account.Username); removeErr != nil {
				resourceErr = fmt.Errorf("%w; account rollback failed: %v", resourceErr, removeErr)
				if suspendErr := a.suspendAccountForPendingResources(operationCtx, account.Username); suspendErr != nil {
					resourceErr = fmt.Errorf("%w; account suspension failed: %v", resourceErr, suspendErr)
				} else {
					RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", account.Username, "resource setup failed and account rollback failed")
				}
				intent.Failed("account resource setup failed and rollback was incomplete: " + resourceErr.Error())
				http.Error(w, "account resource setup failed and account cleanup was incomplete", http.StatusServiceUnavailable)
				return
			}
			intent.Failed("rolled back: " + resourceErr.Error())
			http.Error(w, "account creation rolled back because plan resource profiles could not be persisted", http.StatusServiceUnavailable)
			return
		}
		intent.Completed(account.Plan)
		if len(pendingResources) > 0 {
			if suspendErr := a.suspendAccountForPendingResources(operationCtx, account.Username); suspendErr != nil {
				TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.resource-reconciliation-failed", account.Username, "resource enforcement is pending and account suspension failed: "+suspendErr.Error())
				http.Error(w, "resource enforcement is pending and account suspension could not be persisted", http.StatusServiceUnavailable)
				return
			}
			RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.suspended", account.Username, "resource enforcement pending for: "+strings.Join(pendingResources, ","))
			http.Error(w, "account suspended until resource enforcement is applied", http.StatusServiceUnavailable)
			return
		}
		if err := operationCtx.Err(); err != nil {
			http.Error(w, "account creation cancelled because the mutation lock was lost", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusCreated, publicHostingAccount(account))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *App) acceptAccountInvitation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if a.Accounts == nil {
		http.Error(w, "customer account storage is unavailable", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if err := passwordvalidation.Validate(input.Password, 20); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	invitation, ok, err := a.Accounts.LookupInvitation(input.Token)
	if err != nil {
		http.Error(w, "unable to validate invitation", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "invitation is invalid, expired, or already used", http.StatusGone)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+invitation.Username)
	if lockErr != nil {
		http.Error(w, "account activation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if _, ok, err = a.Accounts.LookupInvitation(input.Token); err != nil {
		http.Error(w, "unable to validate invitation", http.StatusServiceUnavailable)
		return
	} else if !ok {
		http.Error(w, "invitation is invalid, expired, or already used", http.StatusGone)
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, "customer invitation", "hosting.account.invitation-accepted", invitation.Username, "customer selected a password; MFA enrollment required")
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	account, err := a.Accounts.Create(invitation.Username, input.Password, "", invitation.Plan, nil)
	if err != nil {
		intent.Failed(err.Error())
		http.Error(w, "unable to activate customer account: "+err.Error(), http.StatusConflict)
		return
	}
	account, err = a.Accounts.SetPassword(invitation.Username, input.Password)
	if err != nil {
		_ = a.Accounts.RemoveLogin(invitation.Username)
		intent.Failed("save customer-selected password: " + err.Error())
		http.Error(w, "unable to save the new password", http.StatusServiceUnavailable)
		return
	}
	pendingResources, resourceErr := a.ensurePlanResourcesContext(operationCtx, account)
	if resourceErr != nil || len(pendingResources) > 0 {
		_ = a.Accounts.RemoveLogin(invitation.Username)
		if resourceErr != nil {
			intent.Failed("plan resources unavailable: " + resourceErr.Error())
		} else {
			intent.Failed("plan resources pending: " + strings.Join(pendingResources, ","))
		}
		http.Error(w, "account activation could not finish because plan resources are not ready; ask the hosting provider to issue a new invitation", http.StatusServiceUnavailable)
		return
	}
	if err := operationCtx.Err(); err != nil {
		_ = a.Accounts.RemoveLogin(invitation.Username)
		intent.Failed("account activation cancelled before invitation redemption: " + err.Error())
		http.Error(w, "account activation was cancelled; try again or ask the hosting provider for a new invitation", http.StatusServiceUnavailable)
		return
	}
	if _, err := a.Accounts.RedeemInvitation(input.Token, time.Now().UTC()); err != nil {
		_ = a.Accounts.RemoveLogin(invitation.Username)
		intent.Failed("consume invitation: " + err.Error())
		http.Error(w, "invitation could not be consumed; ask the hosting provider for help", http.StatusServiceUnavailable)
		return
	}
	intent.Completed("account active; customer must enroll an authenticator at first sign-in")
	writeJSON(w, http.StatusCreated, map[string]any{"username": invitation.Username, "login_url": "/login", "mfa_enrollment_required": true})
}

func (a *App) accountInvitationPage(w http.ResponseWriter, r *http.Request) {
	page, err := webAssets.ReadFile("web/invite.html")
	if err != nil {
		http.Error(w, "invitation page is unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page)
}

func (a *App) customerPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "account credential mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	var input struct {
		CurrentPassword string `json:"current_password"`
		CurrentTOTP     string `json:"current_totp"`
		Password        string `json:"password"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if !a.reauthenticateCustomer(w, r, username, input.CurrentPassword, input.CurrentTOTP) {
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.password-changed", username, "customer password change")
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	if _, err := a.Accounts.SetPassword(username, input.Password); err != nil {
		intent.Failed(err.Error())
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Auth.sessions != nil {
		if err := a.Auth.sessions.revokeUser(username); err != nil {
			intent.Completed("password changed; session revocation failed: " + err.Error())
			http.Error(w, "password changed but session revocation could not be persisted", http.StatusServiceUnavailable)
			return
		}
	}
	intent.Completed("customer completed password recovery")
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) customerRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	var input struct {
		CurrentPassword string `json:"current_password"`
		CurrentTOTP     string `json:"current_totp"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	account, ok := a.Accounts.Get(username)
	if !ok {
		http.Error(w, "customer account not found", http.StatusNotFound)
		return
	}
	if !account.MFAConfigured {
		http.Error(w, "enable authenticator MFA before generating recovery codes", http.StatusConflict)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "account credential mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if !a.reauthenticateCustomer(w, r, username, input.CurrentPassword, input.CurrentTOTP) {
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "hosting.account.recovery-codes-generated", username, "customer replaced one-time recovery codes")
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	account, codes, err := a.Accounts.GenerateRecoveryCodes(username)
	if err != nil {
		intent.Failed(err.Error())
		http.Error(w, "could not save recovery codes", http.StatusInternalServerError)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Auth.sessions != nil {
		if err := a.Auth.sessions.revokeUser(username); err != nil {
			intent.Completed("recovery codes generated; session revocation failed: " + err.Error())
			http.Error(w, "recovery codes saved but session revocation could not be persisted", http.StatusServiceUnavailable)
			return
		}
	}
	intent.Completed("customer generated one-time recovery codes and sessions were revoked")
	w.Header().Set("Cache-Control", "no-store, private")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"account": publicHostingAccount(account), "recovery_codes": codes})
}

func (a *App) customerMFASetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	if _, ok := a.Accounts.Get(username); !ok {
		http.Error(w, "customer account not found", http.StatusNotFound)
		return
	}
	secretBytes := make([]byte, 20)
	if _, err := io.ReadFull(rand.Reader, secretBytes); err != nil {
		http.Error(w, "could not generate authenticator setup", http.StatusInternalServerError)
		return
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secretBytes)
	issuer := "StePanel"
	label := issuer + ":" + username
	uri := (&url.URL{
		Scheme: "otpauth",
		Host:   "totp",
		Path:   "/" + label,
		RawQuery: url.Values{
			"secret": {secret}, "issuer": {issuer}, "algorithm": {"SHA1"},
			"digits": {"6"}, "period": {"30"},
		}.Encode(),
	}).String()
	qr, err := qrcode.Encode(uri, qrcode.Medium, 256)
	if err != nil {
		http.Error(w, "could not create authenticator QR code", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store, private")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]string{
		"secret":      secret,
		"otpauth_uri": uri,
		"qr_data_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(qr),
	})
}

func (a *App) customerMFA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "account credential mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	var input struct {
		CurrentPassword string `json:"current_password"`
		CurrentTOTP     string `json:"current_totp"`
		TOTPSecret      string `json:"totp_secret"`
		Code            string `json:"code"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if !a.reauthenticateCustomer(w, r, username, input.CurrentPassword, input.CurrentTOTP) {
		return
	}
	if !newSetupHost().VerifyTOTP(input.TOTPSecret, strings.TrimSpace(input.Code), time.Now().UTC()) {
		http.Error(w, "authenticator code did not match; scan the QR code and try the current 6-digit code", http.StatusUnprocessableEntity)
		return
	}
	action := "hosting.account.mfa-enrolled"
	detail := "customer MFA enrollment"
	if existing, ok := a.Accounts.Get(username); ok && existing.MFAConfigured {
		action = "hosting.account.mfa-rotated"
		detail = "customer authenticator replacement"
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), action, username, detail)
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	if _, err := a.Accounts.SetTOTP(username, input.TOTPSecret); err != nil {
		intent.Failed(err.Error())
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account credential mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Auth.sessions != nil {
		if err := a.Auth.sessions.revokeUser(username); err != nil {
			intent.Completed("MFA enrolled; session revocation failed: " + err.Error())
			http.Error(w, "MFA enrollment saved but session revocation could not be persisted", http.StatusServiceUnavailable)
			return
		}
	}
	intent.Completed("customer enrolled authenticator MFA; session revoked")
	w.WriteHeader(http.StatusNoContent)
}

// reauthenticateCustomer ensures a stolen customer session alone cannot
// replace the account's password or authenticator. Existing MFA accounts
// must prove the current factor with a fresh, replay-protected code.
func (a *App) reauthenticateCustomer(w http.ResponseWriter, r *http.Request, username, password, totp string) bool {
	key := a.Auth.ClientIP(r) + "\x00" + username
	if a.Auth.credentialLimiter != nil && !a.Auth.credentialLimiter.Allow(key) {
		http.Error(w, "too many credential verification attempts; try again later", http.StatusTooManyRequests)
		return false
	}
	account, ok := a.Accounts.Get(username)
	valid := ok && bcrypt.CompareHashAndPassword([]byte(account.PasswordHash), []byte(password)) == nil
	if valid && account.MFAConfigured {
		secret, err := decodeTOTPSecret(account.TOTPSecret)
		valid = err == nil && a.Auth.consumeTOTPFor(username, secret, strings.TrimSpace(totp), time.Now().UTC())
	}
	if !valid {
		http.Error(w, "current password or authenticator code is incorrect", http.StatusForbidden)
		return false
	}
	if a.Auth.credentialLimiter != nil {
		a.Auth.credentialLimiter.Reset(key)
	}
	return true
}

// customerSessionsRevoke is the self-service "log out of all other devices"
// action. Unlike password/MFA changes, which revoke every session for the
// account including the one making the request, this deliberately keeps the
// caller's own current session valid - it exists for a customer who suspects
// a stolen cookie or a lingering session on another device, without forcing
// themselves to log back in immediately.
func (a *App) customerSessionsRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAdministrator(r) || a.Auth.IsAPITokenRequest(r) || a.Accounts == nil {
		http.Error(w, "customer account required", http.StatusForbidden)
		return
	}
	operationCtx, releaseAccountLock, lockErr := a.acquireSiteMutationLockContext(r.Context(), "account:"+username)
	if lockErr != nil {
		http.Error(w, "account session mutation is busy", http.StatusConflict)
		return
	}
	defer releaseAccountLock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account session mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	if a.Auth.sessions != nil {
		currentID := a.Auth.sessionID(r)
		if err := a.Auth.sessions.revokeUserExcept(username, currentID); err != nil {
			http.Error(w, "sessions could not be revoked", http.StatusServiceUnavailable)
			return
		}
	}
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "account session mutation cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	RevocationAudit(a.Config.AuditLog, username, "hosting.account.sessions-revoked", username, "customer logged out other sessions")
	w.WriteHeader(http.StatusNoContent)
}
