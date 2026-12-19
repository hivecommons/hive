package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// projectbluefin/utah#2110, #2111 and #2045 sat at 080 for days, listed as
// "Will merge on its own", while the merge step refused them on every pass:
// a skip no pass cures is a person's call (085), not a pending admission.
func TestClassifyStageParksMergeSkipsNoPassCures(t *testing.T) {
	approve := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}}
	for _, lane := range []string{stageLaneSelf, stageLaneTrusted, stageLaneContributor} {
		got := ClassifyStage(stageObservation{Lane: lane, HeadSHA: "sha", Reason: "person-pr-base", Detail: approve})
		if got.Stage != stagelabels.NeedsDecision || got.Rank != stageRankOwned || !got.Human {
			t.Fatalf("%s lane, person-pr-base: got %+v, want 085 owned human", lane, got)
		}
		rebase := ClassifyStage(stageObservation{Lane: lane, HeadSHA: "sha", Reason: "person-pr-base", Labels: []string{"needs-rebase"}, Detail: approve})
		if want := FixingStage(stageObservation{Lane: lane}); rebase.Stage != want {
			t.Fatalf("%s lane, person-pr-base with needs-rebase: got %+v, want stage %v", lane, rebase, want)
		}
		unreadable := ClassifyStage(stageObservation{Lane: lane, HeadSHA: "sha", Reason: "person-pr-base-unreadable", Detail: approve})
		if unreadable.Stage == stagelabels.NeedsDecision {
			t.Fatalf("%s lane: a failed base read parked at 085: %+v", lane, unreadable)
		}
	}
	for _, lane := range []string{stageLaneTrusted, stageLaneContributor} {
		got := ClassifyStage(stageObservation{Lane: lane, HeadSHA: "sha", Reason: "empty-diff", Detail: approve})
		if got.Stage != stagelabels.NeedsDecision || got.Rank != stageRankOwned || !got.Human {
			t.Fatalf("%s lane, empty-diff: got %+v, want 085 owned human", lane, got)
		}
	}
	// The hive closes its own empty PR by itself; no question meanwhile.
	if got := ClassifyStage(stageObservation{Lane: stageLaneSelf, HeadSHA: "sha", Reason: "empty-diff", Detail: approve}); got.Stage == stagelabels.NeedsDecision {
		t.Fatalf("self lane, empty-diff parked at 085: %+v", got)
	}
}
