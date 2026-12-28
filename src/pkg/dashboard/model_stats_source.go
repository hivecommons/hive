package dashboard

import (
	"net/url"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Whose work the model statistics count: all work, the hive's own agents, or
// contributor relays. ?filter=all|hive|contributor picks it for both PRs by
// model (GET /api/governor/pr-models) and Most effective models (GET
// /api/contribute/effective-models), in the tables and in the verdict summary.
// With filter=hive, ?agent=<name> narrows it to one agent.
//
// A PR is a hive agent's when the relay's own record says it opened the PR for
// an agent. No finished contributor run is not enough: people and contributor
// relays also open PRs without one.

const modelStatsHiveRule = " This view counts only the pull requests this hive's own agents opened, so models are compared with each other on the hive's own work. Those agents share one GitHub account, so the one-contributor rule does not apply."

type modelStatsAgent struct {
	Agent string `json:"agent"`
	PRs   int    `json:"prs"`
}

type modelStatsSource struct {
	Filter string `json:"filter"`
	Agent  string `json:"agent,omitempty"`
	// Agents lists every hive agent with PRs in the window, busiest first,
	// whatever ?agent= picked. Only with filter=hive.
	Agents []modelStatsAgent `json:"agents,omitempty"`

	keep func(ghpkg.PullRequest) bool
}

// modelStatsSourceFor reads ?filter= and ?agent=. runs are the scored runs
// that say which PRs a contributor run produced.
func (s *Server) modelStatsSourceFor(q url.Values, runs []TaskRunRecord) modelStatsSource {
	src := modelStatsSource{Filter: normalizeEffectiveModelsFilter(q.Get("filter"))}
	if src.Filter == effectiveModelsFilterAll {
		return src
	}
	contributorPRs := contributorPRKeysFromRuns(runs)
	isContributor := func(pr ghpkg.PullRequest) bool {
		return pr.OutsideQueue || contributorPRs[effectivePRKey(effectivePRRepo(pr), pr.Number)]
	}
	if src.Filter == effectiveModelsFilterContributor {
		src.keep = isContributor
		return src
	}
	src.Agent = strings.ToLower(strings.TrimSpace(q.Get("agent")))
	opened := func(string, int) bool { return true }
	if s != nil && s.deps != nil && s.deps.GHClient.HasRelayOpenedPRLookup() {
		opened = s.deps.GHClient.RelayOpenedPR
	}
	src.keep = func(pr ghpkg.PullRequest) bool {
		return !isContributor(pr) && opened(effectivePRRepo(pr), pr.Number)
	}
	return src
}

// apply keeps the PRs and runs of the source and, for the hive's own agents,
// fills Agents from the PRs in window. Hive agents have no contributor runs.
func (src *modelStatsSource) apply(prs []ghpkg.PullRequest, runs []TaskRunRecord, window string, now time.Time) ([]ghpkg.PullRequest, []TaskRunRecord) {
	if src.keep == nil {
		return prs, runs
	}
	cutoff := governorPRModelsCutoff(window, now)
	counts := map[string]int{}
	kept := make([]ghpkg.PullRequest, 0, len(prs))
	for _, pr := range prs {
		if !src.keep(pr) {
			continue
		}
		if src.Filter == effectiveModelsFilterHive {
			agent := strings.ToLower(ghpkg.NormalizeAttributionValue(pr.HiveAgent))
			if pr.HiveAttributed && (cutoff.IsZero() || !pr.CreatedAt.Before(cutoff)) {
				counts[agent]++
			}
			if src.Agent != "" && agent != src.Agent {
				continue
			}
		}
		kept = append(kept, pr)
	}
	if src.Filter != effectiveModelsFilterHive {
		return kept, runs
	}
	for agent, n := range counts {
		src.Agents = append(src.Agents, modelStatsAgent{Agent: agent, PRs: n})
	}
	sort.Slice(src.Agents, func(i, j int) bool {
		if src.Agents[i].PRs != src.Agents[j].PRs {
			return src.Agents[i].PRs > src.Agents[j].PRs
		}
		return src.Agents[i].Agent < src.Agents[j].Agent
	})
	return kept, nil
}
