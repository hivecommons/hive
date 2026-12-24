package github

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/checkdrift"
)

const (
	// RequiredCheckDriftLookbackEnv overrides how far back a published
	// check context is considered current.
	RequiredCheckDriftLookbackEnv = "HIVE_REQUIRED_CHECK_DRIFT_LOOKBACK"
	// DefaultRequiredCheckDriftLookback is the window a workflow has to have
	// published a required context. Two weeks covers weekly scheduled jobs.
	DefaultRequiredCheckDriftLookback = 14 * 24 * time.Hour
	// DefaultRequiredCheckDriftMaxRuns caps how many recent runs of each
	// workflow a pass inspects. Every run costs one jobs listing; a few runs
	// per workflow cover jobs that only some events or paths start.
	DefaultRequiredCheckDriftMaxRuns = 3
	// requiredCheckDriftJobsPerPage is the jobs listing page size, and the
	// cap on every other listing page.
	requiredCheckDriftJobsPerPage = 100
	// requiredCheckDriftMaxPRHeads bounds how many recently updated pull
	// requests' heads are read for App-posted contexts. Each head costs a
	// status listing (and a check-run listing for a same-repo head), so the
	// cap keeps one pass affordable.
	requiredCheckDriftMaxPRHeads = 5
	// requiredCheckDriftRunsOverfetch and requiredCheckDriftMinRunsPerPage
	// size a workflow's run listing relative to the runs inspected.
	requiredCheckDriftRunsOverfetch  = 5
	requiredCheckDriftMinRunsPerPage = 20
)

// RequiredCheckDriftOptions configures one drift pass.
type RequiredCheckDriftOptions struct {
	// Lookback is how far back published contexts count. Zero uses the
	// default (or RequiredCheckDriftLookbackEnv).
	Lookback time.Duration
	// MaxRuns caps recent runs inspected per workflow. Zero uses the
	// default.
	MaxRuns int
	// Now is the clock (tests).
	Now func() time.Time
	// SkipRepo parks a repository for this pass (CI pressure, pause).
	SkipRepo func(repo string) bool
}

// RequiredCheckDriftResult summarises one pass.
type RequiredCheckDriftResult struct {
	// Scanned is how many watched repositories were evaluated.
	Scanned int
	// Findings is one entry per scanned repo, including satisfied and
	// unknown ones. Only Unknown or drifted findings are recorded in the
	// process-wide snapshot.
	Findings []checkdrift.Finding
}

// SweepRequiredCheckDrift detects a branch-protection configuration that no
// workflow can satisfy (hivecommons/pluk: protection required `test (22)`
// while the workflow published `test (ubuntu-latest, 22)`). For each watched
// repository it reads the required contexts from branch protection and the
// contexts the repository's workflows and Apps actually produced within the
// lookback window — workflow-run job names, the default-branch tip's check
// runs and statuses, and the check runs and statuses on recent pull request
// heads, where App-posted contexts that never target the default branch are
// observable — then records the finding for the dashboard and the commit-CI
// reason rewrite.
//
// It never changes branch protection: a finding carries the recommendation.
// A repository whose protection the App cannot read is recorded as unknown,
// not as drift. Merge-gate contexts (Prow's `tide`, DCO) are not workflow
// jobs by design and are left out of the comparison.
func (c *Client) SweepRequiredCheckDrift(ctx context.Context, opts RequiredCheckDriftOptions) (*RequiredCheckDriftResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	lookback := opts.Lookback
	if lookback <= 0 {
		lookback = durationFromEnv(RequiredCheckDriftLookbackEnv, DefaultRequiredCheckDriftLookback)
	}
	maxRuns := opts.MaxRuns
	if maxRuns <= 0 {
		maxRuns = DefaultRequiredCheckDriftMaxRuns
	}
	since := now().Add(-lookback)

	result := &RequiredCheckDriftResult{}
	for _, repo := range c.getRepos() {
		if opts.SkipRepo != nil && opts.SkipRepo(repo) {
			continue
		}
		owner, name := c.splitRepo(repo)
		full := owner + "/" + name
		f := c.requiredCheckDriftForRepo(ctx, owner, name, full, since, maxRuns)
		result.Scanned++
		result.Findings = append(result.Findings, f)
	}
	checkdrift.Replace(result.Findings)
	return result, nil
}

