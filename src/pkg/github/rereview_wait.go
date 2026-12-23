package github

import "strings"

// Change requests waiting on a re-review (hivecommons/hive#26470).
//
// GitHub keeps a person's CHANGES_REQUESTED review standing across pushes
// until that person reviews again or it is dismissed. Once the head has moved
// past the commit they reviewed and is green, no push is owed any more: the
// PR waits on the reviewer.

// ReReviewWait is one person whose change request stands on an older commit.
type ReReviewWait struct {
	// Reviewer is the person's login.
	Reviewer string
	// Commit is the commit their review was submitted on.
	Commit string
}

// ReReviewWaits returns the people whose re-review pr waits on, in the order
// GitHub listed their reviews: every standing change request is on a commit
// other than the head, and the head has nothing left to repair (its checks
// settled green and it does not conflict with its base). It is nil when any
// of that does not hold or is not known, so a request with no commit still
// counts as one on the head.
//
// The commit alone cannot tell a push that answers the review from a merge of
// the base, which leaves the reviewed change as it was. The hive records a
// request it carried over such a merge against the new head, so callers also
// ask review.HumanChangeRequestFor.
func (pr PullRequest) ReReviewWaits() []ReReviewWait {
	head := strings.TrimSpace(pr.HeadSHA)
	if head == "" || pr.Protection == nil || len(pr.Protection.ChangesRequestedBy) == 0 {
		return nil
	}
	if !strings.EqualFold(pr.CIStatus, reviewCIStatusSuccess) || pr.CIChecksRunning || len(pr.FailingChecks) > 0 {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(pr.MergeableState)) {
	case "dirty", "conflicting":
		return nil
	}
	if issueHasLabel(pr.Labels, "needs-rebase") {
		return nil
	}
	commits := pr.Protection.ChangesRequestedCommits
	for _, login := range pr.Protection.ChangesRequestedBy {
		if commit := commits[login]; commit == "" || strings.EqualFold(commit, head) {
			return nil
		}
	}
	// Only a request from someone with write access blocks the merge, so
	// those are the reviewers worth waiting on.
	var out []ReReviewWait
	for _, login := range pr.Protection.ChangesRequestedByWriters {
		out = append(out, ReReviewWait{Reviewer: login, Commit: commits[login]})
	}
	return out
}
