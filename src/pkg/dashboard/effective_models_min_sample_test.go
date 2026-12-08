package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// minSampleFixture: "many-prs" has 6 merged PRs and 1 run, "many-runs" has 2
// merged PRs and 8 runs, "hive-only" has 6 merged PRs and no runs (#22317).
func minSampleFixture(now time.Time) ([]ghpkg.PullRequest, []TaskRunRecord) {
	var prs []ghpkg.PullRequest
	add := func(model string, from, n int) {
		for i := 0; i < n; i++ {
			prs = append(prs, ghpkg.PullRequest{Repo: "org/repo", Number: from + i, URL: "https://github.com/org/repo/pull/" + itoa(from+i), HiveAttributed: true, HiveModel: model, HiveBackend: "copilot", CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: true}})
		}
	}
	add("many-prs", 1, 6)
	add("many-runs", 100, 2)
	add("hive-only", 200, 6)
	runs := []TaskRunRecord{{TS: now.Format(time.RFC3339), Backend: "copilot", Model: "many-prs", Outcome: outcomeCompleted}}
	for i := 0; i < 8; i++ {
		runs = append(runs, TaskRunRecord{TS: now.Format(time.RFC3339), Backend: "copilot", Model: "many-runs", Outcome: outcomeCompleted})
	}
	return prs, runs
}

func rankedModels(rows []contributeEffectiveModelRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Model)
	}
	sort.Strings(out)
	return out
}

func TestEffectiveModelsMinSampleFiltersOnEachBasis(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := minSampleFixture(now)

	merged := effectiveModelsSample{}.withQuery(url.Values{"min_sample": {"5"}, "sample_basis": {"merged_prs"}})
	got := aggregateContributeEffectiveModelsSample(prs, runs, "7d", "all", merged, now, effectiveModelsFailureAttributionAll)
	if m := rankedModels(got.Ranked); strings.Join(m, ",") != "hive-only,many-prs" {
		t.Fatalf("merged_prs basis ranked %v, want hive-only and many-prs", m)
	}
	if got.MinSample != 5 || got.SampleBasis != effectiveModelsBasisMergedPRs || got.SampleFallback || got.HiddenRows != 1 {
		t.Fatalf("merged_prs report = %+v, want 5 / merged_prs / no fallback / 1 hidden", got.effectiveModelsSampleReport)
	}

	byRuns := effectiveModelsSample{}.withQuery(url.Values{"min_sample": {"5"}, "sample_basis": {"runs"}})
	got = aggregateContributeEffectiveModelsSample(prs, runs, "7d", "all", byRuns, now, effectiveModelsFailureAttributionAll)
	if m := rankedModels(got.Ranked); strings.Join(m, ",") != "many-runs" {
		t.Fatalf("runs basis ranked %v, want only many-runs", m)
	}
	for _, row := range got.Ranked {
		if row.RunCount < 5 {
			t.Fatalf("runs basis ranked %s with %d runs, below min_sample 5", row.Model, row.RunCount)
		}
	}
	if got.MinSample != 5 || got.SampleBasis != effectiveModelsBasisRuns || got.SampleFallback || got.HiddenRows != 2 {
		t.Fatalf("runs report = %+v, want 5 / runs / no fallback / 2 hidden", got.effectiveModelsSampleReport)
	}
}

func TestEffectiveModelsRunsBasisFallsBackForHiveAgents(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := minSampleFixture(now)
	byRuns := effectiveModelsSample{MinRuns: 3}.withQuery(url.Values{"min_sample": {"5"}, "sample_basis": {"runs"}})

	// The hive filter never has run data: rank on merged PRs and say so.
	got := aggregateContributeEffectiveModelsSample(prs, runs, "7d", "hive", byRuns, now, effectiveModelsFailureAttributionAll)
	if !got.SampleFallback || got.SampleBasis != effectiveModelsBasisMergedPRs || got.MinSample != got.MinMergedPRs {
		t.Fatalf("hive filter report = %+v, want fallback to merged_prs at min_merged_prs %d", got.effectiveModelsSampleReport, got.MinMergedPRs)
	}
	if m := rankedModels(got.Ranked); strings.Join(m, ",") != "hive-only,many-prs" {
		t.Fatalf("hive fallback ranked %v, want hive-only and many-prs rankable on merged PRs", m)
	}

	// An empty run log falls back the same way on any filter.
	got = aggregateContributeEffectiveModelsSample(prs, nil, "7d", "all", byRuns, now, effectiveModelsFailureAttributionAll)
	if !got.SampleFallback || len(got.Ranked) != 2 {
		t.Fatalf("no-run report = %+v ranked %v, want fallback and two ranked rows", got.effectiveModelsSampleReport, rankedModels(got.Ranked))
	}
}

