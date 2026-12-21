package stepanel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	passwordvalidation "github.com/cyberducttape/StePanel/internal/password"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
	"github.com/cyberducttape/StePanel/internal/sitelayout"
)

// Site creation publishes a new, isolated site from a template. It follows
// the lifecycle contract in docs/V1_PRODUCTION_GATES.md (Gate 1): the
// template is written into SiteManager staging, the root broker creates the
// site account and PHP-FPM pool (stepanel-sitectl prepare), SiteManager
// activates the staged tree, and the broker seals ownership. A SiteTransaction
// journal makes an interrupted creation roll back on startup.
//
// Blank PHP creation leaves routing to POST /api/sites/deploy. WordPress
// creation is an end-to-end durable workflow and also provisions a managed
// database, publishes the domain route, configures TLS, and records a first
// database-inclusive recovery point.

// siteTemplate fills a staged public root for a new site.
type siteTemplate struct {
	description string
	populate    func(ctx context.Context, a *App, site, staging string) error
}

var siteTemplates = map[string]siteTemplate{
	"php":       {description: "blank PHP site", populate: populateBlankPHPSite},
	"wordpress": {description: "new WordPress site", populate: populateEmptyWordPressSite},
	// A Git site starts empty and its deployment fills it. A Node site
	// starts with a dependency-free starter application, so the deployment
	// that follows creation has something to run (site_creation_deployment.go).
	"git":  {description: "new Git-deployed site", populate: populateEmptyWordPressSite},
	"node": {description: "new Node.js site", populate: populateNodeStarterSite},
}

type wordpressProvisioningCapability struct {
	Available bool     `json:"available"`
	Reasons   []string `json:"reasons"`
}

func (a *App) siteCapabilities(w http.ResponseWriter, r *http.Request) {
	if !a.requireCustomerScope(w, r, "site:read") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"wordpress_provisioning": a.wordpressProvisioningCapability(),
	})
}

// wordpressProvisioningCapability reports exactly the host gates enforced by
// siteCreate, so onboarding and API clients do not recommend an impossible flow.
func (a *App) wordpressProvisioningCapability() wordpressProvisioningCapability {
	capability := wordpressProvisioningCapability{Available: true, Reasons: []string{}}
	addReason := func(ok bool, reason string) {
		if !ok {
			capability.Available = false
			capability.Reasons = append(capability.Reasons, reason)
		}
	}
	addReason(a.Config.DBEngine != "postgresql", "WordPress requires MySQL or MariaDB; the selected database engine is PostgreSQL.")
	addReason(a.Config.WebServer == "caddy" || a.Config.WebServer == "apache", "WordPress provisioning requires Caddy or Apache; OpenLiteSpeed is not supported.")
	addReason(a.Config.WebRoot != "", "The site web root is not configured. Configure the host web root before provisioning WordPress.")
	addReason(commandAvailable(a.Config.DBCtl), "The managed database helper is unavailable. Install or repair stepanel-dbctl.")
	addReason(commandAvailable(a.Config.WPCLI), "WP-CLI is unavailable. Install or configure the managed WP-CLI executable.")
	addReason(a.Config.BackupRoot != "", "The backup root is not configured. Configure verified backup storage before provisioning WordPress.")
	addReason(a.Schedules != nil, "The backup scheduler is unavailable. Repair the backup schedule store before provisioning WordPress.")
	capacityLedgerReady := !a.Config.Production
	if a.Config.Production {
		a.capacityInitMu.Lock()
		capacityLedgerReady = a.capacity != nil && a.capacity.db != nil
		a.capacityInitMu.Unlock()
	}
	addReason(capacityLedgerReady, "The durable backup capacity ledger is unavailable. Repair control-plane storage before provisioning WordPress.")
	if a.Config.WebServer == "apache" {
		addReason(commandAvailable(a.Config.Certbot), "Apache WordPress provisioning requires the managed Certbot helper.")
	}
	addReason(a.Routes != nil, "Durable route state is unavailable. Repair the control-plane database before provisioning WordPress.")
	return capability
}

var wordpressAdminUserPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,60}$`)

func populateEmptyWordPressSite(_ context.Context, _ *App, _ string, _ string) error { return nil }

// blankPHPIndex is the placeholder page of a blank PHP site. It shows that
// PHP is executing for the site and names no product or domain.
const blankPHPIndex = `<?php
// Placeholder page created with the site. Replace it with your application.
$phpVersion = htmlspecialchars(PHP_VERSION, ENT_QUOTES, 'UTF-8');
?>
<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>Site ready</title></head>
<body>
<h1>This site is ready</h1>
<p>PHP <?= $phpVersion ?> is serving this page. Upload your application to replace it.</p>
</body>
</html>
`

func populateBlankPHPSite(_ context.Context, _ *App, _ string, staging string) error {
	root, err := os.OpenRoot(staging)
	if err != nil {
		return fmt.Errorf("open site staging: %w", err)
	}
	defer root.Close()
	file, err := root.OpenFile("index.php", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create index.php: %w", err)
	}
	if _, err := file.WriteString(blankPHPIndex); err != nil {
		_ = file.Close()
		return fmt.Errorf("write index.php: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync index.php: %w", err)
	}
	return file.Close()
}

// nodeStarterPackage and nodeStarterServer are the starter application of a
// new Node.js site: no dependencies, listening on the port the application
// unit sets in PORT. They name no product or domain.
const nodeStarterPackage = `{
  "name": "starter-application",
  "version": "1.0.0",
  "private": true,
  "description": "Starter application created with the site. Replace it with your own.",
  "scripts": {
    "start": "node server.js"
  }
}
`

const nodeStarterServer = `'use strict';
// Starter application created with the site. Replace it with your own; keep
// listening on the port in the PORT environment variable.
const http = require('node:http');

const port = Number(process.env.PORT);
if (!Number.isInteger(port) || port < 1 || port > 65535) {
  console.error('PORT must be set to the application port.');
  process.exit(1);
}

