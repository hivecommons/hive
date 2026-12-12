package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// verifiedEffortDefault bounds a Copilot SDK default by successful catalog
// observations, not the age of the run log. No default is backdated or extended
// beyond its last confirmation. Configurable defaults on other backends must
// come from the relay's per-run evidence, never this hive's current config.
type verifiedEffortDefault struct {
	Model   string    `json:"model"`
	Effort  string    `json:"effort"`
	From    time.Time `json:"from"`
	Through time.Time `json:"through"`
}

func recordVerifiedEffortDefaults(previous cliModelCacheEntry, r cliModelResult, at time.Time) []verifiedEffortDefault {
	out := slices.Clone(previous.effortDefaults)
	if !at.After(previous.at) {
		return out
	}
	for _, model := range r.models {
		effort := r.defaultReasoningEfforts[model]
		if !concreteModelStatsEffort(effort) || !slices.Contains(r.reasoningEfforts[model], effort) {
			continue
		}
		extended := false
		for i := range out {
			p := &out[i]
			if p.Model == model && p.Effort == effort && p.Through.Equal(previous.at) &&
				at.Sub(previous.at) <= cliModelLastGoodTTL {
				p.Through = at
				extended = true
				break
			}
		}
		if !extended {
			out = append(out, verifiedEffortDefault{Model: model, Effort: effort, From: at, Through: at})
		}
	}
	return out
}

func concreteModelStatsEffort(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "", "unknown", effortLegacyDefaultEffort, effortSourceLegacyDefault:
		return false
	}
	return true
}

func sameEffortModel(backend, a, b string) bool {
	if strings.EqualFold(backend, "copilot") {
		a, b = crux.CanonicalizeCopilotModel(a), crux.CanonicalizeCopilotModel(b)
	}
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func verifiedRunDefault(periods []verifiedEffortDefault, rec TaskRunRecord, rc RunConfig) string {
	if !strings.EqualFold(rc.Backend, "copilot") || !(rec.DurationS > 0) {
		return ""
	}
	end, err := time.Parse(time.RFC3339, rec.TS)
	if err != nil {
		return ""
	}
	for _, p := range periods {
		if sameEffortModel(rc.Backend, p.Model, rc.ExecutorModel) &&
			!end.After(p.Through) && rec.DurationS <= end.Sub(p.From).Seconds() {
			return p.Effort
		}
	}
	return ""
}

// modelStatsEfforts makes a read-time projection for rankings only. Copies of
// both records and configurations keep the stored configuration identity and
// run history untouched; runConfigID itself still compares effort verbatim.
// Only a literal default placeholder is inferred. Missing effort stays unknown.
func (s *Server) modelStatsEfforts(prs []ghpkg.PullRequest, runs []TaskRunRecord) ([]ghpkg.PullRequest, []TaskRunRecord) {
	var periods []verifiedEffortDefault
	if s != nil && s.cliModels != nil {
		s.cliModels.mu.Lock()
		periods = slices.Clone(s.cliModels.lastGood["copilot"].effortDefaults)
		s.cliModels.mu.Unlock()
	}
	projected := slices.Clone(runs)
	for i, rec := range runs {
		rc := rec.EffectiveRunConfig()
		if !strings.EqualFold(strings.TrimSpace(rc.ExecutorEffort), effortLegacyDefaultEffort) {
			continue
		}
		if !strings.EqualFold(rec.Backend, rc.Backend) || !sameEffortModel(rc.Backend, rc.ExecutorModel, rec.Model) {
			continue
		}
		effort, source := "", effortSourceInferredDefault
		// The relay may already have read the CLI's actual config/session
		// while the configured RunConfig still says "default".
		if concreteModelStatsEffort(rec.Effort) && effortSourceOfClass(rec) != effortSourceUnknown {
			effort, source = rec.Effort, effortSourceOfClass(rec)
		} else if strings.EqualFold(strings.TrimSpace(rec.Effort), effortLegacyDefaultEffort) {
			effort = verifiedRunDefault(periods, rec, rc)
		}
		if effort == "" {
			continue
		}
		rc.ExecutorEffort = effort
		rc = rc.finalize()
		projected[i].RunConfig = &rc
		projected[i].Effort, projected[i].EffortSource = effort, source
	}
	// Match the effort split's PR numerator to its producing run. A trailer
	// alone cannot prove when a CLI started, so it cannot infer a default.
	byPR := map[string]TaskRunRecord{}
	for _, rec := range projected {
		if !rec.PRVerified {
			continue
		}
		repo, number := parsePRURL(rec.PRURL)
		if repo == "" || number == 0 {
			continue
		}
		key := effectivePRKey(repo, number)
		if previous, ok := byPR[key]; !ok || previous.TS <= rec.TS {
			byPR[key] = rec
		}
	}
	prCopies := slices.Clone(prs)
	for i, pr := range prs {
		if !strings.EqualFold(strings.TrimSpace(pr.HiveEffort), effortLegacyDefaultEffort) {
			continue
		}
		rec, ok := byPR[effectivePRKey(effectivePRRepo(pr), pr.Number)]
		rc := rec.EffectiveRunConfig()
		if ok && effortSourceOfClass(rec) != effortSourceUnknown && strings.EqualFold(pr.HiveBackend, rc.Backend) &&
			sameEffortModel(rc.Backend, pr.HiveModel, rc.ExecutorModel) && concreteModelStatsEffort(rc.ExecutorEffort) {
			prCopies[i].HiveEffort = rc.ExecutorEffort
		}
	}
	return prCopies, projected
}

func modelStatsEffortLabel(effort string, inferredRuns int) string {
	effort = governorPRModelEffortKey(effort)
	if effort == effortLegacyDefaultEffort || effort == effortSourceLegacyDefault {
		return "default (unverified)"
	}
	if inferredRuns > 0 && concreteModelStatsEffort(effort) {
		return effort + " · default"
	}
	return effort
}
