package stepanel

import (
	"context"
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
	store := newMemoryAccountStore(map[string]HostingAccount{
		"alice":     {Username: "alice", TenantID: "alice", Role: "owner", Sites: []string{"alice-site"}},
		"alice-dev": {Username: "alice-dev", TenantID: "alice", Role: "developer"},
		"bob":       {Username: "bob", TenantID: "bob", Role: "owner", Sites: []string{"bob-site"}},
	})
	jobs := []Job{{User: "alice-site"}, {User: "bob-site"}, {User: "unassigned"}}
	filtered := filterAccountJobs(jobs, store, "alice-dev")
	if len(filtered) != 1 || filtered[0].User != "alice-site" {
		t.Fatalf("member dashboard jobs = %#v, want only alice-site", filtered)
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
