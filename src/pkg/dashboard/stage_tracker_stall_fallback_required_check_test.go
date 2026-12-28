package dashboard

import (
	"testing"
	"time"
)

// hivecommons/hive#27601: Danathar/exult#625 (2026-12-26). The stall
// fallback added needs-human for `required-check-pending:E2E (tools)` at
// 20:52:03Z while two required checks waited for a runner. Both had passed by
// 20:55:31Z.
func stallFallbackRequiredCheckItem(state string) (StageTrackerItem, time.Time) {
	now := time.Date(2026, 12, 26, 20, 52, 3, 0, time.UTC)
	newest := time.Date(2026, 12, 26, 20, 50, 21, 0, time.UTC)
	head := "5edc89ed4c5383ad9b3d7b995f4c1dccc8433aec"
	return StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 625, Head: head,
		CIActivity: &StageTrackerActivity{Head: head, State: state, Active: true, Since: &newest,
			ChecksTotal: 7, ChecksPassed: 5, ChecksPending: []string{"Unit tests (gcc)", "E2E (tools)"}}}, now
}

const stallFallbackRequiredCheckReason = humanNeedReasonCheckPendingPrefix + "E2E (tools)"

func TestStallFallbackWaitsOnANamedRequiredCheck(t *testing.T) {
	for _, state := range []string{"running", "queued"} {
		it, now := stallFallbackRequiredCheckItem(state)
		if !stallFallbackWaitsOnActiveCI(it, stallFallbackRequiredCheckReason, now) {
			t.Errorf("required check %s: stallFallbackWaitsOnActiveCI = false, want true", state)
		}
	}
}

// A named required check that is red, stuck, too old or on another head still
// reaches a person.
func TestStallFallbackStillEscalatesAStuckRequiredCheck(t *testing.T) {
	_, now := stallFallbackRequiredCheckItem("queued")
	old := now.Add(-trackerCheckStuckAfter() - time.Minute)
	cases := []struct {
		name string
		edit func(*StageTrackerItem)
	}{
		{"no CI activity", func(it *StageTrackerItem) { it.CIActivity = nil }},
		{"no head on the row", func(it *StageTrackerItem) { it.Head = "" }},
		{"activity for an older head", func(it *StageTrackerItem) { it.CIActivity.Head = "bd5994cc8b46ce4067990debd6f920bef1e27635" }},
		{"the check never reported", func(it *StageTrackerItem) { it.CIActivity.State, it.CIActivity.Active = "missing", false }},
		{"not active", func(it *StageTrackerItem) { it.CIActivity.Active = false }},
		{"a required check already red", func(it *StageTrackerItem) { it.CIActivity.ChecksFailed = 1 }},
		{"a check stuck", func(it *StageTrackerItem) { it.CIActivity.ChecksStuck = []string{"E2E (tools)"} }},
		{"no start time", func(it *StageTrackerItem) { it.CIActivity.Since = nil }},
		{"nothing moved for the stuck window", func(it *StageTrackerItem) { it.CIActivity.Since = &old }},
	}
	for _, c := range cases {
		it, _ := stallFallbackRequiredCheckItem("queued")
		c.edit(&it)
		if stallFallbackWaitsOnActiveCI(it, stallFallbackRequiredCheckReason, now) {
			t.Errorf("%s: stallFallbackWaitsOnActiveCI = true, want false", c.name)
		}
	}
}
