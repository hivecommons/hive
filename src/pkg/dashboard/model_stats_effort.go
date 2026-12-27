package dashboard

import (
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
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
	confirmed := s.confirmedRouterAliases()
	applyConfirmedRouterAliasRuns(projected, confirmed)
	// Router aliases (#23362): rank by the resolved upstream, or keep an
	// unresolved alias in its own bucket. Copies only; stored runs untouched.
	// The split and configuration rows key on RunConfig.ExecutorModel, which
	// a contributor run records as the alias, so that copy is rewritten too.
	for i, rec := range projected {
		statsModel := routerAliasStatsModel(rec)
		projected[i].Model = statsModel
		if rec.RunConfig == nil || statsModel == rec.Model {
			continue
		}
		rc := *rec.RunConfig
		if strings.EqualFold(strings.TrimSpace(rc.ExecutorModel), strings.TrimSpace(rec.Model)) {
			rc.ExecutorModel = statsModel
			rc = rc.finalize()
			projected[i].RunConfig = &rc
		}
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
	// The PR trailer carries only the alias; its producing run knows whether
	// that alias resolved (#23362), or whether the hub was told where its
	// model came from at all (#23794).
	needProfiles := false
	for i, pr := range prCopies {
		if pr.OutsideQueue && !pr.HiveAttributed {
			needProfiles = true
			continue
		}
		if rec, ok := byPR[effectivePRKey(effectivePRRepo(pr), pr.Number)]; ok {
			if unconcreteModelSource(rec.ModelSource) {
				prCopies[i].HiveModel = routerAliasStatsModel(rec)
			}
		} else if pr.HiveAttributed {
			needProfiles = true
		}
	}
	if needProfiles {
		applyContributorProfileModelProjection(prCopies, byPR, listContributorProfiles())
	}
	applyConfirmedRouterAliasPRs(prs, prCopies, byPR, confirmed)
	return prCopies, projected
}

// applyContributorProfileModelProjection maps out-of-queue PRs (and
// trailer-attributed PRs whose producing run is absent) onto the unresolved
// router-alias bucket when the PR author's registered contributor profile uses
// a router alias, and guarantees an out-of-queue PR never carries a concrete
// model (#24055).
func applyContributorProfileModelProjection(prCopies []ghpkg.PullRequest, byPR map[string]TaskRunRecord, profiles []ContributorProfile) {
	byLogin := make(map[string]ContributorProfile, len(profiles))
	for _, p := range profiles {
		if login := strings.ToLower(strings.TrimSpace(p.GitHubUsername)); login != "" {
			byLogin[login] = p
		}
	}
	for i, pr := range prCopies {
		authorKey := strings.ToLower(strings.TrimSpace(pr.Author))
		prof, hasProf := byLogin[authorKey]
		isRouterAlias := hasProf && normalizeModelSource(prof.ModelSource) == modelSourceRouterAlias
		if pr.OutsideQueue && !pr.HiveAttributed {
			if isRouterAlias {
				prCopies[i].HiveModel = modelStatsUnresolvedAlias
			} else {
				prCopies[i].HiveModel = ""
			}
			continue
		}
		if pr.HiveAttributed && isRouterAlias {
			if _, ok := byPR[effectivePRKey(effectivePRRepo(pr), pr.Number)]; !ok &&
				strings.EqualFold(strings.TrimSpace(pr.HiveModel), strings.TrimSpace(prof.Model)) {
				prCopies[i].HiveModel = modelStatsUnresolvedAlias
			}
		}
	}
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

// modelStatsUnresolvedAlias is the model id of the bucket that holds runs
// whose model is a router alias with no recorded upstream
// (hivecommons/hive#23356, #23362). It is its own bucket and never a
// concrete model: an alias name says nothing about the model that answered.
const modelStatsUnresolvedAlias = "router-alias-unresolved"

// modelStatsUnresolvedAliasLabel is the human-readable label for the
// unresolved router-alias bucket in dashboard panels (hivecommons/hive#24055).
const modelStatsUnresolvedAliasLabel = "router alias (model not resolved)"

// modelStatsUnknownSource is the model id of the bucket that holds runs whose
// relay sent no recognized model_source (hivecommons/hive#23794): the hub
// stored "unknown", so the model name is not evidence of a concrete model
// (an older relay reports a router alias this way). Runs recorded before the
// hub stored provenance at all carry an empty source and keep their model.
const modelStatsUnknownSource = "model-source-unknown"

// unattributedStatsModel reports whether a canonical model id names no
// concrete model, so its row is listed but never ranked.
func unattributedStatsModel(model string) bool {
	return model == modelfamily.Unknown || model == modelStatsUnresolvedAlias || model == modelStatsUnknownSource
}

// unconcreteModelSource reports whether a stored model_source means the
// reported model is not a concrete model: a router alias, or a source the hub
// recorded as unknown. An empty source (a record older than the field) is not.
func unconcreteModelSource(source string) bool {
	if strings.TrimSpace(source) == "" {
		return false
	}
	switch normalizeModelSource(source) {
	case modelSourceRouterAlias, modelSourceUnknown:
		return true
	}
	return false
}

// routerAliasStatsModel is the model a run counts under in rankings. A router
// alias with a recorded upstream counts under that resolved model; one without
// goes to the unresolved bucket. A run whose stored source is unknown goes to
// the unknown-source bucket (#23794). Any other run keeps its reported model.
// The source is read as stored, never inferred from the alias spelling.
func routerAliasStatsModel(rec TaskRunRecord) string {
	if !unconcreteModelSource(rec.ModelSource) {
		return rec.Model
	}
	if normalizeModelSource(rec.ModelSource) == modelSourceUnknown {
		return modelStatsUnknownSource
	}
	if resolved := strings.TrimSpace(rec.ResolvedModel); resolved != "" {
		return resolved
	}
	return modelStatsUnresolvedAlias
}
