package dashboard

import (
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Split effective-model rows, one per model x reasoning effort x run
// configuration (hivecommons/hive#22318). The model-only rollup stays the
// default; ?group_by=model_effort_config swaps Ranked and Insufficient for
// these rows, and the totals reconcile with the rollup because every PR is
// counted once under prRunConfig and every run once under its own run
// configuration, under the same skip rules as the rollup.

// effectiveModelsUnknownConfiguration is the explicit bucket records with no
// run configuration land in (#22318): a record written before RunConfig
// existed, or one whose roles could not be told apart. It is never merged
// into solo.
const effectiveModelsUnknownConfiguration = "configuration unknown"

// effectiveSplitKey is the identity of a split row: canonical executor model,
// executor effort, and run configuration identity.
func effectiveSplitKey(model, effort, configID string) string {
	return model + "\x00" + effort + "\x00" + configID
}

// effectiveSplitRunConfig is the read-time grouped run configuration a record
// is counted under, with the executor the row is named by: the run config's
// executor, else the record's own model (taskRunConfigKey's rule).
func effectiveSplitRunConfig(rec TaskRunRecord) RunConfig {
	rc := groupedRunConfig(rec.EffectiveRunConfig())
	if strings.TrimSpace(rc.ExecutorModel) == "" {
		rc.ExecutorModel = strings.TrimSpace(rec.Model)
	}
	return rc
}

// effectiveSplitRunKey keys a run's split row.
func effectiveSplitRunKey(rec TaskRunRecord) string {
	rc := effectiveSplitRunConfig(rec)
	return effectiveSplitKey(modelfamily.Canonical(rc.ExecutorModel), ghpkg.NormalizeAttributionValue(rc.ExecutorEffort), rc.ID)
}

// effectiveSplitPRKey keys a PR's split row: the configuration that produced
// it when a recorded run did, else what its attribution trailer evidences.
func effectiveSplitPRKey(pr ghpkg.PullRequest, byPR map[string]RunConfig) string {
	rc := prRunConfig(pr, byPR)
	return effectiveSplitKey(modelfamily.Canonical(rc.ExecutorModel), ghpkg.NormalizeAttributionValue(rc.ExecutorEffort), rc.ID)
}

// effectiveModelsSplitRows ranks the split rows under the same score and
// sample rule as the model rollup (#22318): the min-sample threshold applies
// per split row, so a configuration with one lucky PR stays in the
// insufficient list even when its model's rollup ranks. opts.RankBy and
// opts.HalfLife apply exactly as on the rollup rows.
func effectiveModelsSplitRows(prs []ghpkg.PullRequest, runs []TaskRunRecord, window, filter string, sample effectiveModelsSample, now time.Time, attribution string, opts effectiveModelsOptions) (ranked, insufficient []contributeEffectiveModelRow) {
	opts = opts.normalized()
	attribution = normalizeEffectiveModelsFailureAttribution(attribution)
	sample = sample.normalized()
	cutoff := governorPRModelsCutoff(window, now)
	byPR := runConfigsByPR(runs)
	type state struct {
		row       contributeEffectiveModelRow
		rc        RunConfig
		rework    reworkAccumulator
		backends  map[string]bool
		spellings map[string]bool
	}
	rows := map[string]*state{}
	get := func(key string, rc RunConfig) *state {
		st := rows[key]
		if st == nil {
			effort := ghpkg.NormalizeAttributionValue(rc.ExecutorEffort)
			label := rc.ConfigLabel()
			if rc.Mode == runModeUnknown {
				// No run configuration could be told apart: the explicit
				// unknown bucket, never solo (#22318).
				label = effectiveModelsUnknownConfiguration
			}
			st = &state{
				row: contributeEffectiveModelRow{
					Model:         modelfamily.Canonical(rc.ExecutorModel),
					Heading:       rc.Heading(),
					CLI:           strings.TrimSpace(rc.Backend),
					Effort:        effort,
					ConfigID:      rc.ID,
					Configuration: label,
				},
				rc:        rc,
				backends:  map[string]bool{},
				spellings: map[string]bool{},
			}
			rows[key] = st
		}
		return st
	}
	for _, pr := range prs {
		if !pr.HiveAttributed || (!cutoff.IsZero() && pr.CreatedAt.Before(cutoff)) {
			continue
		}
		raw := prRunConfigRaw(pr, byPR)
		rc := groupedRunConfig(raw)
		st := get(effectiveSplitPRKey(pr, byPR), rc)
		addModelSpelling(st.spellings, raw.ExecutorModel)
		st.backends[ghpkg.NormalizeAttributionValue(pr.HiveBackend)] = true
		st.row.PRs++
		if governorPRModelOutcome(pr) == "merged" {
			st.row.MergedPRs++
			st.rework.add(pr.Rework)
		}
	}
	runStats := aggregateEffectiveRunStatsKeyed(runs, filter, func(rec TaskRunRecord, _ string) string {
		return effectiveSplitRunKey(rec)
	})
	runConfigs := map[string]RunConfig{}
	runSpellings := map[string]map[string]bool{}
	for _, rec := range runs {
		raw := rec.EffectiveRunConfig()
		rc := effectiveSplitRunConfig(rec)
		key := effectiveSplitRunKey(rec)
		runConfigs[key] = rc
		if runSpellings[key] == nil {
			runSpellings[key] = map[string]bool{}
		}
		addModelSpelling(runSpellings[key], raw.ExecutorModel)
	}
	// The half-life weights follow the split keying, so recency weighting
	// composes with the split view (#22346).
	addEffectiveRecencyWeights(runStats, runs, prs, filter, opts.HalfLife, opts.Now,
		func(pr ghpkg.PullRequest) string { return effectiveSplitPRKey(pr, byPR) },
		effectiveSplitRunKey)
	for key, rs := range runStats {
		st := get(key, runConfigs[key])
		for b := range rs.backends {
			st.backends[b] = true
		}
		for spelling := range runSpellings[key] {
			st.spellings[spelling] = true
		}
		st.row.failureAttribution = attribution
		st.row.setRunStats(rs)
	}
	var all []contributeEffectiveModelRow
	for _, st := range rows {
		rw := st.rework.finish()
		row := st.row
		row.EffortLabel = modelStatsEffortLabel(row.Effort, row.InferredRuns)
		row.Heading = st.rc.headingWithEffort(row.EffortLabel)
		row.FirstPassMerged, row.FirstPassMergeRate = rw.FirstPassMerged, rw.FirstPassMergeRate
		row.AvgReviewRounds, row.AvgFixAttempts = rw.AvgReviewRounds, rw.AvgFixAttempts
		row.Backends, row.Backend = joinedBackends(st.backends)
		row.ModelSpellings = sortedModelSpellings(st.spellings)
		row.Runtime = runConfigRuntime(st.rc)
		row.Unattributed = unattributedStatsModel(row.Model)
		row.failureAttribution = attribution
		row.rankBy = opts.RankBy
		row.Score = effectiveModelScore(row)
		all = append(all, row)
	}
	rowPtrs := make([]*contributeEffectiveModelRow, len(all))
	for i := range all {
		rowPtrs[i] = &all[i]
	}
	probableDuplicates := annotateProbableDuplicates(rowPtrs)
	for i, row := range all {
		ranks := sample.ranks(row) && !probableDuplicates[&all[i]]
		if opts.RankBy == effectiveModelsRankByCost && row.TokensPerMergedPR == nil {
			ranks = false
		}
		if ranks {
			ranked = append(ranked, row)
		} else {
			insufficient = append(insufficient, row)
		}
	}
	sortEffectiveModelRows(ranked, true)
	sortEffectiveModelRows(insufficient, false)
	for i := range ranked {
		ranked[i].EffectivenessRank = i + 1
	}
	return ranked, insufficient
}
