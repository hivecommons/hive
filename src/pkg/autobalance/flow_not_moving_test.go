package autobalance

import (
	"testing"
	"time"
)

// What is not moving, by reason (hivecommons/hive#28745): the sharpened merge
// limit and the advice it holds back. The counting from the board's rows is
// tested in pkg/dashboard.

// readyNotMoving fills the readings the way the board does: n changes the
// hive's own verdict calls ready and that are still open past the wait, all of
// them standing in the merge queue.
func readyNotMoving(r *FlowReadings, n int) {
	r.NotMoving.ReadyNotMerging = n
	r.Stages.Merging = n
}

func TestFlowLimitReadyNotMerging(t *testing.T) {
	r, targets := flowBase()
	r.MergedLastHour = 8 // merges under target, so a limit is named
	readyNotMoving(&r, 25)
	got := flowLimit(r, targets)
	if got == nil || got.Stage != FlowLimitReadyNotMerging || got.Count != 25 {
		t.Fatalf("limit = %+v, want the 25 ready but not merging", got)
	}
	if got.Line != "Merging: 25 changes are approved but not merging." {
		t.Errorf("line = %q", got.Line)
	}
	// It stands before Review and Merging: it is the limit when it is the
	// largest, and it wins a tie with either.
	r.Stages.Review = 25
	if got := flowLimit(r, targets); got.Stage != FlowLimitReadyNotMerging {
		t.Errorf("tied with review: stage = %s, want ready-not-merging", got.Stage)
	}
	readyNotMoving(&r, 20)
	r.Stages.Review = 30
	if got := flowLimit(r, targets); got.Stage != FlowLimitReview {
		t.Errorf("review is larger: stage = %s, want review", got.Stage)
	}
	readyNotMoving(&r, 0)
	r.Stages.Review, r.Stages.Merging = 14, 20
	if got := flowLimit(r, targets); got.Stage != FlowLimitMerge {
		t.Errorf("none ready for long: stage = %s, want the merge queue itself", got.Stage)
	}
}

func TestSayFlowReadyNotMerging(t *testing.T) {
	r, targets := flowBase()
	r.MergedLastHour = 8
	readyNotMoving(&r, 25)
	got := SayFlow(r, targets, true)
	if got.About != FlowSayMerging || got.Line != "Merging is the limit: 25 changes are approved but not merging." {
		t.Errorf("sentence = %+v, want the merge limit sharpened with the ready count", got)
	}
	// What the sentence used until this: the merge stage's own count.
	readyNotMoving(&r, 0)
	r.Stages.Merging = 30
	if got := SayFlow(r, targets, true); got.Line != "Merging is the limit: 30 changes are ready but not merged yet." {
		t.Errorf("sentence = %q, want the merge stage count", got.Line)
	}
}

func TestAdviseFlowHoldsFasterWhileReadyNotMerging(t *testing.T) {
	r, targets := flowBase()
	flowStarved(&r) // every condition of "run the producers more often" holds
	readyNotMoving(&r, 6)
	a := AdviseFlow(r, targets)
	if a.State != FlowSteady || a.Changes != nil {
		t.Fatalf("advice = %+v, want nothing suggested while changes are ready but not merging", a)
	}
	if a.Limit == nil || a.Limit.Stage != FlowLimitReadyNotMerging {
		t.Errorf("limit = %+v, want ready-not-merging", a.Limit)
	}
	// With the merge path moving again, the same readings advise faster.
	readyNotMoving(&r, 0)
	if a := AdviseFlow(r, targets); a.State != FlowFaster {
		t.Errorf("advice = %+v, want one step faster", a)
	}
}

// FlowReadyWait is the wait the panel gives the merge path before a ready
// change counts as not moving.
func TestFlowReadyWait(t *testing.T) {
	if FlowReadyWait != 15*time.Minute {
		t.Errorf("FlowReadyWait = %v, want 15 minutes", FlowReadyWait)
	}
}
