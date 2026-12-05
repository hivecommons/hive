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
)

// effectiveModelsSample is the minimum evidence a row needs before the
// effectiveness rank ranks it (hivecommons/hive#21606): merged PRs (default
// 5) and recorded task runs (default 0, so nothing changes until an operator
// sets it). A row under either minimum goes to "Not enough data yet".
type effectiveModelsSample struct {
	MinMergedPRs int
	MinRuns      int
}

// effectiveModelsSample resolves the minimums: the saved
// dashboard.effective_models value, then the environment, then the default.
func (s *Server) effectiveModelsSample() effectiveModelsSample {
	sample := effectiveModelsSample{MinMergedPRs: effectiveModelsMinMergedPRs(), MinRuns: effectiveModelsMinRunsFromEnv()}
	if s != nil && s.deps != nil && s.deps.Config != nil {
		saved := s.deps.Config.Dashboard.EffectiveModels
		if saved.MinMergedPRs > 0 {
			sample.MinMergedPRs = saved.MinMergedPRs
		}
		if saved.MinRuns > 0 {
			sample.MinRuns = saved.MinRuns
		}
	}
	return sample.normalized()
}

func effectiveModelsMinRunsFromEnv() int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(effectiveModelsMinRunsEnv))); err == nil && n >= 0 && n <= effectiveModelsMaxSample {
		return n
	}
	return 0
}

// withQuery applies the ?min_merged_prs= and ?min_runs= overrides of
// /api/contribute/effective-models; out-of-range values are ignored.
func (sample effectiveModelsSample) withQuery(q url.Values) effectiveModelsSample {
	if n, err := strconv.Atoi(q.Get("min_merged_prs")); err == nil && n >= 1 && n <= effectiveModelsMaxSample {
		sample.MinMergedPRs = n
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
	return sample
}

// ranks reports whether row has enough evidence to be ranked. Unattributed
// rows (model unknown) are listed but never ranked.
func (sample effectiveModelsSample) ranks(row contributeEffectiveModelRow) bool {
	return !row.Unattributed && row.MergedPRs >= sample.MinMergedPRs && row.RunCount >= sample.MinRuns
}

// dashboardEffectiveModelsPayload is dashboard.effective_models as the
// Settings dialog reads and writes it: the SAVED values, 0 meaning "use the
// environment or the default".
type dashboardEffectiveModelsPayload struct {
	MinMergedPRs *int `json:"min_merged_prs"`
	MinRuns      *int `json:"min_runs"`
}

func dashboardEffectiveModelsResponse(cfg *config.Config) dashboardEffectiveModelsPayload {
	minMerged, minRuns := cfg.Dashboard.EffectiveModels.MinMergedPRs, cfg.Dashboard.EffectiveModels.MinRuns
	return dashboardEffectiveModelsPayload{MinMergedPRs: &minMerged, MinRuns: &minRuns}
}

// applyDashboardEffectiveModelsSettings copies the fields present in body onto
// next, refusing values outside 0..1000.
func applyDashboardEffectiveModelsSettings(next *config.DashboardConfig, body *dashboardEffectiveModelsPayload) error {
	if body == nil {
		return nil
	}
	for name, v := range map[string]*int{"min_merged_prs": body.MinMergedPRs, "min_runs": body.MinRuns} {
		if v != nil && (*v < 0 || *v > effectiveModelsMaxSample) {
			return fmt.Errorf("dashboard.effective_models.%s must be between 0 and %d (0 uses the default)", name, effectiveModelsMaxSample)
		}
	}
	if body.MinMergedPRs != nil {
		next.EffectiveModels.MinMergedPRs = *body.MinMergedPRs
	}
	if body.MinRuns != nil {
		next.EffectiveModels.MinRuns = *body.MinRuns
	}
	return nil
}
