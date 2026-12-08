package dashboard

import (
	"sort"

	"github.com/hivecommons/hive/pkg/modelfamily"
)

// governorPRModelEffortRunKey keys run stats by canonical model and effort.
func governorPRModelEffortRunKey(model, effort string) string {
	return model + "\x00" + governorPRModelEffortKey(effort)
}

// aggregateEffectiveRunStatsByEffort groups the run log by (canonical model,
// effort) so split rows carry their own PR runs, fail and no-ship figures
// (#21605). A run without an effort lands under "unknown", like a PR without
// an effort= trailer value.
func aggregateEffectiveRunStatsByEffort(runs []TaskRunRecord) map[string]*effectiveRunStats {
	return aggregateEffectiveRunStatsKeyed(runs, effectiveModelsFilterAll, func(rec TaskRunRecord, model string) string {
		return governorPRModelEffortRunKey(model, rec.Effort)
	})
}

// applyGovernorPRModelEffortEffectiveness scores and ranks every (model,
// effort) pair in resp on its own, under the same sample rule and score as
// whole-model rows, and stores the result on each bucket's Efforts entry
// (#21605). Runs at an effort with no PRs for that model are not shown: like
// the whole-model card, a row needs PRs to appear. The failure attribution
// mode (#22323) matches the request's.
func applyGovernorPRModelEffortEffectiveness(resp *governorPRModelsResponse, runStats map[string]*effectiveRunStats, sample effectiveModelsSample, attribution string) {
	if resp == nil {
		return
	}
	sample = sample.normalized()
	resp.MinRuns = sample.MinRuns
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
				Unattributed:       b.Model == modelfamily.Unknown,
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
	}
}
