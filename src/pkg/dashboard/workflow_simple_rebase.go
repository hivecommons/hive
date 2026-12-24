package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A pull request parked on a decision is offered to nobody, with one exception:
// a branch that conflicts with its base. Merging the base in does not answer the
// question, so the owner should not have to press a button to get it. The park
// stays, and the row still asks its question before and after.

// rebaseOnlyAsk is the whole job, put before the title because every worker,
// farm or relay, is shown the title.
const rebaseOnlyAsk = "Rebase only: merge the base in and resolve conflicts, change nothing else"

// rebaseOnlyTitle is the title a worker is given for such a pull request.
func rebaseOnlyTitle(title string) string {
	return strings.TrimSpace(rebaseOnlyAsk + ". " + title)
}

// simpleParked reports a pull request that waits on a person's decision.
func simpleParked(it StageTrackerItem) bool {
	return it.Stage == stagelabels.NeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsHuman) || slices.Contains(it.Modifiers, modNeedsDecision)
}

// simpleRebaseOnly reports a parked pull request a worker may bring up to date
// with its base: the hive's own or its owner's, conflicting now, and not parked
// because the conflict itself defeated the fixer. A merge train rebases its own
// members.
func (s *Server) simpleRebaseOnly(it StageTrackerItem) bool {
	return simpleParked(it) && simpleConflictsNow(it) && !strings.Contains(strings.ToLower(it.Reason), stagelabels.LaneReasonRebaseFailedTwice) &&
		it.AdoptedBy == 0 && it.MergeTrain == nil && (s.hiveAuthoredReworkItem(it) || s.authorOwnedReworkItem(it))
}

// simpleConflictsNow reads the conflict from the forge's answer and the label,
// not from the recorded stage reason, which can predate a rebase.
func simpleConflictsNow(it StageTrackerItem) bool {
	return it.ConflictsWithBase || slices.Contains(it.Modifiers, modNeedsRebase) || stageTrackerHasLabel(it.Labels, modNeedsRebase)
}
