package automerge

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// needsRebaseLabelHolds reports whether pr's needs-rebase label still speaks
// for its current head (hivecommons/hive#21903). The label is Prow's verdict
// on an earlier head and lags a rebase push by seconds, while GitHub's
// mergeable_state is computed for the head it is served with. A computed
// state that is not a conflict (clean, unstable, blocked, behind, has_hooks)
// marks the label stale for a head pushed after it was applied, and
// "unknown" (typical right after a push) defers to the mergeable-unknown
// wait instead of returning the head to its author. An empty state, as on a
// list payload, keeps the label's verdict.
func needsRebaseLabelHolds(pr *gh.PullRequest) bool {
	if pr == nil || !hasLabelFold(labelNames(pr.Labels), "needs-rebase") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(pr.GetMergeableState())) {
	case "", "dirty", "conflicting":
		return true
	default:
		return false
	}
}

// withoutStaleNeedsRebase drops needs-rebase from labels when pr's
// mergeable_state says the label no longer holds for the current head, so
// no label gate (block, exclude) reads a stale verdict.
func withoutStaleNeedsRebase(pr *gh.PullRequest, labels []string) []string {
	if !hasLabelFold(labels, "needs-rebase") || needsRebaseLabelHolds(pr) {
		return labels
	}
	out := make([]string, 0, len(labels))
	for _, label := range labels {
		if !strings.EqualFold(strings.TrimSpace(label), "needs-rebase") {
			out = append(out, label)
		}
	}
	return out
}

// prefilterContributorLaneListed is the contributor-lane prefilter for a
// pull request from the open-PR listing. A list payload carries no
// mergeable_state, so a needs-rebase label read there cannot be told from a
// stale one: the PR is read once and, when GitHub's state for the current
// head says the label is stale, it goes on to the full evaluation (which
// re-runs the prefilter on that payload) instead of being returned to its
// author. A failed read keeps the label's verdict.
func (c *Engine) prefilterContributorLaneListed(ctx context.Context, owner, repo string, pr *gh.PullRequest, policy ContributorLanePolicy) string {
	reason := c.prefilterContributorLanePRIn(ctx, owner, repo, pr, policy)
	if reason != "label:needs-rebase" || pr.GetMergeableState() != "" || c == nil || c.gh == nil {
		return reason
	}
	full, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:contributor_lane_automerge_sweep"), owner, repo, pr.GetNumber())
	if err != nil || full == nil || needsRebaseLabelHolds(full) {
		return reason
	}
	return ""
}

// ConflictReasonHolds re-checks, right before a fix-pr dispatch, a conflict
// reason a fix was queued on ("conflicting", "not-mergeable",
// "label:needs-rebase") against pr as read now. It does not hold when the
// head moved off queuedHead or the conflict cleared. ok is false when reason
// is not a conflict reason, which this check cannot re-judge.
func ConflictReasonHolds(reason, queuedHead string, pr *gh.PullRequest) (holds, ok bool) {
	if !humanConflictReasons[strings.TrimSpace(reason)] {
		return false, false
	}
	if pr == nil {
		return true, true
	}
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	if queued := strings.TrimSpace(queuedHead); queued != "" && head != "" && !strings.EqualFold(queued, head) {
		return false, true
	}
	switch contributorLaneConflictReason(pr) {
	case "conflicting", "label:needs-rebase", prstage.StageReasonMergeableUnknown:
		// An unknown state is GitHub still computing: keep the fix rather
		// than drop it on a read that cannot yet say the conflict cleared.
		return true, true
	}
	if strings.TrimSpace(reason) == "not-mergeable" {
		// "not-mergeable" is the self-satisfy verdict: mergeable=false or a
		// dirty/behind/unknown state. contributorLaneConflictReason never
		// returns it, so judge it directly.
		if m := pr.Mergeable; m != nil && !*m {
			return true, true
		}
		switch strings.ToLower(strings.TrimSpace(pr.GetMergeableState())) {
		case "dirty", "conflicting", "behind", "unknown":
			return true, true
		}
	}
	return false, true
}
