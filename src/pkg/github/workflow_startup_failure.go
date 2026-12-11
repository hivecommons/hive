package github

import (
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/cistatus"
)

// PRWorkflowStartupFailure is a workflow run on a PR head that GitHub
// refused to start (conclusion startup_failure: "This run likely failed
// because of a workflow file issue"). Such a run creates no jobs and so no
// check runs: a required check it would have produced is simply absent,
// which from the check-run listing alone reads as "not triggered yet" and
// leaves the PR waiting forever (hivecommons/hive#22916). This is the
// evidence that the check will never report on this head without a fix.
type PRWorkflowStartupFailure struct {
	RunID      int64      `json:"run_id,omitempty"`
	WorkflowID int64      `json:"workflow_id,omitempty"`
	Name       string     `json:"name,omitempty"`
	Path       string     `json:"path,omitempty"`
	Event      string     `json:"event,omitempty"`
	URL        string     `json:"url,omitempty"`
	At         *time.Time `json:"at,omitempty"`
}

// workflowStartupFailuresFromRuns is the pure half: the head's workflow runs
// that ended startup_failure, one per workflow (the latest), oldest workflow
// first in listing order. A zero-job startup_failure of a
// pull_request_target run is GitHub's default block on public repositories,
// not a broken workflow file, and is left out, as the merge gate treats it
// neutral too. A workflow whose latest run on the head did start is not
// reported: its own checks carry the verdict. While any run on the head is
// still queued, waiting or in progress (other than one held behind the
// approve-workflows gate, which has its own verdict), nothing is reported:
// that run may yet produce the missing required check, and a later probe
// sees the startup failure once the head has settled.
func workflowStartupFailuresFromRuns(runs []*gh.WorkflowRun) []PRWorkflowStartupFailure {
	for _, run := range runs {
		if run == nil || strings.EqualFold(run.GetStatus(), "completed") ||
			run.GetStatus() == WorkflowApprovalStatus || run.GetConclusion() == WorkflowApprovalStatus {
			continue
		}
		return nil
	}
	type latest struct {
		run *gh.WorkflowRun
		at  time.Time
	}
	byWorkflow := map[string]latest{}
	var order []string
	for _, run := range runs {
		if run == nil || strings.EqualFold(run.GetEvent(), cistatus.EventPullRequestTarget) {
			continue
		}
		key := strings.TrimSpace(run.GetPath())
		if id := run.GetWorkflowID(); id != 0 {
			key = "id:" + strconv.FormatInt(id, 10)
		}
		if key == "" {
			key = "name:" + run.GetName()
		}
		at := run.GetRunStartedAt().Time
		if at.IsZero() {
			at = run.GetCreatedAt().Time
		}
		prev, seen := byWorkflow[key]
		if !seen {
			order = append(order, key)
		}
		if !seen || !at.Before(prev.at) {
			byWorkflow[key] = latest{run: run, at: at}
		}
	}
	var out []PRWorkflowStartupFailure
	for _, key := range order {
		l := byWorkflow[key]
		if !strings.EqualFold(l.run.GetStatus(), "completed") || !strings.EqualFold(l.run.GetConclusion(), cistatus.ConclusionStartupFailure) {
			continue
		}
		f := PRWorkflowStartupFailure{
			RunID: l.run.GetID(), WorkflowID: l.run.GetWorkflowID(), Name: l.run.GetName(),
			Path: l.run.GetPath(), Event: l.run.GetEvent(), URL: l.run.GetHTMLURL(),
		}
		if !l.at.IsZero() {
			t := l.at.UTC()
			f.At = &t
		}
		out = append(out, f)
	}
	return out
}

// applyWorkflowStartupFailureCI turns a PR whose required checks are absent
// on the head into a red one when a workflow run on that head ended
// startup_failure (hivecommons/hive#22916). Such a run creates no check
// runs, so the missing required check will never report: left "pending",
// or "success" with a missing required check, the PR sat in the merge
// skip bucket as CI running and no fixer or contributor ever heard of it.
// As "failure" it lands in ci-failing.json and the CI_FAILING work list
// like any other red PR, with the workflow named in the excerpt the fix
// agent reads. Checks still running on the head keep the verdict pending,
// and runs held behind the approve-workflows gate keep it waiting: a
// person's click, not a fix, moves those. The pull_request_target zero-job
// block never reaches here, nor does a head with a run still queued or in
// progress that may yet report the check (workflowStartupFailuresFromRuns
// leaves both out).
func applyWorkflowStartupFailureCI(pr *PullRequest) {
	a, p := pr.CIActivity, pr.Protection
	if a == nil || len(a.WorkflowStartupFailures) == 0 || (a.WorkflowApproval != nil && a.WorkflowApproval.Pending > 0) {
		return
	}
	if p == nil || !p.RequiredChecksKnown || len(p.MissingRequiredChecks) == 0 {
		return
	}
	if pr.CIStatus != "success" && (pr.CIStatus != "pending" || pr.CIRealCheckRuns > 0) {
		return
	}
	absent := p.MissingRequiredChecks
	p.FailingRequiredChecks = append(p.FailingRequiredChecks, absent...)
	p.MissingRequiredChecks = nil
	pr.CIStatus = "failure"
	pr.CIChecksRunning = false
	pr.FailingChecks = append(pr.FailingChecks, absent...)
	names := make([]string, 0, len(a.WorkflowStartupFailures))
	for _, f := range a.WorkflowStartupFailures {
		name := strings.TrimSpace(f.Name)
		if path := strings.TrimSpace(f.Path); path != "" && path != name {
			name = strings.TrimSpace(name + " (" + path + ")")
		}
		if f.URL != "" {
			name += " " + f.URL
		}
		names = append(names, name)
	}
	pr.CIFailureExcerpt = "GitHub refused to start workflow " + strings.Join(names, ", ") +
		" on this head (startup_failure: the workflow file, or a workflow it calls, is not valid), so required check " +
		strings.Join(absent, ", ") + " will never report. Fix the workflow file and push; the run's page shows the error."
}
