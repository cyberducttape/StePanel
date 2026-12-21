package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func postSiteCreateWithKey(t *testing.T, app *App, body, user, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(body))
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	ctx := context.WithValue(request.Context(), apiTokenUsernameKey{}, user)
	request = request.WithContext(context.WithValue(ctx, apiTokenIDKey{}, "token-"+user))
	response := httptest.NewRecorder()
	app.sites(response, request)
	return response
}

// queuedCreation decodes a creation response and returns its queued job.
func queuedCreation(t *testing.T, app *App, response *httptest.ResponseRecorder) (map[string]string, Job, durableSiteCreationRequest) {
	t.Helper()
	if response.Code != http.StatusAccepted {
		t.Fatalf("create status %d: %s", response.Code, response.Body.String())
	}
	var queued map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &queued); err != nil {
		t.Fatal(err)
	}
	job, ok := app.Jobs.Get(queued["job_id"])
	if !ok || job.Kind != "site.create" {
		t.Fatalf("creation job = %#v, %v", job, ok)
	}
	var request durableSiteCreationRequest
	if err := json.Unmarshal(job.Payload, &request); err != nil {
		t.Fatal(err)
	}
	return queued, job, request
}

// finishJob claims a queued job and records it in state.
func finishJob(t *testing.T, app *App, id, state string) {
	t.Helper()
	claimed, ok, err := app.Jobs.Claim(id, "test-worker")
	if err != nil || !ok {
		t.Fatalf("claim %s: %v, %v", id, ok, err)
	}
	if err := app.Jobs.finishClaim(id, claimed.LeaseToken, func(job *Job) { job.State = state }); err != nil {
		t.Fatalf("finish %s as %s: %v", id, state, err)
	}
}

func TestGitSiteTemplateStoresItsDeploymentInTheCreationJob(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	f.app.Config.GitAllowedHosts = "github.com"
	body := `{"site":"gitsite","template":"git","repository":"https://github.com/example/app.git","ref":"release"}`
	queued, create, request := queuedCreation(t, f.app, postSiteCreateWithKey(t, f.app, body, "admin", "git-site-1"))
	if queued["deployment"] == "" || queued["deployment_job_id"] != "" {
		t.Fatalf("response = %v; the deployment is queued by the creation job, not the request", queued)
	}
	if jobs, err := f.app.Jobs.ListWithError(10); err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %v, %v; want only the creation job", jobs, err)
	}
	if request.Deployment == nil || request.Deployment.Kind != siteOperationKind {
		t.Fatalf("deployment plan = %+v", request.Deployment)
	}
	var operation siteOperationPayload
	if err := json.Unmarshal(request.Deployment.Payload, &operation); err != nil {
		t.Fatal(err)
	}
	var git gitDeployRequest
	if err := json.Unmarshal(operation.Body, &git); err != nil {
		t.Fatal(err)
	}
	if operation.Operation != "git.deploy" || operation.Site != "gitsite" || operation.Actor != "admin" || operation.RequiresJob != "" || git.Repository != "https://github.com/example/app.git" || git.Ref != "release" {
		t.Fatalf("planned operation = %+v, body %+v", operation, git)
	}

	retry := postSiteCreateWithKey(t, f.app, body, "admin", "git-site-1")
	replayed, _, _ := queuedCreation(t, f.app, retry)
	if replayed["job_id"] != create.ID || replayed["deployment"] == "" {
		t.Fatalf("retry = %v, want job %s", replayed, create.ID)
	}
	conflict := postSiteCreateWithKey(t, f.app, strings.Replace(body, "app.git", "other.git", 1), "admin", "git-site-1")
	if conflict.Code != http.StatusConflict {
		t.Fatalf("changed repository retry status = %d, want 409: %s", conflict.Code, conflict.Body.String())
	}
}

