package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	authpolicy "github.com/cyberducttape/StePanel/internal/auth"
	"github.com/cyberducttape/StePanel/internal/oauth"
	"github.com/cyberducttape/StePanel/internal/safehttp"
	"github.com/cyberducttape/StePanel/internal/sqliteutil"
)

// AI agent connections (Claude and other MCP clients).
//
// A customer connects an agent the way cPanel and Plesk customers do: they
// add the panel's MCP endpoint to Claude (claude.ai connectors, Claude
// Desktop, or `claude mcp add` in Claude Code), sign in to the panel in the
// browser, and approve the connection. The agent then acts as that user with
// that user's permissions, bounded by the access level they approved.
//
// The panel is its own OAuth 2.1 authorization server (the MCP authorization
// profile): PKCE S256 is mandatory, every access token is bound to the MCP
// endpoint as its audience (RFC 8707), refresh tokens rotate, and clients
// identify themselves with a client ID metadata document, dynamic
// registration, or the built-in Claude Code client.

// mcpAudienceKey marks a request the MCP handler dispatches in process. It
// carries the MCP resource URI: an access token bound to that audience is
// accepted only on such requests (see Auth.validAPIToken). Only this package
// can set it, and only the MCP handler does.
type mcpAudienceKey struct{}

// claudeCodeClientID is a pre-registered public client for Claude Code, so a
// customer can connect with `--client-id` and a fixed callback port even
// where client metadata documents cannot be fetched. Claude Code receives the
// approval on its own loopback listener.
const claudeCodeClientID = "stepanel-claude-code"

var claudeCodeClient = oauth.ClientMetadata{
	ClientID:     claudeCodeClientID,
	ClientName:   "Claude Code",
	RedirectURIs: []string{"http://localhost:0/callback", "http://127.0.0.1:0/callback"},
}

// agentAccessLevels maps the OAuth scopes an agent can hold to the API token
// scopes its access tokens carry. A customer's member role still bounds every
// request (HasRequiredCustomerScope), so these are upper limits. Version 1
// leaves out restores, database changes, environment variables and SSH: an
// agent can look, deploy, back up and edit files, but cannot roll data back
// or reach credentials.
var (
	agentCustomerReadScopes   = []string{"site:read", "logs:read", "backup:read", "database:read", "files:read"}
	agentCustomerManageScopes = []string{"site:deploy", "deploy:write", "backup:create", "files:write"}
)

func (a *App) agentConnectionsEnabled() bool {
	return a != nil && a.Config.MCPEnabled && a.Config.PanelHostname != "" && a.APITokens != nil && a.APITokens.DB != nil
}

// agentIssuer is the OAuth issuer: the panel's public origin.
func (a *App) agentIssuer() string { return "https://" + a.Config.PanelHostname }

// agentResource is the MCP endpoint, the audience of every agent token.
func (a *App) agentResource() string { return a.agentIssuer() + "/mcp" }

func (a *App) oauthStore() *oauth.Store {
	if a.APITokens == nil {
		return nil
	}
	return &oauth.Store{DB: a.APITokens.DB}
}

// agentAPIScopes resolves what an agent's next access token may carry for
// username now. A removed or suspended account gets none.
func (a *App) agentAPIScopes(username string, scopes []string) ([]string, error) {
	return a.agentAPIScopesWith(context.Background(), nil, username, scopes)
}

func (a *App) agentAPIScopesWith(ctx context.Context, queryer sqliteutil.QueryRower, username string, scopes []string) ([]string, error) {
	manage := slices.Contains(scopes, oauth.ScopeManage)
	if a.Auth.IsAdministratorActor(username) {
		if manage {
			return []string{"admin:read", "admin:operate"}, nil
		}
		return []string{"admin:read"}, nil
	}
	if a.Accounts == nil {
		return nil, errors.New("accounts are unavailable")
	}
	var accountExists bool
	if queryer == nil {
		_, accountExists = a.Accounts.Get(username)
	} else {
		_, accountExists = a.Accounts.GetWithQuery(ctx, queryer, username)
	}
	if !accountExists {
		return nil, errors.New("account no longer exists")
	}
	var suspended bool
	if queryer == nil {
		suspended = a.Accounts.TenantSuspended(username)
	} else {
		var err error
		suspended, err = a.Accounts.TenantSuspensionCheck(ctx, queryer, username)
		if err != nil {
			return nil, fmt.Errorf("could not verify account suspension state: %w", err)
		}
	}
	if suspended {
		return nil, errors.New("account is suspended")
	}
	granted := slices.Clone(agentCustomerReadScopes)
	if manage {
		granted = append(granted, agentCustomerManageScopes...)
	}
	return granted, nil
}

