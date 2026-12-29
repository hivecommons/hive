package dashboard

import "regexp"

// One CI truth on a row (hivecommons/hive#27321).
//
// A pull request whose current head has a red check is in the PR-work stage,
// whatever the review said about that head: "Review · passed" and "Merge
// queue" both promise that nothing but a person or a turn stands before the
// merge, and a red check does. The review's verdict is not lost. It stays on
// the review activity for that head and the row reads it again as soon as the
// head is green; a new head is reviewed again, as before.
//
// stageTrackerResolveRow reaches a review-stage answer on a red head by three
// roads: a worker's finding (the loop guard's "5 worker turns ended here
// without a new commit", or "nothing I could change"), a park no fixer is
// offered, and a hold. stageTrackerKeepRedInPR closes all of them in one
// place, after every other rule has spoken, so no later rule can undo it.

// simpleReviewCountRE is a review or CI count used as a fact: "3/5".
var simpleReviewCountRE = regexp.MustCompile(`^\d+/\d+$`)

// simpleFactSaysPastPR reports a fact that only a row past the PR-work stage
// may carry: the review passed, a person is asked, a review count, a merge
// train slot, a merge train batch under test.
func simpleFactSaysPastPR(fact string) bool {
	return fact == "" || fact == simpleFactPassed || fact == simpleFactAsksPerson || fact == simpleFactTrainSlot || fact == simpleFactTestingInBatch || simpleReviewCountRE.MatchString(fact)
}

// stageTrackerKeepRedInPR enforces the invariant on a resolved pull request
// row: red CI on the head means stage "PR in progress" with the fact "red"
// (or "conflicts"; a hold's or a decision's own fact is kept), and a question the
// row still asks opens with the red checks by name. A row whose CI is running
// keeps "CI · n/m": motion leads, and red is false while checks still run. It
// reports whether it moved the row.
func stageTrackerKeepRedInPR(out *StageTrackerSimple, ci StageTrackerActivity, pr, red, conflict, terminal bool) bool {
	if !pr || !red || terminal {
		return false
	}
	moved := out.Stage == simpleStageReview || out.Stage == simpleStageMerge
	if moved {
		out.Stage = simpleStagePR
	}
	if out.Stage == simpleStagePR && simpleFactSaysPastPR(out.Fact) {
		// A conflict leads, as it does on every other row: checks on a branch
		// that cannot merge say little.
		out.Fact = simpleFactRed
		if conflict {
			out.Fact = simpleFactConflicts
		}
	}
	if out.NeedsDecision {
		out.Why = simpleRedWhy(ci, out.Why)
	}
	return moved
}
