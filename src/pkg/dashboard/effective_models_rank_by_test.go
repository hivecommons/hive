package dashboard

import (
	"math"
	"strconv"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// rankByFixture is two models with identical success evidence (two perfect
// merges, two clean runs each) but different quality and cost: dirty-model's
// PRs were edited by a maintainer and one was reverted, and its runs reported
// token usage while clean-model's did not.
func rankByFixture(now time.Time) ([]ghpkg.PullRequest, []TaskRunRecord) {
	pr := func(model string, n int, rework ghpkg.PRReworkStats) ghpkg.PullRequest {
		merged := now.Add(-20 * 24 * time.Hour)
		return ghpkg.PullRequest{
			Repo: "org/repo", Number: n, URL: "https://github.com/org/repo/pull/" + strconv.Itoa(n),
			HiveAttributed: true, HiveModel: model, HiveBackend: "omp",
			CreatedAt: merged.Add(-time.Hour), MergedAt: merged, State: "closed",
			Rework: rework,
		}
	}
	clean := ghpkg.PRReworkStats{FirstPass: true, MaintainerCommitsKnown: true}
	dirty := ghpkg.PRReworkStats{FirstPass: true, MaintainerCommits: 2, MaintainerCommitsKnown: true}
	prs := []ghpkg.PullRequest{
		pr("clean-model", 1, clean),
		pr("clean-model", 2, clean),
		pr("dirty-model", 3, dirty),
		pr("dirty-model", 4, dirty),
		// dirty-model's PR 3 was reverted within 14 days of its merge.
		{
			Repo: "org/repo", Number: 5, Title: `Revert "x"`, Reverts: "#3",
			URL:            "https://github.com/org/repo/pull/5",
			HiveAttributed: true, HiveModel: "dirty-model", HiveBackend: "omp",
			CreatedAt: now.Add(-19 * 24 * time.Hour), MergedAt: now.Add(-18 * 24 * time.Hour), State: "closed",
		},
	}
	run := func(model string, tokens *RunTokenUsage) TaskRunRecord {
		return TaskRunRecord{
			TS: now.Add(-20 * 24 * time.Hour).Format(time.RFC3339), Backend: "omp", Model: model,
			Outcome: outcomeCompleted, PRVerified: true, TokenUsage: tokens,
		}
	}
	cheap := &RunTokenUsage{Executor: 1000}
	runs := []TaskRunRecord{
		run("clean-model", nil),
		run("clean-model", nil),
		run("dirty-model", cheap),
		run("dirty-model", cheap),
	}
	return prs, runs
}

// rank_by=success is today's score: a regression test that the default and
// the explicit mode agree, and neither quality nor cost moved it (#22335).
func TestEffectiveModelsRankBySuccessMatchesToday(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := rankByFixture(now)
	sample := effectiveModelsSample{MinMergedPRs: 1}
	plain := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	explicit := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{RankBy: effectiveModelsRankBySuccess})
	if len(plain.Ranked) != 2 || len(explicit.Ranked) != 2 {
		t.Fatalf("ranked = %+v / %+v", plain.Ranked, explicit.Ranked)
	}
	for i := range plain.Ranked {
		if plain.Ranked[i].Model != explicit.Ranked[i].Model || plain.Ranked[i].Score != explicit.Ranked[i].Score {
			t.Errorf("row %d: success mode changed the ranking: %+v vs %+v", i, plain.Ranked[i], explicit.Ranked[i])
		}
	}
	if plain.RankBy != effectiveModelsRankBySuccess {
		t.Errorf("rank_by echo = %q, want success", plain.RankBy)
	}
}

