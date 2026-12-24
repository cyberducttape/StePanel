package accounts

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/encryptionformat"
)

const (
	testAccountKey = "account-encryption-key"
	testPassword   = "a sufficiently long customer password"
)

// openPopulatedStore opens a database store holding the owner "customer"
// (sites site-a and site-b, agency plan) and the tenant member "helper".
func openPopulatedStore(t *testing.T) (*sql.DB, *Store) {
	t.Helper()
	db := openTestControlPlane(t)
	store, err := OpenStoreDB(db, "", testAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", testPassword, testTOTPSecret, "agency", []string{"site-a", "site-b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateMember("customer", "helper", testPassword, testTOTPSecret, "developer"); err != nil {
		t.Fatal(err)
	}
	return db, store
}

// injectFailure makes every statement of kind ("INSERT", "UPDATE" or
// "DELETE") on table fail until the returned function removes the trigger.
func injectFailure(t *testing.T, db *sql.DB, kind, table string) func() {
	t.Helper()
	name := fmt.Sprintf("inject_%s_%s", strings.ToLower(kind), table)
	if _, err := db.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON %s BEGIN SELECT RAISE(ABORT, 'injected failure'); END`, name, kind, table)); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := db.Exec(`DROP TRIGGER ` + name); err != nil {
			t.Fatal(err)
		}
	}
}

// putRow writes a raw account row, bypassing the store.
func putRow(t *testing.T, db *sql.DB, username string, payload []byte) {
	t.Helper()
	if _, err := db.Exec(`INSERT OR REPLACE INTO accounts (username, payload, updated_at) VALUES (?, ?, unixepoch())`, username, payload); err != nil {
		t.Fatal(err)
	}
}

func accountPayload(t *testing.T, account HostingAccount) []byte {
	t.Helper()
	data, err := json.Marshal(account)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// legacySealTOTP reproduces the pre-v2 seed format: AES-GCM under
// SHA-256(key), nonce || ciphertext, base32 without padding or prefix.
func legacySealTOTP(t *testing.T, key, secret string) string {
	t.Helper()
	digest := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(digest[:])
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	sealed := aead.Seal(append([]byte(nil), nonce...), nonce, []byte(secret), nil)
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sealed)
}

func storedAccount(username string, sites ...string) HostingAccount {
	return HostingAccount{
		Username: username, PasswordHash: "$2b$12$8qkqvzKeDXmNyWd8KKAkCeVHVWKrq47aT8DwqMKtgTUzWv0Em5eSm",
		Plan: "agency", Sites: sites, CreatedAt: time.Now().UTC(), TOTPSecret: testTOTPSecret,
	}
}

func TestEveryMutationRollsBackWhenTheDurableWriteFails(t *testing.T) {
	cases := []struct {
		name, kind, table, user string
		mutate                  func(*Store) error
	}{
		{"suspend", "UPDATE", "accounts", "customer", func(s *Store) error { _, err := s.SetSuspended("customer", true); return err }},
		{"update plan", "UPDATE", "accounts", "customer", func(s *Store) error {
			_, err := s.Update("customer", "professional", []string{"site-a"})
			return err
		}},
		{"assign site", "INSERT", "tenant_sites", "customer", func(s *Store) error { _, err := s.AssignSite("customer", "site-c"); return err }},
		{"unassign site", "DELETE", "tenant_sites", "customer", func(s *Store) error { return s.UnassignSite("customer", "site-a") }},
		{"remove login", "DELETE", "accounts", "customer", func(s *Store) error { return s.RemoveLogin("customer") }},
		{"reset TOTP", "UPDATE", "accounts", "customer", func(s *Store) error { _, _, err := s.ResetTOTP("customer"); return err }},
		{"recovery codes", "UPDATE", "accounts", "customer", func(s *Store) error {
			_, _, err := s.GenerateRecoveryCodes("customer")
			return err
		}},
		{"recover credentials", "UPDATE", "accounts", "customer", func(s *Store) error {
			_, _, _, _, err := s.RecoverCredentials("customer")
			return err
		}},
		{"set password", "UPDATE", "accounts", "customer", func(s *Store) error {
			_, err := s.SetPassword("customer", "another sufficiently long password")
			return err
		}},
		{"set TOTP", "UPDATE", "accounts", "customer", func(s *Store) error {
			_, err := s.SetTOTP("customer", "MFRGGZDFMZTWQ2LKNNWG23TPOBYXE43U")
			return err
		}},
		{"member role", "UPDATE", "accounts", "helper", func(s *Store) error { _, err := s.SetMemberRole("helper", "viewer"); return err }},
		{"create", "INSERT", "accounts", "newcomer", func(s *Store) error {
			_, err := s.Create("newcomer", testPassword, testTOTPSecret, "starter", nil)
			return err
		}},
		{"create member", "INSERT", "accounts", "second", func(s *Store) error {
			_, err := s.CreateMember("customer", "second", testPassword, testTOTPSecret, "viewer")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, store := openPopulatedStore(t)
			before, existed := store.CachedAccount(tc.user)
			restore := injectFailure(t, db, tc.kind, tc.table)
			if err := tc.mutate(store); err == nil || !strings.Contains(err.Error(), "injected failure") {
				t.Fatalf("mutation error = %v, want the injected failure", err)
			}
			restore()
			after, exists := store.CachedAccount(tc.user)
			if exists != existed || string(accountPayload(t, after)) != string(accountPayload(t, before)) {
				t.Fatalf("cached account after failed write = %#v (%v), want %#v (%v)", after, exists, before, existed)
			}
			reopened, err := OpenStoreDB(db, "", testAccountKey)
			if err != nil {
				t.Fatal(err)
			}
			durable, exists := reopened.CachedAccount(tc.user)
			if exists != existed || existed && (durable.Suspended != before.Suspended || durable.Plan != before.Plan || len(durable.Sites) != len(before.Sites)) {
				t.Fatalf("durable account after failed write = %#v (%v), want %#v (%v)", durable, exists, before, existed)
			}
		})
	}
}

func TestConsumeRecoveryCodeRestoresTheCodeWhenTheWriteFails(t *testing.T) {
	db, store := openPopulatedStore(t)
	_, codes, err := store.GenerateRecoveryCodes("customer")
	if err != nil {
		t.Fatal(err)
	}
	restore := injectFailure(t, db, "UPDATE", "accounts")
	if ok, err := store.ConsumeRecoveryCode("customer", codes[0]); ok || err == nil {
		t.Fatalf("ConsumeRecoveryCode during a failing write = %v, %v", ok, err)
	}
	restore()
	if ok, err := store.ConsumeRecoveryCode("customer", codes[0]); !ok || err != nil {
		t.Fatalf("the code was lost by the failed write: %v, %v", ok, err)
	}
	for _, code := range []string{"short", strings.Repeat("x", 129), codes[0]} {
		if ok, err := store.ConsumeRecoveryCode("customer", code); ok || err != nil {
			t.Fatalf("ConsumeRecoveryCode(%q) = %v, %v; want false", code, ok, err)
		}
	}
	if ok, err := store.ConsumeRecoveryCode("nobody", codes[1]); ok || err != nil {
		t.Fatalf("ConsumeRecoveryCode for an unknown account = %v, %v", ok, err)
	}
}

func TestMutationsRejectUnknownAccountsAndInvalidInput(t *testing.T) {
	_, store := openPopulatedStore(t)
	role := "viewer"
	badRole := "owner"
	cases := map[string]func() error{
		"suspend unknown":       func() error { _, err := store.SetSuspended("nobody", true); return err },
		"remove unknown":        func() error { return store.RemoveLogin("nobody") },
		"update unknown":        func() error { _, err := store.Update("nobody", "starter", nil); return err },
		"update member":         func() error { _, err := store.Update("helper", "starter", nil); return err },
		"update unknown plan":   func() error { _, err := store.Update("customer", "platinum", nil); return err },
		"assign empty":          func() error { _, err := store.AssignSite("", "site-c"); return err },
		"assign unknown":        func() error { _, err := store.AssignSite("nobody", "site-c"); return err },
		"assign by member":      func() error { _, err := store.AssignSite("helper", "site-c"); return err },
		"unassign empty":        func() error { return store.UnassignSite("customer", "") },
		"unassign unknown":      func() error { return store.UnassignSite("nobody", "site-a") },
		"create empty":          func() error { _, err := store.Create("", testPassword, "", "starter", nil); return err },
		"create short password": func() error { _, err := store.Create("fresh", "short", "", "starter", nil); return err },
		"create bad TOTP":       func() error { _, err := store.Create("fresh", testPassword, "not base32!", "starter", nil); return err },
		"create existing":       func() error { _, err := store.Create("customer", testPassword, "", "starter", nil); return err },
		"member empty":          func() error { _, err := store.CreateMember("", "x", testPassword, "", "viewer"); return err },
		"member short password": func() error { _, err := store.CreateMember("customer", "x", "short", "", "viewer"); return err },
		"member owner role":     func() error { _, err := store.CreateMember("customer", "x", testPassword, "", "owner"); return err },
		"member bad TOTP": func() error {
			_, err := store.CreateMember("customer", "x", testPassword, "not base32!", "viewer")
			return err
		},
		"member unknown tenant": func() error { _, err := store.CreateMember("nobody", "x", testPassword, "", "viewer"); return err },
		"member of member":      func() error { _, err := store.CreateMember("helper", "x", testPassword, "", "viewer"); return err },
		"member existing": func() error {
			_, err := store.CreateMember("customer", "helper", testPassword, "", "viewer")
			return err
		},
		"member admin name": func() error {
			_, err := store.CreateMember("customer", "admin", testPassword, "", "viewer")
			return err
		},
		"member invalid role":     func() error { _, err := store.CreateMember("customer", "x", testPassword, "", "root"); return err },
		"update member bad role":  func() error { _, err := store.UpdateMember("helper", &badRole, nil); return err },
		"update member owner":     func() error { _, err := store.UpdateMember("customer", &role, nil); return err },
		"reset TOTP unknown":      func() error { _, _, err := store.ResetTOTP("nobody"); return err },
		"recovery codes unknown":  func() error { _, _, err := store.GenerateRecoveryCodes("nobody"); return err },
		"recover unknown":         func() error { _, _, _, _, err := store.RecoverCredentials("nobody"); return err },
		"password short":          func() error { _, err := store.SetPassword("customer", "short"); return err },
		"password unknown":        func() error { _, err := store.SetPassword("nobody", testPassword); return err },
		"TOTP invalid":            func() error { _, err := store.SetTOTP("customer", "not base32!"); return err },
		"TOTP unknown":            func() error { _, err := store.SetTOTP("nobody", testTOTPSecret); return err },
		"administrator empty":     func() error { return store.SetAdministratorUsername("!!") },
		"administrator collision": func() error { return store.SetAdministratorUsername("customer") },
		"list members invalid":    func() error { _, err := store.ListMembers("!!"); return err },
	}
	for name, mutate := range cases {
		if err := mutate(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := store.SetSuspended("customer", true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AssignSite("customer", "site-c"); err == nil {
		t.Fatal("a suspended account was assigned a site")
	}
	if err := store.UnassignSite("customer", "never-assigned"); err != nil {
		t.Fatalf("unassigning a site the account does not hold: %v", err)
	}
}

func TestListMembersHidesCredentialsAndOmitsTheOwner(t *testing.T) {
	_, store := openPopulatedStore(t)
	if _, err := store.CreateMember("customer", "auditor", testPassword, testTOTPSecret, "viewer"); err != nil {
		t.Fatal(err)
	}
	members, err := store.ListMembers("customer")
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members[0].Username != "auditor" || members[1].Username != "helper" {
		t.Fatalf("members = %#v", members)
	}
	for _, member := range members {
		if member.PasswordHash != "" || member.TOTPSecret != "" || member.RecoveryCodeHashes != nil {
			t.Fatalf("member listing exposed credentials: %#v", member)
		}
	}
	suspended := true
	updated, err := store.UpdateMember("helper", nil, &suspended)
	if err != nil || !updated.Suspended || updated.SessionGeneration == 0 {
		t.Fatalf("UpdateMember suspension = %#v, %v", updated, err)
	}
	if err := store.SetAdministratorUsername("operator"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("operator", testPassword, "", "starter", nil); err == nil {
		t.Fatal("the configured administrator username was accepted for a customer")
	}
}

func TestDatabaseReadsFollowTenantOwnership(t *testing.T) {
	db, store := openPopulatedStore(t)
	sites, err := store.GetSitesWithError("helper")
	if err != nil || strings.Join(sites, ",") != "site-a,site-b" {
		t.Fatalf("member sites = %v, %v", sites, err)
	}
	if sites, err := store.GetSitesWithError("nobody"); err != nil || sites != nil {
		t.Fatalf("unknown account sites = %v, %v", sites, err)
	}
	if !store.OwnsSite("helper", "site-a") || store.OwnsSite("helper", "unowned") || store.OwnsSite("nobody", "site-a") {
		t.Fatal("OwnsSite did not follow tenant ownership")
	}
	if _, ok, err := store.OwnerOfSiteWithError("unowned"); ok || err != nil {
		t.Fatalf("OwnerOfSiteWithError(unowned) = %v, %v", ok, err)
	}
	// A row written by an older release without tenant or role fields.
	legacy := storedAccount("older")
	putRow(t, db, "older", accountPayload(t, legacy))
	if account, ok := store.Get("older"); !ok || account.TenantID != "older" || account.Role != "owner" {
		t.Fatalf("Get(older) = %#v, %v", account, ok)
	}
	putRow(t, db, "broken", []byte("{"))
	putRow(t, db, "renamed", accountPayload(t, storedAccount("someone-else")))
	for _, username := range []string{"missing", "broken", "renamed"} {
		if _, ok := store.Get(username); ok {
			t.Errorf("Get(%s) succeeded", username)
		}
	}
	if _, err := store.ListWithError(); err == nil {
		t.Fatal("listing included an unreadable account")
	}
	if listed := store.List(); listed != nil {
		t.Fatalf("List with an unreadable account = %#v, want nil", listed)
	}
	if _, err := db.Exec(`DELETE FROM accounts WHERE username IN ('broken', 'renamed')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE tenant_sites RENAME TO tenant_sites_away`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetSitesWithError("customer"); err == nil {
		t.Fatal("GetSitesWithError without the ownership table succeeded")
	}
	if _, _, err := store.OwnerOfSiteWithError("site-a"); err == nil {
		t.Fatal("OwnerOfSiteWithError without the ownership table succeeded")
	}
	if store.GetSites("customer") != nil {
		t.Fatal("GetSites without the ownership table reported sites")
	}
	if _, err := db.Exec(`ALTER TABLE tenant_sites_away RENAME TO tenant_sites`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if store.GetSites("customer") != nil || store.OwnsSite("customer", "site-a") {
		t.Fatal("reads on a closed database reported data")
	}
	if _, _, err := store.OwnerOfSiteWithError("site-a"); err == nil {
		t.Fatal("OwnerOfSiteWithError on a closed database succeeded")
	}
	if _, ok := store.OwnerOfSite("site-a"); ok {
		t.Fatal("OwnerOfSite on a closed database reported an owner")
	}
	if _, err := store.ListWithError(); err == nil {
		t.Fatal("ListWithError on a closed database succeeded")
	}
	if _, err := store.SetSuspended("customer", true); err == nil {
		t.Fatal("a mutation on a closed database succeeded")
	}
}

func TestGetRejectsUnreadableEncryptedSeeds(t *testing.T) {
	db, store := openPopulatedStore(t)
	keyless, err := OpenStoreDB(db, "")
	if err == nil {
		t.Fatal("opened encrypted account state without a key")
	}
	_ = keyless
	tampered := storedAccount("tampered")
	tampered.TOTPSecret, tampered.TOTPEncrypted = TOTPPrefix+"AAAA", true
	putRow(t, db, "tampered", accountPayload(t, tampered))
	if _, ok := store.Get("tampered"); ok {
		t.Fatal("Get returned an account whose seed does not open")
	}
	keylessView := &Store{db: db, accounts: map[string]HostingAccount{}}
	if _, ok := keylessView.Get("customer"); ok {
		t.Fatal("a store without a key returned an encrypted account")
	}
}

func TestRefreshRejectsCorruptDurableState(t *testing.T) {
	cases := map[string]func(t *testing.T, db *sql.DB){
		"invalid JSON": func(t *testing.T, db *sql.DB) { putRow(t, db, "broken", []byte("{")) },
		"invalid account": func(t *testing.T, db *sql.DB) {
			account := storedAccount("bad")
			account.Plan = "platinum"
			putRow(t, db, "bad", accountPayload(t, account))
		},
		"duplicate username": func(t *testing.T, db *sql.DB) {
			putRow(t, db, "alias", accountPayload(t, storedAccount("customer")))
		},
		"site owned twice": func(t *testing.T, db *sql.DB) {
			putRow(t, db, "rival", accountPayload(t, storedAccount("rival", "site-a")))
		},
		"undecryptable seed": func(t *testing.T, db *sql.DB) {
			account := storedAccount("sealed")
			account.TOTPSecret, account.TOTPEncrypted = TOTPPrefix+"AAAA", true
			putRow(t, db, "sealed", accountPayload(t, account))
		},
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			db, store := openPopulatedStore(t)
			corrupt(t, db)
			if _, err := store.SetSuspended("customer", true); err == nil {
				t.Fatal("a mutation accepted corrupt durable state")
			}
			if _, err := OpenStoreDB(db, "", testAccountKey); err == nil {
				t.Fatal("opening accepted corrupt durable state")
			}
		})
	}
	t.Run("encrypted seed without a key", func(t *testing.T) {
		db, _ := openPopulatedStore(t)
		keyless := &Store{db: db, accounts: map[string]HostingAccount{}, rows: map[string]accountRow{}}
		if err := keyless.SetAdministratorUsername("admin"); err == nil {
			t.Fatal("a keyless store refreshed encrypted seeds")
		}
	})
	t.Run("oversized payload", func(t *testing.T) {
		db := openTestControlPlane(t)
		putRow(t, db, "huge", make([]byte, 1<<20+1))
		if _, err := OpenStoreDB(db, "", testAccountKey); err == nil || !strings.Contains(err.Error(), "exceeds 1 MiB") {
			t.Fatalf("oversized payload error = %v", err)
		}
	})
	t.Run("defaults tenant and role", func(t *testing.T) {
		db := openTestControlPlane(t)
		putRow(t, db, "older", accountPayload(t, storedAccount("older", "site-o")))
		store, err := OpenStoreDB(db, "", testAccountKey)
		if err != nil {
			t.Fatal(err)
		}
		putRow(t, db, "later", accountPayload(t, storedAccount("later")))
		if _, err := store.AssignSite("older", "site-p"); err != nil {
			t.Fatal(err)
		}
		if later, ok := store.CachedAccount("later"); !ok || later.TenantID != "later" || later.Role != "owner" {
			t.Fatalf("refreshed legacy row = %#v, %v", later, ok)
		}
	})
}

func TestOpenStoreDBMigratesLegacyStateAndOwnership(t *testing.T) {
	root := t.TempDir()
	legacyPath := filepath.Join(root, "accounts.json")
	legacy, err := OpenStore(legacyPath, testAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Create("customer", testPassword, testTOTPSecret, "starter", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	db := openTestControlPlane(t)
	store, err := OpenStoreDB(db, legacyPath, testAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	if owner, ok := store.OwnerOfSite("site-a"); !ok || owner != "customer" {
		t.Fatalf("migrated owner = %q, %v", owner, ok)
	}
	if account, ok := store.Get("customer"); !ok || account.TOTPSecret != testTOTPSecret {
		t.Fatalf("migrated account = %#v, %v", account, ok)
	}
	// Ownership rows lost (an interrupted older migration) are rebuilt.
	if _, err := db.Exec(`DELETE FROM tenant_sites`); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStoreDB(db, legacyPath, testAccountKey); err != nil {
		t.Fatal(err)
	}
	if owner, ok := store.OwnerOfSite("site-a"); !ok || owner != "customer" {
		t.Fatalf("rebuilt owner = %q, %v", owner, ok)
	}
	if _, err := OpenStoreDB(openTestControlPlane(t), filepath.Join(root, "absent.json"), testAccountKey); err != nil {
		t.Fatalf("an absent legacy file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStoreDB(openTestControlPlane(t), filepath.Join(root, "broken.json"), testAccountKey); err == nil {
		t.Fatal("a corrupt legacy file was accepted")
	}
	failing := openTestControlPlane(t)
	injectFailure(t, failing, "INSERT", "accounts")
	if _, err := OpenStoreDB(failing, legacyPath, testAccountKey); err == nil {
		t.Fatal("a failed legacy migration was reported as success")
	}
	injectFailure(t, db, "INSERT", "tenant_sites")
	if _, err := db.Exec(`DELETE FROM tenant_sites`); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStoreDB(db, "", testAccountKey); err == nil {
		t.Fatal("a failed ownership migration was reported as success")
	}
}

func TestKeyRotationResealsUnderTheCurrentKey(t *testing.T) {
	db := openTestControlPlane(t)
	store, err := OpenStoreDB(db, "", "old-account-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", testPassword, testTOTPSecret, "starter", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	for _, failure := range [][2]string{{"INSERT", "accounts"}, {"DELETE", "accounts"}, {"DELETE", "tenant_sites"}} {
		restore := injectFailure(t, db, failure[0], failure[1])
		if _, err := OpenStoreDB(db, "", "new-account-key", "old-account-key"); err == nil {
			t.Fatalf("a re-seal with a failing %s on %s was reported as success", failure[0], failure[1])
		}
		restore()
	}
	rotated, err := OpenStoreDB(db, "", "new-account-key", "old-account-key")
	if err != nil {
		t.Fatal(err)
	}
	if rotated.ResealedWithPreviousKey() != 1 {
		t.Fatalf("re-sealed seeds = %d, want 1", rotated.ResealedWithPreviousKey())
	}
	current, err := OpenStoreDB(db, "", "new-account-key")
	if err != nil {
		t.Fatalf("the previous key is still needed after rotation: %v", err)
	}
	if account, ok := current.Get("customer"); !ok || account.TOTPSecret != testTOTPSecret {
		t.Fatalf("rotated account = %#v, %v", account, ok)
	}
	if _, err := OpenStoreDB(db, "", "", "old-account-key"); err == nil {
		t.Fatal("previous keys were accepted without a current key")
	}
	if _, err := OpenStore(filepath.Join(t.TempDir(), "accounts.json"), "", "old-account-key"); err == nil {
		t.Fatal("previous keys were accepted without a current key")
	}
	if _, err := OpenStoreDB(db, "", "new-account-key", ""); err == nil {
		t.Fatal("an empty previous key was accepted")
	}
}

func TestLegacySeedsAreResealedThenRefused(t *testing.T) {
	db := openTestControlPlane(t)
	account := storedAccount("customer", "site-l")
	account.TOTPSecret, account.TOTPEncrypted = legacySealTOTP(t, testAccountKey, testTOTPSecret), true
	putRow(t, db, "customer", accountPayload(t, account))
	if _, err := db.Exec(`INSERT INTO tenant_sites (site, username, updated_at) VALUES ('site-l', 'customer', unixepoch())`); err != nil {
		t.Fatal(err)
	}
	restore := injectFailure(t, db, "INSERT", "accounts")
	if _, err := OpenStoreDB(db, "", testAccountKey); err == nil {
		t.Fatal("a failed legacy re-seal was reported as success")
	}
	restore()
	restoreFormat := injectFailure(t, db, "INSERT", "encryption_formats")
	if _, err := OpenStoreDB(db, "", testAccountKey); err == nil {
		t.Fatal("opening succeeded without recording the encryption format")
	}
	restoreFormat()
	store, err := OpenStoreDB(db, "", testAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := store.Get("customer"); !ok || got.TOTPSecret != testTOTPSecret {
		t.Fatalf("legacy seed = %#v, %v", got, ok)
	}
	var payload []byte
	if err := db.QueryRow(`SELECT payload FROM accounts WHERE username = 'customer'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), TOTPPrefix) {
		t.Fatalf("legacy seed was not re-sealed: %s", payload)
	}
	allowed, err := encryptionformat.LegacyCiphertextAllowed(db, encryptionformat.StoreAccountTOTP)
	if err != nil || allowed {
		t.Fatalf("legacy ciphertexts still allowed = %v, %v", allowed, err)
	}
	late := storedAccount("late")
	late.TOTPSecret, late.TOTPEncrypted = legacySealTOTP(t, testAccountKey, testTOTPSecret), true
	putRow(t, db, "late", accountPayload(t, late))
	if _, err := OpenStoreDB(db, "", testAccountKey); err == nil || !strings.Contains(err.Error(), "no longer accepted") {
		t.Fatalf("legacy seed after migration error = %v", err)
	}
	invalid := storedAccount("invalid")
	invalid.TOTPSecret, invalid.TOTPEncrypted = "not base32!", true
	putRow(t, db, "late", accountPayload(t, invalid))
	fresh := openTestControlPlane(t)
	putRow(t, fresh, "invalid", accountPayload(t, invalid))
	if _, err := OpenStoreDB(fresh, "", testAccountKey); err == nil {
		t.Fatal("an undecodable legacy seed was accepted")
	}
	wrongKey := openTestControlPlane(t)
	putRow(t, wrongKey, "customer", accountPayload(t, account))
	if _, err := OpenStoreDB(wrongKey, "", "another-account-key"); err == nil {
		t.Fatal("a legacy seed opened under the wrong key")
	}
	marked := openTestControlPlane(t)
	if _, err := marked.Exec(`DROP TABLE encryption_formats`); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStoreDB(marked, "", testAccountKey); err == nil {
		t.Fatal("opened without the encryption format record")
	}
}

