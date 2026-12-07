package github

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// SetHeadApproved installs the swarm verdict lookup the executed-decision
// release reads: whether the aggregate review verdict approves repo#number at
// head (review-verdicts.json). An absent lookup approves nothing, so the
// release never fires.
func (c *Client) SetHeadApproved(fn func(repo string, number int, head string) bool) {
	if c == nil {
		return
	}
	c.reporterTrustMu.Lock()
	defer c.reporterTrustMu.Unlock()
	c.headApproved = fn
}

// clearExecutedDecisionNeedsHuman lifts a `needs-human` the hive parked a PR
// with once the decision it waited on has been executed: the PR head moved
// after the label went on and the swarm's verdict on that new head approves,
// so the change the park asked for is addressed (hivecommons/hive#22012, the
// #21957 adoption stall). Held PRs keep being reviewed at each new head, so
// the re-review is already dispatched; this only removes the label once that
// verdict lands, returning the PR to the automated lane on this poll.
//
// Fails closed. The label stays when:
//   - a person (or anyone but the App bot) applied the current `needs-human`:
//     only a person lifts a person's hand-off;
//   - a hold, decision or supersession park is also present, or a
//     reporter-trust / self-authorization notice explains the park;
//   - the fix-loop ledger records another hand-off reason (or no ledger check
//     is installed);
//   - the head did not move after the label, or the new head is not approved;
//   - any read fails.
func (c *Client) clearExecutedDecisionNeedsHuman(ctx context.Context, repo string, pr *gh.PullRequest, labels []string) []string {
	if c == nil || pr == nil || HasHoldLabel(labels) || !hasExactLabel(labels, issueNeedsHumanLabel) || strings.TrimSpace(c.appBotLogin) == "" {
		return labels
	}
	for _, park := range []string{prstage.SupersessionPendingLabel, DecisionNeededLabelName(), NeedsDecisionStageLabel} {
		if strings.TrimSpace(park) != "" && hasExactLabel(labels, park) {
			return labels
		}
	}
	c.reporterTrustMu.RLock()
	otherReason, approved := c.otherNeedsHumanReason, c.headApproved
	c.reporterTrustMu.RUnlock()
	owner, name := c.splitRepo(repo)
	repoRef := owner + "/" + name
	number := pr.GetNumber()
	head := strings.TrimSpace(prHeadSHA(pr))
	if head == "" || otherReason == nil || approved == nil || otherReason(repoRef, number) || !approved(repoRef, number, head) {
		return labels
	}
	events, err := c.listIssueLabelEvents(ctx, owner, name, number)
	if err != nil {
		return labels
	}
	applied, ok := lastLabeledEvent(events, issueNeedsHumanLabel)
	if !ok || applied.At.IsZero() || !strings.EqualFold(safeGetLogin(applied.Actor), c.appBotLogin) {
		return labels
	}
	commit, _, err := c.client.Git.GetCommit(ctx, owner, name, head)
	if err != nil {
		return labels
	}
	movedAt := commit.GetCommitter().GetDate().Time
	if movedAt.IsZero() || !movedAt.After(applied.At) {
		return labels
	}
	comments, err := c.listIssueComments(ctx, owner, name, number)
	if err != nil || hasReporterTrustNotice(comments, c.appBotLogin) || hasSelfAuthorizationNotice(comments, c.appBotLogin) {
		return labels
	}
	// Recheck the live ledger immediately before the gated write.
	if otherReason(repoRef, number) {
		return labels
	}
	if err := c.RemoveLabel(ctx, repoRef, number, issueNeedsHumanLabel); err != nil {
		return labels
	}
	return removeIssueLabel(labels, issueNeedsHumanLabel)
}
