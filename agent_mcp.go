package stepanel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/mcp"
	"github.com/cyberducttape/StePanel/internal/oauth"
)

// The MCP endpoint (/mcp). Every tool is a thin wrapper over a panel API
// route, dispatched in process with the agent's own access token, so site
// ownership, member roles, scopes, rate limits, suspension and the audit
// ledger apply exactly as they do to any API client.

var agentMCPServer = mcp.Server{
	Name:    "stepanel",
	Version: "1",
	Instructions: "StePanel is a web hosting control panel. Use these tools to inspect and manage the user's hosted sites. " +
		"Start with list_sites to find site names. Long operations (deployments, backups) return a job: poll job_status with its id. " +
		"Tools act with the signed-in user's permissions; a refused call means the user's account or the access level they approved does not allow it.",
}

// maxAgentResponseBytes bounds the API response a tool hands to the model.
const maxAgentResponseBytes = 256 << 10

// agentTool is a tool and the API scope a customer token must hold to see
// it. Administrators see read tools with admin:read and manage tools with
// admin:operate.
type agentTool struct {
	mcp.Tool
	customerScope string
	manage        bool
}

func siteArgument() map[string]any {
	return map[string]any{"type": "string", "description": "The site name, as list_sites returns it."}
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func readOnly(title string) mcp.Annotations {
	return mcp.Annotations{Title: title, ReadOnlyHint: true, IdempotentHint: true}
}

// mcpEndpoint authenticates an agent and serves the MCP transport.
func (a *App) mcpEndpoint(w http.ResponseWriter, r *http.Request) {
	if a.agentsUnavailable(w) {
		return
	}
	// A browser page on another site must not drive the endpoint with a
	// token it somehow holds (DNS rebinding, MCP transport security).
	if origin := r.Header.Get("Origin"); origin != "" && !strings.EqualFold(origin, a.agentIssuer()) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	resource := a.agentResource()
	r = r.WithContext(context.WithValue(r.Context(), mcpAudienceKey{}, resource))
	token, ok := a.Auth.validAPIToken(r)
	if !ok || token.GrantID == "" || token.Audience != resource {
		challenge := fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp", scope="%s"`, a.agentIssuer(), strings.Join(oauth.SupportedScopes, " "))
		if r.Header.Get("Authorization") != "" {
			challenge += `, error="invalid_token", error_description="the access token is invalid, expired, or not issued for this server"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		writeOAuthError(w, http.StatusUnauthorized, "invalid_token", "sign in to StePanel to connect this application")
		return
	}
	if a.Auth.customerCredentialSetupRequired(token.Username) {
		http.Error(w, customerCredentialSetupRequiredMessage, http.StatusForbidden)
		return
	}
	agentMCPServer.ServeHTTP(w, r, a.agentToolsFor(r, token))
}

// agentToolsFor returns the tools the token's scopes allow.
func (a *App) agentToolsFor(outer *http.Request, token apiTokenIdentity) []mcp.Tool {
	administrator := a.Auth.IsAdministratorActor(token.Username)
	var tools []mcp.Tool
	for _, tool := range a.agentTools(outer, token.Username) {
		allowed := slices.Contains(token.Scopes, tool.customerScope)
		if administrator {
			allowed = slices.Contains(token.Scopes, "admin:read")
			if tool.manage {
				allowed = slices.Contains(token.Scopes, "admin:operate")
			}
		}
		if allowed {
			tools = append(tools, tool.Tool)
		}
	}
	return tools
}

// agentDispatch runs one API request in process as the agent and returns
// the response as a tool result.
func (a *App) agentDispatch(ctx context.Context, outer *http.Request, username, tool, method, path string, query url.Values, body []byte, header http.Header) mcp.Result {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return mcp.Result{Text: "invalid request: " + err.Error(), IsError: true}
	}
	request.Host = outer.Host
	request.RemoteAddr = outer.RemoteAddr
	request.TLS = outer.TLS
	for _, name := range []string{"Authorization", "X-Forwarded-For", "X-Real-IP", "X-Forwarded-Proto"} {
		if value := outer.Header.Get(name); value != "" {
			request.Header.Set(name, value)
		}
	}
	for name, values := range header {
		request.Header[name] = values
	}
	if body != nil && request.Header.Get("Content-Type") == "" {
		request.Header.Set("Content-Type", "application/json")
	}
	recorder := newAgentResponseRecorder(maxAgentResponseBytes)
	if a.apiMux == nil {
		return mcp.Result{Text: "the panel API is unavailable", IsError: true}
	}
	a.apiMux.ServeHTTP(recorder, request)
	TelemetryAudit(a.Config.AuditLog, username, "mcp.tool.called", tool, fmt.Sprintf("%s %s -> %d", method, path, recorder.status))
	text := strings.TrimSpace(recorder.body.String())
	if recorder.truncated {
		text += "\n[response truncated at " + strconv.Itoa(maxAgentResponseBytes) + " bytes; narrow the request]"
	}
	if recorder.status >= 400 {
		if text == "" {
			text = http.StatusText(recorder.status)
		}
		return mcp.Result{Text: fmt.Sprintf("HTTP %d: %s", recorder.status, text), IsError: true}
	}
	if text == "" {
		text = fmt.Sprintf("done (HTTP %d)", recorder.status)
	}
	return mcp.Result{Text: text}
}

// agentResponseRecorder captures a bounded in-process API response.
type agentResponseRecorder struct {
	header    http.Header
	status    int
	body      bytes.Buffer
	limit     int
	truncated bool
}

func newAgentResponseRecorder(limit int) *agentResponseRecorder {
	return &agentResponseRecorder{header: http.Header{}, limit: limit}
}

func (r *agentResponseRecorder) Header() http.Header { return r.header }

func (r *agentResponseRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *agentResponseRecorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	room := r.limit - r.body.Len()
	if room <= 0 {
		r.truncated = r.truncated || len(data) > 0
		return len(data), nil
	}
	if len(data) > room {
		r.body.Write(data[:room])
		r.truncated = true
		return len(data), nil
	}
	r.body.Write(data)
	return len(data), nil
}

// agentTools defines every tool. Arguments are validated strictly here and
// again by the API handler they reach.
func (a *App) agentTools(outer *http.Request, username string) []agentTool {
	call := func(tool, method, path string, query url.Values, body []byte, header http.Header) func(context.Context) mcp.Result {
		return func(ctx context.Context) mcp.Result {
			return a.agentDispatch(ctx, outer, username, tool, method, path, query, body, header)
		}
	}
	invalid := func(err error) mcp.Result { return mcp.Result{Text: err.Error(), IsError: true} }
	site := func(name string) (string, error) {
		if name == "" || safeUser(name) != name {
			return "", fmt.Errorf("invalid site name %q", name)
		}
		return url.PathEscape(name), nil
	}
	siteOnly := func(name, path string) mcp.Tool {
		return mcp.Tool{Name: name, InputSchema: objectSchema(map[string]any{"site": siteArgument()}, "site"), Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
			var input struct {
				Site string `json:"site"`
			}
			if err := mcp.DecodeArguments(raw, &input); err != nil {
				return invalid(err)
			}
			escaped, err := site(input.Site)
			if err != nil {
				return invalid(err)
			}
			return call(name, http.MethodGet, path+escaped, nil, nil, nil)(ctx)
		}}
	}
	logSources := make([]string, 0, len(siteLogSources))
	for source := range siteLogSources {
		logSources = append(logSources, source)
	}
	slices.Sort(logSources)

	getSite := siteOnly("get_site", "/api/sites/overview/")
	getSite.Title, getSite.Description, getSite.Annotations = "Get site", "Show one site's status, domains, PHP and runtime settings, TLS and recent activity.", readOnly("Get site")
	diagnostics := siteOnly("site_diagnostics", "/api/sites/diagnostics/")
	diagnostics.Title, diagnostics.Description, diagnostics.Annotations = "Diagnose site", "Run the panel's health checks for a site (DNS, TLS, web server, PHP, disk) and explain any problems found.", readOnly("Diagnose site")
	usage := siteOnly("site_usage", "/api/sites/usage/")
	usage.Title, usage.Description, usage.Annotations = "Site resource usage", "Show a site's disk, CPU, memory and bandwidth usage against its plan limits.", readOnly("Site resource usage")
	phpSettings := siteOnly("get_php_settings", "/api/sites/php/")
	phpSettings.Title, phpSettings.Description, phpSettings.Annotations = "Get PHP settings", "Show a site's PHP version and limits (memory, upload size, execution time, error reporting) and the PHP versions installed on the server.", readOnly("Get PHP settings")
	scheduledTasks := siteOnly("list_scheduled_tasks", "/api/tasks/")
	scheduledTasks.Title, scheduledTasks.Description, scheduledTasks.Annotations = "List scheduled tasks", "List a site's scheduled (cron) tasks with their schedules, commands and recent run results.", readOnly("List scheduled tasks")

	return []agentTool{
		{customerScope: "site:read", Tool: mcp.Tool{
			Name: "list_sites", Title: "List sites", Annotations: readOnly("List sites"),
			Description: "List the hosted sites this account can access, with their domains and status.",
			InputSchema: objectSchema(map[string]any{}),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct{}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				return call("list_sites", http.MethodGet, "/api/sites/overview", nil, nil, nil)(ctx)
			},
		}},
		{customerScope: "site:read", Tool: getSite},
		{customerScope: "site:read", Tool: diagnostics},
		{customerScope: "site:read", Tool: usage},
		{customerScope: "site:read", Tool: phpSettings},
		{customerScope: "site:read", Tool: scheduledTasks},
		{customerScope: "site:read", Tool: mcp.Tool{
			Name: "check_domain", Title: "Check domain", Annotations: readOnly("Check domain"),
			Description: "Check whether a domain connected to a site is ready: ownership, DNS records pointing at this server, and HTTPS. Explains what to change at the DNS provider when something is not ready.",
			InputSchema: objectSchema(map[string]any{
				"site":   siteArgument(),
				"domain": map[string]any{"type": "string", "description": "A domain connected to the site, as get_site lists it."},
			}, "site", "domain"),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					Site   string `json:"site"`
					Domain string `json:"domain"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				escaped, err := site(input.Site)
				if err != nil {
					return invalid(err)
				}
				domain := strings.ToLower(strings.TrimSpace(input.Domain))
				if !domainname.Valid(domain) {
					return invalid(fmt.Errorf("invalid domain %q", input.Domain))
				}
				return call("check_domain", http.MethodGet, "/api/sites/domain-connection/"+escaped, url.Values{"domain": {domain}}, nil, nil)(ctx)
			},
		}},
		{customerScope: "logs:read", Tool: mcp.Tool{
			Name: "read_logs", Title: "Read site logs", Annotations: readOnly("Read site logs"),
			Description: "Read the most recent lines of one of a site's logs, optionally only lines containing a filter string.",
			InputSchema: objectSchema(map[string]any{
				"site":   siteArgument(),
				"source": map[string]any{"type": "string", "enum": logSources, "description": "Which log to read."},
				"lines":  map[string]any{"type": "integer", "minimum": 1, "maximum": 1000, "description": "How many recent lines (default 200)."},
				"filter": map[string]any{"type": "string", "maxLength": 200, "description": "Only return lines containing this text."},
			}, "site", "source"),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					Site   string `json:"site"`
					Source string `json:"source"`
					Lines  int    `json:"lines"`
					Filter string `json:"filter"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				escaped, err := site(input.Site)
				if err != nil {
					return invalid(err)
				}
				query := url.Values{"source": {input.Source}}
				if input.Lines != 0 {
					query.Set("lines", strconv.Itoa(input.Lines))
				}
				if input.Filter != "" {
					query.Set("filter", input.Filter)
				}
				return call("read_logs", http.MethodGet, "/api/sites/logs/"+escaped, query, nil, nil)(ctx)
			},
		}},
		{customerScope: "files:read", Tool: mcp.Tool{
			Name: "list_files", Title: "List site files", Annotations: readOnly("List site files"),
			Description: "List a directory in a site's document root. Paths are relative to the document root; omit path for the root.",
			InputSchema: objectSchema(map[string]any{"site": siteArgument(), "path": map[string]any{"type": "string", "description": "Directory relative to the document root."}}, "site"),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					Site string `json:"site"`
					Path string `json:"path"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				escaped, err := site(input.Site)
				if err != nil {
					return invalid(err)
				}
				return call("list_files", http.MethodGet, "/api/sites/files/"+escaped, url.Values{"path": {input.Path}}, nil, nil)(ctx)
			},
		}},
		{customerScope: "files:read", Tool: mcp.Tool{
			Name: "read_file", Title: "Read site file", Annotations: readOnly("Read site file"),
			Description: "Read a text file from a site's document root. The result includes a revision to pass to write_file.",
			InputSchema: objectSchema(map[string]any{"site": siteArgument(), "path": map[string]any{"type": "string", "description": "File path relative to the document root."}}, "site", "path"),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					Site string `json:"site"`
					Path string `json:"path"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				escaped, err := site(input.Site)
				if err != nil {
					return invalid(err)
				}
				return call("read_file", http.MethodGet, "/api/sites/files/"+escaped+"/content", url.Values{"path": {input.Path}}, nil, nil)(ctx)
			},
		}},
		{customerScope: "backup:read", Tool: mcp.Tool{
			Name: "list_backups", Title: "List backups", Annotations: readOnly("List backups"),
			Description: "List backups, newest first, optionally for one site.",
			InputSchema: objectSchema(map[string]any{"site": siteArgument(), "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200}}),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					Site  string `json:"site"`
					Limit int    `json:"limit"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				query := url.Values{}
				if input.Site != "" {
					if _, err := site(input.Site); err != nil {
						return invalid(err)
					}
					query.Set("site", input.Site)
				}
				if input.Limit != 0 {
					query.Set("limit", strconv.Itoa(input.Limit))
				}
				return call("list_backups", http.MethodGet, "/api/backups", query, nil, nil)(ctx)
			},
		}},
		{customerScope: "site:read", Tool: mcp.Tool{
			Name: "list_deployments", Title: "List deployments", Annotations: readOnly("List deployments"),
			Description: "List recent deployments and their outcome, optionally for one site.",
			InputSchema: objectSchema(map[string]any{"site": siteArgument()}),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					Site string `json:"site"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				query := url.Values{}
				if input.Site != "" {
					if _, err := site(input.Site); err != nil {
						return invalid(err)
					}
					query.Set("site", input.Site)
				}
				return call("list_deployments", http.MethodGet, "/api/deployments", query, nil, nil)(ctx)
			},
		}},
		{customerScope: "database:read", Tool: mcp.Tool{
			Name: "list_databases", Title: "List databases", Annotations: readOnly("List databases"),
			Description: "List the managed databases this account can access (names and sizes; never credentials).",
			InputSchema: objectSchema(map[string]any{}),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct{}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				return call("list_databases", http.MethodGet, "/api/databases", nil, nil, nil)(ctx)
			},
		}},
		{customerScope: "site:read", Tool: mcp.Tool{
			Name: "job_status", Title: "Job status", Annotations: readOnly("Job status"),
			Description: "Show the progress and result of a background job, such as a deployment or backup started by another tool.",
			InputSchema: objectSchema(map[string]any{"job_id": map[string]any{"type": "string", "description": "The job id another tool returned."}}, "job_id"),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					JobID string `json:"job_id"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				if input.JobID == "" || len(input.JobID) > 200 || strings.ContainsAny(input.JobID, "/?#%") {
					return invalid(fmt.Errorf("invalid job id"))
				}
				return call("job_status", http.MethodGet, "/api/jobs/"+input.JobID, nil, nil, nil)(ctx)
			},
		}},
		{customerScope: "deploy:write", manage: true, Tool: mcp.Tool{
			Name: "git_deploy", Title: "Deploy from Git",
			Annotations: mcp.Annotations{Title: "Deploy from Git", DestructiveHint: true, OpenWorldHint: true},
			Description: "Deploy a Git repository ref to a site. The panel builds a new release and switches to it atomically; the previous release is kept for rollback. Returns a job to poll with job_status.",
			InputSchema: objectSchema(map[string]any{
				"site":       siteArgument(),
				"repository": map[string]any{"type": "string", "description": "HTTPS repository URL, or git@host:path.git once the site has a deploy key."},
				"ref":        map[string]any{"type": "string", "description": "Branch or tag (default main)."},
			}, "site", "repository"),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input gitDeployRequest
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				if _, err := site(input.Site); err != nil {
					return invalid(err)
				}
				body, err := json.Marshal(input)
				if err != nil {
					return invalid(err)
				}
				return call("git_deploy", http.MethodPost, "/api/sites/git-deploy", nil, body, nil)(ctx)
			},
		}},
		{customerScope: "backup:create", manage: true, Tool: mcp.Tool{
			Name: "create_backup", Title: "Create backup",
			Annotations: mcp.Annotations{Title: "Create backup"},
			Description: "Start a backup of a site's files, and optionally its databases. Returns a job to poll with job_status.",
			InputSchema: objectSchema(map[string]any{"site": siteArgument(), "include_databases": map[string]any{"type": "boolean", "description": "Also back up the site's managed databases."}}, "site"),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					Site             string `json:"site"`
					IncludeDatabases bool   `json:"include_databases"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				if _, err := site(input.Site); err != nil {
					return invalid(err)
				}
				body, err := json.Marshal(input)
				if err != nil {
					return invalid(err)
				}
				return call("create_backup", http.MethodPost, "/api/backups", nil, body, nil)(ctx)
			},
		}},
		{customerScope: "files:write", manage: true, Tool: mcp.Tool{
			Name: "write_file", Title: "Write site file",
			Annotations: mcp.Annotations{Title: "Write site file", DestructiveHint: true, IdempotentHint: true},
			Description: "Write a text file in a site's document root with a mandatory precondition. To create a new file, set create_if_absent=true. To replace an existing file, pass the current revision returned by read_file as expected_revision. Exactly one precondition is required; a missing precondition or changed revision is rejected.",
			InputSchema: objectSchema(map[string]any{
				"site":              siteArgument(),
				"path":              map[string]any{"type": "string", "description": "File path relative to the document root."},
				"content":           map[string]any{"type": "string", "description": "The complete new file content."},
				"expected_revision": map[string]any{"type": "string", "description": "The current revision from read_file, required when replacing an existing file."},
				"create_if_absent":  map[string]any{"type": "boolean", "description": "Set true only when creating a new file; the write atomically fails if the path already exists."},
			}, "site", "path", "content"),
			Call: func(ctx context.Context, raw json.RawMessage) mcp.Result {
				var input struct {
					Site             string `json:"site"`
					Path             string `json:"path"`
					Content          string `json:"content"`
					ExpectedRevision string `json:"expected_revision"`
					CreateIfAbsent   bool   `json:"create_if_absent"`
				}
				if err := mcp.DecodeArguments(raw, &input); err != nil {
					return invalid(err)
				}
				escaped, err := site(input.Site)
				if err != nil {
					return invalid(err)
				}
				if input.CreateIfAbsent == (input.ExpectedRevision != "") {
					return invalid(errors.New("set create_if_absent for a new file or provide expected_revision for an existing file, but not both"))
				}
				header := http.Header{"Content-Type": {"application/octet-stream"}}
				if input.CreateIfAbsent {
					header.Set("If-None-Match", "*")
				} else {
					header.Set("If-Match", input.ExpectedRevision)
				}
				return call("write_file", http.MethodPut, "/api/sites/files/"+escaped+"/content", url.Values{"path": {input.Path}}, []byte(input.Content), header)(ctx)
			},
		}},
	}
}
