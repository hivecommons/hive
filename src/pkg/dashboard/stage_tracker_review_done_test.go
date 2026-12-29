package dashboard

import (
	"strings"
	"testing"
)

// hivecommons/hive#28109: a row whose reviewers all approved said "Review ·
// 5/5" and "the review is not finished" until a merge lane reached it.
func TestAFinishedReviewSaysItPassedAndWhatComesNext(t *testing.T) {
	names := []string{"correctness", "security", "intent-alignment", "style", "docs-currency"}
	row := func(state string, done int, change func(*StageTrackerItem), verdicts ...string) StageTrackerItem {
		return rowPR(state, func(it *StageTrackerItem) {
			it.Stage = trackerNumberReviewPending
			a := it.ReviewActivity
			a.PerspectivesTotal, a.PerspectivesDone = len(names), done
			for i, v := range verdicts {
				a.Perspectives = append(a.Perspectives, StageTrackerPerspective{Name: names[i], Verdict: v})
			}
			if change != nil {
				change(it)
			}
		})
	}
	all := []string{"approve", "approve", "approve", "approve", "approve"}
	outside := func(it *StageTrackerItem) { it.hiveAuthored = false }
	for name, tc := range map[string]struct {
		it   StageTrackerItem
		fact string
		line string
	}{
		"the hive's own, as on 28057": {row("adjudicating", 5, nil, all...), simpleFactPassedMerging, "merges it when its turn comes"},
		"a trusted author, as on 28073": {row("adjudicating", 5, func(it *StageTrackerItem) {
			it.hiveAuthored, it.Labels = false, []string{"role/trusted"}
		}, all...), simpleFactPassedMerging, "merges it when its turn comes"},
		"the count was reset while a reviewer is asked for, as on pluk 788": {row("reviewing", 0, nil, all...), simpleFactPassedMerging, "every reviewer approved"},
		"nothing says the hive merges it":                                   {row("adjudicating", 5, outside, all...), simpleFactPassedNext, "looks at it next"},
		"a person merges it":                                                {row("adjudicating", 5, func(it *StageTrackerItem) { it.ManualMerge = true }, all...), simpleFactPassedNext, "looks at it next"},
		"one reviewer to go":                                                {row("reviewing", 4, nil, all[:4]...), "4/5", "the review is not finished"},
		"one wants changes":                                                 {row("adjudicating", 5, nil, "approve", "approve", "approve", "approve", reviewStateChangesRequested), "5/5", "asked for changes"},
	} {
		eachRuleMode(t, name, tc.it, func(s StageTrackerSimple) string {
			switch {
			case s.Stage != simpleStageReview || s.Fact != tc.fact:
				return "want Review · " + tc.fact
			case s.NeedsDecision:
				return "want no ask"
			case !strings.Contains(s.Outcome.Line, tc.line):
				return "want the hover to say " + tc.line
			}
			return ""
		})
	}
	// "Passed" needs checks known to be green.
	unknown := row("adjudicating", 5, nil, all...)
	if got := stageTrackerReviewDone(unknown, *unknown.ReviewActivity, nil); got != "" {
		t.Errorf("checks not known: %q, want the count kept", got)
	}
}
