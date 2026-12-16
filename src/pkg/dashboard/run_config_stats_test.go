package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// rcRuns builds one executor's runs in the four configurations plus a legacy
// record with no configuration metadata: n runs each, the first of every
// configuration a verified PR on org/repo, numbered from prBase.
func rcRuns(t *testing.T, now time.Time, n, prBase int) []TaskRunRecord {
	t.Helper()
	h := &ContributeWSHub{}
	var out []TaskRunRecord
	pr := prBase
	addRun := func(rc *RunConfig, i int) {
		rec := TaskRunRecord{
			TS: now.Format(time.RFC3339), Username: "rc-user", Backend: "omp",
			Model: rcExecutor, Effort: "high", Outcome: outcomeCompleted, RunConfig: rc,
		}
		if i == 0 {
			rec.PRVerified = true
			rec.PRURL = "https://github.com/org/repo/pull/" + strconv.Itoa(pr)
			pr++
		}
		out = append(out, rec)
	}
	for _, cfg := range []struct{ prewalk, advisor bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		for i := 0; i < n; i++ {
			addRun(h.runConfigLocked(rcConn(cfg.prewalk, cfg.advisor), "t", true), i)
		}
	}
	for i := 0; i < n; i++ {
		addRun(nil, i)
	}
	return out
}

func TestRunConfigStats_RunStatsSplitByConfigurationWithModelRollup(t *testing.T) {
	now := time.Now().UTC()
	runs := rcRuns(t, now, 2, 1)

	models := aggregateWallStatsBy(runs, taskRunModelKey)
	if len(models) != 1 || models[strings.ToLower(rcExecutor)].Runs != 10 {
		t.Fatalf("model-only rollup = %+v, want one row of 10 runs", models)
	}
	configs := aggregateWallConfigStats(runs)
	if len(configs) != 5 {
		t.Fatalf("configuration rows = %d, want solo, prewalk, advisor, both and legacy: %+v", len(configs), configs)
	}
	modes := map[string]WallConfigStats{}
	total := 0
	for _, c := range configs {
		total += c.Runs
		if c.Runs != 2 || c.VerifiedPRShare != 0.5 {
			t.Errorf("%s: runs/share = %d/%v, want 2/0.5", c.Configuration, c.Runs, c.VerifiedPRShare)
		}
		// The row is named by its executor's folded spelling: a quant or
		// format suffix is a deployment detail, not a configuration
		// (hivecommons/hive#24041).
		if want := foldModelSpelling(rcExecutor); c.Model != want {
			t.Errorf("%s: row model %q, want the executor's folded spelling %q", c.Configuration, c.Model, want)
		}
		key := c.Mode
		if c.Legacy {
			key = "legacy"
		}
		modes[key] = c
	}
	if total != 10 {
		t.Fatalf("configuration runs sum to %d, want the rollup's 10", total)
	}
	for _, m := range []string{runModeSolo, runModePrewalk, runModeAdvisor, runModePrewalkAdvisor, "legacy"} {
		if _, ok := modes[m]; !ok {
			t.Errorf("no %s row: %+v", m, modes)
		}
	}
	if legacy := modes["legacy"]; legacy.Mode != runModeUnknown || !strings.Contains(legacy.Configuration, "prewalk: unknown | advisor: unknown") {
		t.Errorf("legacy row classified as %q / %q, want unknown roles", legacy.Mode, legacy.Configuration)
	}
	want := "omp | executor: " + foldModelSpelling(rcExecutor) + " (high) | prewalk: " + foldModelSpelling(rcPlanner) + " (max) | advisor: off"
	if got := modes[runModePrewalk].Configuration; got != want {
		t.Errorf("prewalk row label =\n %q\nwant\n %q", got, want)
	}
	if got := modes[runModeAdvisor].Configuration; !strings.Contains(got, "prewalk: off | advisor: "+foldModelSpelling(rcPlanner)+" (max)") {
		t.Errorf("advisor row label does not name the advisor and its effort: %q", got)
	}
	if u := modes[runModeSolo].RoleUsage; u["executor"][runRoleUsed] != 2 || u["planner"][runRoleOff] != 2 {
		t.Errorf("solo role usage = %+v", u)
	}
}

