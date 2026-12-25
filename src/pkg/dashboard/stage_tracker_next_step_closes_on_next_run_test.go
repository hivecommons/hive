package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// An issue its own workflow closes after the next passing run waits on that
// run, not on a person: the Overview card files it under "Waiting on another
// item", and the Activity Monitor must not ask anybody about it. Stage 5 is
// the row after the stage pass placed it, stage 0 the row before.
func TestNextStepClosesOnNextRunAsksNobody(t *testing.T) {
	for _, stage := range []int{5, 0} {
		it := nextStepIssue(func(it *StageTrackerItem) {
			it.Stage = stage
			it.Bucket, it.BucketReason = github.ClosesOnNextRunBucket, github.ClosesOnNextRunReason
			it.Reason = "outside the pipeline: " + github.ClosesOnNextRunBucket
			it.Labels = []string{"approved-direction", "hive/partially-addressed", "hive/verified-open"}
		})
		row := consistencyApply(it).Items[0]
		if row.Simple.NeedsDecision || row.WaitingOnYou || row.DecisionNeeded != nil {
			t.Errorf("stage %d: needs_decision=%v, waiting_on_you=%v, decision offered=%v, want all false",
				stage, row.Simple.NeedsDecision, row.WaitingOnYou, row.DecisionNeeded != nil)
		}
	}
}
