package stepanel

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	authpolicy "github.com/cyberducttape/StePanel/internal/auth"
	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

func TestLoginPageUsesCSPCompatibleAssets(t *testing.T) {
	page := loginPage("", false)
	if strings.Contains(page, "<style") || strings.Contains(page, "onclick=") {
		t.Fatal("login page contains inline style or script")
	}

	login := loginPage("", true)
	for _, want := range []string{
		"Authenticator or recovery code (if set up)",
		"leave this blank for your first sign-in",
		"one unused recovery code",
		`maxlength="128"`,
	} {
		if !strings.Contains(login, want) {
			t.Errorf("MFA login form missing %q", want)
		}
	}
	if strings.Contains(login, `pattern="[0-9]{6}"`) {
		t.Fatal("MFA login form rejects nonnumeric recovery codes")
	}
	for _, asset := range []string{"web/static/login.css", "web/static/login.js"} {
		if _, err := webAssets.ReadFile(asset); err != nil {
			t.Fatalf("login asset %s is not embedded: %v", asset, err)
		}
	}
}

func TestRecoveredCustomerMustCompleteSecuritySetupBeforeMutations(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("k", 32))

	dir := t.TempDir()
	accounts, err := OpenAccountStore(filepath.Join(dir, "accounts.json"), "account-encryption-key-123456789012")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("alice", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, temporaryPassword, totpSecret, _, err := accounts.RecoverCredentials("alice"); err != nil {
		t.Fatal(err)
	} else {
		recovered, ok := accounts.Get("alice")
		if !ok || bcrypt.CompareHashAndPassword([]byte(recovered.PasswordHash), []byte(temporaryPassword)) != nil {
			t.Fatal("temporary credential was not persisted")
		}
		auth, err := NewAuth(true)
		if err != nil {
			t.Fatal(err)
		}
		auth.Accounts = accounts
		auth.AuditLog = filepath.Join(dir, "audit.jsonl")
		tokenDB, err := openControlPlaneDB(filepath.Join(dir, "control-plane.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer tokenDB.Close()
		tokens := &apiTokenStore{DB: tokenDB}
		_, token, err := tokens.CreateScoped("alice", "old automation", nil, []string{"site:read"}, customerAPIScopes)
		if err != nil {
			t.Fatal(err)
		}
		auth.apiTokens = tokens

		newSession := func() []*http.Cookie {
			account, ok := accounts.Get("alice")
			if !ok {
				t.Fatal("customer account was unavailable")
			}
			expires := time.Now().Add(time.Hour).Unix()
			sessionID, err := randomSecret()
			if err != nil {
				t.Fatal(err)
			}
			if err := auth.sessions.add(sessionID, "alice", expires); err != nil {
				t.Fatal(err)
			}
			payload := strings.Join([]string{"alice", strconv.FormatInt(expires, 10), sessionID, auth.credentialFingerprintFor("alice", account.PasswordHash)}, "|")
			value := base64.RawURLEncoding.EncodeToString([]byte(payload + "|" + auth.sign(payload)))
			return []*http.Cookie{{Name: "stepanel_session", Value: value}}
		}
		cookies := newSession()
		serve := func(method, path, bearer string, session []*http.Cookie) (*httptest.ResponseRecorder, bool) {
			request := httptest.NewRequest(method, path, nil)
			if bearer != "" {
				request.Header.Set("Authorization", "Bearer "+bearer)
			}
			for _, cookie := range session {
				request.AddCookie(cookie)
			}
			called := false
			response := httptest.NewRecorder()
			auth.Require(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(response, request)
			return response, called
		}

		if response, called := serve(http.MethodGet, "/api/sites", "", cookies); response.Code != http.StatusNoContent || !called {
			t.Fatalf("read during credential setup = %d, called=%t: %s", response.Code, called, response.Body.String())
		}
		if response, called := serve(http.MethodPost, "/api/sites", "", cookies); response.Code != http.StatusForbidden || called || !strings.Contains(response.Body.String(), "Complete the required account security setup") {
			t.Fatalf("write during credential setup = %d, called=%t: %s", response.Code, called, response.Body.String())
		}
		if response, called := serve(http.MethodGet, "/api/sites", token, nil); response.Code != http.StatusForbidden || called {
			t.Fatalf("API token bypassed credential setup = %d, called=%t: %s", response.Code, called, response.Body.String())
		}
		for _, path := range []string{`/api/account/password`, `/api/account/recovery-codes`, `/api/account/mfa/setup`, `/api/account/mfa`, `/api/account/sessions/revoke`} {
			if response, called := serve(http.MethodPost, path, "", cookies); response.Code != http.StatusNoContent || !called {
				t.Fatalf("credential setup request %s = %d, called=%t: %s", path, response.Code, called, response.Body.String())
			}
		}
		if response, called := serve(http.MethodPut, "/api/account/password", "", cookies); response.Code != http.StatusForbidden || called {
			t.Fatalf("non-POST password request bypassed setup gate = %d, called=%t: %s", response.Code, called, response.Body.String())
		}

		const newPassword = "a newly chosen customer password"
		if _, err := accounts.SetPassword("alice", newPassword); err != nil {
			t.Fatal(err)
		}
		if _, err := accounts.SetTOTP("alice", totpSecret); err != nil {
			t.Fatal(err)
		}
		cookies = newSession()
		if response, called := serve(http.MethodPost, "/api/sites", "", cookies); response.Code != http.StatusNoContent || !called {
			t.Fatalf("write after credential setup = %d, called=%t: %s", response.Code, called, response.Body.String())
		}
	}
}

func TestRecoveryActionAllowedThrottlesPerActorAfterFiveAttempts(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if !auth.RecoveryActionAllowed("admin") {
			t.Fatalf("attempt %d unexpectedly throttled", i+1)
		}
	}
	if auth.RecoveryActionAllowed("admin") {
		t.Fatal("sixth account-recovery action in the window should be throttled")
	}
	if !auth.RecoveryActionAllowed("other-admin") {
		t.Fatal("a distinct actor should not share the throttled actor's window")
	}
}

func TestAuthRequiresSessionSecret(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	if _, err := NewAuth(true); err == nil {
		t.Fatal("expected missing session secret to fail")
	}
}

func TestStartupAuthenticationFailsClosedWithoutCredentials(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	t.Setenv("STEPANEL_ENV", "production")
	if _, err := NewAuthForConfig(Config{Production: true, Listen: "127.0.0.1:8080"}); err == nil || !strings.Contains(err.Error(), "production authentication requires") {
		t.Fatalf("production startup auth = %v; want missing-credentials failure", err)
	}
	if _, err := NewAuth(true); err == nil {
		t.Fatal("public auth constructor accepted missing credentials outside explicit development mode")
	}
}

func TestProductionHTTPServiceStartupRejectsMissingCredentials(t *testing.T) {
	if os.Getenv("STEPANEL_TEST_PRODUCTION_AUTH_CHILD") == "1" {
		Main()
		t.Fatal("production HTTP service startup continued without administrator credentials")
	}
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	command := exec.Command(os.Args[0], "-test.run=^TestProductionHTTPServiceStartupRejectsMissingCredentials$")
	command.Env = append(os.Environ(), "STEPANEL_TEST_PRODUCTION_AUTH_CHILD=1")
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "production authentication requires administrator credentials") {
		t.Fatalf("production service startup output = %q, error = %v; want fail-closed auth error", output, err)
	}
}

func TestDisabledAuthenticationRequiresExplicitLoopbackDevelopment(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	t.Setenv("STEPANEL_ENV", "")
	if _, err := NewAuthForConfig(Config{Listen: "127.0.0.1:8080"}); err == nil || !strings.Contains(err.Error(), "STEPANEL_ENV=development") {
		t.Fatalf("implicit development auth = %v; want explicit development mode", err)
	}
	t.Setenv("STEPANEL_ENV", "development")
	t.Setenv("STEPANEL_LISTEN", "0.0.0.0:8080")
	if _, err := NewAuth(true); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("public NewAuth constructor accepted non-loopback unauthenticated mode: %v", err)
	}
	if _, err := NewAuthForConfig(Config{Listen: "0.0.0.0:8080"}); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback auth-disabled startup = %v; want loopback failure", err)
	}
	t.Setenv("STEPANEL_LISTEN", "127.0.0.1:8080")
	if _, err := NewAuth(true); err != nil {
		t.Fatalf("explicit development loopback NewAuth rejected: %v", err)
	}
	auth, err := NewAuthForConfig(Config{Listen: "127.0.0.1:8080"})
	if err != nil || auth.Enabled {
		t.Fatalf("explicit loopback development auth = %#v, %v; want auth disabled", auth, err)
	}
}

