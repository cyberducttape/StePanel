package stepanel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestCustomerPasswordChangeRequiresCurrentCredentials(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_AUDIT_KEY", "abcdef0123456789abcdef0123456789")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	dir := t.TempDir()
	store, err := OpenAccountStore(filepath.Join(dir, "accounts.json"), "account-encryption-key-123456789012")
	if err != nil {
		t.Fatal(err)
	}
	const oldPassword = "a sufficiently long customer password"
	if _, err := store.Create("alice", oldPassword, testTOTPSecret, "professional", nil); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	a := &App{Auth: auth, Accounts: store, Config: Config{AuditLog: filepath.Join(dir, "audit.jsonl")}}
	secret, _ := decodeTOTPSecret(testTOTPSecret)
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=alice&password=a+sufficiently+long+customer+password&totp="+totpCode(secret, uint64(time.Now().Unix()/30))))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	auth.Login(loginResponse, login)
	if loginResponse.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d: %s", loginResponse.Code, loginResponse.Body.String())
	}
	cookies := loginResponse.Result().Cookies()
	csrf := csrfCookie(cookies)
	postPassword := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/account/password", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		auth.Require(http.HandlerFunc(a.customerPassword)).ServeHTTP(w, r)
		return w
	}
	newPassword := "another sufficiently long password"
	if got := postPassword(`{"password":"` + newPassword + `"}`); got.Code != http.StatusForbidden {
		t.Fatalf("session-only password change status = %d, want 403: %s", got.Code, got.Body.String())
	}
	currentCode := totpCode(secret, uint64(time.Now().Unix()/30)+1)
	body, _ := json.Marshal(map[string]string{"current_password": oldPassword, "current_totp": currentCode, "password": newPassword})
	if got := postPassword(string(body)); got.Code != http.StatusNoContent {
		t.Fatalf("reauthenticated password change status = %d: %s", got.Code, got.Body.String())
	}
	account, ok := store.Get("alice")
	if !ok || bcrypt.CompareHashAndPassword([]byte(account.PasswordHash), []byte(newPassword)) != nil {
		t.Fatal("reauthenticated password change was not persisted")
	}
}

