// Package evidence reports which release workflows ran on a commit and what
// they concluded, from the GitHub Actions API.
//
// It replaces hand-written evidence snapshots, which went stale on every
// merge. The report states CI facts only: which run covered which source,
// and its result. Whether a production gate is closed remains a reviewed
// decision recorded in docs/V1_PRODUCTION_GATES.md.
package evidence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Scope says which runs count as evidence for a commit. Runs are matched by
// content, not by SHA: a rebase merge gives the merged commit a new SHA, and
// a multi-commit push runs workflows on its tip only, so the commit that
// last changed the code often has no run of its own.
type Scope int

const (
	// Tree checks count a run on any commit with an identical tree.
	Tree Scope = iota
	// Code checks count a run on any commit whose non-Markdown files are
	// identical. CI integration skips Markdown-only pushes on the same rule.
	Code
)

func (s Scope) String() string {
	if s == Tree {
		return "identical tree"
	}
	return "identical code"
}

// Check is one workflow whose result is release evidence.
type Check struct {
	Name     string
	Workflow string // workflow file name under .github/workflows
	Scope    Scope
	// Variant requires this case-insensitive fragment in a run's display
	// title. Use it when one workflow implements multiple independent gates.
	Variant string
	// CalledBy accepts reusable-workflow callers only when their run contains
	// the named job prefix. GitHub attributes a reusable workflow run to its
	// caller, not to the reusable workflow file itself.
	CalledBy []WorkflowCaller
}

// WorkflowCaller identifies a workflow that invokes this check as a reusable
// workflow. RequiredJobPrefix prevents unrelated runs of that caller from
// being counted as evidence.
type WorkflowCaller struct {
	Workflow          string
	RequiredJobPrefix string
}

// DefaultChecks are the workflows the release gates cite.
var DefaultChecks = []Check{
	{Name: "Documentation", Workflow: "docs.yml", Scope: Tree},
	{Name: "CI (pull request)", Workflow: "ci.yml", Scope: Code},
	{Name: "CodeQL", Workflow: "codeql.yml", Scope: Code},
	{Name: "CI integration", Workflow: "ci-integration.yml", Scope: Code},
	{Name: "Installation smoke", Workflow: "install-smoke.yml", Scope: Code, CalledBy: []WorkflowCaller{{Workflow: "release-preflight.yml", RequiredJobPrefix: "Install-test the versioned release archive /"}}},
	{Name: "Installed recovery cohort", Workflow: "recovery-cohort.yml", Scope: Code},
	{Name: "Quota-enabled install smoke (ext4)", Workflow: "quota-install-smoke.yml", Scope: Code, Variant: "ext4"},
	{Name: "Quota-enabled install smoke (XFS)", Workflow: "quota-install-smoke.yml", Scope: Code, Variant: "xfs"},
	{Name: "N-1 upgrade smoke", Workflow: "upgrade-smoke.yml", Scope: Code},
}