func TestEffectiveModelsLegacyMinMergedPRsUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := minSampleFixture(now)
	legacy := aggregateContributeEffectiveModels(prs, runs, "7d", "all", 5, now)
	viaQuery := aggregateContributeEffectiveModelsSample(prs, runs, "7d", "all", effectiveModelsSample{}.withQuery(url.Values{"min_merged_prs": {"5"}}), now, effectiveModelsFailureAttributionAll)
	alias := aggregateContributeEffectiveModelsSample(prs, runs, "7d", "all", effectiveModelsSample{}.withQuery(url.Values{"min_sample": {"5"}, "sample_basis": {"merged_prs"}}), now, effectiveModelsFailureAttributionAll)
	for name, got := range map[string]contributeEffectiveModelsResponse{"query": viaQuery, "alias": alias} {
		if got.MinMergedPRs != legacy.MinMergedPRs || strings.Join(rankedModels(got.Ranked), ",") != strings.Join(rankedModels(legacy.Ranked), ",") || len(got.Insufficient) != len(legacy.Insufficient) {
			t.Fatalf("%s: min_merged_prs %d ranked %v, want legacy %d ranked %v", name, got.MinMergedPRs, rankedModels(got.Ranked), legacy.MinMergedPRs, rankedModels(legacy.Ranked))
		}
	}
	if legacy.SampleBasis != effectiveModelsBasisMergedPRs || legacy.MinSample != 5 || legacy.SampleFallback {
		t.Fatalf("legacy report = %+v, want merged_prs at 5 without fallback", legacy.effectiveModelsSampleReport)
	}
}

func writeMinSampleRunLog(t *testing.T, s *Server, runs []TaskRunRecord) {
	t.Helper()
	dir := t.TempDir()
	s.SetContributorsDir(dir)
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	}
	var lines []byte
	for _, rec := range runs {
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, line...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, taskRunLogFileName), lines, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Both endpoints take the same request parameters and agree on which rows
// rank and on the applied sample rule.
func TestEffectiveModelsEndpointsAgreeOnMinSample(t *testing.T) {
	now := time.Now().UTC()
	prs, runs := minSampleFixture(now)
	s := covApiServer(t)
	writeMinSampleRunLog(t, s, runs)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{PRs: ghpkg.PRResult{Attributed: prs}}}

	for _, query := range []string{"min_sample=5&sample_basis=runs", "min_sample=5&sample_basis=merged_prs", "min_merged_prs=5", "min_merged_prs=1"} {
		rec := httptest.NewRecorder()
		s.handleContributeEffectiveModels(rec, httptest.NewRequest(http.MethodGet, "/api/contribute/effective-models?window=all&"+query, nil))
		var contrib contributeEffectiveModelsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &contrib); err != nil {
			t.Fatalf("%s: decode contribute: %v", query, err)
		}
		rec = httptest.NewRecorder()
		s.handleGovernorPRModels(rec, httptest.NewRequest(http.MethodGet, "/api/governor/pr-models?window=all&"+query, nil))
		var gov governorPRModelsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &gov); err != nil {
			t.Fatalf("%s: decode governor: %v", query, err)
		}
		var govRanked []string
		for _, b := range gov.Buckets {
			if b.Effectiveness.Eligible {
				govRanked = append(govRanked, b.Model)
			}
		}
		sort.Strings(govRanked)
		if strings.Join(govRanked, ",") != strings.Join(rankedModels(contrib.Ranked), ",") {
			t.Fatalf("%s: governor ranked %v, contribute ranked %v", query, govRanked, rankedModels(contrib.Ranked))
		}
		if gov.effectiveModelsSampleReport != contrib.effectiveModelsSampleReport || gov.MinMergedPRs != contrib.MinMergedPRs {
			t.Fatalf("%s: governor report %+v (min_merged_prs %d), contribute %+v (%d)", query, gov.effectiveModelsSampleReport, gov.MinMergedPRs, contrib.effectiveModelsSampleReport, contrib.MinMergedPRs)
		}
	}

	// The governor honours the request, not just the env/default.
	rec := httptest.NewRecorder()
	s.handleGovernorPRModels(rec, httptest.NewRequest(http.MethodGet, "/api/governor/pr-models?window=all&min_sample=5&sample_basis=runs", nil))
	if body := rec.Body.String(); !strings.Contains(body, `"sample_basis":"runs"`) || !strings.Contains(body, `"hidden_rows":2`) {
		t.Fatalf("governor body missing runs basis report: %s", body)
	}
}