func TestLoopbackDevelopmentUsesSyntheticAdministratorIdentity(t *testing.T) {
	auth := Auth{Username: "admin", Enabled: false}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	if username := auth.UsernameForRequest(r); username != "" || auth.IsAdministrator(r) {
		t.Fatalf("development request without opt-in gained admin identity %q", username)
	}
	auth.DevelopmentAdmin = true
	if username := auth.UsernameForRequest(r); username != "admin" {
		t.Fatalf("development username = %q, want synthetic administrator", username)
	}
	if !auth.IsAdministrator(r) {
		t.Fatal("loopback development request was not treated as administrator")
	}
	if actor := auth.AuditActor(r); actor != "development-admin" {
		t.Fatalf("development audit actor = %q, want development-admin", actor)
	}
	tokenRequest := r.WithContext(context.WithValue(r.Context(), apiTokenUsernameKey{}, "alice"))
	if username := auth.UsernameForRequest(tokenRequest); username != "alice" {
		t.Fatalf("explicit request principal = %q, want alice", username)
	}
	if auth.IsAdministrator(tokenRequest) {
		t.Fatal("explicit tenant principal was promoted to development administrator")
	}
	if actor := auth.AuditActor(tokenRequest); actor != "alice" {
		t.Fatalf("explicit tenant audit actor = %q, want alice", actor)
	}
}

