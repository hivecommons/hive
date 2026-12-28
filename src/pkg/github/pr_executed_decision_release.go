package github

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/writeback"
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
//     reporter-trust / self-authorization notice explains the park, or a
//     person handed the PR off from the dashboard (ReviewLoopHandOffMarker:
//     the App applies that label, but a person asked for it);
//   - the fix-loop ledger records another hand-off reason (or no ledger check
//     is installed);
//   - the head was not pushed after the label (judged by GitHub's own
//     check-suite creation time for the head, never the client-set commit
//     date; a head with no check suite fails closed), or the new head is not
//     approved;
//   - the write-back gate refuses the removal;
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
	pushedAt, ok, err := c.headFirstSeenAt(ctx, owner, name, head)
	if err != nil || !ok || !pushedAt.After(applied.At) {
		return labels
	}
	comments, err := c.listIssueComments(ctx, owner, name, number)
	if err != nil || hasReporterTrustNotice(comments, c.appBotLogin) || hasSelfAuthorizationNotice(comments, c.appBotLogin) || hasReviewLoopHandOffNotice(comments, c.appBotLogin) {
		return labels
	}
	// Recheck the live ledger immediately before the gated write.
	if otherReason(repoRef, number) {
		return labels
	}
	// Write-back gate: lifting the park is an unsolicited write on the PR.
	// The preview stays empty so the gate is policy-only: the kind is
	// content-deduped, and a constant body would record the write before
	// RemoveLabel runs, so a transient failure (or a re-park within the
	// same-item TTL) would read as a duplicate and a second PR cleared
	// inside the burst window would be held, leaving either PR parked.
	if d := c.WritebackAllowed(repoRef, c.sentinelWritebackItem(pr), writeback.KindNeedsDecisionComment, ""); !d.Allowed {
		return labels
	}
	if err := c.RemoveLabel(ctx, repoRef, number, issueNeedsHumanLabel); err != nil { // writeback:gated
		return labels
	}
	return removeIssueLabel(labels, issueNeedsHumanLabel)
}

// ReviewLoopHandOffMarker stamps the comment the dashboard's send-to-human
// action posts alongside the `needs-human` it applies. The App applies that
// label, but a person asked for it, so it is a person's hand-off.
const ReviewLoopHandOffMarker = "<!-- hive-review-loop -->"

// HasReviewLoopHandOffNotice reports whether repo#number already carries
// the App-authored send-to-human hand-off comment. It applies the same
// author check the executed-decision release uses, so the dashboard never
// skips posting its own marker because a non-App comment quotes it: a
// planted marker would otherwise leave the label without an App-authored
// notice, and the release would lift a person's hand-off.
func (c *Client) HasReviewLoopHandOffNotice(ctx context.Context, repo string, number int) (bool, error) {
	if c == nil {
		return false, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	comments, err := c.listIssueComments(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	return hasReviewLoopHandOffNotice(comments, c.appBotLogin), nil
}

func hasReviewLoopHandOffNotice(comments []*gh.IssueComment, appBotLogin string) bool {
	for _, comment := range comments {
		if comment == nil {
			continue
		}
		if strings.TrimSpace(appBotLogin) != "" && !strings.EqualFold(safeGetLogin(comment.GetUser()), appBotLogin) {
			continue
		}
		if strings.Contains(comment.GetBody(), ReviewLoopHandOffMarker) {
			return true
		}
	}
	return false
}

// headFirstSeenAt reports when GitHub first saw sha in the repository: the
// earliest creation time among its check suites, a server-set time a client
// clock cannot skew. ok is false when the commit has no check suite.
func (c *Client) headFirstSeenAt(ctx context.Context, owner, repo, sha string) (time.Time, bool, error) {
	opts := &gh.ListCheckSuiteOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var first time.Time
	for {
		suites, resp, err := c.client.Checks.ListCheckSuitesForRef(ctx, owner, repo, sha, opts)
		if err != nil {
			return time.Time{}, false, err
		}
		for _, suite := range suites.CheckSuites {
			at := suite.GetCreatedAt().Time
			if !at.IsZero() && (first.IsZero() || at.Before(first)) {
				first = at
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return first, !first.IsZero(), nil
}

// clearApprovedDecisionPark lifts a decision park the hive wrote once a
// trusted merger approved the current head after it, as the PR's reply options
// promise. It needs both `needs-human` and `stage/085-needs-decision`, and
// fails closed: a held PR, a `needs-human` anyone but the hive applied, a
// standing change request, an approval that is untrusted, older than the park
// or on another head, a refused write-back or a failed read keeps the labels.
// `needs-human` is the ask and the stage label is derived from it, so the
// approval is dated against `needs-human`.
func (c *Client) clearApprovedDecisionPark(ctx context.Context, repo string, pr *gh.PullRequest, labels []string) []string {
	if c == nil || pr == nil || c.mergeReviewHoldReleaser == nil || c.appBotLogin == "" || HasHoldLabel(labels) ||
		!hasExactLabel(labels, issueNeedsHumanLabel) || !hasExactLabel(labels, PRNeedsDecisionStageLabel) {
		return labels
	}
	owner, name := c.splitRepo(repo)
	number, head := pr.GetNumber(), strings.TrimSpace(prHeadSHA(pr))
	if head == "" {
		return labels
	}
	events, err := c.listIssueLabelEvents(ctx, owner, name, number)
	if err != nil {
		return labels
	}
	parked, ok := lastLabeledEvent(events, issueNeedsHumanLabel)
	if !ok || parked.At.IsZero() || !c.isHiveAccount(parked.Actor) {
		return labels
	}
	latest := map[string]*gh.PullRequestReview{}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		reviews, resp, err := c.client.PullRequests.ListReviews(ctx, owner, name, number, opts)
		if err != nil {
			return labels
		}
		for _, r := range reviews {
			switch r.GetState() {
			case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
				if c.isHumanAuthor(r.GetUser()) {
					latest[strings.ToLower(r.GetUser().GetLogin())] = r
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	approved := false
	for _, r := range latest {
		if r.GetState() == "CHANGES_REQUESTED" {
			return labels
		}
		if r.GetState() == "APPROVED" && r.GetCommitID() == head &&
			r.GetSubmittedAt().Time.After(parked.At) && c.mergeReviewHoldReleaser(r.GetUser().GetLogin()) {
			approved = true
		}
	}
	if !approved {
		return labels
	}
	repoRef := owner + "/" + name
	if d := c.WritebackAllowed(repoRef, c.sentinelWritebackItem(pr), writeback.KindNeedsDecisionComment, ""); !d.Allowed {
		return labels
	}
	lifted, _, _ := c.liftPRDecisionParkLabels(ctx, repoRef, number, head, labels)
	for _, label := range lifted {
		labels = removeIssueLabel(labels, label)
	}
	return labels
}
