package dashboard

import "github.com/hivecommons/hive/pkg/modelfamily"

// Probable-duplicate model rows (hivecommons/hive#24041).
//
// Canonical folds the spellings that can be proved to name one model
// (case, provider prefix, trailing full stop, quantization suffix). A
// spelling that merely dropped a parameter-count segment — "ornith-1.5-35b"
// for "ornith-1.5-35b-a3b" — cannot be folded safely, because the dropped
// segment may be architecture. Such a row is named a probable duplicate
// of the stronger row instead of ranking as its own model: its counts stay
// separate (nothing is merged on a guess) but it leaves the ranked list.
//
// A parent must carry strictly more evidence than the child (merged PRs,
// then runs), so two rows of equal weight never demote each other, and
// the choice among parents is deterministic: strongest evidence, then the
// lexicographically smallest model id.

type probableDuplicateEvidence struct {
	merged int
	runs   int
}

func (e probableDuplicateEvidence) strongerThan(o probableDuplicateEvidence) bool {
	return e.merged > o.merged || (e.merged == o.merged && e.runs > o.runs)
}

// probableDuplicateParentOf returns the model id of evidence that model is
// probably a dropped-segment spelling of, or "" when there is none.
func probableDuplicateParentOf(model string, evidence map[string]probableDuplicateEvidence) string {
	child, ok := evidence[model]
	if !ok || model == modelfamily.Unknown {
		return ""
	}
	best := ""
	var bestEvidence probableDuplicateEvidence
	for parent, ev := range evidence {
		if parent == model || !ev.strongerThan(child) {
			continue
		}
		if !modelfamily.ProbableDuplicateOf(model, parent) {
			continue
		}
		if best == "" || ev.strongerThan(bestEvidence) ||
			(ev == bestEvidence && parent < best) {
			best, bestEvidence = parent, ev
		}
	}
	return best
}

// annotateProbableDuplicates flags every row that is probably a
// dropped-segment spelling of a stronger row in the same result, setting
// its ProbableDuplicateOf field. It returns the flagged rows so ranking
// callers can keep them out of the ranked list.
func annotateProbableDuplicates(rows []*contributeEffectiveModelRow) map[*contributeEffectiveModelRow]bool {
	evidence := make(map[string]probableDuplicateEvidence, len(rows))
	for _, row := range rows {
		ev := evidence[row.Model]
		ev.merged += row.MergedPRs
		ev.runs += row.RunCount
		evidence[row.Model] = ev
	}
	flagged := map[*contributeEffectiveModelRow]bool{}
	for _, row := range rows {
		if parent := probableDuplicateParentOf(row.Model, evidence); parent != "" {
			row.ProbableDuplicateOf = parent
			flagged[row] = true
		}
	}
	return flagged
}
