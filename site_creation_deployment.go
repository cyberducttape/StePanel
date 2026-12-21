package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
)

// Git and Node site templates create a site and then deploy into it. The
// creation request queues site.create and, right behind it, the same durable
// deployment job POST /api/sites/git-deploy or POST /api/deployments would
// queue. The job store runs one job per site at a time in queue order, so
// the deployment starts only after creation has finished, and it re-checks
// the requester's authority against the site that now exists. A failed
// creation leaves the deployment to fail its own authorization; it never
// deploys into a site the requester does not hold.

// siteCreationDeploymentKeySuffix derives the deployment job's idempotency
// key from the creation job's, so a retried request finds both jobs.
const siteCreationDeploymentKeySuffix = ":deploy"

func siteCreationDeploymentKey(operationKey string) string {
	if operationKey == "" {
		return ""
	}
	return operationKey + siteCreationDeploymentKeySuffix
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

type siteCreationDeploymentError struct {
	status  int
	code    string
	message string
}

func (e *siteCreationDeploymentError) Error() string { return e.message }

func rejectSiteCreationDeployment(status int, code, message string) error {
	return &siteCreationDeploymentError{status: status, code: code, message: message}
}

// validateSiteCreationDeployment normalizes and checks the deployment fields
// of a git or node template with the rules the deployment endpoints apply,
// so a request that could never deploy is refused before the site exists.
func (a *App) validateSiteCreationDeployment(r *http.Request, site, template string, input *siteCreationDeploymentInput) error {
	admin := a.Auth.IsAdministrator(r)
	// The deployment job carries the API token's identity so revoking the
	// token cancels it; refuse before queueing anything if it is missing.
	if a.Auth.IsAPITokenRequest(r) && a.Auth.APITokenID(r) == "" {
		return rejectSiteCreationDeployment(http.StatusUnauthorized, "token_identity_unavailable", "API token identity is unavailable; submit the request again")
	}
	switch template {
	case "git":
		if !admin && !a.Auth.HasRequiredCustomerScope(r, "deploy:write") {
			return rejectSiteCreationDeployment(http.StatusForbidden, "insufficient_scope", "API token lacks the deploy:write scope")
		}
		input.Repository = strings.TrimSpace(input.Repository)
		input.Ref = strings.TrimSpace(input.Ref)
		if input.Ref == "" {
			input.Ref = "main"
		}
		if !gitRefPattern.MatchString(input.Ref) {
			return rejectSiteCreationDeployment(http.StatusUnprocessableEntity, "invalid_ref", "invalid Git ref")
		}
		repository, err := parseGitRepository(input.Repository, a.Config.GitAllowedHosts)
		if err != nil {
			return rejectSiteCreationDeployment(http.StatusUnprocessableEntity, "invalid_repository", err.Error())
		}
		if repository.Private {
			// The deploy key an SSH repository needs is generated for an
			// existing site, so it cannot be installed at the provider yet.
			return rejectSiteCreationDeployment(http.StatusUnprocessableEntity, "deploy_key_required", "an SSH repository needs the site's deploy key: create the site with the php template, add its deploy key to the repository, then deploy with POST /api/sites/git-deploy")
		}
	case "node":
		if !admin && !a.Auth.HasRequiredCustomerScope(r, "site:deploy") {
			return rejectSiteCreationDeployment(http.StatusForbidden, "insufficient_scope", "insufficient token scope for deployment")
		}
		input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
		input.NodeVersion = strings.TrimSpace(input.NodeVersion)
		input.Backend = strings.TrimSpace(input.Backend)
		if len(input.Domain)+len(site) > 220 || !domainname.Valid(input.Domain) || !nodeVersionPattern.MatchString(input.NodeVersion) || input.Port < 1024 || input.Port > 65535 {
			return rejectSiteCreationDeployment(http.StatusUnprocessableEntity, "invalid_deployment", "a Node site requires a valid domain, node_version (for example 22.11.0), and port from 1024 to 65535")
		}
		if _, err := localBackend("http://127.0.0.1:" + strconv.Itoa(input.Port)); err != nil {
			return rejectSiteCreationDeployment(http.StatusUnprocessableEntity, "invalid_backend", "the deployment backend is invalid")
		}
		if _, err := localBackend(input.Backend); err != nil {
			return rejectSiteCreationDeployment(http.StatusUnprocessableEntity, "invalid_backend", "the deployment backend is invalid")
		}
		if !admin {
			if err := customerNodeBackendAllowed(input.Backend, input.Port); err != nil {
				return rejectSiteCreationDeployment(http.StatusUnprocessableEntity, "invalid_backend", "the deployment backend must be the application's own port on localhost")
			}
			// As for WordPress, a customer's new site routes only a domain
			// the customer has claimed and verified for this site name.
			if a.Domains == nil {
				return rejectSiteCreationDeployment(http.StatusServiceUnavailable, "domains_unavailable", "domain ownership state is unavailable")
			}
			tenant, _ := a.requesterTenant(r)
			verifyCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			verifyErr := a.verifyCustomerDomain(verifyCtx, site, input.Domain, tenant)
			cancel()
			if verifyErr != nil {
				return rejectSiteCreationDeployment(http.StatusConflict, "domain_not_verified", "verify the site's domain ownership before creating a Node site")
			}
			if claimTenant, claimed := a.Domains.tenantOf(site, input.Domain); !claimed || claimTenant != tenant {
				return rejectSiteCreationDeployment(http.StatusConflict, "domain_claim_conflict", "the domain claim belongs to another account")
			}
		}
		if err := appPortConflict(a.Config, site, appPortKindNode, input.Port); err != nil {
			if errors.Is(err, errAppPortTaken) {
				return rejectSiteCreationDeployment(http.StatusConflict, "port_unavailable", "the application port is not available")
			}
			return rejectSiteCreationDeployment(http.StatusInternalServerError, "port_check_failed", "unable to check the application port")
		}
	}
	return nil
}

// siteCreationDeploymentPayload builds the deployment job payload exactly as
// the deployment endpoint would for this requester.
func (a *App) siteCreationDeploymentPayload(r *http.Request, site, template, tenantID string, input siteCreationDeploymentInput) ([]byte, error) {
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
	switch template {
	case "git":
		body, err := json.Marshal(gitDeployRequest{Site: site, Repository: input.Repository, Ref: input.Ref})
		if err != nil {
			return nil, err
		}
		scopes, _ := r.Context().Value(apiTokenScopesKey{}).([]string)
		return json.Marshal(siteOperationPayload{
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
	case "node":
		return json.Marshal(nodeDeploymentRequest{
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
	}
	return nil, fmt.Errorf("template %q does not deploy", template)
}

// addSiteCreationDeployment names the deployment job of a git or node
// creation in a response.
func addSiteCreationDeployment(response map[string]string, job Job) {
	response["deployment_job_id"] = job.ID
	response["deployment_status_url"] = "/api/jobs/" + job.ID
}
