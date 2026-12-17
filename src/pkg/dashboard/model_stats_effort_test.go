package dashboard

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

func effortDefaultCatalog(effort string) cliModelResult {
	return cliModelResult{
		models:                  []string{"gpt-5.6-luna"},
		reasoningEfforts:        map[string][]string{"gpt-5.6-luna": {"low", "medium", "high"}},
		defaultReasoningEfforts: map[string]string{"gpt-5.6-luna": effort},
	}
}

func effortDefaultRun(backend, effort string, end time.Time) TaskRunRecord {
	rc := RunConfig{
		Version: runConfigVersion, Backend: backend, ExecutorModel: "gpt-5.6-luna", ExecutorEffort: effort,
		Prewalk: RunConfigRole{State: roleStateDisabled}, Advisor: RunConfigRole{State: roleStateDisabled},
	}.finalize()
	return TaskRunRecord{
		TS: end.Format(time.RFC3339), DurationS: 60, Backend: backend, Model: rc.ExecutorModel,
		Effort: effort, RunConfig: &rc, Outcome: outcomeCompleted, PRVerified: true,
	}
}

func TestModelStatsVerifiedDefaultsGroupWithoutRewritingHistory(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cache := newLastGoodTestCache(t, &now)
	cache.set("copilot", effortDefaultCatalog("medium"))
	now = now.Add(3 * time.Minute)
	cache.set("copilot", effortDefaultCatalog("medium"))
	s := &Server{cliModels: cache}
	runs := []TaskRunRecord{
		effortDefaultRun("copilot", "medium", now.Add(-time.Minute)),
		effortDefaultRun("copilot", "default", now.Add(-time.Minute)),
	}
	runs[0].EffortSource = effortSourceExplicitOverride
	var prs []ghpkg.PullRequest
	for i := range runs {
		runs[i].PRURL = fmt.Sprintf("https://github.com/org/repo/pull/%d", i+1)
		prs = append(prs, ghpkg.PullRequest{
			Repo: "org/repo", Number: i + 1, HiveAttributed: true,
			HiveModel: runs[i].Model, HiveBackend: "copilot", HiveEffort: runs[i].Effort,
			CreatedAt: now.Add(-time.Minute), MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: true},
		})
	}
	beforeRuns, _ := json.Marshal(runs)
	beforePRs, _ := json.Marshal(prs)
	defaultID := runs[1].RunConfig.ID
	if defaultID == runs[0].RunConfig.ID {
		t.Fatal("stored default and explicit configuration identities must differ")
	}
	projectedPRs, projectedRuns := s.modelStatsEfforts(prs, runs)
	if projectedRuns[1].Effort != "medium" || projectedRuns[1].EffortSource != effortSourceInferredDefault {
		t.Fatalf("default projection = %+v", projectedRuns[1])
	}
	sample := effectiveModelsSample{MinMergedPRs: 2}
	opts := effectiveModelsOptions{GroupBy: effectiveModelsGroupModelEffortConfig, Now: now}
	ranked, insufficient := effectiveModelsSplitRows(projectedPRs, projectedRuns, "all", "all", sample, now, effectiveModelsFailureAttributionModel, opts)
	if len(ranked) != 1 || len(insufficient) != 0 {
		t.Fatalf("expected one ranked combined row, got ranked=%+v insufficient=%+v", ranked, insufficient)
	}
	if row := ranked[0]; row.MergedPRs != 2 || row.RunCount != 2 || row.InferredRuns != 1 || row.EffortLabel != "medium · default" {
		t.Fatalf("split row = %+v", row)
	}
	configs := aggregateEffectiveConfigurations(projectedPRs, projectedRuns, "all", "all", sample, now, effectiveModelsFailureAttributionModel)
	if len(configs.Ranked) != 1 || configs.Ranked[0].InferredRuns != 1 {
		t.Fatalf("configuration ranking = %+v", configs)
	}
	resp := aggregateGovernorPRModels(projectedPRs, "all", now)
	applyGovernorPRModelConfigurations(&resp, projectedPRs, projectedRuns, sample, now, effectiveModelsFailureAttributionModel)
	summary := buildGovernorPRModelsSummary(resp, sample)
	if len(summary.Rows) != 1 || summary.Rows[0].Effort != "medium" ||
		summary.Rows[0].EffortLabel != "medium · default" || summary.Rows[0].MergedPRs != 2 || summary.Rows[0].InferredRuns != 1 ||
		summary.Rows[0].Verdict == prModelVerdictInsufficient {
		t.Fatalf("verdict rows = %+v", summary.Rows)
	}
	for _, filter := range []string{effortSourceFilterMeasured, effortSourceFilterAll} {
		applyGovernorPRModelEffortEffectiveness(&resp, projectedRuns, sample, effectiveModelsFailureAttributionModel, filter)
		if len(resp.Buckets[0].Efforts) != 1 {
			t.Fatalf("%s: effort rows = %+v", filter, resp.Buckets[0].Efforts)
		}
		row := resp.Buckets[0].Efforts[0]
		wantRuns, wantInferred := 1, 0
		if filter == effortSourceFilterAll {
			wantRuns, wantInferred = 2, 1
		}
		if row.Effectiveness.RunCount != wantRuns || row.InferredRuns != wantInferred || row.Merged != 2 {
			t.Fatalf("%s: effort ranking = %+v, effectiveness = %+v", filter, row, row.Effectiveness)
		}
	}
	unverifiedPRs, unverifiedRuns := (*Server)(nil).modelStatsEfforts(prs, runs)
	separate, underSample := effectiveModelsSplitRows(unverifiedPRs, unverifiedRuns, "all", "all", sample, now, effectiveModelsFailureAttributionModel, opts)
	if len(separate) != 0 || len(underSample) != 2 {
		t.Fatalf("unverified default must stay separate: ranked=%+v insufficient=%+v", separate, underSample)
	}
	labels := map[string]string{}
	for _, row := range underSample {
		labels[row.Effort] = row.EffortLabel
	}
	if labels["default"] != "default (unverified)" || labels["medium"] != "medium" {
		t.Fatalf("unverified split labels = %v", labels)
	}
	afterRuns, _ := json.Marshal(runs)
	afterPRs, _ := json.Marshal(prs)
	if string(beforeRuns) != string(afterRuns) || string(beforePRs) != string(afterPRs) ||
		runConfigID(*runs[1].RunConfig) != defaultID {
		t.Fatal("read-time grouping changed stored input or configuration identity")
	}
}

