package dashboard

import (
	"strconv"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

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

// stageTrackerYourTurnCount is how many decisions wait for a person: the
// length of the payload's one "Your turn" list. The filter button, the menu
// badge, the health line and the Flow card all show this number
// (hivecommons/hive#28903).
func stageTrackerYourTurnCount(resp *StageTrackerResponse) int {
	if resp.YourTurn != nil {
		return resp.YourTurn.Count
	}
	return resp.WaitingOnHuman.Count
}

// stageTrackerYourTurnRows is the rows, by index in items, the "Your turn"
// filter shows: a decision waits on the row itself, or on something drawn on
// it instead of on a row of its own (a pull request under its issue, a folded
// review note).
func stageTrackerYourTurnRows(items []StageTrackerItem) map[int]bool {
	key := func(kind, repo string, number int) string { return kind + "|" + repo + "#" + strconv.Itoa(number) }
	rows, notes := map[string]int{}, map[string]int{}
	out := map[int]bool{}
	for _, i := range stageTrackerRowIndices(items) {
		it := &items[i]
		rows[key(it.Kind, it.Repo, it.Number)] = i
		if stageTrackerIsReviewNoteRow(it) {
			notes[key("pr", it.Repo, it.ReviewNoteOf)] = i
		}
		if it.WaitingOnYou || (it.Simple != nil && it.Simple.NeedsDecision && !it.Simple.Checking) {
			out[i] = true
		}
	}
	under := map[string]string{}
	for i := range items {
		if it := &items[i]; it.Kind == "pr" && it.NestedUnder > 0 {
			under[key("pr", it.Repo, it.Number)] = key("issue", it.Repo, it.NestedUnder)
		}
	}
	for i := range items {
		it := &items[i]
		if !it.WaitingOnYou {
			continue
		}
		at := key(it.Kind, it.Repo, it.Number)
		if stageTrackerIsReviewNoteRow(it) {
			at = key("pr", it.Repo, it.ReviewNoteOf)
			if lead, ok := notes[at]; ok {
				out[lead] = true
				continue
			}
		}
		if row, ok := rows[at]; ok {
			out[row] = true
		} else if row, ok := rows[under[at]]; ok {
			out[row] = true
		}
	}
	return out
}

// stageTrackerCountHealth counts the health line and names, on every item, the
// group it is counted in, which is what the line's filters read. It runs after
// stageTrackerAlignWaiting, whose list is the line's "Your turn". countChecking
// is false while the board still shows what the hive had before it restarted:
// one notice speaks for those rows (stageTrackerSayRestart). It does nothing
// when decisions.one_rule.mode is off.
func stageTrackerCountHealth(resp *StageTrackerResponse, countChecking bool) {
	if resp.Health == nil {
		return
	}
	yourTurn := stageTrackerYourTurnRows(resp.Items)
	at := make(map[string]askpolicy.Outcome, len(resp.Items))
	key := func(kind, repo string, number int) string { return kind + "|" + repo + "#" + strconv.Itoa(number) }
	groupOf := make([]askpolicy.Row, len(resp.Items))
	for i := range resp.Items {
		it := &resp.Items[i]
		it.HealthGroup = askpolicy.GroupNone
		if it.Simple == nil {
			continue
		}
		row := askpolicy.Row{YourTurn: yourTurn[i] || it.WaitingOnYou, Checking: it.Simple.Checking && countChecking}
		if it.Simple.Outcome != nil {
			row.Outcome = it.Simple.Outcome.counted()
		}
		groupOf[i], it.HealthGroup = row, row.Group()
		at[key(it.Kind, it.Repo, it.Number)] = row.Outcome
	}
	var rows []askpolicy.Row
	for _, i := range stageTrackerRowIndices(resp.Items) {
		rows = append(rows, groupOf[i])
	}
	decisions := make([]askpolicy.Outcome, 0, len(resp.WaitingOnHuman.Items))
	for _, w := range resp.WaitingOnHuman.Items {
		decisions = append(decisions, at[key(w.Type, w.Repo, w.Number)])
	}
	failing, over := resp.Health.Failing, resp.Health.FailingOverHours
	health := askpolicy.Summarise(rows, decisions)
	health.NoteFailing(failing, time.Duration(over)*time.Hour)
	resp.Health = &health
}
