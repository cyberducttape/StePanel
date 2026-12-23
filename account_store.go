package stepanel

// Hosting account store: customer identities, site assignments, invitations,
// credentials (sealed TOTP secrets and recovery codes), and their relational
// persistence.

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
	"net/mail"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cyberducttape/StePanel/internal/accounts"
	passwordvalidation "github.com/cyberducttape/StePanel/internal/password"
	"github.com/cyberducttape/StePanel/internal/secretbox"
	"golang.org/x/crypto/bcrypt"
)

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
