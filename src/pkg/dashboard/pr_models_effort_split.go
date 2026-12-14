package dashboard

import (
	"sort"

	"github.com/hivecommons/hive/pkg/modelfamily"
)

// governorPRModelEffortRunKey keys run stats by canonical model and effort.
func governorPRModelEffortRunKey(model, effort string) string {
	return model + "\x00" + governorPRModelEffortKey(effort)
}

// effortSplitRunKey keys one run record in the per-effort split: canonical
// model plus the effort bucket the record lands in (#22398). The legacy
// "default" placeholder effort with no provenance is its own bucket,
// "default-legacy", so it never lands in - or inflates - a bucket that could
// read as an observed value. A bucket for it only ever appears when PRs
// carry that literal trailer value, which none do: the legacy placeholder is
// thereby kept out of the effort rankings entirely, which is the honest
// rendering for a record whose effort was never measured.
func effortSplitRunKey(rec TaskRunRecord, model string) string {
	effort := governorPRModelEffortKey(rec.Effort)
	if isLegacyDefaultEffort(rec.Effort, rec.EffortSource) {
		effort = effortSourceLegacyDefault
	}
	return model + "\x00" + effort
}

// aggregateEffectiveRunStatsByEffort groups the run log by (canonical model,
// effort) so split rows carry their own PR runs, fail and no-ship figures
// (#21605). A run without an effort lands under "unknown", like a PR without
// an effort= trailer value. #22398: only runs whose effort provenance the
// effortSource filter admits are counted, and a legacy "default" record keys
// under "default-legacy" (effortSplitRunKey), never an observed bucket.
func aggregateEffectiveRunStatsByEffort(runs []TaskRunRecord, effortSource string) map[string]*effectiveRunStats {
	return aggregateEffectiveRunStatsKeyed(filterRunsByEffortSource(runs, effortSource), effectiveModelsFilterAll, effortSplitRunKey)
}

// applyGovernorPRModelEffortEffectiveness scores and ranks every (model,
// effort) pair in resp on its own, under the same sample rule and score as
// whole-model rows, and stores the result on each bucket's Efforts entry
// (#21605). Runs at an effort with no PRs for that model are not shown: like
// the whole-model card, a row needs PRs to appear. The failure attribution
// mode (#22323) matches the request's.
//
// #22398: effortSource is the resolved ?effort_source= filter. "measured"
// (the default) counts only observed and explicit_override runs, so an
// inferred record never contaminates a measured effort ranking; "all" adds
// every run back and marks each row with its inferred and unknown-provenance
// counts so the combined view keeps them legible; a stored provenance value
// counts only that provenance.
func applyGovernorPRModelEffortEffectiveness(resp *governorPRModelsResponse, runs []TaskRunRecord, sample effectiveModelsSample, attribution, effortSource string) {
	if resp == nil {
		return
	}
	effortSource = normalizeEffortSourceFilter(effortSource)
	sample = sample.normalized()
	resp.MinRuns = sample.MinRuns
	runStats := aggregateEffectiveRunStatsByEffort(runs, effortSource)
	// Combined-view markers: how many of each bucket's runs are inferred or
	// of unknown provenance. Counted over the runs the filter admitted, so a
	// measured view never reports markers it excluded.
	inferredRuns := map[string]int{}
	unknownRuns := map[string]int{}
	for _, rec := range filterRunsByEffortSource(runs, effortSource) {
		src := effortSourceOfClass(rec)
		if src != effortSourceInferredDefault && src != effortSourceUnknown {
			continue
		}
		key := effortSplitRunKey(rec, modelfamily.Canonical(rec.Model))
		if src == effortSourceInferredDefault {
			inferredRuns[key]++
		} else {
			unknownRuns[key]++
		}
	}
	type pair struct {
		bucket, effort int
		row            contributeEffectiveModelRow
	}
	var pairs []pair
	for bi := range resp.Buckets {
		b := resp.Buckets[bi]
		for ei, e := range b.Efforts {
			row := contributeEffectiveModelRow{
				Model:              b.Model,
				Backend:            b.Backend,
				PRs:                e.PRs,
				MergedPRs:          e.Merged,
				FirstPassMerged:    e.FirstPassMerged,
				FirstPassMergeRate: e.FirstPassMergeRate,
				AvgReviewRounds:    e.AvgReviewRounds,
				AvgFixAttempts:     e.AvgFixAttempts,
				Unattributed:       unattributedStatsModel(b.Model),
			}
			row.failureAttribution = normalizeEffectiveModelsFailureAttribution(attribution)
			row.setRunStats(runStats[governorPRModelEffortRunKey(b.Model, e.Effort)])
			row.Score = effectiveModelScore(row)
			pairs = append(pairs, pair{bucket: bi, effort: ei, row: row})
		}
	}
	var ranked []int
	for i, p := range pairs {
		if sample.ranks(p.row) {
			ranked = append(ranked, i)
		}
	}
	// Stable: ties keep bucket order, then effort order (PRs descending).
	sort.SliceStable(ranked, func(i, j int) bool {
		return effectiveModelRowLess(pairs[ranked[i]].row, pairs[ranked[j]].row, true)
	})
	for rank, i := range ranked {
		pairs[i].row.EffectivenessRank = rank + 1
	}
	for _, p := range pairs {
		eff := governorPRModelEffectivenessFor(p.row)
		resp.Buckets[p.bucket].Efforts[p.effort].Effectiveness = &eff
		// #22398: the combined view marks which of the row's runs are
		// inferred or of unknown provenance, so an inferred row is never
		// read as a measured one even when both are shown together.
		if effortSource == effortSourceFilterAll {
			key := governorPRModelEffortRunKey(p.row.Model, resp.Buckets[p.bucket].Efforts[p.effort].Effort)
			resp.Buckets[p.bucket].Efforts[p.effort].InferredRuns = inferredRuns[key]
			resp.Buckets[p.bucket].Efforts[p.effort].UnknownRuns = unknownRuns[key]
		}
		e := &resp.Buckets[p.bucket].Efforts[p.effort]
		e.EffortLabel = modelStatsEffortLabel(e.Effort, p.row.InferredRuns)
	}
}
