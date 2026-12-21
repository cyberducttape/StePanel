// Command stepanelctl automates the same documented durable API workflows as
// the StePanel dashboard, including both inspection and state-changing jobs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/sdk/go/stepanel"
)

func main() {
	defaultURL := strings.TrimSpace(os.Getenv("STEPANEL_URL"))
	if defaultURL == "" {
		defaultURL = defaultCLIURL("/etc/stepanel/cli-endpoint")
	}
	base := flag.String("url", defaultURL, "StePanel base URL")
	token := flag.String("token", os.Getenv("STEPANEL_TOKEN"), "scoped API token (prefer STEPANEL_TOKEN)")
	flag.Usage = usage
	flag.Parse()
	args := flag.Args()
	// Native installations read their actual listener from /etc/ste-panel.env;
	// local development retains the 8080 default. An explicit URL always wins.
	if err := runCLI(*base, *token, args, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func defaultCLIURL(endpointPath string) string {
	if data, err := os.ReadFile(endpointPath); err == nil {
		candidate := strings.TrimSpace(string(data))
		if parsed, parseErr := url.Parse(candidate); parseErr == nil && parsed.Scheme == "http" && parsed.Host != "" && parsed.User == nil && (parsed.Path == "" || parsed.Path == "/") && parsed.RawQuery == "" && parsed.Fragment == "" {
			host, port := parsed.Hostname(), parsed.Port()
			if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
				if ip.To4() != nil {
					host = "127.0.0.1"
				} else {
					host = "::1"
				}
				if port != "" {
					parsed.Host = net.JoinHostPort(host, port)
				} else {
					parsed.Host = host
				}
			}
			return strings.TrimRight(parsed.String(), "/")
		}
	}
	// Older native installations used the standard listener. Do not parse
	// /etc/ste-panel.env here: it contains credentials and may be root-only.
	if _, err := os.Stat("/etc/ste-panel.env"); err == nil {
		return "http://127.0.0.1:8090"
	}
	return "http://127.0.0.1:8080"
}

// runCLI treats standard flag help as successful command output. FlagSet.Parse
// writes the usage text before returning flag.ErrHelp; propagating that sentinel
// to main would make every subcommand's --help look like a failure.
func runCLI(base, token string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	err := run(base, token, args, stdin, stdout, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func usage() {
	fmt.Fprintln(os.Stderr, `stepanelctl — API-contract based automation CLI

Environment: STEPANEL_URL (native install listener when detected, otherwise http://127.0.0.1:8080), STEPANEL_TOKEN

Commands:
  install doctor|plan|status|resume|verify|report|confirm-external-login|acknowledge-recovery
  alerts configure email|webhook | alerts clear
  status | doctor [--production] [--json] | capabilities
    (doctor without STEPANEL_TOKEN checks this host's installation only)
  sites list | site inspect NAME | site create --site NAME [--template `+strings.Join(siteTemplateNames, "|")+`]
  backup list [--site NAME] | backup create --site NAME [--include-databases] [--wait]
  restore files|database|staging ... (live restores require exact confirmation)
  migration inspect --file ARCHIVE | migration plan --upload-id ID --username NAME [--restore-databases] | migration import --upload-id ID --username NAME --confirm IMPORT --preview-token TOKEN
  diagnostics collect --output FILE
  provision apply --file PLAN.json [--wait]
  jobs list | jobs watch ID
  completion bash|zsh|fish

All mutations call the same authenticated API operations as the dashboard.
Use a scoped bearer token; the server enforces authorization and admission.`)
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

// commandPath remains useful to callers building simple read-only automation
// without invoking the command dispatcher.
func commandPath(args []string) (string, bool) {
	switch {
	case len(args) == 1 && args[0] == "status":
		return "/readyz", true
	case len(args) == 1 && args[0] == "doctor":
		return "/api/v1/admin/production-readiness", true
	case len(args) == 2 && args[0] == "doctor" && args[1] == "--production":
		return "/api/v1/admin/production-readiness", true
	case len(args) == 2 && args[0] == "doctor" && args[1] == "--json":
		return "/api/v1/admin/production-readiness", true
	case len(args) == 3 && args[0] == "doctor" && ((args[1] == "--production" && args[2] == "--json") || (args[1] == "--json" && args[2] == "--production")):
		return "/api/v1/admin/production-readiness", true
	case len(args) == 1 && args[0] == "capabilities":
		return "/api/v1/capabilities", true
	case len(args) == 2 && args[0] == "sites" && args[1] == "list":
		return "/api/v1/sites/overview", true
	case len(args) == 3 && args[0] == "site" && args[1] == "inspect" && args[2] != "":
		return "/api/v1/sites/overview/" + urlPath(args[2]), true
	case len(args) == 2 && args[0] == "jobs" && args[1] == "list":
		return "/api/v1/jobs", true
	case len(args) == 3 && args[0] == "jobs" && args[1] == "watch" && args[2] != "":
		return "/api/v1/jobs/" + urlPath(args[2]), true
	default:
		return "", false
	}
}

func run(base, token string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		usage()
		return nil
	}
	if args[0] == "completion" {
		if len(args) != 2 {
			return errors.New("usage: stepanelctl completion bash|zsh|fish")
		}
		return writeCompletion(args[1], stdout)
	}
	if args[0] == "install" {
		return runInstallationCommand(args[1:], base, token, stdin, stdout, stderr)
	}
	if args[0] == "alerts" {
		return runAlertsCommand(args[1:], stdin, stdout, stderr)
	}
	if args[0] == "doctor" && strings.TrimSpace(token) == "" && !helpRequested(args[1:]) {
		return doctorWithoutToken(args[1:], stdout)
	}
	c := stepanel.New(base, token)
	ctx := context.Background()
	switch args[0] {
	case "status":
		return get(c, ctx, "/readyz", stdout)
	case "capabilities":
		return getOperation(c, ctx, "getCapabilities", stdout)
	case "doctor":
		return doctor(c, ctx, args[1:], stdout, stderr)
	case "sites":
		if len(args) == 2 && args[1] == "list" {
			return getOperation(c, ctx, "listSites", stdout)
		}
	case "site":
		if len(args) >= 3 && args[1] == "inspect" {
			_, p, _ := stepanel.OperationPath("inspectSite")
			return get(c, ctx, p+urlPath(args[2]), stdout)
		}
		if len(args) >= 2 && args[1] == "create" {
			return createSite(c, ctx, args[2:], stdin, stdout)
		}
	case "backup":
		if len(args) >= 2 && args[1] == "list" {
			fs := flag.NewFlagSet("backup list", flag.ContinueOnError)
			fs.SetOutput(stderr)
			site := fs.String("site", "", "site filter")
			if err := fs.Parse(args[2:]); err != nil {
				return err
			}
			_, p, _ := stepanel.OperationPath("listBackups")
			if *site != "" {
				p += "?site=" + urlQuery(*site)
			}
			return get(c, ctx, p, stdout)
		}
		if len(args) >= 2 && args[1] == "create" {
			return createBackup(c, ctx, args[2:], stdout)
		}
	case "restore":
		if len(args) >= 2 && args[1] == "staging" {
			return restoreStaging(c, ctx, args[2:], stdin, stdout)
		}
		if len(args) >= 2 && (args[1] == "files" || args[1] == "database") {
			return restoreLive(c, ctx, args[1], args[2:], stdout)
		}
	case "migration":
		if len(args) >= 2 && args[1] == "inspect" {
			return migrationInspect(c, ctx, args[2:], stdout)
		}
		if len(args) >= 2 && args[1] == "plan" {
			return migrationPlan(c, ctx, args[2:], stdout)
		}
		if len(args) >= 2 && args[1] == "import" {
			return migrationImport(c, ctx, args[2:], stdout)
		}
	case "diagnostics":
		if len(args) >= 2 && args[1] == "collect" {
			return collectDiagnostics(c, ctx, args[2:], stdout)
		}
	case "provision":
		if len(args) >= 2 && args[1] == "apply" {
			return provision(c, ctx, args[2:], stdout)
		}
	case "jobs":
		if len(args) == 2 && args[1] == "list" {
			return getOperation(c, ctx, "listJobs", stdout)
		}
		if len(args) == 3 && args[1] == "watch" {
			return watch(c, ctx, args[2], stdout)
		}
	}
	return fmt.Errorf("unsupported command; run stepanelctl help")
}

// siteTemplateNames lists the templates POST /api/sites accepts, for help
// text and flag validation. The server remains the authority.
var siteTemplateNames = []string{"php", "wordpress", "git", "node"}

// deployingSiteTemplates are the templates whose creation queues a
// deployment that --wait must also follow.
var deployingSiteTemplates = map[string]bool{"git": true, "node": true}

func createSite(c *stepanel.Client, ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("site create", flag.ContinueOnError)
	site := fs.String("site", "", "site name")
	template := fs.String("template", "php", strings.Join(siteTemplateNames, ", "))
	domain := fs.String("domain", "", "WordPress or Node domain")
	repository := fs.String("repository", "", "git: public HTTPS .git repository URL")
	ref := fs.String("ref", "", "git: branch, tag, or commit (default main)")
	nodeVersion := fs.String("node-version", "", "node: Node.js version, for example 22.11.0")
	port := fs.Int("port", 0, "node: application port")
	backend := fs.String("backend", "", "node: application's local http URL")
	title := fs.String("title", "", "WordPress title")
	user := fs.String("admin-user", "", "WordPress administrator")
	email := fs.String("admin-email", "", "WordPress administrator email")
	passwordStdin := fs.Bool("admin-password-stdin", false, "read WordPress admin password from stdin")
	key := fs.String("idempotency-key", "", "stable retry key")
	wait := fs.Bool("wait", false, "wait for durable job completion")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *site == "" {
		return errors.New("site create requires --site")
	}
	payload := map[string]any{"site": *site, "template": *template}
	if *template == "wordpress" {
		if !*passwordStdin {
			return errors.New("WordPress provisioning requires --admin-password-stdin")
		}
		p, err := io.ReadAll(io.LimitReader(stdin, 130))
		if err != nil {
			return err
		}
		pass := strings.TrimRight(string(p), "\r\n")
		if len(pass) < 20 || len(pass) > 128 {
			return errors.New("password from stdin must be 20–128 bytes")
		}
		payload["domain"], payload["title"], payload["admin_user"], payload["admin_email"], payload["admin_password"] = *domain, *title, *user, *email, pass
	}
	switch *template {
	case "git":
		if *repository == "" {
			return errors.New("a git site requires --repository")
		}
		payload["repository"] = *repository
		if *ref != "" {
			payload["ref"] = *ref
		}
	case "node":
		if *domain == "" || *nodeVersion == "" || *port == 0 || *backend == "" {
			return errors.New("a node site requires --domain, --node-version, --port, and --backend")
		}
		payload["domain"], payload["node_version"], payload["port"], payload["backend"] = *domain, *nodeVersion, *port, *backend
	}
	if !slices.Contains(siteTemplateNames, *template) {
		return fmt.Errorf("unsupported --template %q; use one of %s", *template, strings.Join(siteTemplateNames, ", "))
	}
	resp, err := c.JSONOperation(ctx, "createSite", payload, keyHeader(*key))
	if err != nil {
		return err
	}
	if !*wait {
		return emit(resp, out)
	}
	jobID, err := emitAccepted(resp, out)
	if err != nil {
		return err
	}
	final, err := watchJob(c, ctx, jobID, out)
	if err != nil || !deployingSiteTemplates[*template] {
		return err
	}
	// A git or node creation queues its deployment; --wait succeeds only
	// when that deployment also completes.
	var created struct {
		Output struct {
			DeploymentJobID string `json:"deployment_job_id"`
		} `json:"output"`
	}
	if err := json.Unmarshal(final, &created); err != nil {
		return fmt.Errorf("decode site creation result: %w", err)
	}
	if created.Output.DeploymentJobID == "" {
		return errors.New("the site was created but its result names no deployment job; deploy the site before relying on it")
	}
	_, err = watchJob(c, ctx, created.Output.DeploymentJobID, out)
	return err
}

func createBackup(c *stepanel.Client, ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("backup create", flag.ContinueOnError)
	site := fs.String("site", "", "site name")
	db := fs.Bool("include-databases", false, "include managed database dumps")
	wait := fs.Bool("wait", false, "wait for durable job completion")
	key := fs.String("idempotency-key", "", "stable retry key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *site == "" {
		return errors.New("backup create requires --site")
	}
	resp, err := c.JSONOperation(ctx, "createBackup", map[string]any{"site": *site, "include_databases": *db}, keyHeader(*key))
	if err != nil {
		return err
	}
	if *wait {
		return emitAndWatch(c, ctx, resp, out)
	}
	return emit(resp, out)
}

func restoreStaging(c *stepanel.Client, ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("restore staging", flag.ContinueOnError)
	backup := fs.String("backup", "", "verified backup directory/name")
	site := fs.String("site", "", "new staging site name")
	domain := fs.String("domain", "", "staging domain")
	source := fs.String("source-site", "", "source site")
	db := fs.String("database", "", "dump name to restore")
	targetDB := fs.String("target-database", "", "new managed staging database")
	targetUser := fs.String("target-user", "", "new database user")
	passwordStdin := fs.Bool("target-password-stdin", false, "read target database password from stdin")
	wait := fs.Bool("wait", false, "wait for durable job completion")
	key := fs.String("idempotency-key", "", "stable retry key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *backup == "" || *site == "" || *domain == "" {
		return errors.New("restore staging requires --backup, --site, and --domain")
	}
	payload := map[string]any{"backup": *backup, "site": *site, "domain": *domain}
	if *source != "" {
		payload["source_site"] = *source
	}
	if *db != "" {
		payload["database"] = *db
	}
	if *targetDB != "" {
		payload["target_database"] = *targetDB
	}
	if *targetUser != "" {
		payload["target_user"] = *targetUser
	}
	if *passwordStdin {
		p, e := io.ReadAll(io.LimitReader(stdin, 4097))
		if e != nil {
			return e
		}
		payload["target_password"] = strings.TrimRight(string(p), "\r\n")
	}
	resp, err := c.JSONOperation(ctx, "restoreBackupToStaging", payload, keyHeader(*key))
	if err != nil {
		return err
	}
	if *wait {
		return emitAndWatch(c, ctx, resp, out)
	}
	return emit(resp, out)
}

func restoreLive(c *stepanel.Client, ctx context.Context, mode string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("restore "+mode, flag.ContinueOnError)
	backup := fs.String("backup", "", "verified backup name")
	site := fs.String("site", "", "target site")
	database := fs.String("database", "", "managed database to restore (database mode)")
	confirm := fs.String("confirm", "", "exact confirmation: RESTORE_FILES or RESTORE_DATABASE")
	key := fs.String("idempotency-key", "", "stable retry key")
	wait := fs.Bool("wait", false, "wait for durable job completion")
	if err := fs.Parse(args); err != nil {
		return err
	}
	expected := "RESTORE_FILES"
	op := "restoreBackupFiles"
	body := map[string]any{"backup": *backup, "site": *site}
	if mode == "database" {
		expected = "RESTORE_DATABASE"
		op = "restoreBackupDatabase"
		if *database == "" {
			return errors.New("restore database requires --database")
		}
		body["database"] = *database
	}
	if *backup == "" || *site == "" || *confirm != expected {
		return fmt.Errorf("restore %s requires --backup, --site, and --confirm %s", mode, expected)
	}
	body["confirm"] = *confirm
	resp, err := c.JSONOperation(ctx, op, body, keyHeader(*key))
	if err != nil {
		return err
	}
	if *wait {
		return emitAndWatch(c, ctx, resp, out)
	}
	return emit(resp, out)
}

func migrationInspect(c *stepanel.Client, ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("migration inspect", flag.ContinueOnError)
	file := fs.String("file", "", "cPanel archive file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("migration inspect requires --file")
	}
	f, err := os.Open(*file)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	resp, err := c.UploadOperation(ctx, "inspectMigrationArchive", "backup", filepath.Base(*file), f, info.Size(), nil)
	if err != nil {
		return err
	}
	return emit(resp, out)
}

func migrationImport(c *stepanel.Client, ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("migration import", flag.ContinueOnError)
	upload := fs.String("upload-id", "", "ID returned by migration inspect")
	username := fs.String("username", "", "target account")
	confirm := fs.String("confirm", "", "must be IMPORT")
	previewToken := fs.String("preview-token", "", "signed token returned by migration plan")
	db := fs.Bool("restore-databases", false, "restore included databases")
	key := fs.String("idempotency-key", "", "stable retry key")
	wait := fs.Bool("wait", false, "wait for durable job completion")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *upload == "" || *username == "" || *confirm != "IMPORT" || *previewToken == "" {
		return errors.New("migration import requires --upload-id, --username, --confirm IMPORT, and --preview-token from migration plan")
	}
	fields := map[string]string{"upload_id": *upload, "username": *username, "confirm": *confirm, "destination_preview_token": *previewToken}
	if *db {
		fields["restore_databases"] = "on"
	}
	headers := keyHeader(*key)
	resp, err := c.MultipartOperation(ctx, "importMigrationArchive", fields, headers)
	if err != nil {
		return err
	}
	if *wait {
		return emitAndWatch(c, ctx, resp, out)
	}
	return emit(resp, out)
}

func migrationPlan(c *stepanel.Client, ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("migration plan", flag.ContinueOnError)
	upload := fs.String("upload-id", "", "ID returned by migration inspect")
	username := fs.String("username", "", "target account")
	databases := fs.Bool("restore-databases", false, "include the inspected database dumps")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *upload == "" || *username == "" {
		return errors.New("migration plan requires --upload-id and --username")
	}
	resp, err := c.JSONOperation(ctx, "planMigrationDestination", map[string]any{"upload_id": *upload, "username": *username, "restore_databases": *databases}, nil)
	if err != nil {
		return err
	}
	return emit(resp, out)
}

func collectDiagnostics(c *stepanel.Client, ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("diagnostics collect", flag.ContinueOnError)
	dest := fs.String("output", "stepanel-support.zip", "destination ZIP")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resp, err := c.DoOperation(ctx, "collectSupportBundle", nil, "", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.Status < 200 || resp.Status >= 300 {
		return responseError(resp)
	}
	f, err := os.OpenFile(*dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	copied, copyErr := io.Copy(f, io.LimitReader(resp.Body, (512<<20)+1))
	if copyErr == nil && copied > 512<<20 {
		copyErr = errors.New("support bundle exceeds 512 MiB output limit")
	}
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(*dest)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(*dest)
		return closeErr
	}
	_, err = fmt.Fprintf(out, "redacted diagnostics saved to %s (request %s)\n", *dest, resp.RequestID)
	return err
}

type provisionPlan struct {
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	Sites          []struct {
		Site          string `json:"site"`
		Template      string `json:"template"`
		Domain        string `json:"domain,omitempty"`
		Title         string `json:"title,omitempty"`
		AdminUser     string `json:"admin_user,omitempty"`
		AdminEmail    string `json:"admin_email,omitempty"`
		AdminPassword string `json:"admin_password,omitempty"`
	} `json:"sites"`
}

func provision(c *stepanel.Client, ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("provision apply", flag.ContinueOnError)
	file := fs.String("file", "", "JSON provisioning plan")
	wait := fs.Bool("wait", false, "wait for each site job")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("provision apply requires --file")
	}
	info, err := os.Stat(*file)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		return errors.New("provision plan contains secrets; restrict its permissions to 0600")
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	var plan provisionPlan
	if err = json.Unmarshal(data, &plan); err != nil {
		return err
	}
	if len(plan.Sites) == 0 {
		return errors.New("provision plan has no sites")
	}
	for _, s := range plan.Sites {
		if strings.TrimSpace(s.Site) == "" {
			return errors.New("every provisioned site requires site")
		}
		payload := map[string]any{"site": s.Site, "template": s.Template}
		if s.Template == "wordpress" {
			payload["domain"], payload["title"], payload["admin_user"], payload["admin_email"], payload["admin_password"] = s.Domain, s.Title, s.AdminUser, s.AdminEmail, s.AdminPassword
		}
		resp, err := c.JSONOperation(ctx, "createSite", payload, keyHeader(plan.IdempotencyKey))
		if err != nil {
			return fmt.Errorf("provision %s: %w", s.Site, err)
		}
		if *wait {
			if err = emitAndWatch(c, ctx, resp, out); err != nil {
				return err
			}
		} else if err = emit(resp, out); err != nil {
			return err
		}
	}
	return nil
}

func get(c *stepanel.Client, ctx context.Context, p string, out io.Writer) error {
	r, e := c.Do(ctx, http.MethodGet, p, nil, "", nil)
	if e != nil {
		return e
	}
	return emit(r, out)
}

func getOperation(c *stepanel.Client, ctx context.Context, operationID string, out io.Writer) error {
	r, err := c.DoOperation(ctx, operationID, nil, "", nil)
	if err != nil {
		return err
	}
	return emit(r, out)
}

type readinessReport struct {
	IsProduction  bool             `json:"is_production"`
	OverallStatus string           `json:"overall_status"`
	Checks        []readinessCheck `json:"checks"`
}

type readinessCheck struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Severity    string `json:"severity"`
	Message     string `json:"message,omitempty"`
	Remediation string `json:"remediation,omitempty"`
}

func helpRequested(args []string) bool {
	for _, arg := range args {
		if arg == "-h" || arg == "-help" || arg == "--help" {
			return true
		}
	}
	return false
}

// hostDoctor runs the checks that need no API token: installation state,
// services and local routes. It is a variable so tests do not touch the host.
var hostDoctor = func(out io.Writer) error {
	state, err := readInstallationState()
	if err != nil {
		return err
	}
	return runInstallationStatus(state, func() []installationCheck {
		return append(verifyInstallation(state), verifyInstallationApplicationProgress("", "")...)
	}, out)
}

// doctorWithoutToken is what a fresh server gets: no API token exists yet,
// so calling the readiness API would only fail with an authentication or
// connection error. Run the host checks instead and say how to get the
// full report.
func doctorWithoutToken(args []string, out io.Writer) error {
	for _, arg := range args {
		if arg == "--json" || arg == "-json" {
			return errors.New("stepanelctl doctor --json reads the panel's readiness report and needs STEPANEL_TOKEN set to an administrator API token with admin:read scope (create one in the panel under Security → Temporary read-only API access). For host checks without a token, run: sudo stepanelctl doctor")
		}
	}
	fmt.Fprintln(out, "No STEPANEL_TOKEN is set, so this checks this host's installation only.")
	fmt.Fprintln(out, "For the panel's full readiness report, create a read-only token in the panel under Security → Temporary read-only API access, then run:")
	fmt.Fprintln(out, "  STEPANEL_URL=http://127.0.0.1:8090 STEPANEL_TOKEN=... stepanelctl doctor")
	fmt.Fprintln(out)
	return hostDoctor(out)
}

func doctor(c *stepanel.Client, ctx context.Context, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(errOut)
	jsonOutput := fs.Bool("json", false, "write the readiness report as JSON")
	_ = fs.Bool("production", false, "check production readiness (the default)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: stepanelctl doctor [--production] [--json]")
	}

	response, err := c.DoOperation(ctx, "checkProductionReadiness", nil, "", nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.Status < 200 || response.Status >= 300 {
		return responseError(response)
	}
	const maxDoctorResponse = 1 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDoctorResponse+1))
	if err != nil {
		return fmt.Errorf("read readiness report: %w", err)
	}
	if len(body) > maxDoctorResponse {
		return errors.New("readiness report exceeds 1 MiB limit")
	}
	var report readinessReport
	if err := json.Unmarshal(body, &report); err != nil {
		return fmt.Errorf("decode readiness report: %w", err)
	}
	if *jsonOutput {
		if _, err := out.Write(append(body, '\n')); err != nil {
			return err
		}
	} else {
		if err := renderReadinessReport(out, report); err != nil {
			return err
		}
	}
	if readinessReportFailed(report) {
		return fmt.Errorf("readiness is %s", report.OverallStatus)
	}
	return nil
}

