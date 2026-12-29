package automerge

import (
	"slices"
	"testing"
	"time"
)

// refreshedFront has #1 at the front of a train of three, on the hive's own
// merge of the base, with its checks running again.
func refreshedFront(t *testing.T) (*drainHarness, string) {
	t.Helper()
	h := newDrainHarness(t, 3)
	h.sameTrain(1, 2, 3)
	h.gate(1)
	h.gate(2)
	h.gate(3)
	head := h.refreshLands(1)
	h.setPending(1, true)
	if _, reason, _ := h.gate(2); reason != preparationQueued(1) {
		t.Fatalf("#2 jumped a front whose checks run again: %q", reason)
	}
	if got := h.fronts(); !slices.Equal(got, []int{1}) {
		t.Fatalf("fronts = %v, want [1]", got)
	}
	return h, head
}

// hivecommons/hive#28109: the place is held for one CI re-run, not for its
// author. Red, or cancelled and not re-run, ends it with nobody pushing, and
// the train goes on through every member behind.
func TestAFrontWhoseReRunFailsLeavesWithoutItsAuthor(t *testing.T) {
	for _, reason := range []string{"required-check-failing:build", "check-cancelled"} {
		t.Run(reason, func(t *testing.T) {
			h, _ := refreshedFront(t)
			h.api.mu.Lock()
			pr := *h.api.prs[1]
			h.api.mu.Unlock()
			h.c.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", &pr, reason, false, nil)
			if got := h.fronts(); len(got) != 0 {
				t.Fatalf("fronts = %v after the re-run failed", got)
			}
			for _, next := range []int{2, 3} {
				if ev, why, _ := h.gate(next); !ev.BranchUpdated {
					t.Fatalf("#%d still waits: %q", next, why)
				}
				if got := h.fronts(); !slices.Equal(got, []int{next}) {
					t.Fatalf("fronts = %v, want [%d]", got, next)
				}
				h.refreshLands(next)
				h.gate(next)
				h.merged(next)
			}
		})
	}
}

// A re-run that never finishes, a cancelled check that is being run again
// included, holds the place for front_green_within and no longer.
func TestAFrontWhoseReRunHangsLeavesAtTheLimit(t *testing.T) {
	for _, reason := range []string{"required-check-pending:build", "check-cancelled:rerun"} {
		t.Run(reason, func(t *testing.T) {
			h, head := refreshedFront(t)
			h.c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 1, head, reason)
			h.now = h.now.Add(DefaultMergeTrainFrontGreenWithin - time.Second)
			if _, why, _ := h.gate(2); why != preparationQueued(1) {
				t.Fatalf("inside the limit: %q", why)
			}
			h.now = h.now.Add(time.Second)
			if ev, why, _ := h.gate(2); !ev.BranchUpdated {
				t.Fatalf("past the limit #2 still waits: %q", why)
			}
			h.wantYieldLog(1, mergeTrainYieldNotMerged, 2)
		})
	}
}
