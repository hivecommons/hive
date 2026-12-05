package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// A hand-merge row (hand_merge_required) told a person to merge a PR that
// GitHub reports it will not merge (hivecommons/hive#21668). The snapshot
// already holds GitHub's mergeability and the workflow runs on the head that
// wait for a maintainer's approval, so the row now reads them: a PR GitHub
// would merge, or whose mergeability is unknown, keeps today's wording; one
// with a conflict or a failing required check waits on its author, since
// approving runs fixes neither; else one whose runs wait for approval asks
// for that first; else one with an unreported required check says so.
// Display only: the hive approves nothing here and no gate or verdict reads
// it.

// OwnershipReasonHandMergeRunsAwaitingApproval: a hand-merge PR GitHub
// reports not mergeable while workflow runs on its current head wait for a
// maintainer to approve them.
const OwnershipReasonHandMergeRunsAwaitingApproval = "hand_merge_runs_awaiting_approval"

// OwnershipReasonHandMergeCheckMissing: a hand-merge PR GitHub reports
// blocked while a required check has not reported on its head and no runs
// were seen waiting for approval.
const OwnershipReasonHandMergeCheckMissing = "hand_merge_required_check_missing"

// OwnershipReasonHandMergeNotMergeable marks the waiting decision of a
// hand-merge PR GitHub reports not mergeable for a cause its author fixes (a
// conflict, a failing required check). It is not a your-turn code.
const OwnershipReasonHandMergeNotMergeable = "hand_merge_not_mergeable"

func init() {
	ownershipReasonVerbs[OwnershipReasonHandMergeRunsAwaitingApproval] = OwnershipVerbReview
	ownershipReasonVerbs[OwnershipReasonHandMergeCheckMissing] = OwnershipVerbReview
}

// handMergeOwnership is the decision for a PR no Hive lane will merge, with
// reason the hand-merge reason it had before #21668.
func handMergeOwnership(pr github.PullRequest, reason string) Ownership {
	if pr.Mergeable != github.MergeableNo {
		return yourTurn(OwnershipReasonHandMerge, reason)
	}
	if cause := handMergeBlockedCause(pr); cause != "" {
		return Ownership{WaitingElsewhere: true, ReasonCode: OwnershipReasonHandMergeNotMergeable,
			Reason: "Not mergeable: " + cause + "; it waits until its author updates the PR."}
	}
	if n := prRunsAwaitingApproval(pr); n > 0 {
		return yourTurn(OwnershipReasonHandMergeRunsAwaitingApproval,
			fmt.Sprintf("Approve the waiting workflow runs (%d), then merge it by hand; GitHub blocks the merge until they run. %s", n, reason))
	}
	if missing := handMergeMissingChecks(pr); len(missing) > 0 {
		return yourTurn(OwnershipReasonHandMergeCheckMissing,
			"Not mergeable: required check "+strings.Join(missing, ", ")+" not reported; find out why it has not run. Hive will not merge this PR either.")
	}
	return yourTurn(OwnershipReasonHandMerge, reason)
}

// handMergeMissingChecks lists the required checks with no report on the
// head of a PR GitHub reports blocked; nil when the required set is unknown.
func handMergeMissingChecks(pr github.PullRequest) []string {
	f := pr.Protection
	if f == nil || !f.RequiredChecksKnown || !strings.EqualFold(pr.MergeableState, "blocked") {
		return nil
	}
	return f.MissingRequiredChecks
}

// prRunsAwaitingApproval counts the workflow runs on pr's current head that
// GitHub holds for a maintainer's approval; 0 when none were observed or the
// observation is for another head.
func prRunsAwaitingApproval(pr github.PullRequest) int {
	a := pr.CIActivity
	if a == nil || a.WorkflowApproval == nil || a.WorkflowApproval.Pending <= 0 {
		return 0
	}
	if a.Head != "" && pr.HeadSHA != "" && !strings.EqualFold(a.Head, pr.HeadSHA) {
		return 0
	}
	return a.WorkflowApproval.Pending
}

// handMergeBlockedCause names what keeps a not-mergeable PR from merging
// when its author must fix it, or "" when the snapshot does not say.
func handMergeBlockedCause(pr github.PullRequest) string {
	if prFixStalledConflicting(pr) {
		return "it has a merge conflict"
	}
	// Only a red check the base is known to require: HasFailingRequiredCheck
	// fails closed on a partial or unknown required set, which would claim
	// more than the snapshot says.
	if f := pr.Protection; f != nil && f.RequiredChecksKnown && len(f.FailingRequiredChecks) > 0 {
		return "required check " + strings.Join(f.FailingRequiredChecks, ", ") + " failing"
	}
	return ""
}
