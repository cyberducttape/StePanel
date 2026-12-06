package stepanel

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	sessionstate "github.com/cyberducttape/StePanel/internal/session"
)

const testTOTPSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func TestAccountSuspensionPersistsAcrossProcessKill(t *testing.T) {
	if os.Getenv("STEPANEL_ACCOUNT_SUSPENSION_CHILD") == "1" {
		path := os.Getenv("STEPANEL_ACCOUNT_SUSPENSION_PATH")
		store, err := OpenAccountStore(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SetSuspended("customer", true); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		return
	}

	path := filepath.Join(t.TempDir(), "accounts.json")
	child := exec.Command(os.Args[0], "-test.run=TestAccountSuspensionPersistsAcrossProcessKill", "-test.v")
	child.Env = append(os.Environ(),
		"STEPANEL_ACCOUNT_SUSPENSION_CHILD=1",
		"STEPANEL_ACCOUNT_SUSPENSION_PATH="+path,
	)
	err := child.Run()
	if err == nil {
		t.Fatal("child process unexpectedly survived account suspension drill")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("child exit = %v, want SIGKILL", err)
	}
	status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("child exit = %v, want SIGKILL", err)
	}

	reopened, err := OpenAccountStore(path)
	if err != nil {
		t.Fatalf("reopen account state after process kill: %v", err)
	}
	account, ok := reopened.Get("customer")
	if !ok || !account.Suspended {
		t.Fatalf("reopened account = %#v, exists=%v; suspension was not durable", account, ok)
	}
	if account.SessionGeneration != 1 {
		t.Fatalf("session generation = %d, want 1 after suspension", account.SessionGeneration)
	}
}

func TestAccountStoreOwnerOfSiteAndGetSites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenAccountStore(path)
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
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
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
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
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
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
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
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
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

func TestCustomerRolesLimitBrowserScopes(t *testing.T) {
	if !roleAllowsCustomerScope("owner", "database:write") || !roleAllowsCustomerScope("manager", "backup:restore") {
		t.Fatal("owner and manager roles should retain tenant management access")
	}
	if !roleAllowsCustomerScope("developer", "site:deploy") || roleAllowsCustomerScope("developer", "database:write") {
		t.Fatal("developer role has an unsafe or missing scope")
	}
	if !roleAllowsCustomerScope("viewer", "site:read") || roleAllowsCustomerScope("viewer", "site:deploy") {
		t.Fatal("viewer role has an unsafe or missing scope")
	}
}

func TestMemberDashboardJobFilterUsesTenantAssignments(t *testing.T) {
	store := &AccountStore{accounts: map[string]HostingAccount{
		"alice":     {Username: "alice", TenantID: "alice", Role: "owner", Sites: []string{"alice-site"}},
		"alice-dev": {Username: "alice-dev", TenantID: "alice", Role: "developer"},
		"bob":       {Username: "bob", TenantID: "bob", Role: "owner", Sites: []string{"bob-site"}},
	}}
	jobs := []Job{{User: "alice-site"}, {User: "bob-site"}, {User: "unassigned"}}
	filtered := filterAccountJobs(jobs, store, "alice-dev")
	if len(filtered) != 1 || filtered[0].User != "alice-site" {
		t.Fatalf("member dashboard jobs = %#v, want only alice-site", filtered)
	}
}

func TestAccountStorePersistsOnlyValidatedAssignments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenAccountStore(path)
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
	reopened, err := OpenAccountStore(path)
	if err != nil || !reopened.OwnsSite("customer", "site-one") {
		t.Fatal("persisted account state did not reopen cleanly")
	}
}