func TestRunConfigStats_RunStatsEndpointsServeConfigurations(t *testing.T) {
	s, dir := newWallTestServer(t, true)
	var buf bytes.Buffer
	for _, r := range rcRuns(t, time.Now().UTC(), 1, 1) {
		b, _ := json.Marshal(r)
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, taskRunLogFileName), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	s.handleContributeRunStatsByModel(rr, httptest.NewRequest("GET", "/api/contribute/run-stats/models?days=1", nil))
	body := decodeWallResp(t, rr)
	if body["model_rollup"] != runStatsModelRollup {
		t.Errorf("model_rollup = %v, want %q", body["model_rollup"], runStatsModelRollup)
	}
	if models := body["models"].([]any); len(models) != 1 {
		t.Errorf("models = %d rows, want the one model-only row", len(models))
	}
	configs, _ := body["configurations"].([]any)
	if len(configs) != 5 {
		t.Fatalf("configurations = %d rows, want 5: %v", len(configs), body["configurations"])
	}
	for _, c := range configs {
		row := c.(map[string]any)
		if label, _ := row["configuration"].(string); !strings.HasPrefix(label, "omp | executor: ") && !strings.HasPrefix(label, "legacy | omp | executor: ") {
			t.Errorf("configuration line not readable: %q", label)
		}
	}
}

func TestRunConfigStats_TrailerOnlyPRIsUnknownNotSolo(t *testing.T) {
	legacy := trailerRunConfig(ghpkg.PullRequest{HiveBackend: "omp", HiveModel: rcExecutor, HiveEffort: "high"})
	if !legacy.Legacy || legacy.Mode != runModeUnknown {
		t.Errorf("trailer with no roles = legacy %v mode %q, want legacy/unknown", legacy.Legacy, legacy.Mode)
	}
	rec := legacyRunConfig(TaskRunRecord{Backend: "omp", Model: rcExecutor, Effort: "high"})
	if legacy.ID != rec.ID {
		t.Errorf("legacy PR and legacy run with the same fields differ: %s vs %s", legacy.ID, rec.ID)
	}
	pw := trailerRunConfig(ghpkg.PullRequest{
		HiveBackend: "omp", HiveModel: rcPlanner, HiveEffort: "max",
		HivePrewalkPlanner: rcPlanner, HivePrewalkPlannerEffort: "max",
		HivePrewalkExecutor: rcExecutor, HivePrewalkExecutorEffort: "high",
	})
	if pw.Prewalk.State != roleStateEnabled || pw.ExecutorModel != rcExecutor || pw.ExecutorEffort != "high" {
		t.Errorf("prewalk trailer config = %+v", pw)
	}
	if pw.Advisor.State != runRoleStateUnknown || pw.Mode != runModeUnknown {
		t.Errorf("absent advisor read as %q (mode %q), want unknown", pw.Advisor.State, pw.Mode)
	}
}

