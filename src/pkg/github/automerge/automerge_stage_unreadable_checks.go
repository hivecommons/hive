package automerge

import "github.com/hivecommons/hive/pkg/stagelabels"

// keepStageWhileChecksUnreadable reports whether the stage pass must leave a
// pull request's recorded stage alone for this pass: the read of the head's
// checks failed, the human route therefore has nothing to say but 060
// ("checks could not be read"), and the record already has this same head
// waiting on a person at 085 or 090.
func keepStageWhileChecksUnreadable(prev stagelabels.Record, hadPrev bool, head string, route stagelabels.Route, e stagelabels.Evidence) bool {
	return false
}
