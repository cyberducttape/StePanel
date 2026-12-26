package stepanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/recovery"
	"golang.org/x/sys/unix"
)

// Git and Node site templates create a site and then deploy into it.
//
// The creation request validates the deployment with the rules the
// deployment endpoints apply and stores the deployment job's payload in the
// site.create job (sealed with the rest of the durable payload). The creation
// job queues the deployment just before it commits, so:
//
//   - a creation that fails before that point never queues a deployment;
//   - a deployment that cannot be queued fails the creation, which rolls
//     back, instead of leaving a site that silently never deploys;
//   - the deployment names its creation job and refuses to run unless that
//     job completed, so a creation that fails after queueing it (commit
//     failure, worker loss) cannot deploy into a site the request did not
//     create;
//   - the deployment job's ID is part of the creation job's durable result,
//     which every retry of the request and every client reads from the
//     same place.
//
// The job store runs one job per site at a time in queue order, so the
// deployment starts only after the creation job has finished.

// siteCreationDeploymentPlan is the deployment a git or node creation job
// queues before it commits.
type siteCreationDeploymentPlan struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

// siteCreationDeploymentKey derives the deployment job's idempotency key
// from the creation job, so a retried creation attempt finds the job its
// earlier attempt queued instead of queueing a second one.
func siteCreationDeploymentKey(creationJobID string) string {
	digest := sha256.Sum256([]byte("stepanel-site-create-deployment-v1\x00" + creationJobID))
	return "site-create-deploy:" + hex.EncodeToString(digest[:16])
}

// siteCreationDeploymentKind is the durable job kind a template deploys with,
// or "" for a template that does not deploy.
func siteCreationDeploymentKind(template string) string {
	switch template {
	case "git":
		return siteOperationKind
	case "node":
		return "node.deployment"
	}
	return ""
}

// siteCreationDeploymentAttempts matches the attempt budget the deployment
// endpoints give the same job kind.
func siteCreationDeploymentAttempts(kind string) int {
	if kind == siteOperationKind {
		return 1
	}
	return 3
}

// siteCreationDeploymentInput holds the template-specific request fields.
type siteCreationDeploymentInput struct {
	Repository  string
	Ref         string
	Domain      string
	NodeVersion string
	Port        int
	Backend     string
}

// digestFields lists the fields that make a retried request the same
// request. Templates that do not deploy contribute nothing, so their
// existing idempotency digests are unchanged.
func (d siteCreationDeploymentInput) digestFields(template string) []string {
	switch template {
	case "git":
		return []string{"repository=" + d.Repository, "ref=" + d.Ref}
	case "node":
		return []string{"node_version=" + d.NodeVersion, "port=" + strconv.Itoa(d.Port), "backend=" + d.Backend}
	}
	return nil
}

// deploymentRejection is a refused deployment request with the HTTP status
// and public error code to report.
type deploymentRejection struct {
	status  int
	code    string
	message string
	cause   error
}

func (e *deploymentRejection) Error() string { return e.message }

func rejectDeployment(status int, code, message string, cause error) *deploymentRejection {
	if cause == nil {
		cause = errors.New(message)
	}
	return &deploymentRejection{status: status, code: code, message: message, cause: cause}
}

func writeDeploymentRejection(w http.ResponseWriter, r *http.Request, rejection *deploymentRejection) {
	writePublicError(w, r, rejection.status, publicError(rejection.code, rejection.message, rejection.cause))
}

// nodeDeploymentFields are the fields every Node deployment request names.
type nodeDeploymentFields struct {
	Domain  string
	Version string
	Port    int
	Backend string
}

// validateNodeDeploymentFields normalizes and checks a Node deployment's
// fields. It is shared by POST /api/deployments and the node site template.
func validateNodeDeploymentFields(site string, fields *nodeDeploymentFields) *deploymentRejection {
	fields.Domain = strings.ToLower(strings.TrimSpace(fields.Domain))
	fields.Version = strings.TrimSpace(fields.Version)
	fields.Backend = strings.TrimSpace(fields.Backend)
	if site == "" || len(fields.Domain)+len(site) > 220 || !domainname.Valid(fields.Domain) || !nodeVersionPattern.MatchString(fields.Version) || fields.Port < 1024 || fields.Port > 65535 {
		return rejectDeployment(http.StatusUnprocessableEntity, "invalid_deployment", "a Node deployment requires a valid domain, node_version (for example 22.11.0), and port from 1024 to 65535", nil)
	}
	if _, err := localBackend("http://127.0.0.1:" + strconv.Itoa(fields.Port)); err != nil {
		return rejectDeployment(http.StatusUnprocessableEntity, "invalid_backend", "the deployment backend is invalid", err)
	}
	if _, err := localBackend(fields.Backend); err != nil {
		return rejectDeployment(http.StatusUnprocessableEntity, "invalid_backend", "the deployment backend is invalid", err)
	}
	return nil
}

