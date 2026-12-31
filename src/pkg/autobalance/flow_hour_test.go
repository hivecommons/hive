package autobalance

import (
	"testing"
	"time"
)

// The Flow panel's hourly summary (hivecommons/hive#28750).
func TestSummarizeFlowHour(t *testing.T) {
	start := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	ninety, eightyFour := 90, 84
	base := func() FlowHour {
		return FlowHour{Start: start, Merged: 14, TargetMin: 20, TargetMax: 30, Average: 18.2, Open: &eightyFour, OpenHourAgo: &ninety,
			Limit: &FlowLimit{Stage: FlowLimitReview, Count: 21}}
	}
	for name, c := range map[string]struct {
		change func(*FlowHour)
		line   string
		under  bool
	}{
		"under target": {func(*FlowHour) {},
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting. Nothing changed.", true},
		"on target": {func(h *FlowHour) { h.Merged = 20 },
			"15:00 to 16:00 UTC: 20 merged, on target. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting. Nothing changed.", false},
		"over target": {func(h *FlowHour) { h.Merged = 31 },
			"15:00 to 16:00 UTC: 31 merged, over the target of 30. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting. Nothing changed.", false},
		"no target set": {func(h *FlowHour) { h.TargetMin, h.TargetMax = 0, 0 },
			"15:00 to 16:00 UTC: 14 merged. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting. Nothing changed.", false},
		"only an upper target": {func(h *FlowHour) { h.TargetMin, h.TargetMax = 0, 10; h.Merged = 4 },
			"15:00 to 16:00 UTC: 4 merged, on target. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting. Nothing changed.", false},
		"open rose, no limit": {func(h *FlowHour) { ninetyFive := 95; h.Open = &ninetyFive; h.Limit = nil },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 95 open, 5 more than an hour ago. Nothing changed.", true},
		"open the same, empty limit": {func(h *FlowHour) { h.Open = &ninety; h.Limit.Count = 0 },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 90 open, the same as an hour ago. Nothing changed.", true},
		"nothing read at the end of the hour": {func(h *FlowHour) { h.Open = nil },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. Limiting stage: review, 21 waiting. Nothing changed.", true},
		"nothing read an hour ago, production limits": {func(h *FlowHour) { h.OpenHourAgo = nil; h.Limit = &FlowLimit{Stage: FlowLimitProduction, Count: 2} },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open. Limiting stage: production, 2 ready. Nothing changed.", true},
		"ready-not-merging keeps the merge name": {func(h *FlowHour) { h.Limit = &FlowLimit{Stage: FlowLimitReadyNotMerging, Count: 5} },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: merging, 5 waiting. Nothing changed.", true},
		"workers out of work": {func(h *FlowHour) { h.Limit = &FlowLimit{Stage: FlowLimitProduction} },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: production, nothing ready. Nothing changed.", true},
		"a restart, a red base and the budget used up": {func(h *FlowHour) { h.Restarted, h.BaseRed, h.BudgetOut = true, true, true },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting." +
				" The hive restarted. The base branch was failing its checks. The forge request budget was used up. Nothing changed.", true},
		"the last hour of the day": {func(h *FlowHour) { h.Start = start.Add(8 * time.Hour); h.Merged = 20 },
			"23:00 to 00:00 UTC: 20 merged, on target. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting. Nothing changed.", false},
	} {
		t.Run(name, func(t *testing.T) {
			h := base()
			c.change(&h)
			if got := SummarizeFlowHour(h); got != c.line {
				t.Errorf("SummarizeFlowHour =\n%q\nwant\n%q", got, c.line)
			}
			if h.Under() != c.under {
				t.Errorf("Under() = %v, want %v", h.Under(), c.under)
			}
			if again := SummarizeFlowHour(h); again != SummarizeFlowHour(h) {
				t.Errorf("the same hour reads differently: %q", again)
			}
		})
	}
}

// A change to a producer's cadence or a flow target reads as one line, whoever
// made it, and the hour's entry ends with the hour's changes or says nothing
// changed (hivecommons/hive#28750).
func TestSummarizeFlowChange(t *testing.T) {
	for name, c := range map[string]struct {
		change FlowChange
		line   string
	}{
		"an owner's cadence change": {FlowChange{What: "quality", From: "3h", To: "4h", By: FlowChangeByOwner},
			"quality from 3h to 4h, by the owner"},
		"a suggestion the owner applied": {FlowChange{What: "scanner", From: "15m", To: "1h", By: FlowChangeByHive},
			"scanner from 15m to 1h, by the hive"},
		"drain mode pausing a producer": {FlowChange{What: "scanner", From: "1h", To: "pause", By: FlowChangeByDrain},
			"scanner from 1h to pause, by drain mode"},
		"a target set where none was": {FlowChange{What: "minimum merges per hour", To: "20", By: FlowChangeByOwner},
			"minimum merges per hour from none to 20, by the owner"},
		"a target unset": {FlowChange{What: "maximum in work", From: "12", By: FlowChangeByOwner},
			"maximum in work from 12 to none, by the owner"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := SummarizeFlowChange(c.change); got != c.line {
				t.Errorf("SummarizeFlowChange = %q, want %q", got, c.line)
			}
		})
	}
}

func TestSummarizeFlowHourChanges(t *testing.T) {
	start := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	changes := []FlowChange{
		{What: "quality", From: "3h", To: "4h", By: FlowChangeByOwner},
		{What: "scanner", From: "15m", To: "1h", By: FlowChangeByHive, Line: "scanner from 15m to 1h, by the hive"},
	}
	h := FlowHour{Start: start, Merged: 14, Changes: changes}
	want := "15:00 to 16:00 UTC: 14 merged. Average 0.0 per hour. Changed: quality from 3h to 4h, by the owner; scanner from 15m to 1h, by the hive."
	if got := SummarizeFlowHour(h); got != want {
		t.Errorf("SummarizeFlowHour =\n%q\nwant\n%q", got, want)
	}
}