// rank_by=quality multiplies the score by one minus the Wilson upper bounds
// of the maintainer-edit and 14-day revert rates, over their known samples;
// a rate with no sample leaves the score unchanged (#22335).
func TestEffectiveModelsRankByQuality(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := rankByFixture(now)
	sample := effectiveModelsSample{MinMergedPRs: 1}
	got := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{RankBy: effectiveModelsRankByQuality})
	by := map[string]contributeEffectiveModelRow{}
	for _, row := range append(append([]contributeEffectiveModelRow(nil), got.Ranked...), got.Insufficient...) {
		by[row.Model] = row
	}
	clean, dirty := by["clean-model"], by["dirty-model"]
	if clean.MaintainerEditSamples != 2 || dirty.MaintainerEditSamples != 2 || dirty.MaintainerEditedPRs != 2 {
		t.Fatalf("maintainer-edit samples = clean %d/%d, dirty %d/%d", clean.MaintainerEditedPRs, clean.MaintainerEditSamples, dirty.MaintainerEditedPRs, dirty.MaintainerEditSamples)
	}
	// dirty-model: 2 reverted of 3 old merges (PRs 3, 4 and the revert PR 5
	// itself are all older than 14 days).
	if dirty.RevertEligible14d != 3 || dirty.Reverted14d != 1 {
		t.Fatalf("dirty revert figures = %d/%d, want 1 of 3", dirty.Reverted14d, dirty.RevertEligible14d)
	}
	if dirty.Score >= clean.Score {
		t.Errorf("dirty quality score %.6f must sit below clean %.6f: maintainer edits and a revert are charged", dirty.Score, clean.Score)
	}
	// The quality score is the success score times the two Wilson-pessimistic
	// factors over the row's known samples (#22335).
	success := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	successBy := map[string]float64{}
	for _, row := range append(append([]contributeEffectiveModelRow(nil), success.Ranked...), success.Insufficient...) {
		successBy[row.Model] = row.Score
	}
	cleanFactor := math.Max(0, 1-wilsonUpperBound(0, 2)) * math.Max(0, 1-wilsonUpperBound(0, 2))
	if d := clean.Score - successBy["clean-model"]*cleanFactor; d > 1e-9 || d < -1e-9 {
		t.Errorf("clean quality score = %.6f, want success x factors = %.6f", clean.Score, successBy["clean-model"]*cleanFactor)
	}
	dirtyFactor := math.Max(0, 1-wilsonUpperBound(2, 2)) * math.Max(0, 1-wilsonUpperBound(1, 3))
	if d := dirty.Score - successBy["dirty-model"]*dirtyFactor; d > 1e-9 || d < -1e-9 {
		t.Errorf("dirty quality score = %.6f, want success x maintainer x revert factors = %.6f", dirty.Score, successBy["dirty-model"]*dirtyFactor)
	}
}

// rank_by=cost divides the score by tokens per merged PR, and rows with
// unknown usage stay in the insufficient list for that mode (#22335).
func TestEffectiveModelsRankByCost(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := rankByFixture(now)
	sample := effectiveModelsSample{MinMergedPRs: 1}
	got := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{RankBy: effectiveModelsRankByCost})
	if len(got.Ranked) != 1 || got.Ranked[0].Model != "dirty-model" {
		t.Fatalf("ranked = %+v, want only dirty-model: unknown usage stays insufficient in cost mode", got.Ranked)
	}
	row := got.Ranked[0]
	// dirty-model: 2000 tokens over 3 merged PRs (PRs 3, 4 and the revert).
	if row.TokensPerMergedPR == nil || *row.TokensPerMergedPR != 2000.0/3 {
		t.Fatalf("tokens per merged PR = %v, want 2000/3", row.TokensPerMergedPR)
	}
	if row.TokenUsage == nil || row.TokenUsage.Executor != 2000 {
		t.Fatalf("token usage = %+v, want 2000 executor tokens", row.TokenUsage)
	}
	for _, ins := range got.Insufficient {
		if ins.Model == "clean-model" && ins.TokensPerMergedPR != nil {
			t.Errorf("clean-model must keep unknown usage, got %v", ins.TokensPerMergedPR)
		}
	}
	// The cost score is the success score divided by tokens per merged PR.
	success := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	var dirtySuccess float64
	for _, r := range success.Ranked {
		if r.Model == "dirty-model" {
			dirtySuccess = r.Score
		}
	}
	if d := row.Score - dirtySuccess/(*row.TokensPerMergedPR); d > 1e-12 || d < -1e-12 {
		t.Errorf("cost score = %.9f, want success / tokens-per-merged = %.9f", row.Score, dirtySuccess/(*row.TokensPerMergedPR))
	}
}
