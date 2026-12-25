package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A row's ask names the defects on its current head, with the reviewers' words.
func TestLaneReworkAskNamesTheDefect(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		want string
	}{
		{"changes requested", func(it *StageTrackerItem) {
			it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: "changes_requested", Perspectives: []StageTrackerPerspective{
				{Name: "correctness", Verdict: "approve", Summary: "looks right"},
				{Name: "docs-currency", Verdict: "changes_requested", Summary: "step 8 is stale"},
			}}
		}, "the hive's reviewers requested changes on this head (their review may not be posted on the pull request yet); review finding (docs-currency): step 8 is stale"},
		{"failing checks", func(it *StageTrackerItem) {
			it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "failing", ChecksFailed: 2, ChecksFailing: []string{"unit", "lint"}}
		}, "failing checks: unit, lint"},
		{"conflict", func(it *StageTrackerItem) { it.Modifiers = []string{modNeedsRebase} },
			"the branch conflicts with its base: merge the base in and resolve the conflicts"},
		{"changes requested on an older head", func(it *StageTrackerItem) {
			it.ReviewActivity = &StageTrackerActivity{Head: "older", State: "changes_requested"}
		}, ""},
	} {
		it := simplePR(func(it *StageTrackerItem) { it.Reason = "check-pending" })
		tc.edit(&it)
		if got := laneReworkAsk(it); got != tc.want {
			t.Errorf("%s: ask = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Only a reason that names a wait is replaced by the row's own defects.
func TestLaneReworkReasonIsWait(t *testing.T) {
	for reason, want := range map[string]bool{
		"check-pending":                        true,
		"required-check-pending:build":         true,
		"review-gate:awaiting-review-approval": true,
		"contributor-lane:no-verdict":          true,
		"check-failing:unit":                   false,
		"check-failure":                        false,
		stagelabels.LaneReasonChangesRequested: false,
		stagelabels.LaneReasonConflicting:      false,
		stagelabels.LaneReasonDCOMissing:       false,
		"":                                     false,
	} {
		if got := laneReworkReasonIsWait(reason); got != want {
			t.Errorf("laneReworkReasonIsWait(%q) = %v, want %v", reason, got, want)
		}
	}
}

// The hand-out itself: a pull request whose stage record still says
// check-pending is handed out for its conflict, not for the wait.
func TestLaneReworkHandsOutTheDefectNotTheWait(t *testing.T) {
	s, hub := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	s.stageStore.Observe(stagelabels.Key(oneFixerRepo, hiveReworkConflict), stagelabels.Fixing, "check-pending")
	hiveReworkRefreshBoard(s)
	// Conflict-only rework is offered last, so relays ask until it goes out.
	for range 10 {
		msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkOther), laneReworkLate)
		if msg == nil {
			t.Fatalf("no relay was handed #%d (filtered %v)", hiveReworkConflict, filtered)
		}
		if msg.Number != hiveReworkConflict {
			continue
		}
		asks := strings.Join(msg.FixPRs[0].ReviewAsks, "; ")
		if !strings.Contains(asks, "the branch conflicts with its base") || strings.Contains(asks, "check-pending") {
			t.Fatalf("handed out with the ask %q, want the conflict named and no check-pending", asks)
		}
		return
	}
	t.Fatalf("#%d was not handed out in 10 asks", hiveReworkConflict)
}