func TestAccountStoreReservesAdministratorIdentity(t *testing.T) {
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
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
	db, err := openControlPlaneDB(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := OpenAccountStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenAccountStoreDB(db, "", "account-encryption-key")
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
	store, err := OpenAccountStoreDB(db, "", "account-encryption-key")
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
	reopened, err := OpenAccountStoreDB(db, "", "account-encryption-key")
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

func TestInvitationActivationSetsPasswordAndRequiresMFA(t *testing.T) {
	db := openTestControlPlane(t)
	store, err := OpenAccountStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := store.CreateInvitation("newcustomer", "newcustomer@example.test", "starter", "admin")
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Accounts: store, Config: Config{AuditLog: filepath.Join(t.TempDir(), "audit.jsonl")}}
	request := func() *httptest.ResponseRecorder {
		body := `{"token":"` + token + `","password":"a customer selected password long enough"}`
		recorder := httptest.NewRecorder()
		app.acceptAccountInvitation(recorder, httptest.NewRequest(http.MethodPost, "/api/account-invitations/activate", strings.NewReader(body)))
		return recorder
	}
	if response := request(); response.Code != http.StatusCreated {
		t.Fatalf("activation status=%d body=%s", response.Code, response.Body.String())
	}
	account, ok := store.Get("newcustomer")
	if !ok || account.PasswordResetRequired || !account.MFAEnrollmentRequired || account.TOTPSecret != "" {
		t.Fatalf("activated account does not require first-login MFA correctly: %#v, found=%v", account, ok)
	}
	if response := request(); response.Code != http.StatusGone {
		t.Fatalf("second activation status=%d body=%s, want 410", response.Code, response.Body.String())
	}
}

func TestAccountStoreListWithErrorReleasesInventoryRowsBeforeLoadingPayloads(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "control-plane.db")
	db, err := openControlPlaneDB(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := OpenAccountStoreDB(db, "", "account-encryption-key")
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
	db, err := openControlPlaneDB(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first, err := OpenAccountStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	second, err := OpenAccountStoreDB(db, "", "account-encryption-key")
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
	store, err := OpenAccountStore(path)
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
	if _, err := OpenAccountStore(path); err == nil || !strings.Contains(err.Error(), "assigned to both") {
		t.Fatalf("duplicate ownership load error = %v", err)
	}
}

func TestAccountStoreEncryptsTOTPAndSupportsRegeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenAccountStore(path, "account-encryption-key")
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
	reopened, err := OpenAccountStore(path, "account-encryption-key")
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
	if _, err := decodeTOTPSecret(replacement); err != nil {
		t.Fatalf("replacement TOTP was invalid: %v", err)
	}
}

func TestResetTOTPRollsBackAllFieldsOnPersistFailure(t *testing.T) {
	root := t.TempDir()
	store, err := OpenAccountStore(filepath.Join(root, "accounts.json"), "account-encryption-key")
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
	store.path = root // A directory cannot be atomically replaced as state.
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
	store, err := OpenAccountStore(filepath.Join(root, "accounts.json"), "account-encryption-key")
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
	store.path = root // A directory cannot be atomically replaced as state.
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
	store, err := OpenAccountStore(path, "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAccountStore(path); err == nil || !strings.Contains(err.Error(), "STEPANEL_ACCOUNT_KEY") {
		t.Fatalf("opening encrypted account state without key = %v", err)
	}
}

func TestRecoveryCodesAreOneTimeAndOnlyHashesPersist(t *testing.T) {
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"), "account-key")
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
	data, err := os.ReadFile(store.path)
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
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"), "account-key")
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
	if _, err := decodeTOTPSecret(totpSecret); err != nil {
		t.Fatalf("recovered TOTP secret invalid: %v", err)
	}
	if updated, err := store.SetPassword("customer", "a new sufficiently long customer password"); err != nil || updated.PasswordResetRequired {
		t.Fatalf("password completion = %#v, %v", updated, err)
	}
	if updated, err := store.SetTOTP("customer", totpSecret); err != nil || updated.MFAEnrollmentRequired {
		t.Fatalf("MFA completion = %#v, %v", updated, err)
	}
}

func TestCustomerLoginRequiresAccountTOTP(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	store, err := OpenAccountStore(t.TempDir() + "/accounts.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-one"}); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	secret, err := decodeTOTPSecret(testTOTPSecret)
	if err != nil {
		t.Fatal(err)
	}
	code := totpCode(secret, uint64(time.Now().Unix()/30))
	request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=customer&password=a+sufficiently+long+customer+password&totp="+code))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	auth.Login(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("customer login status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	sessionRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range response.Result().Cookies() {
		sessionRequest.AddCookie(cookie)
	}
	if !auth.validSession(sessionRequest) || auth.IsAdministrator(sessionRequest) || auth.UsernameForRequest(sessionRequest) != "customer" {
		t.Fatal("customer session was not scoped to the customer identity")
	}
	if _, err := store.SetSuspended("customer", true); err != nil {
		t.Fatal(err)
	}
	if auth.validSession(sessionRequest) {
		t.Fatal("existing customer session survived suspension")
	}
}

func TestCustomerTOTPRotationInvalidatesExistingSessionsWithoutRegistryWrite(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	secret, err := decodeTOTPSecret(testTOTPSecret)
	if err != nil {
		t.Fatal(err)
	}
	code := totpCode(secret, uint64(time.Now().Unix()/30))
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=customer&password=a+sufficiently+long+customer+password&totp="+code))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	auth.Login(response, login)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("customer login status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	sessionRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range response.Result().Cookies() {
		sessionRequest.AddCookie(cookie)
	}
	if !auth.validSession(sessionRequest) {
		t.Fatal("fresh customer session was invalid")
	}
	if _, _, err := store.ResetTOTP("customer"); err != nil {
		t.Fatal(err)
	}
	if auth.validSession(sessionRequest) {
		t.Fatal("session survived customer TOTP rotation")
	}
}

