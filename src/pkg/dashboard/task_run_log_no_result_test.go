package dashboard

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#24003: a completed run with nothing behind it (no verified
// PR, no no-work-family verdict, from a relay that said how it decided) is
// recorded with NoResult so the Contributor History card stops showing it as
// a green COMPLETED. Outcome stays "completed" and Completed is unchanged.
func TestTaskRunLog_NoResult(t *testing.T) {
	cases := []struct {
		name string
		rec  TaskRunRecord
		want bool
	}{
		{"chrome idle, no PR, idle verdict", TaskRunRecord{Outcome: outcomeCompleted, CompletionSignal: completionSignalChromeIdle, Verdict: completionVerdictIdle}, true},
		{"verdict signal, no PR, idle verdict", TaskRunRecord{Outcome: outcomeCompleted, CompletionSignal: completionSignalVerdict, Verdict: completionVerdictIdle}, true},
		{"verified PR", TaskRunRecord{Outcome: outcomeCompleted, CompletionSignal: completionSignalVerdict, Verdict: completionVerdictShipped, PRURL: "https://github.com/o/r/pull/1", PRVerified: true}, false},
		{"no_work_needed", TaskRunRecord{Outcome: outcomeCompleted, CompletionSignal: completionSignalVerdict, Verdict: completionVerdictNoWorkNeeded}, false},
		{"blocked", TaskRunRecord{Outcome: outcomeCompleted, CompletionSignal: completionSignalVerdict, Verdict: completionVerdictBlocked}, false},
		{"wrong_base", TaskRunRecord{Outcome: outcomeCompleted, CompletionSignal: completionSignalVerdict, Verdict: completionVerdictWrongBase}, false},
		{"failed", TaskRunRecord{Outcome: outcomeFailed, CompletionSignal: completionSignalChromeIdle, Verdict: completionVerdictIdle}, false},
		{"abandoned", TaskRunRecord{Outcome: outcomeAbandoned, CompletionSignal: completionSignalChromeIdle, Verdict: completionVerdictIdle}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := scratchRunLog(t)
			var hub *ContributeWSHub
			rec := tc.rec
			rec.TaskID, rec.Username, rec.Backend = "ct-24003", "alice", "claude"
			hub.appendTaskRun(rec)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read log: %v", err)
			}
			var got TaskRunRecord
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got.NoResult != tc.want {
				t.Errorf("NoResult = %v, want %v", got.NoResult, tc.want)
			}
			if got.Outcome != tc.rec.Outcome {
				t.Errorf("Outcome = %q, must stay %q", got.Outcome, tc.rec.Outcome)
			}
			if hasField := strings.Contains(string(data), `"no_result"`); hasField != tc.want {
				t.Errorf("no_result on the wire = %v, want %v (omitempty)", hasField, tc.want)
			}
		})
	}
}

// Run stats count no-result runs separately without moving Completed.
func TestRunStats_NoResultCount(t *testing.T) {
	path := scratchRunLog(t)
	var hub *ContributeWSHub
	hub.appendTaskRun(TaskRunRecord{TaskID: "a", Backend: "claude", Outcome: outcomeCompleted, CompletionSignal: completionSignalChromeIdle, Verdict: completionVerdictIdle})
	hub.appendTaskRun(TaskRunRecord{TaskID: "b", Backend: "claude", Outcome: outcomeCompleted, CompletionSignal: completionSignalVerdict, Verdict: completionVerdictShipped, PRURL: "https://github.com/o/r/pull/2"})
	hub.appendTaskRun(TaskRunRecord{TaskID: "c", Backend: "claude", Outcome: outcomeFailed})
	stats, _, err := readTaskRunStats(path, 24*time.Hour)
	if err != nil {
		t.Fatalf("readTaskRunStats: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("want one backend row, got %d", len(stats))
	}
	if st := stats[0]; st.Completed != 2 || st.NoResult != 1 || st.Failed != 1 {
		t.Errorf("completed=%d no_result=%d failed=%d, want 2/1/1", st.Completed, st.NoResult, st.Failed)
	}
}
