package stepanel

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	authpolicy "github.com/cyberducttape/StePanel/internal/auth"
	"github.com/cyberducttape/StePanel/internal/oauth"
	"github.com/cyberducttape/StePanel/internal/sqliteutil"
)

const agentTestHost = "panel.stepanel.test"

type agentTestEnv struct {
	t       *testing.T
	app     *App
	mux     http.Handler
	cookies []*http.Cookie
	csrf    string
}

func newAgentTestEnv(t *testing.T) *agentTestEnv {
	t.Helper()
	auth, cookies, csrf := csrfTestSession(t)
	db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	auth.apiTokens = &apiTokenStore{DB: db}
	auth.AuditLog = filepath.Join(t.TempDir(), "audit.jsonl")
	app := &App{Config: Config{MCPEnabled: true, PanelHostname: agentTestHost, AuditLog: auth.AuditLog}, Auth: auth, APITokens: auth.apiTokens, Metrics: NewMetrics()}
	mux := app.registerRoutes(fstest.MapFS{})
	// Tool calls reach the panel API through apiMux; a stand-in route shows
	// what identity the in-process request carried.
	api := http.NewServeMux()
	api.Handle("/api/sites/overview", auth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"user": auth.UsernameForRequest(r), "sites": []string{"site-one"}})
	})))
	app.apiMux = api
	return &agentTestEnv{t: t, app: app, mux: mux, cookies: cookies, csrf: csrf}
}

func (e *agentTestEnv) do(request *http.Request, withSession bool) *httptest.ResponseRecorder {
	if withSession {
		for _, cookie := range e.cookies {
			request.AddCookie(cookie)
		}
	}
	response := httptest.NewRecorder()
	e.mux.ServeHTTP(response, request)
	return response
}