func TestAccountLifecyclePersistsSuspensionAndLoginRemoval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenAccountStore(path)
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
	reopened, err := OpenAccountStore(path)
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

func TestSuspendedCustomerCannotLogin(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	store, err := OpenAccountStore(t.TempDir() + "/accounts.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetSuspended("customer", true); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	secret, _ := decodeTOTPSecret(testTOTPSecret)
	code := totpCode(secret, uint64(time.Now().Unix()/30))
	request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=customer&password=a+sufficiently+long+customer+password&totp="+code))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	auth.Login(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("suspended login status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestSuspensionRevokesExistingCustomerSessions(t *testing.T) {
	expiry := time.Now().Add(time.Hour).Unix()
	registryState, err := sessionstate.Open(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := registryState.Add("customer-session", "customer", expiry); err != nil {
		t.Fatal(err)
	}
	if err := registryState.Add("admin-session", "admin", expiry); err != nil {
		t.Fatal(err)
	}
	registry := &sessionRegistry{inner: registryState}
	if err := registry.revokeUser("customer"); err != nil {
		t.Fatal(err)
	}
	if registry.valid("customer-session", "customer", expiry) {
		t.Fatal("customer session remained valid")
	}
	if !registry.valid("admin-session", "admin", expiry) {
		t.Fatal("unrelated session was revoked")
	}
}

// TestCustomerSessionsRevokeKeepsCallerButEndsOtherDevices exercises the
// self-service "log out of all other devices" endpoint through a real login
// flow (session cookies are HMAC-signed against the account's credential
// generation, so they cannot be hand-constructed). It must revoke a second,
// independently logged-in session while leaving the session making the
// request valid - the opposite of password/MFA change, which intentionally
// end every session including the caller's.
func TestCustomerSessionsRevokeKeepsCallerButEndsOtherDevices(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	a := &App{Config: Config{AuditLog: filepath.Join(t.TempDir(), "audit.log")}, Auth: auth, Accounts: store}

	secret, err := decodeTOTPSecret(testTOTPSecret)
	if err != nil {
		t.Fatal(err)
	}
	code := totpCode(secret, uint64(time.Now().Unix()/30))
	loginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=customer&password=a+sufficiently+long+customer+password&totp="+code))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResp := httptest.NewRecorder()
	a.Auth.Login(loginResp, loginReq)
	if loginResp.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d, want %d", loginResp.Code, http.StatusSeeOther)
	}
	currentDevice := loginResp.Result().Cookies()

	// A second device's session, seeded directly in the registry: a real TOTP
	// code cannot be reused for a second login within the same 30-second
	// window (replay protection), so a genuine second login race isn't
	// reproducible here. The registry entry is what customerSessionsRevoke
	// actually acts on, so this still exercises the real revocation path.
	expiry := time.Now().Add(time.Hour).Unix()
	if err := auth.sessions.inner.Add("other-device-session", "customer", expiry); err != nil {
		t.Fatal(err)
	}

	withSession := func(method, path string, cookies []*http.Cookie) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		for _, cookie := range cookies {
			r.AddCookie(cookie)
			if cookie.Name == "stepanel_csrf" {
				r.Header.Set("X-CSRF-Token", cookie.Value)
			}
		}
		return r
	}

	w := httptest.NewRecorder()
	a.customerSessionsRevoke(w, withSession(http.MethodPost, "/api/account/sessions/revoke", currentDevice))
	if w.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d %s", w.Code, w.Body.String())
	}

	if auth.sessions.valid("other-device-session", "customer", expiry) {
		t.Fatal("the other device's session should have been revoked")
	}
	if !a.Auth.validSession(withSession(http.MethodGet, "/", currentDevice)) {
		t.Fatal("the caller's own session should still be valid")
	}
}

// TestAdminSessionsRevokeEndsAllCustomerSessions exercises the administrator
// force-logout endpoint (/api/accounts/{username}/sessions/revoke), which -
// unlike the self-service version - has no "current session" of the target
// to preserve, so it must end every session for that customer.
func TestAdminSessionsRevokeEndsAllCustomerSessions(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	a := &App{Config: Config{AuditLog: filepath.Join(t.TempDir(), "audit.log")}, Auth: auth, Accounts: store}

	secret, err := decodeTOTPSecret(testTOTPSecret)
	if err != nil {
		t.Fatal(err)
	}
	code := totpCode(secret, uint64(time.Now().Unix()/30))
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=customer&password=a+sufficiently+long+customer+password&totp="+code))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	a.Auth.Login(loginResponse, login)
	if loginResponse.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d, want %d", loginResponse.Code, http.StatusSeeOther)
	}
	customerCookies := loginResponse.Result().Cookies()

	adminRequest := httptest.NewRequest(http.MethodPost, "/api/accounts/customer/sessions/revoke", nil)
	adminRequest = adminRequest.WithContext(context.WithValue(adminRequest.Context(), apiTokenUsernameKey{}, "admin"))
	adminRequest.AddCookie(&http.Cookie{Name: "stepanel_csrf", Value: "test-csrf-token"})
	adminRequest.Header.Set("X-CSRF-Token", "test-csrf-token")
	w := httptest.NewRecorder()
	a.accounts(w, adminRequest)
	if w.Code != http.StatusNoContent {
		t.Fatalf("admin session revocation status = %d %s", w.Code, w.Body.String())
	}

	sessionRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range customerCookies {
		sessionRequest.AddCookie(cookie)
	}
	if a.Auth.validSession(sessionRequest) {
		t.Fatal("customer session should have been revoked by the administrator action")
	}
}

