package stageengine

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The 085 hand-off of another bot's PR held only by failed checks the base
// does not require (stagelabels.LaneReasonBotAuthorOptionalRedPrefix). The
// stage pass decides it (automerge's botAuthorOptionalRed reads the author,
// the required set and the prior record) and records the reason in
// PRPassFacts.BotAuthorOptionalRed; these pure checks on the human route's
// evidence and the prior record are what both the pass and passDecision
// require, so the adapter and the pass cannot disagree on when it applies.

// BotAuthorOptionalRedKeep reports whether the prior record is this
// hand-off on head: stage 085 with a LaneReasonBotAuthorOptionalRedPrefix
// reason, recorded for the same head. Such a park is kept while nothing
// positive says it is over (keep mode).
func BotAuthorOptionalRedKeep(prev stagelabels.Record, hadPrev bool, head string) bool {
	head = strings.TrimSpace(head)
	if !hadPrev || prev.Stage != stagelabels.NeedsDecision || head == "" || !strings.EqualFold(strings.TrimSpace(prev.ActivityHead), head) {
		return false
	}
	_, ok := stagelabels.ParseBotAuthorOptionalRed(prev.Reason)
	return ok
}

// BotAuthorOptionalRedEvidence reports whether the human route's evidence
// allows the hand-off: only a person merges the head (the lane refused it
// with human-merge-required, or a manual-merge lane rule holds it that no
// approval releases), and nothing else is asking a person or the author
// something. A gate (hold, blocked, sentinel), a conflict, a refused merge,
// a fork guard, a reviewer's changes_requested or requires_human verdict, a
// decision question and a person's change request each keep their own
// route. A fence or path hold a trusted merger's approval releases is not
// a person's merge: after that approval the lane merges past a red
// optional check itself.
//
// To hand off (keep false) the checks must have been read with no required
// check missing. To keep a park on its head (keep true) a failed read is no
// reason to leave; only positive evidence is: a green head, a required
// check reported missing, or any of the above.
func BotAuthorOptionalRedEvidence(e stagelabels.Evidence, keep bool) bool {
	if len(stagelabels.GateReasons(e)) > 0 || e.ApprovalReleasesFence || e.ApprovalReleasesPathHold {
		return false
	}
	if e.Checks.Known {
		if len(e.Checks.Missing) > 0 || (len(e.Checks.Red) == 0 && e.Checks.Pending == 0) {
			return false
		}
	} else if !keep {
		return false
	}
	base, _ := stagelabels.HumanApprovedReason(e.LaneReason)
	if !e.ManualMerge && strings.TrimSpace(base) != prstage.AutoMergeReasonHumanMergeRequired {
		return false
	}
	if e.Conflict || e.HeadDirty || e.MergeRefused || len(e.ForkGuard) > 0 {
		return false
	}
	switch e.Verdict {
	case stagelabels.VerdictChangesRequested, stagelabels.VerdictRequiresHuman:
		return false
	}
	return strings.TrimSpace(e.HumanChangeRequester) == "" && strings.TrimSpace(e.DecisionQuestion) == ""
}

// BotAuthorOptionalRedApplies reports whether verdict, the stage the human
// route chose for obs, is one the hand-off may replace: the author's fixing
// stage for the red check, or 050/060 while the checks re-run (or could not
// be read) on a head already handed off. A DCO or sign-off reason the pass
// set after the route is the author's own case, and e must pass
// BotAuthorOptionalRedEvidence for the same keep.
func BotAuthorOptionalRedApplies(verdict stageVerdict, obs stageObservation, e *stagelabels.Evidence, keep bool) bool {
	if verdict.Terminal || e == nil || !BotAuthorOptionalRedEvidence(*e, keep) {
		return false
	}
	switch obs.Reason {
	case stagelabels.LaneReasonDCOMissing, stagelabels.LaneReasonHiveSignoffAttribution:
		return false
	}
	return verdict.Stage == FixingStage(obs) || verdict.Stage == stagelabels.ReviewPending || verdict.Stage == stagelabels.Reviewed
}
