package dashboard

import (
	"strconv"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// comparisonFixture builds one executor's configurations for the #22356
// comparison: solo and prewalk rows with 3 merged of 4 PRs each (solo at 2
// review rounds, prewalk at 1, solo reporting 1000 and prewalk 2000 tokens
// per run), plus a legacy record with one merged PR of its own.
func comparisonFixture(t *testing.T, now time.Time, sample effectiveModelsSample) (contributeEffectiveConfigurations, []ghpkg.PullRequest, []TaskRunRecord) {
	t.Helper()
	h := &ContributeWSHub{}
	soloRC := h.runConfigLocked(rcConn(false, false), "t", true)
	prewalkRC := h.runConfigLocked(rcConn(true, false), "t", true)
	prNumber := 100
	run := func(rc *RunConfig, tokens int64, verified bool) TaskRunRecord {
		prNumber++
		rec := TaskRunRecord{TS: now.Format(time.RFC3339), Username: "cmp-user", Backend: "omp", Model: rcExecutor, Effort: "high", Outcome: outcomeCompleted, RunConfig: rc}
		if verified {
			rec.PRVerified = true
			rec.PRURL = "https://github.com/org/repo/pull/" + strconv.Itoa(prNumber)
		}
		if tokens > 0 {
			rec.TokenUsage = &RunTokenUsage{Executor: tokens}
		}
		return rec
	}
	var runs []TaskRunRecord
	for i := 0; i < 4; i++ {
		runs = append(runs, run(soloRC, 1000, i < 3))
		runs = append(runs, run(prewalkRC, 2000, i < 3))
	}
	runs = append(runs, run(nil, 0, true))

	var prs []ghpkg.PullRequest
	for _, rec := range runs {
		if !rec.PRVerified {
			continue
		}
		repo, n := parsePRURL(rec.PRURL)
		rounds := 2
		if rec.RunConfig != nil && rec.RunConfig.ID == prewalkRC.ID {
			rounds = 1
		}
		prs = append(prs, ghpkg.PullRequest{
			Repo: repo, Number: n, URL: rec.PRURL,
			HiveAttributed: true, HiveModel: rcExecutor, HiveBackend: "omp",
			CreatedAt: now.Add(-time.Hour), MergedAt: now.Add(-time.Minute), State: "closed",
			Rework: ghpkg.PRReworkStats{FirstPass: true, ReviewRounds: rounds},
		})
	}
	cfg := aggregateEffectiveConfigurations(prs, runs, "all", "all", sample, now, effectiveModelsFailureAttributionModel)
	return cfg, prs, runs
}

// The per-executor comparison (#22356): rows grouped per executor and
// effort, solo first, the delta against the solo baseline computed only when
// both sides meet the min-sample threshold, and a legacy row never the
// baseline.
func TestEffectiveModelsConfigCompare(t *testing.T) {
	now := time.Now().UTC()
	sample := effectiveModelsSample{MinMergedPRs: 3}
	cfg, _, _ := comparisonFixture(t, now, sample)
	out := effectiveModelsConfigCompare(cfg, sample)
	if len(out) != 1 {
		t.Fatalf("comparisons = %+v, want one executor group", out)
	}
	g := out[0]
	if g.Model != modelfamily.Canonical(rcExecutor) || g.Effort != "high" {
		t.Fatalf("group = %s @ %s, want the canonical executor at effort high", g.Model, g.Effort)
	}
	if g.Solo == nil || g.Solo.Mode != runModeSolo || g.Solo.Legacy {
		t.Fatalf("solo baseline = %+v, want the non-legacy solo row", g.Solo)
	}
	if len(g.Rows) != 3 {
		t.Fatalf("rows = %d, want solo, prewalk and legacy: %+v", len(g.Rows), g.Rows)
	}
	if g.Rows[0].ConfigID != g.Solo.ConfigID {
		t.Errorf("first row = %s, want the solo baseline first", g.Rows[0].Configuration)
	}
	var prewalk, legacyRow *effectiveModelsComparisonRow
	for i := range g.Rows {
		switch {
		case g.Rows[i].Mode == runModePrewalk:
			prewalk = &g.Rows[i]
		case g.Rows[i].Legacy:
			legacyRow = &g.Rows[i]
		}
	}
	if prewalk == nil || legacyRow == nil {
		t.Fatalf("missing prewalk or legacy row: %+v", g.Rows)
	}
	// Solo and prewalk each merged 3 of 4 PRs with 4 runs; solo reported
	// 4000 tokens over 3 merges, prewalk 8000 over 3.
	if prewalk.MergeRate != g.Solo.MergeRate {
		t.Errorf("prewalk merge rate = %v, solo %v", prewalk.MergeRate, g.Solo.MergeRate)
	}
	if prewalk.Delta == nil {
		t.Fatal("prewalk delta missing: both sides meet the threshold of 3")
	}
	if d := prewalk.Delta.MergeRate; d < -1e-9 || d > 1e-9 {
		t.Errorf("prewalk merge-rate delta = %v, want 0", d)
	}
	if d := prewalk.Delta.AvgReviewRounds + 1; d < -1e-9 || d > 1e-9 {
		t.Errorf("prewalk review-rounds delta = %v, want -1", prewalk.Delta.AvgReviewRounds)
	}
	if prewalk.Delta.TokensPerMergedPRRatio != 2 {
		t.Errorf("prewalk token ratio = %v, want 2 (8000/3 over 4000/3)", prewalk.Delta.TokensPerMergedPRRatio)
	}
	if prewalk.TokensPerMergedPR == nil || *prewalk.TokensPerMergedPR != 8000.0/3 {
		t.Errorf("prewalk tokens per merged = %v, want 8000/3", prewalk.TokensPerMergedPR)
	}
	// The legacy row is listed but never the baseline, and with 1 merged PR
	// it is below the threshold so its delta stays nil.
	if legacyRow.Delta != nil {
		t.Error("legacy row must not carry a delta below the sample threshold")
	}
	if legacyRow.Mode != runModeUnknown {
		t.Errorf("legacy row mode = %q, want unknown", legacyRow.Mode)
	}
}

// Below-threshold suppression (#22356): with a min-sample no side meets, no
// delta is shown even between two non-legacy rows.
func TestEffectiveModelsConfigCompareBelowThreshold(t *testing.T) {
	now := time.Now().UTC()
	sample := effectiveModelsSample{MinMergedPRs: 10}
	cfg, _, _ := comparisonFixture(t, now, sample)
	out := effectiveModelsConfigCompare(cfg, sample)
	if len(out) != 1 {
		t.Fatalf("comparisons = %+v", out)
	}
	for _, row := range out[0].Rows {
		if row.ConfigID != out[0].Solo.ConfigID && row.Delta != nil {
			t.Errorf("row %s carries a delta below the min-sample threshold: %+v", row.Configuration, row.Delta)
		}
	}
}

// The response carries the comparison as executor_comparison, and as
// config_comparison in the split view (#22335/#22356).
func TestEffectiveModelsResponseCarriesComparison(t *testing.T) {
	now := time.Now().UTC()
	sample := effectiveModelsSample{MinMergedPRs: 3}
	cfg, prs, runs := comparisonFixture(t, now, sample)
	plain := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	if len(plain.ExecutorComparison) != len(effectiveModelsConfigCompare(cfg, sample)) {
		t.Errorf("executor_comparison = %+v", plain.ExecutorComparison)
	}
	if plain.ConfigComparison != nil {
		t.Error("config_comparison must appear only in the split view")
	}
	split := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{GroupBy: effectiveModelsGroupModelEffortConfig, Now: now})
	if len(split.ConfigComparison) == 0 || len(split.ExecutorComparison) == 0 {
		t.Errorf("split view comparisons: executor %d, config %d", len(split.ExecutorComparison), len(split.ConfigComparison))
	}
}