func TestFileStoreRejectsUnreadableState(t *testing.T) {
	root := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if _, err := OpenStore(write("huge.json", make([]byte, 1<<20+1))); err == nil || !strings.Contains(err.Error(), "exceeds 1 MiB") {
		t.Fatalf("oversized state error = %v", err)
	}
	if _, err := OpenStore(write("broken.json", []byte("{"))); err == nil {
		t.Fatal("corrupt state was accepted")
	}
	if _, err := OpenStore(root); err == nil {
		t.Fatal("a directory was read as account state")
	}
	duplicate, err := json.Marshal([]HostingAccount{storedAccount("one"), storedAccount("one")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(write("duplicate.json", duplicate)); err == nil {
		t.Fatal("duplicate accounts were accepted")
	}
	keyed := filepath.Join(root, "keyed.json")
	store, err := OpenStore(keyed, testAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", testPassword, testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	other, err := OpenStore(keyed, "another-account-key")
	if err == nil {
		_ = other
		t.Fatal("encrypted state opened under the wrong key")
	}
	keyless, err := OpenStore(filepath.Join(root, "keyless.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keyless.sealTOTP("customer", testTOTPSecret); err == nil {
		t.Fatal("sealTOTP without a key succeeded")
	}
	if _, err := keyless.openTOTP("customer", TOTPPrefix+"AAAA"); err == nil {
		t.Fatal("openTOTP without a key succeeded")
	}
	if _, err := store.openTOTP("customer", TOTPPrefix+"not base32!"); err == nil {
		t.Fatal("openTOTP accepted an undecodable seed")
	}
}

func TestInvitationLifecycleAndErrors(t *testing.T) {
	db, store := openPopulatedStore(t)
	for name, input := range map[string][3]string{
		"empty username": {"", "user@example.test", "starter"},
		"bad email":      {"invitee", "not an email", "starter"},
		"named email":    {"invitee", "Invitee <user@example.test>", "starter"},
		"unknown plan":   {"invitee", "user@example.test", "platinum"},
		"existing":       {"customer", "user@example.test", "starter"},
	} {
		if _, _, err := store.CreateInvitation(input[0], input[1], input[2], "admin"); err == nil {
			t.Errorf("%s: invitation accepted", name)
		}
	}
	if _, _, err := NewMemoryStore(nil).CreateInvitation("invitee", "user@example.test", "starter", "admin"); err == nil {
		t.Fatal("a memory store created an invitation")
	}
	first, _, err := store.CreateInvitation("invitee", "user@example.test", "starter", "admin")
	if err != nil {
		t.Fatal(err)
	}
	second, expires, err := store.CreateInvitation("invitee", "other@example.test", "starter", "admin")
	if err != nil || !expires.After(time.Now()) {
		t.Fatalf("replacement invitation = %v, %v", expires, err)
	}
	if _, ok, err := store.LookupInvitation(first); ok || err != nil {
		t.Fatalf("a replaced invitation still resolves: %v, %v", ok, err)
	}
	if invitation, ok, err := store.LookupInvitation(second); !ok || err != nil || invitation.Email != "other@example.test" {
		t.Fatalf("LookupInvitation = %#v, %v, %v", invitation, ok, err)
	}
	if _, ok, err := store.LookupInvitation("short"); ok || err != nil {
		t.Fatalf("a short token resolved: %v, %v", ok, err)
	}
	if _, err := NewMemoryStore(nil).RedeemInvitation(second, time.Now()); err == nil {
		t.Fatal("a memory store redeemed an invitation")
	}
	if _, err := store.RedeemInvitation(strings.Repeat("x", 40), time.Now()); err == nil {
		t.Fatal("an unknown token was redeemed")
	}
	if _, err := store.RedeemInvitation(second, time.Now().Add(73*time.Hour)); err == nil {
		t.Fatal("an expired invitation was redeemed")
	}
	if invitation, err := store.RedeemInvitation(second, time.Now()); err != nil || invitation.Username != "invitee" {
		t.Fatalf("RedeemInvitation = %#v, %v", invitation, err)
	}
	if _, err := store.RedeemInvitation(second, time.Now()); err == nil {
		t.Fatal("an invitation was redeemed twice")
	}
	restoreInsert := injectFailure(t, db, "INSERT", "account_invitations")
	if _, _, err := store.CreateInvitation("another", "user@example.test", "starter", "admin"); err == nil {
		t.Fatal("invitation saved despite a failing insert")
	}
	restoreInsert()
	if _, _, err := store.CreateInvitation("another", "user@example.test", "starter", "admin"); err != nil {
		t.Fatal(err)
	}
	restoreDelete := injectFailure(t, db, "DELETE", "account_invitations")
	if _, _, err := store.CreateInvitation("another", "user@example.test", "starter", "admin"); err == nil {
		t.Fatal("a pending invitation was replaced despite a failing delete")
	}
	restoreDelete()
	third, _, err := store.CreateInvitation("third", "user@example.test", "starter", "admin")
	if err != nil {
		t.Fatal(err)
	}
	restore := injectFailure(t, db, "UPDATE", "account_invitations")
	if _, err := store.RedeemInvitation(third, time.Now()); err == nil {
		t.Fatal("an invitation was redeemed despite a failing write")
	}
	restore()
	if _, err := db.Exec(`DROP TABLE account_invitations`); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.LookupInvitation(third); ok || err == nil {
		t.Fatalf("lookup without the invitation table = %v, %v", ok, err)
	}
	if _, err := store.RedeemInvitation(third, time.Now()); err == nil {
		t.Fatal("redeemed without the invitation table")
	}
	putRow(t, db, "broken", []byte("{"))
	if _, _, err := store.CreateInvitation("fourth", "user@example.test", "starter", "admin"); err == nil {
		t.Fatal("an invitation was created over corrupt account state")
	}
}

func TestUnchangedMutationWritesNothing(t *testing.T) {
	db, store := openPopulatedStore(t)
	restore := injectFailure(t, db, "UPDATE", "accounts")
	defer restore()
	if err := store.PersistCached(); err != nil {
		t.Fatalf("persisting an unchanged cache wrote: %v", err)
	}
}

func TestMutationsRefuseCorruptDurableState(t *testing.T) {
	db, store := openPopulatedStore(t)
	putRow(t, db, "broken", []byte("{"))
	role := "viewer"
	for name, mutate := range map[string]func() error{
		"remove":            func() error { return store.RemoveLogin("customer") },
		"update":            func() error { _, err := store.Update("customer", "starter", nil); return err },
		"assign":            func() error { _, err := store.AssignSite("customer", "site-z"); return err },
		"unassign":          func() error { return store.UnassignSite("customer", "site-a") },
		"create":            func() error { _, err := store.Create("fresh", testPassword, "", "starter", nil); return err },
		"create member":     func() error { _, err := store.CreateMember("customer", "x", testPassword, "", "viewer"); return err },
		"update member":     func() error { _, err := store.UpdateMember("helper", &role, nil); return err },
		"list members":      func() error { _, err := store.ListMembers("customer"); return err },
		"reset TOTP":        func() error { _, _, err := store.ResetTOTP("customer"); return err },
		"recovery codes":    func() error { _, _, err := store.GenerateRecoveryCodes("customer"); return err },
		"consume code":      func() error { _, err := store.ConsumeRecoveryCode("customer", "abcdefgh"); return err },
		"recover":           func() error { _, _, _, _, err := store.RecoverCredentials("customer"); return err },
		"set password":      func() error { _, err := store.SetPassword("customer", testPassword); return err },
		"set TOTP":          func() error { _, err := store.SetTOTP("customer", testTOTPSecret); return err },
		"set administrator": func() error { return store.SetAdministratorUsername("operator") },
	} {
		if err := mutate(); err == nil {
			t.Errorf("%s: accepted corrupt durable state", name)
		}
	}
}

func TestRemoveLoginDeletesTheDurableAccount(t *testing.T) {
	db, store := openPopulatedStore(t)
	if err := store.RemoveLogin("helper"); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStoreDB(db, "", testAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Get("helper"); ok {
		t.Fatal("the removed login is still durable")
	}
	if _, err := store.Create("helper", testPassword, testTOTPSecret, "starter", nil); err != nil {
		t.Fatalf("recreating a removed login: %v", err)
	}
}

func TestOpenStoreDBReportsUnreadableTables(t *testing.T) {
	missingAccounts := openTestControlPlane(t)
	if _, err := missingAccounts.Exec(`DROP TABLE accounts`); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStoreDB(missingAccounts, "", testAccountKey); err == nil {
		t.Fatal("opened without the accounts table")
	}
	db, _ := openPopulatedStore(t)
	if _, err := db.Exec(`DROP TABLE tenant_sites`); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStoreDB(db, "", testAccountKey); err == nil {
		t.Fatal("opened without the ownership table")
	}
	fresh := openTestControlPlane(t)
	if _, err := fresh.Exec(`INSERT INTO account_invitations (token_hash, username, email, plan, created_by, created_at, expires_at)
		VALUES ('expired', 'late', 'user@example.test', 'starter', 'admin', 0, 1)`); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStoreDB(fresh, "", testAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	restore := injectFailure(t, fresh, "DELETE", "account_invitations")
	if _, _, err := store.CreateInvitation("invitee", "user@example.test", "starter", "admin"); err == nil || !strings.Contains(err.Error(), "expire old") {
		t.Fatalf("expiring old invitations error = %v", err)
	}
	restore()
}

func TestPersistReportsBrokenCacheAndTransactions(t *testing.T) {
	t.Run("corrupt cached image of a changed account", func(t *testing.T) {
		_, store := openPopulatedStore(t)
		store.rows["customer"] = accountRow{payload: store.rows["customer"].payload, image: []byte("{")}
		if err := store.PersistCached(); err == nil {
			t.Fatal("a corrupt cached image was used")
		}
	})
	t.Run("corrupt cached image of a removed account", func(t *testing.T) {
		_, store := openPopulatedStore(t)
		store.rows["helper"] = accountRow{payload: store.rows["helper"].payload, image: []byte("{")}
		store.mu.Lock()
		delete(store.accounts, "helper")
		store.mu.Unlock()
		if err := store.PersistCached(); err == nil {
			t.Fatal("a corrupt cached image was used")
		}
	})
	t.Run("transaction cannot begin", func(t *testing.T) {
		db, store := openPopulatedStore(t)
		account := cachedAccount(t, store, "customer")
		account.Suspended = true
		store.SetCachedAccount(account)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if err := store.PersistCached(); err == nil {
			t.Fatal("persisted to a closed database")
		}
	})
	t.Run("seed cannot be sealed", func(t *testing.T) {
		db := openTestControlPlane(t)
		store := &Store{db: db, key: []byte("derived key without a box"), accounts: map[string]HostingAccount{}}
		store.SetCachedAccount(storedAccount("customer"))
		if err := store.PersistCached(); err == nil {
			t.Fatal("persisted a seed the store cannot seal")
		}
		unsealed := &Store{db: db, accounts: map[string]HostingAccount{}}
		unsealed.SetCachedAccount(storedAccount("plain"))
		if err := unsealed.PersistCached(); err != nil {
			t.Fatalf("persisting through a store without row records: %v", err)
		}
	})
}

func TestMemoryStoreReadsAndReservations(t *testing.T) {
	store := NewMemoryStore(map[string]HostingAccount{
		"beta":   {Username: "beta", Plan: "starter"},
		"alpha":  {Username: "alpha", Plan: "starter", Sites: []string{"shop"}},
		"orphan": {Username: "orphan", TenantID: "gone", Role: "member"},
	})
	if listed := store.List(); len(listed) != 3 || listed[0].Username != "alpha" || listed[1].Username != "beta" {
		t.Fatalf("List = %#v", listed)
	}
	if sites, err := store.GetSitesWithError("nobody"); sites != nil || err != nil {
		t.Fatalf("GetSitesWithError(nobody) = %v, %v", sites, err)
	}
	if store.OwnsSite("orphan", "shop") {
		t.Fatal("a member of a missing tenant owns a site")
	}
	if sites, err := store.GetSitesWithError("orphan"); sites != nil || err != nil {
		t.Fatalf("GetSitesWithError(orphan) = %v, %v", sites, err)
	}
	bare := &Store{accounts: map[string]HostingAccount{"owner": {Username: "owner", Plan: "agency"}}, memory: true}
	if _, err := bare.Create("admin", testPassword, "", "starter", nil); err == nil {
		t.Fatal("the default administrator username was accepted")
	}
	if _, err := bare.CreateMember("owner", "admin", testPassword, testTOTPSecret, "viewer"); err == nil {
		t.Fatal("the default administrator username was accepted for a member")
	}
}

func TestPersistWritesSeveralChangesInOneTransaction(t *testing.T) {
	db, store := openPopulatedStore(t)
	for _, username := range []string{"customer", "helper"} {
		account := cachedAccount(t, store, username)
		account.Suspended = true
		store.SetCachedAccount(account)
	}
	if err := store.PersistCached(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStoreDB(db, "", testAccountKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, username := range []string{"customer", "helper"} {
		if !cachedAccount(t, reopened, username).Suspended {
			t.Fatalf("%s: change was not persisted", username)
		}
	}
}

func TestTenantSuspendedReadsOnlyTheSuspensionFields(t *testing.T) {
	db, store := openPopulatedStore(t)
	if store.TenantSuspended("customer") || store.TenantSuspended("helper") || store.TenantSuspended("nobody") {
		t.Fatal("an active tenant, its member and an unknown account must not report suspension")
	}
	if _, err := store.SetSuspended("customer", true); err != nil {
		t.Fatal(err)
	}
	if !store.TenantSuspended("customer") || !store.TenantSuspended("helper") {
		t.Fatal("a suspended tenant must suspend its owner and members")
	}

	// A row whose sealed secret this store cannot open still reports its
	// suspension instead of reading as active.
	broken := storedAccount("broken")
	broken.TOTPSecret, broken.TOTPEncrypted, broken.Suspended = "not-a-sealed-secret", true, true
	putRow(t, db, "broken", accountPayload(t, broken))
	if _, ok := store.Get("broken"); ok {
		t.Fatal("the fixture's secret must not open")
	}
	if !store.TenantSuspended("broken") {
		t.Fatal("a suspended row with an unreadable secret must report suspension")
	}

	// A member whose tenant row is gone, and rows that do not decode or name
	// another account, are not suspended.
	orphan := storedAccount("orphan")
	orphan.TenantID, orphan.Role = "vanished", "developer"
	putRow(t, db, "orphan", accountPayload(t, orphan))
	putRow(t, db, "garbled", []byte("{"))
	putRow(t, db, "renamed", accountPayload(t, storedAccount("someone-else")))
	for _, username := range []string{"orphan", "garbled", "renamed"} {
		if store.TenantSuspended(username) {
			t.Fatalf("%s must not report suspension", username)
		}
	}
}

func TestListReadsTheInventoryInOneQueryAndRefusesUnreadableRows(t *testing.T) {
	db, store := openPopulatedStore(t)
	accounts, err := store.ListWithError()
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 || accounts[0].Username != "customer" || accounts[1].Username != "helper" {
		t.Fatalf("unexpected inventory %+v", accounts)
	}
	for _, account := range accounts {
		if account.PasswordHash != "" || account.TOTPSecret != "" || account.RecoveryCodeHashes != nil || !account.MFAConfigured {
			t.Fatalf("listed account %s must be redacted and report MFA: %+v", account.Username, account)
		}
	}
	putRow(t, db, "renamed", accountPayload(t, storedAccount("someone-else")))
	if _, err := store.ListWithError(); err == nil || !strings.Contains(err.Error(), `load account "renamed"`) {
		t.Fatalf("a row naming another account must fail the inventory, got %v", err)
	}
}
