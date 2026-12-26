package delegatedecision

import "strings"

// RuleReReviewPending: every reviewer who asked for changes has the next
// move, and nothing else is owed on the head. "Let hive decide" used to
// answer "address the changes" there, which sent workers to a head with
// nothing left to fix.
const RuleReReviewPending = "re-review-pending"

// changeRequestOwed is ChangeRequest without the people whose re-review is
// pending: what the author or a fixer still has to do. ChangeRequest itself
// keeps naming them, because GitHub still blocks the merge on their review
// and nothing may be approved over it.
func (in Input) changeRequestOwed() string {
	if len(in.ReReviewFrom) > 0 {
		in.ChangesRequestedBy = nil
	}
	return in.ChangeRequest()
}

// decideReReview answers a green head that waits only for its reviewers to
// look again. The park stays, and the recommendation names them. It never
// approves the head and never dismisses a review.
func decideReReview(in Input, ref string) (Decision, bool) {
	if in.Kind != KindPR || len(in.ReReviewFrom) == 0 || !in.CIGreen || len(fixList(in)) > 0 {
		return Decision{}, false
	}
	if c := in.SupersededBy; c != nil && c.PR > 0 && !c.ReferenceOnly && ladderCandidate(in) {
		// Already fixed: the ladder closes it.
		return Decision{}, false
	}
	if in.PersonAuthored() && strings.TrimSpace(in.Question) != "" {
		// The reviewer's question goes to the person who wrote the PR.
		return Decision{}, false
	}
	head := "the current head"
	if h := shortSHA(in.HeadSHA); h != "" {
		head = "head `" + h + "`"
	}
	who := "@" + strings.Join(in.ReReviewFrom, ", @")
	return recommendOnly(RuleReReviewPending,
		"nothing is left to fix on "+ref+": the change request from "+who+" waits for a re-review, and GitHub blocks the merge until then",
		"get a re-review of "+ref+" at "+head+" from "+who+", or have a maintainer dismiss the old change request"), true
}
