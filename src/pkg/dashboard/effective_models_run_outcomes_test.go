package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#24302: a completed run with no verified PR is classified
// by its verdict, and rework (fix-pr) runs are counted.

func onlyRunStats(t *testing.T, runs []TaskRunRecord) *effectiveRunStats {
	t.Helper()
	stats := aggregateEffectiveRunStats(runs, effectiveModelsFilterAll)
	if len(stats) != 1 {
		t.Fatalf("run stats keyed %d ways, want one model: %+v", len(stats), stats)
	}
	for _, st := range stats {
		return st
	}
	return nil
}

func noPRRun(verdict, reason string) TaskRunRecord {
	return TaskRunRecord{Model: "split-model", Backend: "claude", Outcome: outcomeCompleted, Verdict: verdict, VerdictReason: reason}
}

// Test 1 of the issue: idle, no verdict and a wrong-branch run count against
// the model; every other conclusion is reported in its own count.
func TestEffectiveRunStatsSplitNoPRRunsByVerdict(t *testing.T) {
	shipped := noPRRun(completionVerdictShipped, "")
	shipped.PRVerified, shipped.PRURL = true, "https://github.com/org/r/pull/1"
	runs := []TaskRunRecord{
		shipped,
		noPRRun(completionVerdictIdle, ""),
		noPRRun("", ""),
		noPRRun(completionVerdictNoWorkNeeded, "merged PR #12 already resolves this"),
		noPRRun(completionVerdictNeedsDecision, "decision: which API?"),
		noPRRun(completionVerdictBlocked, "waiting on org/dep's next release"),
		// The hub demotes a tooling block to idle; it stays a block here.
		noPRRun(completionVerdictIdle, "push rejected: the token lacks the workflow scope"),
		noPRRun(completionVerdictWrongBase, "belongs on release-1.2"),
	}
	st := onlyRunStats(t, runs)
	if st.Runs != 8 || st.VerifiedPRRuns != 1 {
		t.Fatalf("runs = %d, verified = %d; want 8/1", st.Runs, st.VerifiedPRRuns)
	}
	if st.NothingToShipRuns != 3 {
		t.Fatalf("charged (nothing_to_ship_runs) = %d, want 3: idle, no verdict and wrong_base", st.NothingToShipRuns)
	}
	want := effectiveRunOutcomeSplit{NoWorkNeededRuns: 1, NeedsDecisionRuns: 1, BlockedRuns: 2, WrongBaseRuns: 1}
	if st.effectiveRunOutcomeSplit != want {
		t.Fatalf("split = %+v, want %+v", st.effectiveRunOutcomeSplit, want)
	}

	// The row's rate and score charge the three (two gave up, one named the
	// wrong branch), not five.
	row := contributeEffectiveModelRow{Model: "split-model", MergedPRs: 10, FirstPassMerged: 9}
	row.setRunStats(st)
	if want := 3.0 / 8.0; row.NothingToShipRate != want {
		t.Fatalf("nothing_to_ship_rate = %v, want %v", row.NothingToShipRate, want)
	}
	idleOnly := make([]TaskRunRecord, len(runs))
	copy(idleOnly, runs)
	for i := 3; i < len(idleOnly); i++ {
		idleOnly[i] = noPRRun(completionVerdictIdle, "")
	}
	worse := contributeEffectiveModelRow{Model: "split-model", MergedPRs: 10, FirstPassMerged: 9}
	worse.setRunStats(onlyRunStats(t, idleOnly))
	if s, w := effectiveModelScore(row), effectiveModelScore(worse); s <= w {
		t.Fatalf("score with concluded runs = %v, not above the all-idle score %v", s, w)
	}
}

// Rework records never join the primary run counts; one that pushed nothing
// is charged by its own factor.
func TestEffectiveRunStatsCountsReworkRuns(t *testing.T) {
	fix := func(push, outcome, kind string) TaskRunRecord {
		return TaskRunRecord{Kind: taskKindFixPR, Model: "split-model", Backend: "claude", Outcome: outcome, FixPush: push, FailureKind: kind}
	}
	base := noPRRun(completionVerdictShipped, "")
	base.PRVerified = true
	runs := []TaskRunRecord{
		base,
		fix(fixPushPushed, outcomeCompleted, ""),
		fix(fixPushNone, outcomeCompleted, ""),
		fix(fixPushNone, outcomeFailed, TaskFailureKindTask),
		fix("", outcomeCompleted, ""),
		// The contributor's own environment: not the model's rework.
		fix("", outcomeFailed, TaskFailureKindEnvironment),
	}
	st := onlyRunStats(t, runs)
	if st.Runs != 1 || st.NothingToShipRuns != 0 || st.FailedRuns != 0 || st.EnvironmentFailedRuns != 0 {
		t.Fatalf("primary counts moved: runs %d, gave up %d, failed %d, env %d", st.Runs, st.NothingToShipRuns, st.FailedRuns, st.EnvironmentFailedRuns)
	}
	if st.ReworkRuns != 4 || st.ReworkPushedRuns != 1 || st.ReworkNoPushRuns != 2 {
		t.Fatalf("rework = %d, pushed %d, no push %d; want 4/1/2", st.ReworkRuns, st.ReworkPushedRuns, st.ReworkNoPushRuns)
	}
	row := contributeEffectiveModelRow{Model: "split-model", MergedPRs: 10, FirstPassMerged: 9}
	row.setRunStats(st)
	clean := contributeEffectiveModelRow{Model: "split-model", MergedPRs: 10, FirstPassMerged: 9}
	clean.setRunStats(onlyRunStats(t, runs[:2]))
	if s, c := effectiveModelScore(row), effectiveModelScore(clean); s >= c {
		t.Fatalf("score with rework that pushed nothing = %v, not below %v", s, c)
	}
}

