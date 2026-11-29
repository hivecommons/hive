package dashboard

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	standbypkg "github.com/hivecommons/hive/pkg/standby"
)

// ContributorTierObservations is the contributor data behind
// issues.write_for_floor_tier: every contributor run in the task-run log
// (the log GET /api/contribute/run-stats/models and the admin MCP's
// contributor_model_stats_read aggregate) inside window, with the capability
// tier its whole configuration (backend, model, effort, advisor model and
// advisor effort) resolves to through hub.standby_model_tiers. A run the
// owner never mapped is TierUnknown, which makes standby.WritingTarget
// write for T3. A missing or unreadable log is no data, which does too.
//
// It reads the mapping and never writes it, and it has nothing to do with
// which contributor may take which item.
func (s *Server) ContributorTierObservations(window time.Duration, now time.Time) []standbypkg.TierObservation {
	if s == nil {
		return nil
	}
	var tiers standbypkg.TierMap
	if s.deps != nil && s.deps.Config != nil {
		tiers = standbyTierMapFromConfig(s.deps.Config.Hub.StandbyModelTiers)
	}
	obs, err := readTaskRunTierObservations(s.statsTaskRunLogPath(), tiers, now.Add(-window))
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("issue tier: contributor task-run log unreadable; writing for T3", "error", err)
		}
		return nil
	}
	return obs
}

// readTaskRunTierObservations reads one observation per run at or after
// cutoff, in log order. A line that does not parse, or names no model, is
// skipped, as the run-stats reader skips it.
func readTaskRunTierObservations(path string, tiers standbypkg.TierMap, cutoff time.Time) ([]standbypkg.TierObservation, error) {
	taskRunMu.Lock()
	data, err := os.ReadFile(path)
	taskRunMu.Unlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []standbypkg.TierObservation
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec TaskRunRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if strings.TrimSpace(rec.Model) == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339, rec.TS)
		if err != nil || at.Before(cutoff) {
			continue
		}
		out = append(out, standbypkg.TierObservation{
			Tier: tiers.Tier(standbypkg.Configuration{
				Backend:         rec.Backend,
				Model:           rec.Model,
				ReasoningEffort: rec.Effort,
				AdvisorModel:    rec.AdvisorModel,
				AdvisorEffort:   rec.AdvisorEffort,
			}),
			At: at,
		})
	}
	return out, nil
}
