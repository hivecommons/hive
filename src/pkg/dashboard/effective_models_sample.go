package dashboard

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	effectiveModelsMinRunsEnv = "HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_RUNS"
	effectiveModelsMaxSample  = 1000

	// effectiveModelsBasisMergedPRs and effectiveModelsBasisRuns are the
	// ?sample_basis= values: what ?min_sample= counts (#22317).
	effectiveModelsBasisMergedPRs = "merged_prs"
	effectiveModelsBasisRuns      = "runs"
)

// effectiveModelsSample is the minimum evidence a row needs before the
// effectiveness rank ranks it (hivecommons/hive#21606): merged PRs (default
// 5) and recorded task runs (default 0, so nothing changes until an operator
// sets it). A row under either minimum goes to "Not enough data yet".
//
// Basis picks what the threshold counts (#22317): "merged_prs" (the default,
// and the only basis before ?sample_basis= existed) gates on MinMergedPRs
// plus MinRuns; "runs" gates on MinSampleRuns recorded runs (and MinRuns)
// alone. Fallback is set when the runs basis was asked for but the active
// filter has no run data (hive agents never have contributor runs), so the
// rows were ranked on merged PRs instead.
type effectiveModelsSample struct {
	MinMergedPRs  int
	MinRuns       int
	Basis         string
	MinSampleRuns int
	Fallback      bool
}

// effectiveModelsSampleReport is the applied sample rule as both
// /api/contribute/effective-models and /api/governor/pr-models report it
// (#22317): the threshold, the basis it counts, whether the runs basis fell
// back to merged PRs, and how many attributed rows the threshold kept out of
// the rank.
type effectiveModelsSampleReport struct {
	MinSample      int    `json:"min_sample,omitempty"`
	SampleBasis    string `json:"sample_basis,omitempty"`
	SampleFallback bool   `json:"sample_fallback,omitempty"`
	HiddenRows     int    `json:"hidden_rows,omitempty"`
}

// effectiveModelsSample resolves the minimums: the saved
// dashboard.effective_models value, then the environment, then the default.
func (s *Server) effectiveModelsSample() effectiveModelsSample {
	var saved config.DashboardEffectiveModelsConfig
	if s != nil && s.deps != nil && s.deps.Config != nil {
		saved = s.deps.Config.Dashboard.EffectiveModels
	}
	return effectiveModelsSampleFor(saved)
}

func effectiveModelsSampleFor(saved config.DashboardEffectiveModelsConfig) effectiveModelsSample {
	sample := effectiveModelsSample{MinMergedPRs: saved.MinMergedPRs, MinRuns: saved.MinRuns}
	if sample.MinMergedPRs <= 0 {
		sample.MinMergedPRs = effectiveModelsMinMergedPRs()
	}
	if sample.MinRuns <= 0 {
		sample.MinRuns = effectiveModelsMinRunsFromEnv()
	}
	return sample.normalized()
}

func effectiveModelsMinRunsFromEnv() int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(effectiveModelsMinRunsEnv))); err == nil && n >= 0 && n <= effectiveModelsMaxSample {
		return n
	}
	return 0
}

// withQuery applies the request overrides shared by
// /api/contribute/effective-models and /api/governor/pr-models:
// ?min_sample= with ?sample_basis=runs|merged_prs, the legacy
// ?min_merged_prs= (an alias for min_sample on the merged_prs basis) and
// ?min_runs=. Out-of-range values and unknown bases are ignored.
func (sample effectiveModelsSample) withQuery(q url.Values) effectiveModelsSample {
	if basis := strings.ToLower(strings.TrimSpace(q.Get("sample_basis"))); basis == effectiveModelsBasisRuns || basis == effectiveModelsBasisMergedPRs {
		sample.Basis = basis
	}
	if n, err := strconv.Atoi(q.Get("min_merged_prs")); err == nil && n >= 1 && n <= effectiveModelsMaxSample {
		sample.MinMergedPRs = n
	}
	if n, err := strconv.Atoi(q.Get("min_sample")); err == nil && n >= 1 && n <= effectiveModelsMaxSample {
		if sample.Basis == effectiveModelsBasisRuns {
			sample.MinSampleRuns = n
		} else {
			sample.MinMergedPRs = n
		}
	}
	if n, err := strconv.Atoi(q.Get("min_runs")); err == nil && n >= 0 && n <= effectiveModelsMaxSample {
		sample.MinRuns = n
	}
	return sample.normalized()
}

func (sample effectiveModelsSample) normalized() effectiveModelsSample {
	if sample.MinMergedPRs < 1 {
		sample.MinMergedPRs = effectiveModelsDefaultMinMergedPRs
	}
	sample.MinMergedPRs = min(sample.MinMergedPRs, effectiveModelsMaxSample)
	sample.MinRuns = max(0, min(sample.MinRuns, effectiveModelsMaxSample))
	if sample.Basis != effectiveModelsBasisRuns {
		sample.Basis = effectiveModelsBasisMergedPRs
	}
	if sample.MinSampleRuns < 1 {
		sample.MinSampleRuns = effectiveModelsDefaultMinMergedPRs
	}
	sample.MinSampleRuns = min(sample.MinSampleRuns, effectiveModelsMaxSample)
	return sample
}