func TestModelStatsDefaultRequiresEvidenceForBackendModelAndPeriod(t *testing.T) {
	from := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	through := from.Add(3 * time.Minute)
	s := &Server{cliModels: &cliModelCache{lastGood: map[string]cliModelCacheEntry{
		"copilot": {effortDefaults: []verifiedEffortDefault{{Model: "gpt-5.6-luna", Effort: "medium", From: from, Through: through}}},
	}}}
	for _, tc := range []struct {
		name string
		edit func(*TaskRunRecord)
	}{
		{"before verification", func(r *TaskRunRecord) { r.TS = from.Add(-time.Minute).Format(time.RFC3339) }},
		{"started before verification", func(r *TaskRunRecord) { r.DurationS = 121 }},
		{"after verification", func(r *TaskRunRecord) { r.TS = through.Add(time.Second).Format(time.RFC3339) }},
		{"missing duration", func(r *TaskRunRecord) { r.DurationS = 0 }},
		{"bad timestamp", func(r *TaskRunRecord) { r.TS = "not-a-time" }},
		{"another model", func(r *TaskRunRecord) { r.Model, r.RunConfig.ExecutorModel = "other", "other" }},
		{"planner is not executor", func(r *TaskRunRecord) { r.Model = "planner" }},
		{"mismatched backend", func(r *TaskRunRecord) { r.Backend = "omp" }},
		{"agy", func(r *TaskRunRecord) { r.Backend, r.RunConfig.Backend = "agy", "agy" }},
		{"omp", func(r *TaskRunRecord) { r.Backend, r.RunConfig.Backend = "omp", "omp" }},
		{"codex", func(r *TaskRunRecord) { r.Backend, r.RunConfig.Backend = "codex", "codex" }},
		{"claude", func(r *TaskRunRecord) { r.Backend, r.RunConfig.Backend = "claude", "claude" }},
		{"no effort recorded", func(r *TaskRunRecord) { r.Effort, r.RunConfig.ExecutorEffort = "", "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := effortDefaultRun("copilot", "default", from.Add(2*time.Minute))
			tc.edit(&rec)
			_, got := s.modelStatsEfforts(nil, []TaskRunRecord{rec})
			if !reflect.DeepEqual(got[0], rec) {
				t.Fatalf("unverifiable record was changed: %+v", got[0])
			}
			label := modelStatsEffortLabel(got[0].EffectiveRunConfig().ExecutorEffort, 0)
			want := "default (unverified)"
			if tc.name == "no effort recorded" {
				want = "unknown"
			}
			if label != want {
				t.Fatalf("label = %q, want %q", label, want)
			}
		})
	}
	// No producing run, no inference from a PR creation time.
	prs := []ghpkg.PullRequest{{HiveBackend: "copilot", HiveModel: "gpt-5.6-luna", HiveEffort: "default", CreatedAt: from.Add(time.Minute)}}
	got, _ := s.modelStatsEfforts(prs, nil)
	if !reflect.DeepEqual(prs, got) {
		t.Fatal("trailer-only PR default was inferred")
	}
	prs[0].Repo, prs[0].Number = "org/repo", 1
	unsourced := effortDefaultRun("copilot", "high", from.Add(time.Minute))
	unsourced.PRURL = "https://github.com/org/repo/pull/1"
	got, _ = s.modelStatsEfforts(prs, []TaskRunRecord{unsourced})
	if got[0].HiveEffort != "default" {
		t.Fatal("an unsourced producing run resolved a PR default")
	}
}

