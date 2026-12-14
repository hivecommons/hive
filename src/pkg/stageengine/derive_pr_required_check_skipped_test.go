package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// projectbluefin/utah#1836 (hivecommons/hive#22898): a fork PR's required
// check `build_main / Check all testing builds successful` never reports
// because its producing job was skipped on the fork head. The lane names it
// required-check-skipped:<ctx>, and that parks the PR at 085 for a person,
// never at 060 waiting on CI.
func TestClassifyStageRequiredCheckSkippedParksForPerson(t *testing.T) {
	const check = "build_main / Check all testing builds successful"
	reason := prstage.RequiredCheckSkippedPrefix + check
	for _, lane := range []string{stageLaneContributor, stageLaneTrusted} {
		t.Run(lane, func(t *testing.T) {
			got := ClassifyStage(stageObservation{Lane: lane, HeadSHA: "078b5b8c", Reason: reason, AuthorKind: authorkind.Human})
			if got.Stage != stagelabels.NeedsDecision || got.Rank != stageRankOwned || !got.Human {
				t.Fatalf("ClassifyStage = %+v, want owned human %v", got, stagelabels.NeedsDecision)
			}
		})
	}
	if kind := ClassifyCIReason(reason); kind == CIReasonPending {
		t.Fatalf("ClassifyCIReason(%q) = pending; a skipped producer is not CI still on its way", reason)
	}
	// The bare missing reason keeps its old meaning: CI not reported yet.
	if kind := ClassifyCIReason("required-check-missing:" + check); kind != CIReasonPending {
		t.Fatalf("ClassifyCIReason(required-check-missing) = %v, want pending", kind)
	}
}
