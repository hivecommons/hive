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
// contexts the repository's workflows actually produced within the lookback
// window, then records the finding for the dashboard and the commit-CI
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
	published, err := c.requiredCheckPublishedContexts(ctx, owner, repo, branch, since, maxRuns)
	if err != nil {
		return checkdrift.Finding{Repo: full, Unknown: true, Detail: "workflow evidence could not be read: " + err.Error()}
	}
	sort.Strings(wanted)
	return checkdrift.Evaluate(full, wanted, true, published)
}

// requiredCheckPublishedContexts gathers the check names the repository's
// workflows produced within the window. Three sources:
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
//  3. commit statuses on the default-branch tip (Prow-style Apps).
//
// Any read failure is returned as an error, so the repository is recorded as
// unknown: a partial evidence set would report contexts as unpublished only
// because their evidence could not be read (rate limit, 5xx, cancellation).
func (c *Client) requiredCheckPublishedContexts(ctx context.Context, owner, repo, branch string, since time.Time, maxRuns int) ([]checkdrift.PublishedContext, error) {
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
		for _, run := range runs.WorkflowRuns {
			if run == nil || inspected >= maxRuns {
				break
			}
			if created := run.GetCreatedAt().Time; !created.IsZero() && created.Before(since) {
				break
			}
			if head := run.GetHeadRepository().GetFullName(); head != "" && !strings.EqualFold(head, self) {
				continue
			}
			inspected++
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
			for _, job := range jobs.Jobs {
				if job != nil {
					add(job.GetName(), path, run.GetEvent())
				}
			}
		}
	}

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
	return out, nil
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