// The creation job queues the deployment before it commits, names itself as
// the required parent, and reports the deployment job in its result.
func TestSiteCreationJobQueuesItsDeploymentWithItselfAsParent(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	body := `{"site":"nodesite","template":"node","domain":"App.Example.test","node_version":"22.11.0","port":3100,"backend":"http://127.0.0.1:3100"}`
	_, create, _ := queuedCreation(t, f.app, postSiteCreateWithKey(t, f.app, body, "admin", "node-site-1"))
	output, err := f.app.handleSiteCreation(context.Background(), create)
	if err != nil {
		t.Fatal(err)
	}
	var result SiteCreationResult
	if err := json.Unmarshal(output, &result); err != nil || result.DeploymentJobID == "" {
		t.Fatalf("result = %s, %v", output, err)
	}
	deploy, ok := f.app.Jobs.Get(result.DeploymentJobID)
	if !ok || deploy.Kind != "node.deployment" || deploy.User != "nodesite" {
		t.Fatalf("deployment job = %#v, %v", deploy, ok)
	}
	var payload nodeDeploymentRequest
	if err := json.Unmarshal(deploy.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RequiresJob != create.ID || payload.Domain != "app.example.test" || payload.Version != "22.11.0" || payload.Port != 3100 || payload.Actor != "admin" || payload.Stage != "" {
		t.Fatalf("deployment payload = %+v", payload)
	}
	// A retried attempt of the same creation job finds the same deployment.
	if payload.RequiresSiteRoot == "" {
		t.Fatal("deployment does not name the site root its creation made")
	}
	again, err := f.app.queueSiteCreationDeployment(create.ID, "nodesite", "node", payload.RequiresSiteRoot, mustCreationPlan(t, f.app, create))
	if err != nil || again.ID != deploy.ID {
		t.Fatalf("requeue = %s, %v; want %s", again.ID, err, deploy.ID)
	}
	// The site starts with a runnable starter application.
	public := filepath.Join(f.webRoot, "sites", "nodesite", "public")
	pkg, err := os.ReadFile(filepath.Join(public, "package.json"))
	if err != nil || !strings.Contains(string(pkg), `"start": "node server.js"`) {
		t.Fatalf("package.json = %s, %v", pkg, err)
	}
	if server, err := os.ReadFile(filepath.Join(public, "server.js")); err != nil || !strings.Contains(string(server), "process.env.PORT") || strings.Contains(string(server), "require('express')") {
		t.Fatalf("server.js = %s, %v", server, err)
	}
}

func mustCreationPlan(t *testing.T, app *App, create Job) *siteCreationDeploymentPlan {
	t.Helper()
	var request durableSiteCreationRequest
	if err := json.Unmarshal(create.Payload, &request); err != nil || request.Deployment == nil {
		t.Fatalf("creation payload plan: %v", err)
	}
	return request.Deployment
}

// A creation that fails before committing never deploys: if it failed
// before queueing, there is no deployment; if it failed after, the
// deployment refuses to run.
func TestDeploymentRunsOnlyAfterItsCreationCompleted(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	body := `{"site":"depsite","template":"node","domain":"dep.example.test","node_version":"22.11.0","port":3300,"backend":"http://127.0.0.1:3300"}`
	_, create, _ := queuedCreation(t, f.app, postSiteCreateWithKey(t, f.app, body, "admin", ""))
	deploy, err := f.app.queueSiteCreationDeployment(create.ID, "depsite", "node", "1:1", mustCreationPlan(t, f.app, create))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.requireCompletedSiteCreation(create.ID, "depsite", "1:1"); err == nil {
		t.Fatal("a deployment may run while its creation is still queued")
	}
	finishJob(t, f.app, create.ID, "failed")
	err = f.app.requireCompletedSiteCreation(create.ID, "depsite", "1:1")
	if err == nil || !isNonRetryableJobError(err) || !strings.Contains(err.Error(), "did not complete") {
		t.Fatalf("failed parent error = %v", err)
	}
	// The deployment job itself refuses before touching the host.
	if _, err := f.app.handleNodeDeploymentJob(context.Background(), deploy); err == nil || !strings.Contains(err.Error(), "did not complete") {
		t.Fatalf("deployment after failed creation = %v", err)
	}
	if err := f.app.requireCompletedSiteCreation("missing-job", "depsite", "1:1"); err == nil || !isNonRetryableJobError(err) {
		t.Fatalf("missing parent error = %v", err)
	}
	if err := f.app.requireCompletedSiteCreation(create.ID, "othersite", "1:1"); err == nil {
		t.Fatal("a parent for another site was accepted")
	}
	if err := f.app.requireCompletedSiteCreation("", "depsite", ""); err != nil {
		t.Fatalf("a standalone deployment has no parent: %v", err)
	}
}

func TestCompletedCreationReleasesItsDeploymentUntilTheSiteIsReplaced(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	f.app.Config.GitAllowedHosts = "github.com"
	body := `{"site":"okgit","template":"git","repository":"https://github.com/example/app.git"}`
	_, create, _ := queuedCreation(t, f.app, postSiteCreateWithKey(t, f.app, body, "admin", ""))
	output, err := f.app.handleSiteCreation(context.Background(), create)
	if err != nil {
		t.Fatal(err)
	}
	var result SiteCreationResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatal(err)
	}
	deploy, ok := f.app.Jobs.Get(result.DeploymentJobID)
	if !ok {
		t.Fatalf("deployment job %q not found", result.DeploymentJobID)
	}
	var operation siteOperationPayload
	if err := json.Unmarshal(deploy.Payload, &operation); err != nil || operation.RequiresJob != create.ID || operation.RequiresSiteRoot == "" {
		t.Fatalf("git deployment payload = %+v, %v", operation, err)
	}
	finishJob(t, f.app, create.ID, "completed")
	if err := f.app.requireCompletedSiteCreation(create.ID, "okgit", operation.RequiresSiteRoot); err != nil {
		t.Fatalf("completed parent: %v", err)
	}
	// The site is removed and created again under the same name before the
	// deployment runs: the deployment must not run against the new site.
	public := filepath.Join(f.webRoot, "sites", "okgit", "public")
	if err := os.RemoveAll(public); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(public, 0o755); err != nil {
		t.Fatal(err)
	}
	err = f.app.requireCompletedSiteCreation(create.ID, "okgit", operation.RequiresSiteRoot)
	if err == nil || !isNonRetryableJobError(err) || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("replaced site error = %v", err)
	}
}

