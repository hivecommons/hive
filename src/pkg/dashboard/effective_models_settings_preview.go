package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// handleEffectiveModelsSettingsPreview applies the Settings patch to a copy and
// compares verdicts without publishing any of the proposed configuration.
func (s *Server) handleEffectiveModelsSettingsPreview(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var patch dashboardEffectiveModelsPayload
	fields := map[string]**int{
		"min_merged_prs": &patch.MinMergedPRs,
		"min_runs":       &patch.MinRuns,
		"half_life_days": &patch.HalfLifeDays,
	}
	for key, values := range r.URL.Query() {
		if key == "router_aliases" && len(values) == 1 {
			aliases := map[string]string{}
			if err := json.Unmarshal([]byte(values[0]), &aliases); err != nil {
				jsonError(w, "router_aliases must be a JSON object of alias to model", http.StatusBadRequest)
				return
			}
			patch.RouterAliases = &aliases
			continue
		}
		field, ok := fields[key]
		if !ok || len(values) != 1 {
			jsonError(w, fmt.Sprintf("invalid preview parameter %q", key), http.StatusBadRequest)
			return
		}
		n, err := strconv.Atoi(values[0])
		if err != nil {
			jsonError(w, fmt.Sprintf("%s must be an integer", key), http.StatusBadRequest)
			return
		}
		*field = &n
	}
	saved := s.deps.Config.Dashboard.EffectiveModels
	next := config.DashboardConfig{EffectiveModels: saved}
	if err := applyDashboardEffectiveModelsSettings(&next, &patch); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	before, after := effectiveModelsSampleFor(saved), effectiveModelsSampleFor(next.EffectiveModels)
	effects := []string{fmt.Sprintf("Effective minimums: %d → %d merged PRs; %d → %d runs.", before.MinMergedPRs, after.MinMergedPRs, before.MinRuns, after.MinRuns)}
	if after.MinRuns > 0 {
		effects = append(effects, "Hive-agent PRs have no contributor runs: rows made up only of hive-agent PRs will not be ranked with a non-zero run minimum.")
	}
	if saved.HalfLifeDays != next.EffectiveModels.HalfLifeDays {
		effects = append(effects, "Recency weighting changes detailed effectiveness scores, not the verdict summary.")
	}
	if patch.RouterAliases != nil {
		effects = append(effects, "Router aliases change which model runs and pull requests count for, old ones included. This preview does not project the verdict changes they cause.")
	}
	for _, window := range []string{governorPRModelsWindow7d, governorPRModelsWindow30d, governorPRModelsWindowAll} {
		start := len(effects)
		if before != after {
			resp, prs, runs := s.buildGovernorPRModels(url.Values{"window": {window}})
			facts := collectPRModelSummaryFacts(prs, runs, window, time.Now())
			current := buildGovernorPRModelsSummaryFacts(resp, facts, before)
			proposed := buildGovernorPRModelsSummaryFacts(resp, facts, after)
			effects = appendModelVerdictChanges(effects, current, proposed)
		}
		if start == len(effects) && patch.RouterAliases == nil {
			effects = append(effects, window+": no verdict changes.")
		}
	}
	jsonResponse(w, map[string]any{"effective_models": dashboardEffectiveModelsSaved(saved), "effects": effects})
}

func appendModelVerdictChanges(effects []string, before, after governorPRModelsSummary) []string {
	verdicts := make(map[string]string, len(before.Rows))
	for _, row := range before.Rows {
		verdicts[row.Model] = row.Verdict
	}
	for _, row := range after.Rows {
		previous := verdicts[row.Model]
		if previous == row.Verdict {
			continue
		}
		line := fmt.Sprintf("%s: %s: %s → %s", after.Window, row.Model, modelVerdictLabel(previous), modelVerdictLabel(row.Verdict))
		if row.Verdict == prModelVerdictInsufficient {
			if row.MergedPRs < after.MinMergedPRs {
				line += fmt.Sprintf(" (%d of %d merged PRs)", row.MergedPRs, after.MinMergedPRs)
			} else {
				line += " (" + row.Reason + ")"
			}
		}
		effects = append(effects, line)
	}
	return effects
}

func modelVerdictLabel(verdict string) string {
	switch verdict {
	case prModelVerdictGood:
		return "Good"
	case prModelVerdictMixed:
		return "Mixed"
	case prModelVerdictPoor:
		return "Poor"
	case prModelVerdictInsufficient:
		return "Not enough data"
	}
	return verdict
}
