package dashboard

import (
	"sort"
	"strings"
	"time"
)

// ContributorModelRun is one model configuration contributors ran, with the
// run statistics GET /api/contribute/run-stats/models computes for a model.
// The names are as the relay reported them, uncleaned; pkg/issuewriting
// cleans them before any of them reaches a prompt or an issue body.
type ContributorModelRun struct {
	Backend         string
	Model           string
	Effort          string
	Runs            int
	VerifiedPRShare float64
	FailureRate     float64
}

// ContributorModelUse is the contributor data behind
// issues.write_for_floor_tier: the distinct model configurations
// contributors ran inside window in task mode (no role, the runs that pick
// up issues), from the task-run log that GET /api/contribute/run-stats/models
// and the admin MCP's contributor_model_stats_read aggregate, with the same
// run statistics (readTaskRunStatsBy). A configuration is the backend, the
// model and the effort when the record has one, compared
// case-insensitively. The rows are sorted by backend, model and effort; the
// caller ranks and caps them.
//
// A missing log is no runs. An unreadable one is an error, so the caller
// can tell "no runs" from "could not read".
func (s *Server) ContributorModelUse(window time.Duration, now time.Time) ([]ContributorModelRun, error) {
	if s == nil {
		return nil, nil
	}
	ids := map[string]ContributorModelRun{}
	key := func(rec TaskRunRecord) (string, string) {
		if strings.TrimSpace(rec.Role) != "" {
			return "", ""
		}
		backend, model, effort := strings.TrimSpace(rec.Backend), strings.TrimSpace(rec.Model), strings.TrimSpace(rec.Effort)
		k := strings.ToLower(backend + "\x00" + model + "\x00" + effort)
		if _, ok := ids[k]; !ok {
			ids[k] = ContributorModelRun{Backend: backend, Model: model, Effort: effort}
		}
		return k, model
	}
	cutoff := now.UTC().Add(-window).Format(time.RFC3339)
	rows, err := readTaskRunStatsBy(s.statsTaskRunLogPath(), cutoff, key)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]ContributorModelRun, 0, len(keys))
	for _, k := range keys {
		run := ids[k]
		run.Runs = rows[k].Runs
		run.VerifiedPRShare = rows[k].VerifiedPRShare
		run.FailureRate = rows[k].FailureRate
		out = append(out, run)
	}
	return out, nil
}