// checkCustomerNodeBackend applies the customer-only backend rule.
func checkCustomerNodeBackend(fields nodeDeploymentFields) *deploymentRejection {
	if err := customerNodeBackendAllowed(fields.Backend, fields.Port); err != nil {
		return rejectDeployment(http.StatusUnprocessableEntity, "invalid_backend", "the deployment backend must be the application's own port on localhost", err)
	}
	return nil
}

// checkNodeDeploymentPort refuses a port another application owns.
func checkNodeDeploymentPort(cfg Config, site string, port int) *deploymentRejection {
	if err := appPortConflict(cfg, site, appPortKindNode, port); err != nil {
		if errors.Is(err, errAppPortTaken) {
			return rejectDeployment(http.StatusConflict, "port_unavailable", "the application port is not available", err)
		}
		return rejectDeployment(http.StatusInternalServerError, "port_check_failed", "unable to check the application port", err)
	}
	return nil
}

// validateGitDeploymentSource normalizes and checks a Git deployment's
// repository and ref with the rules deployGit applies.
func validateGitDeploymentSource(cfg Config, repository, ref *string) (gitRepository, *deploymentRejection) {
	*repository = strings.TrimSpace(*repository)
	*ref = strings.TrimSpace(*ref)
	if *ref == "" {
		*ref = "main"
	}
	if !gitRefPattern.MatchString(*ref) {
		return gitRepository{}, rejectDeployment(http.StatusUnprocessableEntity, "invalid_ref", "invalid Git ref", nil)
	}
	parsed, err := parseGitRepository(*repository, cfg.GitAllowedHosts)
	if err != nil {
		return gitRepository{}, rejectDeployment(http.StatusUnprocessableEntity, "invalid_repository", err.Error(), err)
	}
	return parsed, nil
}

// validateSiteCreationDeployment normalizes and checks the deployment fields
// of a git or node template, so a request that could never deploy is refused
// before the site exists.
func (a *App) validateSiteCreationDeployment(r *http.Request, site, template string, input *siteCreationDeploymentInput) *deploymentRejection {
	admin := a.Auth.IsAdministrator(r)
	// The deployment job carries the API token's identity so revoking the
	// token cancels it; refuse before queueing anything if it is missing.
	if a.Auth.IsAPITokenRequest(r) && a.Auth.APITokenID(r) == "" {
		return rejectDeployment(http.StatusUnauthorized, "token_identity_unavailable", "API token identity is unavailable; submit the request again", nil)
	}
	switch template {
	case "git":
		if !admin && !a.Auth.HasRequiredCustomerScope(r, "deploy:write") {
			return rejectDeployment(http.StatusForbidden, "insufficient_scope", "API token lacks the deploy:write scope", nil)
		}
		repository, rejection := validateGitDeploymentSource(a.Config, &input.Repository, &input.Ref)
		if rejection != nil {
			return rejection
		}
		if repository.Private {
			// The deploy key an SSH repository needs is generated for an
			// existing site, so it cannot be installed at the provider yet.
			return rejectDeployment(http.StatusUnprocessableEntity, "deploy_key_required", "an SSH repository needs the site's deploy key: create the site with the php template, add its deploy key to the repository, then deploy with POST /api/sites/git-deploy", nil)
		}
	case "node":
		if !admin && !a.Auth.HasRequiredCustomerScope(r, "site:deploy") {
			return rejectDeployment(http.StatusForbidden, "insufficient_scope", "insufficient token scope for deployment", nil)
		}
		fields := nodeDeploymentFields{Domain: input.Domain, Version: input.NodeVersion, Port: input.Port, Backend: input.Backend}
		if rejection := validateNodeDeploymentFields(site, &fields); rejection != nil {
			return rejection
		}
		input.Domain, input.NodeVersion, input.Backend = fields.Domain, fields.Version, fields.Backend
		if !admin {
			if rejection := checkCustomerNodeBackend(fields); rejection != nil {
				return rejection
			}
			// As for WordPress, a customer's new site routes only a domain
			// the customer has claimed and verified for this site name.
			if a.Domains == nil {
				return rejectDeployment(http.StatusServiceUnavailable, "domains_unavailable", "domain ownership state is unavailable", nil)
			}
			tenant, _ := a.requesterTenant(r)
			verifyCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			verifyErr := a.verifyCustomerDomain(verifyCtx, site, input.Domain, tenant)
			cancel()
			if verifyErr != nil {
				return rejectDeployment(http.StatusConflict, "domain_not_verified", "verify the site's domain ownership before creating a Node site", verifyErr)
			}
			if claimTenant, claimed := a.Domains.tenantOf(site, input.Domain); !claimed || claimTenant != tenant {
				return rejectDeployment(http.StatusConflict, "domain_claim_conflict", "the domain claim belongs to another account", nil)
			}
		}
		if rejection := checkNodeDeploymentPort(a.Config, site, input.Port); rejection != nil {
			return rejection
		}
	}
	return nil
}