func (a *App) agentsUnavailable(w http.ResponseWriter) bool {
	if a.agentConnectionsEnabled() {
		return false
	}
	http.Error(w, "AI agent connections are not enabled on this server", http.StatusNotFound)
	return true
}

func writeOAuthJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, body)
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	writeOAuthJSON(w, status, map[string]string{"error": code, "error_description": description})
}

// protectedResourceMetadata serves RFC 9728 metadata for the MCP endpoint.
func (a *App) protectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	if a.agentsUnavailable(w) {
		return
	}
	writeJSON(w, http.StatusOK, oauth.ProtectedResourceMetadata(a.agentResource(), a.agentIssuer()))
}

// authorizationServerMetadata serves RFC 8414 metadata.
func (a *App) authorizationServerMetadata(w http.ResponseWriter, r *http.Request) {
	if a.agentsUnavailable(w) {
		return
	}
	writeJSON(w, http.StatusOK, oauth.AuthorizationServerMetadata(a.agentIssuer()))
}

// oauthRegister is RFC 7591 dynamic client registration for public clients.
func (a *App) oauthRegister(w http.ResponseWriter, r *http.Request) {
	if a.agentsUnavailable(w) {
		return
	}
	clientIP := a.Auth.ClientIP(r)
	if a.agentRegistrationLimiter != nil && !a.agentRegistrationLimiter.Allow(clientIP) {
		w.Header().Set("Retry-After", "3600")
		writeOAuthError(w, http.StatusTooManyRequests, "invalid_client_metadata", "too many registrations from this address; try again later")
		return
	}
	var input struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&input); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "registration must be a JSON object")
		return
	}
	if method := input.TokenEndpointAuthMethod; method != "" && method != "none" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "only public clients (token_endpoint_auth_method none) are supported")
		return
	}
	for _, grant := range input.GrantTypes {
		if grant != "authorization_code" && grant != "refresh_token" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported grant type "+grant)
			return
		}
	}
	for _, responseType := range input.ResponseTypes {
		if responseType != "code" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported response type "+responseType)
			return
		}
	}
	client, err := a.oauthStore().RegisterClient(oauth.ClientMetadata{ClientName: input.ClientName, RedirectURIs: input.RedirectURIs})
	if errors.Is(err, oauth.ErrTooManyClients) {
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", err.Error())
		return
	}
	if errors.Is(err, oauth.ErrInvalidClientMetadata) {
		code := "invalid_client_metadata"
		if strings.Contains(err.Error(), "redirect") {
			code = "invalid_redirect_uri"
		}
		writeOAuthError(w, http.StatusBadRequest, code, err.Error())
		return
	}
	if err != nil {
		log.Printf("oauth client registration: %v", err)
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "the registration could not be saved; try again")
		return
	}
	TelemetryAudit(a.Config.AuditLog, "anonymous", "auth.agent.client_registered", client.ClientID, client.ClientName+" from "+clientIP)
	writeOAuthJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  client.ClientID,
		"client_id_issued_at":        time.Now().Unix(),
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
}

// resolveAgentClient finds a client by ID: the built-in Claude Code client,
// a dynamically registered one, or a client ID metadata document.
func (a *App) resolveAgentClient(ctx context.Context, clientID string) (oauth.ClientMetadata, error) {
	switch {
	case clientID == claudeCodeClientID:
		return claudeCodeClient, nil
	case strings.HasPrefix(clientID, "dyn_"):
		client, ok, err := a.oauthStore().RegisteredClient(clientID)
		if err != nil {
			return oauth.ClientMetadata{}, err
		}
		if !ok {
			return oauth.ClientMetadata{}, errors.New("this application is not registered with the panel; remove the connection in the application and add it again")
		}
		return client, nil
	case oauth.IsMetadataDocumentClientID(clientID):
		if a.agentClientMetadata == nil {
			return oauth.ClientMetadata{}, errors.New("client metadata documents are unavailable")
		}
		fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return a.agentClientMetadata.Fetch(fetchCtx, clientID)
	default:
		return oauth.ClientMetadata{}, errors.New("unknown application (client_id)")
	}
}