func TestModelStatsUsesRunLocalConfiguredDefault(t *testing.T) {
	for _, tc := range []struct{ backend, effort string }{{"agy", "low"}, {"omp", "high"}, {"codex", "high"}} {
		t.Run(tc.backend, func(t *testing.T) {
			rec := effortDefaultRun(tc.backend, "default", time.Now())
			rec.Effort, rec.EffortSource = tc.effort, effortSourceInferredDefault
			_, got := (*Server)(nil).modelStatsEfforts(nil, []TaskRunRecord{rec})
			if rc := got[0].EffectiveRunConfig(); rc.ExecutorEffort != tc.effort || got[0].EffortSource != effortSourceInferredDefault {
				t.Fatalf("run-local default not respected: %+v", got[0])
			}
			rec.EffortSource = ""
			_, unknown := (*Server)(nil).modelStatsEfforts(nil, []TaskRunRecord{rec})
			if unknown[0].EffectiveRunConfig().ExecutorEffort != "default" {
				t.Fatal("unsourced value resolved a configured default")
			}
		})
	}
}

func TestVerifiedEffortDefaultHistorySurvivesRestartAndBoundsChanges(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	start := now
	c := newLastGoodTestCache(t, &now)
	c.set("copilot", effortDefaultCatalog("medium"))
	now = now.Add(time.Hour)
	c.set("copilot", effortDefaultCatalog("medium"))
	for _, kind := range []string{"fallback", "degraded", "stale"} {
		now = now.Add(time.Minute)
		r := effortDefaultCatalog("medium")
		r.fallback, r.degraded, r.stale = kind == "fallback", kind == "degraded", kind == "stale"
		c.set("copilot", r)
		if got := c.lastGood["copilot"].effortDefaults[0].Through; !got.Equal(start.Add(time.Hour)) {
			t.Fatalf("%s extended verification to %v", kind, got)
		}
	}
	now = now.Add(time.Minute)
	c.set("copilot", effortDefaultCatalog("high"))
	now = now.Add(time.Minute)
	c.set("copilot", effortDefaultCatalog("high"))
	history := c.lastGood["copilot"].effortDefaults
	if len(history) != 2 || !history[0].From.Equal(start) || !history[0].Through.Equal(start.Add(time.Hour)) ||
		history[1].Effort != "high" {
		t.Fatalf("history = %+v", history)
	}
	run := effortDefaultRun("copilot", "default", now)
	if got := verifiedRunDefault(history, run, *run.RunConfig); got != "high" {
		t.Fatalf("new verified default = %q, want high, not medium", got)
	}
	run.DurationS = 120
	if got := verifiedRunDefault(history, run, *run.RunConfig); got != "" {
		t.Fatalf("run crossing the default change resolved to %q", got)
	}
	reloaded := newCLIModelCacheAt(func() time.Time { return now })
	if !reflect.DeepEqual(reloaded.lastGood["copilot"].effortDefaults, history) {
		t.Fatalf("verification history lost on restart: %+v", reloaded.lastGood["copilot"])
	}
	now = now.Add(cliModelLastGoodTTL + time.Minute)
	reloaded.set("copilot", effortDefaultCatalog("high"))
	if len(reloaded.lastGood["copilot"].effortDefaults) != 3 {
		t.Fatal("catalog gap must start a new verification period")
	}
	now = now.Add(time.Minute)
	reloaded.set("copilot", effortDefaultCatalog(""))
	now = now.Add(time.Minute)
	reloaded.set("copilot", effortDefaultCatalog("high"))
	if len(reloaded.lastGood["copilot"].effortDefaults) != 4 {
		t.Fatal("missing default metadata must break continuity")
	}
}

