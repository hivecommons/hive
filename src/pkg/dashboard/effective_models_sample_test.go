package dashboard

import (
	"net/url"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// #21606: 0 failures in 3 runs must not outscore 2 failures in 100 runs on
// the failure factor alone (same first-pass record, no nothing-to-ship).
func TestEffectiveModelScoreRunFactorsArePessimistic(t *testing.T) {
	a := contributeEffectiveModelRow{MergedPRs: 10, FirstPassMerged: 8, RunCount: 3}
	// The failures are the model's own (task kind), so the failure factor
	// charges them in the model-attributable default too (#22323).
	b := contributeEffectiveModelRow{MergedPRs: 10, FirstPassMerged: 8, RunCount: 100, FailedRuns: 2, TaskFailedRuns: 2}
	if sa, sb := effectiveModelScore(a), effectiveModelScore(b); sa >= sb {
		t.Fatalf("0/3 failures scored %.3f, not below 2/100 failures %.3f", sa, sb)
	}
	// Same for nothing-to-ship.
	a = contributeEffectiveModelRow{MergedPRs: 10, FirstPassMerged: 8, RunCount: 3}
	b = contributeEffectiveModelRow{MergedPRs: 10, FirstPassMerged: 8, RunCount: 100, NothingToShipRuns: 2}
	if sa, sb := effectiveModelScore(a), effectiveModelScore(b); sa >= sb {
		t.Fatalf("0/3 no-ship scored %.3f, not below 2/100 no-ship %.3f", sa, sb)
	}
	// No runs at all: the first-pass bound alone, as before.
	none := contributeEffectiveModelRow{MergedPRs: 10, FirstPassMerged: 8}
	if got, want := effectiveModelScore(none), wilsonLowerBound(8, 10); got != want {
		t.Fatalf("no-run score = %v, want first-pass bound %v", got, want)
	}
}

func TestEffectiveModelsMinRunsMovesRowsToInsufficient(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	var prs []ghpkg.PullRequest
	for i := 1; i <= 5; i++ {
		prs = append(prs,
			ghpkg.PullRequest{Repo: "org/repo", Number: i, HiveAttributed: true, HiveModel: "few-runs", HiveBackend: "pi", CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: true}},
			ghpkg.PullRequest{Repo: "org/repo", Number: 100 + i, HiveAttributed: true, HiveModel: "many-runs", HiveBackend: "pi", CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: true}},
		)
	}
	var runs []TaskRunRecord
	for i := 0; i < 20; i++ {
		model := "many-runs"
		if i < 2 {
			model = "few-runs"
		}
		runs = append(runs, TaskRunRecord{TS: now.Format(time.RFC3339), Backend: "pi", Model: model, Outcome: outcomeCompleted, PRVerified: true})
	}

	got := aggregateContributeEffectiveModelsSample(prs, runs, "7d", "all", effectiveModelsSample{MinMergedPRs: 5, MinRuns: 3}, now, effectiveModelsFailureAttributionAll)
	if got.MinRuns != 3 || got.MinMergedPRs != 5 {
		t.Fatalf("response minimums = %d merged / %d runs, want 5 / 3", got.MinMergedPRs, got.MinRuns)
	}
	if len(got.Ranked) != 1 || got.Ranked[0].Model != "many-runs" {
		t.Fatalf("ranked = %s, want only many-runs", rankedSummary(got.Ranked))
	}
	if len(got.Insufficient) != 1 || got.Insufficient[0].Model != "few-runs" || got.Insufficient[0].RunCount != 2 {
		t.Fatalf("insufficient = %+v, want few-runs with 2 runs", got.Insufficient)
	}

	// Default minimum runs is 0: nothing changes until an operator sets it.
	if def := aggregateContributeEffectiveModels(prs, runs, "7d", "all", 5, now); len(def.Ranked) != 2 || def.MinRuns != 0 {
		t.Fatalf("default sample ranked %s min_runs %d, want both models and 0", rankedSummary(def.Ranked), def.MinRuns)
	}
}

func TestEffectiveModelsSampleResolution(t *testing.T) {
	t.Setenv(effectiveModelsMinPRsEnv, "7")
	t.Setenv(effectiveModelsMinRunsEnv, "4")
	cfg := &config.Config{}
	s := &Server{deps: &Dependencies{Config: cfg}}
	if got := s.effectiveModelsSample(); got.MinMergedPRs != 7 || got.MinRuns != 4 {
		t.Fatalf("env sample = %+v, want 7 / 4", got)
	}
	cfg.Dashboard.EffectiveModels = config.DashboardEffectiveModelsConfig{MinMergedPRs: 12, MinRuns: 30}
	if got := s.effectiveModelsSample(); got.MinMergedPRs != 12 || got.MinRuns != 30 {
		t.Fatalf("saved setting must win over env: %+v", got)
	}
	q := url.Values{"min_merged_prs": {"2"}, "min_runs": {"0"}}
	if got := s.effectiveModelsSample().withQuery(q); got.MinMergedPRs != 2 || got.MinRuns != 0 {
		t.Fatalf("query override = %+v, want 2 / 0", got)
	}
	if got := s.effectiveModelsSample().withQuery(url.Values{"min_runs": {"-1"}}); got.MinRuns != 30 {
		t.Fatalf("out-of-range query must be ignored: %+v", got)
	}
}

func TestDashboardEffectiveModelsSettingsRoundTrip(t *testing.T) {
	var next config.DashboardConfig
	bad := -1
	if err := applyDashboardEffectiveModelsSettings(&next, &dashboardEffectiveModelsPayload{MinRuns: &bad}); err == nil {
		t.Fatal("negative min_runs must be refused")
	}
	merged, runs := 8, 20
	if err := applyDashboardEffectiveModelsSettings(&next, &dashboardEffectiveModelsPayload{MinMergedPRs: &merged, MinRuns: &runs}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Dashboard: next}
	got := dashboardSettingsResponse(cfg).EffectiveModels
	if got.MinMergedPRs == nil || *got.MinMergedPRs != 8 || got.MinRuns == nil || *got.MinRuns != 20 {
		t.Fatalf("settings response = %+v, want 8 / 20", got)
	}
}
