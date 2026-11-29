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
// the latest opinionated review of every login, the App's included, and a
// push never dismisses a change request, so without a way to clear it the
// lanes would hold the PR until the swarm itself changed its mind. A trusted
// person who approves the current head after the App asked for changes has
// overruled it: the App's standing change request is dismissed here, before
// the lanes read review state, and no longer holds the PR.

// clearAppChangeRequestsApprovedByTrustedHuman dismisses the App's standing
// CHANGES_REQUESTED review when a trusted human's standing APPROVED review is
// on head and was submitted after it. It returns the logins whose standing
// review it dismissed, so the caller does not count them. Off unless the
// repo opted in; a dismissal GitHub refuses is logged and keeps holding.
func (c *Engine) clearAppChangeRequestsApprovedByTrustedHuman(ctx context.Context, owner, repo string, number int, head string, standing map[string]*gh.PullRequestReview) map[string]bool {
	head = strings.TrimSpace(head)
	if c == nil || c.gh == nil || head == "" || c.reviewRequestChanges == nil || !c.reviewRequestChanges(owner+"/"+repo) {
		return nil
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
		return nil
	}
	var cleared map[string]bool
	for login, rv := range standing {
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
		c.info("automerge dismissed the hive's change request after a trusted approval",
			"owner", owner, "repo", repo, "pr", number, "review_id", rv.GetID(), "approver", approver, "head", head)
		if cleared == nil {
			cleared = map[string]bool{}
		}
		cleared[login] = true
	}
	return cleared
}
