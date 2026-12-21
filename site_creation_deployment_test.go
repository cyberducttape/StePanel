package stepanel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A token request whose identity is missing queues neither job.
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

func TestGitSiteTemplateQueuesCreationThenDeployment(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	f.app.Config.GitAllowedHosts = "github.com"
	body := `{"site":"gitsite","template":"git","repository":"https://github.com/example/app.git","ref":"release"}`
	response := postSiteCreateWithKey(t, f.app, body, "admin", "git-site-1")
	if response.Code != http.StatusAccepted {
		t.Fatalf("create status %d: %s", response.Code, response.Body.String())
	}
	var queued map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &queued); err != nil {
		t.Fatal(err)
	}
	create, ok := f.app.Jobs.Get(queued["job_id"])
	if !ok || create.Kind != "site.create" || create.User != "gitsite" {
		t.Fatalf("creation job = %#v, %v", create, ok)
	}
	deploy, ok := f.app.Jobs.Get(queued["deployment_job_id"])
	if !ok || deploy.Kind != siteOperationKind || deploy.User != "gitsite" {
		t.Fatalf("deployment job = %#v, %v (response %v)", deploy, ok, queued)
	}
	if queued["deployment_status_url"] != "/api/jobs/"+deploy.ID {
		t.Fatalf("deployment status url = %q", queued["deployment_status_url"])
	}
	// Same owner, queued later: the job store runs it after creation.
	if deploy.StartedAt.Before(create.StartedAt) || (deploy.StartedAt.Equal(create.StartedAt) && deploy.ID < create.ID) {
		t.Fatalf("deployment is ordered before creation: create=%v/%s deploy=%v/%s", create.StartedAt, create.ID, deploy.StartedAt, deploy.ID)
	}
	var payload siteOperationPayload
	if err := json.Unmarshal(deploy.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Operation != "git.deploy" || payload.Site != "gitsite" || payload.Actor != "admin" || payload.Path != "/api/sites/git-deploy" {
		t.Fatalf("deployment payload = %+v", payload)
	}
	var git gitDeployRequest
	if err := json.Unmarshal(payload.Body, &git); err != nil || git.Repository != "https://github.com/example/app.git" || git.Ref != "release" || git.Site != "gitsite" {
		t.Fatalf("deployment body = %s, %v", payload.Body, err)
	}

	// A retry with the same key returns both jobs and queues nothing new.
	retry := postSiteCreateWithKey(t, f.app, body, "admin", "git-site-1")
	var replayed map[string]string
	if err := json.Unmarshal(retry.Body.Bytes(), &replayed); err != nil || retry.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", retry.Code, retry.Body.String())
	}
	if replayed["job_id"] != create.ID || replayed["deployment_job_id"] != deploy.ID {
		t.Fatalf("retry jobs = %v, want %s and %s", replayed, create.ID, deploy.ID)
	}
	// The same key with another repository is a different request.
	conflict := postSiteCreateWithKey(t, f.app, strings.Replace(body, "app.git", "other.git", 1), "admin", "git-site-1")
	if conflict.Code != http.StatusConflict {
		t.Fatalf("changed repository retry status = %d, want 409: %s", conflict.Code, conflict.Body.String())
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
		"node remote backend":    {`{"site":"n4","template":"node","domain":"app.example.test","node_version":"22.11.0","port":3000,"backend":"http://203.0.113.5:3000"}`, http.StatusUnprocessableEntity},
	} {
		response := postSiteCreateWithKey(t, f.app, tc.body, "admin", "")
		if response.Code != tc.want {
			t.Errorf("%s: status %d, want %d: %s", name, response.Code, tc.want, response.Body.String())
		}
	}
	jobs, err := f.app.Jobs.ListWithError(100)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("rejected requests queued jobs: %v", jobs)
	}
}

func TestNodeSiteTemplateQueuesNodeDeployment(t *testing.T) {
	f := newSiteCreationFixture(t, "")
	body := `{"site":"nodesite","template":"node","domain":"App.Example.test","node_version":"22.11.0","port":3100,"backend":"http://127.0.0.1:3100"}`
	response := postSiteCreateWithKey(t, f.app, body, "admin", "")
	if response.Code != http.StatusAccepted {
		t.Fatalf("create status %d: %s", response.Code, response.Body.String())
	}
	var queued map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &queued); err != nil {
		t.Fatal(err)
	}
	deploy, ok := f.app.Jobs.Get(queued["deployment_job_id"])
	if !ok || deploy.Kind != "node.deployment" || deploy.User != "nodesite" {
		t.Fatalf("deployment job = %#v, %v", deploy, ok)
	}
	var payload nodeDeploymentRequest
	if err := json.Unmarshal(deploy.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Site != "nodesite" || payload.Domain != "app.example.test" || payload.Version != "22.11.0" || payload.Port != 3100 || payload.Backend != "http://127.0.0.1:3100" || payload.Actor != "admin" || payload.Stage != "" || payload.Snapshot != nil {
		t.Fatalf("deployment payload = %+v", payload)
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
	response := postSiteCreate(t, f.app, body, "customer")
	if response.Code == http.StatusAccepted {
		t.Fatalf("customer created a Node site for an unverified domain: %s", response.Body.String())
	}
	if account, ok := accounts.Get("customer"); !ok || len(account.Sites) != 0 {
		t.Fatalf("refused request assigned a site: %#v", account)
	}
}

func TestGitAndNodeSiteCreationPublishesAnEmptySite(t *testing.T) {
	for _, template := range []string{"git", "node"} {
		f := newSiteCreationFixture(t, "")
		site := template + "-empty"
		item := Job{ID: "create-" + site, Kind: "site.create", StartedAt: time.Now().UTC()}
		item.Payload, _ = json.Marshal(durableSiteCreationRequest{Site: site, Template: template, Actor: "admin"})
		output, err := f.app.handleSiteCreation(context.Background(), item)
		if err != nil {
			t.Fatalf("%s: %v", template, err)
		}
		entries, err := os.ReadDir(filepath.Join(f.webRoot, "sites", site, "public"))
		if err != nil || len(entries) != 0 {
			t.Fatalf("%s: public root entries = %v, %v; want an empty published root", template, entries, err)
		}
		var result SiteCreationResult
		if err := json.Unmarshal(output, &result); err != nil || result.Template != template || len(result.NextSteps) == 0 || !strings.Contains(result.NextSteps[0], "deployment") {
			t.Fatalf("%s: result = %s, %v", template, output, err)
		}
	}
}
