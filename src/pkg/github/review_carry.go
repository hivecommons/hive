package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Review carry across a clean base merge.
//
// A PR approved at head H can be moved to head H2 by the hive's own
// update-branch (or a merge-up) when its base branch advances. H2 is H plus
// one or more merge commits of the base into the PR: the PR's own patch,
// compared against its merge-base, is the one the reviewers approved. The
// approval is still about that change, so it must not be thrown away. Resetting
// review to not_started sends the item to the bottom of the funnel and pays a
// fresh reviewer for a change nobody touched (live incident
// hivecommons/pluk#584).
//
// The test reuses the one ReviewHoldSince already applies to a hold: the same
// commits and the same patch-id comparison (comparePatchID/clean). Any commit
// other than a clean base merge, a merge that carries conflict resolution, a
// rewritten history (rebase or squash), or a compare the hive cannot read is
// not a carry.

// reviewCommitParents indexes a PR's commits by lower-cased SHA to their
// parent SHAs, also lower-cased. A nil commit is skipped.
func reviewCommitParents(commits []*gh.RepositoryCommit) map[string][]string {
	parents := make(map[string][]string, len(commits))
	for _, c := range commits {
		if c == nil {
			continue
		}
		var ps []string
		for _, p := range c.Parents {
			ps = append(ps, strings.ToLower(p.GetSHA()))
		}
		parents[strings.ToLower(c.GetSHA())] = ps
	}
	return parents
}

// reviewCarriedAcrossCommits reports whether toHead reaches fromHead only
// through clean merges of the base branch. fromHead must be one of the PR's
// commits, and every commit toHead adds over fromHead's own ancestors must be
// a two-parent merge whose first parent is on the PR and whose second is not,
// with clean reporting the PR's patch unchanged across it. Anything else — a
// non-merge commit, a rewritten history, a merge with conflict resolution, or
// a cleanliness the caller cannot prove (clean nil or false) — is not a carry.
func reviewCarriedAcrossCommits(commits []*gh.RepositoryCommit, fromHead, toHead string, clean cleanMergeFunc) bool {
	from := strings.ToLower(strings.TrimSpace(fromHead))
	to := strings.ToLower(strings.TrimSpace(toHead))
	if from == "" || to == "" || from == to || clean == nil {
		return false
	}
	parents := reviewCommitParents(commits)
	reach := prCommitAncestors(parents, to)
	if reach == nil {
		return false
	}
	return sameContent(parents, reach, from, clean)
}

// cleanBaseMergeComparator returns the cleanMergeFunc ReviewHoldSince and the
// carry share: it compares the PR's patch across merge (baseParent...merge)
// with the patch it held before the merge (baseParent...prParent) using
// comparePatchID. Compares are memoised for the call. A failed or oversized
// compare is not clean.
func cleanBaseMergeComparator(ctx context.Context, client *gh.Client, owner, repo string) cleanMergeFunc {
	type patch struct {
		id string
		ok bool
	}
	patches := map[string]patch{}
	patchID := func(base, head string) (string, bool) {
		key := base + "..." + head
		if p, ok := patches[key]; ok {
			return p.id, p.ok
		}
		var p patch
		cmp, _, err := client.Repositories.CompareCommits(ctx, owner, repo, base, head, nil)
		if err == nil && cmp != nil {
			p.id, p.ok = comparePatchID(cmp.Files)
		}
		patches[key] = p
		return p.id, p.ok
	}
	return func(merge, prParent, baseParent string) bool {
		before, ok := patchID(baseParent, prParent)
		if !ok {
			return false
		}
		after, ok := patchID(baseParent, merge)
		return ok && before == after
	}
}

// listReviewCommits reads every commit on the PR, paging to the end. ok is
// false when the commits cannot be read, which no carry may rest on.
func listReviewCommits(ctx context.Context, client *gh.Client, owner, repo string, number int) ([]*gh.RepositoryCommit, bool) {
	var commits []*gh.RepositoryCommit
	opts := &gh.ListOptions{PerPage: 100}
	for {
		page, resp, err := client.PullRequests.ListCommits(ctx, owner, repo, number, opts)
		if err != nil {
			return nil, false
		}
		commits = append(commits, page...)
		if resp == nil || resp.NextPage == 0 {
			return commits, true
		}
		opts.Page = resp.NextPage
	}
}

