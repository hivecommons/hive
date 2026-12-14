package dashboard

import (
	"math"
	"strconv"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The weight formula (#22346): a record exactly one half-life old weighs
// half a fresh one, two half-lives a quarter, a future or unknown age 1.
func TestEffectiveRecencyWeightFormula(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	halfLife := 7 * 24 * time.Hour
	cases := []struct {
		name string
		at   time.Time
		want float64
	}{
		{"fresh", now, 1},
		{"one half-life", now.Add(-halfLife), 0.5},
		{"two half-lives", now.Add(-2 * halfLife), 0.25},
		{"half a half-life", now.Add(-halfLife / 2), 0.7071067811865476},
		{"future", now.Add(time.Hour), 1},
		{"unknown", time.Time{}, 1},
	}
	for _, tc := range cases {
		got := effectiveRecencyWeight(tc.at, now, halfLife)
		if d := got - tc.want; d > 1e-9 || d < -1e-9 {
			t.Errorf("%s: weight = %.6f, want %.6f", tc.name, got, tc.want)
		}
	}
	if got := effectiveRecencyWeight(now, now, 0); got != 1 {
		t.Errorf("weight with half-life off = %v, want 1", got)
	}
}

// recencyFixture is one model with a perfect first-pass record: two merged
// PRs merged 21 days ago (three half-lives at 7d) and two merged just now,
// plus four completed runs spread the same way. The PRs' Rework.FirstPass
// marks every merge a first pass, so only the weights move the score.
func recencyFixture(now time.Time) ([]ghpkg.PullRequest, []TaskRunRecord) {
	pr := func(n int, merged time.Time) ghpkg.PullRequest {
		return ghpkg.PullRequest{
			Repo: "org/repo", Number: n, URL: "https://github.com/org/repo/pull/" + strconv.Itoa(n),
			HiveAttributed: true, HiveModel: "recency-model", HiveBackend: "omp",
			CreatedAt: merged.Add(-time.Hour), MergedAt: merged, State: "closed",
			Rework: ghpkg.PRReworkStats{FirstPass: true},
		}
	}
	prs := []ghpkg.PullRequest{
		pr(1, now.Add(-21*24*time.Hour)),
		pr(2, now.Add(-21*24*time.Hour)),
		pr(3, now),
		pr(4, now),
	}
	run := func(ts time.Time) TaskRunRecord {
		return TaskRunRecord{TS: ts.Format(time.RFC3339), Backend: "omp", Model: "recency-model", Outcome: outcomeCompleted, PRVerified: true}
	}
	runs := []TaskRunRecord{
		run(now.Add(-21 * 24 * time.Hour)),
		run(now.Add(-21 * 24 * time.Hour)),
		run(now),
		run(now),
	}
	return prs, runs
}

// Without ?half_life= the response is byte-identical in score and rank to
// the zero options (#22346 acceptance).
func TestEffectiveModelsRecencyOffIsByteIdentical(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := recencyFixture(now)
	a := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", effectiveModelsSample{MinMergedPRs: 1}, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	b := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", effectiveModelsSample{MinMergedPRs: 1}, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{HalfLife: 0})
	if a.Ranked[0].Score != b.Ranked[0].Score || a.Ranked[0].Model != b.Ranked[0].Model {
		t.Fatalf("half-life off changed the ranking: %+v vs %+v", a.Ranked, b.Ranked)
	}
	// The raw counts are the ones the score reads: 4 merged, 4 first pass.
	if a.Ranked[0].MergedPRs != 4 || a.Ranked[0].FirstPassMerged != 4 || a.Ranked[0].RunCount != 4 {
		t.Fatalf("raw counts = %+v", a.Ranked[0])
	}
}

// With ?half_life= the Wilson bounds read the weighted sums as the effective
// sample size, so weighting cannot inflate confidence and old runs weigh
// less (#22346 acceptance).
func TestEffectiveModelsRecencyWeightsTheScore(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := recencyFixture(now)
	sample := effectiveModelsSample{MinMergedPRs: 1}
	opts := effectiveModelsOptions{HalfLife: 7 * 24 * time.Hour, Now: now}
	got := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, opts)
	if len(got.Ranked) != 1 {
		t.Fatalf("ranked = %+v", got.Ranked)
	}
	row := got.Ranked[0]
	// 21 days is three 7d half-lives: the two old PRs weigh 0.125 each, the
	// two merged just now weigh 1 each, so the effective merged sample is
	// 2.25 and the first-pass sample the same.
	wantMerged := 2*0.125 + 2*1
	if d := row.wMergedPRs - wantMerged; d > 1e-9 || d < -1e-9 {
		t.Errorf("weighted merged = %.6f, want %.6f", row.wMergedPRs, wantMerged)
	}
	if d := row.wFirstPassMerged - wantMerged; d > 1e-9 || d < -1e-9 {
		t.Errorf("weighted first pass = %.6f, want %.6f", row.wFirstPassMerged, wantMerged)
	}
	// The score is the Wilson lower bound over the weighted sums, which is
	// below the unweighted bound of a perfect 4/4.
	unweighted := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	if row.Score >= unweighted.Ranked[0].Score {
		t.Errorf("weighted score %.6f must sit below the unweighted %.6f: old runs weigh less", row.Score, unweighted.Ranked[0].Score)
	}
	// The runs weight the same way (two at 0.125, two at 1), so the score is
	// the weighted first-pass bound times the two run factors over the
	// weighted run sample.
	wantRuns := wantMerged
	want := wilsonLowerBoundF(wantMerged, wantMerged) * math.Max(0, 1-wilsonUpperBoundF(0, wantRuns)) * math.Max(0, 1-wilsonUpperBoundF(0, wantRuns))
	if d := row.Score - want; d > 1e-9 || d < -1e-9 {
		t.Errorf("weighted score = %.6f, want the Wilson bounds over the weighted sums %.6f", row.Score, want)
	}
	// Raw counts unchanged: the columns still read 4/4.
	if row.MergedPRs != 4 || row.FirstPassMerged != 4 {
		t.Errorf("raw counts changed under weighting: %d/%d", row.FirstPassMerged, row.MergedPRs)
	}
	if got.HalfLife != "7d" {
		t.Errorf("half-life echo = %q, want 7d", got.HalfLife)
	}
}

