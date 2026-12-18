package dashboard

import "strconv"

// stageTrackerRowIndices returns, in item order, the indices of the items the
// Activity Monitor draws as rows in its default (unfiltered) view: the SPA's
// stageTrackerVisible(items, stageTrackerDefaultFilter()), whose length is the
// monitor's count pill (stageTrackerRowCount; owner: the canonical tracker
// count is rows, not items). An item is not a row when it is
//
//   - a standing meta issue (stageTrackerWaitStandingMeta: a bot Dependency
//     Dashboard or the Hive Advisory Report);
//   - a PR nested under a listed issue (NestedUnder names an issue row in the
//     same repo), drawn on that issue's row instead;
//   - a folded review note (ReviewNoteOf > 0) whose source PR is listed, or
//     that is not the lowest-numbered note of its group when the PR is not.
//
// /api/stage-tracker publishes the count as `rows` and the activity-detail
// widget lists these rows, so the payload, the widget and the monitor's
// header count one population (hivecommons/hive#23622).
func stageTrackerRowIndices(items []StageTrackerItem) []int {
	key := func(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }
	listed := make([]int, 0, len(items))
	issues := map[string]bool{}
	drawnPRs := map[string]bool{}
	for i := range items {
		it := &items[i]
		if stageTrackerWaitStandingMeta(*it) {
			continue
		}
		listed = append(listed, i)
		switch it.Kind {
		case "issue":
			issues[key(it.Repo, it.Number)] = true
		case "pr":
			drawnPRs[key(it.Repo, it.Number)] = true
		}
	}
	out := listed[:0]
	for _, i := range listed {
		it := &items[i]
		if it.Kind == "pr" && it.NestedUnder > 0 && issues[key(it.Repo, it.NestedUnder)] {
			continue
		}
		out = append(out, i)
	}
	lead := map[string]int{}
	for _, i := range out {
		it := &items[i]
		if !stageTrackerIsReviewNoteRow(it) {
			continue
		}
		k := key(it.Repo, it.ReviewNoteOf)
		if n, ok := lead[k]; !ok || it.Number < n {
			lead[k] = it.Number
		}
	}
	rows := out[:0]
	for _, i := range out {
		it := &items[i]
		if stageTrackerIsReviewNoteRow(it) {
			k := key(it.Repo, it.ReviewNoteOf)
			if drawnPRs[k] || lead[k] != it.Number {
				continue
			}
		}
		rows = append(rows, i)
	}
	return rows
}

// stageTrackerIsReviewNoteRow mirrors the SPA's stageTrackerIsReviewNote: an
// issue the monitor folds as a review note of its source PR.
func stageTrackerIsReviewNoteRow(it *StageTrackerItem) bool {
	return it != nil && it.Kind == "issue" && it.ReviewNoteOf > 0
}
