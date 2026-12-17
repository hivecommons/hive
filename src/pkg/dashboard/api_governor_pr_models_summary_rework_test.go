package dashboard

import "testing"

// summaryEff is a model's run rollup: runs, task failures, nothing-to-ship
// runs, and rework runs whose push is known (pushed, pushed nothing).
func summaryEff(runs, failed, empty, reworkPushed, reworkNoPush int) governorPRModelEffectiveness {
	eff := governorPRModelEffectiveness{RunCount: runs, TaskFailedRuns: failed, NothingToShipRateN: runs}
	if runs > 0 {
		eff.NothingToShipRate = float64(empty) / float64(runs)
	}
	eff.ReworkRuns = reworkPushed + reworkNoPush
	eff.ReworkPushedRuns = reworkPushed
	eff.ReworkNoPushRuns = reworkNoPush
	return eff
}

// reworkZeroPool is the pool of #24701: 100 merged PRs (60 first pass), 50
// runs (2 failed, 3 nothing to ship) and one rework run whose push is known,
// which pushed nothing. small-model has 5 merged PRs, all first pass.
func reworkZeroPool(extra ...governorPRModelBucket) governorPRModelsResponse {
	return governorPRModelsResponse{Window: "7d", Buckets: append([]governorPRModelBucket{
		{Model: "big-model", Effectiveness: summaryEff(40, 1, 2, 0, 1), Configurations: []governorPRModelConfiguration{summaryConfig("solo", 95, 55, 20)}},
		{Model: "small-model", Effectiveness: summaryEff(10, 1, 1, 0, 0), Configurations: []governorPRModelConfiguration{summaryConfig("solo", 5, 5, 0)}},
	}, extra...)}
}

// One rework run that pushed nothing must not zero the baseline (#24701).
func TestPRModelSummaryOneReworkRunDoesNotZeroBaseline(t *testing.T) {
	got := buildGovernorPRModelsSummary(reworkZeroPool(), effectiveModelsSample{MinMergedPRs: 5})
	if got.Baseline <= 0 {
		t.Fatalf("baseline = %v, want above 0", got.Baseline)
	}
	if len(got.BaselineInterval) != 2 || got.BaselineInterval[0] <= 0 {
		t.Fatalf("baseline interval = %v, want a low bound above 0", got.BaselineInterval)
	}
	if got.BaselineUnavailable {
		t.Fatal("baseline reported unavailable")
	}
	want := governorPRModelSummaryBaselineCounts{Merged: 100, FirstPass: 60, Closed: 20, Runs: 50, Failed: 2, Empty: 3, ReworkKnown: 1, ReworkNoPush: 1, MinRateDenominator: prModelSummaryMinRateDenominator}
	if got.BaselineCounts != want {
		t.Fatalf("baseline counts = %+v, want %+v", got.BaselineCounts, want)
	}
}

// In that pool a model whose low bound is about 0.12 is not Good.
func TestPRModelSummarySmallRowIsNotGoodAgainstReworkPool(t *testing.T) {
	got := buildGovernorPRModelsSummary(reworkZeroPool(), effectiveModelsSample{MinMergedPRs: 5})
	r := summaryRow(t, got, "small-model", "solo")
	if len(r.ScoreInterval) != 2 || r.ScoreInterval[0] < 0.1 || r.ScoreInterval[0] > 0.14 {
		t.Fatalf("score interval = %v, want a low bound near 0.12", r.ScoreInterval)
	}
	if r.Verdict == prModelVerdictGood {
		t.Fatalf("verdict = Good (interval %v, baseline interval %v)", r.ScoreInterval, r.BaselineInterval)
	}
	if len(r.BaselineInterval) != 2 || r.BaselineInterval[0] <= r.ScoreInterval[0] {
		t.Fatalf("row baseline interval = %v, want a low bound above the row's %v", r.BaselineInterval, r.ScoreInterval)
	}
}

// A row whose whole interval is below a correctly computed baseline is Poor.
func TestPRModelSummaryPoorRowAgainstReworkPool(t *testing.T) {
	poor := governorPRModelBucket{Model: "poor-model", Effectiveness: summaryEff(20, 0, 0, 0, 0), Configurations: []governorPRModelConfiguration{summaryConfig("solo", 10, 1, 40)}}
	got := buildGovernorPRModelsSummary(reworkZeroPool(poor), effectiveModelsSample{MinMergedPRs: 5})
	r := summaryRow(t, got, "poor-model", "solo")
	if r.Verdict != prModelVerdictPoor {
		t.Fatalf("verdict = %s, want Poor (interval %v, baseline interval %v)", r.Verdict, r.ScoreInterval, r.BaselineInterval)
	}
}

// Once rework runs with a known push reach the minimum, the factor counts.
func TestPRModelSummaryReworkFactorAtMinimum(t *testing.T) {
	n := prModelSummaryMinRateDenominator
	below := prModelSummaryCounts{merged: 20, firstPass: 20, reworkKnown: n - 1, reworkNoPush: n - 1}
	at := prModelSummaryCounts{merged: 20, firstPass: 20, reworkKnown: n, reworkNoPush: n}
	bl, _, _ := below.interval()
	al, _, _ := at.interval()
	if bl <= 0 || al > 1e-9 {
		t.Fatalf("low bounds: below minimum %v (want > 0), at minimum %v (want 0)", bl, al)
	}
	if below.point() != 1 || at.point() > 1e-9 {
		t.Fatalf("points: below %v at %v", below.point(), at.point())
	}
}

// A baseline whose low bound is 0 is unavailable, and no row is Good
// against it.
func TestPRModelSummaryZeroBaselineIsUnavailable(t *testing.T) {
	n := prModelSummaryMinRateDenominator
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		{Model: "m", Effectiveness: summaryEff(0, 0, 0, 0, n), Configurations: []governorPRModelConfiguration{summaryConfig("solo", 20, 20, 0)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	if !got.BaselineUnavailable || len(got.BaselineInterval) != 2 || got.BaselineInterval[0] != 0 {
		t.Fatalf("baseline interval %v unavailable=%v, want low 0 and unavailable", got.BaselineInterval, got.BaselineUnavailable)
	}
	if got.Counts[prModelVerdictGood] != 0 {
		t.Fatalf("counts = %v, want no Good against a zero baseline", got.Counts)
	}
}