// agentAuthorizationRequest is a validated /oauth/authorize request.
type agentAuthorizationRequest struct {
	client      oauth.ClientMetadata
	redirectURI string
	state       string
	challenge   string
	scopes      []string
	resource    string
}

// parseAgentAuthorization validates an authorization request. A failure
// before the client and redirect URI are known is shown to the user (never
// redirected); later failures are returned to the client as redirectCode and redirectDescription.
func (a *App) parseAgentAuthorization(r *http.Request, values url.Values) (request agentAuthorizationRequest, redirectCode, redirectDescription string, userErr error) {
	clientID := values.Get("client_id")
	resource := a.agentResource()
	if err := validateAgentAuthorizationParameters(values, resource); err != nil {
		return request, "", "", err
	}
	client, err := a.resolveAgentClient(r.Context(), clientID)
	if err != nil {
		return request, "", "", fmt.Errorf("the application could not be verified: %w", err)
	}
	redirectURI := values.Get("redirect_uri")
	if !oauth.RedirectAllowed(client.RedirectURIs, redirectURI) {
		return request, "", "", errors.New("the application asked to return to an address it has not registered")
	}
	request = agentAuthorizationRequest{client: client, redirectURI: redirectURI, state: values.Get("state")}
	if len(request.state) > 1024 {
		return request, "invalid_request", "state is too long", nil
	}
	request.challenge = values.Get("code_challenge")
	request.resource = resource
	request.scopes = oauth.ParseScopes(values.Get("scope"))
	return request, "", "", nil
}

func validateAgentAuthorizationParameters(values url.Values, resource string) error {
	clientID := values.Get("client_id")
	if clientID == "" || len(clientID) > 2048 {
		return errors.New("the request does not name an application (client_id)")
	}
	if values.Get("response_type") != "code" {
		return errors.New("only the authorization code flow is supported")
	}
	if values.Get("code_challenge_method") != "S256" || !oauth.ValidChallenge(values.Get("code_challenge")) {
		return errors.New("PKCE with code_challenge_method S256 is required")
	}
	if len(values.Get("state")) > 1024 {
		return errors.New("state is too long")
	}
	if requested := values.Get("resource"); requested != "" && !oauth.CanonicalResource(requested, resource) {
		return errors.New("this server issues tokens only for " + resource)
	}
	return nil
}

func agentRedirect(w http.ResponseWriter, r *http.Request, redirectURI string, params url.Values) {
	target, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "invalid redirect URI", http.StatusBadRequest)
		return
	}
	query := target.Query()
	for key, values := range params {
		for _, value := range values {
			if value != "" {
				query.Add(key, value)
			}
		}
	}
	target.RawQuery = query.Encode()
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

func (a *App) agentRedirectError(w http.ResponseWriter, r *http.Request, request agentAuthorizationRequest, code, description string) {
	agentRedirect(w, r, request.redirectURI, url.Values{"error": {code}, "error_description": {description}, "state": {request.state}, "iss": {a.agentIssuer()}})
}

