package dashboard

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// RFC #25721 invariant 3, tracker side: nothing rests in a derived/marker
// stage as a decision point, so the tracker's needs-human machinery never
// names one as the waited-on party. The derived set is closed —
// 030-pr-in-progress, 040-covered-by-pr, 060-reviewed, 095-pre-merge-soak,
// 100-merge-queue (docs/rfc-25721-consistent-issue-to-merge-ladder.md) —
// and the dashboard renders those rows as progress (the JS motion buckets
// pin that side; stage_tracker_motion_bucket.test.js), never as an ask.

// derivedStageNumbers is the RFC's closed derived set by stage number,
// kept beside the stagelabels pin test of the same name.
var derivedStageNumbers = []int{
	stagelabels.PRInProgress.Number(),
	stagelabels.CoveredByPR.Number(),
	stagelabels.Reviewed.Number(),
	stagelabels.PreMergeSoak.Number(),
	stagelabels.MergeQueue.Number(),
}

// TestTrackerNeedsHumanStagesExcludeDerived pins the stage sets behind the
// tracker's "Needs human" chip: no derived stage may appear in them, so a
// row at 030/040/060/095/100 can never count as waiting on a person by its
// stage alone.
func TestTrackerNeedsHumanStagesExcludeDerived(t *testing.T) {
	for _, set := range [][]int{stageTrackerNeedsHumanStages, stageTrackerNeedsHumanAuthorStages} {
		for _, n := range set {
			if slices.Contains(derivedStageNumbers, n) {
				t.Errorf("needs-human stage set contains derived stage %d; a derived label is progress, never an ask", n)
			}
		}
	}
}

// TestTrackerNeedsHumanFalseOnDerivedStages walks the one rule the payload's
// per-item flag reads (stageTrackerNeedsHuman) over a bare row at each
// derived stage: with no modifier, gate or ownership decision of its own,
// the row must not read as needing a human.
func TestTrackerNeedsHumanFalseOnDerivedStages(t *testing.T) {
	for _, n := range derivedStageNumbers {
		for _, kind := range []string{"pr", "issue"} {
			it := StageTrackerItem{Kind: kind, Stage: n}
			if stageTrackerNeedsHuman(it) {
				t.Errorf("a %s row at stage %d reads as needing a human; a derived stage waits on its underlying owner", kind, n)
			}
		}
	}
}
