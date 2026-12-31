package stageengine

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// parkOutranksChanges are the parks that also stop work on the head: a
// person's own hold, and a hold on the person behind the pull request.
// Nobody is sent to fix one until it is lifted.
var parkOutranksChanges = map[string]bool{
	"label:needs-human": true, "exempt-label": true,
	"self-authorization-hold-released":     true,
	contributorLaneReasonReporterTrustHold: true,
}

// changesBeforePark is the fixing opinion for a head a lane would park on a
// person while changes are asked for on it (hivecommons/hive#28794,
// hivecommons/hive#29211). The fix comes first: the next commit is reviewed
// again and the lane asks its question then. A trusted person's change request
// answers any park. A review's goes ahead of a question about what the pull
// request changes (stageNeedsHumanReasons), never of a hold or a linked issue.
func changesBeforePark(o stageObservation) (stageVerdict, bool) {
	if v, ok := HumanChangeRequestStage(o); ok {
		return v, true
	}
	if !stageNeedsHumanReasons[o.Reason] || parkOutranksChanges[o.Reason] || len(stagelabels.Holds(o.Labels)) > 0 {
		return stageVerdict{}, false
	}
	if v, ok := VerifiedChangesRequestedStage(o); ok {
		return v, true
	}
	if verdictBlocksHead(o) && strings.EqualFold(strings.TrimSpace(o.Detail.Verdict.Verdict), "changes_requested") {
		return stageVerdict{Stage: FixingStage(o), Rank: stageRankOwned, Reason: stagelabels.LaneReasonChangesRequested}, true
	}
	return stageVerdict{}, false
}