// oauthAuthorize shows the sign-in prompt or the consent page (GET) and
// records the user's decision (POST).
func (a *App) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	if a.agentsUnavailable(w) {
		return
	}
	values := r.URL.Query()
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid authorization request", http.StatusBadRequest)
			return
		}
		values = r.PostForm
	}
	clientID := values.Get("client_id")
	if err := validateAgentAuthorizationParameters(values, a.agentResource()); err != nil {
		writeAgentPage(w, http.StatusBadRequest, "", "Cannot connect", `<div class="error" role="alert">`+html.EscapeString(err.Error())+`</div><p class="lede">Return to the application and try connecting again. If this keeps happening, contact your hosting provider.</p>`)
		return
	}
	clientIP := a.Auth.ClientIP(r)
	if a.agentAuthorizeSourceLimiter != nil && !a.agentAuthorizeSourceLimiter.Allow(clientIP) {
		a.Metrics.ObserveOAuthLimitRejection("source")
		w.Header().Set("Retry-After", "60")
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many connection attempts from this network; try again in a minute")
		return
	}
	if a.agentAuthorizeClientLimiter != nil && clientID != "" && !a.agentAuthorizeClientLimiter.Allow(agentAuthorizationClientKey(clientID, clientIP)) {
		a.Metrics.ObserveOAuthLimitRejection("client_source")
		w.Header().Set("Retry-After", "60")
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many connection attempts for this application; try again later")
		return
	}
	if a.agentAuthorizeGlobalGate != nil {
		if !a.agentAuthorizeGlobalGate.TryAcquire() {
			a.Metrics.ObserveOAuthLimitRejection("inflight")
			w.Header().Set("Retry-After", "1")
			writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "the connection service is busy; retry in a moment")
			return
		}
		defer a.agentAuthorizeGlobalGate.Release()
	}
	request, redirectCode, redirectDescription, userErr := a.parseAgentAuthorization(r, values)
	if userErr != nil {
		writeAgentPage(w, http.StatusBadRequest, "", "Cannot connect", `<div class="error" role="alert">`+html.EscapeString(userErr.Error())+`</div><p class="lede">Return to the application and try connecting again. If this keeps happening, contact your hosting provider.</p>`)
		return
	}
	if redirectCode != "" {
		a.agentRedirectError(w, r, request, redirectCode, redirectDescription)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" || a.Auth.IsAPITokenRequest(r) {
		// The session cookie is SameSite=Strict, so it is not sent when the
		// application opens this page from another site. Signing in, or
		// following this same-site link, brings the session back.
		next := "/oauth/authorize?" + values.Encode()
		body := fmt.Sprintf(`<p class="lede"><strong>%s</strong> wants to connect to your StePanel account.</p><p>Sign in to review what it will be able to do. If you are already signed in, you will go straight to the approval page.</p><a class="submit link-button" href="/login?next=%s">Continue to sign in</a>`,
			html.EscapeString(request.client.ClientName), html.EscapeString(url.QueryEscape(next)))
		writeAgentPage(w, http.StatusOK, "", "Connect "+request.client.ClientName, body)
		return
	}
	if a.Auth.customerCredentialSetupRequired(username) {
		writeAgentPage(w, http.StatusForbidden, "", "Finish account setup first", `<p class="lede">Your account still uses a temporary password. Open the panel, finish setting up your sign-in, then connect the application again.</p><a class="submit link-button" href="/panel">Open the panel</a>`)
		return
	}
	if r.Method == http.MethodGet {
		a.agentConsentPage(w, r, request, username)
		return
	}
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if values.Get("decision") != "approve" {
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "auth.agent.denied", request.client.ClientName, request.client.ClientID)
		a.agentRedirectError(w, r, request, "access_denied", "the user declined the connection")
		return
	}
	scopes := []string{oauth.ScopeRead}
	if values.Get("access") == "manage" && slices.Contains(request.scopes, oauth.ScopeManage) {
		scopes = []string{oauth.ScopeRead, oauth.ScopeManage}
	}
	if _, err := a.agentAPIScopes(username, scopes); err != nil {
		http.Error(w, "this account cannot connect applications: "+err.Error(), http.StatusForbidden)
		return
	}
	redirectHost := request.redirectURI
	if parsed, err := url.Parse(request.redirectURI); err == nil {
		redirectHost = parsed.Host
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "auth.agent.authorized", request.client.ClientName, fmt.Sprintf("client=%s scopes=%s redirect=%s", request.client.ClientID, strings.Join(scopes, " "), redirectHost))
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	code, err := a.oauthStore().IssueCode(oauth.AuthorizationRequest{
		ClientID: request.client.ClientID, ClientName: request.client.ClientName, Username: username,
		RedirectURI: request.redirectURI, CodeChallenge: request.challenge, Resource: request.resource, Scopes: scopes,
	})
	if err != nil {
		if auditErr := intent.Failed(err.Error()); auditErr != nil {
			log.Printf("record failed agent authorization: %v", auditErr)
		}
		http.Error(w, "the connection could not be saved; try again", http.StatusServiceUnavailable)
		return
	}
	if err := intent.Completed("authorization code issued"); err != nil {
		log.Printf("record agent authorization: %v", err)
	}
	agentRedirect(w, r, request.redirectURI, url.Values{"code": {code}, "state": {request.state}, "iss": {a.agentIssuer()}})
}

