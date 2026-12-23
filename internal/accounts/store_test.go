package accounts

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAccountStoreOwnerOfSiteAndGetSites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", testTOTPSecret, "professional", []string{"alice-site", "alice-second"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("bob", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"bob-site"}); err != nil {
		t.Fatal(err)
	}

	if owner, ok := store.OwnerOfSite("alice-site"); !ok || owner != "alice" {
		t.Fatalf("OwnerOfSite(alice-site) = %q, %v", owner, ok)
	}
	if owner, ok := store.OwnerOfSite("bob-site"); !ok || owner != "bob" {
		t.Fatalf("OwnerOfSite(bob-site) = %q, %v", owner, ok)
	}
	if _, ok := store.OwnerOfSite("unassigned-site"); ok {
		t.Fatal("OwnerOfSite reported an owner for an unassigned site")
	}

	sites := store.GetSites("alice")
	if len(sites) != 2 || sites[0] != "alice-site" || sites[1] != "alice-second" {
		t.Fatalf("GetSites(alice) = %#v, want the owned sites", sites)
	}
	if sites := store.GetSites("bob"); len(sites) != 1 || sites[0] != "bob-site" {
		t.Fatalf("GetSites(bob) = %#v", sites)
	}
	if sites := store.GetSites("nobody"); sites != nil {
		t.Fatalf("GetSites(nobody) = %#v, want nil", sites)
	}
}