func TestModelStatsRouterAliasesStayOutOfConcreteRankings(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	mk := func(n int, source, resolved string) (TaskRunRecord, ghpkg.PullRequest) {
		rec := TaskRunRecord{
			TS: now.Format(time.RFC3339), Backend: "claude", Model: "my-router-alias",
			ModelSource: source, ResolvedModel: resolved, DurationS: 60, PRVerified: true,
			PRURL: fmt.Sprintf("https://github.com/org/repo/pull/%d", n),
		}
		pr := ghpkg.PullRequest{Repo: "org/repo", Number: n, HiveAttributed: true, HiveModel: "my-router-alias", HiveBackend: "claude"}
		return rec, pr
	}
	resolvedRun, resolvedPR := mk(1, modelSourceRouterAlias, "claude-opus-5.5")
	unresolvedRun, unresolvedPR := mk(2, modelSourceRouterAlias, "")
	directRun, directPR := mk(3, modelSourceObserved, "")
	runs := []TaskRunRecord{resolvedRun, unresolvedRun, directRun}
	prs := []ghpkg.PullRequest{resolvedPR, unresolvedPR, directPR}
	gotPRs, gotRuns := (*Server)(nil).modelStatsEfforts(prs, runs)
	if gotRuns[0].Model != "claude-opus-5.5" || gotPRs[0].HiveModel != "claude-opus-5.5" {
		t.Fatalf("resolved alias should count under its upstream: %+v %+v", gotRuns[0], gotPRs[0])
	}
	if gotRuns[1].Model != modelStatsUnresolvedAlias || gotPRs[1].HiveModel != modelStatsUnresolvedAlias {
		t.Fatalf("unresolved alias should use its own bucket: %+v %+v", gotRuns[1], gotPRs[1])
	}
	if gotRuns[2].Model != "my-router-alias" || gotPRs[2].HiveModel != "my-router-alias" {
		t.Fatalf("direct model must be untouched: %+v %+v", gotRuns[2], gotPRs[2])
	}
	if runs[1].Model != "my-router-alias" {
		t.Fatal("stored run must not be rewritten")
	}
	if !unattributedStatsModel(modelStatsUnresolvedAlias) || unattributedStatsModel("claude-opus-5.5") {
		t.Fatal("only the unresolved bucket is unattributed")
	}
}

func TestLiteLLMProxyConfigCountsInPRStatsAndRankings(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	var prs []ghpkg.PullRequest
	var runs []TaskRunRecord
	for n := 1; n <= 2; n++ {
		prs = append(prs, ghpkg.PullRequest{
			Repo: "org/repo", Number: n, HiveAttributed: true, HiveBackend: "litellm",
			HiveModel: "team/glm", CreatedAt: now, MergedAt: now,
		})
		runs = append(runs, TaskRunRecord{
			Backend: "litellm", Model: "team/glm", ModelSource: modelSourceRouterAlias,
			TS: now.Format(time.RFC3339), DurationS: 60, Outcome: outcomeCompleted,
			PRVerified: true, PRURL: fmt.Sprintf("https://github.com/org/repo/pull/%d", n),
		})
	}
	runs[0].ResolvedModel, runs[0].ResolvedModelSource = "openai/glm-5.3", "proxy_config"

	projectedPRs, projectedRuns := (*Server)(nil).modelStatsEfforts(prs, runs)
	buckets := aggregateGovernorPRModels(projectedPRs, "30d", now).Buckets
	counts := map[string]int{}
	for _, bucket := range buckets {
		if bucket.Backend != "litellm" {
			t.Errorf("attribution lost LiteLLM setup: %+v", bucket)
		}
		counts[bucket.Model] += bucket.PRs
	}
	if len(counts) != 2 || counts["glm-5.3"] != 1 || counts[modelStatsUnresolvedAlias] != 1 {
		t.Fatalf("PRs by model = %v, want one GLM PR and one unresolved PR", counts)
	}

	ranking := aggregateContributeEffectiveModels(projectedPRs, projectedRuns, "30d", "", 1, now)
	if len(ranking.Ranked) != 1 || ranking.Ranked[0].Model != "glm-5.3" || ranking.Ranked[0].MergedPRs != 1 {
		t.Fatalf("ranked = %+v, want a GLM row for the one resolved PR", ranking.Ranked)
	}
}