// A model with an old perfect record drops below a model with a smaller
// fresh record once weighting is on (#22346's reason for existing).
func TestEffectiveModelsRecencyFavorsFreshRecords(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	pr := func(model string, n int, merged time.Time) ghpkg.PullRequest {
		return ghpkg.PullRequest{
			Repo: "org/repo", Number: n, URL: "https://github.com/org/repo/pull/" + strconv.Itoa(n),
			HiveAttributed: true, HiveModel: model, HiveBackend: "omp",
			CreatedAt: merged.Add(-time.Hour), MergedAt: merged, State: "closed",
			Rework: ghpkg.PRReworkStats{FirstPass: true},
		}
	}
	// old-model: six perfect merges 28 days ago; fresh-model: three perfect
	// merges yesterday. Without weighting old-model leads on the bound.
	prs := []ghpkg.PullRequest{
		pr("old-model", 1, now.Add(-28*24*time.Hour)),
		pr("old-model", 2, now.Add(-28*24*time.Hour)),
		pr("old-model", 3, now.Add(-28*24*time.Hour)),
		pr("old-model", 4, now.Add(-28*24*time.Hour)),
		pr("old-model", 5, now.Add(-28*24*time.Hour)),
		pr("old-model", 6, now.Add(-28*24*time.Hour)),
		pr("fresh-model", 7, now.Add(-24*time.Hour)),
		pr("fresh-model", 8, now.Add(-24*time.Hour)),
		pr("fresh-model", 9, now.Add(-24*time.Hour)),
	}
	sample := effectiveModelsSample{MinMergedPRs: 1}
	plain := aggregateContributeEffectiveModelsSuperseded(prs, nil, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	if plain.Ranked[0].Model != "old-model" {
		t.Fatalf("unweighted leader = %s, want old-model (setup)", plain.Ranked[0].Model)
	}
	weighted := aggregateContributeEffectiveModelsSuperseded(prs, nil, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{HalfLife: 7 * 24 * time.Hour, Now: now})
	if weighted.Ranked[0].Model != "fresh-model" {
		t.Errorf("weighted leader = %s, want fresh-model: six merges four half-lives old weigh 0.375 total, three fresh ones 3", weighted.Ranked[0].Model)
	}
}