func TestCustomerCanRegenerateRecoveryCodesWithFreshCredentials(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_AUDIT_KEY", "abcdef0123456789abcdef0123456789")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	dir := t.TempDir()
	store, err := OpenAccountStore(filepath.Join(dir, "accounts.json"), "account-encryption-key-123456789012")
	if err != nil {
		t.Fatal(err)
	}
	const password = "a sufficiently long customer password"
	if _, err := store.Create("alice", password, testTOTPSecret, "professional", nil); err != nil {
		t.Fatal(err)
	}
	_, oldCodes, err := store.GenerateRecoveryCodes("alice")
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	a := &App{Auth: auth, Accounts: store, Config: Config{AuditLog: filepath.Join(dir, "audit.jsonl")}}
	secret, _ := decodeTOTPSecret(testTOTPSecret)
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=alice&password=a+sufficiently+long+customer+password&totp="+totpCode(secret, uint64(time.Now().Unix()/30))))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	auth.Login(loginResponse, login)
	if loginResponse.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d: %s", loginResponse.Code, loginResponse.Body.String())
	}
	cookies := loginResponse.Result().Cookies()
	body, _ := json.Marshal(map[string]string{
		"current_password": password,
		"current_totp":     totpCode(secret, uint64(time.Now().Unix()/30)+1),
	})
	request := httptest.NewRequest(http.MethodPost, "/api/account/recovery-codes", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", csrfCookie(cookies))
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	auth.Require(http.HandlerFunc(a.customerRecoveryCodes)).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("recovery code generation status = %d: %s", response.Code, response.Body.String())
	}
	if response.Header().Get("Cache-Control") != "no-store, private" {
		t.Fatalf("Cache-Control = %q, want no-store, private", response.Header().Get("Cache-Control"))
	}
	var result struct {
		Codes []string `json:"recovery_codes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Codes) != 10 {
		t.Fatalf("generated %d codes, want 10", len(result.Codes))
	}
	if ok, err := store.ConsumeRecoveryCode("alice", oldCodes[0]); err != nil || ok {
		t.Fatalf("old recovery code still worked: ok=%v err=%v", ok, err)
	}
	if ok, err := store.ConsumeRecoveryCode("alice", result.Codes[0]); err != nil || !ok {
		t.Fatalf("new recovery code failed: ok=%v err=%v", ok, err)
	}
	if ok, err := store.ConsumeRecoveryCode("alice", result.Codes[0]); err != nil || ok {
		t.Fatalf("new recovery code was reusable: ok=%v err=%v", ok, err)
	}
}

func TestNewCustomerCompletesPasswordAndMFASetupWithoutAdminTOTPSeed(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_AUDIT_KEY", "abcdef0123456789abcdef0123456789")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	dir := t.TempDir()
	store, err := OpenAccountStore(filepath.Join(dir, "accounts.json"), "account-encryption-key-123456789012")
	if err != nil {
		t.Fatal(err)
	}
	const temporaryPassword = "a sufficiently long temporary password"
	if _, err := store.Create("alice", temporaryPassword, "", "starter", nil); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	a := &App{Auth: auth, Accounts: store, Config: Config{AuditLog: filepath.Join(dir, "audit.jsonl")}}
	login := func(password, code string) []*http.Cookie {
		form := "username=alice&password=" + url.QueryEscape(password)
		if code != "" {
			form += "&totp=" + url.QueryEscape(code)
		}
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		auth.Login(w, r)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("customer login status = %d: %s", w.Code, w.Body.String())
		}
		return w.Result().Cookies()
	}
	cookies := login(temporaryPassword, "")
	blocked := httptest.NewRequest(http.MethodPost, "/api/sites", nil)
	for _, cookie := range cookies {
		blocked.AddCookie(cookie)
	}
	blockedResponse := httptest.NewRecorder()
	auth.Require(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })).ServeHTTP(blockedResponse, blocked)
	if blockedResponse.Code != http.StatusForbidden {
		t.Fatalf("site mutation before first-login security setup status = %d", blockedResponse.Code)
	}
	passwordBody, _ := json.Marshal(map[string]string{"current_password": temporaryPassword, "password": "a customer-selected permanent password"})
	passwordRequest := httptest.NewRequest(http.MethodPost, "/api/account/password", strings.NewReader(string(passwordBody)))
	passwordRequest.Header.Set("Content-Type", "application/json")
	passwordRequest.Header.Set("X-CSRF-Token", csrfCookie(cookies))
	for _, cookie := range cookies {
		passwordRequest.AddCookie(cookie)
	}
	passwordResponse := httptest.NewRecorder()
	auth.Require(http.HandlerFunc(a.customerPassword)).ServeHTTP(passwordResponse, passwordRequest)
	if passwordResponse.Code != http.StatusNoContent {
		t.Fatalf("temporary password replacement status = %d: %s", passwordResponse.Code, passwordResponse.Body.String())
	}
	const permanentPassword = "a customer-selected permanent password"
	cookies = login(permanentPassword, "")
	setupRequest := httptest.NewRequest(http.MethodPost, "/api/account/mfa/setup", strings.NewReader(`{}`))
	setupRequest.Header.Set("Content-Type", "application/json")
	setupRequest.Header.Set("X-CSRF-Token", csrfCookie(cookies))
	for _, cookie := range cookies {
		setupRequest.AddCookie(cookie)
	}
	setupResponse := httptest.NewRecorder()
	auth.Require(http.HandlerFunc(a.customerMFASetup)).ServeHTTP(setupResponse, setupRequest)
	if setupResponse.Code != http.StatusOK {
		t.Fatalf("self-service MFA setup status = %d: %s", setupResponse.Code, setupResponse.Body.String())
	}
	var enrollment struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(setupResponse.Body.Bytes(), &enrollment); err != nil {
		t.Fatal(err)
	}
	secret, err := decodeTOTPSecret(enrollment.Secret)
	if err != nil {
		t.Fatalf("setup secret is invalid: %v", err)
	}
	enrollBody, _ := json.Marshal(map[string]string{
		"current_password": permanentPassword,
		"totp_secret":      enrollment.Secret,
		"code":             totpCode(secret, uint64(time.Now().Unix()/30)),
	})
	enrollRequest := httptest.NewRequest(http.MethodPost, "/api/account/mfa", strings.NewReader(string(enrollBody)))
	enrollRequest.Header.Set("Content-Type", "application/json")
	enrollRequest.Header.Set("X-CSRF-Token", csrfCookie(cookies))
	for _, cookie := range cookies {
		enrollRequest.AddCookie(cookie)
	}
	enrollResponse := httptest.NewRecorder()
	auth.Require(http.HandlerFunc(a.customerMFA)).ServeHTTP(enrollResponse, enrollRequest)
	if enrollResponse.Code != http.StatusNoContent {
		t.Fatalf("self-service MFA enrollment status = %d: %s", enrollResponse.Code, enrollResponse.Body.String())
	}
	account, ok := store.Get("alice")
	if !ok || account.PasswordResetRequired || account.MFAEnrollmentRequired || !account.MFAConfigured {
		t.Fatalf("first-login security setup did not complete: %+v", account)
	}
}

func TestPlanUsageMetricsUsesOneInventorySnapshotAndMarksStaleData(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "dbctl")
	counter := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n[ \"$1\" = inventory ] || exit 2\necho call >> '" + counter + "'\nprintf 'first_db\\tfirst\\tuser1\\t1024\\tutf8mb4\\nsecond_db\\tsecond\\tuser2\\t2048\\tutf8mb4\\n'\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	a := &App{Config: Config{DBCtl: helper}}
	account := HostingAccount{Username: "tenant", Plan: "starter", Sites: []string{"first", "second"}}
	metrics, err := a.planUsageMetrics(context.Background(), account)
	if err != nil {
		t.Fatalf("planUsageMetrics() error = %v", err)
	}
	if metrics.DatabasesUsed != 2 || metrics.DatabaseInventoryStale {
		t.Fatalf("fresh usage metrics = %+v, want two current databases", metrics)
	}

	a.databaseInventoryMu.Lock()
	a.databaseInventoryAt = time.Now().Add(-overviewInventoryMaxAge - time.Second)
	a.databaseInventoryAttemptAt = time.Now()
	a.databaseInventoryRefreshErr = "database inventory refresh failed; showing the last successful snapshot"
	a.databaseInventoryMu.Unlock()
	metrics, err = a.planUsageMetrics(context.Background(), account)
	if err != nil {
		t.Fatalf("stale planUsageMetrics() error = %v", err)
	}
	if metrics.DatabasesUsed != 2 || !metrics.DatabaseInventoryStale || metrics.DatabaseInventoryUpdatedAt == nil {
		t.Fatalf("stale usage metrics = %+v, want marked last-known count and timestamp", metrics)
	}
	calls, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(calls), "call"); got != 1 {
		t.Fatalf("database inventory helper calls = %d, want exactly one for both sites", got)
	}
}

func TestPlanUsageMetricsDoesNotReportZeroWhenInventoryFails(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "dbctl")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n[ \"$1\" = inventory ] || exit 2\necho inventory offline >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	a := &App{Config: Config{DBCtl: helper}}
	_, err := a.planUsageMetrics(context.Background(), HostingAccount{
		Username: "tenant", Plan: "starter", Sites: []string{"customer-site"},
	})
	if err == nil || !strings.Contains(err.Error(), "database inventory unavailable") {
		t.Fatalf("planUsageMetrics() error = %v, want unavailable inventory error", err)
	}
}

func TestCustomerMFAEnrollmentGeneratesQRCodeAndVerifiesBeforeSaving(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_AUDIT_KEY", "abcdef0123456789abcdef0123456789")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	dir := t.TempDir()
	store, err := OpenAccountStore(filepath.Join(dir, "accounts.json"), "account-encryption-key-123456789012")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", testTOTPSecret, "professional", nil); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	a := &App{Auth: auth, Accounts: store, Config: Config{AuditLog: filepath.Join(dir, "audit.jsonl")}}

	key, err := decodeTOTPSecret(testTOTPSecret)
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=alice&password=a+sufficiently+long+customer+password&totp="+totpCode(key, uint64(time.Now().Unix()/30))))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	auth.Login(loginResponse, login)
	if loginResponse.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d: %s", loginResponse.Code, loginResponse.Body.String())
	}
	cookies := loginResponse.Result().Cookies()
	csrf := csrfCookie(cookies)

	request := httptest.NewRequest(http.MethodPost, "/api/account/mfa/setup", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", csrf)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	auth.Require(http.HandlerFunc(a.customerMFASetup)).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("setup status = %d: %s", response.Code, response.Body.String())
	}
	var enrollment struct {
		Secret    string `json:"secret"`
		URI       string `json:"otpauth_uri"`
		QRDataURL string `json:"qr_data_url"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &enrollment); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeTOTPSecret(enrollment.Secret); err != nil {
		t.Fatalf("generated secret is invalid: %v", err)
	}
	if !strings.Contains(enrollment.URI, "otpauth://totp/") || !strings.Contains(enrollment.URI, "issuer=StePanel") {
		t.Fatalf("invalid authenticator URI: %q", enrollment.URI)
	}
	encoded, ok := strings.CutPrefix(enrollment.QRDataURL, "data:image/png;base64,")
	if !ok {
		t.Fatalf("QR response has invalid data URL: %q", enrollment.QRDataURL[:min(len(enrollment.QRDataURL), 40)])
	}
	png, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(png) < 8 || string(png[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("invalid QR PNG: %v", err)
	}
	if response.Header().Get("Cache-Control") != "no-store, private" {
		t.Fatalf("setup cache policy = %q", response.Header().Get("Cache-Control"))
	}

	postEnrollment := func(code, currentCode, currentPassword string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"current_password": currentPassword, "current_totp": currentCode, "totp_secret": enrollment.Secret, "code": code})
		r := httptest.NewRequest(http.MethodPost, "/api/account/mfa", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		auth.Require(http.HandlerFunc(a.customerMFA)).ServeHTTP(w, r)
		return w
	}
	newKey, _ := decodeTOTPSecret(enrollment.Secret)
	validCode := totpCode(newKey, uint64(time.Now().Unix()/30))
	if got := postEnrollment(validCode, "", ""); got.Code != http.StatusForbidden {
		t.Fatalf("MFA replacement without current credentials status = %d, want 403: %s", got.Code, got.Body.String())
	}
	currentCode := totpCode(key, uint64(time.Now().Unix()/30)+1)
	if got := postEnrollment(validCode, currentCode, "incorrect current password"); got.Code != http.StatusForbidden {
		t.Fatalf("MFA replacement with an incorrect current password status = %d, want 403: %s", got.Code, got.Body.String())
	}
	if saved, _ := store.Get("alice"); saved.TOTPSecret != testTOTPSecret {
		t.Fatal("failed reauthentication changed the stored authenticator")
	}
	if got := postEnrollment(validCode, currentCode, "a sufficiently long customer password"); got.Code != http.StatusNoContent {
		t.Fatalf("valid enrollment code status = %d: %s", got.Code, got.Body.String())
	}
	if saved, _ := store.Get("alice"); saved.TOTPSecret == testTOTPSecret {
		t.Fatal("verified authenticator secret was not saved")
	}
}