func (a *App) agentConsentPage(w http.ResponseWriter, r *http.Request, request agentAuthorizationRequest, username string) {
	origin, err := oauth.RedirectOrigin(request.redirectURI)
	if err != nil {
		http.Error(w, "invalid redirect URI", http.StatusBadRequest)
		return
	}
	redirectHost := origin
	if parsed, err := url.Parse(request.redirectURI); err == nil {
		redirectHost = parsed.Host
	}
	destination := fmt.Sprintf(`<p class="hint">After you approve, you return to <strong>%s</strong>.</p>`, html.EscapeString(redirectHost))
	if oauth.IsLoopbackRedirect(request.redirectURI) {
		destination = `<p class="hint">After you approve, the approval goes to a program on <strong>this computer</strong> (such as Claude Code). Approve only if you started the connection yourself just now.</p>`
	}
	hidden := ""
	for _, key := range []string{"response_type", "client_id", "redirect_uri", "code_challenge", "code_challenge_method", "state", "scope", "resource"} {
		if value := r.URL.Query().Get(key); value != "" {
			hidden += fmt.Sprintf(`<input type="hidden" name="%s" value="%s">`, key, html.EscapeString(value))
		}
	}
	hidden += fmt.Sprintf(`<input type="hidden" name="csrf" value="%s">`, html.EscapeString(a.Auth.CSRFToken(r)))
	manage := ""
	readChecked := " checked"
	if slices.Contains(request.scopes, oauth.ScopeManage) {
		manage = `<label class="choice"><input type="radio" name="access" value="manage"><span><strong>Read and manage</strong><br>Everything above, and deploy from Git, create backups, and edit site files.</span></label>`
	}
	account := html.EscapeString(username)
	if a.Auth.IsAdministratorActor(username) {
		account += " (server administrator)"
	}
	body := fmt.Sprintf(`<p class="lede"><strong>%s</strong> wants to act as <strong>%s</strong> in StePanel.</p>
<form method="post" action="/oauth/authorize">
%s
<fieldset><legend>What it can do</legend>
<label class="choice"><input type="radio" name="access" value="read"%s><span><strong>Read only</strong><br>See your sites, their status, logs, files, backups, databases and deployments.</span></label>
%s
</fieldset>
<p class="hint">It can never restore backups, change databases, environment variables or SSH access, and it is limited to what your own account may do. Every action is recorded in the audit log.</p>
%s
<div class="actions"><button type="submit" name="decision" value="deny" class="secondary">Cancel</button><button type="submit" name="decision" value="approve" class="submit">Approve</button></div>
</form>
<p class="hint">You can disconnect it at any time under Connect Claude in the panel.</p>`,
		html.EscapeString(request.client.ClientName), account, hidden, readChecked, manage, destination)
	writeAgentPage(w, http.StatusOK, origin, "Connect "+request.client.ClientName, body)
}

