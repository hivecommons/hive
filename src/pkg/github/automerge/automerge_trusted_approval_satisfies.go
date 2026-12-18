package automerge

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// trustedApprovalStandsInForVerdict implements review.trusted_approval_satisfies
// for the contributor lane (hivecommons/hive#24888). When the swarm has
// written no verdict for head, or only an incomplete one, a trusted merger's
// APPROVED review that reaches head (the rule latestTrustedHumanApproval
// uses) stands in for it, so a PR a maintainer has already reviewed does not
// wait on a reviewer that is short of inference. It never answers a verdict
// the swarm did write: changes_requested and reject still block, and
// requires_human stays with its own release (trustedHumanApprovalForRequiresHuman).
// The PR author's own approval never counts, whatever their role.
//
// The caller checks the setting; this only reads the reviews.
func (c *Engine) trustedApprovalStandsInForVerdict(ctx context.Context, owner, repo string, number int, head, author string, verdict ContributorLaneVerdict) (string, bool) {
	if c == nil || strings.TrimSpace(head) == "" || verdict.Approved {
		return "", false
	}
	d := stageDetail{Verdict: verdict, VerdictKnown: true}
	if verdictBlocks(d) || verdictNeedsHuman(d) {
		return "", false
	}
	author = strings.TrimSpace(author)
	var found *gh.PullRequestReview
	for _, rv := range c.standingTrustedHumanReviews(ctx, owner, repo, number) {
		if !strings.EqualFold(rv.GetState(), "APPROVED") {
			continue
		}
		login := strings.TrimSpace(hgithub.SafeGetLogin(rv.GetUser()))
		if login == "" || (author != "" && strings.EqualFold(login, author)) {
			continue
		}
		if !c.reviewReachesHead(ctx, owner, repo, number, head, rv).ok {
			continue
		}
		if found == nil || rv.GetSubmittedAt().After(found.GetSubmittedAt().Time) {
			found = rv
		}
	}
	if found == nil {
		return "", false
	}
	login := strings.TrimSpace(hgithub.SafeGetLogin(found.GetUser()))
	// The stage note is what names the approver as the review of record on
	// the dashboard card and the 085/090 stage comment, as the
	// requires_human release does.
	c.noteStageTrustedHumanApproval(owner, repo, number, head, login)
	return login, true
}