func TestDevelopmentAdminRequiresExplicitLoopbackOptIn(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "development")
	t.Setenv("STEPANEL_DEVELOPMENT_ADMIN", "1")
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "")
	auth, err := NewAuthForConfig(Config{Listen: "127.0.0.1:8080"})
	if err != nil || !auth.DevelopmentAdmin {
		t.Fatalf("loopback development-admin opt-in = %#v, %v", auth, err)
	}
	if _, err := NewAuthForConfig(Config{Listen: "0.0.0.0:8080"}); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("development-admin opt-in accepted a public listener: %v", err)
	}
	t.Setenv("STEPANEL_DEVELOPMENT_ADMIN", "maybe")
	if _, err := NewAuthForConfig(Config{Listen: "127.0.0.1:8080"}); err == nil || !strings.Contains(err.Error(), "must be 0 or 1") {
		t.Fatalf("invalid development-admin setting was accepted: %v", err)
	}
}

func TestHashPassword(t *testing.T) {
	hash, err := hashPassword("hosting-grade-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("hosting-grade-password")); err != nil {
		t.Fatalf("generated hash did not verify: %v", err)
	}
}

func TestAuthRejectsInvalidPasswordHash(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "not-a-bcrypt-hash")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	if _, err := NewAuth(true); err == nil {
		t.Fatal("invalid bcrypt hash was accepted")
	}
}

