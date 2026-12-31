package dashboard

import (
	"testing"
	"time"
)

// TestMergedLedgerAverage: the average beside the last hour's rate covers 24
// hours, or the hours recorded so far, and is never extrapolated.
func TestMergedLedgerAverage(t *testing.T) {
	summary := func(ago ...time.Duration) StageTrackerMergedSummary {
		l := newMergedLedger("")
		for i, d := range ago {
			l.Record(mergedEntry("acme/api", i+1, mergedTestNow.Add(-d)), mergedTestNow)
		}
		return l.Summary(mergedTestNow, time.UTC)
	}
	for _, tc := range []struct {
		name  string
		ago   []time.Duration
		hours int
		want  float64
	}{
		{"a full day", []time.Duration{time.Minute, 2 * time.Hour, 23 * time.Hour, 24*time.Hour + time.Minute}, 24, 3.0 / 24},
		{"a young hive uses the hours it has", []time.Duration{time.Minute, time.Hour, 3*time.Hour + time.Minute}, 4, 3.0 / 4},
		{"one merge five minutes ago is one an hour, not twelve", []time.Duration{5 * time.Minute}, 1, 1},
		{"a quiet day after busy ones", []time.Duration{72 * time.Hour}, 24, 0},
	} {
		sum := summary(tc.ago...)
		if sum.AveragePerHour == nil || *sum.AveragePerHour != tc.want || sum.AverageHours != tc.hours {
			t.Errorf("%s: average = %v over %d h, want %v over %d h", tc.name, sum.AveragePerHour, sum.AverageHours, tc.want, tc.hours)
		}
	}
	if sum := summary(); sum.AveragePerHour != nil || sum.AverageHours != 0 {
		t.Errorf("nothing merged yet: average = %v over %d h, want none", sum.AveragePerHour, sum.AverageHours)
	}
	if got := mergedLedgerAverageWindow(nil, 7, mergedTestNow); got != mergedLedgerAverageHours {
		t.Errorf("a ledger whose entries aged out covers %d h, want %d", got, mergedLedgerAverageHours)
	}
}