func TestNewCustomerCanEnrollMFAWithoutAdminHandlingItsSeed(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.Create("alice", "a sufficiently long temporary password", "", "starter", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !account.PasswordResetRequired || !account.MFAEnrollmentRequired || account.TOTPSecret != "" {
		t.Fatalf("new account does not require private first-login setup: %+v", account)
	}
	if _, err := store.Create("preassigned", "another sufficiently long password", "", "starter", []string{"shop"}); err == nil {
		t.Fatal("account without MFA was assigned an existing site")
	}
	if _, err := store.SetPassword("alice", "a new customer-selected password"); err != nil {
		t.Fatalf("customer could not replace temporary password: %v", err)
	}
	account, ok := store.Get("alice")
	if !ok || account.PasswordResetRequired || !account.MFAEnrollmentRequired {
		t.Fatalf("password replacement lost the MFA requirement: %+v", account)
	}
	if _, err := store.SetTOTP("alice", testTOTPSecret); err != nil {
		t.Fatalf("customer could not enroll an authenticator: %v", err)
	}
	account, ok = store.Get("alice")
	if !ok || account.MFAEnrollmentRequired || account.PasswordResetRequired || !account.MFAConfigured {
		t.Fatalf("completed first-login setup was not persisted: %+v", account)
	}
}

func TestAccountStoreAssignSiteEnforcesPlanAndUniqueOwnership(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("bob", "another sufficiently long password", testTOTPSecret, "starter", []string{"bob-site"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AssignSite("alice", "alice-site"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AssignSite("alice", "alice-site"); err == nil {
		t.Fatal("duplicate site assignment succeeded")
	}
	if _, err := store.AssignSite("alice", "bob-site"); err == nil {
		t.Fatal("cross-tenant site assignment succeeded")
	}
	if _, err := store.AssignSite("alice", "alice-second"); err == nil {
		t.Fatal("starter account exceeded its site limit")
	}
	if err := store.UnassignSite("alice", "alice-site"); err != nil {
		t.Fatal(err)
	}
	if account, ok := store.Get("alice"); !ok || len(account.Sites) != 0 {
		t.Fatalf("alice after unassignment = %#v, exists=%v", account, ok)
	}
}

func TestAccountStoreEnsureSiteAssignmentIsIdempotent(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, newlyAssigned, err := store.EnsureSiteAssigned("alice", "alice-site"); err != nil || !newlyAssigned {
		t.Fatalf("first reservation = newly=%v err=%v, want new reservation", newlyAssigned, err)
	}
	if _, newlyAssigned, err := store.EnsureSiteAssigned("alice", "alice-site"); err != nil || newlyAssigned {
		t.Fatalf("retry reservation = newly=%v err=%v, want idempotent success", newlyAssigned, err)
	}
	if account, ok := store.Get("alice"); !ok || len(account.Sites) != 1 || account.Sites[0] != "alice-site" {
		t.Fatalf("idempotent reservation changed ownership = %#v, exists=%v", account, ok)
	}
}

func TestAccountStoreMembersInheritOnlyTheirTenantSites(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", testTOTPSecret, "professional", []string{"alice-site"}); err != nil {
		t.Fatal(err)
	}
	member, err := store.CreateMember("alice", "alice-dev", "another sufficiently long member password", testTOTPSecret, "developer")
	if err != nil {
		t.Fatal(err)
	}
	if member.TenantID != "alice" || member.Role != "developer" || member.PasswordHash != "" || member.TOTPSecret != "" {
		t.Fatalf("member response leaked or misassigned tenant data: %#v", member)
	}
	if !store.OwnsSite("alice-dev", "alice-site") || store.OwnsSite("alice-dev", "bob-site") {
		t.Fatal("member site access did not remain scoped to the owning tenant")
	}
	sites, err := store.GetSitesWithError("alice-dev")
	if err != nil || len(sites) != 1 || sites[0] != "alice-site" {
		t.Fatalf("member sites = %#v, err=%v", sites, err)
	}
	if _, err := store.CreateMember("alice", "alice-owner", "another sufficiently long member password", testTOTPSecret, "owner"); err == nil {
		t.Fatal("member creation accepted owner role")
	}
	if store.TenantSuspended("alice-dev") {
		t.Fatal("active tenant member was reported suspended")
	}
	if _, err := store.SetSuspended("alice", true); err != nil {
		t.Fatal(err)
	}
	if !store.TenantSuspended("alice-dev") || !store.TenantSuspended("alice") {
		t.Fatal("tenant suspension did not cover owner and member identities")
	}
	if _, err := store.SetMemberRole("alice-dev", "viewer"); err != nil {
		t.Fatal(err)
	}
	if member, ok := store.Get("alice-dev"); !ok || member.Role != "viewer" {
		t.Fatalf("member role update = %#v, found=%v", member, ok)
	}
	if err := store.RemoveLogin("alice-dev"); err != nil {
		t.Fatal(err)
	}
	if store.OwnsSite("alice-dev", "alice-site") {
		t.Fatal("removed member retained tenant site access")
	}
}

func TestAccountStorePersistsOnlyValidatedAssignments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-one"})
	if err != nil {
		t.Fatal(err)
	}
	if account.PasswordHash != "" || account.TOTPSecret != "" {
		t.Fatal("account response exposed authentication secrets")
	}
	if !store.OwnsSite("customer", "site-one") || store.OwnsSite("customer", "site-two") {
		t.Fatal("site assignment was not enforced")
	}
	if _, err := store.Create("over-limit", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"one", "two"}); err == nil {
		t.Fatal("starter plan accepted too many sites")
	}
	if _, err := store.Create("other", "another sufficiently long customer password", testTOTPSecret, "starter", []string{"site-one"}); err == nil || !strings.Contains(err.Error(), "already assigned") {
		t.Fatalf("duplicate site assignment error = %v", err)
	}
	reopened, err := OpenStore(path)
	if err != nil || !reopened.OwnsSite("customer", "site-one") {
		t.Fatal("persisted account state did not reopen cleanly")
	}
}

func TestAccountStoreReservesAdministratorIdentity(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("admin", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("default administrator identity was accepted: %v", err)
	}
	if err := store.SetAdministratorUsername("panel-owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("panel-owner", "another sufficiently long customer password", testTOTPSecret, "starter", nil); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("custom administrator identity was accepted: %v", err)
	}
}

func TestAccountStoreUsesDurableControlPlaneDatabase(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "control-plane.db")
	db, err := openTestDB(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if account, ok := reopened.Get("customer"); !ok || account.Username != "customer" {
		t.Fatalf("durable account = %#v, found = %v", account, ok)
	}
	if !reopened.OwnsSite("customer", "site-a") {
		t.Fatal("durable tenant ownership was not enforced")
	}
}

func TestAccountInvitationIsDurableExpiringAndSingleUse(t *testing.T) {
	db := openTestControlPlane(t)
	store, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	token, expires, err := store.CreateInvitation("invitee", "invitee@example.test", "starter", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 32 || !expires.After(time.Now()) {
		t.Fatalf("invitation token/expiry invalid: %q %v", token, expires)
	}
	reopened, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	invitation, ok, err := reopened.LookupInvitation(token)
	if err != nil || !ok || invitation.Username != "invitee" || invitation.Email != "invitee@example.test" {
		t.Fatalf("lookup invitation = %#v, %v, %v", invitation, ok, err)
	}
	replacement, _, err := reopened.CreateInvitation("invitee", "invitee@example.test", "starter", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.LookupInvitation(token); err != nil || ok {
		t.Fatalf("replaced invitation remains usable: %v, %v", ok, err)
	}
	if _, err := reopened.RedeemInvitation(replacement, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.LookupInvitation(replacement); err != nil || ok {
		t.Fatalf("redeemed invitation remains usable: %v, %v", ok, err)
	}
}

func TestAccountStoreListWithErrorReleasesInventoryRowsBeforeLoadingPayloads(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "control-plane.db")
	db, err := openTestDB(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	accounts, err := store.ListWithError()
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 || accounts[0].Username != "customer" {
		t.Fatalf("account inventory = %#v", accounts)
	}
}

func TestAccountStoreMutationsRefreshDurableOwnership(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "control-plane.db")
	db, err := openTestDB(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	second, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Create("other", "another sufficiently long customer password", testTOTPSecret, "starter", []string{"site-b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Update("customer", "starter", []string{"site-b"}); err == nil || !strings.Contains(err.Error(), "already assigned") {
		t.Fatalf("stale store bypassed durable ownership: %v", err)
	}
	if _, err := second.Create("third", "third sufficiently long customer password", testTOTPSecret, "starter", []string{"site-b"}); err == nil || !strings.Contains(err.Error(), "already assigned") {
		t.Fatalf("stale store created duplicate durable ownership: %v", err)
	}
}

func TestAccountStoreUpdatesPlanAndAssignmentsAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-one"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("other", "another sufficiently long customer password", testTOTPSecret, "starter", []string{"site-two"}); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Update("customer", "professional", []string{"site-one"})
	if err != nil || updated.Plan != "professional" || len(updated.Sites) != 1 {
		t.Fatalf("account update = %#v, err = %v", updated, err)
	}
	if _, err := store.Update("customer", "professional", []string{"site-two"}); err == nil || !strings.Contains(err.Error(), "already assigned") {
		t.Fatalf("expected duplicate ownership rejection, got %v", err)
	}
	account, ok := store.Get("customer")
	if !ok || account.Plan != "professional" || len(account.Sites) != 1 || account.Sites[0] != "site-one" {
		t.Fatalf("failed update changed persisted account: %#v", account)
	}
}

func TestAccountStoreRejectsDuplicateSiteOwnershipOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	data := `[
  {"username":"one","password_hash":"$2a$10$7EqJtq98hPqEX7fNZaFWoO5Z8k4Q4kXQ9rXv4bQfQv7xFfZpZq7uK","totp_secret":"GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ","plan":"starter","sites":["shared"],"created_at":"2026-01-01T00:00:00Z"},
  {"username":"two","password_hash":"$2a$10$7EqJtq98hPqEX7fNZaFWoO5Z8k4Q4kXQ9rXv4bQfQv7xFfZpZq7uK","totp_secret":"GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ","plan":"starter","sites":["shared"],"created_at":"2026-01-01T00:00:00Z"}
]`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(path); err == nil || !strings.Contains(err.Error(), "assigned to both") {
		t.Fatalf("duplicate ownership load error = %v", err)
	}
}

func TestAccountStoreEncryptsTOTPAndSupportsRegeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenStore(path, "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), testTOTPSecret) || !strings.Contains(string(data), "totp_encrypted") {
		t.Fatalf("account state did not encrypt TOTP secret: %s", data)
	}
	reopened, err := OpenStore(path, "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if account, ok := reopened.Get("customer"); !ok || account.TOTPSecret != testTOTPSecret {
		t.Fatal("encrypted TOTP secret did not decrypt")
	}
	account, replacement, err := reopened.ResetTOTP("customer")
	if err != nil || replacement == testTOTPSecret || account.TOTPSecret != "" {
		t.Fatalf("MFA regeneration = %#v, %q, %v", account, replacement, err)
	}
	if _, err := DecodeTOTPSecret(replacement); err != nil {
		t.Fatalf("replacement TOTP was invalid: %v", err)
	}
}

func TestResetTOTPRollsBackAllFieldsOnPersistFailure(t *testing.T) {
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "accounts.json"), "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	before, ok := store.Get("customer")
	if !ok {
		t.Fatal("created account missing")
	}
	breakAccountStatePath(t, filepath.Join(root, "accounts.json"))
	if _, _, err := store.ResetTOTP("customer"); err == nil {
		t.Fatal("expected TOTP persistence failure")
	}
	after, ok := store.Get("customer")
	if !ok || after.TOTPSecret != before.TOTPSecret || after.MFAEnrollmentRequired != before.MFAEnrollmentRequired || after.TOTPEncrypted != before.TOTPEncrypted {
		t.Fatalf("account after failed TOTP reset = %#v, want %#v", after, before)
	}
}

func TestCredentialAndLifecycleChangesRollBackSessionGenerationOnPersistFailure(t *testing.T) {
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "accounts.json"), "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	before, ok := store.Get("customer")
	if !ok {
		t.Fatal("created account missing")
	}
	breakAccountStatePath(t, filepath.Join(root, "accounts.json"))
	if _, _, err := store.GenerateRecoveryCodes("customer"); err == nil {
		t.Fatal("expected recovery-code persistence failure")
	}
	afterCodes, _ := store.Get("customer")
	if afterCodes.SessionGeneration != before.SessionGeneration || len(afterCodes.RecoveryCodeHashes) != len(before.RecoveryCodeHashes) {
		t.Fatalf("recovery-code failure changed account state: %#v, want %#v", afterCodes, before)
	}
	if _, err := store.SetSuspended("customer", true); err == nil {
		t.Fatal("expected suspension persistence failure")
	}
	afterSuspension, _ := store.Get("customer")
	if afterSuspension.SessionGeneration != before.SessionGeneration || afterSuspension.Suspended != before.Suspended {
		t.Fatalf("suspension failure changed account state: %#v, want %#v", afterSuspension, before)
	}
}

func TestEncryptedAccountStateRequiresKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenStore(path, "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(path); err == nil || !strings.Contains(err.Error(), "STEPANEL_ACCOUNT_KEY") {
		t.Fatalf("opening encrypted account state without key = %v", err)
	}
}

func TestRecoveryCodesAreOneTimeAndOnlyHashesPersist(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenStore(statePath, "account-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	account, codes, err := store.GenerateRecoveryCodes("customer")
	if err != nil || len(codes) != 10 {
		t.Fatalf("GenerateRecoveryCodes = %d codes, %v", len(codes), err)
	}
	if len(account.RecoveryCodeHashes) != 0 {
		t.Fatal("recovery-code hashes were returned to the caller")
	}
	if listed := store.List(); len(listed) != 1 || len(listed[0].RecoveryCodeHashes) != 0 {
		t.Fatal("recovery-code hashes were exposed by account listing")
	}
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), codes[0]) {
		t.Fatal("plaintext recovery code was persisted")
	}
	if ok, err := store.ConsumeRecoveryCode("customer", codes[0]); err != nil || !ok {
		t.Fatalf("first recovery-code use = %v, %v", ok, err)
	}
	if ok, err := store.ConsumeRecoveryCode("customer", codes[0]); err != nil || ok {
		t.Fatalf("replayed recovery code = %v, %v", ok, err)
	}
}