func (c *Client) requiredCheckDriftForRepo(ctx context.Context, owner, repo, full string, since time.Time, maxRuns int) checkdrift.Finding {
	branch, err := c.DefaultBranch(ctx, owner, repo)
	if err != nil {
		return checkdrift.Finding{Repo: full, Unknown: true, Detail: "default branch could not be read: " + err.Error()}
	}
	required, known, fromConfig, _, source, _ := RequiredStatusCheckPolicy(ctx, c.client, owner, repo, branch, nil, false)
	// fromConfig/source "config" means protection was not observed, only the
	// operator's fallback list; that is unknown for this guard, never drift.
	if !known || fromConfig || source == "none" || source == "config" {
		return checkdrift.Finding{
			Repo:    full,
			Unknown: true,
			Detail:  "branch protection could not be read (source " + source + ")",
		}
	}
	wanted := make([]string, 0, len(required))
	for name := range required {
		// Merge gates are statuses from Prow/DCO, not workflow jobs, so a
		// workflow-evidence comparison would always call them unpublished.
		if IsMergeGateContext(name) {
			continue
		}
		wanted = append(wanted, name)
	}
	if len(wanted) == 0 {
		return checkdrift.Finding{Repo: full}
	}
	published, err := c.requiredCheckPublishedContexts(ctx, owner, repo, branch, since, maxRuns, wanted)
	if err != nil {
		return checkdrift.Finding{Repo: full, Unknown: true, Detail: "workflow evidence could not be read: " + err.Error()}
	}
	sort.Strings(wanted)
	return checkdrift.Evaluate(full, wanted, true, published)
}

// requiredCheckPublishedContexts gathers the check names the repository's
// workflows produced within the window. Four sources:
//
//  1. the recent runs of every active workflow (any trigger and branch, so
//     `schedule` and pull_request runs count) and their job names — this is
//     where matrix job names like `test (ubuntu-latest, 22)` come from. Runs
//     are listed per workflow, so a busy workflow cannot crowd a rarely
//     triggered or path-filtered one out of the window. Runs whose head is a
//     fork are left out: a fork controls its own job names, and its runs
//     must not count as this repository publishing a context;
//  2. check runs on the default-branch tip, which include App-produced check
//     runs that have no Actions workflow run;
//  3. commit statuses on the default-branch tip (Prow-style Apps);
//  4. check runs and commit statuses on the heads of the most recently
//     updated pull requests, where App-posted contexts that never target the
//     default branch (the pr-gate's `verify PR contents`, third-party PR
//     gates) are observable.
//
// Any read failure is returned as an error, so the repository is recorded as
// unknown: a partial evidence set would report contexts as unpublished only
// because their evidence could not be read (rate limit, 5xx, cancellation).
//
// Sources 2-4 cost a fixed handful of reads per repository; source 1 costs
// one run listing per workflow and one jobs listing per inspected run. So
// sources 2-4 are read first, and source 1 is skipped when they already
// publish every wanted context: checkdrift.Evaluate only reports a required
// name that nothing published, so more evidence cannot change a satisfied
// finding (#26454).
func (c *Client) requiredCheckPublishedContexts(ctx context.Context, owner, repo, branch string, since time.Time, maxRuns int, wanted []string) ([]checkdrift.PublishedContext, error) {
	out, err := c.requiredCheckTipAndPRHeadContexts(ctx, owner, repo, branch)
	if err != nil {
		return nil, err
	}
	if publishedCoversAll(out, wanted) {
		return out, nil
	}
	fromRuns, err := c.requiredCheckWorkflowRunContexts(ctx, owner, repo, since, maxRuns)
	if err != nil {
		return nil, err
	}
	return append(fromRuns, out...), nil
}

// publishedCoversAll reports whether every wanted context is among the
// published names, compared the way checkdrift.Evaluate compares them
// (surrounding spaces ignored). An empty wanted list is covered.
func publishedCoversAll(published []checkdrift.PublishedContext, wanted []string) bool {
	have := make(map[string]bool, len(published))
	for _, p := range published {
		if name := strings.TrimSpace(p.Name); name != "" {
			have[name] = true
		}
	}
	for _, w := range wanted {
		if w = strings.TrimSpace(w); w != "" && !have[w] {
			return false
		}
	}
	return true
}

