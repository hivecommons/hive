package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// usageRun builds one run record with per-role usage (#22331 family). A
// verified run names PR #1 so the configuration split joins it to the PR.
func usageRun(user, model string, verified bool, usage *RunUsage) TaskRunRecord {
	rec := TaskRunRecord{
		TS:         time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).Format(time.RFC3339),
		Username:   user,
		Backend:    "omp",
		Model:      model,
		Outcome:    outcomeCompleted,
		PRVerified: verified,
		Usage:      usage,
	}
	// The WS record sites derive the per-role totals from the detailed
	// report (#22335 reads them); mirror that here so the row's total
	// fields and the detailed columns reconcile as in production.
	rec.TokenUsage = runTokenUsageOf(nil, usage)
	if verified {
		rec.PRURL = "https://github.com/org/repo/pull/1"
	}
	return rec
}

// #22334/#22353: the token and cost columns split executor, prewalk and
// advisor, sum to the total, and derive cost only for priced models.
func TestEffectiveModelsUsageColumns(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs := []ghpkg.PullRequest{
		{Repo: "org/repo", Number: 1, HiveAttributed: true, HiveModel: "claude-opus-5", HiveBackend: "omp", CreatedAt: now, MergedAt: now},
		{Repo: "org/repo", Number: 2, HiveAttributed: true, HiveModel: "claude-opus-5", HiveBackend: "omp", CreatedAt: now, MergedAt: now},
	}
	runs := []TaskRunRecord{
		usageRun("alice", "claude-opus-5", true, &RunUsage{
			Executor: &RunRoleUsage{Input: 100000, Output: 20000},
			Prewalk:  &RunRoleUsage{Input: 10000, Output: 1000},
			Advisor:  &RunRoleUsage{Input: 5000, Output: 500},
		}),
		usageRun("alice", "claude-opus-5", true, &RunUsage{
			Executor: &RunRoleUsage{Input: 200000, Output: 40000},
		}),
		// No usage reported: lowers coverage only, contributes no zeros.
		usageRun("bob", "claude-opus-5", false, nil),
	}
	got := aggregateContributeEffectiveModels(prs, runs, "7d", "all", 1, now)
	if len(got.Ranked) != 1 {
		t.Fatalf("ranked = %d, want 1", len(got.Ranked))
	}
	row := got.Ranked[0]
	if row.UsageKnownRuns != 2 {
		t.Fatalf("usage_known_runs = %d, want 2", row.UsageKnownRuns)
	}
	if row.UsageCoverage != float64(2)/float64(3) {
		t.Fatalf("usage_coverage = %v, want 2/3", row.UsageCoverage)
	}
	// Medians over the runs that reported: the executor reported 120000 and
	// 240000 total tokens, so the median is the mean of the two.
	if row.MedianTokensPerRun == nil {
		t.Fatal("median_tokens_per_run must be present when usage was reported")
	}
	med := row.MedianTokensPerRun
	if med.Executor != 180000 || med.Prewalk != 11000 || med.Advisor != 5500 {
		t.Fatalf("median role tokens = %+v", med)
	}
	if med.Total != (136500+240000)/2 {
		t.Fatalf("median total = %d, want the median of 136500 and 240000", med.Total)
	}
	// The row's per-role totals and tokens-per-merged-PR (#22335 fields)
	// reconcile with the detailed report: executor 360000, prewalk 11000,
	// advisor 5500, over 2 merged PRs.
	if row.TokenUsage == nil {
		t.Fatal("token_usage must be present when usage was reported")
	}
	if row.TokenUsage.Executor != 360000 || row.TokenUsage.Prewalk != 11000 || row.TokenUsage.Advisor != 5500 {
		t.Fatalf("token_usage = %+v", row.TokenUsage)
	}
	if row.TokensPerMergedPR == nil || *row.TokensPerMergedPR != float64(376500)/2 {
		t.Fatalf("tokens_per_merged_pr = %v, want 188250", row.TokensPerMergedPR)
	}
	// claude-opus-5 is priced, but the prewalk and advisor role models are
	// unknown on these records (no RunConfig), so cost stays unknown.
	if row.CostPerMergedPRUSD != nil {
		t.Fatalf("cost must stay unknown without role models, got %+v", row.CostPerMergedPRUSD)
	}
}