func (e *agentTestEnv) register(redirect string) string {
	e.t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"Test Agent","redirect_uris":["`+redirect+`"],"token_endpoint_auth_method":"none"}`))
	response := e.do(request, false)
	if response.Code != http.StatusCreated {
		e.t.Fatalf("register = %d %s", response.Code, response.Body)
	}
	var client struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &client); err != nil || !strings.HasPrefix(client.ClientID, "dyn_") {
		e.t.Fatalf("registration response %s", response.Body)
	}
	return client.ClientID
}

func pkcePair(seed string) (verifier, challenge string) {
	verifier = strings.Repeat(seed, 43/len(seed)+1)[:43]
	digest := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(digest[:])
}

func authorizeValues(clientID, redirect, challenge, scope string) url.Values {
	return url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "state": {"state-123"},
		"scope": {scope}, "resource": {"https://" + agentTestHost + "/mcp"},
	}
}

func TestAgentAuthorizationCheapValidation(t *testing.T) {
	valid := authorizeValues(claudeCodeClientID, "http://localhost:7778/callback", "challenge", "stepanel:read")
	_, challenge := pkcePair("valid-")
	valid.Set("code_challenge", challenge)
	if err := validateAgentAuthorizationParameters(valid, "https://panel.stepanel.test/mcp"); err != nil {
		t.Fatalf("valid authorization parameters rejected: %v", err)
	}
	for name, mutate := range map[string]func(url.Values){
		"missing client":      func(values url.Values) { values.Del("client_id") },
		"wrong response type": func(values url.Values) { values.Set("response_type", "token") },
		"wrong resource":      func(values url.Values) { values.Set("resource", "https://other.example/mcp") },
	} {
		t.Run(name, func(t *testing.T) {
			values := make(url.Values, len(valid))
			for key, entries := range valid {
				values[key] = append([]string(nil), entries...)
			}
			mutate(values)
			if err := validateAgentAuthorizationParameters(values, "https://panel.stepanel.test/mcp"); err == nil {
				t.Fatal("invalid parameters were accepted")
			}
		})
	}
}

func TestAgentAuthorizationRateLimitsIsolateSources(t *testing.T) {
	_, _, clientLimiter, sourceLimiter, _ := newAgentLimiters()
	for i := 0; i < 600; i++ {
		if !sourceLimiter.Allow("198.51.100.10") {
			t.Fatalf("source was limited after %d requests", i)
		}
	}
	if sourceLimiter.Allow("198.51.100.10") {
		t.Fatal("source exceeded its authorization budget")
	}
	if !sourceLimiter.Allow("198.51.100.11") {
		t.Fatal("one source exhausted another source's budget")
	}
	for i := 0; i < 120; i++ {
		if !clientLimiter.Allow(agentAuthorizationClientKey("dynamic-client", "198.51.100.10")) {
			t.Fatalf("client was limited after %d requests", i)
		}
	}
	if clientLimiter.Allow(agentAuthorizationClientKey("dynamic-client", "198.51.100.10")) {
		t.Fatal("client exceeded its authorization budget")
	}
}

func TestAgentAuthorizationBudgetsKeepClientSourcesIndependent(t *testing.T) {
	_, _, clientLimiter, sourceLimiter, _ := newAgentLimiters()
	const source = "198.51.100.10"
	firstClient := agentAuthorizationClientKey("shared-public-client", source)
	secondClient := agentAuthorizationClientKey("shared-public-client", "198.51.100.11")

	for i := 0; i < 120; i++ {
		if !clientLimiter.Allow(firstClient) {
			t.Fatalf("first source/client bucket was limited after %d requests", i)
		}
		if !sourceLimiter.Allow(source) {
			t.Fatalf("source was limited after %d requests", i)
		}
	}
	if clientLimiter.Allow(firstClient) {
		t.Fatal("first source/client bucket exceeded its budget")
	}
	if !clientLimiter.Allow(secondClient) {
		t.Fatal("one source/client bucket exhausted another source's budget")
	}
}

func TestAgentAuthorizationGlobalGateReleasesCapacity(t *testing.T) {
	gate := authpolicy.NewConcurrencyGate(2)
	if !gate.TryAcquire() {
		t.Fatal("gate rejected first request while capacity remained")
	}
	if !gate.TryAcquire() {
		t.Fatal("gate rejected second request while capacity remained")
	}
	if gate.TryAcquire() {
		t.Fatal("gate exceeded its global in-flight capacity")
	}
	gate.Release()
	if !gate.TryAcquire() {
		t.Fatal("released gate capacity was not reusable")
	}
	gate.Release()
	gate.Release()
}

func TestAgentAuthorizationReturnsRetryableOverloadWhenGlobalGateIsFull(t *testing.T) {
	env := newAgentTestEnv(t)
	gate := authpolicy.NewConcurrencyGate(1)
	if !gate.TryAcquire() {
		t.Fatal("could not occupy authorization gate")
	}
	env.app.agentAuthorizeGlobalGate = gate
	_, challenge := pkcePair("gate-")
	values := authorizeValues(claudeCodeClientID, "http://localhost:7778/callback", challenge, "stepanel:read")
	request := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil)
	response := env.do(request, false)
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("full gate response = %d, Retry-After %q: %s", response.Code, response.Header().Get("Retry-After"), response.Body)
	}

	gate.Release()
	response = env.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil), false)
	if response.Code != http.StatusOK {
		t.Fatalf("released gate response = %d: %s", response.Code, response.Body)
	}
	var metrics strings.Builder
	env.app.Metrics.Write(&metrics)
	if !strings.Contains(metrics.String(), `stepanel_oauth_authorization_rejections_total{reason="inflight"} 1`) {
		t.Fatalf("in-flight rejection metric missing: %s", metrics.String())
	}
}

// approve walks the consent page and returns the authorization code.
func (e *agentTestEnv) approve(values url.Values, access string) string {
	e.t.Helper()
	page := e.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil), true)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Approve") {
		e.t.Fatalf("consent page = %d %s", page.Code, page.Body)
	}
	form := url.Values{}
	for key, value := range values {
		form[key] = value
	}
	form.Set("csrf", e.csrf)
	form.Set("decision", "approve")
	form.Set("access", access)
	request := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := e.do(request, true)
	if response.Code != http.StatusSeeOther {
		e.t.Fatalf("approve = %d %s", response.Code, response.Body)
	}
	location, err := url.Parse(response.Header().Get("Location"))
	if err != nil || location.Query().Get("state") != "state-123" || location.Query().Get("iss") != "https://"+agentTestHost {
		e.t.Fatalf("approval redirect = %q", response.Header().Get("Location"))
	}
	code := location.Query().Get("code")
	if code == "" {
		e.t.Fatalf("approval redirect has no code: %q", location)
	}
	return code
}

func (e *agentTestEnv) token(form url.Values) (int, map[string]any) {
	e.t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := e.do(request, false)
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		e.t.Fatalf("token response is not JSON: %s", response.Body)
	}
	return response.Code, body
}

func (e *agentTestEnv) mcp(accessToken, body string, header map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if accessToken != "" {
		request.Header.Set("Authorization", "Bearer "+accessToken)
	}
	for key, value := range header {
		request.Header.Set(key, value)
	}
	return e.do(request, false)
}

func TestAgentOAuthAndMCPFlow(t *testing.T) {
	env := newAgentTestEnv(t)
	const redirect = "http://127.0.0.1:5555/callback"

	metadata := env.do(httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil), false)
	if metadata.Code != http.StatusOK || !strings.Contains(metadata.Body.String(), `"authorization_servers":["https://`+agentTestHost+`"]`) {
		t.Fatalf("protected resource metadata = %d %s", metadata.Code, metadata.Body)
	}
	serverMetadata := env.do(httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil), false)
	if serverMetadata.Code != http.StatusOK || !strings.Contains(serverMetadata.Body.String(), `"code_challenge_methods_supported":["S256"]`) {
		t.Fatalf("authorization server metadata = %d %s", serverMetadata.Code, serverMetadata.Body)
	}
	unauthenticated := env.mcp("", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	if unauthenticated.Code != http.StatusUnauthorized || !strings.Contains(unauthenticated.Header().Get("WWW-Authenticate"), `resource_metadata="https://`+agentTestHost+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("unauthenticated MCP = %d %q", unauthenticated.Code, unauthenticated.Header().Get("WWW-Authenticate"))
	}

	clientID := env.register(redirect)
	verifier, challenge := pkcePair("abcDEF123-")
	values := authorizeValues(clientID, redirect, challenge, "stepanel:read stepanel:manage")

	// Without a session (the cookie is SameSite=Strict) the user is sent
	// to sign in, and a signed-in user is returned straight to approval.
	interstitial := env.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil), false)
	if interstitial.Code != http.StatusOK || !strings.Contains(interstitial.Body.String(), "/login?next=") {
		t.Fatalf("signed-out authorize = %d %s", interstitial.Code, interstitial.Body)
	}
	next := "/oauth/authorize?" + values.Encode()
	login := env.do(httptest.NewRequest(http.MethodGet, "/login?next="+url.QueryEscape(next), nil), true)
	if login.Code != http.StatusSeeOther || login.Header().Get("Location") != next {
		t.Fatalf("signed-in login with next = %d %q", login.Code, login.Header().Get("Location"))
	}
	consent := env.do(httptest.NewRequest(http.MethodGet, next, nil), true)
	if csp := consent.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' http://127.0.0.1:5555") {
		t.Fatalf("consent CSP = %q", csp)
	}
	if !strings.Contains(consent.Body.String(), "this computer") || !strings.Contains(consent.Body.String(), "Test Agent") {
		t.Fatalf("consent page does not name the client and loopback destination: %s", consent.Body)
	}

	// A wrong verifier spends the code.
	code := env.approve(values, "manage")
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID}, "redirect_uri": {redirect}, "resource": {"https://" + agentTestHost + "/mcp"}}
	wrong := url.Values{}
	for key, value := range exchange {
		wrong[key] = value
	}
	wrong.Set("code_verifier", strings.Repeat("z", 43))
	if status, body := env.token(wrong); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier = %d %v", status, body)
	}
	exchange.Set("code_verifier", verifier)
	if status, body := env.token(exchange); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("code reuse after a failed exchange = %d %v", status, body)
	}

	code = env.approve(values, "manage")
	exchange.Set("code", code)
	status, tokens := env.token(exchange)
	if status != http.StatusOK || tokens["token_type"] != "Bearer" || tokens["scope"] != "stepanel:read stepanel:manage" {
		t.Fatalf("token exchange = %d %v", status, tokens)
	}
	access, _ := tokens["access_token"].(string)
	refresh, _ := tokens["refresh_token"].(string)

	// The access token is bound to the MCP endpoint.
	direct := httptest.NewRequest(http.MethodGet, "/api/sites/overview", nil)
	direct.Header.Set("Authorization", "Bearer "+access)
	if _, ok := env.app.Auth.validAPIToken(direct); ok {
		t.Fatal("an agent access token authenticated a direct REST request")
	}
	dispatched := direct.WithContext(context.WithValue(direct.Context(), mcpAudienceKey{}, "https://"+agentTestHost+"/mcp"))
	if token, ok := env.app.Auth.validAPIToken(dispatched); !ok || token.Username != "admin" {
		t.Fatal("an agent access token was refused on in-process MCP dispatch")
	}
	// Tokens a user created are not accepted by the MCP endpoint.
	_, plain, err := env.app.APITokens.CreateScoped("admin", "automation", nil, []string{"admin:read"}, adminAPIScopes)
	if err != nil {
		t.Fatal(err)
	}
	if response := env.mcp(plain, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("plain API token on MCP = %d", response.Code)
	}

	initialize := env.mcp(access, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`, nil)
	if initialize.Code != http.StatusOK || !strings.Contains(initialize.Body.String(), `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("initialize = %d %s", initialize.Code, initialize.Body)
	}
	if response := env.mcp(access, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil); response.Code != http.StatusAccepted {
		t.Fatalf("initialized notification = %d", response.Code)
	}
	list := env.mcp(access, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	for _, name := range []string{"list_sites", "read_logs", "git_deploy", "write_file"} {
		if !strings.Contains(list.Body.String(), `"name":"`+name+`"`) {
			t.Fatalf("tools/list lacks %s: %s", name, list.Body)
		}
	}
	call := env.mcp(access, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_sites","arguments":{}}}`, nil)
	if call.Code != http.StatusOK || !strings.Contains(call.Body.String(), `\"user\":\"admin\"`) || !strings.Contains(call.Body.String(), `"isError":false`) {
		t.Fatalf("list_sites = %d %s", call.Code, call.Body)
	}
	invalid := env.mcp(access, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_site","arguments":{"site":"../etc"}}}`, nil)
	if !strings.Contains(invalid.Body.String(), `"isError":true`) {
		t.Fatalf("invalid site argument = %s", invalid.Body)
	}
	if response := env.mcp(access, `{"jsonrpc":"2.0","id":5,"method":"ping"}`, map[string]string{"Origin": "https://attacker.invalid"}); response.Code != http.StatusForbidden {
		t.Fatalf("foreign Origin = %d", response.Code)
	}
	if response := env.mcp(access, `{"jsonrpc":"2.0","id":6,"method":"ping"}`, map[string]string{"MCP-Protocol-Version": "1999-01-01"}); response.Code != http.StatusBadRequest {
		t.Fatalf("unsupported protocol version = %d", response.Code)
	}
	getRequest := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	getRequest.Header.Set("Authorization", "Bearer "+access)
	if response := env.do(getRequest, false); response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp = %d", response.Code)
	}

	// Refresh tokens rotate; presenting a spent one revokes the connection.
	refreshForm := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}
	status, rotated := env.token(refreshForm)
	if status != http.StatusOK || rotated["refresh_token"] == refresh {
		t.Fatalf("refresh = %d %v", status, rotated)
	}
	newAccess, _ := rotated["access_token"].(string)
	if response := env.mcp(newAccess, `{"jsonrpc":"2.0","id":7,"method":"ping"}`, nil); response.Code != http.StatusOK {
		t.Fatalf("rotated access token = %d", response.Code)
	}
	if status, body := env.token(refreshForm); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("refresh token reuse = %d %v", status, body)
	}
	for _, token := range []string{access, newAccess} {
		if response := env.mcp(token, `{"jsonrpc":"2.0","id":8,"method":"ping"}`, nil); response.Code != http.StatusUnauthorized {
			t.Fatalf("access token after refresh reuse = %d", response.Code)
		}
	}

	// A read-only connection sees no manage tools, and the user can
	// disconnect it from the panel.
	code = env.approve(values, "read")
	exchange.Set("code", code)
	status, readTokens := env.token(exchange)
	if status != http.StatusOK || readTokens["scope"] != "stepanel:read" {
		t.Fatalf("read-only exchange = %d %v", status, readTokens)
	}
	readAccess, _ := readTokens["access_token"].(string)
	readList := env.mcp(readAccess, `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`, nil)
	if strings.Contains(readList.Body.String(), `"git_deploy"`) || !strings.Contains(readList.Body.String(), `"list_sites"`) {
		t.Fatalf("read-only tools/list = %s", readList.Body)
	}
	agents := env.do(httptest.NewRequest(http.MethodGet, "/api/account/agents", nil), true)
	var listed struct {
		Enabled bool `json:"enabled"`
		MCPURL  string
		Agents  []struct {
			ID         string `json:"id"`
			ClientName string `json:"client_name"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(agents.Body.Bytes(), &listed); err != nil || !listed.Enabled || len(listed.Agents) != 1 || listed.Agents[0].ClientName != "Test Agent" {
		t.Fatalf("connected agents = %d %s", agents.Code, agents.Body)
	}
	disconnect := httptest.NewRequest(http.MethodDelete, "/api/account/agents/"+listed.Agents[0].ID, nil)
	disconnect.Header.Set("X-CSRF-Token", env.csrf)
	if response := env.do(disconnect, true); response.Code != http.StatusNoContent {
		t.Fatalf("disconnect = %d %s", response.Code, response.Body)
	}
	if response := env.mcp(readAccess, `{"jsonrpc":"2.0","id":10,"method":"ping"}`, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("access token after disconnect = %d", response.Code)
	}
	// An agent cannot manage connections, even with its own token.
	tokenRequest := httptest.NewRequest(http.MethodGet, "/api/account/agents", nil)
	tokenRequest.Header.Set("Authorization", "Bearer "+plain)
	if response := env.do(tokenRequest, false); response.Code != http.StatusForbidden {
		t.Fatalf("token request to connections = %d", response.Code)
	}
}

func TestAgentAuthorizeRefusesUnregisteredRedirect(t *testing.T) {
	env := newAgentTestEnv(t)
	clientID := env.register("https://agent.stepanel.test/callback")
	_, challenge := pkcePair("q")
	values := authorizeValues(clientID, "https://elsewhere.stepanel.test/callback", challenge, "")
	response := env.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil), true)
	if response.Code != http.StatusBadRequest || response.Header().Get("Location") != "" {
		t.Fatalf("unregistered redirect = %d %q", response.Code, response.Header().Get("Location"))
	}
	// Invalid inexpensive protocol fields are rejected before metadata
	// resolution, so malformed requests never trigger external fetches.
	values = authorizeValues(clientID, "https://agent.stepanel.test/callback", "", "")
	response = env.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil), true)
	if response.Code != http.StatusBadRequest || response.Header().Get("Location") != "" {
		t.Fatalf("missing PKCE = %d %q", response.Code, response.Header().Get("Location"))
	}
	values = authorizeValues(clientID, "https://agent.stepanel.test/callback", challenge, "")
	values.Set("resource", "https://other.stepanel.test/mcp")
	response = env.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil), true)
	if response.Code != http.StatusBadRequest || response.Header().Get("Location") != "" {
		t.Fatalf("foreign resource = %d %q", response.Code, response.Header().Get("Location"))
	}
	// Declining returns access_denied; a consent POST needs the CSRF token.
	form := authorizeValues(clientID, "https://agent.stepanel.test/callback", challenge, "")
	form.Set("decision", "approve")
	request := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if response := env.do(request, true); response.Code != http.StatusForbidden {
		t.Fatalf("consent without CSRF = %d", response.Code)
	}
	form.Set("csrf", env.csrf)
	form.Set("decision", "deny")
	request = httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if response := env.do(request, true); !strings.Contains(response.Header().Get("Location"), "error=access_denied") {
		t.Fatalf("deny = %d %q", response.Code, response.Header().Get("Location"))
	}
}

func TestAgentEndpointsAreOffUnlessEnabled(t *testing.T) {
	env := newAgentTestEnv(t)
	env.app.Config.MCPEnabled = false
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server"} {
		if response := env.do(httptest.NewRequest(http.MethodGet, path, nil), false); response.Code != http.StatusNotFound {
			t.Fatalf("%s while disabled = %d", path, response.Code)
		}
	}
	if response := env.mcp("", `{}`, nil); response.Code != http.StatusNotFound {
		t.Fatalf("/mcp while disabled = %d", response.Code)
	}
	agents := env.do(httptest.NewRequest(http.MethodGet, "/api/account/agents", nil), true)
	if agents.Code != http.StatusOK || !strings.Contains(agents.Body.String(), `"enabled":false`) {
		t.Fatalf("connections while disabled = %d %s", agents.Code, agents.Body)
	}
}

func TestAgentAccessLevelsForCustomers(t *testing.T) {
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", []string{"site-one"}); err != nil {
		t.Fatal(err)
	}
	app := &App{Auth: Auth{Username: "admin"}, Accounts: store}
	read, err := app.agentAPIScopes("customer", []string{"stepanel:read"})
	if err != nil || strings.Join(read, ",") != "site:read,logs:read,backup:read,database:read,files:read" {
		t.Fatalf("customer read scopes = %v, %v", read, err)
	}
	manage, err := app.agentAPIScopes("customer", []string{"stepanel:read", "stepanel:manage"})
	if err != nil || !strings.Contains(strings.Join(manage, ","), "deploy:write") || strings.Contains(strings.Join(manage, ","), "backup:restore") {
		t.Fatalf("customer manage scopes = %v, %v", manage, err)
	}
	if admin, err := app.agentAPIScopes("admin", []string{"stepanel:read"}); err != nil || strings.Join(admin, ",") != "admin:read" {
		t.Fatalf("administrator read scopes = %v, %v", admin, err)
	}
	if _, err := app.agentAPIScopes("nobody", []string{"stepanel:read"}); err == nil {
		t.Fatal("a missing account was given agent scopes")
	}
	if _, err := store.SetSuspended("customer", true); err != nil {
		t.Fatal(err)
	}
	if _, err := app.agentAPIScopes("customer", []string{"stepanel:read"}); err == nil {
		t.Fatal("a suspended account was given agent scopes")
	}
}

func TestAgentConsentDefaultsToReadOnlyWhenManageWasRequested(t *testing.T) {
	env := newAgentTestEnv(t)
	const redirect = "http://127.0.0.1:7777/callback"
	clientID := env.register(redirect)
	_, challenge := pkcePair("consent")
	values := authorizeValues(clientID, redirect, challenge, "stepanel:read stepanel:manage")
	page := env.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil), true)
	if page.Code != http.StatusOK {
		t.Fatalf("manage consent page = %d: %s", page.Code, page.Body)
	}
	if !strings.Contains(page.Body.String(), `value="read" checked`) {
		t.Fatal("read-only permission is not the selected consent default")
	}
	if strings.Contains(page.Body.String(), `value="manage" checked`) {
		t.Fatal("manage permission was selected by default")
	}
}

func TestCustomerOAuthExchangeAndRefreshUseControlPlaneTransaction(t *testing.T) {
	env := newAgentTestEnv(t)
	accounts, err := OpenAccountStoreDB(env.app.APITokens.DB, "", "test-account-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("tenant-owner", "a sufficiently long owner password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.CreateMember("tenant-owner", "tenant-member", "a sufficiently long member password", testTOTPSecret, "developer"); err != nil {
		t.Fatal(err)
	}
	env.app.Accounts = accounts

	const redirect = "http://127.0.0.1:7777/callback"
	clientID := env.register(redirect)
	verifier, challenge := pkcePair("customer")
	issueCode := func(username string) string {
		t.Helper()
		code, err := env.app.oauthStore().IssueCode(oauth.AuthorizationRequest{
			ClientID: clientID, ClientName: "Test Agent", Username: username,
			RedirectURI: redirect, CodeChallenge: challenge,
			Resource: env.app.agentResource(), Scopes: []string{oauth.ScopeRead},
		})
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	issue := func(username string) map[string]any {
		t.Helper()
		status, body := env.token(url.Values{
			"grant_type": {"authorization_code"}, "client_id": {clientID},
			"code": {issueCode(username)}, "redirect_uri": {redirect},
			"code_verifier": {verifier}, "resource": {env.app.agentResource()},
		})
		if status != http.StatusOK {
			t.Fatalf("customer token exchange for %s = %d: %#v", username, status, body)
		}
		return body
	}
	ownerTokens := issue("tenant-owner")
	memberTokens := issue("tenant-member")
	ownerRefresh := ownerTokens["refresh_token"].(string)
	memberRefresh := memberTokens["refresh_token"].(string)

	// Suspending the tenant must block both the owner and member on refresh.
	if _, err := accounts.SetSuspended("tenant-owner", true); err != nil {
		t.Fatal(err)
	}
	for _, refresh := range []struct {
		username string
		token    string
	}{{"tenant-owner", ownerRefresh}, {"tenant-member", memberRefresh}} {
		status, body := env.token(url.Values{
			"grant_type": {"refresh_token"}, "client_id": {clientID},
			"refresh_token": {refresh.token}, "resource": {env.app.agentResource()},
		})
		if status != http.StatusBadRequest || body["error"] != "invalid_grant" {
			t.Fatalf("suspended %s refresh = %d: %#v", refresh.username, status, body)
		}
	}
	for _, username := range []string{"tenant-owner", "tenant-member"} {
		status, body := env.token(url.Values{
			"grant_type": {"authorization_code"}, "client_id": {clientID},
			"code": {issueCode(username)}, "redirect_uri": {redirect},
			"code_verifier": {verifier}, "resource": {env.app.agentResource()},
		})
		if status != http.StatusBadRequest || body["error"] != "invalid_grant" {
			t.Fatalf("suspended %s authorization = %d: %#v", username, status, body)
		}
	}
}

func TestCustomerOAuthExchangeDoesNotDeadlockConcurrentPanelDatabaseRead(t *testing.T) {
	env := newAgentTestEnv(t)
	accounts, err := OpenAccountStoreDB(env.app.APITokens.DB, "", "test-account-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("tenant-owner", "a sufficiently long owner password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	env.app.Accounts = accounts
	const redirect = "http://127.0.0.1:7777/callback"
	clientID := env.register(redirect)
	verifier, challenge := pkcePair("parallel")
	code, err := env.app.oauthStore().IssueCode(oauth.AuthorizationRequest{
		ClientID: clientID, ClientName: "Test Agent", Username: "tenant-owner",
		RedirectURI: redirect, CodeChallenge: challenge,
		Resource: env.app.agentResource(), Scopes: []string{oauth.ScopeRead},
	})
	if err != nil {
		t.Fatal(err)
	}

	mapperEntered := make(chan struct{})
	releaseMapper := make(chan struct{})
	exchangeDone := make(chan error, 1)
	store := env.app.oauthStore()
	go func() {
		_, _, err := store.ExchangeCode(context.Background(), code, clientID, redirect, verifier, env.app.agentResource(), func(ctx context.Context, queryer sqliteutil.QueryRower, username string, scopes []string) ([]string, error) {
			apiScopes, err := env.app.agentAPIScopesWith(ctx, queryer, username, scopes)
			close(mapperEntered)
			<-releaseMapper
			return apiScopes, err
		})
		exchangeDone <- err
	}()
	select {
	case <-mapperEntered:
	case <-time.After(time.Second):
		t.Fatal("OAuth scope mapping did not start")
	}

	panelReadDone := make(chan error, 1)
	initialWaitCount := env.app.APITokens.DB.Stats().WaitCount
	go func() {
		var value int
		panelReadDone <- env.app.APITokens.DB.QueryRowContext(context.Background(), "SELECT 1").Scan(&value)
	}()
	waitDeadline := time.Now().Add(time.Second)
	for env.app.APITokens.DB.Stats().WaitCount == initialWaitCount && time.Now().Before(waitDeadline) {
		time.Sleep(time.Millisecond)
	}
	if env.app.APITokens.DB.Stats().WaitCount == initialWaitCount {
		close(releaseMapper)
		t.Fatal("concurrent panel read did not wait for the OAuth transaction's single connection")
	}
	close(releaseMapper)
	select {
	case err := <-exchangeDone:
		if err != nil {
			t.Fatalf("customer OAuth exchange: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("customer OAuth exchange remained blocked")
	}
	select {
	case err := <-panelReadDone:
		if err != nil {
			t.Fatalf("concurrent panel database read: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("concurrent panel database read remained blocked after OAuth commit")
	}
}

func TestSafeLoginNextOnlyReturnsToAuthorization(t *testing.T) {
	for raw, want := range map[string]string{
		"/oauth/authorize?client_id=x":             "/oauth/authorize?client_id=x",
		"https://attacker.invalid/oauth/authorize": "",
		"//attacker.invalid/oauth/authorize?x=1":   "",
		"/oauth/authorize/../../panel?x=1":         "",
		"/panel":                                   "",
		"/oauth/authorize?x=1\\@attacker":          "",
	} {
		if got := safeLoginNext(raw); got != want {
			t.Errorf("safeLoginNext(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestRevokingAllTokensDisconnectsAgents(t *testing.T) {
	env := newAgentTestEnv(t)
	const redirect = "http://localhost:7777/callback"
	verifier, challenge := pkcePair("rev0-")
	values := authorizeValues(claudeCodeClientID, redirect, challenge, "stepanel:read")
	code := env.approve(values, "read")
	status, tokens := env.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {claudeCodeClientID}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if status != http.StatusOK {
		t.Fatalf("Claude Code client exchange = %d %v", status, tokens)
	}
	access, _ := tokens["access_token"].(string)
	listed, err := env.app.APITokens.List("admin")
	if err != nil || len(listed) != 0 {
		t.Fatalf("agent access tokens appear in the token list: %v %v", listed, err)
	}
	if err := env.app.APITokens.RevokeAll("admin"); err != nil {
		t.Fatal(err)
	}
	if response := env.mcp(access, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("access token after revokeAll = %d", response.Code)
	}
	refresh, _ := tokens["refresh_token"].(string)
	if status, body := env.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {claudeCodeClientID}}); status != http.StatusBadRequest {
		t.Fatalf("refresh after revokeAll = %d %v", status, body)
	}
}

func TestAgentRegistrationRefusesInvalidClients(t *testing.T) {
	env := newAgentTestEnv(t)
	for body, want := range map[string]string{
		`{"client_name":"A","redirect_uris":["http://agent.stepanel.test/cb"]}`:                                                 "invalid_redirect_uri",
		`{"redirect_uris":["https://agent.stepanel.test/cb"]}`:                                                                  "invalid_client_metadata",
		`{"client_name":"A","redirect_uris":["https://agent.stepanel.test/cb"],"token_endpoint_auth_method":"private_key_jwt"}`: "invalid_client_metadata",
		`{"client_name":"A","redirect_uris":["https://agent.stepanel.test/cb"],"grant_types":["client_credentials"]}`:           "invalid_client_metadata",
		`{"client_name":"A","redirect_uris":["https://agent.stepanel.test/cb"],"response_types":["token"]}`:                     "invalid_client_metadata",
		`not json`: "invalid_client_metadata",
	} {
		response := env.do(httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body)), false)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"error":"`+want+`"`) {
			t.Errorf("register %s = %d %s, want %s", body, response.Code, response.Body, want)
		}
	}
	unknownClient := authorizeValues("dyn_unknown", "https://agent.stepanel.test/cb", "x", "")
	if response := env.do(httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+unknownClient.Encode(), nil), true); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown client = %d", response.Code)
	}
	if status, body := env.token(url.Values{"grant_type": {"password"}, "client_id": {"x"}}); status != http.StatusBadRequest || body["error"] != "unsupported_grant_type" {
		t.Fatalf("password grant = %d %v", status, body)
	}
	if status, body := env.token(url.Values{"grant_type": {"authorization_code"}}); status != http.StatusUnauthorized || body["error"] != "invalid_client" {
		t.Fatalf("token without client = %d %v", status, body)
	}
}

