package github

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// pushBranchParkMax bounds how long one push request may be parked behind an
// in-flight run. A run that never completes must not hold a push forever: past
// this age the request is released like any other.
const pushBranchParkMax = 2 * time.Hour

// pushBranchCIState is what the push relay needs to know about the PR a branch
// belongs to before it publishes another commit to it.
type pushBranchCIState struct {
	// HasPR is true when an open PR has the branch as its head.
	HasPR bool
	// RunInFlight is true while a workflow run on the PR head is queued,
	// waiting or in progress.
	RunInFlight bool
	// RunFailed is true when a check run on the PR head has already failed:
	// a push then answers that failure.
	RunFailed bool
	// ReviewAsk is true when a reviewer has requested changes on the PR.
	ReviewAsk bool
}

// pushBranchCIStateFunc is the lookup seam; tests replace it.
var pushBranchCIStateFunc = (*Client).lookupPushBranchCIState

// parkPushBranchRequest reports whether the request must wait: its branch has
// an open PR whose workflow run is still going, and the push neither answers a
// failure on that run nor a review ask (#22652). Applies in every mode. A
// failed lookup never parks (the push proceeds as before), and a request older
// than pushBranchParkMax is released.
func (c *Client) parkPushBranchRequest(ctx context.Context, path string, req PushBranchRequest, owner, repo, branch string, nowFn func() time.Time) bool {
	st, err := pushBranchCIStateFunc(c, ctx, owner, repo, branch)
	if err != nil {
		c.logger.Warn("push-branch-request watcher: CI state lookup failed, not parking",
			slog.String("repo", req.Repo), slog.String("branch", branch), slog.String("error", err.Error()))
		return false
	}
	if !st.HasPR || !st.RunInFlight || st.RunFailed || st.ReviewAsk {
		return false
	}
	if fi, err := os.Stat(path); err == nil && nowFn().Sub(fi.ModTime()) >= pushBranchParkMax {
		c.logger.Warn("push-branch-request watcher: park limit reached, releasing push",
			slog.String("repo", req.Repo), slog.String("branch", branch))
		return false
	}
	c.logger.Info("push-branch-request watcher: push parked until the PR's workflow run completes",
		slog.String("repo", req.Repo), slog.String("branch", branch), slog.String("agent", req.Agent))
	return true
}

func (c *Client) lookupPushBranchCIState(ctx context.Context, owner, repo, branch string) (pushBranchCIState, error) {
	var st pushBranchCIState
	if c == nil || c.client == nil {
		return st, ErrNoGitHubClient
	}
	ctx = WithRESTCaller(ctx, "hive:push_coalesce")
	prs, _, err := c.client.PullRequests.List(ctx, owner, repo, &gh.PullRequestListOptions{
		State:       "open",
		Head:        owner + ":" + branch,
		ListOptions: gh.ListOptions{PerPage: 10},
	})
	if err != nil {
		return st, fmt.Errorf("PR lookup for %s: %w", branch, err)
	}
	if len(prs) == 0 {
		return st, nil
	}
	st.HasPR = true
	pr := prs[0]
	sha := pr.GetHead().GetSHA()
	if sha == "" {
		return st, fmt.Errorf("PR #%d has no head sha", pr.GetNumber())
	}
	runs, _, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, &gh.ListWorkflowRunsOptions{
		HeadSHA:     sha,
		ListOptions: gh.ListOptions{PerPage: workflowRunsPerPage},
	})
	if err != nil {
		return st, fmt.Errorf("workflow runs for %s: %w", sha, err)
	}
	if runs != nil {
		for _, run := range runs.WorkflowRuns {
			if run != nil && run.GetStatus() != "completed" {
				st.RunInFlight = true
			}
		}
	}
	if !st.RunInFlight {
		return st, nil
	}
	checks, _, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, repo, sha, &gh.ListCheckRunsOptions{
		ListOptions: gh.ListOptions{PerPage: 100},
	})
	if err != nil {
		return st, fmt.Errorf("check runs for %s: %w", sha, err)
	}
	if checks != nil {
		for _, cr := range checks.CheckRuns {
			switch cr.GetConclusion() {
			case "failure", "timed_out", "cancelled":
				st.RunFailed = true
			}
		}
	}
	reviews, _, err := c.client.PullRequests.ListReviews(ctx, owner, repo, pr.GetNumber(), &gh.ListOptions{PerPage: 100})
	if err != nil {
		return st, fmt.Errorf("reviews for PR #%d: %w", pr.GetNumber(), err)
	}
	latest := map[string]string{}
	for _, r := range reviews {
		if s := r.GetState(); s == "CHANGES_REQUESTED" || s == "APPROVED" || s == "DISMISSED" {
			latest[r.GetUser().GetLogin()] = s
		}
	}
	for _, s := range latest {
		if s == "CHANGES_REQUESTED" {
			st.ReviewAsk = true
		}
	}
	return st, nil
}
