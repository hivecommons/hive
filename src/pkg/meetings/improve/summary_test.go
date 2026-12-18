package improve

import (
	"testing"
	"time"
)

func TestServiceSummaryEmpty(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	svc, _ := newTestService(t, &now)
	s := svc.Summary()
	if s.Open != 0 || s.Filed != 0 || s.Resolved != 0 || s.Deltas != nil || s.Themes != nil {
		t.Fatalf("empty summary: %+v", s)
	}
}

func TestServiceSummaryCounts(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	svc, _ := newTestService(t, &now)
	addSignals(svc.store, now.Add(-time.Hour), "where is the release schedule", 2)
	closed := now.Add(-time.Hour)
	svc.store.AddFiled(Filed{Ref: Ref{Repo: "o/r", Number: 1}, Theme: "deploy operator", FiledAt: now.Add(-48 * time.Hour)})
	for i := 0; i < MaxSummaryDeltas+1; i++ {
		svc.store.AddFiled(Filed{
			Ref: Ref{Repo: "o/r", Number: 10 + i}, Theme: "meeting retention", FiledAt: now.Add(-72 * time.Hour), ClosedAt: &closed,
			Measurement: &Measurement{MeasuredAt: now.Add(-time.Duration(i) * time.Hour), RateBefore: 0.5, RateAfter: 0.25, DeltaPts: -25},
		})
	}
	s := svc.Summary()
	if s.Open != 1 || s.Filed != 1 || s.Resolved != MaxSummaryDeltas+1 {
		t.Fatalf("counts: %+v", s)
	}
	if len(s.Deltas) != MaxSummaryDeltas || !s.Deltas[0].MeasuredAt.Equal(now) || s.Deltas[0].DeltaPts != -25 {
		t.Fatalf("deltas should be newest first and bounded: %+v", s.Deltas)
	}
	if len(s.Themes) != 3 || s.Themes[0] != "deploy operator" || s.Themes[1] != "meeting retention" {
		t.Fatalf("themes should be deduped and sorted: %+v", s.Themes)
	}
}
