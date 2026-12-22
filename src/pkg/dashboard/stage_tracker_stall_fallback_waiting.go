package dashboard

import (
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
)

// stallFallbackAlreadyAsksPerson reports a tracker row the needs-human stall
// fallback must leave alone because it already asks a person: it carries
// needs-human, or the tracker has it waiting on the operator or a maintainer
// (WaitingOnYou, set by stageTrackerWaitingOnHuman in buildStageTracker). A
// row returned to its contributor waits on the author, so the escalation
// still tells someone new there. The fallback exists so an unmapped reason
// never loops silently; a row in Waiting on you is not silent, and labelling
// it only adds a label a person must remove (hivecommons/hive#25793,
// 32 PRs on knuckle within an hour of #25748).
func stallFallbackAlreadyAsksPerson(it StageTrackerItem) bool {
	if escalation.HasNeedsHumanLabel(it.Labels) {
		return true
	}
	if !it.WaitingOnYou {
		return false
	}
	switch it.WaitKind {
	case waitKindReturned, waitKindReturnedOffline:
		return false
	}
	return true
}

// stallFallbackWaitsOnActiveCI: stub, replaced by the fix.
func stallFallbackWaitsOnActiveCI(it StageTrackerItem, reason string, now time.Time) bool {
	return false
}
