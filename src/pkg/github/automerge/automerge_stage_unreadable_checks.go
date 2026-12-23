package automerge

import "github.com/hivecommons/hive/pkg/stagelabels"

// keepStageWhileChecksUnreadable reports whether the stage pass must leave a
// pull request's recorded stage alone for this pass: the read of the head's
// checks failed, the human route therefore has nothing to say but 060
// ("checks could not be read"), and the record already has this same head
// waiting on a person at 085 or 090. A failed read says nothing about the
// head, so it must not undo a stage a good read reached; the next good read
// decides. A new head, or a record at any other stage, is never kept.
func keepStageWhileChecksUnreadable(prev stagelabels.Record, hadPrev bool, head string, route stagelabels.Route, e stagelabels.Evidence) bool {
	if !hadPrev || e.Checks.Known || head == "" || prev.ActivityHead != head {
		return false
	}
	if prev.Stage != stagelabels.ReadyForHumanMerge && prev.Stage != stagelabels.NeedsDecision {
		return false
	}
	return route.Stage == stagelabels.Reviewed
}
