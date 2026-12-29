package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stallfallback"
)

// laneReworkReviewLead opens the ask for a head the reviewers sent back. One
// blocking perspective puts the row on offer before the review is posted.
const laneReworkReviewLead = "the hive's reviewers requested changes on this head (their review may not be posted on the pull request yet)"

// A failed check opens the ask with one of these two: the first is followed by
// the names of the checks, the second stands alone when no name is known.
const (
	laneReworkChecksLead = "failing checks: "
	laneReworkCheckAsk   = "a check on this head is failing: read its log and fix the cause"
)

const laneReworkConflictAsk = "the branch conflicts with its base: merge the base in and resolve the conflicts"

// laneReworkAsk names what a worker must repair on the row's current head, or
// "" when the row shows no defect. It reads the same defects the lane offered
// the row for (stageTrackerReworkDefects).
func laneReworkAsk(it StageTrackerItem) string {
	d := stageTrackerReworkDefects(it)
	var asks []string
	if d.CheckFailing {
		ask := laneReworkCheckAsk
		if names := stageTrackerFixingChecks(it); len(names) > 0 {
			ask = laneReworkChecksLead + strings.Join(names, ", ")
		}
		asks = append(asks, ask)
	}
	if d.ChangesRequested {
		asks = append(asks, laneReworkReviewLead)
		if a := it.ReviewActivity; stageTrackerReadOnHead(a, it.Head) {
			for _, p := range a.Perspectives {
				if p.Summary == "" || (p.Verdict != "changes_requested" && p.Verdict != "reject") {
					continue
				}
				asks = append(asks, "review finding ("+p.Name+"): "+fixingLaneSafeText(p.Summary, fixingTextMaxReviewSummary))
			}
		}
	}
	if d.Conflicting {
		asks = append(asks, laneReworkConflictAsk)
	}
	return strings.Join(asks, "; ")
}

// laneReworkReasonIsWait reports a recorded stage reason that names something
// the pull request waits for (CI, a review, the merge lane), never a worker's
// job.
func laneReworkReasonIsWait(reason string) bool {
	reason = strings.ToLower(strings.TrimSpace(reason))
	return stageengine.ClassifyCIReason(reason) == stageengine.CIReasonPending ||
		strings.HasPrefix(reason, "review-gate:") || reason == "contributor-lane:no-verdict" ||
		stallfallback.IsWaitReason(reason)
}
