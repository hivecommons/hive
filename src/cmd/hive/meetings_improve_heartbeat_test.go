package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/improve"
)

func TestImproveHeartbeatSummary(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("x", 2*3600))
	got := improveHeartbeatSummary(improve.Summary{
		Open: 1, Filed: 2, Resolved: 3, Themes: []string{"deploy operator"},
		Deltas: []improve.SummaryDelta{
			{Theme: "deploy operator", MeasuredAt: at, RateBefore: 0.5, RateAfter: 0.25, DeltaPts: -25},
			{Theme: "unmeasured"},
		},
	})
	if got.Open != 1 || got.Filed != 2 || got.Resolved != 3 || len(got.Themes) != 1 || len(got.Deltas) != 2 {
		t.Fatalf("summary = %+v", got)
	}
	if d := got.Deltas[0]; d.MeasuredAt != "2026-12-01T08:00:00Z" || d.DeltaPts != -25 || d.RateAfter != 0.25 {
		t.Fatalf("delta = %+v", d)
	}
	if got.Deltas[1].MeasuredAt != "" {
		t.Fatalf("a zero time is omitted: %+v", got.Deltas[1])
	}
	if empty := improveHeartbeatSummary(improve.Summary{}); empty == nil || empty.Deltas != nil || empty.Themes != nil {
		t.Fatalf("empty summary = %+v", empty)
	}
}