// #22334 acceptance: token and cost fields are nil (rendered unknown) when no
// run in the row reported usage, never 0.
func TestEffectiveModelsUsageColumnsUnknownWithoutUsage(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs := []ghpkg.PullRequest{
		{Repo: "org/repo", Number: 1, HiveAttributed: true, HiveModel: "claude-opus-5", HiveBackend: "omp", CreatedAt: now, MergedAt: now},
	}
	runs := []TaskRunRecord{usageRun("alice", "claude-opus-5", true, nil)}
	got := aggregateContributeEffectiveModels(prs, runs, "7d", "all", 1, now)
	row := got.Ranked[0]
	if row.UsageKnownRuns != 0 || row.UsageCoverage != 0 {
		t.Fatalf("usage counts = %d/%v, want 0/0", row.UsageKnownRuns, row.UsageCoverage)
	}
	if row.MedianTokensPerRun != nil || row.TokensPerMergedPR != nil || row.CostPerMergedPRUSD != nil {
		t.Fatalf("token and cost columns must be unknown without usage, got %+v", row.effectiveModelUsageColumns)
	}
}

// #22334: cost is derived per role from the model that role ran, so a priced
// executor with an unpriced advisor keeps cost unknown rather than silently
// pricing the advisor's tokens at the executor's rate.
func TestEffectiveModelsUsageCostNeedsEveryRolePriced(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	rc := RunConfig{
		Version:       1,
		Backend:       "omp",
		ExecutorModel: "claude-opus-5",
		Prewalk:       RunConfigRole{State: roleStateEnabled, Model: "ollama/qwen3.6-35b-a3b-text:64k"},
		Advisor:       RunConfigRole{State: roleStateEnabled, Model: "claude-sonnet-5"},
	}.finalize()
	rec := usageRun("alice", "claude-opus-5", true, &RunUsage{
		Executor: &RunRoleUsage{Input: 1000000, Output: 100000},
		Prewalk:  &RunRoleUsage{Input: 100000, Output: 10000},
		Advisor:  &RunRoleUsage{Input: 100000, Output: 10000},
	})
	rec.RunConfig = &rc
	prs := []ghpkg.PullRequest{
		{Repo: "org/repo", Number: 1, HiveAttributed: true, HiveModel: "claude-opus-5", HiveBackend: "omp", CreatedAt: now, MergedAt: now},
	}
	got := aggregateContributeEffectiveModels(prs, []TaskRunRecord{rec}, "7d", "all", 1, now)
	row := got.Ranked[0]
	if row.TokensPerMergedPR == nil {
		t.Fatal("tokens must be present")
	}
	if row.CostPerMergedPRUSD != nil {
		t.Fatalf("an unpriced prewalk model must leave cost unknown, got %+v", row.CostPerMergedPRUSD)
	}

	// Swap the prewalk to a priced model: cost appears, split by role.
	priced := rc
	priced.Prewalk = RunConfigRole{State: roleStateEnabled, Model: "claude-sonnet-5"}
	priced = priced.finalize()
	rec.RunConfig = &priced
	got = aggregateContributeEffectiveModels(prs, []TaskRunRecord{rec}, "7d", "all", 1, now)
	row = got.Ranked[0]
	if row.CostPerMergedPRUSD == nil {
		t.Fatal("cost must be derived when every role model is priced")
	}
	cost := row.CostPerMergedPRUSD
	// claude-opus-5: 1M input + 100k output = $15 + $0.5; the prewalk and
	// advisor (claude-sonnet-5) each ran 100k input + 10k output.
	if cost.Executor <= 0 || cost.Prewalk <= 0 || cost.Advisor <= 0 {
		t.Fatalf("cost roles must all be positive: %+v", cost)
	}
	if cost.Total < cost.Executor || cost.Total < cost.Prewalk+cost.Advisor {
		t.Fatalf("cost roles must sum into the total: %+v", cost)
	}
}