// TestModelStatsUnknownSourceStaysOutOfConcreteRankings: a run whose relay
// sent no recognized model_source is stored as unknown and counts in its own
// unattributed bucket, never under the reported name (hivecommons/hive#23794).
// A record older than the field (empty source) keeps its model.
func TestModelStatsUnknownSourceStaysOutOfConcreteRankings(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	mk := func(n int, source string) (TaskRunRecord, ghpkg.PullRequest) {
		rec := TaskRunRecord{
			TS: now.Format(time.RFC3339), Backend: "omp", Model: "9router/hive-free",
			ModelSource: source, DurationS: 60, PRVerified: true,
			PRURL: fmt.Sprintf("https://github.com/org/repo/pull/%d", n),
		}
		pr := ghpkg.PullRequest{Repo: "org/repo", Number: n, HiveAttributed: true, HiveModel: "9router/hive-free", HiveBackend: "omp"}
		return rec, pr
	}
	unknownRun, unknownPR := mk(1, modelSourceUnknown)
	legacyRun, legacyPR := mk(2, "")
	gotPRs, gotRuns := (*Server)(nil).modelStatsEfforts([]ghpkg.PullRequest{unknownPR, legacyPR}, []TaskRunRecord{unknownRun, legacyRun})
	if gotRuns[0].Model != modelStatsUnknownSource || gotPRs[0].HiveModel != modelStatsUnknownSource {
		t.Fatalf("unknown-source run should use its own bucket: %+v %+v", gotRuns[0], gotPRs[0])
	}
	if gotRuns[1].Model != "9router/hive-free" || gotPRs[1].HiveModel != "9router/hive-free" {
		t.Fatalf("a record older than model_source must keep its model: %+v %+v", gotRuns[1], gotPRs[1])
	}
	if !unattributedStatsModel(modelStatsUnknownSource) {
		t.Fatal("the unknown-source bucket must be unattributed")
	}
}

func TestModelStatsRouterAliasesRewriteRunConfigExecutor(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	mk := func(n int, resolved string) (TaskRunRecord, ghpkg.PullRequest) {
		rc := RunConfig{
			Version: 1, Backend: "claude", ExecutorModel: "my-router-alias", ExecutorEffort: "high",
			Prewalk: RunConfigRole{State: roleStateDisabled}, Advisor: RunConfigRole{State: roleStateDisabled},
		}.finalize()
		rec := TaskRunRecord{
			TS: now.Format(time.RFC3339), Backend: "claude", Model: "my-router-alias", Effort: "high",
			ModelSource: modelSourceRouterAlias, ResolvedModel: resolved, DurationS: 60, PRVerified: true,
			PRURL: fmt.Sprintf("https://github.com/org/repo/pull/%d", n), RunConfig: &rc,
		}
		pr := ghpkg.PullRequest{Repo: "org/repo", Number: n, HiveAttributed: true, HiveModel: "my-router-alias", HiveBackend: "claude", HiveEffort: "high"}
		return rec, pr
	}
	resolvedRun, resolvedPR := mk(1, "claude-opus-5.5")
	unresolvedRun, unresolvedPR := mk(2, "")
	storedID := resolvedRun.RunConfig.ID
	runs := []TaskRunRecord{resolvedRun, unresolvedRun}
	prs := []ghpkg.PullRequest{resolvedPR, unresolvedPR}
	gotPRs, gotRuns := (*Server)(nil).modelStatsEfforts(prs, runs)
	byPR := runConfigsByPR(gotRuns)
	for i, want := range []string{"claude-opus-5.5", modelStatsUnresolvedAlias} {
		if got := gotRuns[i].EffectiveRunConfig().ExecutorModel; got != want {
			t.Fatalf("run %d RunConfig executor = %q, want %q", i, got, want)
		}
		if got := effectiveSplitRunConfig(gotRuns[i]).ExecutorModel; got != foldModelSpelling(want) {
			t.Fatalf("run %d split executor = %q, want %q", i, got, want)
		}
		if got := effectiveConfigRow(groupedRunConfig(gotRuns[i].EffectiveRunConfig())).Model; got != modelfamily.Canonical(want) {
			t.Fatalf("run %d configuration row model = %q, want %q", i, got, want)
		}
		if got := prRunConfig(gotPRs[i], byPR).ExecutorModel; got != foldModelSpelling(want) {
			t.Fatalf("PR %d configuration executor = %q, want %q", i, got, want)
		}
		if effectiveSplitRunKey(gotRuns[i]) != effectiveSplitPRKey(gotPRs[i], byPR) {
			t.Fatalf("run %d and its PR must share a split row", i)
		}
	}
	if gotRuns[0].RunConfig.ID == storedID {
		t.Fatal("rewritten configuration must get its own identity")
	}
	if runs[0].RunConfig.ExecutorModel != "my-router-alias" || runs[0].RunConfig.ID != storedID {
		t.Fatal("stored RunConfig must not be rewritten")
	}
}