// A worker lost after the creation committed leaves the job running; the
// retry finds its own committed creation and returns the recorded result
// instead of failing because the site exists.
func TestRetriedCreationReturnsItsCommittedResult(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	_, create, _ := queuedCreation(t, f.app, postSiteCreateWithKey(t, f.app, `{"site":"resume","template":"node","domain":"resume.example.test","node_version":"22.11.0","port":3400,"backend":"http://127.0.0.1:3400"}`, "admin", ""))
	claimed, ok, err := f.app.Jobs.Claim(create.ID, "worker-1")
	if err != nil || !ok {
		t.Fatalf("claim: %v, %v", ok, err)
	}
	first, err := f.app.handleSiteCreation(context.Background(), claimed)
	if err != nil {
		t.Fatal(err)
	}
	// The worker dies here, before the job is marked completed.
	persisted, ok := f.app.Jobs.Get(create.ID)
	if !ok {
		t.Fatal("creation job disappeared")
	}
	var checkpointed durableSiteCreationRequest
	if err := json.Unmarshal(persisted.Payload, &checkpointed); err != nil || checkpointed.Committing == nil {
		t.Fatalf("checkpoint = %+v, %v", checkpointed.Committing, err)
	}
	retry := claimed
	retry.Payload = persisted.Payload
	second, err := f.app.handleSiteCreation(context.Background(), retry)
	if err != nil {
		t.Fatalf("retry after commit: %v", err)
	}
	if string(second) != string(first) {
		t.Fatalf("retry result = %s, want %s", second, first)
	}
	// Without its committed transaction, the checkpoint proves nothing.
	forged := checkpointed
	forged.Committing = &siteCreationCheckpoint{TransactionID: "missing", RootIdentity: checkpointed.Committing.RootIdentity, Result: checkpointed.Committing.Result}
	if _, ok := f.app.committedSiteCreationResult(forged); ok {
		t.Fatal("a checkpoint without a committed transaction was accepted")
	}
	for _, id := range []string{"../escape", ".hidden", ""} {
		forged.Committing.TransactionID = id
		if _, ok := f.app.committedSiteCreationResult(forged); ok {
			t.Fatalf("transaction ID %q was accepted", id)
		}
	}
	// A site replaced after the commit is not this job's creation.
	public := filepath.Join(f.webRoot, "sites", "resume", "public")
	if err := os.RemoveAll(public); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.handleSiteCreation(context.Background(), retry); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("retry against a replaced site = %v, want already exists", err)
	}
}