// siteCreationDeploymentPlanFor builds the deployment job payload exactly as
// the deployment endpoint would for this requester. The creation job adds
// its own ID as the required parent when it queues the deployment.
func (a *App) siteCreationDeploymentPlanFor(r *http.Request, site, template, tenantID string, input siteCreationDeploymentInput) (*siteCreationDeploymentPlan, error) {
	actor := a.Auth.UsernameForRequest(r)
	token := a.Auth.IsAPITokenRequest(r)
	tokenID := a.Auth.APITokenID(r)
	if token && tokenID == "" {
		return nil, errors.New("API token identity is unavailable")
	}
	binding, err := a.bindQueuedSession(r, actor)
	if err != nil {
		return nil, fmt.Errorf("bind queuing session: %w", err)
	}
	var payload []byte
	switch template {
	case "git":
		body, err := json.Marshal(gitDeployRequest{Site: site, Repository: input.Repository, Ref: input.Ref})
		if err != nil {
			return nil, err
		}
		scopes, _ := r.Context().Value(apiTokenScopesKey{}).([]string)
		payload, err = json.Marshal(siteOperationPayload{
			Operation:     "git.deploy",
			Path:          "/api/sites/git-deploy",
			Body:          body,
			Site:          site,
			Actor:         actor,
			TenantID:      tenantID,
			TenantBound:   a.Accounts != nil,
			Token:         token,
			TokenID:       tokenID,
			Scopes:        scopes,
			queuedSession: binding,
		})
		if err != nil {
			return nil, err
		}
	case "node":
		payload, err = json.Marshal(nodeDeploymentRequest{
			Site:          site,
			Domain:        input.Domain,
			Version:       input.NodeVersion,
			Port:          input.Port,
			Backend:       input.Backend,
			Actor:         actor,
			TenantID:      tenantID,
			TenantBound:   a.Accounts != nil,
			Token:         token,
			TokenID:       tokenID,
			queuedSession: binding,
		})
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("template %q does not deploy", template)
	}
	return &siteCreationDeploymentPlan{Kind: siteCreationDeploymentKind(template), Payload: payload}, nil
}

// queueSiteCreationDeployment queues a creation job's planned deployment,
// naming the creation job as the parent that must complete first. It is
// idempotent across attempts of the same creation job.
func (a *App) queueSiteCreationDeployment(creationJobID, site, template, rootIdentity string, plan *siteCreationDeploymentPlan) (Job, error) {
	if rootIdentity == "" {
		return Job{}, errors.New("the new site root's identity is required")
	}
	if plan == nil || plan.Kind == "" || plan.Kind != siteCreationDeploymentKind(template) {
		return Job{}, fmt.Errorf("the %s template's deployment plan is missing or invalid", template)
	}
	var payload []byte
	var err error
	switch plan.Kind {
	case siteOperationKind:
		var operation siteOperationPayload
		if err = json.Unmarshal(plan.Payload, &operation); err != nil || operation.Operation != "git.deploy" || operation.Site != site {
			return Job{}, errors.New("the Git deployment plan does not match the site")
		}
		operation.RequiresJob, operation.RequiresSiteRoot = creationJobID, rootIdentity
		payload, err = json.Marshal(operation)
	case "node.deployment":
		var deployment nodeDeploymentRequest
		if err = json.Unmarshal(plan.Payload, &deployment); err != nil || deployment.Site != site {
			return Job{}, errors.New("the Node deployment plan does not match the site")
		}
		deployment.RequiresJob, deployment.RequiresSiteRoot = creationJobID, rootIdentity
		payload, err = json.Marshal(deployment)
	}
	if err != nil {
		return Job{}, err
	}
	job, _, err := a.Jobs.EnqueueIdempotent(plan.Kind, site, siteCreationDeploymentKey(creationJobID), payload, siteCreationDeploymentAttempts(plan.Kind))
	return job, err
}