func TestAgentReadToolsReachTheirRoutes(t *testing.T) {
	env := newAgentTestEnv(t)
	api := env.app.apiMux.(*http.ServeMux)
	echo := env.app.Auth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"user": env.app.Auth.UsernameForRequest(r), "path": r.URL.RequestURI()})
	}))
	for _, prefix := range []string{"/api/sites/php/", "/api/tasks/", "/api/sites/domain-connection/"} {
		api.Handle(prefix, echo)
	}
	const redirect = "http://localhost:7778/callback"
	verifier, challenge := pkcePair("tools-")
	code := env.approve(authorizeValues(claudeCodeClientID, redirect, challenge, "stepanel:read"), "read")
	status, tokens := env.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {claudeCodeClientID}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if status != http.StatusOK {
		t.Fatalf("exchange = %d %v", status, tokens)
	}
	access, _ := tokens["access_token"].(string)

	list := env.mcp(access, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil)
	for _, name := range []string{"get_php_settings", "list_scheduled_tasks", "check_domain"} {
		if !strings.Contains(list.Body.String(), `"name":"`+name+`"`) {
			t.Fatalf("tools/list lacks %s: %s", name, list.Body)
		}
	}
	for tool, want := range map[string]string{
		`"get_php_settings","arguments":{"site":"site-one"}`:                       `/api/sites/php/site-one`,
		`"list_scheduled_tasks","arguments":{"site":"site-one"}`:                   `/api/tasks/site-one`,
		`"check_domain","arguments":{"site":"site-one","domain":"WWW.Shop.Test "}`: `/api/sites/domain-connection/site-one?domain=www.shop.test`,
	} {
		call := env.mcp(access, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":`+tool+`}}`, nil)
		if !strings.Contains(call.Body.String(), `"isError":false`) || !strings.Contains(call.Body.String(), `\"path\":\"`+want+`\"`) || !strings.Contains(call.Body.String(), `\"user\":\"admin\"`) {
			t.Errorf("%s = %s", tool, call.Body)
		}
	}
	for _, arguments := range []string{
		`{"site":"site-one","domain":"not a domain"}`,
		`{"site":"../etc","domain":"shop.test"}`,
		`{"site":"site-one"}`,
	} {
		call := env.mcp(access, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"check_domain","arguments":`+arguments+`}}`, nil)
		if !strings.Contains(call.Body.String(), `"isError":true`) || strings.Contains(call.Body.String(), "domain-connection") {
			t.Errorf("check_domain %s = %s", arguments, call.Body)
		}
	}
}
