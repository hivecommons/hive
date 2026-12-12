package dashboard

import (
	"sort"
)

// Per-executor prewalk/advisor configuration comparison
// (hivecommons/hive#22356, feeding #22335's executor_comparison): for each
// executor model and effort, its run configurations side by side, solo /
// +prewalk / +advisor / both, with the delta against the executor's solo
// configuration. Deltas appear only when both sides meet the min-sample
// threshold; otherwise the cell says "not enough data" and Delta stays nil.
// Legacy / unknown configuration rows are listed but never used as the solo
// baseline.

// effectiveModelsComparisonRow is one configuration of one executor in the
// comparison (#22356).
type effectiveModelsComparisonRow struct {
	ConfigID      string `json:"config_id"`
	Configuration string `json:"configuration"`
	Mode          string `json:"mode"`
	Legacy        bool   `json:"legacy,omitempty"`
	PRs           int    `json:"prs"`
	MergedPRs     int    `json:"merged_prs"`
	// MergeRate is merged PRs over all of the configuration's PRs, with its
	// Wilson 95% interval (#22356).
	MergeRate   float64   `json:"merge_rate"`
	MergeRateCI []float64 `json:"merge_rate_ci,omitempty"`
	// AvgReviewRounds is over the configuration's merged PRs; Runs is its
	// recorded task runs. TokensPerMergedPR is nil when no run of the
	// configuration reported usage: unknown, not zero (#22335).
	AvgReviewRounds   float64  `json:"avg_review_rounds"`
	Runs              int      `json:"runs"`
	TokensPerMergedPR *float64 `json:"tokens_per_merged_pr,omitempty"`
	// Delta is the difference against the executor's solo configuration:
	// merge rate and review rounds as this-minus-solo, tokens per merged PR
	// as this-over-solo. Nil unless both sides meet the sample threshold
	// (#22356 decision); the UI renders "not enough data".
	Delta *effectiveModelsComparisonDelta `json:"delta,omitempty"`
}

// effectiveModelsComparisonDelta is one configuration's difference from its
// executor's solo baseline (#22356).
type effectiveModelsComparisonDelta struct {
	MergeRate       float64 `json:"merge_rate"`
	AvgReviewRounds float64 `json:"avg_review_rounds"`
	// TokensPerMergedPRRatio is this configuration's tokens per merged PR
	// over the solo one's; 0 when either side is unknown.
	TokensPerMergedPRRatio float64 `json:"tokens_per_merged_pr_ratio"`
}

// effectiveModelsExecutorComparison is one executor model's configurations
// side by side (#22335/#22356), grouped per model and effort. Solo is the
// baseline the deltas measure against; it is nil when the executor has no
// non-legacy solo configuration, because a legacy or unknown row is never
// the baseline.
type effectiveModelsExecutorComparison struct {
	Model  string                         `json:"model"`
	Effort string                         `json:"effort,omitempty"`
	Solo   *effectiveModelsComparisonRow  `json:"solo,omitempty"`
	Rows   []effectiveModelsComparisonRow `json:"rows"`
}

// comparisonModeOrder lists the modes in the order the comparison shows
// them: solo first (the baseline), then each assistance, unknown last.
var comparisonModeOrder = map[string]int{
	runModeSolo:           0,
	runModePrewalk:        1,
	runModeAdvisor:        2,
	runModePrewalkAdvisor: 3,
	runModeUnreported:     4,
	runModeUnknown:        5,
}