// TestTrailerRunConfigOrchestratorPair pins hivecommons/hive#23577 step 3:
// the recorded pair is part of the grouping identity and the label, a
// recorded unknown pair stays distinct from a pre-pair trailer, and an
// Orchestrator trailer without pair keys labels both members unknown.
func TestTrailerRunConfigOrchestratorPair(t *testing.T) {
	const orch = "gemini-pro-orchestrator-neon"
	known := trailerRunConfig(ghpkg.PullRequest{
		HiveBackend: "agy", HiveModel: orch,
		HiveOrchestratorPlanner: "gemini-4-neon", HiveOrchestratorPlannerEffort: "high",
		HiveOrchestratorExecutor: "gemini-4-hydrogen", HiveOrchestratorExecutorEffort: "low",
	})
	if known.OrchestratorPlanner != "gemini-4-neon" || known.OrchestratorExecutor != "gemini-4-hydrogen" {
		t.Fatalf("pair not carried: %+v", known)
	}
	label := known.ConfigLabel()
	if !strings.Contains(label, "orchestrator: Orchestrator (gemini-4-neon (high) planner, gemini-4-hydrogen (low) executor)") {
		t.Errorf("label = %q, want the recorded pair", label)
	}
	mixed := trailerRunConfig(ghpkg.PullRequest{
		HiveBackend: "agy", HiveModel: orch,
		HiveOrchestratorPlanner:  "claude-opus-5-5",
		HiveOrchestratorExecutor: "gemini-4-hydrogen",
	})
	if groupedRunConfig(mixed).ID == groupedRunConfig(known).ID {
		t.Errorf("Neon+Hydrogen and Opus+Hydrogen share grouped identity; stats would merge them")
	}
	unknownPair := trailerRunConfig(ghpkg.PullRequest{
		HiveBackend: "agy", HiveModel: orch,
		HiveOrchestratorPlanner: "unknown", HiveOrchestratorExecutor: "unknown",
	})
	if groupedRunConfig(unknownPair).ID == groupedRunConfig(known).ID ||
		groupedRunConfig(unknownPair).ID == groupedRunConfig(mixed).ID {
		t.Errorf("recorded-unknown pair shares grouped identity with a known pair")
	}
	if !strings.Contains(unknownPair.ConfigLabel(), "Orchestrator (unknown planner, unknown executor)") {
		t.Errorf("unknown-pair label = %q", unknownPair.ConfigLabel())
	}
	legacy := trailerRunConfig(ghpkg.PullRequest{HiveBackend: "agy", HiveModel: orch})
	if !strings.Contains(legacy.ConfigLabel(), "Orchestrator (unknown planner, unknown executor)") {
		t.Errorf("pre-pair trailer label = %q, want both members unknown, never guessed", legacy.ConfigLabel())
	}
	if groupedRunConfig(legacy).ID == groupedRunConfig(unknownPair).ID {
		t.Errorf("pre-pair trailer and recorded-unknown pair share grouped identity")
	}
	// Spelling variants of one pair fold onto one grouped row.
	spelled := trailerRunConfig(ghpkg.PullRequest{
		HiveBackend: "agy", HiveModel: orch,
		HiveOrchestratorPlanner:  "Claude-Opus-5-5",
		HiveOrchestratorExecutor: "gemini-4-hydrogen",
	})
	if groupedRunConfig(spelled).ID != groupedRunConfig(mixed).ID {
		t.Errorf("pair spelling variants split grouped rows: %s vs %s", groupedRunConfig(spelled).ID, groupedRunConfig(mixed).ID)
	}
	// A non-Orchestrator trailer never gains an orchestrator segment,
	// and its identity is the pre-existing legacy one.
	plain := trailerRunConfig(ghpkg.PullRequest{HiveBackend: "agy", HiveModel: "gemini-4-neon-high", HiveEffort: "high"})
	if plain.OrchestratorLabel() != "" || strings.Contains(plain.ConfigLabel(), "orchestrator:") {
		t.Errorf("plain Gemini run grew an orchestrator segment: %q", plain.ConfigLabel())
	}
}

// rcPRs is one merged PR per verified run of rcRuns, numbered from prBase.
func rcPRs(now time.Time, count, prBase int) []ghpkg.PullRequest {
	var out []ghpkg.PullRequest
	for i := 0; i < count; i++ {
		n := prBase + i
		out = append(out, ghpkg.PullRequest{
			Repo: "org/repo", Number: n, URL: "https://github.com/org/repo/pull/" + strconv.Itoa(n),
			HiveAttributed: true, HiveModel: rcExecutor, HiveBackend: "omp", HiveEffort: "high",
			CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: i%2 == 0},
		})
	}
	return out
}

