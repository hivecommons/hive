package automerge

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/stallfallback"
)

// TestMergeLaneWaitReasonsExemptFromStallFallback pins the merge lane's
// wait reasons to the stall fallback's exemption list (hivecommons/hive#26422).
// pkg/stallfallback mirrors these constants as string literals so it does not
// depend on this package; if either constant is renamed, the exemption would
// silently stop matching and approved PRs waiting on a release or a
// base-refresh slot would be parked for a person again. This test uses the
// constants themselves, so a rename fails here.
func TestMergeLaneWaitReasonsExemptFromStallFallback(t *testing.T) {
	start := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	head := "03c80f820314337aebc5ec684e3cf041fb76f3aa"
	for _, reason := range []string{releaseInProgressStatusContext, basePreparationSlotsInUse} {
		history := []stagelabels.Hop{
			{From: stagelabels.None, Stage: stagelabels.ReviewPending, Reason: reason, Head: head, At: start},
			{From: stagelabels.ReviewPending, Stage: stagelabels.AwaitingMergeAdmission, Reason: reason, Head: head, At: start.Add(10 * time.Minute)},
			{From: stagelabels.AwaitingMergeAdmission, Stage: stagelabels.ReviewPending, Reason: reason, Head: head, At: start.Add(20 * time.Minute)},
			{From: stagelabels.ReviewPending, Stage: stagelabels.AwaitingMergeAdmission, Reason: reason, Head: head, At: start.Add(30 * time.Minute)},
		}
		s := stallfallback.Assess(history, reason, head)
		if s.Cycles < s.Budget {
			t.Fatalf("%s: Cycles = %d < Budget = %d; the history must spend the budget for this test to mean anything", reason, s.Cycles, s.Budget)
		}
		if s.Spent {
			t.Fatalf("%s: stall fallback treats the merge lane's wait as a stall; update waitReasons in pkg/stallfallback to match this constant", reason)
		}
	}
}
