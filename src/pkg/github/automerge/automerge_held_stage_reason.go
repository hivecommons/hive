package automerge

import (
	"context"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// heldStageReason is the reason the self-authored lane records on the stage
// tracker for a pull request it skips on a hold label. The hold check runs
// before the lane looks at the author, so it sees every held pull request in
// the repository. This lane outranks the others and its fixing stage is 070,
// the hive's own rework: an owned "held" from it on a contributor's pull
// request hid the 072 the contributor lane gave the same head, and put a
// stage on a held draft. A draft is recorded as a draft, and another
// author's pull request as not this lane's, as the prefilter does for the
// same pull request without the hold. The merge queue still gets the hold
// itself (reconcileNativeQueueGate).
func (c *Engine) heldStageReason(ctx context.Context, owner, repo string, pr *gh.PullRequest, reason string) string {
	if pr.GetDraft() {
		return "draft"
	}
	if _, ok := c.sweepLaneForAuthor(hgithub.SafeGetLogin(pr.GetUser())); ok {
		return reason
	}
	if _, ok := c.promotionLanePRIn(ctx, owner, repo, pr); ok {
		return reason
	}
	return "not-app-authored"
}
