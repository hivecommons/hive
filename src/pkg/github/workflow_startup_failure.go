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
// reported: its own checks carry the verdict.
func workflowStartupFailuresFromRuns(runs []*gh.WorkflowRun) []PRWorkflowStartupFailure {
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