func TestAuthRejectsOversizedLogin(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	body := "username=admin&password=" + strings.Repeat("x", 65<<10)
	request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	auth.Login(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("login status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestAuthSessionAndCSRF(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/login", strings.NewReader("username=admin&password=correct+horse+battery+staple"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	auth.Login(response, request)
	if response.Code != 303 {
		t.Fatalf("login status = %d", response.Code)
	}
	cookies := response.Result().Cookies()
	if len(cookies) < 2 {
		t.Fatal("expected session and csrf cookies")
	}
	sessionRequest := httptest.NewRequest("GET", "/", nil)
	for _, cookie := range cookies {
		sessionRequest.AddCookie(cookie)
	}
	if !auth.validSession(sessionRequest) {
		t.Fatal("expected valid session")
	}
	csrfRequest := httptest.NewRequest("POST", "/api/change", strings.NewReader("csrf="+cookies[1].Value))
	csrfRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range cookies {
		csrfRequest.AddCookie(cookie)
	}
	if !auth.CSRF(csrfRequest) {
		t.Fatal("expected valid csrf token")
	}
}

func TestCustomerCanSignInWithOneTimeRecoveryCode(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("a", 32))

	root := t.TempDir()
	accounts, err := OpenAccountStore(filepath.Join(root, "accounts.json"), "account-encryption-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, codes, err := accounts.GenerateRecoveryCodes("customer"); err != nil {
		t.Fatal(err)
	} else {
		auth, err := NewAuth(true)
		if err != nil {
			t.Fatal(err)
		}
		auth.Accounts = accounts
		auth.AuditLog = filepath.Join(root, "audit.jsonl")
		signIn := func(code string) *httptest.ResponseRecorder {
			form := url.Values{
				"username": {"customer"},
				"password": {"a sufficiently long customer password"},
				"totp":     {code},
			}
			request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response := httptest.NewRecorder()
			auth.Login(response, request)
			return response
		}
		if response := signIn(codes[0]); response.Code != http.StatusSeeOther {
			t.Fatalf("recovery-code login status = %d, want %d: %s", response.Code, http.StatusSeeOther, response.Body.String())
		}
		if response := signIn(codes[0]); response.Code != http.StatusUnauthorized {
			t.Fatalf("replayed recovery-code login status = %d, want %d", response.Code, http.StatusUnauthorized)
		}
	}
}

func TestRequireReportsSessionStoreFailureAsUnavailable(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE sessions (id TEXT PRIMARY KEY, username TEXT NOT NULL, expiry INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := auth.ConfigureSessionStoreDB(db, ""); err != nil {
		t.Fatal(err)
	}
	const sessionID = "durable-session"
	expiry := time.Now().Add(time.Hour).Unix()
	if err := auth.sessions.add(sessionID, "admin", expiry); err != nil {
		t.Fatal(err)
	}
	unsigned := strings.Join([]string{"admin", strconv.FormatInt(expiry, 10), sessionID, auth.credentialFingerprintFor("admin", auth.PasswordHash)}, "|")
	value := base64.RawURLEncoding.EncodeToString([]byte(unsigned + "|" + auth.sign(unsigned)))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/jobs", nil)
	request.AddCookie(&http.Cookie{Name: "stepanel_session", Value: value})
	called := false
	response := httptest.NewRecorder()
	auth.Require(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || called || !strings.Contains(response.Body.String(), "session validation is unavailable") {
		t.Fatalf("unavailable session store response = %d, called=%t, body=%q; want 503 without entering the handler", response.Code, called, response.Body.String())
	}
}

func TestAuthClientIPUsesTrustedProxyPolicyForLoginThrottling(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	auth.TrustedProxies, err = authpolicy.ParseTrustedProxyCIDRs("127.0.0.1/32, ::1/128")
	if err != nil {
		t.Fatal(err)
	}
	login := func(peer, xff string) int {
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=wrong"))
		req.RemoteAddr = peer
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-For", xff)
		response := httptest.NewRecorder()
		auth.Login(response, req)
		return response.Code
	}
	for attempt := 0; attempt < 5; attempt++ {
		if got := login("127.0.0.1:8080", "198.51.100.10"); got != http.StatusUnauthorized {
			t.Fatalf("trusted-proxy attempt %d status = %d, want %d", attempt+1, got, http.StatusUnauthorized)
		}
	}
	if got := login("127.0.0.1:8080", "198.51.100.10"); got != http.StatusTooManyRequests {
		t.Fatalf("sixth trusted-proxy attempt status = %d, want %d", got, http.StatusTooManyRequests)
	}
	if got := login("127.0.0.1:8080", "198.51.100.11"); got != http.StatusUnauthorized {
		t.Fatalf("different forwarded client status = %d, want %d", got, http.StatusUnauthorized)
	}
	if got := login("203.0.113.9:8080", "198.51.100.10"); got != http.StatusUnauthorized {
		t.Fatalf("untrusted forwarded client status = %d, want %d", got, http.StatusUnauthorized)
	}
	ipv6 := httptest.NewRequest(http.MethodGet, "/", nil)
	ipv6.RemoteAddr = "[::1]:8080"
	ipv6.Header.Set("X-Forwarded-For", "2001:db8::10, ::1")
	if got := auth.ClientIP(ipv6); got != "2001:db8::10" {
		t.Fatalf("IPv6 trusted proxy client IP = %q, want 2001:db8::10", got)
	}
}

// csrfTestSession logs in and returns the issued cookies and CSRF token.
func csrfTestSession(t *testing.T) (Auth, []*http.Cookie, string) {
	t.Helper()
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.ConfigureSessionStore(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=correct+horse+battery+staple"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	auth.Login(response, login)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d", response.Code)
	}
	cookies := response.Result().Cookies()
	token := ""
	for _, cookie := range cookies {
		if cookie.Name == "stepanel_csrf" {
			token = cookie.Value
		}
	}
	if token == "" {
		t.Fatal("login did not issue a CSRF token")
	}
	return auth, cookies, token
}

func TestLoginCookieSecureAttributesMatchConfiguredTransport(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(strconv.FormatBool(secure), func(t *testing.T) {
			t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
			t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
			t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
			t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
			auth, err := NewAuth(secure)
			if err != nil {
				t.Fatal(err)
			}
			if err := auth.ConfigureSessionStore(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
				t.Fatal(err)
			}
			login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=correct+horse+battery+staple"))
			login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response := httptest.NewRecorder()
			auth.Login(response, login)
			if response.Code != http.StatusSeeOther {
				t.Fatalf("login status = %d", response.Code)
			}
			seen := map[string]bool{}
			for _, cookie := range response.Result().Cookies() {
				if cookie.Name == "stepanel_session" || cookie.Name == "stepanel_csrf" {
					seen[cookie.Name] = true
					if cookie.Secure != secure {
						t.Errorf("%s Secure = %t, want %t", cookie.Name, cookie.Secure, secure)
					}
				}
			}
			if !seen["stepanel_session"] || !seen["stepanel_csrf"] {
				t.Fatalf("login omitted session or CSRF cookie: %#v", seen)
			}
		})
	}
}

func TestCSRFMultipartRequiresHeaderWithoutParsingBody(t *testing.T) {
	auth, cookies, token := csrfTestSession(t)
	req := httptest.NewRequest(http.MethodPost, "/api/upload", strings.NewReader("csrf="+token))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=test")
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	if auth.CSRF(req) {
		t.Fatal("multipart body token should not be parsed for CSRF validation")
	}
	req.Header.Set("X-CSRF-Token", token)
	if !auth.CSRF(req) {
		t.Fatal("multipart header token should validate")
	}
}

func TestCSRFRejectsTokenNotBoundToSession(t *testing.T) {
	auth, cookies, token := csrfTestSession(t)
	session := func(csrfCookie *http.Cookie, value string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/mutate", strings.NewReader("csrf="+value))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, cookie := range cookies {
			if cookie.Name != "stepanel_csrf" {
				req.AddCookie(cookie)
			}
		}
		if csrfCookie != nil {
			req.AddCookie(csrfCookie)
		}
		return req
	}
	// A sibling subdomain can plant a cookie for the parent domain and submit
	// a matching form field; that pair must not satisfy CSRF.
	if auth.CSRF(session(&http.Cookie{Name: "stepanel_csrf", Value: "planted"}, "planted")) {
		t.Fatal("a planted double-submit cookie satisfied CSRF")
	}
	if auth.CSRF(session(&http.Cookie{Name: "stepanel_csrf", Value: ""}, "")) {
		t.Fatal("an empty CSRF cookie and field satisfied CSRF")
	}
	if !auth.CSRF(session(nil, token)) {
		t.Fatal("the session-bound token was rejected")
	}
	noSession := httptest.NewRequest(http.MethodPost, "/api/mutate", nil)
	noSession.AddCookie(&http.Cookie{Name: "stepanel_csrf", Value: token})
	noSession.Header.Set("X-CSRF-Token", token)
	if auth.CSRF(noSession) {
		t.Fatal("a CSRF token was accepted without its session")
	}
}

func TestRequireReissuesUnboundCSRFCookie(t *testing.T) {
	auth, cookies, token := csrfTestSession(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range cookies {
		if cookie.Name != "stepanel_csrf" {
			req.AddCookie(cookie)
		}
	}
	req.AddCookie(&http.Cookie{Name: "stepanel_csrf", Value: "random-pre-upgrade-token"})
	response := httptest.NewRecorder()
	auth.Require(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(response, req)
	reissued := ""
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "stepanel_csrf" {
			reissued = cookie.Value
		}
	}
	if reissued != token {
		t.Fatalf("Require reissued CSRF cookie %q, want the session-bound token", reissued)
	}
}

func TestCSRFUsesAuthenticatedAPITokenContext(t *testing.T) {
	auth := Auth{Enabled: true, apiTokens: &apiTokenStore{}, apiTokenLimiter: newAPITokenRateLimiter()}
	request := httptest.NewRequest(http.MethodPost, "/api/mutate", nil)
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "admin"))
	if !auth.CSRF(request) {
		t.Fatal("CSRF rejected an API request already authenticated by Require")
	}
}

