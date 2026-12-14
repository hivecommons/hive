package dashboard

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The #22313 family: stop charging harness, credential, environment and
// disconnect failures to the model. These tests hold the three halves the
// children specify: the allowlisted failure_reason code (#22321), the
// model-attributable score with its setup-reliability split (#22323), and
// the PR-history window clamp (#22324).

func TestNormalizeTaskFailureReason(t *testing.T) {
	known := map[string]string{
		"cli_exit_before_first_turn": TaskFailureReasonCLIExitBeforeFirstTurn,
		"auth_required":              TaskFailureReasonAuthRequired,
		"missing_credentials":        TaskFailureReasonMissingCredentials,
		"quota_or_rate_limit":        TaskFailureReasonQuotaOrRateLimit,
		"provider_5xx":               TaskFailureReasonProvider5xx,
		"idle_timeout":               TaskFailureReasonIdleTimeout,
		"container_or_toolchain":     TaskFailureReasonContainerOrToolchain,
		"memory_limit":               TaskFailureReasonMemoryLimit,
		// Case and surrounding space must not demote a real code over a
		// cosmetic difference, mirroring NormalizeTaskFailureKind.
		"  Auth_Required  ": TaskFailureReasonAuthRequired,
		"IDLE_TIMEOUT":      TaskFailureReasonIdleTimeout,
	}
	for in, want := range known {
		if got := NormalizeTaskFailureReason(in); got != want {
			t.Errorf("NormalizeTaskFailureReason(%q) = %q, want %q", in, got, want)
		}
	}
	// Absent is what every relay written before this sends; unknown is what
	// a confused or hostile one sends. Both must collapse to "", never be
	// echoed verbatim into the operator view.
	for _, in := range []string{"", "   ", "quota", "provider_5xx_ish", "environment<script>alert(1)</script>", "1"} {
		if got := NormalizeTaskFailureReason(in); got != "" {
			t.Errorf("NormalizeTaskFailureReason(%q) = %q, want empty", in, got)
		}
	}
}

