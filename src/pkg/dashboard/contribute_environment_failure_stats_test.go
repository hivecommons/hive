package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#21751: a contributor whose own AI account is out of quota
// or logged out fails every task in seconds. Those runs are the account's
// refusal, not the model failing, so they must not count against the model.

const spendLimitReason = "headless CLI exited with error: code 1: You've hit your org's monthly spend limit · ask your admin to raise it at https://claude.ai/admin-settings/usage · your weekly limit resets Dec 8, 3pm (UTC)"

func TestRecordedTaskFailureKindClassifiesAccountRefusals(t *testing.T) {
	cases := []struct {
		name string
		msg  WSMessage
		want string
	}{
		{"spend limit, no kind", WSMessage{Reason: spendLimitReason}, TaskFailureKindEnvironment},
		{"spend limit, unknown kind", WSMessage{Reason: spendLimitReason, FailureKind: "bogus"}, TaskFailureKindEnvironment},
		{"CLI not logged in, no kind", WSMessage{Reason: "headless CLI exited with error: code 1: Not logged in · Please run /login"}, TaskFailureKindEnvironment},
		{"credential phrase without CLI prefix", WSMessage{Reason: "TestLogin failed: got \"invalid api key\""}, TaskFailureKindUnspecified},
		{"CLI model unavailable, no kind", WSMessage{Reason: "headless CLI exited with error: code 1: agent loop failed: model failed: model `muse-ember` does not exist or you lack access"}, TaskFailureKindEnvironment},
		{"declared task failure kept", WSMessage{Reason: spendLimitReason, FailureKind: TaskFailureKindTask}, TaskFailureKindTask},
		{"work failure stays unspecified", WSMessage{Reason: "headless CLI exited with error: code 1: tests still failing"}, TaskFailureKindUnspecified},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := recordedTaskFailureKind(tc.msg); got != tc.want {
				t.Errorf("recordedTaskFailureKind = %q, want %q", got, tc.want)
			}
		})
	}
}

func environmentFailureTestRuns() (completed, withEnv []TaskRunRecord) {
	for i := 0; i < 10; i++ {
		completed = append(completed, TaskRunRecord{Model: "claude-sonnet-5-5", Backend: "claude", Outcome: outcomeCompleted, PRVerified: true})
	}
	withEnv = append(withEnv, completed...)
	for i := 0; i < 10; i++ {
		withEnv = append(withEnv, TaskRunRecord{Model: "claude-sonnet-5-5", Backend: "claude", Outcome: outcomeFailed, FailureKind: TaskFailureKindEnvironment, Reason: spendLimitReason})
	}
	return completed, withEnv
}

func onlyEffectiveRunStats(t *testing.T, runs []TaskRunRecord) *effectiveRunStats {
	t.Helper()
	stats := aggregateEffectiveRunStats(runs, effectiveModelsFilterContributor)
	if len(stats) != 1 {
		t.Fatalf("run stats = %d models, want 1", len(stats))
	}
	for _, st := range stats {
		return st
	}
	return nil
}

func TestEffectiveModelsExcludeEnvironmentFailures(t *testing.T) {
	completed, withEnv := environmentFailureTestRuns()
	base := contributeEffectiveModelRow{MergedPRs: 10, FirstPassMerged: 8}

	clean := base
	clean.setRunStats(onlyEffectiveRunStats(t, completed))
	got := base
	got.setRunStats(onlyEffectiveRunStats(t, withEnv))

	if got.FailedRuns != 0 || got.FailureRate != 0 {
		t.Errorf("failed_runs = %d, failure_rate = %v; want 0, 0", got.FailedRuns, got.FailureRate)
	}
	if got.RunCount != 10 || got.EnvironmentFailedRuns != 10 {
		t.Errorf("runs = %d, environment_failed_runs = %d; want 10, 10", got.RunCount, got.EnvironmentFailedRuns)
	}
	if gs, cs := effectiveModelScore(got), effectiveModelScore(clean); gs != cs {
		t.Errorf("score with environment failures = %v, want %v (unaffected)", gs, cs)
	}
}

func TestRunStatsFailureRateExcludesEnvironmentFailures(t *testing.T) {
	_, withEnv := environmentFailureTestRuns()
	withEnv = append(withEnv, TaskRunRecord{Model: "claude-sonnet-5-5", Backend: "claude", Outcome: outcomeFailed, FailureKind: TaskFailureKindTask})
	var lines []string
	for _, rec := range withEnv {
		rec.TS = "2026-12-05T04:43:41Z"
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(b))
	}
	path := filepath.Join(t.TempDir(), taskRunLogFileName)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stats, err := readTaskRunModelStats(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := stats["claude-sonnet-5-5"]
	if !ok {
		t.Fatalf("no row for the model: %+v", stats)
	}
	if m.Runs != 21 || m.FailureKinds.Environment != 10 || m.FailureKinds.Task != 1 {
		t.Fatalf("runs = %d, failure_kinds = %+v; want 21 runs, 10 environment, 1 task", m.Runs, m.FailureKinds)
	}
	if want := 1.0 / 11.0; m.FailureRate != want {
		t.Errorf("failure_rate = %v, want %v (only the task failure)", m.FailureRate, want)
	}
	grouped := groupWallModelStatsByCanonical(wallStatsList(stats))
	if len(grouped) != 1 || grouped[0].FailureRate != 1.0/11.0 {
		t.Errorf("canonical rows = %+v, want one with failure_rate 1/11", grouped)
	}
}