// A second request for a site that now exists fails before it queues a
// deployment, so it can never deploy its repository into the first site.
func TestSecondCreationOfAnExistingSiteQueuesNoDeployment(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	f.app.Config.GitAllowedHosts = "github.com"
	_, first, _ := queuedCreation(t, f.app, postSiteCreateWithKey(t, f.app, `{"site":"twice","template":"git","repository":"https://github.com/example/a.git"}`, "admin", "first"))
	_, second, _ := queuedCreation(t, f.app, postSiteCreateWithKey(t, f.app, `{"site":"twice","template":"git","repository":"https://github.com/example/b.git"}`, "admin", "second"))
	if _, err := f.app.handleSiteCreation(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.handleSiteCreation(context.Background(), second); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second creation = %v, want already exists", err)
	}
	jobs, err := f.app.Jobs.ListWithError(20)
	if err != nil {
		t.Fatal(err)
	}
	deployments := 0
	for _, job := range jobs {
		if job.Kind == siteOperationKind {
			deployments++
			var operation siteOperationPayload
			if err := json.Unmarshal(job.Payload, &operation); err != nil || operation.RequiresJob != first.ID {
				t.Fatalf("deployment %s belongs to %q, want %s", job.ID, operation.RequiresJob, first.ID)
			}
		}
	}
	if deployments != 1 {
		t.Fatalf("deployments queued = %d, want 1", deployments)
	}
}

func TestSiteCreationWithoutItsDeploymentPlanRefusesToRun(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	for _, request := range []durableSiteCreationRequest{
		{Site: "noplan", Template: "node", Actor: "admin"},
		{Site: "wrongplan", Template: "php", Actor: "admin", Deployment: &siteCreationDeploymentPlan{Kind: "node.deployment"}},
	} {
		item := Job{ID: "create-" + request.Site, Kind: "site.create"}
		item.Payload, _ = json.Marshal(request)
		if _, err := f.app.handleSiteCreation(context.Background(), item); err == nil || !isNonRetryableJobError(err) {
			t.Fatalf("%s: err = %v", request.Site, err)
		}
		if _, err := os.Stat(filepath.Join(f.webRoot, "sites", request.Site)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: refused creation left a site: %v", request.Site, err)
		}
	}
}

// A deployment that cannot be queued fails the creation, which rolls back.
func TestSiteCreationRollsBackWhenItsDeploymentCannotBeQueued(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	item := Job{ID: "create-badplan", Kind: "site.create"}
	item.Payload, _ = json.Marshal(durableSiteCreationRequest{Site: "badplan", Template: "node", Actor: "admin", Deployment: &siteCreationDeploymentPlan{Kind: "node.deployment", Payload: json.RawMessage(`{"site":"another"}`)}})
	if _, err := f.app.handleSiteCreation(context.Background(), item); err == nil || !strings.Contains(err.Error(), "queue the site's deployment") {
		t.Fatalf("err = %v", err)
	}
	if exists, err := f.app.siteExists("badplan"); err != nil || exists {
		t.Fatalf("site exists after rolled-back creation: %v, %v", exists, err)
	}
	if pending := pendingTransactions(t, f.app.Config.RecoveryRoot); len(pending) != 0 {
		t.Fatalf("pending recovery transactions: %v", pending)
	}
}