func renderReadinessReport(out io.Writer, report readinessReport) error {
	mode := "development mode"
	if report.IsProduction {
		mode = "production mode"
	}
	status := strings.ToUpper(report.OverallStatus)
	if status == "" {
		status = "UNKNOWN"
	}
	if _, err := fmt.Fprintf(out, "StePanel readiness: %s (%s)\n", status, mode); err != nil {
		return err
	}
	for _, check := range report.Checks {
		label := strings.ToUpper(check.Status)
		if label == "" {
			label = "UNKNOWN"
		}
		if _, err := fmt.Fprintf(out, "\n[%s] %s\n", label, check.Name); err != nil {
			return err
		}
		if check.Message != "" {
			if _, err := fmt.Fprintf(out, "  %s\n", check.Message); err != nil {
				return err
			}
		}
		if check.Remediation != "" {
			if _, err := fmt.Fprintf(out, "  Next: %s\n", check.Remediation); err != nil {
				return err
			}
		}
	}
	return nil
}

func readinessReportFailed(report readinessReport) bool {
	switch report.OverallStatus {
	case "healthy", "degraded":
		return false
	default:
		return true
	}
}

func emit(r *stepanel.Response, out io.Writer) error {
	defer r.Body.Close()
	if r.Status < 200 || r.Status >= 300 {
		return responseError(r)
	}
	_, e := io.Copy(out, io.LimitReader(r.Body, 8<<20))
	if e == nil {
		_, e = io.WriteString(out, "\n")
	}
	return e
}
func responseError(r *stepanel.Response) error {
	defer r.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	return fmt.Errorf("StePanel returned HTTP %d (request %s): %s", r.Status, r.RequestID, strings.TrimSpace(string(body)))
}
func watch(c *stepanel.Client, ctx context.Context, id string, out io.Writer) error {
	_, err := watchJob(c, ctx, id, out)
	return err
}