func TestLogoutRevokesPersistedSession(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.ConfigureSessionStore(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=correct+horse+battery+staple"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	auth.Login(loginResponse, login)
	cookies := loginResponse.Result().Cookies()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	if !auth.validSession(request) {
		t.Fatal("new session is invalid")
	}
	logout := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader("csrf="+cookies[1].Value))
	logout.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range cookies {
		logout.AddCookie(cookie)
	}
	auth.Logout(httptest.NewRecorder(), logout)
	if auth.validSession(request) {
		t.Fatal("logged-out session remained valid")
	}
}

// A browser ignores a Secure Set-Cookie sent over plain HTTP, so logout
// must clear the cookies with the same Secure attribute login set them with.
func TestLogoutClearsCookiesWithLoginSecureAttribute(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	for _, secure := range []bool{false, true} {
		auth, err := NewAuth(true)
		if err != nil {
			t.Fatal(err)
		}
		auth.SecureCookies = secure
		login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=correct+horse+battery+staple"))
		login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		loginResponse := httptest.NewRecorder()
		auth.Login(loginResponse, login)
		cookies := loginResponse.Result().Cookies()
		var csrf string
		for _, cookie := range cookies {
			if cookie.Name == "stepanel_csrf" {
				csrf = cookie.Value
			}
		}
		logout := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader("csrf="+csrf))
		logout.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, cookie := range cookies {
			logout.AddCookie(cookie)
		}
		logoutResponse := httptest.NewRecorder()
		auth.Logout(logoutResponse, logout)
		cleared := map[string]bool{}
		for _, cookie := range logoutResponse.Result().Cookies() {
			if cookie.MaxAge >= 0 {
				continue
			}
			cleared[cookie.Name] = true
			if cookie.Secure != secure {
				t.Fatalf("SecureCookies=%v: logout cleared %s with Secure=%v", secure, cookie.Name, cookie.Secure)
			}
		}
		if !cleared["stepanel_session"] || !cleared["stepanel_csrf"] {
			t.Fatalf("SecureCookies=%v: logout did not clear both cookies: %v", secure, cleared)
		}
	}
}

