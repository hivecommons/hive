package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// #21605: each (model, effort) pair is ranked on its own, with run stats from
// run records at that effort and the same sample rule as whole-model rows.
func TestGovernorPRModelEffortsAreRankedSeparately(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	var prs []ghpkg.PullRequest
	n := 0
	add := func(model, effort string, merged, firstPass int) {
		for i := 0; i < merged; i++ {
			n++
			prs = append(prs, ghpkg.PullRequest{
				Repo: "org/repo", Number: n, HiveAttributed: true, HiveModel: model, HiveBackend: "claude", HiveEffort: effort,
				CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: i < firstPass},
			})
		}
	}
	add("claude-opus-5.5", "high", 20, 19)
	add("claude-opus-5.5", "medium", 10, 5)
	add("claude-opus-5.5", "", 2, 2)
	add("unknown", "high", 9, 9)

	var runs []TaskRunRecord
	for i := 0; i < 10; i++ {
		rec := TaskRunRecord{TS: now.Format(time.RFC3339), Backend: "claude", Model: "claude-opus-5.5", Effort: "medium", EffortSource: effortSourceObserved, Outcome: outcomeCompleted, PRVerified: true}
		if i < 4 {
			rec.Outcome, rec.PRVerified = outcomeFailed, false
		}
		runs = append(runs, rec)
	}

	resp := aggregateGovernorPRModels(prs, "7d", now)
	applyGovernorPRModelEffortEffectiveness(&resp, runs, effectiveModelsSample{MinMergedPRs: 5}, effectiveModelsFailureAttributionAll, effortSourceFilterMeasured)

	efforts := map[string]governorPRModelEffort{}
	for _, b := range resp.Buckets {
		for _, e := range b.Efforts {
			if e.Effectiveness == nil {
				t.Fatalf("%s/%s has no effectiveness", b.Model, e.Effort)
			}
			efforts[b.Model+"/"+e.Effort] = e
		}
	}
	high, medium, unknown := efforts["claude-opus-5.5/high"], efforts["claude-opus-5.5/medium"], efforts["claude-opus-5.5/unknown"]
	if high.Effectiveness.Rank != 1 || medium.Effectiveness.Rank != 2 {
		t.Fatalf("ranks high=%d medium=%d, want 1 and 2", high.Effectiveness.Rank, medium.Effectiveness.Rank)
	}
	if high.Effectiveness.MergedPRs != 20 || high.Effectiveness.FirstPassMerged != 19 || high.Effectiveness.RunCount != 0 {
		t.Fatalf("high effectiveness = %+v", high.Effectiveness)
	}
	if medium.Effectiveness.RunCount != 10 || medium.Effectiveness.FailureRate != 0.4 || len(medium.Effectiveness.FailureRateCI) != 2 {
		t.Fatalf("medium run stats must come from medium runs only: %+v", medium.Effectiveness)
	}
	// An absent effort= stays its own "unknown" row, unranked below the minimum.
	if unknown.PRs != 2 || unknown.Effectiveness.Rank != 0 || unknown.Effectiveness.Eligible {
		t.Fatalf("unknown-effort row = %+v / %+v", unknown, unknown.Effectiveness)
	}
	// An unattributed model is listed per effort but never ranked.
	if u := efforts["unknown/high"]; !u.Effectiveness.Unattributed || u.Effectiveness.Rank != 0 {
		t.Fatalf("unattributed effort row = %+v", u.Effectiveness)
	}

	// The run minimum applies to split rows too.
	applyGovernorPRModelEffortEffectiveness(&resp, runs, effectiveModelsSample{MinMergedPRs: 5, MinRuns: 5}, effectiveModelsFailureAttributionAll, effortSourceFilterMeasured)
	if resp.MinRuns != 5 {
		t.Fatalf("response min_runs = %d, want 5", resp.MinRuns)
	}
	for _, b := range resp.Buckets {
		for _, e := range b.Efforts {
			wantRanked := b.Model == "claude-opus-5.5" && e.Effort == "medium"
			if (e.Effectiveness.Rank > 0) != wantRanked {
				t.Fatalf("%s/%s rank %d with min_runs 5", b.Model, e.Effort, e.Effectiveness.Rank)
			}
		}
	}
}