func TestAccountMeIsTenantScopedAndDoesNotExposeCredentials(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", testTOTPSecret, "professional", []string{"alice-site"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("bob", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"bob-site"}); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	dbctl := filepath.Join(t.TempDir(), "dbctl")
	if err := os.WriteFile(dbctl, []byte("#!/bin/sh\n[ \"$1\" = inventory ] && exit 0\nexit 2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	a := &App{Auth: auth, Accounts: store, Config: Config{WebRoot: t.TempDir(), DBCtl: dbctl}}

	secret, err := decodeTOTPSecret(testTOTPSecret)
	if err != nil {
		t.Fatal(err)
	}
	code := totpCode(secret, uint64(time.Now().Unix()/30))
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=alice&password=a+sufficiently+long+customer+password&totp="+code))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	auth.Login(loginResponse, login)
	if loginResponse.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d", loginResponse.Code)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/account/me", nil)
	for _, cookie := range loginResponse.Result().Cookies() {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	a.accountMe(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("account status = %d: %s", response.Code, response.Body.String())
	}
	var view CustomerAccountView
	if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Username != "alice" || len(view.Sites) != 1 || view.Sites[0] != "alice-site" {
		t.Fatalf("unexpected customer view: %#v", view)
	}
	if view.Plan != "professional" || view.SiteLimit != 5 {
		t.Fatalf("unexpected plan data: %#v", view)
	}
	if strings.Contains(response.Body.String(), "password_hash") || strings.Contains(response.Body.String(), "totp_secret") {
		t.Fatalf("account response exposed credential fields: %s", response.Body.String())
	}

	apiRequest := httptest.NewRequest(http.MethodGet, "/api/account/me", nil).WithContext(withAPIUser("alice"))
	apiResponse := httptest.NewRecorder()
	a.accountMe(apiResponse, apiRequest)
	if apiResponse.Code != http.StatusForbidden {
		t.Fatalf("API token account view = %d, want 403", apiResponse.Code)
	}
}

func TestAdminAccountInventoryDoesNotExposeCredentialMaterial(t *testing.T) {
	store := &AccountStore{accounts: map[string]HostingAccount{
		"alice": {Username: "alice", PasswordHash: "bcrypt-hash", TOTPSecret: testTOTPSecret, RecoveryCodeHashes: []string{"hashed-code"}, Plan: "starter"},
	}}
	a := &App{Auth: Auth{Username: "admin"}, Accounts: store}
	w := httptest.NewRecorder()
	a.accounts(w, httptest.NewRequest(http.MethodGet, "/api/accounts", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("account inventory status = %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, secret := range []string{"password_hash", "totp_secret", "recovery_code_hashes", testTOTPSecret, "bcrypt-hash"} {
		if strings.Contains(body, secret) {
			t.Fatalf("account inventory exposed %q: %s", secret, body)
		}
	}
	if !strings.Contains(body, `"mfa_enabled":true`) {
		t.Fatalf("account inventory omitted MFA status: %s", body)
	}
	if !strings.Contains(body, `"databases_used":0`) || !strings.Contains(body, `"sites_used":0`) {
		t.Fatalf("account inventory omitted batched usage metrics: %s", body)
	}
}

func TestAdminAccountInventoryBatchesDatabaseUsageAcrossTenants(t *testing.T) {
	root := t.TempDir()
	helper := filepath.Join(root, "dbctl")
	counter := filepath.Join(root, "calls")
	var output strings.Builder
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&output, "db%d\tsite%d\tuser%d\t1024\tutf8mb4\n", i, i, i)
	}
	script := "#!/bin/sh\n[ \"$1\" = inventory ] || exit 2\necho call >> '" + counter + "'\nprintf '%b' '" + output.String() + "'\n"
	if err := os.WriteFile(helper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	accounts := make(map[string]HostingAccount)
	for i := 0; i < 10; i++ {
		username := fmt.Sprintf("tenant%d", i)
		accounts[username] = HostingAccount{Username: username, Plan: "professional", Sites: []string{fmt.Sprintf("site%d", i)}}
	}
	app := &App{Accounts: &AccountStore{accounts: accounts}, Config: Config{DBCtl: helper}}
	response := app.adminAccountInventory(context.Background(), func() []HostingAccount {
		result := make([]HostingAccount, 0, len(accounts))
		for _, account := range accounts {
			result = append(result, account)
		}
		return result
	}())
	if len(response) != 10 {
		t.Fatalf("account inventory returned %d tenants, want 10", len(response))
	}
	for _, account := range response {
		if account.Usage == nil || account.Usage.DatabasesUsed != 1 || account.UsageError != "" {
			t.Fatalf("usage for %s = %+v, error %q", account.Username, account.Usage, account.UsageError)
		}
	}
	if calls, _ := os.ReadFile(counter); strings.Count(string(calls), "call") != 1 {
		t.Fatalf("batched account inventory invoked the database helper %d times, want once", strings.Count(string(calls), "call"))
	}
}

func withAPIUser(username string) context.Context {
	return context.WithValue(context.Background(), apiTokenUsernameKey{}, username)
}

func TestCustomerLogoutIsAuditedAsTheCustomer(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("l", 32))
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", testTOTPSecret, "professional", []string{"alice-site"}); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.Accounts = store
	auth.AuditLog = filepath.Join(t.TempDir(), "audit.jsonl")
	if err := auth.ConfigureSessionStore(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
		t.Fatal(err)
	}
	secret, err := decodeTOTPSecret(testTOTPSecret)
	if err != nil {
		t.Fatal(err)
	}
	code := totpCode(secret, uint64(time.Now().Unix()/30))
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=alice&password=a+sufficiently+long+customer+password&totp="+code))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	auth.Login(loginResponse, login)
	if loginResponse.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d", loginResponse.Code)
	}
	cookies := loginResponse.Result().Cookies()
	logout := sessionRequest(http.MethodPost, cookies)
	logout.Header.Set("X-CSRF-Token", csrfCookie(cookies))
	if got := serveLogout(t, auth, logout).Code; got != http.StatusSeeOther {
		t.Fatalf("logout status = %d", got)
	}
	events, err := os.ReadFile(auth.AuditLog)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(string(events)), "\n") {
		var event AuditEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Action == "auth.logout" {
			found = true
			if event.Actor != "alice" {
				t.Fatalf("logout audited as %q, want alice", event.Actor)
			}
		}
	}
	if !found {
		t.Fatal("logout was not audited")
	}
}

func TestAccountSuspendRejectsMalformedJSON(t *testing.T) {
	auth, cookies := newCSRFTestAuth(t)
	a := &App{Auth: auth, Config: Config{AuditLog: auth.AuditLog}}
	request := httptest.NewRequest(http.MethodPost, "/api/admin/accounts/suspend", strings.NewReader("{not json"))
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	request.Header.Set("X-CSRF-Token", csrfCookie(cookies))
	response := httptest.NewRecorder()
	a.accountSuspend(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("malformed suspension status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}
