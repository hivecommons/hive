package dashboard

import "fmt"

// prModelNearlyAllShare is the contributor share from which the short reason
// says "nearly all" instead of a percentage that would round to 100%.
const prModelNearlyAllShare = 0.99

// prModelVerdictShort is the row's reason as one short line, shown on the row
// after its verdict ("Good: ..."). VerdictWhy.Text and Data keep the full
// explanation for the tooltip, screen readers and MCP.
func prModelVerdictShort(r governorPRModelSummaryRow, w governorPRModelVerdictWhy) string {
	from := "all its PRs come from one person"
	if w.Contributors > 1 {
		from = prModelSummaryPct(w.TopContributorShare) + " of its PRs come from one person"
		if w.TopContributorShare >= prModelNearlyAllShare {
			from = "nearly all its PRs come from one person"
		}
	}
	switch w.Code {
	case prModelWhyGood:
		// The First pass arrow compares that one rate; the verdict compares
		// the whole score, so a Good row can point down.
		if b := r.BaselineFirstPassInterval; r.FirstPassRate != nil && len(b) == 2 && *r.FirstPassRate < b[0] {
			return "clearly better than the baseline overall, though its first-try rate is below it."
		}
		return "clearly better than the baseline, even on a cautious estimate."
	case prModelWhyMixedConcentrated:
		return "its numbers alone would be Good, but " + from + "."
	case prModelWhyMixedOverlap:
		if len(w.Codes) > 1 {
			return "not clearly better than the baseline yet, and " + from + "."
		}
		return "not clearly better or worse than the baseline yet."
	case prModelWhyPoor:
		return "clearly worse than the baseline, even on a generous estimate."
	case prModelWhyBaselineUnavailable:
		return "the hive's baseline is unavailable this window, so there is nothing to compare it with."
	}
	switch {
	case r.ProbableDuplicateOf != "":
		return fmt.Sprintf("this looks like a misspelling of %s.", r.ProbableDuplicateOf)
	case w.MinMergedPRs > 0:
		return fmt.Sprintf("%s of the %d needed.", prModelSummaryPlural(w.MergedPRs, "merged PR", "merged PRs"), w.MinMergedPRs)
	case w.MinRuns > 0:
		return fmt.Sprintf("%s of the %d needed.", prModelSummaryPlural(w.Runs, "run", "runs"), w.MinRuns)
	}
	return "no model was recorded on these PRs."
}
