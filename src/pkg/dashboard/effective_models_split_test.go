package dashboard

import (
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// splitFixturePRs builds one merged first-pass PR for every verified-PR run
// in runs, attributed to the runs' executor, so the split and the rollup
// count the same PRs.
func splitFixturePRs(runs []TaskRunRecord, now time.Time) []ghpkg.PullRequest {
	var prs []ghpkg.PullRequest
	for _, rec := range runs {
		if !rec.PRVerified {
			continue
		}
		repo, n := parsePRURL(rec.PRURL)
		prs = append(prs, ghpkg.PullRequest{
			Repo: repo, Number: n, URL: rec.PRURL,
			HiveAttributed: true, HiveModel: rcExecutor, HiveBackend: "omp",
			CreatedAt: now.Add(-time.Hour), MergedAt: now.Add(-time.Minute), State: "closed",
			Rework: ghpkg.PRReworkStats{FirstPass: true},
		})
	}
	return prs
}

// The split view (#22318): rows keyed by model x effort x run configuration,
// totals reconciling with the collapsed model rollup, the legacy
// unknown-configuration bucket kept out of solo.
func TestEffectiveModelsSplitRowsReconcileWithRollup(t *testing.T) {
	now := time.Now().UTC()
	runs := rcRuns(t, now, 2, 1)
	prs := splitFixturePRs(runs, now)
	sample := effectiveModelsSample{MinMergedPRs: 1}
	opts := effectiveModelsOptions{GroupBy: effectiveModelsGroupModelEffortConfig, Now: now}

	rollup := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	ranked, insufficient := effectiveModelsSplitRows(prs, runs, "all", "all", sample, now, effectiveModelsFailureAttributionModel, opts)

	// Totals reconcile: PRs and runs each counted once in both views.
	split := append(append([]contributeEffectiveModelRow(nil), ranked...), insufficient...)
	var splitPRs, splitRuns, splitMerged int
	for _, row := range split {
		splitPRs += row.PRs
		splitRuns += row.RunCount
		splitMerged += row.MergedPRs
	}
	collapsed := append(append([]contributeEffectiveModelRow(nil), rollup.Ranked...), rollup.Insufficient...)
	var rollupPRs, rollupRuns, rollupMerged int
	for _, row := range collapsed {
		rollupPRs += row.PRs
		rollupRuns += row.RunCount
		rollupMerged += row.MergedPRs
	}
	if splitPRs != rollupPRs || splitRuns != rollupRuns || splitMerged != rollupMerged {
		t.Errorf("split totals %d PRs / %d runs / %d merged != rollup %d / %d / %d", splitPRs, splitRuns, splitMerged, rollupPRs, rollupRuns, rollupMerged)
	}

	// Five split rows: solo, prewalk, advisor, both and the legacy record's
	// explicit configuration-unknown bucket (#22318).
	if len(split) != 5 {
		t.Fatalf("split rows = %d, want solo / prewalk / advisor / both / unknown: %+v", len(split), split)
	}
	wantModel := modelfamily.Canonical(rcExecutor)
	unknown := 0
	for _, row := range split {
		if row.Model != wantModel {
			t.Errorf("%s: row model = %q, want the canonical executor %q", row.Configuration, row.Model, wantModel)
		}
		if row.Effort != "high" {
			t.Errorf("%s: effort = %q, want high", row.Configuration, row.Effort)
		}
		if row.Configuration == effectiveModelsUnknownConfiguration {
			unknown++
			// The legacy record must never be classified solo.
			if !strings.Contains(row.ConfigID, "legacy") {
				t.Errorf("configuration-unknown bucket keyed %q, want the legacy identity", row.ConfigID)
			}
			continue
		}
		if !strings.Contains(row.Configuration, "prewalk") || !strings.Contains(row.Configuration, "advisor") {
			t.Errorf("split label = %q, want the full configuration label", row.Configuration)
		}
	}
	if unknown != 1 {
		t.Errorf("configuration-unknown rows = %d, want exactly one (the legacy record)", unknown)
	}
}

// A configuration with a single merged PR stays insufficient under a
// min-sample of 2 even though its model's rollup ranks (#22318).
func TestEffectiveModelsSplitRowsMinSamplePerRow(t *testing.T) {
	now := time.Now().UTC()
	runs := rcRuns(t, now, 2, 1)
	prs := splitFixturePRs(runs, now)
	sample := effectiveModelsSample{MinMergedPRs: 2}
	opts := effectiveModelsOptions{GroupBy: effectiveModelsGroupModelEffortConfig, Now: now}

	rollup := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	ranked, insufficient := effectiveModelsSplitRows(prs, runs, "all", "all", sample, now, effectiveModelsFailureAttributionModel, opts)
	if len(rollup.Ranked) == 0 {
		t.Fatalf("rollup did not rank the model: %+v", rollup.Ranked)
	}
	// Each configuration owns exactly one merged PR (the first run of each
	// opened one), so every split row is under the min-sample of 2.
	if len(ranked) != 0 {
		t.Errorf("split ranked = %+v, want none: the threshold applies per split row", ranked)
	}
	if len(insufficient) != 5 {
		t.Errorf("split insufficient = %d rows, want all five", len(insufficient))
	}
}

// The handler-level view: ?group_by=model_effort_config swaps the response's
// rows and labels the rollup (#22318).
func TestEffectiveModelsGroupBySwapsResponseRows(t *testing.T) {
	now := time.Now().UTC()
	runs := rcRuns(t, now, 2, 1)
	prs := splitFixturePRs(runs, now)
	sample := effectiveModelsSample{MinMergedPRs: 1}
	opts := effectiveModelsOptions{GroupBy: effectiveModelsGroupModelEffortConfig, Now: now}

	split := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, opts)
	if split.GroupBy != effectiveModelsGroupModelEffortConfig || split.ModelRollup != effectiveModelsGroupModelEffortConfig {
		t.Errorf("group_by = %q / rollup label %q, want the split view labeled", split.GroupBy, split.ModelRollup)
	}
	if len(split.Ranked) != 5 {
		t.Errorf("split response ranked = %d, want five split rows", len(split.Ranked))
	}
	for _, row := range split.Ranked {
		if row.Configuration == "" {
			t.Errorf("split row %+v carries no configuration label", row)
		}
	}
	plain := aggregateContributeEffectiveModelsSuperseded(prs, runs, "all", "all", sample, effectiveModelsSortRaw, nil, now, effectiveModelsFailureAttributionModel, effectiveModelsOptions{})
	if plain.GroupBy != effectiveModelsGroupModel || plain.ModelRollup != runStatsModelRollup {
		t.Errorf("default group_by = %q / %q, want the model rollup", plain.GroupBy, plain.ModelRollup)
	}
	if len(plain.Ranked) != 1 || plain.Ranked[0].Configuration != "" {
		t.Errorf("default rows = %+v, want one rollup row with no configuration label", plain.Ranked)
	}
}