// #22334: model-only and per-configuration rows reconcile - the same run
// lands once in each, with the same usage columns.
func TestEffectiveModelsUsageModelAndConfigRowsReconcile(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	rc := RunConfig{
		Version:       1,
		Backend:       "omp",
		ExecutorModel: "claude-opus-5",
		Advisor:       RunConfigRole{State: roleStateEnabled, Model: "claude-sonnet-5"},
	}.finalize()
	rec := usageRun("alice", "claude-opus-5", true, &RunUsage{
		Executor: &RunRoleUsage{Input: 100000, Output: 10000},
		Advisor:  &RunRoleUsage{Input: 20000, Output: 2000},
	})
	rec.RunConfig = &rc
	prs := []ghpkg.PullRequest{
		{Repo: "org/repo", Number: 1, HiveAttributed: true, HiveModel: "claude-opus-5", HiveBackend: "omp", CreatedAt: now, MergedAt: now},
	}
	runs := []TaskRunRecord{rec}
	resp := aggregateContributeEffectiveModels(prs, runs, "7d", "all", 1, now)
	modelRow := resp.Ranked[0]
	if len(resp.Configurations.Ranked) != 1 {
		t.Fatalf("configuration rows = %d, want 1", len(resp.Configurations.Ranked))
	}
	cfgRow := resp.Configurations.Ranked[0]
	if cfgRow.UsageKnownRuns != modelRow.UsageKnownRuns || cfgRow.UsageCoverage != modelRow.UsageCoverage {
		t.Fatalf("usage counts differ between model and configuration rows: %d/%v vs %d/%v",
			cfgRow.UsageKnownRuns, cfgRow.UsageCoverage, modelRow.UsageKnownRuns, modelRow.UsageCoverage)
	}
	if cfgRow.MedianTokensPerRun == nil || modelRow.MedianTokensPerRun == nil {
		t.Fatal("both rows must carry the median columns")
	}
	if *cfgRow.MedianTokensPerRun != *modelRow.MedianTokensPerRun {
		t.Fatalf("median tokens differ: %+v vs %+v", cfgRow.MedianTokensPerRun, modelRow.MedianTokensPerRun)
	}
	if cfgRow.TokensPerMergedPR == nil || *cfgRow.TokensPerMergedPR != *modelRow.TokensPerMergedPR {
		t.Fatalf("tokens per merged PR must reconcile: %+v vs %+v", cfgRow.TokensPerMergedPR, modelRow.TokensPerMergedPR)
	}
}

// The run-stats rollups (models and configurations) carry the same usage
// coverage and median columns from the same records.
func TestWallStatsUsageColumns(t *testing.T) {
	rc := RunConfig{Version: 1, Backend: "omp", ExecutorModel: "claude-opus-5"}.finalize()
	runs := []TaskRunRecord{
		usageRun("alice", "claude-opus-5", true, &RunUsage{Executor: &RunRoleUsage{Input: 1000, Output: 100}}),
		usageRun("alice", "claude-opus-5", true, &RunUsage{Executor: &RunRoleUsage{Input: 3000, Output: 300}}),
		usageRun("bob", "claude-opus-5", true, nil),
	}
	runs[0].RunConfig = &rc
	runs[1].RunConfig = &rc
	runs[2].RunConfig = &rc
	models := aggregateWallStatsBy(runs, taskRunModelKey)
	st, ok := models["claude-opus-5"]
	if !ok {
		t.Fatalf("model row missing: %+v", models)
	}
	if st.UsageKnownRuns != 2 || st.UsageCoverage != float64(2)/float64(3) {
		t.Fatalf("usage counts = %d/%v, want 2 and 2/3", st.UsageKnownRuns, st.UsageCoverage)
	}
	if st.MedianTokensPerRun == nil || st.MedianTokensPerRun.Executor != 2200 || st.MedianTokensPerRun.Total != 2200 {
		t.Fatalf("median tokens = %+v, want executor 2200", st.MedianTokensPerRun)
	}
	if st.CostPerMergedPRUSD != nil {
		t.Fatalf("run-stats is runs only: the cost column must stay nil, got %+v", st.effectiveModelUsageColumns)
	}
	// The configuration split reads the same records once.
	configs := aggregateWallConfigStats(runs)
	if len(configs) != 1 {
		t.Fatalf("configuration rows = %d, want 1", len(configs))
	}
	if configs[0].UsageKnownRuns != 2 || configs[0].MedianTokensPerRun == nil || configs[0].MedianTokensPerRun.Executor != 2200 {
		t.Fatalf("configuration usage columns = %+v", configs[0].effectiveModelUsageColumns)
	}
}