func TestPasswordRotationInvalidatesSession(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=correct+horse+battery+staple"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	auth.Login(response, login)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range response.Result().Cookies() {
		request.AddCookie(cookie)
	}
	if !auth.validSession(request) {
		t.Fatal("new session is invalid")
	}
	auth.PasswordHash = "$2a$10$rotated-password-hash-invalidates-existing-session"
	if auth.validSession(request) {
		t.Fatal("session survived password rotation")
	}
}

func TestTOTPValidationRejectsReplay(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1234567890, 0)
	code := totpCode([]byte("12345678901234567890"), uint64(now.Unix()/30))
	if !auth.consumeTOTP(code, now) {
		t.Fatal("valid TOTP was rejected")
	}
	if auth.consumeTOTP(code, now) {
		t.Fatal("replayed TOTP was accepted")
	}
}

func TestTOTPReplayPersistsAcrossAuthInstances(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.ConfigureTOTPReplayDB(db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1234567890, 0)
	code := totpCode([]byte("12345678901234567890"), uint64(now.Unix()/30))
	if !first.consumeTOTP(code, now) {
		t.Fatal("valid TOTP was rejected")
	}
	second, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.ConfigureTOTPReplayDB(db); err != nil {
		t.Fatal(err)
	}
	if second.consumeTOTP(code, now) {
		t.Fatal("TOTP replay survived a new Auth instance")
	}
}

func TestTOTPReplayDatabaseFirstUseAndInvalidCounter(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.ConfigureTOTPReplayDB(db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_234_567_890, 0)
	code := totpCode([]byte("12345678901234567890"), uint64(now.Unix()/30))
	if !auth.consumeTOTP(code, now) {
		t.Fatal("first database-backed TOTP was rejected")
	}
	if auth.consumeTOTP(code, now) {
		t.Fatal("database-backed TOTP replay was accepted")
	}
	if _, err := db.Exec(`UPDATE totp_replay SET last_counter=-1 WHERE username=?`, auth.Username); err != nil {
		t.Fatal(err)
	}
	nextCode := totpCode([]byte("12345678901234567890"), uint64(now.Unix()/30+1))
	if auth.consumeTOTP(nextCode, now.Add(30*time.Second)) {
		t.Fatal("invalid negative replay counter was accepted as fresh state")
	}
}