// Run is a workflow run as the Actions API reports it.
type Run struct {
	ID           int64     `json:"id"`
	DisplayTitle string    `json:"display_title"`
	Event        string    `json:"event"`
	HeadSHA      string    `json:"head_sha"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	HTMLURL      string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
}

// Jobs counts a run's jobs by outcome.
type Jobs struct {
	Total, Passed, Failed, Queued, Waiting, Running, Unknown int
}

// ActionJob is the identifying state of one Actions job.
type ActionJob struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// Result is the evidence found for one check.
type Result struct {
	Check Check
	// Run is the selected equivalent run, or, when none exists, the latest
	// run on any commit (Matches is then false). Nil if the workflow has
	// not run within the inspected history.
	Run     *Run
	Matches bool
	Jobs    Jobs
}

// Repository compares commits by content.
type Repository interface {
	// Equivalent reports whether a and b have identical trees, or with
	// codeOnly identical non-Markdown files. It returns false, not an error,
	// for a commit it cannot obtain.
	Equivalent(ctx context.Context, a, b string, codeOnly bool) (bool, error)
}

// Client reads workflow runs from the GitHub Actions API.
type Client struct {
	BaseURL string // e.g. https://api.github.com
	Repo    string // owner/name
	Token   string // optional; unauthenticated requests are rate limited
	HTTP    *http.Client
}

const maxTransientAttempts = 4

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	if !repoPattern.MatchString(c.Repo) {
		return fmt.Errorf("invalid repository %q", c.Repo)
	}
	endpoint := strings.TrimSuffix(c.BaseURL, "/") + "/repos/" + c.Repo + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	for attempt := 0; attempt < maxTransientAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		resp, err := client.Do(req)
		if err != nil {
			if attempt+1 < maxTransientAttempts && ctx.Err() == nil {
				if retryErr := waitRetry(ctx, attempt, ""); retryErr != nil {
					return fmt.Errorf("GET %s: retry interrupted: %w", path, retryErr)
				}
				continue
			}
			return fmt.Errorf("GET %s: %w", path, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		closeErr := resp.Body.Close()
		if readErr != nil {
			if attempt+1 < maxTransientAttempts && ctx.Err() == nil {
				if retryErr := waitRetry(ctx, attempt, ""); retryErr != nil {
					return fmt.Errorf("read %s: retry interrupted: %w", path, retryErr)
				}
				continue
			}
			return fmt.Errorf("read %s: %w", path, readErr)
		}
		if resp.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, out); err != nil {
				return fmt.Errorf("decode %s: %w", path, err)
			}
			return nil
		}
		if attempt+1 < maxTransientAttempts && transientGitHubStatus(resp.StatusCode) {
			if err := waitRetry(ctx, attempt, resp.Header.Get("Retry-After")); err != nil {
				return fmt.Errorf("GET %s: retry interrupted: %w", path, err)
			}
			continue
		}
		if closeErr != nil {
			return fmt.Errorf("GET %s: close response: %w", path, closeErr)
		}
		return fmt.Errorf("GET %s: %s: %s", path, resp.Status, strings.TrimSpace(string(body)))
	}
	return fmt.Errorf("GET %s: retry attempts exhausted", path)
}

func transientGitHubStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func waitRetry(ctx context.Context, attempt int, retryAfter string) error {
	delay := 250 * time.Millisecond * time.Duration(1<<attempt)
	if retryDelay, err := time.ParseDuration(strings.TrimSpace(retryAfter) + "s"); err == nil && retryDelay > delay {
		delay = retryDelay
	} else if retryAt, err := http.ParseTime(retryAfter); err == nil {
		if retryDelay := time.Until(retryAt); retryDelay > delay {
			delay = retryDelay
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Runs lists a workflow's runs, newest first, optionally only those on sha.
func (c *Client) Runs(ctx context.Context, workflow, sha string, limit int) ([]Run, error) {
	query := url.Values{"per_page": {fmt.Sprint(limit)}}
	if sha != "" {
		query.Set("head_sha", sha)
	}
	var page struct {
		Runs []Run `json:"workflow_runs"`
	}
	if err := c.get(ctx, "/actions/workflows/"+url.PathEscape(workflow)+"/runs", query, &page); err != nil {
		return nil, err
	}
	return page.Runs, nil
}

// maxJobPages bounds a run's job listing; a 50-repetition cohort has a few
// hundred jobs.
const maxJobPages = 10

// Jobs counts the jobs of a run's latest attempt.
func (c *Client) Jobs(ctx context.Context, runID int64) (Jobs, error) {
	counts, _, err := c.JobsWithDetails(ctx, runID)
	return counts, err
}

// JobsWithDetails returns bounded job counts and names from the latest run
// attempt. Names are needed to identify reusable workflows in caller runs.
func (c *Client) JobsWithDetails(ctx context.Context, runID int64) (Jobs, []ActionJob, error) {
	var counts Jobs
	var details []ActionJob
	for page := 1; page <= maxJobPages; page++ {
		var listing struct {
			TotalCount int         `json:"total_count"`
			Jobs       []ActionJob `json:"jobs"`
		}
		query := url.Values{"filter": {"latest"}, "per_page": {"100"}, "page": {fmt.Sprint(page)}}
		if err := c.get(ctx, fmt.Sprintf("/actions/runs/%d/jobs", runID), query, &listing); err != nil {
			return Jobs{}, nil, err
		}
		for _, job := range listing.Jobs {
			details = append(details, job)
			counts.add(job)
		}
		if len(listing.Jobs) < 100 || counts.Total >= listing.TotalCount {
			return counts, details, nil
		}
	}
	return Jobs{}, nil, fmt.Errorf("run %d has more than %d jobs", runID, maxJobPages*100)
}

func (counts *Jobs) add(job ActionJob) {
	counts.Total++
	switch job.Status {
	case "completed":
		if job.Conclusion == "success" || job.Conclusion == "skipped" {
			counts.Passed++
		} else {
			counts.Failed++
		}
	case "queued", "pending", "requested":
		counts.Queued++
	case "waiting":
		counts.Waiting++
	case "in_progress":
		counts.Running++
	default:
		counts.Unknown++
	}
}

// reusableJobOutcome aggregates every job a reusable workflow contributed to
// a caller run (one per matrix entry or shard). It reports success only when
// all of them succeeded, and is pending while any of them has not finished.
func reusableJobOutcome(details []ActionJob, prefix string) (Jobs, string, string, bool) {
	var counts Jobs
	status, conclusion := "completed", "success"
	for _, job := range details {
		if !strings.HasPrefix(job.Name, prefix) {
			continue
		}
		counts.add(job)
		switch {
		case job.Status != "completed":
			if status == "completed" {
				status, conclusion = job.Status, ""
			}
		case status == "completed" && conclusion == "success" && job.Conclusion != "success" && job.Conclusion != "skipped":
			conclusion = job.Conclusion
		}
	}
	return counts, status, conclusion, counts.Total > 0
}

// selectRun picks the evidence among runs on one commit, newest first. A
// newer cancelled run (superseded by concurrency) must not hide an older
// completed one.
func selectRun(runs []Run) *Run {
	for i := range runs {
		if runs[i].Conclusion != "cancelled" {
			return &runs[i]
		}
	}
	if len(runs) > 0 {
		return &runs[0]
	}
	return nil
}

// RunHistory is how many of a workflow's most recent runs are inspected.
const RunHistory = 100

// Collect finds the evidence for each check.
func Collect(ctx context.Context, c *Client, repo Repository, commit string, checks []Check) ([]Result, error) {
	type key struct {
		sha      string
		codeOnly bool
	}
	equivalent := map[key]bool{}
	results := make([]Result, 0, len(checks))
	type runEvidence struct {
		run            Run
		requiredPrefix string
	}
	for _, check := range checks {
		result := Result{Check: check}
		runs, err := c.Runs(ctx, check.Workflow, "", RunHistory)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", check.Name, err)
		}
		candidates := make([]runEvidence, 0, len(runs))
		for _, run := range runs {
			candidates = append(candidates, runEvidence{run: run})
		}
		for _, caller := range check.CalledBy {
			callerRuns, callerErr := c.Runs(ctx, caller.Workflow, "", RunHistory)
			if callerErr != nil {
				return nil, fmt.Errorf("%s caller %s: %w", check.Name, caller.Workflow, callerErr)
			}
			for _, run := range callerRuns {
				candidates = append(candidates, runEvidence{run: run, requiredPrefix: caller.RequiredJobPrefix})
			}
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			return candidates[i].run.CreatedAt.After(candidates[j].run.CreatedAt)
		})
		var matching, relevant []runEvidence
		for _, candidate := range candidates {
			run := candidate.run
			if check.Variant != "" && !strings.Contains(strings.ToLower(run.DisplayTitle), strings.ToLower(check.Variant)) {
				continue
			}
			relevant = append(relevant, candidate)
			k := key{run.HeadSHA, check.Scope == Code}
			same, seen := equivalent[k]
			if !seen {
				if same, err = repo.Equivalent(ctx, run.HeadSHA, commit, k.codeOnly); err != nil {
					return nil, fmt.Errorf("%s: %w", check.Name, err)
				}
				equivalent[k] = same
			}
			if same {
				matching = append(matching, candidate)
			}
		}
		selected := false
		jobsByRun := make(map[int64]Jobs)
		selectCandidate := func(candidates []runEvidence, equivalent bool) error {
			for _, candidate := range candidates {
				evidenceRun := candidate.run
				if candidate.requiredPrefix != "" {
					_, details, jobsErr := c.JobsWithDetails(ctx, candidate.run.ID)
					if jobsErr != nil {
						return fmt.Errorf("%s reusable-workflow job lookup: %w", check.Name, jobsErr)
					}
					counts, status, conclusion, found := reusableJobOutcome(details, candidate.requiredPrefix)
					if !found {
						continue
					}
					evidenceRun.Status = status
					evidenceRun.Conclusion = conclusion
					jobsByRun[candidate.run.ID] = counts
				}
				result.Run = &evidenceRun
				result.Matches = equivalent
				selected = true
				return nil
			}
			return nil
		}
		matchingCompleted := make([]runEvidence, 0, len(matching))
		for _, candidate := range matching {
			if candidate.run.Conclusion != "cancelled" {
				matchingCompleted = append(matchingCompleted, candidate)
			}
		}
		if err := selectCandidate(matchingCompleted, true); err != nil {
			return nil, err
		}
		if !selected {
			if err := selectCandidate(matching, true); err != nil {
				return nil, err
			}
		}
		if !selected {
			relevantCompleted := make([]runEvidence, 0, len(relevant))
			for _, candidate := range relevant {
				if candidate.run.Conclusion != "cancelled" {
					relevantCompleted = append(relevantCompleted, candidate)
				}
			}
			if err := selectCandidate(relevantCompleted, false); err != nil {
				return nil, err
			}
			if !selected {
				if err := selectCandidate(relevant, false); err != nil {
					return nil, err
				}
			}
		}
		if result.Run != nil {
			if jobs, ok := jobsByRun[result.Run.ID]; ok {
				result.Jobs = jobs
			} else if result.Jobs, err = c.Jobs(ctx, result.Run.ID); err != nil {
				return nil, fmt.Errorf("%s: %w", check.Name, err)
			}
		}
		results = append(results, result)
	}
	return results, nil
}

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Git is a Repository backed by a local checkout. A run's commit may be
// missing locally (for example a deleted pull-request branch); Git fetches
// it by SHA, which adds objects but changes no ref.
type Git struct {
	Dir string
	// Fetch obtains a missing commit; nil disables fetching.
	Fetch func(ctx context.Context, sha string) error
}

// FetchFromOrigin fetches a commit from the checkout's origin remote.
func (g Git) FetchFromOrigin(ctx context.Context, sha string) error {
	_, err := g.run(ctx, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", sha)
	return err
}

// Resolve returns the full SHA of rev.
func (g Git) Resolve(ctx context.Context, rev string) (string, error) {
	if strings.HasPrefix(rev, "-") {
		return "", fmt.Errorf("invalid revision %q", rev)
	}
	commit, err := g.run(ctx, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", err
	}
	if !shaPattern.MatchString(commit) {
		return "", fmt.Errorf("could not resolve %q to a commit", rev)
	}
	return commit, nil
}

// ReadFileAt reads a repository file from a specific immutable commit without
// checking out or executing that commit's contents.
func (g Git) ReadFileAt(ctx context.Context, commit, file string) ([]byte, error) {
	if !shaPattern.MatchString(commit) {
		return nil, fmt.Errorf("invalid source commit %q", commit)
	}
	if file == "" || strings.HasPrefix(file, "/") || strings.Contains(file, "..") || strings.ContainsAny(file, "\x00\r\n") {
		return nil, fmt.Errorf("invalid repository file path %q", file)
	}
	if !g.available(ctx, commit) {
		return nil, fmt.Errorf("source commit %s is unavailable", short(commit))
	}
	cmd := exec.CommandContext(ctx, "git", "show", commit+":"+file)
	cmd.Dir = g.Dir
	content, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", file, short(commit), err)
	}
	return content, nil
}

func (g Git) available(ctx context.Context, sha string) bool {
	if _, err := g.run(ctx, "cat-file", "-e", sha+"^{commit}"); err == nil {
		return true
	}
	if g.Fetch == nil || g.Fetch(ctx, sha) != nil {
		return false
	}
	_, err := g.run(ctx, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// Equivalent implements Repository.
func (g Git) Equivalent(ctx context.Context, a, b string, codeOnly bool) (bool, error) {
	if !shaPattern.MatchString(a) || !shaPattern.MatchString(b) {
		return false, nil
	}
	if a == b {
		return true, nil
	}
	if !g.available(ctx, a) || !g.available(ctx, b) {
		return false, nil
	}
	args := []string{"diff", "--quiet", "--no-ext-diff", a, b}
	if codeOnly {
		// Same rule as CI integration's paths-ignore: '**/*.md'.
		args = append(args, "--", ".", ":(glob,exclude)**/*.md")
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.Dir
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	default:
		return false, fmt.Errorf("compare %s with %s: %w", short(a), short(b), err)
	}
}

func (g Git) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.Dir
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(output)), nil
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func outcome(run *Run) string {
	if run.Status != "completed" {
		switch run.Status {
		case "in_progress":
			return "⏳ in progress"
		case "queued", "pending", "requested":
			return "⏳ queued"
		case "waiting":
			return "⏳ waiting"
		default:
			return "❔ " + run.Status
		}
	}
	switch run.Conclusion {
	case "success":
		return "✅ passed"
	case "failure":
		return "❌ failed"
	case "timed_out":
		return "❌ timed out"
	case "cancelled":
		return "⛔ cancelled"
	case "skipped":
		return "➖ skipped"
	default:
		return "❔ " + run.Conclusion
	}
}

func jobSummary(jobs Jobs) string {
	if jobs.Total == 0 {
		return "—"
	}
	text := fmt.Sprintf("%d/%d passed", jobs.Passed, jobs.Total)
	if jobs.Failed > 0 {
		text += fmt.Sprintf(", %d failed", jobs.Failed)
	}
	if jobs.Queued > 0 {
		text += fmt.Sprintf(", %d queued", jobs.Queued)
	}
	if jobs.Waiting > 0 {
		text += fmt.Sprintf(", %d waiting", jobs.Waiting)
	}
	if jobs.Running > 0 {
		text += fmt.Sprintf(", %d running", jobs.Running)
	}
	if jobs.Unknown > 0 {
		text += fmt.Sprintf(", %d unknown status", jobs.Unknown)
	}
	return text
}

// Render writes the report as Markdown.
func Render(w io.Writer, repo, commit string, generated time.Time, results []Result) error {
	return render(w, repo, commit, generated, results, nil)
}

// RenderWithGates writes CI results and the reviewed production-gate state
// from the same immutable source commit.
func RenderWithGates(w io.Writer, repo, commit string, generated time.Time, results []Result, gates GateReport) error {
	return render(w, repo, commit, generated, results, &gates)
}

func render(w io.Writer, repo, commit string, generated time.Time, results []Result, gates *GateReport) error {
	commitURL := func(sha string) string {
		return fmt.Sprintf("[`%s`](https://github.com/%s/commit/%s)", sha, repo, sha)
	}
	ranOn := func(run *Run) string {
		if run.HeadSHA == commit {
			return "this commit"
		}
		return fmt.Sprintf("`%s` (%s)", short(run.HeadSHA), run.Event)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Exact-source release evidence\n\nSource commit: %s  \n", commitURL(commit))
	fmt.Fprintf(&b, "Report generated: %s  \n", generated.UTC().Format("2006-01-02 15:04 UTC"))
	fmt.Fprintf(&b, "Workflow history inspected: latest %d runs per check. Run freshness is measured from each run's creation time.\n\n", RunHistory)
	b.WriteString("A run counts when its commit has the same content as this source: an identical tree for documentation, identical non-Markdown files for code checks.\n\n")
	b.WriteString("| Check | Content match | Result | Ran on | Run age | Run | Jobs |\n|---|---|---|---|---|---|---|\n")
	missing, passed, incomplete, failed := 0, 0, 0, 0
	for _, r := range results {
		if !r.Matches || r.Run == nil {
			missing++
			incomplete++
		} else if r.Run.Status != "completed" {
			incomplete++
		} else {
			switch r.Run.Conclusion {
			case "success":
				passed++
			case "failure", "timed_out", "startup_failure":
				failed++
			default:
				incomplete++
			}
		}
		switch {
		case r.Run == nil:
			fmt.Fprintf(&b, "| %s | %s | — no runs | — | — | — | — |\n", r.Check.Name, r.Check.Scope)
		case !r.Matches:
			fmt.Fprintf(&b, "| %s | %s | ⚠️ no equivalent run; latest was %s | %s | %s | [%d](%s) | %s |\n",
				r.Check.Name, r.Check.Scope, outcome(r.Run), ranOn(r.Run), runAge(generated, r.Run.CreatedAt), r.Run.ID, r.Run.HTMLURL, jobSummary(r.Jobs))
		default:
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | [%d](%s) | %s |\n",
				r.Check.Name, r.Check.Scope, outcome(r.Run), ranOn(r.Run), runAge(generated, r.Run.CreatedAt), r.Run.ID, r.Run.HTMLURL, jobSummary(r.Jobs))
		}
	}
	fmt.Fprintf(&b, "\n**Executable checks:** %d passed, %d incomplete, %d failed, %d without equivalent evidence.\n\n", passed, incomplete, failed, missing)
	if missing > 0 {
		fmt.Fprintf(&b, "%d check(s) have no run on equivalent content; their latest results describe different code and do not count for this source.\n\n", missing)
	}
	if gates != nil {
		fmt.Fprintf(&b, "## Production release gates\n\n**Decision recorded at this source:** %s  \n", gates.ProductionStatus)
		fmt.Fprintf(&b, "**P0 gate table last updated:** %s (%s)\n\n", gates.LastUpdated.Format("2006-01-02"), documentAge(generated, gates.LastUpdated))
		b.WriteString("These statuses are read from `docs/V1_PRODUCTION_GATES.md` in the exact source commit above.\n\n")
		b.WriteString("### P0 requirements recorded complete\n\n")
		completeCount := 0
		for _, gate := range gates.Gates {
			if gate.Complete {
				fmt.Fprintf(&b, "- %s — %s\n", gate.Requirement, gate.Status)
				completeCount++
			}
		}
		if completeCount == 0 {
			b.WriteString("- None\n")
		}
		b.WriteString("\n### P0 requirements incomplete or requiring follow-up\n\n")
		incompleteCount := 0
		for _, gate := range gates.Gates {
			if !gate.Complete {
				fmt.Fprintf(&b, "- %s — %s\n", gate.Requirement, gate.Status)
				incompleteCount++
			}
		}
		if incompleteCount == 0 {
			b.WriteString("- None\n")
		}
		fmt.Fprintf(&b, "\n**P0 summary:** %d complete; %d incomplete of %d.\n", completeCount, incompleteCount, len(gates.Gates))
	}
	b.WriteString("\nThis report summarizes workflow evidence and the reviewed P0 table; it does not independently approve a release.\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func runAge(now, then time.Time) string {
	if then.IsZero() {
		return "unknown"
	}
	age := now.Sub(then)
	if age < 0 {
		return "clock skew"
	}
	switch {
	case age < time.Hour:
		return fmt.Sprintf("%dm", int(age.Round(time.Minute)/time.Minute))
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh", int(age.Round(time.Hour)/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(age.Round(24*time.Hour)/(24*time.Hour)))
	}
}

func documentAge(now, updated time.Time) string {
	nowDate := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	updatedDate := time.Date(updated.UTC().Year(), updated.UTC().Month(), updated.UTC().Day(), 0, 0, 0, 0, time.UTC)
	days := int(nowDate.Sub(updatedDate) / (24 * time.Hour))
	if days < 0 {
		return "updated date is in the future"
	}
	if days == 0 {
		return "updated today (date precision)"
	}
	return fmt.Sprintf("%d calendar day(s) before report", days)
}
