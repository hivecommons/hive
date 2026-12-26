package dashboard

import (
	"fmt"
	"strings"
	"unicode"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

const (
	routerAliasesMax      = 100
	routerAliasNameMaxLen = 200
)

// confirmedRouterAliases is dashboard.effective_models.router_aliases keyed by
// lower-case alias: the models an owner says their router aliases serve.
func (s *Server) confirmedRouterAliases() map[string]string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	saved := s.deps.Config.Dashboard.EffectiveModels.RouterAliases
	out := make(map[string]string, len(saved))
	for alias, model := range saved {
		alias, model = routerAliasKey(alias), strings.TrimSpace(model)
		if alias != "" && model != "" {
			out[alias] = model
		}
	}
	return out
}

func routerAliasKey(alias string) string { return strings.ToLower(strings.TrimSpace(alias)) }

// applyConfirmedRouterAliasRuns fills the upstream model of runs whose alias an
// owner confirmed. A model the relay recorded always wins. runs is the
// rankings' own copy; the stored history is not touched.
func applyConfirmedRouterAliasRuns(runs []TaskRunRecord, confirmed map[string]string) {
	for i, rec := range runs {
		if strings.TrimSpace(rec.ResolvedModel) != "" || strings.TrimSpace(rec.ModelSource) == "" ||
			normalizeModelSource(rec.ModelSource) != modelSourceRouterAlias {
			continue
		}
		if model := confirmed[routerAliasKey(rec.Model)]; model != "" {
			runs[i].ResolvedModel = model
		}
	}
}

// applyConfirmedRouterAliasPRs does the same for PRs left in the unresolved
// bucket because their run is no longer in the log. original holds the PRs as
// attributed, whose trailer still names the alias.
func applyConfirmedRouterAliasPRs(original, projected []ghpkg.PullRequest, confirmed map[string]string) {
	for i, pr := range original {
		if !pr.HiveAttributed || projected[i].HiveModel != modelStatsUnresolvedAlias {
			continue
		}
		if model := confirmed[routerAliasKey(pr.HiveModel)]; model != "" {
			projected[i].HiveModel = model
		}
	}
}

// cleanRouterAliases checks a router_aliases map from the Settings dialog and
// returns it trimmed.
func cleanRouterAliases(in map[string]string) (map[string]string, error) {
	const key = "dashboard.effective_models.router_aliases"
	if len(in) > routerAliasesMax {
		return nil, fmt.Errorf("%s takes at most %d aliases", key, routerAliasesMax)
	}
	out := make(map[string]string, len(in))
	seen := make(map[string]bool, len(in))
	for alias, model := range in {
		alias, model = strings.TrimSpace(alias), strings.TrimSpace(model)
		if !validRouterAliasName(alias) || !validRouterAliasName(model) {
			return nil, fmt.Errorf("%s: %q = %q needs an alias and a model, each without spaces and at most %d characters", key, alias, model, routerAliasNameMaxLen)
		}
		if unattributedStatsModel(modelfamily.Canonical(model)) {
			return nil, fmt.Errorf("%s: %q does not name a model", key, model)
		}
		if seen[routerAliasKey(alias)] {
			return nil, fmt.Errorf("%s: alias %q is listed twice", key, alias)
		}
		seen[routerAliasKey(alias)] = true
		out[alias] = model
	}
	return out, nil
}

func validRouterAliasName(v string) bool {
	return v != "" && len(v) <= routerAliasNameMaxLen &&
		!strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}
