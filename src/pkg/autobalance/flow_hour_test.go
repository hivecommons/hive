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
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting.", true},
		"on target": {func(h *FlowHour) { h.Merged = 20 },
			"15:00 to 16:00 UTC: 20 merged, on target. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting.", false},
		"over target": {func(h *FlowHour) { h.Merged = 31 },
			"15:00 to 16:00 UTC: 31 merged, over the target of 30. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting.", false},
		"no target set": {func(h *FlowHour) { h.TargetMin, h.TargetMax = 0, 0 },
			"15:00 to 16:00 UTC: 14 merged. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting.", false},
		"only an upper target": {func(h *FlowHour) { h.TargetMin, h.TargetMax = 0, 10; h.Merged = 4 },
			"15:00 to 16:00 UTC: 4 merged, on target. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting.", false},
		"open rose, no limit": {func(h *FlowHour) { ninetyFive := 95; h.Open = &ninetyFive; h.Limit = nil },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 95 open, 5 more than an hour ago.", true},
		"open the same, empty limit": {func(h *FlowHour) { h.Open = &ninety; h.Limit.Count = 0 },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 90 open, the same as an hour ago.", true},
		"nothing read at the end of the hour": {func(h *FlowHour) { h.Open = nil },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. Limiting stage: review, 21 waiting.", true},
		"nothing read an hour ago, production limits": {func(h *FlowHour) { h.OpenHourAgo = nil; h.Limit = &FlowLimit{Stage: FlowLimitProduction, Count: 2} },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open. Limiting stage: production, 2 ready.", true},
		"ready-not-merging keeps the merge name": {func(h *FlowHour) { h.Limit = &FlowLimit{Stage: FlowLimitReadyNotMerging, Count: 5} },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: merging, 5 waiting.", true},
		"workers out of work": {func(h *FlowHour) { h.Limit = &FlowLimit{Stage: FlowLimitProduction} },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: production, nothing ready.", true},
		"a restart, a red base and the budget used up": {func(h *FlowHour) { h.Restarted, h.BaseRed, h.BudgetOut = true, true, true },
			"15:00 to 16:00 UTC: 14 merged, under the target of 20. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting." +
				" The hive restarted. The base branch was failing its checks. The forge request budget was used up.", true},
		"the last hour of the day": {func(h *FlowHour) { h.Start = start.Add(8 * time.Hour); h.Merged = 20 },
			"23:00 to 00:00 UTC: 20 merged, on target. Average 18.2 per hour. 84 open, 6 fewer than an hour ago. Limiting stage: review, 21 waiting.", false},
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
