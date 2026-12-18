package github

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/cistatus"
)

// dropBlockedPullRequestTargetChecks removes from expected (the checks the
// reference commit ref had, inferred when the base has no required checks)
// every name that ref got ONLY from a pull_request_target run of a workflow in
// blocked: the workflows whose pull_request_target run on the candidate head
// ended as GitHub's default block (zero-job startup_failure; public
// repositories, from 2026-12-02). Such a check will never start on the
// candidate head, so waiting for it parks the merge until the gate gives up.
// Workflows not blocked on the candidate head are untouched, so a repository
// that still runs pull_request_target keeps waiting for those checks. A name
// also produced under another event (or outside any workflow run) stays, and
// any listing error leaves expected untouched (keep waiting, never stop).
func dropBlockedPullRequestTargetChecks(ctx context.Context, client *gh.Client, owner, repo, ref string, expected map[string]bool, blocked map[int64]bool) map[string]bool {
	if len(expected) == 0 || len(blocked) == 0 || client == nil || strings.TrimSpace(ref) == "" {
		return expected
	}
	runs, _, err := client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, &gh.ListWorkflowRunsOptions{
		HeadSHA:     ref,
		ListOptions: gh.ListOptions{PerPage: workflowRunsPerPage},
	})
	if err != nil || runs == nil {
		return expected
	}
	blockedSuites := make(map[int64]bool)
	for _, run := range runs.WorkflowRuns {
		if run != nil && run.GetCheckSuiteID() != 0 && blocked[run.GetWorkflowID()] &&
			strings.EqualFold(run.GetEvent(), cistatus.EventPullRequestTarget) {
			blockedSuites[run.GetCheckSuiteID()] = true
		}
	}
	if len(blockedSuites) == 0 {
		return expected
	}
	fromBlocked := make(map[string]bool)
	fromOther := make(map[string]bool)
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: workflowRunsPerPage}}
	for {
		checkRuns, resp, cerr := client.Checks.ListCheckRunsForRef(ctx, owner, repo, ref, opts)
		if cerr != nil {
			return expected
		}
		if checkRuns != nil {
			for _, cr := range checkRuns.CheckRuns {
				if cr == nil || !expected[cr.GetName()] {
					continue
				}
				if blockedSuites[cr.GetCheckSuite().GetID()] {
					fromBlocked[cr.GetName()] = true
				} else {
					fromOther[cr.GetName()] = true
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	out := make(map[string]bool, len(expected))
	for name := range expected {
		if fromBlocked[name] && !fromOther[name] {
			continue
		}
		out[name] = true
	}
	return out
}
