package stepanel

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	passwordvalidation "github.com/cyberducttape/StePanel/internal/password"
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