func TestTOTPReplayDatabaseConcurrentFirstUse(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Unix(1_234_567_890, 0)
	code := totpCode([]byte("12345678901234567890"), uint64(now.Unix()/30))
	auths := make([]Auth, 2)
	for i := range auths {
		auths[i], err = NewAuth(true)
		if err != nil {
			t.Fatal(err)
		}
		if err := auths[i].ConfigureTOTPReplayDB(db); err != nil {
			t.Fatal(err)
		}
	}
	results := make(chan bool, len(auths))
	for i := range auths {
		go func(auth Auth) { results <- auth.consumeTOTP(code, now) }(auths[i])
	}
	accepted := 0
	for range auths {
		if <-results {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("concurrent first-use accepted %d times, want exactly once", accepted)
	}
}

func TestTOTPReplayDatabaseAcceptsNextCounterAfterPreviousWindow(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.ConfigureTOTPReplayDB(db); err != nil {
		t.Fatal(err)
	}
	window := int64(1_234_567_890 / 30)
	previousTime := time.Unix(window*30+29, 0)
	previousCode := totpCode([]byte("12345678901234567890"), uint64(window))
	if !auth.consumeTOTP(previousCode, previousTime) {
		t.Fatal("valid previous-window TOTP was rejected")
	}
	currentTime := time.Unix((window+1)*30, 0)
	currentCode := totpCode([]byte("12345678901234567890"), uint64(window+1))
	if !auth.consumeTOTP(currentCode, currentTime) {
		t.Fatal("new adjacent-window TOTP was rejected")
	}
}

func TestAuthRejectsInvalidTOTPSecret(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "not-base32")
	if _, err := NewAuth(true); err == nil {
		t.Fatal("invalid TOTP secret was accepted")
	}
}

func TestAuthenticatedMutationFailsClosedWhenAuditIsUnavailable(t *testing.T) {
	resetAuditHealthAfter(t)
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=correct+horse+battery+staple"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	auth.Login(loginResponse, login)
	var session *http.Cookie
	for _, cookie := range loginResponse.Result().Cookies() {
		if cookie.Name == "stepanel_session" {
			session = cookie
		}
	}
	if session == nil {
		t.Fatal("login did not issue a session")
	}
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	auth.AuditLog = filepath.Join(blocked, "audit.jsonl")
	request := httptest.NewRequest(http.MethodPost, "/api/change", nil)
	request.AddCookie(session)
	called := false
	handler := auth.Require(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || called {
		t.Fatalf("status = %d, handler called = %v", response.Code, called)
	}
}

// TestLoginSuccessDoesNotLaunderFailuresAgainstOtherAccounts is the
// regression test for the shared-IP reset bug: authenticating to one's own
// account must not clear failed guesses made against a different account,
// nor the client-wide abuse history.
func TestLoginSuccessDoesNotLaunderFailuresAgainstOtherAccounts(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	login := func(username, password string) int {
		form := "username=" + username + "&password=" + password
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form))
		req.RemoteAddr = "192.0.2.50:4444"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		auth.Login(response, req)
		return response.Code
	}
	for attempt := 0; attempt < loginAccountAttemptLimit; attempt++ {
		if got := login("victim", "guess"); got != http.StatusUnauthorized {
			t.Fatalf("victim guess %d status = %d, want %d", attempt+1, got, http.StatusUnauthorized)
		}
		if got := login("admin", "correct+horse+battery+staple"); got != http.StatusSeeOther {
			t.Fatalf("own-account login %d status = %d, want %d", attempt+1, got, http.StatusSeeOther)
		}
	}
	if got := login("victim", "guess"); got != http.StatusTooManyRequests {
		t.Fatalf("victim guess after interleaved successes status = %d, want %d", got, http.StatusTooManyRequests)
	}
	if got := login("VICTIM", "guess"); got != http.StatusTooManyRequests {
		t.Fatalf("case-varied victim guess status = %d, want %d", got, http.StatusTooManyRequests)
	}
}

func TestLoginClientWideBucketSurvivesSuccessfulLogin(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	login := func(username, password string) int {
		form := "username=" + username + "&password=" + password
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form))
		req.RemoteAddr = "192.0.2.51:4444"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		auth.Login(response, req)
		return response.Code
	}
	// Spread guesses across usernames so no account bucket fills, while
	// interleaving successful logins that previously reset the IP bucket.
	for attempt := 0; attempt < loginClientAttemptLimit; attempt++ {
		if got := login("user"+strconv.Itoa(attempt), "guess"); got != http.StatusUnauthorized {
			t.Fatalf("spray guess %d status = %d, want %d", attempt+1, got, http.StatusUnauthorized)
		}
		if attempt < loginClientAttemptLimit-1 {
			if got := login("admin", "correct+horse+battery+staple"); got != http.StatusSeeOther {
				t.Fatalf("own-account login %d status = %d, want %d", attempt+1, got, http.StatusSeeOther)
			}
		}
	}
	if got := login("another", "guess"); got != http.StatusTooManyRequests {
		t.Fatalf("spray guess past client-wide limit status = %d, want %d", got, http.StatusTooManyRequests)
	}
}