func TestFixRunPushState(t *testing.T) {
	prs := []WSFixPR{{Repo: "Org/R", Number: 7}}
	cases := []struct{ url, signal, want string }{
		{"https://github.com/org/r/pull/7", "", fixPushPushed},
		{"https://github.com/org/r/pull/7", completionSignalVerdict, fixPushPushed},
		{"https://github.com/org/r/pull/8", completionSignalVerdict, fixPushNone},
		{"", completionSignalVerdict, fixPushNone},
		{"", completionSignalChromeIdle, fixPushNone},
		{"", "", ""},
		{"", "something-else", ""},
	}
	for _, tc := range cases {
		if got := fixRunPushState(prs, tc.url, tc.signal); got != tc.want {
			t.Errorf("fixRunPushState(%q, %q) = %q, want %q", tc.url, tc.signal, got, tc.want)
		}
	}
	if got := fixFailedPushState(TaskFailureKindTask); got != fixPushNone {
		t.Errorf("task failure push = %q, want not pushed", got)
	}
	if got := fixFailedPushState(""); got != "" {
		t.Errorf("unspecified failure push = %q, want unknown", got)
	}
}

// Test 2 of the issue: a fix-pr task that finishes with no push writes a
// rework record of kind fix-pr, counted as a rework run with no push for
// its model, and nothing in the primary task-run log.
func TestFixTaskWithNoPushWritesReworkRecord(t *testing.T) {
	hub, c, fix, _, _ := spawnedFixForDecline(t)
	dir := t.TempDir()
	hub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	c.mu.Lock()
	c.model, c.cliBackend = "rework-model", "claude"
	c.mu.Unlock()

	(&wsSession{h: hub, contributor: c}).handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: fix.TaskID, TaskGen: fix.TaskGen,
		CompletionSignal: completionSignalVerdict,
	})

	if _, err := os.Stat(hub.taskRunLogFile); !os.IsNotExist(err) {
		t.Fatalf("primary task-run log written for a fix-pr task (err %v)", err)
	}
	runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("rework records = %d, want 1: %+v", len(runs), runs)
	}
	rec := runs[0]
	if rec.Kind != taskKindFixPR || rec.FixPush != fixPushNone || rec.Outcome != outcomeCompleted ||
		rec.Model != "rework-model" || rec.Username != "bob" || rec.TaskID != fix.TaskID ||
		len(rec.FixPRs) != 1 || !strings.EqualFold(rec.FixPRs[0], "org/r#7") {
		t.Fatalf("rework record = %+v", rec)
	}
	st := onlyRunStats(t, runs)
	if st.Runs != 0 || st.ReworkRuns != 1 || st.ReworkNoPushRuns != 1 {
		t.Fatalf("stats = runs %d, rework %d, no push %d; want 0/1/1", st.Runs, st.ReworkRuns, st.ReworkNoPushRuns)
	}
}

// Test 3 of the issue: the summary reason lists the split, not one "shipped
// nothing" percentage.
func TestGovernorPRModelsSummaryReasonListsRunSplit(t *testing.T) {
	c := summaryConfig("solo", 10, 8, 0)
	// The summary row reads the model bucket's effectiveness, which covers
	// every configuration of the model, not a configuration's own.
	eff := governorPRModelEffectiveness{
		RunCount: 40, VerifiedPRRuns: 25, NothingToShipRuns: 7,
		NothingToShipRate: 7.0 / 40.0, NothingToShipRateN: 40,
		effectiveRunOutcomeSplit: effectiveRunOutcomeSplit{
			NoWorkNeededRuns: 5, NeedsDecisionRuns: 3,
			ReworkRuns: 9, ReworkPushedRuns: 3, ReworkNoPushRuns: 6,
		},
	}
	resp := governorPRModelsResponse{Window: "30d", Buckets: []governorPRModelBucket{{Model: "m", Effectiveness: eff, Configurations: []governorPRModelConfiguration{c}}}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	r := got.Rows[0]
	want := "of 40 runs: 25 opened a PR, 5 found nothing to do, 3 asked a person, 7 gave up; 6 rework runs pushed nothing"
	if !strings.Contains(r.Reason, want) || strings.Contains(r.Reason, "shipped nothing") {
		t.Fatalf("reason = %q, want it to contain %q", r.Reason, want)
	}
}