// requireCompletedSiteCreation is the deployment side of the dependency: a
// deployment queued by a creation job runs only if that job completed and
// the site root it created is still the site's, so a site deleted and
// created again in the meantime is never deployed into. It returns nil when
// no parent is named.
func (a *App) requireCompletedSiteCreation(parentJobID, site, rootIdentity string) error {
	if parentJobID == "" {
		return nil
	}
	if rootIdentity == "" {
		return doNotRetry(errors.New("the deployment does not name the site root its creation made"))
	}
	parent, found, err := a.Jobs.GetWithError(parentJobID)
	if err != nil {
		return fmt.Errorf("read the site creation this deployment depends on: %w", err)
	}
	if !found || parent.Kind != "site.create" || parent.User != site {
		return doNotRetry(errors.New("the site creation this deployment depends on was not found"))
	}
	if parent.State != "completed" {
		return doNotRetry(fmt.Errorf("the site creation this deployment depends on did not complete (%s); the deployment was not run", parent.State))
	}
	current, err := siteRootIdentity(a.Config, site)
	if err != nil {
		return doNotRetry(fmt.Errorf("inspect the site root this deployment depends on: %w", err))
	}
	if current != rootIdentity {
		return doNotRetry(errors.New("the site was replaced after the creation that queued this deployment; the deployment was not run"))
	}
	return nil
}

// siteCreationCheckpoint records a creation about to commit: its recovery
// transaction, the identity of the site root it published, and its result.
type siteCreationCheckpoint struct {
	TransactionID string          `json:"transaction_id"`
	RootIdentity  string          `json:"root_identity"`
	Result        json.RawMessage `json:"result"`
}

// committedSiteCreationResult returns the recorded result when an earlier
// attempt of this creation job committed: its recovery transaction is
// committed for this site and the site root is the one it published. Any
// doubt returns false, and the caller reports that the site exists.
func (a *App) committedSiteCreationResult(req durableSiteCreationRequest) ([]byte, bool) {
	checkpoint := req.Committing
	if checkpoint == nil || checkpoint.RootIdentity == "" || len(checkpoint.Result) == 0 || a.Config.RecoveryRoot == "" {
		return nil, false
	}
	if checkpoint.TransactionID == "" || filepath.Base(checkpoint.TransactionID) != checkpoint.TransactionID || strings.HasPrefix(checkpoint.TransactionID, ".") {
		return nil, false
	}
	txn, err := loadSiteTransaction(filepath.Join(a.Config.RecoveryRoot, checkpoint.TransactionID))
	if err != nil || txn.Site != req.Site || txn.State != recovery.SiteTransactionCommitted {
		return nil, false
	}
	current, err := siteRootIdentity(a.Config, req.Site)
	if err != nil || current != checkpoint.RootIdentity {
		return nil, false
	}
	return checkpoint.Result, true
}

// siteRootIdentity names the site's document root by device, inode, birth
// time, and change time. The timestamps distinguish a replacement directory
// when the filesystem quickly reuses the removed root's inode number.
func siteRootIdentity(cfg Config, site string) (string, error) {
	root, err := siteDocRoot(cfg, site)
	if err != nil {
		return "", err
	}
	var stat unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, root, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &stat); err != nil {
		return "", err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", errors.New("site root is not a directory")
	}
	birth := stat.Btime
	if stat.Mask&unix.STATX_BTIME == 0 {
		birth = stat.Ctime
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d", stat.Dev_major, stat.Dev_minor, stat.Ino, birth.Sec, birth.Nsec, stat.Ctime.Sec, stat.Ctime.Nsec), nil
}