// requiredCheckWorkflowRunContexts is source 1 of
// requiredCheckPublishedContexts: the job names of the recent same-repo runs
// of every active workflow.
func (c *Client) requiredCheckWorkflowRunContexts(ctx context.Context, owner, repo string, since time.Time, maxRuns int) ([]checkdrift.PublishedContext, error) {
	var out []checkdrift.PublishedContext
	add := func(name, workflow, event string) {
		if name == "" {
			return
		}
		out = append(out, checkdrift.PublishedContext{Name: name, Workflow: workflow, Event: event})
	}

	workflows, err := c.requiredCheckDriftActiveWorkflows(ctx, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("list workflows: %w", err)
	}
	self := owner + "/" + repo
	// Fetch more runs than are inspected so fork runs, which are skipped,
	// do not leave a workflow with no same-repo evidence.
	perPage := min(max(maxRuns*requiredCheckDriftRunsOverfetch, requiredCheckDriftMinRunsPerPage), requiredCheckDriftJobsPerPage)
	for _, wf := range workflows {
		runs, _, err := c.client.Actions.ListWorkflowRunsByID(ctx, owner, repo, wf.GetID(), &gh.ListWorkflowRunsOptions{
			ListOptions: gh.ListOptions{PerPage: perPage},
			Created:     ">=" + since.UTC().Format("2006-01-02"),
		})
		if err != nil {
			return nil, fmt.Errorf("list runs of %s: %w", wf.GetPath(), err)
		}
		if runs == nil {
			continue
		}
		inspected := 0
		// The cap is a floor, not a wall: past it a run is still inspected
		// while the previous one added a job name the set did not have (a
		// matrix revealing its legs run by run) or while the fetched listing
		// carries an event no inspected run covers (a job filtered to push
		// runs is invisible when every inspected run is a pull_request run
		// that skips it). Both stop conditions are within the fetched page,
		// so the jobs listings per workflow stay bounded (#25813 review).
		grew := true
		seenJobs := map[string]bool{}
		seenEvents := map[string]bool{}
		listedEvents := workflowRunEvents(runs.WorkflowRuns, since, self)
		for _, run := range runs.WorkflowRuns {
			if run == nil {
				continue
			}
			if created := run.GetCreatedAt().Time; !created.IsZero() && created.Before(since) {
				break
			}
			if head := run.GetHeadRepository().GetFullName(); head != "" && !strings.EqualFold(head, self) {
				continue
			}
			if inspected >= maxRuns && !grew && eventsCovered(seenEvents, listedEvents) {
				break
			}
			inspected++
			if e := run.GetEvent(); e != "" {
				seenEvents[e] = true
			}
			jobs, _, jerr := c.client.Actions.ListWorkflowJobs(ctx, owner, repo, run.GetID(), &gh.ListWorkflowJobsOptions{
				ListOptions: gh.ListOptions{PerPage: requiredCheckDriftJobsPerPage},
			})
			if jerr != nil {
				return nil, fmt.Errorf("list jobs of run %d: %w", run.GetID(), jerr)
			}
			if jobs == nil {
				continue
			}
			path := run.GetPath()
			if path == "" {
				path = wf.GetPath()
			}
			added := false
			for _, job := range jobs.Jobs {
				if job == nil {
					continue
				}
				if !seenJobs[job.GetName()] {
					seenJobs[job.GetName()] = true
					added = true
				}
				add(job.GetName(), path, run.GetEvent())
			}
			grew = added
		}
	}
	return out, nil
}

