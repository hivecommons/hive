package spoke

import (
	"encoding/json"
	"testing"
	"time"
)

func TestClankerMedian(t *testing.T) {
	cases := []struct {
		name string
		in   []float64
		want float64
	}{
		{"empty", nil, 0},
		{"one", []float64{7}, 7},
		{"odd unsorted", []float64{9, 1, 5}, 5},
		{"even is mean of middle pair", []float64{4, 1, 3, 2}, 2.5},
		{"duplicates", []float64{2, 2, 2, 8}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := append([]float64(nil), tc.in...)
			if got := ClankerMedian(tc.in); got != tc.want {
				t.Fatalf("ClankerMedian(%v) = %v, want %v", tc.in, got, tc.want)
			}
			for i := range in {
				if in[i] != tc.in[i] {
					t.Fatalf("Median reordered its input: %v", tc.in)
				}
			}
		})
	}
}

func TestSummarizeClankerMTTRCountsOnlyMergedAndSplitsWindows(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	old := now.Add(-60 * 24 * time.Hour)
	recent := now.Add(-2 * 24 * time.Hour)
	samples := []ClankerSample{
		{Outcome: ClankerOutcomeMerged, ResolvedAt: old, MTTR: 10 * time.Hour, ReworkTracked: true, ReworkCI: 2},
		{Outcome: ClankerOutcomeMerged, ResolvedAt: recent, MTTR: 2 * time.Hour, ReworkTracked: true, ReworkReview: 1},
		{Outcome: ClankerOutcomeMerged, ResolvedAt: recent, MTTR: 4 * time.Hour, ReworkTracked: true},
		// Closed / abandoned PRs are counted, never part of the median.
		{Outcome: ClankerOutcomeClosed, ResolvedAt: recent, MTTR: 1000 * time.Hour},
		// Backfilled: counts toward MTTR, not toward rework.
		{Outcome: ClankerOutcomeMerged, ResolvedAt: old, MTTR: 6 * time.Hour, ReworkTracked: false, ReworkCI: 9},
	}
	since := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	got := SummarizeClankerStats(samples, now, since)

	all := got.AllTime
	if all.N != 4 || all.MTTRMedianSeconds != int64((5*time.Hour).Seconds()) {
		t.Fatalf("all-time N=%d median=%d, want 4 and 5h", all.N, all.MTTRMedianSeconds)
	}
	if all.Closed != 1 {
		t.Fatalf("all-time closed = %d, want 1", all.Closed)
	}
	if all.ReworkN != 3 || all.ReworkCI != 2 || all.ReworkReview != 1 {
		t.Fatalf("all-time rework n=%d ci=%d review=%d, want 3/2/1", all.ReworkN, all.ReworkCI, all.ReworkReview)
	}
	if all.ReworkMedian != 1 || all.ReworkMean != 1 || all.ReworkCIMean != 0.67 || all.ReworkReviewMean != 0.33 {
		t.Fatalf("all-time rework median=%v mean=%v ci_mean=%v review_mean=%v", all.ReworkMedian, all.ReworkMean, all.ReworkCIMean, all.ReworkReviewMean)
	}
	if !all.LowSample || !all.ReworkLowSample {
		t.Fatal("n under 5 must carry the low-sample hint, not hide the value")
	}

	last := got.Last30d
	if last.N != 2 || last.MTTRMedianSeconds != int64((3*time.Hour).Seconds()) || last.Closed != 1 {
		t.Fatalf("30d N=%d median=%d closed=%d, want 2, 3h, 1", last.N, last.MTTRMedianSeconds, last.Closed)
	}
	if got.ReworkSince != "2026-11-30T00:00:00Z" {
		t.Fatalf("rework_since = %q", got.ReworkSince)
	}
}

func TestSummarizeClankerLowSampleClearsAtFive(t *testing.T) {
	now := time.Now()
	var samples []ClankerSample
	for i := 0; i < ClankerLowSampleN; i++ {
		samples = append(samples, ClankerSample{Outcome: ClankerOutcomeMerged, ResolvedAt: now, MTTR: time.Hour, ReworkTracked: true})
	}
	w := SummarizeClankerStats(samples, now, time.Time{}).AllTime
	if w.LowSample || w.ReworkLowSample {
		t.Fatalf("n=%d must not be low sample", ClankerLowSampleN)
	}
	if w.ReworkMedian != 0 || w.ReworkMean != 0 {
		t.Fatalf("zero reworks: median=%v mean=%v", w.ReworkMedian, w.ReworkMean)
	}
}

func TestMergeClankerStatsCombinesHives(t *testing.T) {
	a := ClankerStats{AllTime: ClankerStatsWindow{N: 3, MTTRMedianSeconds: 100, ReworkN: 3, ReworkMedian: 1, ReworkCI: 3, Closed: 1}, ReworkSince: "2026-12-01T00:00:00Z"}
	b := ClankerStats{AllTime: ClankerStatsWindow{N: 1, MTTRMedianSeconds: 500, ReworkN: 1, ReworkMedian: 3, ReworkReview: 3}, ReworkSince: "2026-11-30T00:00:00Z"}
	got := MergeClankerStats(a, b)
	w := got.AllTime
	if w.N != 4 || w.MTTRMedianSeconds != 200 || !w.Approximate {
		t.Fatalf("merged N=%d median=%d approx=%v, want 4, 200, true", w.N, w.MTTRMedianSeconds, w.Approximate)
	}
	if w.ReworkCI != 3 || w.ReworkReview != 3 || w.ReworkMean != 1.5 || w.ReworkMedian != 1.5 || w.Closed != 1 {
		t.Fatalf("merged rework = %+v", w)
	}
	if got.ReworkSince != "2026-11-30T00:00:00Z" {
		t.Fatalf("rework_since = %q, want the earliest", got.ReworkSince)
	}
	// One side empty: the other passes through exactly.
	only := MergeClankerStats(a, ClankerStats{})
	if only.AllTime.MTTRMedianSeconds != 100 || only.AllTime.Approximate {
		t.Fatalf("one-sided merge = %+v", only.AllTime)
	}
}

// TestStatsWireShape pins the JSON field names the dashboard, the spoke
// heartbeat and the hub page read.
func TestClankerStatsWireShape(t *testing.T) {
	data, err := json.Marshal(ClankerStats{AllTime: ClankerStatsWindow{N: 1}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, window := range []string{"all_time", "last_30d"} {
		for _, k := range []string{"n", "mttr_median_s", "low_sample", "rework_n", "rework_median", "rework_mean", "rework_ci_mean", "rework_review_mean", "rework_ci", "rework_review", "rework_low_sample", "closed"} {
			if _, ok := m[window][k]; !ok {
				t.Errorf("%s.%s missing from %s", window, k, data)
			}
		}
	}
	if !(ClankerStats{}).Empty() || (ClankerStats{AllTime: ClankerStatsWindow{Closed: 1}}).Empty() {
		t.Error("Empty must be true only when nothing resolved")
	}
}
