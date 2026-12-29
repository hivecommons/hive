package dashboard

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// "PR in progress" always says why, bright (a worker on it) or dimmed, in every
// mode of the one rule.
func TestPRInProgressAlwaysSaysWhy(t *testing.T) {
	pr := func(edit func(*StageTrackerItem)) StageTrackerItem {
		it := consistencyPR(trackerNumberFixing, "passing", reviewStateNotStarted)
		it.BaseRef = "v6"
		edit(&it)
		return it
	}
	red := func(it *StageTrackerItem) {
		it.CIActivity = &StageTrackerActivity{Head: consistencyHead, State: "failing", ChecksFailing: []string{"build-go"}, ChecksFailed: 1, ChecksTotal: 2}
	}
	conflict := func(it *StageTrackerItem) { it.baseConflict = true }
	draft := func(it *StageTrackerItem) { it.Modifiers = append(it.Modifiers, modDraft) }
	for _, tc := range []struct {
		name, word, owed string
		it               StageTrackerItem
	}{
		{"red checks", simpleFactFixOwed, "Red: 'build-go'.", pr(red)},
		{"changes requested", simpleFactFixOwed, "Changes requested by ann.", pr(func(it *StageTrackerItem) {
			it.ReviewActivity.State, it.ChangesRequestedBy = reviewStateChangesRequested, []string{"@ann"}
		})},
		{"a fix nobody named", simpleFactFixOwed, "A fix is owed.", pr(func(*StageTrackerItem) {})},
		{"draft", simpleFactDraft, "It is a draft: its author has not marked it ready.", pr(func(it *StageTrackerItem) {
			it.Stage = stagelabels.PRInProgress.Number()
			draft(it)
		})},
		{"conflicts", simpleFactConflicts, "It conflicts with v6.", pr(conflict)},
		{"a conflict comes before a draft and a red check", simpleFactConflicts, "It conflicts with v6. It is a draft: its author has not marked it ready. Red: 'build-go'.",
			pr(func(it *StageTrackerItem) { conflict(it); draft(it); red(it) })},
		{"a draft comes before a red check", simpleFactDraft, "It is a draft: its author has not marked it ready. Red: 'build-go'.", pr(func(it *StageTrackerItem) { draft(it); red(it) })},
	} {
		for _, active := range []bool{false, true} {
			for _, mode := range []string{config.OneRuleModeOff, config.OneRuleModeReport, config.OneRuleModeEnforce} {
				it := tc.it
				it.Work = &StageTrackerWork{Kind: workKindClanker, Login: "sam", Active: active}
				want := tc.word
				if active {
					want = simpleWordFixing
				}
				row := settledRow(mode, time.Now(), it)
				if row.Stage != simpleStagePR || row.Word != want || row.Owed != tc.owed {
					t.Errorf("%s, %s, worked=%v: %q word %q owed %q; want word %q owed %q", tc.name, mode, active, row.Stage, row.Word, row.Owed, want, tc.owed)
				}
				if !slices.Contains(askpolicy.ChevronWords, row.Word) {
					t.Errorf("%q is not a chevron word", row.Word)
				}
			}
		}
	}
}

func TestPRWordGivesWayToAHoldAndACheck(t *testing.T) {
	for name, row := range map[string]StageTrackerSimple{
		"held":        {Stage: simpleStagePR, Marker: simpleMarkerHold, Fact: simpleFactHold},
		"checking":    {Stage: simpleStagePR, Checking: true, Fact: simpleFactChecking},
		"in review":   {Stage: simpleStageReview, Fact: simpleFactPassed},
		"on an issue": {Stage: simpleStageClaimed},
	} {
		if word, owed := stageTrackerPRWord(StageTrackerItem{Kind: "pr", Simple: &row}); word != "" || owed != "" {
			t.Errorf("%s: %q, %q", name, word, owed)
		}
	}
	for fact, want := range map[string]string{"": simpleWordWaiting, simpleFactNotStarted: simpleWordWaiting, simpleFactRed + ", " + simpleFactDeferred: simpleFactFixOwed} {
		if word, _ := stageTrackerPRWord(StageTrackerItem{Kind: "pr", Simple: &StageTrackerSimple{Stage: simpleStagePR, Fact: fact}}); word != want {
			t.Errorf("fact %q reads %q, want %q", fact, word, want)
		}
	}
	if word, _ := stageTrackerPRWord(StageTrackerItem{Kind: "pr", Simple: &StageTrackerSimple{Stage: simpleStagePR, Fact: simpleFactStuck, stuckOn: simpleFactConflicts}}); word != simpleFactConflicts {
		t.Errorf("a row that asks on a conflict reads %q", word)
	}
}

// An issue that shows its pull request's state says the pull request's word.
func TestAnIssueSaysItsPullRequestsWord(t *testing.T) {
	items := []StageTrackerItem{
		{Repo: "acme/api", Number: 5, Kind: "issue", Simple: &StageTrackerSimple{Stage: simpleStagePR, Fact: simpleFactFixOwed, PR: 7}},
		{Repo: "acme/api", Number: 7, Kind: "pr", BaseRef: "v6", baseConflict: true, Simple: &StageTrackerSimple{Stage: simpleStagePR, Fact: simpleFactFixOwed}},
	}
	stageTrackerSettlePRWords(items)
	if got := items[0].Simple; got.Word != simpleFactConflicts || got.Owed != "It conflicts with v6." {
		t.Fatalf("the issue reads %q, %q", got.Word, got.Owed)
	}
}