func TestRunConfigStats_EffectiveModelsRankConfigurationsOnce(t *testing.T) {
	now := time.Now().UTC()
	runs := rcRuns(t, now, 3, 1)
	prs := rcPRs(now, 5, 1)
	got := aggregateContributeEffectiveModelsSample(prs, runs, "7d", "all", effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionAll)
	if got.ModelRollup != runStatsModelRollup {
		t.Errorf("model_rollup = %q", got.ModelRollup)
	}
	if n := len(got.Ranked) + len(got.Insufficient); n != 1 {
		t.Fatalf("model rows = %d, want the one rollup row", n)
	}
	rows := append(append([]contributeEffectiveConfigRow(nil), got.Configurations.Ranked...), got.Configurations.Insufficient...)
	if len(rows) != 5 {
		t.Fatalf("configuration rows = %d, want 5: %+v", len(rows), rows)
	}
	prsSum, runsSum := 0, 0
	for _, r := range rows {
		prsSum += r.PRs
		runsSum += r.RunCount
		if r.PRs != 1 || r.RunCount != 3 || r.VerifiedPRRuns != 1 {
			t.Errorf("%s: prs/runs/verified = %d/%d/%d, want 1/3/1 (each PR once, under its own run's configuration)", r.Configuration, r.PRs, r.RunCount, r.VerifiedPRRuns)
		}
		if r.Mode == runModePrewalk && r.Runtime != "mixed" {
			t.Errorf("local executor with hosted planner reads as %q, want mixed", r.Runtime)
		}
	}
	model := append(got.Ranked, got.Insufficient...)[0]
	if prsSum != model.PRs || runsSum != model.RunCount {
		t.Errorf("configurations sum to %d PRs / %d runs, rollup has %d / %d", prsSum, runsSum, model.PRs, model.RunCount)
	}
	for i, r := range got.Configurations.Ranked {
		if r.EffectivenessRank != i+1 {
			t.Errorf("ranked[%d] rank = %d", i, r.EffectivenessRank)
		}
	}
}

func TestRunConfigStats_PRModelsSplitBucketsByConfiguration(t *testing.T) {
	now := time.Now().UTC()
	runs := rcRuns(t, now, 2, 1)
	prs := rcPRs(now, 5, 1)
	resp := aggregateGovernorPRModels(prs, "7d", now)
	applyGovernorPRModelConfigurations(&resp, prs, runs, effectiveModelsSample{MinMergedPRs: 1}, now, effectiveModelsFailureAttributionAll)
	if resp.ModelRollup != runStatsModelRollup {
		t.Errorf("model_rollup = %q", resp.ModelRollup)
	}
	if len(resp.Buckets) != 1 {
		t.Fatalf("buckets = %d, want 1", len(resp.Buckets))
	}
	b := resp.Buckets[0]
	if len(b.Configurations) != 5 {
		t.Fatalf("bucket configurations = %d, want 5: %+v", len(b.Configurations), b.Configurations)
	}
	sum := 0
	for _, c := range b.Configurations {
		sum += c.PRs
		if c.Effectiveness == nil || c.Effectiveness.RunCount != 2 {
			t.Errorf("%s: effectiveness %+v, want the configuration's own 2 runs", c.Configuration, c.Effectiveness)
		}
	}
	if sum != b.PRs {
		t.Errorf("configuration PRs sum to %d, bucket has %d", sum, b.PRs)
	}

	items, _ := governorPRModelPRList(prs, "7d", b.Model, now)
	applyGovernorPRModelPRConfigurations(items, prs, runs)
	labelled := map[string]bool{}
	for _, it := range items {
		if it.Configuration == "" || it.ConfigID == "" {
			t.Errorf("PR #%d has no configuration", it.Number)
		}
		labelled[it.Mode] = true
	}
	if !labelled[runModePrewalk] || !labelled[runModeSolo] {
		t.Errorf("drill-down modes = %v, want each PR under its run's configuration", labelled)
	}
}