func TestLoginPageEscapesMessage(t *testing.T) {
	page := loginPage(`<script>alert(1)</script>`, false)
	if strings.Contains(page, "<script>alert(1)") {
		t.Fatal("login page rendered message without HTML escaping")
	}
}

// Another process committing a write while a login consumes its TOTP code
// (the worker restarting, for example) must not refuse the login. Reading
// the replay counter in a transaction and then writing it made SQLite fail
// the write upgrade immediately once the other commit invalidated the read
// snapshot; the single conditional write waits for the lock instead.
func TestTOTPReplayConsumptionSurvivesAConcurrentWriter(t *testing.T) {
	t.Setenv("STEPANEL_ADMIN_PASSWORD", "correct horse battery staple")
	t.Setenv("STEPANEL_ADMIN_PASSWORD_HASH", "")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	path := filepath.Join(t.TempDir(), "control-plane.db")
	db, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	other, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	auth, err := NewAuth(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.ConfigureTOTPReplayDB(db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_234_567_890, 0)
	// An earlier login gives the account a stored counter to read.
	if !auth.consumeTOTP(totpCode([]byte("12345678901234567890"), uint64(now.Unix()/30-1)), now) {
		t.Fatal("earlier login was rejected")
	}
	ctx := context.Background()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO totp_replay (username, last_counter, updated_at) VALUES ('someone-else', 1, unixepoch())`); err != nil {
		t.Fatal(err)
	}
	accepted := make(chan bool, 1)
	go func() {
		accepted <- auth.consumeTOTP(totpCode([]byte("12345678901234567890"), uint64(now.Unix()/30)), now)
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-accepted:
		if !ok {
			t.Fatal("a valid TOTP was refused because another process committed meanwhile")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("TOTP consumption did not finish")
	}
}

func TestIsAdministratorActorAcceptsDevelopmentPrincipalOnlyInLoopbackPreview(t *testing.T) {
	preview := Auth{Username: "admin", DevelopmentAdmin: true}
	for actor, want := range map[string]bool{"admin": true, developmentAdminActor: true, "alice": false, "": false, "auth-disabled": false} {
		if got := preview.IsAdministratorActor(actor); got != want {
			t.Errorf("preview IsAdministratorActor(%q) = %v, want %v", actor, got, want)
		}
	}
	for name, auth := range map[string]Auth{
		"authenticated":         {Username: "admin", Enabled: true, DevelopmentAdmin: true},
		"no development opt-in": {Username: "admin"},
	} {
		if auth.IsAdministratorActor(developmentAdminActor) {
			t.Errorf("%s panel treats %q as administrator", name, developmentAdminActor)
		}
		if !auth.IsAdministratorActor("admin") {
			t.Errorf("%s panel rejects the configured administrator", name)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	if actor := preview.AuditActor(r); !preview.IsAdministratorActor(actor) {
		t.Fatalf("preview audit actor %q is not recognized as the administrator", actor)
	}
}

// The installer proves the panel route works by fetching /login and looking
// for two markers. If the page drifts from them, every install would report
// its working route as broken.
func TestLoginPageCarriesInstallerProbeMarkers(t *testing.T) {
	script, err := os.ReadFile("deploy/lib/install-first-login.sh")
	if err != nil {
		t.Fatal(err)
	}
	markers := regexp.MustCompile(`grep -Fq '([^']+)' "\$response_file"`).FindAllSubmatch(script, -1)
	if len(markers) < 2 {
		t.Fatalf("install-first-login.sh probe markers not found (got %d)", len(markers))
	}
	for _, totp := range []bool{true, false} {
		page := loginPage("", totp)
		for _, marker := range markers {
			if !strings.Contains(page, string(marker[1])) {
				t.Errorf("login page (totp=%v) lacks installer probe marker %q", totp, marker[1])
			}
		}
	}
}