// ReviewCarriedAcrossCleanBaseMerge reports whether toHead is fromHead plus
// nothing but clean merges of the PR's base branch. It is false whenever the
// answer cannot be established: no client, no commits, a failed compare, or a
// head pair that is not the clean-merge shape. A caller must never carry a
// verdict on false.
func ReviewCarriedAcrossCleanBaseMerge(ctx context.Context, client *gh.Client, owner, repo string, number int, fromHead, toHead string) bool {
	if client == nil || number <= 0 || strings.TrimSpace(fromHead) == "" || strings.TrimSpace(toHead) == "" ||
		review.SameHeadSHA(fromHead, toHead) {
		return false
	}
	commits, ok := listReviewCommits(ctx, client, owner, repo, number)
	if !ok {
		return false
	}
	return reviewCarriedAcrossCommits(commits, fromHead, toHead, cleanBaseMergeComparator(ctx, client, owner, repo))
}

// branchUpdateReadBackDelays are the waits before each read of a PR's head
// after the hive's update-branch was accepted. GitHub answers update-branch
// with 202 and makes the merge commit asynchronously, so the first read can
// still return the old head; the later reads give the queued merge time to
// land. A test shortens them.
var branchUpdateReadBackDelays = []time.Duration{0, time.Second, 2 * time.Second, 4 * time.Second}

// CarryApprovalAfterBranchUpdate is the one step every hive update-branch
// path runs once GitHub has accepted the update of oldHead: when oldHead
// holds a merge-eligible approving verdict, it reads the new head back
// (retrying while GitHub still reports oldHead) and carries the verdict onto
// it across the clean base merge. newHead is "" when oldHead was not approved
// or the new head never became readable; carried is false when the move was
// not a clean base merge. path is the verdict artifact ("" for the default);
// caller names the REST caller for the read-back.
func CarryApprovalAfterBranchUpdate(ctx context.Context, client *gh.Client, owner, repo string, number int, oldHead, caller, path string) (newHead string, carried bool, err error) {
	oldHead = strings.TrimSpace(oldHead)
	if client == nil || oldHead == "" || !headHasApprovingVerdictAt(path, owner+"/"+repo, number, oldHead) {
		return "", false, nil
	}
	for _, wait := range branchUpdateReadBackDelays {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return "", false, nil
			case <-timer.C:
			}
		}
		pr, _, getErr := client.PullRequests.Get(WithRESTCaller(ctx, caller), owner, repo, number)
		if getErr != nil {
			continue
		}
		head := strings.TrimSpace(pr.GetHead().GetSHA())
		if head == "" || review.SameHeadSHA(head, oldHead) {
			// GitHub has not made the queued merge yet.
			continue
		}
		_, carried, err = CarryApprovedReviewAcrossCleanBaseMerge(ctx, client, owner, repo, number, oldHead, head, path, time.Now().UTC())
		return head, carried, err
	}
	return "", false, nil
}

func headHasApprovingVerdictAt(path, repo string, number int, headSHA string) bool {
	repo = strings.TrimSpace(repo)
	headSHA = strings.TrimSpace(headSHA)
	if repo == "" || number <= 0 || headSHA == "" {
		return false
	}
	artifact, err := review.LoadArtifact(path)
	if err != nil {
		return false
	}
	return artifact.HasAggregateApproval(repo, number, headSHA)
}

// CarryApprovedReviewAcrossCleanBaseMerge re-stamps the approving verdict at
// fromHead onto toHead when the only commits between them are clean merges of
// the base and the PR's patch is unchanged. Nothing is recorded for any other
// head pair, nor when the prior verdict is not a merge-eligible approve. The
// returned aggregate is the carried one; carried is false when nothing was
// recorded. path is the verdict artifact ("" for the default).
//
// The recorded Delta carries CleanBaseMerge so the dashboard can say the
// approval was carried rather than re-earned, and the planner sees the new
// head as already judged instead of dispatching a reviewer for it.
func CarryApprovedReviewAcrossCleanBaseMerge(ctx context.Context, client *gh.Client, owner, repo string, number int, fromHead, toHead, path string, now time.Time) (review.Aggregate, bool, error) {
	owner, repo = strings.TrimSpace(owner), strings.TrimSpace(repo)
	fromHead, toHead = strings.TrimSpace(fromHead), strings.TrimSpace(toHead)
	if owner == "" || repo == "" || number <= 0 || fromHead == "" || toHead == "" || review.SameHeadSHA(fromHead, toHead) {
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
	if !ReviewCarriedAcrossCleanBaseMerge(ctx, client, owner, repo, number, fromHead, toHead) {
		return review.Aggregate{}, false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	agg := prior
	agg.HeadSHA = toHead
	agg.RecordedAt = now
	agg.ReportReceipts = nil
	note := fmt.Sprintf("carried from %s: clean base merge left the PR's patch unchanged", shortSHA(fromHead))
	agg.Delta = &review.DeltaReviewInfo{PreviousHead: fromHead, Trivial: true, CleanBaseMerge: true, Note: note}
	agg.Reasons = append(append([]string(nil), prior.Reasons...), "review carried across a clean base merge: "+note)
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
