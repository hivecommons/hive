package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// What a pull request's row says between its last reviewer finishing and a
// merge lane acting on it. It read "Review · 5/5" and the hover "the review is
// not finished", so the owner could not tell whether it would ever merge
// (hivecommons/hive#28109).
const (
	// simpleFactPassedMerging: every reviewer approved and the hive merges
	// this author's pull requests by itself.
	simpleFactPassedMerging = "passed, merging when its turn comes"
	// simpleFactPassedNext: every reviewer approved, and who merges it is not
	// known from the row.
	simpleFactPassedNext = "passed, the merge lane looks next"
)

// stageTrackerReviewDone is the fact of a green head whose reviewers all
// approved while the review still reads as running; "" for any other row,
// which keeps its count.
func stageTrackerReviewDone(it StageTrackerItem, review StageTrackerActivity, ci *StageTrackerActivity) string {
	if review.PerspectivesTotal <= 0 || len(review.Perspectives) < review.PerspectivesTotal || !stageTrackerCIKnownGreen(ci) {
		return ""
	}
	for _, p := range review.Perspectives {
		if !strings.EqualFold(strings.TrimSpace(p.Verdict), "approve") {
			return ""
		}
	}
	trusted := it.hiveAuthored || it.authorTrusted || it.laneTakesAuthor || stageTrackerHasLabel(it.Labels, stagelabels.RoleTrusted.Label())
	if trusted && !it.ManualMerge && strings.TrimSpace(it.HumanMergeReason) == "" && !stageTrackerSentinelHeld(it) {
		return simpleFactPassedMerging
	}
	return simpleFactPassedNext
}

// stageTrackerSayReviewDone makes the hover of such a row agree with it.
func stageTrackerSayReviewDone(row *StageTrackerSimple, o askpolicy.Outcome) {
	if row.Outcome == nil || o.State != askpolicy.StateMoving {
		return
	}
	switch row.Fact {
	case simpleFactPassedMerging:
		row.Outcome.Line = "Waiting: every reviewer approved, and the hive merges it when its turn comes"
	case simpleFactPassedNext:
		row.Outcome.Line = "Waiting: every reviewer approved, and the merge lane looks at it next"
	}
}