func TestSessionRevocationRestoresMemoryOnPersistenceFailure(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour).Unix()
	registryState := sessionstate.New(blocked + "/sessions.json")
	registryState.Entries = map[string]sessionstate.Entry{
		"customer-session": {Username: "customer", Expiry: expiry},
		"admin-session":    {Username: "admin", Expiry: expiry},
	}
	registry := &sessionRegistry{inner: registryState}
	if err := registry.revokeUser("customer"); err == nil {
		t.Fatal("expected session persistence failure")
	}
	if !registry.valid("customer-session", "customer", expiry) {
		t.Fatal("failed user revocation was not rolled back in memory")
	}
	if err := registry.revoke("customer-session"); err == nil {
		t.Fatal("expected single-session persistence failure")
	}
	if !registry.valid("customer-session", "customer", expiry) {
		t.Fatal("failed single-session revocation was not rolled back in memory")
	}
}

// openSharedAccountStores opens two stores on one control-plane database, as
// the panel and the job worker do, after creating two accounts.
func openSharedAccountStores(t *testing.T) (*AccountStore, *AccountStore) {
	t.Helper()
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	panel, err := OpenAccountStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := panel.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := panel.Create("other", "another sufficiently long customer password", testTOTPSecret, "starter", []string{"site-b"}); err != nil {
		t.Fatal(err)
	}
	worker, err := OpenAccountStoreDB(db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	return panel, worker
}

func TestStaleAccountStorePersistsOnlyItsOwnChange(t *testing.T) {
	panel, worker := openSharedAccountStores(t)
	if _, err := panel.Update("customer", "professional", []string{"site-a", "site-c"}); err != nil {
		t.Fatal(err)
	}
	// Simulate the worker mutating between its refresh and its write: its
	// cache still holds the old "customer" row.
	worker.mu.Lock()
	other := worker.accounts["other"]
	other.Suspended = true
	worker.accounts["other"] = other
	err := worker.persistLocked()
	worker.mu.Unlock()
	if err != nil {
		t.Fatalf("persist unrelated change from stale store: %v", err)
	}
	reopened, err := OpenAccountStoreDB(panel.db, "", "account-encryption-key")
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
	panel, worker := openSharedAccountStores(t)
	if _, err := panel.Update("customer", "professional", []string{"site-a"}); err != nil {
		t.Fatal(err)
	}
	worker.mu.Lock()
	customer := worker.accounts["customer"]
	customer.Plan = "enterprise"
	worker.accounts["customer"] = customer
	err := worker.persistLocked()
	worker.mu.Unlock()
	if !errors.Is(err, errAccountStateConflict) {
		t.Fatalf("stale write error = %v, want account state conflict", err)
	}
	reopened, err := OpenAccountStoreDB(panel.db, "", "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := reopened.Get("customer"); got.Plan != "professional" {
		t.Fatalf("conflicting stale write replaced plan with %q", got.Plan)
	}
}

func TestStaleAccountStoreCannotClaimReassignedSite(t *testing.T) {
	panel, worker := openSharedAccountStores(t)
	if _, err := panel.Update("customer", "professional", []string{"site-a", "site-c"}); err != nil {
		t.Fatal(err)
	}
	worker.mu.Lock()
	other := worker.accounts["other"]
	other.Plan = "professional"
	other.Sites = append(other.Sites, "site-c")
	worker.accounts["other"] = other
	err := worker.persistLocked()
	worker.mu.Unlock()
	if !errors.Is(err, errAccountStateConflict) {
		t.Fatalf("stale claim of an owned site error = %v, want conflict", err)
	}
}

func TestUpdateMemberAppliesSuspensionAndRoleTogether(t *testing.T) {
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := OpenAccountStoreDB(db, "", "account-encryption-key")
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
	reopened, err := OpenAccountStoreDB(db, "", "account-encryption-key")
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
