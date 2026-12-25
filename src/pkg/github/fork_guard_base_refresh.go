package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Fork-guard base refresh: a fork PR that waits on a check only a maintainer
// can run for its exact head, after the merge queue rejected an earlier head.
//
// A merge of the base discards a maintainer's run, so such a head is normally
// left alone. But a repository can refuse, in its merge queue, a head that was
// proven on an older base. Then a maintainer's run on a head that is already
// behind is wasted: the queue rejects it, the base is merged in, and the
// maintainer is asked again (projectbluefin/utah-packages#1611, five
// rejections in two days). So once the queue has rejected the PR, the base is
// merged in while no run stands on the head, before the maintainer spends one.
const (
	forkGuardRefreshCaller      = "hive:stale_red_base_refresh"
	forkGuardRefreshQueueLogin  = "github-merge-queue"
	forkGuardRefreshQueueReason = "failed_checks"
)

// RefreshForkGuardPR merges the base tip into a fork-guarded PR that is
// behind it. It does so only when GitHub's merge queue itself ended the PR's
// last queue entry over failed checks, the PR carries no sentinel alert, and
// no workflow_dispatch run on this exact head has passed or is still going.
// The write-back gate and the pinned head are refreshPRBehindBase's.
func (c *Client) RefreshForkGuardPR(ctx context.Context, pr PullRequest, base StaleRedBaseState) (StaleRedRefreshOutcome, error) {
	if c == nil || c.client == nil {
		return StaleRedRefreshOutcome{}, ErrNoGitHubClient
	}
	if sentinel := c.sentinelAlertLabel(); sentinel != "" {
		for _, label := range pr.Labels {
			if strings.EqualFold(label, sentinel) {
				return StaleRedRefreshOutcome{Skipped: "sentinel-alert"}, nil
			}
		}
	}
	owner, name := c.splitRepo(pr.Repo)
	rejected, err := c.mergeQueueRejectedLast(ctx, owner, name, pr.Number)
	if err != nil {
		return StaleRedRefreshOutcome{}, fmt.Errorf("reading merge queue removals of %s/%s#%d: %w", owner, name, pr.Number, err)
	}
	if !rejected {
		return StaleRedRefreshOutcome{Settled: true, Skipped: "no-queue-rejection"}, nil
	}
	runs, _, err := c.client.Actions.ListRepositoryWorkflowRuns(WithRESTCaller(ctx, forkGuardRefreshCaller), owner, name, &gh.ListWorkflowRunsOptions{
		Event:       "workflow_dispatch",
		HeadSHA:     pr.HeadSHA,
		ListOptions: gh.ListOptions{PerPage: 100},
	})
	if err != nil {
		return StaleRedRefreshOutcome{}, fmt.Errorf("listing dispatched runs of %s/%s#%d head %s: %w", owner, name, pr.Number, shortSHA(pr.HeadSHA), err)
	}
	passed := false
	for _, run := range runs.WorkflowRuns {
		if run.GetStatus() != "completed" {
			// Not settled: if this run fails, a later pass may update.
			return StaleRedRefreshOutcome{Skipped: "maintainer-run-active"}, nil
		}
		passed = passed || run.GetConclusion() == "success"
	}
	if passed {
		return StaleRedRefreshOutcome{Settled: true, Skipped: "maintainer-run-passed"}, nil
	}
	return c.refreshPRBehindBase(ctx, pr, base.SHA, forkGuardRefreshCaller, "merge queue rejected an earlier head, no maintainer run on this one")
}

// mergeQueueRejectedLast reports whether the PR's most recent removal from
// the merge queue was the queue's own, over failed checks.
func (c *Client) mergeQueueRejectedLast(ctx context.Context, owner, name string, number int) (bool, error) {
	var out struct {
		Repository struct {
			PullRequest struct {
				TimelineItems struct {
					Nodes []struct {
						Reason string
						Actor  struct{ Login string }
					}
				}
			}
		}
	}
	err := c.graphQL(ctx, `query($owner: String!, $name: String!, $number: Int!) { repository(owner: $owner, name: $name) { pullRequest(number: $number) {
 timelineItems(last: 1, itemTypes: [REMOVED_FROM_MERGE_QUEUE_EVENT]) { nodes { ... on RemovedFromMergeQueueEvent { reason actor { login } } } }
 } } }`, map[string]any{"owner": owner, "name": name, "number": number}, &out)
	if err != nil {
		return false, err
	}
	nodes := out.Repository.PullRequest.TimelineItems.Nodes
	if len(nodes) == 0 {
		return false, nil
	}
	last := nodes[len(nodes)-1]
	return last.Actor.Login == forkGuardRefreshQueueLogin && last.Reason == forkGuardRefreshQueueReason, nil
}