// resolved applies the runs-basis fallback: when no row of runStats has a
// recorded run (the hive filter, or an empty run log), the runs basis cannot
// rank anything, so the rows are ranked on merged PRs and Fallback says so.
func (sample effectiveModelsSample) resolved(runStats map[string]*effectiveRunStats) effectiveModelsSample {
	sample = sample.normalized()
	if sample.Basis != effectiveModelsBasisRuns {
		return sample
	}
	for _, st := range runStats {
		if st != nil && st.Runs > 0 {
			return sample
		}
	}
	sample.Basis = effectiveModelsBasisMergedPRs
	sample.Fallback = true
	return sample
}

// threshold is the minimum the basis counts: merged PRs or recorded runs.
func (sample effectiveModelsSample) threshold() int {
	if sample.Basis == effectiveModelsBasisRuns {
		return sample.MinSampleRuns
	}
	return sample.MinMergedPRs
}

// report is the applied rule for a response; hiddenRows is filled by the
// caller that ranked the rows.
func (sample effectiveModelsSample) report(hiddenRows int) effectiveModelsSampleReport {
	return effectiveModelsSampleReport{MinSample: sample.threshold(), SampleBasis: sample.Basis, SampleFallback: sample.Fallback, HiddenRows: hiddenRows}
}

// ranks reports whether row has enough evidence to be ranked. Unattributed
// rows (model unknown) are listed but never ranked. On the merged_prs basis a
// row needs MinMergedPRs merged PRs and MinRuns runs; after a fallback the
// run minimum is dropped, since the filter has no runs to count. On the runs
// basis it needs max(MinSampleRuns, MinRuns) runs.
func (sample effectiveModelsSample) ranks(row contributeEffectiveModelRow) bool {
	if row.Unattributed {
		return false
	}
	if sample.Basis == effectiveModelsBasisRuns {
		return row.RunCount >= max(sample.MinSampleRuns, sample.MinRuns)
	}
	if sample.Fallback {
		return row.MergedPRs >= sample.MinMergedPRs
	}
	return row.MergedPRs >= sample.MinMergedPRs && row.RunCount >= sample.MinRuns
}

// dashboardEffectiveModelsPayload is dashboard.effective_models as the
// Settings dialog reads and writes it: the SAVED values, 0 meaning "use the
// environment or the default".
type dashboardEffectiveModelsPayload struct {
	MinMergedPRs *int `json:"min_merged_prs"`
	MinRuns      *int `json:"min_runs"`
	// HalfLifeDays is the default recency half-life behind the score
	// (#22346): 0 keeps weighting off.
	HalfLifeDays *int `json:"half_life_days"`
	// RouterAliases replaces the whole map when present; an empty map clears
	// it. Left out of the response when no alias is saved.
	RouterAliases *map[string]string `json:"router_aliases,omitempty"`
}

func dashboardEffectiveModelsResponse(cfg *config.Config) dashboardEffectiveModelsPayload {
	return dashboardEffectiveModelsSaved(cfg.Dashboard.EffectiveModels)
}

func dashboardEffectiveModelsSaved(saved config.DashboardEffectiveModelsConfig) dashboardEffectiveModelsPayload {
	out := dashboardEffectiveModelsPayload{MinMergedPRs: &saved.MinMergedPRs, MinRuns: &saved.MinRuns, HalfLifeDays: &saved.HalfLifeDays}
	if len(saved.RouterAliases) > 0 {
		out.RouterAliases = &saved.RouterAliases
	}
	return out
}

// applyDashboardEffectiveModelsSettings copies the fields present in body onto
// next, refusing values outside 0..1000 (half_life_days outside 0..365).
func applyDashboardEffectiveModelsSettings(next *config.DashboardConfig, body *dashboardEffectiveModelsPayload) error {
	if body == nil {
		return nil
	}
	for name, v := range map[string]*int{"min_merged_prs": body.MinMergedPRs, "min_runs": body.MinRuns} {
		if v != nil && (*v < 0 || *v > effectiveModelsMaxSample) {
			return fmt.Errorf("dashboard.effective_models.%s must be between 0 and %d (0 uses the default)", name, effectiveModelsMaxSample)
		}
	}
	if body.HalfLifeDays != nil && (*body.HalfLifeDays < 0 || *body.HalfLifeDays > effectiveModelsHalfLifeMaxDays) {
		return fmt.Errorf("dashboard.effective_models.half_life_days must be between 0 and %d (0 keeps recency weighting off)", effectiveModelsHalfLifeMaxDays)
	}
	if body.RouterAliases != nil {
		aliases, err := cleanRouterAliases(*body.RouterAliases)
		if err != nil {
			return err
		}
		next.EffectiveModels.RouterAliases = aliases
	}
	if body.MinMergedPRs != nil {
		next.EffectiveModels.MinMergedPRs = *body.MinMergedPRs
	}
	if body.MinRuns != nil {
		next.EffectiveModels.MinRuns = *body.MinRuns
	}
	if body.HalfLifeDays != nil {
		next.EffectiveModels.HalfLifeDays = *body.HalfLifeDays
	}
	return nil
}