http.createServer((req, res) => {
  res.writeHead(200, { 'Content-Type': 'text/plain; charset=utf-8' });
  res.end('This application is running.\n');
}).listen(port, '127.0.0.1', () => {
  console.log('Listening on 127.0.0.1:' + port);
});
`

func populateNodeStarterSite(_ context.Context, _ *App, _ string, staging string) error {
	root, err := os.OpenRoot(staging)
	if err != nil {
		return fmt.Errorf("open site staging: %w", err)
	}
	defer root.Close()
	for _, file := range []struct{ name, content string }{{"package.json", nodeStarterPackage}, {"server.js", nodeStarterServer}} {
		if err := writeNewStagedFile(root, file.name, file.content); err != nil {
			return err
		}
	}
	return nil
}

// writeNewStagedFile creates name in a staging root and syncs it.
func writeNewStagedFile(root *os.Root, name, content string) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	if _, err := file.WriteString(content); err != nil {
		_ = file.Close() // best-effort: the write already failed and staging is discarded
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close() // best-effort: the sync already failed and staging is discarded
		return fmt.Errorf("sync %s: %w", name, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	return nil
}

func wordpressDatabaseName(site string) string {
	digest := sha256.Sum256([]byte(site))
	stem := strings.NewReplacer("-", "_").Replace(strings.Trim(safeUser(site), "_-"))
	return "spwp_" + stem + "_" + hex.EncodeToString(digest[:8])
}

func wordpressDatabaseUser(site string) string {
	digest := sha256.Sum256([]byte(site))
	stem := strings.NewReplacer("-", "_").Replace(strings.Trim(safeUser(site), "_-"))
	if len(stem) > 12 {
		stem = stem[:12]
	}
	return "wp_" + stem + "_" + hex.EncodeToString(digest[:8])
}

func randomWordPressDBPassword() (string, error) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#%^*_=+.,:-"
	var entropy [40]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	password := make([]byte, len(entropy))
	for i, value := range entropy {
		password[i] = alphabet[int(value)%len(alphabet)]
	}
	return string(password), nil
}

func (a *App) provisionWordPressOnNewSite(ctx context.Context, req durableSiteCreationRequest, _ SiteCapability, txn *SiteTransaction) error {
	if req.WordPress == nil || txn == nil {
		return errors.New("WordPress provisioning intent is missing")
	}
	if a.Config.DBEngine == "postgresql" {
		return errors.New("new WordPress provisioning currently requires MySQL or MariaDB")
	}
	database, username := wordpressDatabaseName(req.Site), wordpressDatabaseUser(req.Site)
	if err := txn.TrackDatabase(ManagedDatabase{Name: database, User: username, Kind: "panel"}); err != nil {
		return fmt.Errorf("record WordPress database recovery intent: %w", err)
	}
	password, err := randomWordPressDBPassword()
	if err != nil {
		return fmt.Errorf("generate WordPress database credential: %w", err)
	}
	if _, err := runDatabaseHelperContext(ctx, a.Config, time.Minute, password, "provision", database, username, req.Site, "utf8mb4"); err != nil {
		return fmt.Errorf("create isolated WordPress database and user: %w", err)
	}
	wp := func(action string, extra rootbroker.WordPressRequest) error {
		extra.Action, extra.Site = action, req.Site
		if _, err := runWordPress(ctx, a.Config, extra); err != nil {
			return fmt.Errorf("WordPress %s: %w", action, err)
		}
		return nil
	}
	if err := wp("core-download", rootbroker.WordPressRequest{}); err != nil {
		return err
	}
	dbHost := strings.TrimSpace(a.Config.DBHost)
	if dbHost == "" {
		dbHost = "localhost"
	}
	if err := wp("config-create", rootbroker.WordPressRequest{DBName: database, DBUser: username, DBHost: dbHost, DBPrefix: "wp_", Secret: password}); err != nil {
		return fmt.Errorf("write protected WordPress database configuration: %w", err)
	}
	for _, setting := range []struct{ name, value string }{
		{"DISALLOW_FILE_EDIT", "true"},
		{"FORCE_SSL_ADMIN", "true"},
		{"WP_AUTO_UPDATE_CORE", "true"},
		{"WP_DEBUG", "false"},
		{"WP_DEBUG_DISPLAY", "false"},
		{"WP_ENVIRONMENT_TYPE", "production"},
	} {
		if err := wp("config-set", rootbroker.WordPressRequest{Name: setting.name, Value: setting.value}); err != nil {
			return fmt.Errorf("apply WordPress security setting %s: %w", setting.name, err)
		}
	}
	if _, err := runWordPress(ctx, a.Config, rootbroker.WordPressRequest{Action: "core-install", Site: req.Site, URL: "https://" + req.WordPress.Domain, Title: req.WordPress.Title, AdminUser: req.WordPress.AdminUser, AdminEmail: req.WordPress.AdminEmail, Secret: req.WordPress.AdminPassword}); err != nil {
		return fmt.Errorf("install WordPress: %w", err)
	}
	return nil
}

func (a *App) publishWordPressRoute(ctx context.Context, req durableSiteCreationRequest, txn *SiteTransaction) (string, error) {
	name := siteVHostConfigName(a.Config.WebServer, req.Site, req.WordPress.Domain)
	if err := txn.TrackRoute(name, req.WordPress.Domain); err != nil {
		return "", fmt.Errorf("record WordPress route recovery intent: %w", err)
	}
	if err := runVhostMutation(ctx, a.Config, "apply", req.Site, req.WordPress.Domain); err != nil {
		return "", fmt.Errorf("publish WordPress HTTPS route: %w", err)
	}
	if err := txn.MarkRouteApplied(name); err != nil {
		return "", fmt.Errorf("record WordPress route activation: %w", err)
	}
	if a.Routes != nil {
		if _, err := a.Routes.transition(name, req.Site, req.WordPress.Domain, "applied", ""); err != nil {
			return "", fmt.Errorf("persist WordPress route state: %w", err)
		}
	}
	if a.Config.WebServer == "caddy" {
		return "Caddy automatic HTTPS is configured; issuance requires public DNS and reachable ACME ports 80/443.", nil
	}
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
	if err != nil {
		return "", fmt.Errorf("configure certificate broker: %w", err)
	}
	response, err := client.IssueCertificate(ctx, req.WordPress.Domain, req.WordPress.AdminEmail)
	if err != nil {
		return "", fmt.Errorf("request Apache TLS certificate: %w", err)
	}
	if !response.OK {
		return "", fmt.Errorf("Apache TLS certificate issuance failed: %s", response.Error)
	}
	return "Apache certificate issued and HTTP redirects to HTTPS.", nil
}

// siteCreationTransactionKind marks recovery journals of site creation, whose
// rollback also removes the prepared site account (startup_recovery.go).
const siteCreationTransactionKind = "site.create"

type durableSiteCreationRequest struct {
	Site                 string `json:"site"`
	Template             string `json:"template"`
	Actor                string `json:"actor"`
	TenantID             string `json:"tenant_id,omitempty"`
	TenantBound          bool   `json:"tenant_bound,omitempty"`
	CustomerProvisioning bool   `json:"customer_provisioning,omitempty"`
	// Account, Kind and Directory place the site inside a hosting account's
	// home (ADR-0007). Empty means the legacy per-site layout, which only
	// runs without a control-plane placement database (unit tests, tooling).
	Account   string                     `json:"account,omitempty"`
	Kind      string                     `json:"kind,omitempty"`
	Directory string                     `json:"directory,omitempty"`
	WordPress *wordpressProvisionRequest `json:"wordpress,omitempty"`
	// ReservationGenerations bind confirmation and retry cleanup to the exact
	// tenant-owned claim instances admitted with this creation request.
	ReservationGenerations []domainClaimGeneration `json:"reservation_generations,omitempty"`
	// RequestDigest identifies the normalized request that queued the job,
	// so a retry with the same Idempotency-Key replays the original job
	// even after the site exists, and a different request is refused.
	RequestDigest string `json:"request_digest,omitempty"`
	// Deployment is the git or node template's deployment, queued by the
	// creation job before it commits (site_creation_deployment.go).
	Deployment *siteCreationDeploymentPlan `json:"deployment,omitempty"`
	// Committing is written just before the creation commits. A retry of
	// the same job whose site exists uses it to recognize its own committed
	// creation and return the recorded result.
	Committing *siteCreationCheckpoint `json:"committing,omitempty"`
}

// siteCreationRequestDigest is the SHA-256 of the normalized creation
// request and its requester. It deliberately excludes anything derived from
// current state (placement, existence), which changes once the job runs.
func siteCreationRequestDigest(actor string, fields ...string) string {
	digest := sha256.New()
	_, _ = digest.Write([]byte("stepanel-site-create-v1"))
	for _, field := range append([]string{actor}, fields...) {
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write([]byte(field))
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// scopedSiteCreationOperationKey prevents one tenant from using another
// tenant's idempotency key to replay or inspect that tenant's job. The
// durable queue still uses the site as its owner; only the idempotency key
// is scoped to the authenticated actor and tenant.
func scopedSiteCreationOperationKey(actor, tenant, key string) string {
	if key == "" {
		return ""
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte("stepanel-site-create-idempotency-v1"))
	for _, field := range []string{actor, tenant, key} {
		_, _ = digest.Write([]byte{0})
		_, _ = digest.Write([]byte(field))
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// replaySiteCreation answers a retried Idempotency-Key with the job it
// queued. It reports whether it wrote a response.
func (a *App) replaySiteCreation(w http.ResponseWriter, site, operationKey, digest, adminPassword string) bool {
	if a.Jobs == nil || operationKey == "" {
		return false
	}
	job, found, err := a.Jobs.IdempotentJob("site.create", site, operationKey)
	if err != nil {
		http.Error(w, "site creation state is unavailable", http.StatusServiceUnavailable)
		return true
	}
	if !found {
		return false
	}
	var queued durableSiteCreationRequest
	queuedPassword := ""
	if err := json.Unmarshal(job.Payload, &queued); err == nil && queued.WordPress != nil {
		queuedPassword = queued.WordPress.AdminPassword
	}
	if queued.RequestDigest == "" || subtle.ConstantTimeCompare([]byte(queued.RequestDigest), []byte(digest)) != 1 || subtle.ConstantTimeCompare([]byte(queuedPassword), []byte(adminPassword)) != 1 {
		// Name the operation this key already started. Only the client that
		// generated the key can present it, and the browser uses this to offer
		// opening that operation or deliberately starting a new request,
		// rather than retrying the conflicting key forever.
		writeJSON(w, http.StatusConflict, map[string]string{
			"error":      "A request to create this site was already accepted with different details, such as another WordPress password.",
			"code":       "idempotency_conflict",
			"job_id":     job.ID,
			"site":       site,
			"status_url": "/api/jobs/" + job.ID,
		})
		return true
	}
	response := map[string]string{"job_id": job.ID, "site": queued.Site, "template": queued.Template, "status_url": "/api/jobs/" + job.ID}
	if siteCreationDeploymentKind(queued.Template) != "" {
		response["deployment"] = "queued by the creation job when the site is ready; its job ID is deployment_job_id in the creation job's output"
	}
	if queued.Account != "" {
		placement := sitelayout.Placement{Site: queued.Site, Account: queued.Account, UnixUser: queued.Account, Kind: sitelayout.Kind(queued.Kind), Directory: queued.Directory}
		response["account"], response["kind"], response["document_root"] = queued.Account, queued.Kind, placement.DocRoot(a.Config.HomeRoot)
	}
	writeJSON(w, http.StatusAccepted, response)
	return true
}

type wordpressProvisionRequest struct {
	Domain        string `json:"domain"`
	Title         string `json:"title"`
	AdminUser     string `json:"admin_user"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`
}

func (req durableSiteCreationRequest) placement() (sitelayout.Placement, bool) {
	if req.Account == "" {
		return sitelayout.Placement{}, false
	}
	return sitelayout.Placement{Site: req.Site, Account: req.Account, UnixUser: req.Account, Kind: sitelayout.Kind(req.Kind), Directory: req.Directory}, true
}

// SiteCreationResult is the output of a completed site.create job.
type SiteCreationResult struct {
	Site               string    `json:"site"`
	Template           string    `json:"template"`
	PublicRoot         string    `json:"public_root"`
	NextSteps          []string  `json:"next_steps"`
	Database           string    `json:"database,omitempty"`
	Domain             string    `json:"domain,omitempty"`
	HTTPS              string    `json:"https,omitempty"`
	RecoveryPoint      string    `json:"recovery_point,omitempty"`
	RecoveryVerifiedAt time.Time `json:"recovery_verified_at,omitempty"`
	RecoverySHA256     string    `json:"recovery_sha256,omitempty"`
	RecoveryEvidence   string    `json:"recovery_evidence,omitempty"`
	BackupSchedule     string    `json:"backup_schedule,omitempty"`
	// DeploymentJobID is the git or node deployment this creation queued.
	DeploymentJobID string `json:"deployment_job_id,omitempty"`
}

// sites serves GET (list) and POST (create) on /api/sites.
func (a *App) sites(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		a.siteCreate(w, r)
		return
	}
	a.siteList(w, r)
}

func (a *App) siteCreate(w http.ResponseWriter, r *http.Request) {
	if !a.Auth.CSRF(r) {
		http.Error(w, "CSRF request required", http.StatusForbidden)
		return
	}
	admin := a.Auth.IsAdministrator(r)
	actor := a.Auth.UsernameForRequest(r)
	if !admin {
		if a.Accounts == nil || !a.Auth.HasRequiredCustomerScope(r, "site:deploy") {
			http.Error(w, "site creation is not permitted for this account", http.StatusForbidden)
			return
		}
		account, ok := a.Accounts.Get(actor)
		if !ok || accountRole(account) != "owner" || a.Accounts.TenantSuspended(actor) {
			http.Error(w, "only an active tenant owner may create sites", http.StatusForbidden)
			return
		}
	}
	operationKey, err := requestOperationKey(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	// Idempotency keys are client input, never authorization credentials.
	// Bind them to the caller and tenant before any replay/conflict lookup.
	tenantID, _ := a.requesterTenant(r)
	operationKey = scopedSiteCreationOperationKey(actor, tenantID, operationKey)
	var input struct {
		Site     string `json:"site"`
		Template string `json:"template"`
		// Account, Kind and Domain choose where the site lives (ADR-0007).
		Account       string `json:"account"`
		Kind          string `json:"kind"`
		Domain        string `json:"domain"`
		Title         string `json:"title"`
		AdminUser     string `json:"admin_user"`
		AdminEmail    string `json:"admin_email"`
		AdminPassword string `json:"admin_password"`
		// Repository and Ref are the git template's source.
		Repository string `json:"repository"`
		Ref        string `json:"ref"`
		// NodeVersion, Port and Backend configure the node template's
		// application; Domain is the route it publishes.
		NodeVersion string `json:"node_version"`
		Port        int    `json:"port"`
		Backend     string `json:"backend"`
	}
	if err := decodeJSON(w, r, 4096, &input); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	input.Site = strings.TrimSpace(input.Site)
	// A new name must not start with "-": a helper or tool that received it
	// as a bare argument would read it as an option.
	if !validSiteName(input.Site) || safeUser(input.Site) != input.Site || strings.HasPrefix(input.Site, "-") {
		http.Error(w, "invalid site name", http.StatusUnprocessableEntity)
		return
	}
	if input.Template == "" {
		input.Template = "php"
	}
	if _, ok := siteTemplates[input.Template]; !ok {
		http.Error(w, "unsupported site template", http.StatusUnprocessableEntity)
		return
	}
	// Resolve a retried Idempotency-Key before anything that depends on
	// current state: once the first request's job has created the site, a
	// retry must get that job back, not "site already exists".
	// The digest covers only non-secret fields; the administrator password
	// is compared with the queued job's own copy instead of being hashed.
	deploymentKind := siteCreationDeploymentKind(input.Template)
	deployment := siteCreationDeploymentInput{Repository: input.Repository, Ref: input.Ref, Domain: input.Domain, NodeVersion: input.NodeVersion, Port: input.Port, Backend: input.Backend}
	if deploymentKind != "" {
		if rejection := a.validateSiteCreationDeployment(r, input.Site, input.Template, &deployment); rejection != nil {
			writeDeploymentRejection(w, r, rejection)
			return
		}
		input.Domain = deployment.Domain
	}
	digestFields := []string{input.Site, input.Template, strings.TrimSpace(input.Account), strings.TrimSpace(input.Kind), strings.ToLower(strings.TrimSpace(input.Domain)), strings.TrimSpace(input.Title), strings.TrimSpace(input.AdminUser), strings.TrimSpace(input.AdminEmail)}
	requestDigest := siteCreationRequestDigest(a.Auth.AuditActor(r), append(digestFields, deployment.digestFields(input.Template)...)...)
	if a.replaySiteCreation(w, input.Site, operationKey, requestDigest, input.AdminPassword) {
		return
	}
	var wordpress *wordpressProvisionRequest
	if input.Template == "wordpress" {
		input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
		input.Title = strings.TrimSpace(input.Title)
		input.AdminUser = strings.TrimSpace(input.AdminUser)
		input.AdminEmail = strings.TrimSpace(input.AdminEmail)
		address, addressErr := mail.ParseAddress(input.AdminEmail)
		passwordErr := passwordvalidation.Validate(input.AdminPassword, 20)
		if !domainname.Valid(input.Domain) || input.Title == "" || len(input.Title) > 150 || strings.ContainsAny(input.Title, "\x00\r\n") || !wordpressAdminUserPattern.MatchString(input.AdminUser) || addressErr != nil || address.Address != input.AdminEmail || len(input.AdminEmail) > 254 || passwordErr != nil {
			http.Error(w, "WordPress requires a valid domain, title, administrator email and username, and a 20-72 byte administrator password", http.StatusUnprocessableEntity)
			return
		}
		if capability := a.wordpressProvisioningCapability(); !capability.Available {
			http.Error(w, strings.Join(capability.Reasons, " "), http.StatusServiceUnavailable)
			return
		}
		if !admin {
			tenant, _ := a.requesterTenant(r)
			verifyCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			verifyErr := a.verifyCustomerDomain(verifyCtx, input.Site, input.Domain, tenant)
			cancel()
			if verifyErr != nil {
				http.Error(w, "verify the site's domain ownership before WordPress provisioning", http.StatusConflict)
				return
			}
			// A new site's domain is claimed and verified before the site
			// exists (a reservation, domainClaimAccess); that claim must be
			// this customer's tenant's own.
			claimTenant, claimed := a.Domains.tenantOf(input.Site, input.Domain)
			if !claimed || claimTenant != tenant && !a.Accounts.OwnsSite(actor, input.Site) {
				http.Error(w, "the domain claim belongs to another account", http.StatusConflict)
				return
			}
		}
		wordpress = &wordpressProvisionRequest{Domain: input.Domain, Title: input.Title, AdminUser: input.AdminUser, AdminEmail: input.AdminEmail, AdminPassword: input.AdminPassword}
		input.AdminPassword = ""
	}
	if a.Jobs == nil {
		http.Error(w, "site creation requires the durable job store", http.StatusServiceUnavailable)
		return
	}
	if exists, err := a.siteExists(input.Site); err != nil {
		http.Error(w, "site state is unavailable", http.StatusServiceUnavailable)
		return
	} else if exists {
		http.Error(w, "site already exists", http.StatusConflict)
		return
	}
	// New sites live in a hosting account's home: an administrator names the
	// account (or the site name becomes a new account); a customer's sites go
	// into their tenant owner's account.
	var placement sitelayout.Placement
	placed := false
	if db := sitePlacementDB.Load(); db != nil {
		account := strings.TrimSpace(input.Account)
		if !admin {
			owner, _ := a.Accounts.Get(actor)
			account = accountTenantID(owner)
		} else if account == "" {
			account = input.Site
		}
		placement, err = resolveSitePlacement(db, input.Site, sitePlacementRequest{Account: account, Kind: sitelayout.Kind(strings.TrimSpace(input.Kind)), Domain: input.Domain})
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		placed = true
	}
	// Another tenant's live domain reservation holds this site name.
	if a.Domains != nil {
		requester, _ := a.requesterTenant(r)
		if holder, reserved := a.Domains.reservedBy(input.Site); reserved && holder != requester {
			http.Error(w, "site name is reserved by another account", http.StatusConflict)
			return
		}
	}
	reservationTenant := ""
	if !admin {
		reservationTenant, _ = a.requesterTenant(r)
	}
	var reservationGenerations []domainClaimGeneration
	if a.Domains != nil && reservationTenant != "" {
		reservationGenerations = a.Domains.reservationGenerations(input.Site, reservationTenant)
	}
	assigned := false
	if !admin {
		if _, newlyAssigned, err := a.Accounts.EnsureSiteAssigned(actor, input.Site); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		} else {
			assigned = newlyAssigned
		}
		// The site is now assigned to the customer: its domain reservation
		// becomes an ordinary claim. A failed creation re-arms it.
		if a.Domains != nil {
			if err := a.Domains.setReservation(input.Site, reservationTenant, reservationGenerations, false); err != nil {
				if assigned {
					a.releaseSiteReservation(actor, input.Site, reservationTenant, reservationGenerations)
				}
				http.Error(w, "could not confirm the domain reservation", http.StatusServiceUnavailable)
				return
			}
		}
	}
	tenantID, tenantBound, err := a.durableTenantBinding(input.Site)
	if err != nil {
		if assigned {
			a.releaseSiteReservation(actor, input.Site, reservationTenant, reservationGenerations)
		}
		http.Error(w, "site ownership state is temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	request := durableSiteCreationRequest{Site: input.Site, Template: input.Template, Actor: a.Auth.AuditActor(r), TenantID: tenantID, TenantBound: tenantBound, CustomerProvisioning: !admin, WordPress: wordpress, RequestDigest: requestDigest, ReservationGenerations: reservationGenerations}
	if deploymentKind != "" {
		plan, err := a.siteCreationDeploymentPlanFor(r, input.Site, input.Template, tenantID, deployment)
		if err != nil {
			if assigned {
				a.releaseSiteReservation(actor, input.Site, reservationTenant, reservationGenerations)
			}
			log.Printf("plan deployment for new %s site %s: %v", input.Template, input.Site, err)
			http.Error(w, "the site's deployment could not be prepared; submit the request again", http.StatusServiceUnavailable)
			return
		}
		request.Deployment = plan
	}
	if placed {
		request.Account, request.Kind, request.Directory = placement.Account, string(placement.Kind), placement.Directory
	}
	payload, err := json.Marshal(request)
	if err != nil {
		if assigned {
			a.releaseSiteReservation(actor, input.Site, reservationTenant, reservationGenerations)
		}
		http.Error(w, "could not encode site creation job", http.StatusInternalServerError)
		return
	}
	job, _, err := a.Jobs.EnqueueIdempotent("site.create", input.Site, operationKey, payload, 3)
	if err != nil {
		if assigned {
			a.releaseSiteReservation(actor, input.Site, reservationTenant, reservationGenerations)
		}
		http.Error(w, "could not persist site creation job", http.StatusInternalServerError)
		return
	}
	response := map[string]string{"job_id": job.ID, "site": input.Site, "template": input.Template, "status_url": "/api/jobs/" + job.ID}
	if deploymentKind != "" {
		response["deployment"] = "queued by the creation job when the site is ready; its job ID is deployment_job_id in the creation job's output"
	}
	if placed {
		response["account"], response["kind"], response["document_root"] = placement.Account, string(placement.Kind), placement.DocRoot(a.Config.HomeRoot)
	}
	writeJSON(w, http.StatusAccepted, response)
}

// releaseSiteReservation undoes a tenant reservation made for a request that
// could not queue its creation job. The client already receives an error; a
// failed release leaves the plan slot held, so it is logged for the operator.
func (a *App) releaseSiteReservation(actor, site, tenant string, refs []domainClaimGeneration) {
	if err := a.Accounts.UnassignSite(actor, site); err != nil {
		log.Printf("release site creation reservation for %s/%s: %v", actor, site, err)
	}
	a.rearmDomainReservation(site, tenant, refs)
}

// rearmDomainReservation gives a site name whose creation failed its
// reservation expiry back, so an abandoned name is released on schedule.
func (a *App) rearmDomainReservation(site, tenant string, refs []domainClaimGeneration) {
	if a.Domains == nil || a.Accounts == nil || tenant == "" || len(refs) == 0 {
		return
	}
	if _, assigned, err := a.Accounts.OwnerOfSiteWithError(site); err != nil || assigned {
		if err != nil {
			log.Printf("keep domain reservation for %s: inspect current owner: %v", site, err)
		}
		return
	}
	if exists, err := a.siteExists(site); err != nil || exists {
		if err != nil {
			log.Printf("keep domain reservation for %s: inspect site: %v", site, err)
		}
		return
	}
	if err := a.Domains.setReservation(site, tenant, refs, true); err != nil {
		log.Printf("re-arm domain reservation for %s: %v", site, err)
	}
}

// siteExists reports whether the site's root directory exists. The public
// tree is not enough: a site whose public tree is missing still owns its
// account, PHP pool and state.
func (a *App) siteExists(site string) (bool, error) {
	// A placed site exists once its document root is published; its
	// placement alone is recorded before creation (ADR-0007).
	location, err := siteLocationFor(a.Config, site)
	if err != nil {
		return false, err
	}
	root := location.Home
	if location.Placed {
		root = location.DocRoot
	}
	if _, err := os.Lstat(root); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, nil
}

func (a *App) handleSiteCreation(ctx context.Context, item Job) ([]byte, error) {
	var req durableSiteCreationRequest
	if err := json.Unmarshal(item.Payload, &req); err != nil {
		return nil, fmt.Errorf("decode site creation request: %w", err)
	}
	terminalAttempt := item.MaxAttempts > 0 && item.Attempts+1 >= item.MaxAttempts
	creationCompleted := false
	defer func() {
		if creationCompleted || !terminalAttempt || !req.CustomerProvisioning || a.Accounts == nil {
			return
		}
		// Retries with a new Idempotency-Key reuse the tenant's reservation
		// and can queue a second job for the same site. When that job fails
		// because another job created the site, the reservation now belongs to
		// a live site and must stay.
		if exists, err := a.siteExists(req.Site); err != nil || exists {
			if err != nil {
				log.Printf("keep site creation reservation for %s/%s: inspect site: %v", req.Actor, req.Site, err)
			}
			return
		}
		if err := a.Accounts.UnassignSite(req.Actor, req.Site); err != nil {
			log.Printf("release site creation reservation for %s/%s: %v", req.Actor, req.Site, err)
		}
		a.rearmDomainReservation(req.Site, req.TenantID, req.ReservationGenerations)
	}()
	if !validSiteName(req.Site) || safeUser(req.Site) != req.Site {
		return nil, errors.New("invalid site name in site creation payload")
	}
	template, ok := siteTemplates[req.Template]
	if !ok {
		return nil, fmt.Errorf("unsupported site template %q", req.Template)
	}
	if a.Config.WebRoot == "" {
		return nil, errors.New("site creation requires a configured web root")
	}
	if _, err := a.authorizeBoundDurableSiteJob(req.Site, req.Actor, req.TenantID, req.TenantBound, false); err != nil {
		return nil, fmt.Errorf("site creation authorization: %w", err)
	}
	var customerAccount HostingAccount
	lockKeys := []string{req.Site}
	if req.WordPress != nil {
		address, addressErr := mail.ParseAddress(req.WordPress.AdminEmail)
		passwordErr := passwordvalidation.Validate(req.WordPress.AdminPassword, 20)
		if req.Template != "wordpress" || !domainname.Valid(req.WordPress.Domain) || strings.TrimSpace(req.WordPress.Title) == "" || len(req.WordPress.Title) > 150 || strings.ContainsAny(req.WordPress.Title, "\x00\r\n") || !wordpressAdminUserPattern.MatchString(req.WordPress.AdminUser) || addressErr != nil || address.Address != req.WordPress.AdminEmail || passwordErr != nil {
			return nil, errors.New("invalid durable WordPress provisioning request")
		}
		if a.Config.WebServer != "caddy" && a.Config.WebServer != "apache" {
			return nil, errors.New("WordPress provisioning currently requires Caddy or Apache")
		}
		lockKeys = append(lockKeys, "vhost:"+siteVHostConfigName(a.Config.WebServer, req.Site, req.WordPress.Domain))
	} else if req.Template == "wordpress" {
		return nil, errors.New("WordPress provisioning details are missing")
	}
	if kind := siteCreationDeploymentKind(req.Template); kind != "" {
		if req.Deployment == nil || req.Deployment.Kind != kind {
			return nil, doNotRetry(fmt.Errorf("the %s site's deployment plan is missing", req.Template))
		}
	} else if req.Deployment != nil {
		return nil, doNotRetry(errors.New("site creation payload has a deployment its template does not use"))
	}
	operationCtx, release, err := a.acquireSiteMutationLocksContext(ctx, lockKeys...)
	if err != nil {
		return nil, fmt.Errorf("acquire site mutation lock: %w", err)
	}
	defer release()
	access, err := a.authorizeBoundDurableSiteJob(req.Site, req.Actor, req.TenantID, req.TenantBound, false)
	if err != nil {
		return nil, fmt.Errorf("site creation authorization: %w", err)
	}
	if req.CustomerProvisioning {
		var found bool
		if a.Accounts == nil {
			return nil, errors.New("customer account state is unavailable")
		}
		customerAccount, found = a.Accounts.Get(req.Actor)
		if !found || !a.Accounts.OwnsSite(req.Actor, req.Site) || a.Accounts.TenantSuspended(req.Actor) {
			return nil, errors.New("customer site assignment is no longer active")
		}
		// The domain was verified when the request was accepted, outside
		// this lock; it must still be this site's verified claim now.
		if req.WordPress != nil && (a.Domains == nil || !a.Domains.verifiedForTenant(req.Site, req.WordPress.Domain, access.TenantID())) {
			return nil, doNotRetry(errors.New("the site's domain ownership is no longer verified"))
		}
	}
	if exists, err := a.siteExists(req.Site); err != nil {
		return nil, fmt.Errorf("inspect site: %w", err)
	} else if exists {
		// An earlier attempt of this job may have committed and then lost
		// its worker before the job was marked completed.
		if output, ok := a.committedSiteCreationResult(req); ok {
			creationCompleted = true
			return output, nil
		}
		return nil, fmt.Errorf("site %q already exists", req.Site)
	}
	// A new site never inherits webhook authorization left under its name
	// (for example by a site removed before termination revoked webhooks).
	if a.Webhooks != nil {
		if err := a.Webhooks.RevokeWebhookConfig(req.Site); err != nil {
			return nil, fmt.Errorf("clear inherited webhook authorization: %w", err)
		}
	}
	if req.WordPress != nil && a.Routes != nil {
		for _, route := range a.Routes.list() {
			if strings.EqualFold(route.Domain, req.WordPress.Domain) {
				return nil, fmt.Errorf("domain %q is already assigned to a managed site", req.WordPress.Domain)
			}
		}
	}
	// Place the site in its hosting account before staging, so its stage is
	// allocated on the home filesystem (ADR-0007).
	placement, placed := req.placement()
	placedByJob := false
	if placed {
		db := sitePlacementDB.Load()
		if db == nil {
			return nil, errors.New("hosting-account placement requires the control-plane database")
		}
		if placedByJob, err = placeSiteInAccount(operationCtx, a.Config, db, placement); err != nil {
			return nil, fmt.Errorf("place site in hosting account: %w", err)
		}
		// Registered before the transaction's cleanup, so it runs after the
		// partially created site tree is gone.
		defer func() {
			if placedByJob && !creationCompleted {
				if err := unplaceSite(context.WithoutCancel(ctx), a.Config, db, req.Site); err != nil {
					log.Printf("forget placement of partially created site %s: %v", req.Site, err)
				}
			}
		}()
	}
	canonical, err := siteDocRoot(a.Config, req.Site)
	if err != nil {
		return nil, fmt.Errorf("resolve site root: %w", err)
	}

	intent, err := BeginSecurityAudit(a.Config.AuditLog, req.Actor, "site.created", req.Site, "template="+req.Template)
	if err != nil {
		return nil, err
	}
	var outcome string
	defer intent.Finish(&outcome, "site was not created")

	manager := a.siteManager
	if manager == nil {
		manager, err = newSiteManagerForConfig(a.Config)
		if err != nil {
			return nil, fmt.Errorf("initialize site manager: %w", err)
		}
	}
	staging, stagingOwner, err := manager.CreateSiteStagingLease(operationCtx, req.Site, ".stepanel-create-")
	if err != nil {
		return nil, fmt.Errorf("create site staging: %w", err)
	}
	defer func() {
		if err := manager.ReleaseStagingLease(staging, stagingOwner); err != nil {
			log.Printf("release site-creation staging lease for %s: %v", req.Site, err)
		}
	}()
	activated := false
	defer func() {
		if !activated {
			if err := manager.DiscardStaging(context.Background(), staging); err != nil {
				log.Printf("discard site creation staging for %s: %v", req.Site, err)
			}
		}
	}()
	if err := template.populate(operationCtx, a, req.Site, staging); err != nil {
		return nil, fmt.Errorf("populate %s: %w", template.description, err)
	}

	txn, err := beginManagedSiteTransaction(operationCtx, a.Config, canonical, siteCreationTransactionKind, access)
	if err != nil {
		return nil, fmt.Errorf("begin site creation transaction: %w", err)
	}
	committed, prepared := false, false
	createdResourceProfile := false
	backupScheduleCreated := false
	defer func() {
		if committed {
			return
		}
		// Overviews built while the job ran may list the half-created site;
		// drop them so the dashboard does not offer a site that was rolled back.
		if a.MetadataCache != nil {
			defer a.MetadataCache.InvalidateSite(req.Site)
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(operationCtx), helperConfigMutationTimeout)
		var compensationErrors []error
		if err := txn.cleanupRoutes(cleanupCtx, a.Config); err != nil {
			compensationErrors = append(compensationErrors, fmt.Errorf("remove newly published route: %w", err))
		}
		if err := txn.Rollback(); err != nil {
			compensationErrors = append(compensationErrors, fmt.Errorf("restore site filesystem: %w", err))
		}
		if req.WordPress != nil && a.Routes != nil {
			name := siteVHostConfigName(a.Config.WebServer, req.Site, req.WordPress.Domain)
			if err := a.Routes.remove(name); err != nil {
				compensationErrors = append(compensationErrors, fmt.Errorf("remove route state %s: %w", name, err))
			}
		}
		if backupScheduleCreated && a.Schedules != nil {
			a.Schedules.mu.Lock()
			if removeErr := persistMapKeyChange(a.Schedules.items, req.Site, (*BackupSchedule)(nil), a.Schedules.persistLocked); removeErr != nil {
				log.Printf("remove backup schedule for failed site creation %s: %v", req.Site, removeErr)
			}
			a.Schedules.mu.Unlock()
		}
		if prepared {
			// The site did not exist before this job: remove the account, PHP
			// pool and site root the helper created, through the documented
			// privileged deletion path, then finalize through SiteManager.
			// Keep the job's lease token: the broker rejects unfenced
			// mutations, and ctx may already be cancelled.
			removed := false
			if err := siteHelperContext(cleanupCtx, a.Config, "delete", req.Site); err != nil {
				log.Printf("remove partially created site %s: %v", req.Site, err)
			} else if err := manager.Delete(cleanupCtx, req.Site); err != nil {
				log.Printf("finalize removal of partially created site %s: %v", req.Site, err)
			} else {
				removed = true
			}
			if removed && createdResourceProfile {
				if err := a.removeProvisionedSiteResourceProfile(req.Actor, req.Site); err != nil {
					log.Printf("remove failed provisioning resource profile for %s: %v", req.Site, err)
				}
			}
		}
		if prepared {
			if err := txn.cleanupDatabases(cleanupCtx, a.Config); err != nil {
				compensationErrors = append(compensationErrors, fmt.Errorf("remove provisioned WordPress database: %w", err))
			}
		}
		if len(compensationErrors) > 0 {
			cause := errors.Join(compensationErrors...)
			log.Printf("site creation compensation is incomplete for %s: %v", req.Site, cause)
			if err := txn.MarkRecoveryRequired(cause); err != nil {
				log.Printf("persist site creation recovery requirement for %s: %v", req.Site, err)
			}
		}
		cleanupCancel()
	}()

	prepared = true
	if err := siteHelperContext(operationCtx, a.Config, "prepare", req.Site); err != nil {
		return nil, fmt.Errorf("prepare isolated site: %w", err)
	}
	if req.CustomerProvisioning {
		createdResourceProfile, err = a.prepareProvisionedSiteResources(operationCtx, customerAccount, req.Site)
		if err != nil {
			return nil, err
		}
	}
	if _, err := manager.ActivateStaged(operationCtx, req.Site, staging); err != nil {
		return nil, fmt.Errorf("activate site: %w", err)
	}
	activated = true
	processKillInjection("create", "activate")
	if err := siteHelperContext(operationCtx, a.Config, "seal", req.Site); err != nil {
		return nil, fmt.Errorf("seal isolated site: %w", err)
	}
	result := SiteCreationResult{Site: req.Site, Template: req.Template, PublicRoot: canonical}
	if req.WordPress != nil {
		if err := a.provisionWordPressOnNewSite(operationCtx, req, access, txn); err != nil {
			return nil, err
		}
		if a.Routes != nil {
			for _, route := range a.Routes.list() {
				if strings.EqualFold(route.Domain, req.WordPress.Domain) {
					return nil, fmt.Errorf("domain %q became assigned to another managed route", req.WordPress.Domain)
				}
			}
		}
		httpsState, err := a.publishWordPressRoute(operationCtx, req, txn)
		if err != nil {
			return nil, err
		}
		result.Domain = req.WordPress.Domain
		result.Database = wordpressDatabaseName(req.Site)
		result.HTTPS = httpsState
		backup, err := createSiteBackupContext(operationCtx, a.Config, access, true, a.capacityLedger())
		if err != nil {
			return nil, fmt.Errorf("create the initial verified WordPress recovery point: %w", err)
		}
		result.RecoveryPoint = filepath.Base(backup.Path)
		result.RecoveryVerifiedAt = backup.VerifiedAt
		result.RecoverySHA256 = backup.ArchiveSHA256
		result.RecoveryEvidence = "Archive and database dump integrity verified. Application-level restore rehearsal has not yet run."
		if a.Schedules == nil {
			return nil, errors.New("initial recovery point exists, but automatic backup scheduling is unavailable")
		}
		schedule := BackupSchedule{Site: req.Site, IntervalMinutes: 1440, KeepLast: 7, IncludeDatabases: true, Enabled: true, NextRun: time.Now().UTC().Add(24 * time.Hour)}
		a.Schedules.mu.Lock()
		scheduleErr := persistMapKeyChange(a.Schedules.items, req.Site, &schedule, a.Schedules.persistLocked)
		a.Schedules.mu.Unlock()
		if scheduleErr != nil {
			return nil, fmt.Errorf("initial recovery point was created but daily backup schedule could not be saved: %w", scheduleErr)
		}
		backupScheduleCreated = true
		result.BackupSchedule = "daily; keep last 7; include database"
		result.NextSteps = []string{"Open the new domain over HTTPS and complete an application smoke check.", "The documented recovery point is " + result.RecoveryPoint + "; daily database-inclusive backups are scheduled."}
	} else if req.Template == "git" {
		result.NextSteps = []string{"The Git deployment queued with this site publishes the repository next; follow its deployment job.", "Publish a route for the site with POST /api/sites/deploy"}
	} else if req.Template == "node" {
		result.NextSteps = []string{"The Node.js deployment queued with this site starts the starter application and routes the domain to it next; follow its deployment job.", "Replace package.json and server.js in the site's files with your application, then deploy again."}
	} else {
		result.NextSteps = []string{"Publish a route for the site with POST /api/sites/deploy"}
	}
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	rootIdentity, err := siteRootIdentity(a.Config, req.Site)
	if err != nil {
		return nil, fmt.Errorf("record the new site's identity: %w", err)
	}
	if req.Deployment != nil {
		// Queued before the commit, so a deployment that cannot be queued
		// rolls the creation back. It names this job and the new site root,
		// and runs only once this job has completed and that root is still
		// the site's.
		deploymentJob, err := a.queueSiteCreationDeployment(item.ID, req.Site, req.Template, rootIdentity, req.Deployment)
		if err != nil {
			return nil, fmt.Errorf("queue the site's deployment: %w", err)
		}
		result.DeploymentJobID = deploymentJob.ID
	}
	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode site creation result: %w", err)
	}
	if item.LeaseToken != "" {
		// Unleased invocations (tooling and unit tests) cannot be retried by
		// a worker and have no claim to checkpoint.
		req.Committing = &siteCreationCheckpoint{TransactionID: txn.ID, RootIdentity: rootIdentity, Result: output}
		checkpoint, err := json.Marshal(req)
		if err != nil {
			return nil, fmt.Errorf("encode site creation checkpoint: %w", err)
		}
		if err := a.Jobs.UpdateClaimPayload(item.ID, item.LeaseToken, checkpoint); err != nil {
			return nil, fmt.Errorf("record site creation checkpoint: %w", err)
		}
	}
	if err := txn.Commit(); err != nil {
		return nil, fmt.Errorf("commit site creation transaction: %w", err)
	}
	committed = true
	outcome = "template=" + req.Template
	if a.MetadataCache != nil {
		a.MetadataCache.InvalidateSite(req.Site)
	}
	creationCompleted = true
	return output, nil
}
