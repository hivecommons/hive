package automerge

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// On a repo that set project.repo_policies[].review_event: request_changes
// (hivecommons/hive#20137) the review relay posts a blocking swarm verdict as
// the App's CHANGES_REQUESTED review. hasOutstandingChangesRequested counts
// the latest opinionated review of every login, the App's included, and
// required-review branch protection counts it too. A push never dismisses a
// change request, so without a way to clear it the PR would stay held until
// the swarm itself changed its mind. A trusted person who approves the
// current head after the App asked for changes has overruled it.
//
// clearTrustedApprovedChangeRequests runs at the start of every sweep pass,
// before the lanes read review state, on every opted-in repo. It does not
// depend on auto-merge: a repo with auto_merge off, or a PR whose author no
// lane admits, still needs the App's block lifted so a person can merge it.

// prReviewDismissalAuditor is the optional Transport hook that records one
// dismissal of the App's change request in the audit log (hgithub.Client
// implements it).
type prReviewDismissalAuditor interface {
	RecordPRReviewDismissedAudit(repo string, number int, reviewID int64, head, approver string)
}

// clearTrustedApprovedChangeRequests runs clearPRChangeRequestsApprovedByTrustedHuman
// for every open PR on each active repo that set review_event:
// request_changes, narrowed to targets on an event-driven pass. Errors are
// logged per repo and per PR; they never stop the sweep.
func (c *Engine) clearTrustedApprovedChangeRequests(ctx context.Context, targets SweepTargets) {
	if !c.ready() || c.reviewRequestChanges == nil {
		return
	}
	for _, repo := range c.activeRepos() {
		owner, repoName := c.transport.SplitRepo(repo)
		full := owner + "/" + repoName
		if !c.reviewRequestChanges(full) || !targets.selectsRepo(full) {
			continue
		}
		prs, skipReason, err := c.openPullRequests(ctx, owner, repoName, targets)
		if err != nil {
			c.warn("request-changes clear could not list open PRs", "repo", full, "error", err)
			continue
		}
		if skipReason != "" {
			continue
		}
		for _, pr := range prs {
			if ctx.Err() != nil {
				return
			}
			if pr == nil || pr.GetNumber() <= 0 {
				continue
			}
			if err := c.clearPRChangeRequestsApprovedByTrustedHuman(ctx, owner, repoName, pr.GetNumber(), pr.GetHead().GetSHA()); err != nil {
				c.warn("request-changes clear could not read reviews", "repo", full, "pr", pr.GetNumber(), "error", err)
			}
		}
	}
}

// clearPRChangeRequestsApprovedByTrustedHuman reads one PR's reviews and
// dismisses the App's standing change request a trusted approval of head
// overruled.
func (c *Engine) clearPRChangeRequestsApprovedByTrustedHuman(ctx context.Context, owner, repo string, number int, head string) error {
	opts := &gh.ListOptions{PerPage: 100}
	var seen []*gh.PullRequestReview
	for {
		reviews, resp, err := c.gh.PullRequests.ListReviews(ctx, owner, repo, number, opts)
		if err != nil {
			return err
		}
		seen = append(seen, reviews...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	c.clearAppChangeRequestsApprovedByTrustedHuman(ctx, owner, repo, number, head, standingGitHubReviews(seen))
	return nil
}

// clearAppChangeRequestsApprovedByTrustedHuman dismisses the App's standing
// CHANGES_REQUESTED review when a trusted human's standing APPROVED review is
// on head and was submitted after it, and audits each dismissal through the
// transport. Off unless the repo opted in; a dismissal GitHub refuses is
// logged and keeps holding until the next pass retries it.
func (c *Engine) clearAppChangeRequestsApprovedByTrustedHuman(ctx context.Context, owner, repo string, number int, head string, standing map[string]*gh.PullRequestReview) {
	head = strings.TrimSpace(head)
	if c == nil || c.gh == nil || head == "" || c.reviewRequestChanges == nil || !c.reviewRequestChanges(owner+"/"+repo) {
		return
	}
	var approval *gh.PullRequestReview
	for login, rv := range standing {
		if c.isHiveAppReviewAuthor(rv) || strings.HasSuffix(login, "[bot]") {
			continue
		}
		if !strings.EqualFold(rv.GetState(), "APPROVED") || strings.TrimSpace(rv.GetCommitID()) != head {
			continue
		}
		if trusted, configured := c.isTrustedMerger(login); !configured || !trusted {
			continue
		}
		if approval == nil || rv.GetSubmittedAt().After(approval.GetSubmittedAt().Time) {
			approval = rv
		}
	}
	if approval == nil {
		return
	}
	for _, rv := range standing {
		if !c.isHiveAppReviewAuthor(rv) || !strings.EqualFold(rv.GetState(), "CHANGES_REQUESTED") {
			continue
		}
		if !rv.GetSubmittedAt().Before(approval.GetSubmittedAt().Time) {
			// The App asked for changes after the approval: the person
			// has not seen that finding yet.
			continue
		}
		approver := hgithub.SafeGetLogin(approval.GetUser())
		msg := fmt.Sprintf("Cleared by the hive: @%s approved head %s after this change request.", approver, shortSHA(head))
		if _, _, err := c.gh.PullRequests.DismissReview(ctx, owner, repo, number, rv.GetID(),
			&gh.PullRequestReviewDismissalRequest{Message: gh.Ptr(msg)}); err != nil {
			c.warn("automerge could not dismiss the hive's change request after a trusted approval",
				"owner", owner, "repo", repo, "pr", number, "review_id", rv.GetID(), "error", err)
			continue
		}
		if a, ok := c.transport.(prReviewDismissalAuditor); ok {
			a.RecordPRReviewDismissedAudit(owner+"/"+repo, number, rv.GetID(), head, approver)
		}
		c.info("automerge dismissed the hive's change request after a trusted approval",
			"owner", owner, "repo", repo, "pr", number, "review_id", rv.GetID(), "approver", approver, "head", head)
	}
}