// writeAgentPage writes a standalone page in the sign-in style. When
// formOrigin is set, the page's policy lets its form's response redirect
// there (the browser applies form-action to the redirect after a POST).
func writeAgentPage(w http.ResponseWriter, status int, formOrigin, title, body string) {
	formAction := "'self'"
	if formOrigin != "" {
		formAction += " " + formOrigin
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self' data:; base-uri 'none'; form-action "+formAction+"; frame-ancestors 'none'")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="referrer" content="no-referrer">
<title>%s · StePanel</title>
<link rel="stylesheet" href="/static/login.css">
<link rel="stylesheet" href="/static/agent-consent.css">
</head>
<body>
<main class="agent">
<div class="brand"><span class="brand-mark" aria-hidden="true">S</span><strong>StePanel</strong></div>
<h1>%s</h1>
%s
</main>
</body>
</html>`, html.EscapeString(title), html.EscapeString(title), body) // best-effort: the client may have gone away
}

// oauthToken is the token endpoint: authorization code and refresh grants.
func (a *App) oauthToken(w http.ResponseWriter, r *http.Request) {
	if a.agentsUnavailable(w) {
		return
	}
	clientIP := a.Auth.ClientIP(r)
	if a.agentTokenLimiter != nil && !a.agentTokenLimiter.Allow(clientIP) {
		w.Header().Set("Retry-After", "60")
		writeOAuthError(w, http.StatusTooManyRequests, "slow_down", "too many token requests; try again shortly")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "the token request must be form encoded")
		return
	}
	form := r.PostForm
	clientID := form.Get("client_id")
	if clientID == "" {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "client_id is required")
		return
	}
	store := a.oauthStore()
	var grant oauth.Grant
	var tokens oauth.TokenSet
	var err error
	mapScopes := func(ctx context.Context, queryer sqliteutil.QueryRower, username string, scopes []string) ([]string, error) {
		return a.agentAPIScopesWith(ctx, queryer, username, scopes)
	}
	switch form.Get("grant_type") {
	case "authorization_code":
		grant, tokens, err = store.ExchangeCode(r.Context(), form.Get("code"), clientID, form.Get("redirect_uri"), form.Get("code_verifier"), form.Get("resource"), mapScopes)
	case "refresh_token":
		grant, tokens, err = store.Refresh(r.Context(), form.Get("refresh_token"), clientID, form.Get("resource"), mapScopes)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "grant_type must be authorization_code or refresh_token")
		return
	}
	if errors.Is(err, oauth.ErrRefreshTokenReused) {
		RevocationAudit(a.Config.AuditLog, grant.Username, "auth.agent.revoked", grant.ClientName, "refresh token reuse detected; connection "+grant.ID+" revoked")
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", err.Error())
		return
	}
	if errors.Is(err, oauth.ErrInvalidGrant) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", err.Error())
		return
	}
	if err != nil {
		log.Printf("oauth token: %v", err)
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "the token could not be issued; try again")
		return
	}
	TelemetryAudit(a.Config.AuditLog, grant.Username, "auth.agent.token_issued", grant.ClientName, form.Get("grant_type")+" connection="+grant.ID)
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"access_token":  tokens.AccessToken,
		"token_type":    "Bearer",
		"expires_in":    tokens.ExpiresIn,
		"refresh_token": tokens.RefreshToken,
		"scope":         strings.Join(tokens.Scopes, " "),
	})
}

// safeLoginNext accepts only a same-origin authorization page as the place
// to continue after signing in, so the login form cannot become an open
// redirect.
func safeLoginNext(raw string) string {
	if !strings.HasPrefix(raw, "/oauth/authorize?") || strings.ContainsAny(raw, "\\\r\n") || strings.HasPrefix(raw, "//") || len(raw) > 8192 {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.Path != "/oauth/authorize" {
		return ""
	}
	// Rebuild from the fixed path so the result can only point at this
	// server's authorization endpoint.
	return "/oauth/authorize?" + parsed.Query().Encode()
}

// agentConnections lists the requester's connected agents (GET) or
// disconnects one (DELETE /api/account/agents/{id}). Browser sessions only:
// an agent cannot list or remove connections.
func (a *App) agentConnections(w http.ResponseWriter, r *http.Request) {
	if a.Auth.IsAPITokenRequest(r) {
		http.Error(w, "connections are managed from a signed-in browser session", http.StatusForbidden)
		return
	}
	username := a.Auth.UsernameForRequest(r)
	if username == "" {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	if !a.agentConnectionsEnabled() {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "agents": []oauth.Grant{}})
			return
		}
		http.Error(w, "AI agent connections are not enabled on this server", http.StatusNotFound)
		return
	}
	store := a.oauthStore()
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/account/agents"), "/")
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		if id != "" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		grants, err := store.Grants(username)
		if err != nil {
			log.Printf("list agent connections: %v", err)
			http.Error(w, "connections are unavailable", http.StatusServiceUnavailable)
			return
		}
		resource := a.agentResource()
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":             true,
			"mcp_url":             resource,
			"claude_code_command": "claude mcp add --transport http stepanel " + resource,
			"claude_code_client":  claudeCodeClientID,
			"agents":              grants,
		})
	case r.Method == http.MethodDelete && id != "":
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		grant, err := store.RevokeGrant(username, id)
		if errors.Is(err, oauth.ErrGrantNotFound) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("revoke agent connection: %v", err)
			http.Error(w, "the connection could not be removed; try again", http.StatusServiceUnavailable)
			return
		}
		RevocationAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "auth.agent.revoked", grant.ClientName, "connection "+grant.ID+" disconnected")
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func agentAuthorizationClientKey(clientID, sourceIP string) string {
	return clientID + "\x00" + sourceIP
}

// newAgentLimiters bounds registration and token requests by source. OAuth
// authorization applies generous per-source and per-client/source budgets and
// a global in-flight gate so one burst cannot consume every customer's request
// budget for the rest of the minute.
func newAgentLimiters() (registration, token, authorizeClient, authorizeSource *authpolicy.Limiter, authorizeGate *authpolicy.ConcurrencyGate) {
	return authpolicy.NewLimiterWithPolicy(20, time.Hour),
		authpolicy.NewLimiterWithPolicy(120, time.Minute),
		authpolicy.NewLimiterWithPolicy(120, time.Minute),
		authpolicy.NewLimiterWithPolicy(600, time.Minute),
		authpolicy.NewConcurrencyGate(32)
}

func newAgentClientMetadataFetcher() *oauth.MetadataFetcher {
	return oauth.NewMetadataFetcher(safehttp.Policy{})
}
