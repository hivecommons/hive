package dashboard

import (
	"strings"
	"testing"
)

// hivecommons/hive#28109: a queued pull request whose checks started again
// after the hive merged the base into it is in CI. It runs forward from there
// like any other: red goes to a fix, green to its turn.
func TestARefreshedPullRequestIsInCIAndRunsForwardAgain(t *testing.T) {
	refreshed := func(ci string, passed, failed int, review string) StageTrackerItem {
		return rowPR(review, func(it *StageTrackerItem) {
			it.Stage, it.BaseRef = 60, "v6"
			it.CIActivity = consistencyActivity(ci)
			it.CIActivity.ChecksPassed, it.CIActivity.ChecksFailed, it.CIActivity.ChecksTotal = passed, failed, 106
			it.Preparation = &StageTrackerPreparation{Role: preparationRoleOwner, State: preparationStateCurrent, Refreshing: true}
		})
	}
	for name, tc := range map[string]struct {
		it    StageTrackerItem
		stage string
		fact  string
		train bool
	}{
		"its checks run":                       {refreshed("running", 99, 0, reviewStateApproved), simpleStageCI, "99/106", true},
		"its checks passed":                    {refreshed("passing", 106, 0, reviewStateApproved), simpleStageMerge, simpleFactTrainSlot, true},
		"a check went red":                     {refreshed("failing", 105, 1, reviewStateApproved), simpleStagePR, simpleFactRed, false},
		"the review did not carry to the head": {refreshed("passing", 106, 0, reviewStateNotStarted), simpleStageReview, "", false},
	} {
		eachRuleMode(t, name, tc.it, func(s StageTrackerSimple) string {
			if s.Stage != tc.stage || s.Fact != tc.fact || s.NeedsDecision {
				return "want " + tc.stage + " · " + tc.fact + " and no ask"
			}
			return ""
		})
		// Drawn in the train while its checks run or are green, not once red.
		it := tc.it
		row, _ := stageTrackerResolveRow(it)
		it.Simple = &row
		if got := stageTrackerWaitsToMerge(&it); got != tc.train {
			t.Errorf("%s: in the train = %v, want %v", name, got, tc.train)
		}
	}
}

// The fifth verdict is on file and approves, and the hive has not folded the
// five into one yet: the row says "Review · passed", never a bare "5/5".
func TestTheLastApprovalReadsReviewPassed(t *testing.T) {
	row := func(verdicts ...string) StageTrackerItem {
		return rowPR("adjudicating", func(it *StageTrackerItem) {
			it.Stage = trackerNumberReviewPending
			a := it.ReviewActivity
			a.PerspectivesTotal, a.PerspectivesDone = 5, len(verdicts)
			for i, v := range verdicts {
				a.Perspectives = append(a.Perspectives, StageTrackerPerspective{Name: string(rune('a' + i)), Verdict: v})
			}
		})
	}
	eachRuleMode(t, "five approvals", row("approve", "approve", "approve", "approve", "approve"), func(s StageTrackerSimple) string {
		if s.Stage != simpleStageReview || s.Fact != simpleFactPassed || s.NeedsDecision {
			return "want Review · passed and no ask"
		}
		if strings.Contains(s.Outcome.Line, "not finished") {
			return "the hover says the review is not finished"
		}
		return ""
	})
	for want, it := range map[string]StageTrackerItem{
		"4/5": row("approve", "approve", "approve", "approve"),
		"5/5": row("approve", "approve", "approve", "approve", reviewStateChangesRequested),
	} {
		eachRuleMode(t, want, it, func(s StageTrackerSimple) string {
			if s.Fact != want {
				return "want the count " + want
			}
			return ""
		})
	}
}