func TestCredentialRecoveryRotatesAllMFAMaterial(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "accounts.json"), "account-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	account, temporaryPassword, totpSecret, codes, err := store.RecoverCredentials("customer")
	if err != nil || len(temporaryPassword) < 20 || len(codes) != 10 || account.TOTPSecret != "" {
		t.Fatalf("credential recovery = %#v, %q, %q, %d codes, %v", account, temporaryPassword, totpSecret, len(codes), err)
	}
	if !account.PasswordResetRequired || !account.MFAEnrollmentRequired {
		t.Fatal("credential recovery did not set completion requirements")
	}
	if _, err := DecodeTOTPSecret(totpSecret); err != nil {
		t.Fatalf("recovered TOTP secret invalid: %v", err)
	}
	if updated, err := store.SetPassword("customer", "a new sufficiently long customer password"); err != nil || updated.PasswordResetRequired {
		t.Fatalf("password completion = %#v, %v", updated, err)
	}
	if updated, err := store.SetTOTP("customer", totpSecret); err != nil || updated.MFAEnrollmentRequired {
		t.Fatalf("MFA completion = %#v, %v", updated, err)
	}
}

func TestAccountLifecyclePersistsSuspensionAndLoginRemoval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-one"}); err != nil {
		t.Fatal(err)
	}
	account, err := store.SetSuspended("customer", true)
	if err != nil || !account.Suspended {
		t.Fatalf("suspend = %#v, %v", account, err)
	}
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if account, ok := reopened.Get("customer"); !ok || !account.Suspended {
		t.Fatal("suspension was not persisted")
	}
	if err := reopened.RemoveLogin("customer"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Get("customer"); ok {
		t.Fatal("removed customer login remained present")
	}
}

