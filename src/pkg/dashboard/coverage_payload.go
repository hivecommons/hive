package dashboard

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Coverage payloads for the Overview's quality-coverage tiles. The types and
// their builders live here, beside the collector in per_repo_coverage.go,
// rather than in server.go and status_builder.go: those files are over the
// go-file-size ratchet baseline (#29117) and may not grow, and the coverage
// payloads are one feature — the primary repo's badge figure
// (FrontendOverviewCoverage) and the per-repo map (FrontendPerRepoCoverage)
// — so they belong together, beside the scan that fills them.

type FrontendOverviewCoverage struct {
	Coverage int    `json:"coverage"`
	Target   int    `json:"target"`
	Source   string `json:"source"`
	Repo     string `json:"repo,omitempty"`
	// Status names the badge's degraded state ("unknown", "stale" or
	// "unreadable") when the badge could be read but carried no coverage
	// percentage (#28644). Empty means Coverage holds a real reading.
	Status string `json:"status,omitempty"`
}

// FrontendPerRepoCoverage is one watched repo's row of the per-repo quality
// coverage map: the measured percentage (nil when the repo has no readable
// measurement), the floor it is judged against, when it was measured, where
// the figure came from, and why nothing could be read when nothing could.
type FrontendPerRepoCoverage struct {
	Coverage     *float64 `json:"coverage,omitempty"`
	Target       int      `json:"target"`
	LastMeasured string   `json:"lastMeasured,omitempty"`
	Source       string   `json:"source,omitempty"`
	Status       string   `json:"status,omitempty"`
	Reason       string   `json:"reason,omitempty"`
}

// buildOverviewCoverage builds the Overview tile's coverage payload from the
// quality agent's metrics. A measured reading carries the percentage; a
// degraded one (the badge's "unknown"/"stale" message, or an unreadable
// badge, #28644) keeps the tile with that status instead of letting it
// silently vanish, so a reader can tell a lost measurement from a feature
// that was never configured. nil — no tile at all — only when no badge is
// configured.
func buildOverviewCoverage(agentMetrics map[string]any, cfg *config.Config) *FrontendOverviewCoverage {
	quality, _ := agentMetrics[qualityAgentName].(map[string]any)
	if quality == nil {
		return nil
	}
	target, ok := overviewMetricInt(quality["coverageTarget"])
	if !ok || target <= 0 {
		target = coverageTarget
	}
	source, _ := quality["coverageSource"].(string)
	if strings.TrimSpace(source) == "" {
		source = qualityCoverageSource
	}
	coverage, hasCoverage := overviewMetricInt(quality["coverage"])
	if !hasCoverage {
		status, _ := quality[coverageStatusKey].(string)
		status = strings.TrimSpace(status)
		if status == "" {
			return nil
		}
		return &FrontendOverviewCoverage{
			Target: target,
			Source: source,
			Repo:   overviewCoverageRepo(cfg),
			Status: status,
		}
	}
	return &FrontendOverviewCoverage{
		Coverage: coverage,
		Target:   target,
		Source:   source,
		Repo:     overviewCoverageRepo(cfg),
	}
}

// ---- payload assembly --------------------------------------------------------

// buildPerRepoCoverage projects the quality agent's per-repo coverage
// metrics onto the /api/status payload map. Every watched repo keeps a row:
// an unmeasured one carries no coverage figure and its reason, which the UI
// renders as "no coverage reporting" rather than a fake number.
func buildPerRepoCoverage(agentMetrics map[string]any, cfg *config.Config) map[string]FrontendPerRepoCoverage {
	quality, _ := agentMetrics[qualityAgentName].(map[string]any)
	if quality == nil {
		return nil
	}
	raw, _ := quality[perRepoCoverageKey].(map[string]any)
	if len(raw) == 0 {
		return nil
	}
	target := perRepoCoverageTarget()
	out := make(map[string]FrontendPerRepoCoverage, len(raw))
	for repo, entry := range raw {
		fields, _ := entry.(map[string]any)
		if fields == nil {
			continue
		}
		row := FrontendPerRepoCoverage{
			Target: target,
			Status: perRepoString(fields["status"]),
			Reason: perRepoString(fields["reason"]),
			Source: perRepoString(fields["source"]),
		}
		if pct := perRepoFloat(fields["coverage"]); pct != nil {
			row.Coverage = pct
		}
		if measured := perRepoString(fields["lastMeasured"]); measured != "" {
			row.LastMeasured = measured
			// Re-stamp at assembly: staleness was judged when the entry was
			// measured, so a last-good figure the fail-soft path keeps serving
			// must still flip to "stale" once it ages past the window — the
			// value and date stay, the status is what the tile renders.
			if t := perRepoParseTime(measured); !t.IsZero() && time.Since(t) > perRepoCoverageStaleWindow {
				row.Status = "stale"
			}
		}
		out[repo] = row
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// perRepoReposOrder lists the payload's perRepoCoverage rows in display
// order: measured repos weakest-first (the repo furthest below the floor
// leads), then unmeasured repos alphabetically — the gaps the section exists
// to expose.
func perRepoReposOrder(rows map[string]FrontendPerRepoCoverage) []string {
	measured := make([]string, 0, len(rows))
	unmeasured := make([]string, 0, len(rows))
	for repo, row := range rows {
		if row.Coverage != nil {
			measured = append(measured, repo)
		} else {
			unmeasured = append(unmeasured, repo)
		}
	}
	sort.Slice(measured, func(i, j int) bool {
		a, b := rows[measured[i]], rows[measured[j]]
		if a.Coverage != nil && b.Coverage != nil && *a.Coverage != *b.Coverage {
			return *a.Coverage < *b.Coverage
		}
		return measured[i] < measured[j]
	})
	sort.Strings(unmeasured)
	return append(measured, unmeasured...)
}

// perRepoString reads a metrics field that may have round-tripped JSON.
func perRepoString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// perRepoFloat reads a numeric metrics field that may have round-tripped
// JSON (float64 after a disk reload, json.Number under some decoders).
func perRepoFloat(v any) *float64 {
	switch n := v.(type) {
	case float64:
		return &n
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return &f
		}
	case int:
		f := float64(n)
		return &f
	}
	return nil
}
