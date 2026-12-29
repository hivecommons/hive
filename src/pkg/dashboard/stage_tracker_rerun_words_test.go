package dashboard

import (
	"testing"
)

// What the row of a pull request that holds its base's refresh slot says.
// It carried its own wording once, "CI re-running on latest v6" with the
// usual CI time in its hover (hivecommons/hive#28018). hivecommons/hive#28109
// took that away: a queued pull request whose checks run again after the
// hive merged the base into it is in CI like any other and runs forward
// from there. This file keeps pinning what its row says.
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
