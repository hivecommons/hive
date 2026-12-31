package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// Review carry across the hive's own derived-conflict merge
// (hivecommons/hive#28957).
//
// The clean-base-merge carry (CarryApprovedReviewAcrossCleanBaseMerge) proves
// the PR's patch did not change, so it can never cover a merge that resolved
// a conflict: resolving a derived file is exactly a change to the head's
// content. What the approve can rest on instead is that the new head is the
// hive's own mechanical merge, nothing else: a merge commit of the old head
// and the base tip whose tree is the one the resolver produced. The hive
// reproduces the merge itself and gets the same tree — read back from GitHub,
// not asserted from the push — and only then is the verdict carried. Any
// other head (the branch moved, a person pushed, the reproduction differs)
// carries nothing and review is asked for again, which is the default for a
// head with no verdict.

// CarryApprovedReviewAcrossDerivedConflictMerge re-stamps the approving
// verdict at fromHead onto toHead when toHead is, as GitHub now reports it,
// a merge of fromHead and baseTip whose tree is treeSHA — the tree the hive's
// own resolver produced for exactly those parents. Nothing is recorded for
// any other head pair, a failed read, or a prior verdict that is not a
// merge-eligible approve. The returned aggregate is the carried one; carried
// is false when nothing was recorded. path is the verdict artifact ("" for
// the default).
//
// The recorded Delta carries DerivedConflictMerge so the dashboard can say
// the approval was carried across the hive's mechanical merge rather than
// re-earned, and the planner sees the new head as already judged instead of
// dispatching a reviewer for it.
func (c *Client) CarryApprovedReviewAcrossDerivedConflictMerge(ctx context.Context, owner, repo string, number int, fromHead, toHead, baseTip, treeSHA, path string, now time.Time) (review.Aggregate, bool, error) {
	owner, repo = strings.TrimSpace(owner), strings.TrimSpace(repo)
	fromHead, toHead, baseTip, treeSHA = strings.TrimSpace(fromHead), strings.TrimSpace(toHead), strings.TrimSpace(baseTip), strings.TrimSpace(treeSHA)
	if c == nil || owner == "" || repo == "" || number <= 0 || fromHead == "" || toHead == "" || baseTip == "" || treeSHA == "" ||
		review.SameHeadSHA(fromHead, toHead) || review.SameHeadSHA(fromHead, baseTip) {
		return review.Aggregate{}, false, nil
	}
	fullRepo := owner + "/" + repo
	artifact, err := review.LoadArtifact(path)
	if err != nil {
		// An unreadable artifact proves nothing; no carry, no error.
		return review.Aggregate{}, false, nil
	}
	prior, ok := artifact.AggregateFor(fullRepo, number, fromHead)
	if !ok || prior.Verdict != review.VerdictApprove || !prior.MergeEligible {
		return review.Aggregate{}, false, nil
	}
	// The reproduction check: the head GitHub reports must be a two-parent
	// merge of the old head and the base tip, with the tree the hive's own
	// resolver produced. A failed read carries nothing (review is asked
	// for again), never an error: the merge is already pushed.
	commit, _, err := c.client.Git.GetCommit(WithRESTCaller(ctx, "hive:carry_review_derived_conflict"), owner, repo, toHead)
	if err != nil || commit == nil {
		return review.Aggregate{}, false, nil
	}
	if len(commit.Parents) != 2 {
		return review.Aggregate{}, false, nil
	}
	parents := map[string]bool{
		strings.ToLower(commit.Parents[0].GetSHA()): true,
		strings.ToLower(commit.Parents[1].GetSHA()): true,
	}
	if !parents[strings.ToLower(fromHead)] || !parents[strings.ToLower(baseTip)] {
		return review.Aggregate{}, false, nil
	}
	if !strings.EqualFold(commit.GetTree().GetSHA(), treeSHA) {
		return review.Aggregate{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	agg := prior
	agg.HeadSHA = toHead
	agg.RecordedAt = now
	agg.ReportReceipts = nil
	note := fmt.Sprintf("carried from %s: the hive's derived-conflict merge reproduced the same tree", shortSHA(fromHead))
	agg.Delta = &review.DeltaReviewInfo{PreviousHead: fromHead, DerivedConflictMerge: true, Note: note}
	agg.Reasons = append(append([]string(nil), prior.Reasons...), "review carried across the hive's derived-conflict merge: "+note)
	written, err := review.RecordDeltaRestamps(path, []review.DeltaRestamp{{
		Repo:         fullRepo,
		Number:       number,
		HeadSHA:      toHead,
		PreviousHead: fromHead,
		Aggregate:    agg,
	}}, now)
	if err != nil {
		return review.Aggregate{}, false, err
	}
	return agg, written > 0, nil
}