// openSharedAccountStores opens two stores on one control-plane database, as
// the panel and the job worker do, after creating two accounts.
func openSharedAccountStores(t *testing.T) (*sql.DB, *Store, *Store) {
	t.Helper()
	db, err := openTestDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	panel, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := panel.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := panel.Create("other", "another sufficiently long customer password", testTOTPSecret, "starter", []string{"site-b"}); err != nil {
		t.Fatal(err)
	}
	worker, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	return db, panel, worker
}

func TestStaleAccountStorePersistsOnlyItsOwnChange(t *testing.T) {
	db, panel, worker := openSharedAccountStores(t)
	if _, err := panel.Update("customer", "professional", []string{"site-a", "site-c"}); err != nil {
		t.Fatal(err)
	}
	// Simulate the worker mutating between its refresh and its write: its
	// cache still holds the old "customer" row.
	other := cachedAccount(t, worker, "other")
	other.Suspended = true
	worker.SetCachedAccount(other)
	err := worker.PersistCached()
	if err != nil {
		t.Fatalf("persist unrelated change from stale store: %v", err)
	}
	reopened, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	customer, _ := reopened.Get("customer")
	if customer.Plan != "professional" || len(customer.Sites) != 2 {
		t.Fatalf("stale store overwrote a concurrent account change: %#v", customer)
	}
	if owner, ok := reopened.OwnerOfSite("site-c"); !ok || owner != "customer" {
		t.Fatalf("site-c owner = %q, %v; want customer", owner, ok)
	}
	if updated, _ := reopened.Get("other"); !updated.Suspended {
		t.Fatal("stale store's own change was not persisted")
	}
}

func TestStaleAccountStoreConflictingChangeIsRejected(t *testing.T) {
	db, panel, worker := openSharedAccountStores(t)
	if _, err := panel.Update("customer", "professional", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	customer := cachedAccount(t, worker, "customer")
	customer.Plan = "enterprise"
	worker.SetCachedAccount(customer)
	err := worker.PersistCached()
	if !errors.Is(err, ErrStateConflict) {
		t.Fatalf("stale write error = %v, want account state conflict", err)
	}
	reopened, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := reopened.Get("customer"); got.Plan != "professional" {
		t.Fatalf("conflicting stale write replaced plan with %q", got.Plan)
	}
}

func TestStaleAccountStoreCannotClaimReassignedSite(t *testing.T) {
	_, panel, worker := openSharedAccountStores(t)
	if _, err := panel.Update("customer", "professional", []string{"site-a", "site-c"}); err != nil {
		t.Fatal(err)
	}
	other := cachedAccount(t, worker, "other")
	other.Plan = "professional"
	other.Sites = append(other.Sites, "site-c")
	worker.SetCachedAccount(other)
	err := worker.PersistCached()
	if !errors.Is(err, ErrStateConflict) {
		t.Fatalf("stale claim of an owned site error = %v, want conflict", err)
	}
}

func TestUpdateMemberAppliesSuspensionAndRoleTogether(t *testing.T) {
	db, err := openTestDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateMember("customer", "customer-dev", "a sufficiently long member password", testTOTPSecret, "developer"); err != nil {
		t.Fatal(err)
	}
	suspend, invalid := true, "superuser"
	if _, err := store.UpdateMember("customer-dev", &invalid, &suspend); err == nil {
		t.Fatal("invalid role was accepted")
	}
	if member, _ := store.Get("customer-dev"); member.Suspended || member.Role != "developer" {
		t.Fatalf("rejected update partially applied: suspended=%v role=%q", member.Suspended, member.Role)
	}
	viewer := "viewer"
	updated, err := store.UpdateMember("customer-dev", &viewer, &suspend)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	member, _ := reopened.Get("customer-dev")
	if !updated.Suspended || updated.Role != "viewer" || !member.Suspended || member.Role != "viewer" || member.SessionGeneration == 0 {
		t.Fatalf("combined update = %+v, durable = %+v", updated, member)
	}
	if _, err := store.UpdateMember("customer", &viewer, nil); err == nil {
		t.Fatal("tenant owner was updated as a member")
	}
}