func TestGitAndNodeSiteTemplatesRejectUndeployableRequests(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	f.app.Config.GitAllowedHosts = "github.com"
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"git missing repository": {`{"site":"g1","template":"git"}`, http.StatusUnprocessableEntity},
		"git host not allowed":   {`{"site":"g2","template":"git","repository":"https://evil.test/x.git"}`, http.StatusUnprocessableEntity},
		"git credentials in url": {`{"site":"g3","template":"git","repository":"https://user:pw@github.com/x/y.git"}`, http.StatusUnprocessableEntity},
		"git ssh needs a key":    {`{"site":"g4","template":"git","repository":"git@github.com:x/y.git"}`, http.StatusUnprocessableEntity},
		"git bad ref":            {`{"site":"g5","template":"git","repository":"https://github.com/x/y.git","ref":"-x"}`, http.StatusUnprocessableEntity},
		"node missing domain":    {`{"site":"n1","template":"node","node_version":"22.11.0","port":3000,"backend":"http://127.0.0.1:3000"}`, http.StatusUnprocessableEntity},
		"node bad version":       {`{"site":"n2","template":"node","domain":"app.example.test","node_version":"latest","port":3000,"backend":"http://127.0.0.1:3000"}`, http.StatusUnprocessableEntity},
		"node privileged port":   {`{"site":"n3","template":"node","domain":"app.example.test","node_version":"22.11.0","port":80,"backend":"http://127.0.0.1:80"}`, http.StatusUnprocessableEntity},
		"node public backend":    {`{"site":"n4","template":"node","domain":"app.example.test","node_version":"22.11.0","port":3000,"backend":"http://203.0.113.5:3000"}`, http.StatusUnprocessableEntity},
	} {
		response := postSiteCreateWithKey(t, f.app, tc.body, "admin", "")
		if response.Code != tc.want {
			t.Errorf("%s: status %d, want %d: %s", name, response.Code, tc.want, response.Body.String())
		}
	}
	if jobs, err := f.app.Jobs.ListWithError(100); err != nil || len(jobs) != 0 {
		t.Fatalf("rejected requests queued jobs: %v, %v", jobs, err)
	}
}

// A token request whose identity is missing queues nothing.
func TestSiteTemplateDeploymentRequiresTokenIdentity(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	f.app.Config.GitAllowedHosts = "github.com"
	response := postSiteCreate(t, f.app, `{"site":"noid","template":"git","repository":"https://github.com/example/app.git"}`, "admin")
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401: %s", response.Code, response.Body.String())
	}
	if jobs, err := f.app.Jobs.ListWithError(10); err != nil || len(jobs) != 0 {
		t.Fatalf("jobs = %v, %v; want none", jobs, err)
	}
}

func TestCustomerNodeSiteTemplateRequiresVerifiedDomain(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	accounts, err := OpenAccountStore(filepath.Join(f.root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.Create("customer", "a sufficiently long customer password", testTOTPSecret, "starter", nil); err != nil {
		t.Fatal(err)
	}
	f.app.Accounts = accounts
	f.app.Auth.Accounts = accounts
	body := `{"site":"custnode","template":"node","domain":"app.example.test","node_version":"22.11.0","port":3200,"backend":"http://127.0.0.1:3200"}`
	response := postSiteCreateWithKey(t, f.app, body, "customer", "")
	if response.Code == http.StatusAccepted {
		t.Fatalf("customer created a Node site for an unverified domain: %s", response.Body.String())
	}
	if account, ok := accounts.Get("customer"); !ok || len(account.Sites) != 0 {
		t.Fatalf("refused request assigned a site: %#v", account)
	}
}