// requiredCheckTipAndPRHeadContexts is sources 2-4 of
// requiredCheckPublishedContexts: check runs and commit statuses on the
// default-branch tip and on the heads of the most recently updated pull
// requests.
func (c *Client) requiredCheckTipAndPRHeadContexts(ctx context.Context, owner, repo, branch string) ([]checkdrift.PublishedContext, error) {
	var out []checkdrift.PublishedContext
	add := func(name, workflow, event string) {
		if name == "" {
			return
		}
		out = append(out, checkdrift.PublishedContext{Name: name, Workflow: workflow, Event: event})
	}
	self := owner + "/" + repo

	checks, _, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, repo, branch, &gh.ListCheckRunsOptions{
		ListOptions: gh.ListOptions{PerPage: requiredCheckDriftJobsPerPage},
	})
	if err != nil {
		return nil, fmt.Errorf("list check runs on %s: %w", branch, err)
	}
	if checks != nil {
		for _, cr := range checks.CheckRuns {
			if cr != nil {
				add(cr.GetName(), "", "")
			}
		}
	}

	status, _, err := c.client.Repositories.GetCombinedStatus(ctx, owner, repo, branch, &gh.ListOptions{PerPage: requiredCheckDriftJobsPerPage})
	if err != nil {
		return nil, fmt.Errorf("read statuses on %s: %w", branch, err)
	}
	if status != nil {
		for _, st := range status.Statuses {
			if st != nil {
				add(st.GetContext(), "", "")
			}
		}
	}

	// 4. check runs and commit statuses on recent pull request heads: a
	//    context an App posts only on PR heads (the hive pr-gate's `verify
	//    PR contents`, third-party PR gates) never reaches the default-branch
	//    tip, so the PR head is the only place it is observable. Check runs
	//    count only on a same-repo head — a fork's pull_request workflow file
	//    is the fork's own, so its job names are not this repository's —
	//    while commit statuses need repository access to post, so they count
	//    from any head.
	prs, _, err := c.client.PullRequests.List(ctx, owner, repo, &gh.PullRequestListOptions{
		State:       "all",
		Sort:        "updated",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: requiredCheckDriftMaxPRHeads},
	})
	if err != nil {
		return nil, fmt.Errorf("list pull requests: %w", err)
	}
	for _, pr := range prs {
		if pr == nil {
			continue
		}
		head := pr.GetHead()
		if head == nil || head.GetSHA() == "" {
			continue
		}
		if strings.EqualFold(head.GetRepo().GetFullName(), self) {
			prChecks, _, cerr := c.client.Checks.ListCheckRunsForRef(ctx, owner, repo, head.GetSHA(), &gh.ListCheckRunsOptions{
				ListOptions: gh.ListOptions{PerPage: requiredCheckDriftJobsPerPage},
			})
			if cerr != nil {
				return nil, fmt.Errorf("list check runs on PR %d head: %w", pr.GetNumber(), cerr)
			}
			if prChecks != nil {
				for _, cr := range prChecks.CheckRuns {
					if cr != nil {
						add(cr.GetName(), "", "")
					}
				}
			}
		}
		prStatus, _, serr := c.client.Repositories.GetCombinedStatus(ctx, owner, repo, head.GetSHA(), &gh.ListOptions{PerPage: requiredCheckDriftJobsPerPage})
		if serr != nil {
			return nil, fmt.Errorf("read statuses on PR %d head: %w", pr.GetNumber(), serr)
		}
		if prStatus != nil {
			for _, st := range prStatus.Statuses {
				if st != nil {
					add(st.GetContext(), "", "")
				}
			}
		}
	}
	return out, nil
}

// workflowRunEvents reports which triggers the fetched same-repo runs within
// the window cover, so the inspection loop can keep looking for a run of an
// event it has not inspected yet (a push-only job is invisible while every
// inspected run is a pull_request run).
func workflowRunEvents(runs []*gh.WorkflowRun, since time.Time, self string) map[string]bool {
	events := map[string]bool{}
	for _, run := range runs {
		if run == nil {
			continue
		}
		if created := run.GetCreatedAt().Time; !created.IsZero() && created.Before(since) {
			continue
		}
		if head := run.GetHeadRepository().GetFullName(); head != "" && !strings.EqualFold(head, self) {
			continue
		}
		if e := run.GetEvent(); e != "" {
			events[e] = true
		}
	}
	return events
}

// eventsCovered reports whether every event the listing carries has been
// seen on an inspected run. An empty listed set is always covered.
func eventsCovered(seen, listed map[string]bool) bool {
	for e := range listed {
		if !seen[e] {
			return false
		}
	}
	return true
}

// requiredCheckDriftActiveWorkflows lists every active workflow of the
// repository. A disabled workflow publishes nothing, so its stale runs are
// not evidence.
func (c *Client) requiredCheckDriftActiveWorkflows(ctx context.Context, owner, repo string) ([]*gh.Workflow, error) {
	var out []*gh.Workflow
	opts := &gh.ListOptions{PerPage: requiredCheckDriftJobsPerPage}
	for {
		page, resp, err := c.client.Actions.ListWorkflows(ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		if page != nil {
			for _, wf := range page.Workflows {
				if wf != nil && (wf.GetState() == "" || wf.GetState() == "active") {
					out = append(out, wf)
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}
