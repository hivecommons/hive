package stageengine

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// ciRerunParkLifted keeps the same-head rule from holding a head at 085 for
// the CI re-run GitHub refused once its CI reads red. While the re-run is what
// the head waits for, every pass renews that park itself
// (PRPassFacts.CIRerunParked). A pass that does not renew it means the "nothing
// to change" report lifted or the re-runs were turned off: the red is a
// fixer's again.
func ciRerunParkLifted(parked string, obs stageObservation, verdict stageVerdict) bool {
	if parked != prstage.StageReasonUnauthorizedPrefix+prstage.UnauthorizedStepRerunCI || verdict.Stage == stagelabels.NeedsDecision {
		return false
	}
	return ClassifyCIReason(obs.Reason) == CIReasonRed
}

// CIRerunParkOwnsStage reports whether a spent or refused CI re-run
// (PRPassFacts.CIRerunParked) may park the pull request at 085. The rule is
// RecoveryUnauthorizedOwnsStage's, plus the merge gate's own hold on an
// optional run that did not finish: CI is all that holds the head, and no
// review gate, decision or other park stands.
func CIRerunParkOwnsStage(verdict stageVerdict, reason string, d stageDetail) bool {
	if RecoveryUnauthorizedOwnsStage(verdict, reason, d) {
		return true
	}
	if !strings.HasPrefix(reason, prstage.CIAwarenessReasonFailedRun+":") {
		return false
	}
	d = NormalizeStageDetail(d)
	return !verdict.Terminal && verdict.Stage != stagelabels.None && verdict.Stage != stagelabels.NeedsDecision &&
		!VerdictBlocks(d) && !VerdictNeedsHuman(d)
}