// watchJob waits for a durable job and returns its final status body.
func watchJob(c *stepanel.Client, ctx context.Context, id string, out io.Writer) ([]byte, error) {
	return watchPathBody(c, ctx, "/api/v1/jobs/"+urlPath(id), out)
}

func emitAndWatch(c *stepanel.Client, ctx context.Context, r *stepanel.Response, out io.Writer) error {
	jobID, err := emitAccepted(r, out)
	if err != nil {
		return err
	}
	return watch(c, ctx, jobID, out)
}

// emitAccepted prints an accepted operation response and returns its job ID.
func emitAccepted(r *stepanel.Response, out io.Writer) (string, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if r.Status < 200 || r.Status >= 300 {
		return "", fmt.Errorf("StePanel returned HTTP %d (request %s): %s", r.Status, r.RequestID, strings.TrimSpace(string(body)))
	}
	if _, err = out.Write(append(body, '\n')); err != nil {
		return "", err
	}
	var accepted struct {
		JobID string `json:"job_id"`
	}
	if err = json.Unmarshal(body, &accepted); err != nil {
		return "", err
	}
	if accepted.JobID == "" {
		return "", errors.New("response did not include a durable job_id")
	}
	return accepted.JobID, nil
}
func watchPath(c *stepanel.Client, ctx context.Context, p string, out io.Writer) error {
	_, err := watchPathBody(c, ctx, p, out)
	return err
}
func watchPathBody(c *stepanel.Client, ctx context.Context, p string, out io.Writer) ([]byte, error) {
	deadline := time.NewTimer(24 * time.Hour)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		r, err := c.Do(ctx, http.MethodGet, p, nil, "", nil)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		r.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if r.Status < 200 || r.Status >= 300 {
			return nil, fmt.Errorf("job status HTTP %d (request %s): %s", r.Status, r.RequestID, strings.TrimSpace(string(body)))
		}
		var job struct {
			State string `json:"state"`
		}
		if err = json.Unmarshal(body, &job); err != nil {
			return nil, err
		}
		switch job.State {
		case "completed", "failed", "dead-letter", "cancelled":
			_, err = out.Write(append(body, '\n'))
			if job.State != "completed" && err == nil {
				return body, fmt.Errorf("job ended in state %s", job.State)
			}
			return body, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, errors.New("timed out waiting for job; it remains available through jobs watch")
		case <-ticker.C:
		}
	}
}
func keyHeader(key string) map[string]string {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	return map[string]string{"Idempotency-Key": strings.TrimSpace(key)}
}
func urlPath(v string) string {
	if v == "" || strings.ContainsAny(v, "/\\?#") {
		return "invalid"
	}
	return v
}
func urlQuery(v string) string { return url.QueryEscape(v) }

func writeCompletion(shell string, out io.Writer) error {
	content, ok := generatedCompletions[shell]
	if !ok {
		return errors.New("completion shell must be bash, zsh, or fish")
	}
	_, err := io.WriteString(out, content)
	return err
}
