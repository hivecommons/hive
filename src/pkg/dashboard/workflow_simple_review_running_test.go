package dashboard

import (
	"testing"
	"time"
)

// partlyReviewedPR is a pull request in review on its current head: done of
// five perspectives have answered, one of them asked for changes, and the
// newest answer is age old.
func partlyReviewedPR(done int, age time.Duration, edit func(*StageTrackerItem)) StageTrackerItem {
	at := time.Now().Add(-age)
	return simplePR(func(it *StageTrackerItem) {
		it.Stage, it.Reason = trackerNumberReviewPending, "check-pending"
		it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: "changes_requested", Since: &at,
			PerspectivesDone: done, PerspectivesTotal: 5}
		if edit != nil {
			edit(it)
		}
	})
}

// A fix that starts while reviewers are still reading the head answers only
// the findings that are in, and its push makes the review start again. Observed
// 2026-12-28 on hivecommons/hive#27766 (hive v6), twice in six minutes.
func TestSimpleReworkWaitsForTheWholeReview(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	v := s.simpleReworkLaneVerdict(partlyReviewedPR(1, time.Second, nil), s.clankerLaneClaims())
	if v.admitted {
		t.Fatal("the pull request is on offer with 1 of 5 review perspectives in")
	}
	if v.withheldReason != withheldReasonInFlight {
		t.Fatalf("withheld reason = %q, want %q", v.withheldReason, withheldReasonInFlight)
	}
}

// Everything else is offered as before.
func TestSimpleReworkDuringAReviewStillOffersOtherDefects(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	for name, it := range map[string]StageTrackerItem{
		"the review is complete":             partlyReviewedPR(5, time.Second, nil),
		"a reviewer never answered":          partlyReviewedPR(4, 11*time.Minute, nil),
		"the stage already asks for the fix": partlyReviewedPR(4, time.Second, func(it *StageTrackerItem) { it.Stage = trackerNumberReturned }),
		"the branch also conflicts":          partlyReviewedPR(1, time.Second, func(it *StageTrackerItem) { it.Modifiers = []string{modNeedsRebase} }),
		"a check on the head is also failing": partlyReviewedPR(1, time.Second, func(it *StageTrackerItem) {
			it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "failing", ChecksTotal: 2, ChecksFailed: 1}
		}),
		"the review has no perspective counts": partlyReviewedPR(0, time.Second, func(it *StageTrackerItem) { it.ReviewActivity.PerspectivesTotal = 0 }),
	} {
		if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); !v.admitted {
			t.Errorf("%s: not on offer (%s: %s)", name, v.withheldReason, v.detail)
		}
	}
}