// effectiveModelsConfigCompare groups a configuration ranking's rows (the
// same aggregateEffectiveConfigurations both endpoints already serve,
// #21933) per executor model and effort, and computes each row's delta
// against its executor's solo configuration (#22356). sample is the same
// rule the rankings applied: both sides of a delta must meet its merged-PR
// minimum before the delta is shown.
func effectiveModelsConfigCompare(cfg contributeEffectiveConfigurations, sample effectiveModelsSample) []effectiveModelsExecutorComparison {
	sample = sample.normalized()
	type group struct {
		effort string
		rows   []contributeEffectiveConfigRow
	}
	groups := map[string][]group{}
	var models []string
	for _, list := range [][]contributeEffectiveConfigRow{cfg.Ranked, cfg.Insufficient} {
		for _, row := range list {
			key := row.Model
			effort := row.ExecutorEffort
			found := false
			for i := range groups[key] {
				if groups[key][i].effort == effort {
					groups[key][i].rows = append(groups[key][i].rows, row)
					found = true
					break
				}
			}
			if !found {
				groups[key] = append(groups[key], group{effort: effort, rows: []contributeEffectiveConfigRow{row}})
				if !containsString(models, key) {
					models = append(models, key)
				}
			}
		}
	}
	sort.Strings(models)
	out := make([]effectiveModelsExecutorComparison, 0, len(models))
	for _, model := range models {
		for _, g := range groups[model] {
			out = append(out, effectiveModelsComparisonForGroup(model, g.effort, g.rows, sample))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].Effort < out[j].Effort
	})
	return out
}

// effectiveModelsComparisonForGroup renders one (model, effort) group.
func effectiveModelsComparisonForGroup(model, effort string, cfgRows []contributeEffectiveConfigRow, sample effectiveModelsSample) effectiveModelsExecutorComparison {
	cmp := effectiveModelsExecutorComparison{Model: model, Effort: effort}
	// The solo baseline: the non-legacy solo configuration with the most
	// PRs. A legacy or unknown row is never the baseline (#22356).
	for _, row := range cfgRows {
		if row.Mode == runModeSolo && !row.Legacy && (cmp.Solo == nil || row.PRs > cmp.Solo.PRs) {
			solo := effectiveModelsComparisonRowFor(row)
			cmp.Solo = &solo
		}
	}
	for _, row := range cfgRows {
		out := effectiveModelsComparisonRowFor(row)
		if cmp.Solo != nil && row.ConfigID != cmp.Solo.ConfigID {
			both := sample.MinMergedPRs <= row.MergedPRs && sample.MinMergedPRs <= cmp.Solo.MergedPRs
			if both {
				delta := effectiveModelsComparisonDelta{
					MergeRate:       out.MergeRate - cmp.Solo.MergeRate,
					AvgReviewRounds: out.AvgReviewRounds - cmp.Solo.AvgReviewRounds,
				}
				if out.TokensPerMergedPR != nil && cmp.Solo.TokensPerMergedPR != nil && *cmp.Solo.TokensPerMergedPR > 0 {
					delta.TokensPerMergedPRRatio = *out.TokensPerMergedPR / *cmp.Solo.TokensPerMergedPR
				}
				out.Delta = &delta
			}
		}
		cmp.Rows = append(cmp.Rows, out)
	}
	sort.SliceStable(cmp.Rows, func(i, j int) bool {
		mi, mj := comparisonModeOrder[cmp.Rows[i].Mode], comparisonModeOrder[cmp.Rows[j].Mode]
		if mi != mj {
			return mi < mj
		}
		if cmp.Rows[i].PRs != cmp.Rows[j].PRs {
			return cmp.Rows[i].PRs > cmp.Rows[j].PRs
		}
		return cmp.Rows[i].Configuration < cmp.Rows[j].Configuration
	})
	return cmp
}

// effectiveModelsComparisonRowFor renders one configuration ranking row in
// the comparison's shape.
func effectiveModelsComparisonRowFor(row contributeEffectiveConfigRow) effectiveModelsComparisonRow {
	out := effectiveModelsComparisonRow{
		ConfigID:        row.ConfigID,
		Configuration:   row.Configuration,
		Mode:            row.Mode,
		Legacy:          row.Legacy,
		PRs:             row.PRs,
		MergedPRs:       row.MergedPRs,
		AvgReviewRounds: row.AvgReviewRounds,
		Runs:            row.RunCount,
	}
	if row.PRs > 0 {
		out.MergeRate = float64(row.MergedPRs) / float64(row.PRs)
		out.MergeRateCI = wilsonCI(row.MergedPRs, row.PRs)
	}
	if row.TokensPerMergedPR != nil {
		perMerged := *row.TokensPerMergedPR
		out.TokensPerMergedPR = &perMerged
	}
	return out
}
