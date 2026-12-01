package github

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/cistatus"
)

// dropPullRequestTargetOnlyChecks removes from expected every check name that
// the reference commit got ONLY from pull_request_target workflow runs.
// GitHub blocks that event by default in public repositories from 2026-12-02,
// so such a check will never start on a new head; waiting for it parks every
// merge in a repository without required checks until the gate gives up.
// Required checks are judged by branch protection's required contexts, never
// by this inferred set. A name also produced by a run of any other event (or
// by a check run outside any workflow run) stays expected. Listing the
// workflow runs failing leaves expected untouched (keep waiting, never stop).
func dropPullRequestTargetOnlyChecks(ctx context.Context, client *gh.Client, owner, repo, ref string, checkRuns []*gh.CheckRun, expected map[string]bool) map[string]bool {
	if len(expected) == 0 || client == nil {
		return expected
	}
	runs, _, err := client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, &gh.ListWorkflowRunsOptions{
		HeadSHA:     ref,
		ListOptions: gh.ListOptions{PerPage: workflowRunsPerPage},
	})
	if err != nil || runs == nil {
		return expected
	}
	targetSuites := make(map[int64]bool)
	for _, run := range runs.WorkflowRuns {
		if run != nil && run.GetCheckSuiteID() != 0 && strings.EqualFold(run.GetEvent(), cistatus.EventPullRequestTarget) {
			targetSuites[run.GetCheckSuiteID()] = true
		}
	}
	if len(targetSuites) == 0 {
		return expected
	}
	fromOtherEvent := make(map[string]bool)
	fromTarget := make(map[string]bool)
	for _, cr := range checkRuns {
		if cr == nil || !expected[cr.GetName()] {
			continue
		}
		if targetSuites[cr.GetCheckSuite().GetID()] {
			fromTarget[cr.GetName()] = true
		} else {
			fromOtherEvent[cr.GetName()] = true
		}
	}
	out := make(map[string]bool, len(expected))
	for name := range expected {
		if fromTarget[name] && !fromOtherEvent[name] {
			continue
		}
		out[name] = true
	}
	return out
}