// The reason code round-trips into TaskRunRecord under its JSON name, and a
// value the allowlist refuses never lands in the stored record.
func TestTaskRunRecordRoundTripsFailureReason(t *testing.T) {
	rec := TaskRunRecord{Outcome: outcomeFailed, FailureKind: TaskFailureKindEnvironment}
	rec.FailureReason = NormalizeTaskFailureReason("quota_or_rate_limit")
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"failure_reason":"quota_or_rate_limit"`) {
		t.Fatalf("record JSON = %s, want the failure_reason field", raw)
	}
	var back TaskRunRecord
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.FailureReason != TaskFailureReasonQuotaOrRateLimit {
		t.Fatalf("round trip = %q, want the allowlisted code", back.FailureReason)
	}
	hostile := TaskRunRecord{FailureReason: NormalizeTaskFailureReason("free text a relay chose")}
	if hostile.FailureReason != "" {
		t.Fatalf("unknown reason = %q, want empty (never echoed verbatim)", hostile.FailureReason)
	}
	// omitempty: a record with no reason (every older relay) must not grow
	// an empty field.
	legacy, err := json.Marshal(TaskRunRecord{Outcome: outcomeFailed})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacy), "failure_reason") {
		t.Fatalf("legacy record = %s, want no failure_reason key", legacy)
	}
}

// attributionFixture builds one model with the parent issue's shape: 12
// completed runs (2 of them nothing-to-ship), 30 unspecified failures, 2
// environment failures and 0 task failures, over 6 merged first-pass PRs.
func attributionFixture(now time.Time) ([]ghpkg.PullRequest, []TaskRunRecord) {
	var prs []ghpkg.PullRequest
	for i := 1; i <= 6; i++ {
		prs = append(prs, ghpkg.PullRequest{
			Repo: "org/repo", Number: i, HiveAttributed: true, HiveModel: "claude-sonnet-5.5", HiveBackend: "claude",
			CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: true},
		})
	}
	var runs []TaskRunRecord
	mk := func(outcome, kind string, verified bool) TaskRunRecord {
		return TaskRunRecord{
			TS: now.Format(time.RFC3339), Username: "alice", Backend: "claude", Model: "claude-sonnet-5.5",
			Outcome: outcome, FailureKind: kind, PRVerified: verified,
		}
	}
	for i := 0; i < 10; i++ {
		runs = append(runs, mk(outcomeCompleted, "", true))
	}
	for i := 0; i < 2; i++ {
		runs = append(runs, mk(outcomeCompleted, "", false))
	}
	for i := 0; i < 30; i++ {
		runs = append(runs, mk(outcomeFailed, TaskFailureKindUnspecified, false))
	}
	for i := 0; i < 2; i++ {
		runs = append(runs, mk(outcomeFailed, TaskFailureKindEnvironment, false))
	}
	return prs, runs
}

func attributionRow(t *testing.T, attribution string) contributeEffectiveModelRow {
	t.Helper()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	prs, runs := attributionFixture(now)
	resp := aggregateContributeEffectiveModelsSample(prs, runs, "30d", "all", effectiveModelsSample{MinMergedPRs: 1}, now, attribution)
	if len(resp.Ranked) != 1 {
		t.Fatalf("ranked = %+v, want the one fixture model", resp.Ranked)
	}
	if resp.FailureAttribution != normalizeEffectiveModelsFailureAttribution(attribution) {
		t.Fatalf("failure_attribution = %q, want the resolved mode", resp.FailureAttribution)
	}
	return resp.Ranked[0]
}

// The acceptance criterion of #22323: with failures=model (the default), a
// row with 30 unspecified and 2 environment failures and 0 task failures has
// a failure factor of 1 minus the Wilson upper bound of 0 task failures over
// its model-attributable runs.
func TestEffectiveModelsModelAttributionExcludesSetupFailures(t *testing.T) {
	row := attributionRow(t, effectiveModelsFailureAttributionModel)
	// Counts: task, unspecified, environment, setup and nothing-to-ship are
	// each visible on the row, so classification gaps cannot hide.
	if row.TaskFailedRuns != 0 || row.UnspecifiedFailedRuns != 30 || row.EnvironmentFailedRuns != 2 || row.SetupFailedRuns != 32 {
		t.Fatalf("failure split = task %d, unspecified %d, environment %d, setup %d; want 0/30/2/32",
			row.TaskFailedRuns, row.UnspecifiedFailedRuns, row.EnvironmentFailedRuns, row.SetupFailedRuns)
	}
	// RunCount keeps its all-mode meaning: every non-environment run, so the
	// 30 unspecified failures are in it and only the 2 environment ones are
	// not (42 = 12 completed + 30 unspecified failures).
	if row.NothingToShipRuns != 2 || row.RunCount != 42 || row.FailedRuns != 30 {
		t.Fatalf("runs = %d, failed = %d, nothing-to-ship = %d; want 42/30/2 (runs and failed keep the all-mode meaning)", row.RunCount, row.FailedRuns, row.NothingToShipRuns)
	}
	// Setup reliability: 12 of the 44 attempted runs (12 completed + 30
	// unspecified + 2 environment failures) did not fail for setup reasons.
	if want := 12.0 / 44.0; math.Abs(row.SetupReliability-want) > 1e-12 {
		t.Fatalf("setup_reliability = %v, want %v", row.SetupReliability, want)
	}
	// The model-attributable denominator leaves the 30 unspecified failures
	// out (42 - 30 = 12: the completed runs), the same way environment
	// failures already were.
	if want := 0.0; row.FailureRate != want {
		t.Fatalf("failure_rate = %v, want %v (no task failures charged)", row.FailureRate, want)
	}
	if want := 2.0 / 12.0; math.Abs(row.NothingToShipRate-want) > 1e-12 {
		t.Fatalf("nothing_to_ship_rate = %v, want %v (still charged to the model)", row.NothingToShipRate, want)
	}
	wantScore := wilsonLowerBound(6, 6) *
		math.Max(0, 1-wilsonUpperBound(0, 12)) *
		math.Max(0, 1-wilsonUpperBound(2, 12))
	if math.Abs(row.Score-wantScore) > 1e-12 {
		t.Fatalf("score = %v, want %v (failure factor over 0 task failures in 12 model-attributable runs)", row.Score, wantScore)
	}
}

// With failures=all the score and failure_rate equal today's values: the
// regression test #22323 asks for against the current fixture shape.
func TestEffectiveModelsAllAttributionMatchesLegacyScore(t *testing.T) {
	row := attributionRow(t, effectiveModelsFailureAttributionAll)
	if want := 30.0 / 42.0; math.Abs(row.FailureRate-want) > 1e-12 {
		t.Fatalf("failure_rate = %v, want %v (every non-environment failure over every non-environment run)", row.FailureRate, want)
	}
	if want := 2.0 / 42.0; math.Abs(row.NothingToShipRate-want) > 1e-12 {
		t.Fatalf("nothing_to_ship_rate = %v, want %v", row.NothingToShipRate, want)
	}
	wantScore := wilsonLowerBound(6, 6) *
		math.Max(0, 1-wilsonUpperBound(30, 42)) *
		math.Max(0, 1-wilsonUpperBound(2, 42))
	if math.Abs(row.Score-wantScore) > 1e-12 {
		t.Fatalf("score = %v, want %v (the legacy formula)", row.Score, wantScore)
	}
	// The default with no query parameter is model-attributable.
	if got := normalizeEffectiveModelsFailureAttribution(""); got != effectiveModelsFailureAttributionModel {
		t.Fatalf("default attribution = %q, want model", got)
	}
	if got := normalizeEffectiveModelsFailureAttribution("bogus"); got != effectiveModelsFailureAttributionModel {
		t.Fatalf("unknown attribution = %q, want model", got)
	}
}

// Model-only and per-configuration totals reconcile in both modes (#22323):
// the configurations split counts each run once, so its rows' counts sum to
// the model rollup's.
func TestEffectiveModelsModelAndConfigurationRowsReconcile(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var prs []ghpkg.PullRequest
	for i := 1; i <= 3; i++ {
		prs = append(prs, ghpkg.PullRequest{
			Repo: "org/repo", Number: i, HiveAttributed: true, HiveModel: "claude-sonnet-5.5", HiveBackend: "claude",
			CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: true},
		})
	}
	var runs []TaskRunRecord
	for i := 0; i < 8; i++ {
		kind := TaskFailureKindTask
		outcome := outcomeFailed
		verified := false
		switch i % 4 {
		case 0, 1:
			outcome, verified, kind = outcomeCompleted, true, ""
		case 2:
			kind = TaskFailureKindUnspecified
		case 3:
			kind = TaskFailureKindEnvironment
		}
		runs = append(runs, TaskRunRecord{
			TS: now.Format(time.RFC3339), Username: "alice", Backend: "claude", Model: "claude-sonnet-5.5",
			Outcome: outcome, FailureKind: kind, PRVerified: verified,
		})
	}
	for _, attribution := range []string{effectiveModelsFailureAttributionModel, effectiveModelsFailureAttributionAll} {
		resp := aggregateContributeEffectiveModelsSample(prs, runs, "30d", "all", effectiveModelsSample{MinMergedPRs: 1}, now, attribution)
		if len(resp.Ranked) != 1 {
			t.Fatalf("%s: ranked = %+v", attribution, resp.Ranked)
		}
		model := resp.Ranked[0]
		var cfgRows []contributeEffectiveConfigRow
		cfgRows = append(cfgRows, resp.Configurations.Ranked...)
		cfgRows = append(cfgRows, resp.Configurations.Insufficient...)
		if len(cfgRows) == 0 {
			t.Fatalf("%s: no configuration rows", attribution)
		}
		var runs, task, unspec, env, noShip int
		for _, c := range cfgRows {
			runs += c.RunCount
			task += c.TaskFailedRuns
			unspec += c.UnspecifiedFailedRuns
			env += c.EnvironmentFailedRuns
			noShip += c.NothingToShipRuns
		}
		if runs != model.RunCount || task != model.TaskFailedRuns || unspec != model.UnspecifiedFailedRuns ||
			env != model.EnvironmentFailedRuns || noShip != model.NothingToShipRuns {
			t.Fatalf("%s: configuration rows (runs %d, task %d, unspecified %d, env %d, no-ship %d) do not reconcile with the model row (runs %d, task %d, unspecified %d, env %d, no-ship %d)",
				attribution, runs, task, unspec, env, noShip, model.RunCount, model.TaskFailedRuns, model.UnspecifiedFailedRuns, model.EnvironmentFailedRuns, model.NothingToShipRuns)
		}
	}
}

// The clamp of #22324: a fixture with runs before and after closed_prs_since
// scores only the later runs, and the coverage reports how many were
// excluded and from when scoring starts.
func TestClampRunsToPRHistoryExcludesRunsBeforeClosedPRs(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	cov := effectiveModelsCoverage(0, 14*day, nil, false, now)
	applyAttributedPRHistoryCoverage(&cov, ghpkg.AttributedPRCoverage{Available: true, Since: now.Add(-48 * day)}, nil, 0, now)
	if cov.ClosedPRsSince == "" {
		t.Fatal("fixture: closed-PR coverage start not set")
	}
	runs := []TaskRunRecord{
		{TS: now.Add(-60 * day).Format(time.RFC3339), Model: "opus", Outcome: outcomeFailed, FailureKind: TaskFailureKindTask},
		{TS: now.Add(-50 * day).Format(time.RFC3339), Model: "opus", Outcome: outcomeCompleted, PRVerified: true},
		{TS: now.Add(-10 * day).Format(time.RFC3339), Model: "opus", Outcome: outcomeCompleted, PRVerified: true},
		{TS: now.Add(-1 * day).Format(time.RFC3339), Model: "opus", Outcome: outcomeFailed, FailureKind: TaskFailureKindTask},
	}
	got := clampRunsToPRHistory(runs, &cov, now)
	if len(got) != 2 || got[0].TS != runs[2].TS || got[1].TS != runs[3].TS {
		t.Fatalf("clamped runs = %+v, want only the two runs after closed_prs_since", got)
	}
	if cov.RunsExcludedBeforePRHistory != 2 || cov.ScoredRunsSince != cov.ClosedPRsSince {
		t.Fatalf("coverage = %+v, want 2 excluded and scored_runs_since = closed_prs_since", cov)
	}
	if cov.Note == "" || !strings.Contains(cov.Note, "excluded from scoring") {
		t.Fatalf("note = %q, want the exclusion explained", cov.Note)
	}

	// With full PR coverage (history start at or before the oldest run)
	// nothing is excluded.
	full := effectiveModelsCoverage(0, 14*day, runs, false, now)
	applyAttributedPRHistoryCoverage(&full, ghpkg.AttributedPRCoverage{Available: true, Since: now.Add(-70 * day)}, nil, 0, now)
	got = clampRunsToPRHistory(runs, &full, now)
	if len(got) != 4 || full.RunsExcludedBeforePRHistory != 0 {
		t.Fatalf("full coverage: runs = %+v excluded = %d, want everything kept", got, full.RunsExcludedBeforePRHistory)
	}
	if full.Note != "" {
		t.Fatalf("full coverage note = %q, want none", full.Note)
	}
}

// Without a persisted history the live scan's lookback stands in for the PR
// coverage start, so a run older than AttributedClosedPRLookback is never
// scored either (#22324).
func TestClampRunsToPRHistoryWithoutHistoryUsesLiveLookback(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	runs := []TaskRunRecord{
		{TS: now.Add(-30 * day).Format(time.RFC3339), Model: "opus", Outcome: outcomeCompleted, PRVerified: true},
		{TS: now.Add(-2 * day).Format(time.RFC3339), Model: "opus", Outcome: outcomeCompleted, PRVerified: true},
	}
	cov := effectiveModelsCoverage(0, ghpkg.AttributedClosedPRLookback(), runs, false, now)
	got := clampRunsToPRHistory(runs, &cov, now)
	if len(got) != 1 || got[0].TS != runs[1].TS {
		t.Fatalf("clamped runs = %+v, want only the run inside the live lookback", got)
	}
	if cov.RunsExcludedBeforePRHistory != 1 || cov.ScoredRunsSince == "" {
		t.Fatalf("coverage = %+v, want the exclusion and the scoring start reported", cov)
	}
}

// Both endpoints apply the same window (#22324): a run log with runs on both
// sides of the history's coverage start feeds both handlers, and neither
// scores the older runs.
func TestPRModelsHandlersClampRunsToPRHistory(t *testing.T) {
	now := time.Now().UTC()
	day := 24 * time.Hour
	histPath := seedAttributedPRHistory(t, now, true)
	s := prModelsHistoryServer(t, histPath)
	// The seeded history covers closed PRs since its backfill horizon
	// (now-31d); runs older than that must not be scored by either endpoint.
	// The run log goes where the server reads it: its contributors dir.
	runDir := t.TempDir()
	runLog := filepath.Join(runDir, taskRunLogFileName)
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = runLog
	}
	var lines []string
	for _, days := range []int{40, 20, 2} {
		rec := TaskRunRecord{
			TS: now.Add(-time.Duration(days) * day).Format(time.RFC3339), Username: "alice",
			Backend: "copilot", Model: "opus", Outcome: outcomeCompleted, PRVerified: true,
			PRURL: "https://github.com/org/repo/pull/1",
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(raw))
	}
	if err := os.WriteFile(runLog, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	readRow := func(t *testing.T, body []byte) (contributeEffectiveModelRow, contributeEffectiveModelsCoverage) {
		t.Helper()
		var resp contributeEffectiveModelsResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode: %v body %s", err, body)
		}
		for _, row := range append(resp.Ranked, resp.Insufficient...) {
			if row.Model == "opus" {
				return row, resp.Coverage
			}
		}
		return contributeEffectiveModelRow{Model: "opus"}, resp.Coverage
	}

	rec := httptest.NewRecorder()
	s.handleContributeEffectiveModels(rec, httptest.NewRequest(http.MethodGet, "/api/contribute/effective-models?window=all", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("effective-models status = %d body %s", rec.Code, rec.Body.String())
	}
	row, cov := readRow(t, rec.Body.Bytes())
	if row.RunCount != 2 {
		t.Fatalf("effective-models runs = %d, want 2 (the run before closed_prs_since clamped)", row.RunCount)
	}
	if cov.RunsExcludedBeforePRHistory != 1 || cov.ScoredRunsSince == "" {
		t.Fatalf("effective-models coverage = %+v, want 1 excluded run and the scoring start", cov)
	}
	if cov.Note == "" {
		t.Fatalf("effective-models coverage note = %q, want the exclusion explained", cov.Note)
	}

	rec = httptest.NewRecorder()
	s.handleGovernorPRModels(rec, httptest.NewRequest(http.MethodGet, "/api/governor/pr-models?window=all", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("pr-models status = %d body %s", rec.Code, rec.Body.String())
	}
	var models governorPRModelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &models); err != nil {
		t.Fatalf("decode pr-models: %v body %s", err, rec.Body.Bytes())
	}
	if models.Coverage.RunsExcludedBeforePRHistory != 1 || models.Coverage.ScoredRunsSince != cov.ScoredRunsSince {
		t.Fatalf("pr-models coverage = %+v, want the same clamp as effective-models (since %s)", models.Coverage, cov.ScoredRunsSince)
	}
	for _, b := range models.Buckets {
		if b.Model != "opus" {
			continue
		}
		if b.Effectiveness.RunCount != 2 {
			t.Fatalf("pr-models effectiveness = %+v, want 2 runs scored", b.Effectiveness)
		}
	}
}

// A row whose remaining runs fall below the active minimum after the clamp
// moves to the insufficient list (#22324).
func TestClampRunsToPRHistoryDropsRowBelowMinRuns(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	var prs []ghpkg.PullRequest
	for i := 1; i <= 3; i++ {
		prs = append(prs, ghpkg.PullRequest{
			Repo: "org/repo", Number: i, HiveAttributed: true, HiveModel: "opus", HiveBackend: "copilot",
			CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: true},
		})
	}
	runs := []TaskRunRecord{
		{TS: now.Add(-40 * day).Format(time.RFC3339), Username: "a", Backend: "copilot", Model: "opus", Outcome: outcomeCompleted, PRVerified: true},
		{TS: now.Add(-1 * day).Format(time.RFC3339), Username: "a", Backend: "copilot", Model: "opus", Outcome: outcomeCompleted, PRVerified: true},
	}
	cov := effectiveModelsCoverage(0, 14*day, runs, false, now)
	applyAttributedPRHistoryCoverage(&cov, ghpkg.AttributedPRCoverage{Available: true, Since: now.Add(-31 * day)}, nil, 0, now)
	clamped := clampRunsToPRHistory(runs, &cov, now)
	resp := aggregateContributeEffectiveModelsSample(prs, clamped, "all", "all", effectiveModelsSample{MinMergedPRs: 1, MinRuns: 2}, now, effectiveModelsFailureAttributionModel)
	if len(resp.Ranked) != 0 || len(resp.Insufficient) != 1 || resp.Insufficient[0].RunCount != 1 {
		t.Fatalf("rows = ranked %+v insufficient %+v, want the clamped row (1 run) below min_runs=2 in the insufficient list", resp.Ranked, resp.Insufficient)
	}
}
