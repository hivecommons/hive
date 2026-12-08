package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Eval receive-side tests (hivecommons/hive#22336, family #22316): eval
// results live ONLY in the eval log, are validated against the v6 eval
// queue (#22369), a task_complete with a PR URL naming an eval entry is
// refused and logged as a violation, diffs are capped and token-redacted
// before storage, and a relay that never declares the capability is
// unaffected.

// evalTestConn builds a connection on a hub whose disk is redirected to a
// temp dir, with one queue entry offered to the connection's run
// configuration exactly the way selectTaskOrEval would hand it out.
func evalTestConn(t *testing.T) (*ContributeWSHub, *ContributorConnection, EvalQueueEntry, *wsSession) {
	t.Helper()
	hub, s := covK2Hub(t)
	s.contributeHub = hub
	if s.deps == nil || s.deps.Config == nil {
		t.Fatal("test server has no config")
	}
	s.deps.Config.Hub.ContributeEvalEnabled = true
	conn := &ContributorConnection{
		profile:         &ContributorProfile{GitHubUsername: "Karibhou", ContributorID: "cid-1"},
		role:            "contributor",
		cliBackend:      "claude",
		model:           "claude-sonnet-5.5",
		reasoningEffort: "high",
	}
	entry := evalOfferTo(t, hub, conn)
	return hub, conn, entry, &wsSession{h: hub, contributor: conn}
}

// evalOfferTo queues one entry (wanted 1, so a single result retires it)
// and hands it to the connection's run configuration, mirroring an
// eval_assign the hub actually sent.
func evalOfferTo(t *testing.T, hub *ContributeWSHub, conn *ContributorConnection) EvalQueueEntry {
	t.Helper()
	added, err := hub.evalQueueStore().Enqueue([]EvalQueueEntry{{Repo: "acme/repo", Number: 42, BaseSHA: "abc123", WantedConfigurations: 1}}, "op", time.Now())
	if err != nil || len(added) != 1 {
		t.Fatalf("enqueue: added=%v err=%v", added, err)
	}
	entry, ok := hub.evalQueueStore().Offer(identityOf(conn), evalConfigurationKey(conn), 5, time.Now())
	if !ok {
		t.Fatal("eval entry not offered to the connection's configuration")
	}
	return entry
}

func readEvalLog(t *testing.T, hub *ContributeWSHub) []EvalRunRecord {
	t.Helper()
	recs, err := readEvalRuns(hub.evalRunLogPath(), 0)
	if err != nil {
		t.Fatalf("read eval log: %v", err)
	}
	return recs
}

func readTaskRunLogFile(t *testing.T, hub *ContributeWSHub) string {
	t.Helper()
	data, err := os.ReadFile(hub.taskRunLogPath())
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("read task-run log: %v", err)
	}
	return string(data)
}

// TestEvalResultStoredOnlyInEvalLog: an eval_result lands in eval-runs.jsonl
// and leaves the task-run log untouched - the separation every production
// reader depends on. The queue entry retires once it has its result.
func TestEvalResultStoredOnlyInEvalLog(t *testing.T) {
	hub, _, entry, sess := evalTestConn(t)
	before := readTaskRunLogFile(t, hub)

	sess.handleEvalResult(WSMessage{
		Type: "eval_result", TaskID: entry.EvalID, EvalID: entry.EvalID,
		Result: "completed", Diff: "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n",
		EvalDurationS: 12.5,
		EvalTests:     &EvalTestReport{Command: "npm test", Passed: 3, Failed: 0, ExitCode: 0},
	})

	recs := readEvalLog(t, hub)
	if len(recs) != 1 {
		t.Fatalf("want 1 eval record, got %d", len(recs))
	}
	rec := recs[0]
	if rec.EvalID != entry.EvalID || rec.TaskID != entry.EvalID || rec.Outcome != evalOutcomeCompleted {
		t.Fatalf("record mismatch: %+v", rec)
	}
	if rec.Repo != "acme/repo" || rec.Number != 42 || rec.BaseSHA != "abc123" {
		t.Fatalf("queue identity not recorded: %+v", rec)
	}
	if rec.Tests == nil || rec.Tests.Passed != 3 {
		t.Fatalf("test report not stored: %+v", rec.Tests)
	}
	if after := readTaskRunLogFile(t, hub); after != before {
		t.Fatalf("eval traffic wrote the task-run log:\n%s", after)
	}
	queued := hub.evalQueueStore().List()[0]
	if len(queued.Results) != 1 || !queued.retired() {
		t.Fatalf("queue entry not retired by its result: %+v", queued)
	}
}

// TestEvalResultRefusedForUnofferedConfiguration: a result is stored only
// when it comes from a configuration the entry was actually offered to, and
// only once - the queue stays the dispatch authority.
func TestEvalResultRefusedForUnofferedConfiguration(t *testing.T) {
	hub, _, entry, sess := evalTestConn(t)
	// A second entry nobody was offered: its id names a real eval, but this
	// connection never ran it.
	other, err := hub.evalQueueStore().Enqueue([]EvalQueueEntry{{Repo: "acme/repo", Number: 43, BaseSHA: "abc123"}}, "op", time.Now())
	if err != nil || len(other) != 1 {
		t.Fatalf("enqueue: added=%v err=%v", other, err)
	}
	sess.handleEvalResult(WSMessage{
		Type: "eval_result", TaskID: other[0].EvalID, EvalID: other[0].EvalID,
		Result: "completed",
	})
	if recs := readEvalLog(t, hub); len(recs) != 0 {
		t.Fatalf("result for an unoffered configuration was stored: %+v", recs)
	}
	// A frame naming no queued eval at all is refused.
	sess.handleEvalResult(WSMessage{Type: "eval_result", TaskID: "ev-nope", EvalID: "ev-nope"})
	if recs := readEvalLog(t, hub); len(recs) != 0 {
		t.Fatalf("result for an unknown eval was stored: %+v", recs)
	}
	// The offered entry's first result is stored, and a replay of it is
	// refused as a duplicate.
	sess.handleEvalResult(WSMessage{
		Type: "eval_result", TaskID: entry.EvalID, EvalID: entry.EvalID,
		Result: "completed",
	})
	if recs := readEvalLog(t, hub); len(recs) != 1 {
		t.Fatalf("want 1 eval record, got %d", len(recs))
	}
	sess.handleEvalResult(WSMessage{
		Type: "eval_result", TaskID: entry.EvalID, EvalID: entry.EvalID,
		Result: "completed",
	})
	if recs := readEvalLog(t, hub); len(recs) != 1 {
		t.Fatalf("duplicate result was stored: %+v", recs)
	}
}

// TestEvalResultRunConfigAndModel: the stored record keys the result by the
// connection's model/effort/configuration so ratings aggregate identically
// to production rows.
func TestEvalResultRunConfigAndModel(t *testing.T) {
	hub, _, entry, sess := evalTestConn(t)
	sess.handleEvalResult(WSMessage{
		Type: "eval_result", TaskID: entry.EvalID, EvalID: entry.EvalID,
		Result: "completed", Model: "gpt-6.2-sol", ReasoningEffort: "max",
	})
	recs := readEvalLog(t, hub)
	if len(recs) != 1 || recs[0].Model != "gpt-6.2-sol" || recs[0].Effort != "max" {
		t.Fatalf("model/effort not recorded: %+v", recs)
	}
	if recs[0].RunConfig == nil || recs[0].RunConfig.ID == "" {
		t.Fatalf("run configuration not captured: %+v", recs[0].RunConfig)
	}
}

// TestEvalTaskCompleteWithPRURLRefused: a task_complete naming an eval entry
// is a sandbox policy violation - refused, recorded in the eval log with the
// violation flag, and never booked as production work.
func TestEvalTaskCompleteWithPRURLRefused(t *testing.T) {
	hub, _, entry, sess := evalTestConn(t)
	before := readTaskRunLogFile(t, hub)

	sess.handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: entry.EvalID,
		Result: "completed", PRURL: "https://github.com/acme/repo/pull/99",
	})

	recs := readEvalLog(t, hub)
	if len(recs) != 1 {
		t.Fatalf("want 1 violation record in the eval log, got %d", len(recs))
	}
	if !recs[0].Violation || recs[0].Outcome != evalOutcomeFailed {
		t.Fatalf("violation not recorded as a failed eval run: %+v", recs[0])
	}
	if !strings.Contains(recs[0].Reason, "violation") {
		t.Fatalf("violation reason not stored: %q", recs[0].Reason)
	}
	if after := readTaskRunLogFile(t, hub); after != before {
		t.Fatalf("refused eval completion wrote the task-run log:\n%s", after)
	}
}

// TestEvalTaskFailedGoesToEvalLog: a task_failed naming an eval entry is
// eval data, never a production failure row.
func TestEvalTaskFailedGoesToEvalLog(t *testing.T) {
	hub, _, entry, sess := evalTestConn(t)
	before := readTaskRunLogFile(t, hub)

	sess.handleTaskFailed(WSMessage{
		Type: "task_failed", TaskID: entry.EvalID,
		Reason: "agent crashed",
	})

	recs := readEvalLog(t, hub)
	if len(recs) != 1 || recs[0].Outcome != evalOutcomeFailed || recs[0].Reason != "agent crashed" {
		t.Fatalf("eval failure not recorded in the eval log: %+v", recs)
	}
	if after := readTaskRunLogFile(t, hub); after != before {
		t.Fatalf("eval failure wrote the task-run log:\n%s", after)
	}
}

// TestEvalFramesForHeldProductionWorkNotSwallowed: an eval guard must not
// swallow frames for work the connection actually holds.
func TestEvalFramesForHeldProductionWorkNotSwallowed(t *testing.T) {
	hub, conn, entry, sess := evalTestConn(t)
	conn.mu.Lock()
	conn.currentTask = &WSTaskAssign{TaskID: entry.EvalID, Kind: TaskKindIssue, Repo: "acme/repo", Number: 42}
	conn.mu.Unlock()
	if sess.rejectEvalTaskComplete(WSMessage{Type: "task_complete", TaskID: entry.EvalID, PRURL: "https://x/pull/1"}) {
		t.Fatal("a task_complete for held production work was treated as eval")
	}
	if sess.handleEvalTaskFailed(WSMessage{Type: "task_failed", TaskID: entry.EvalID, Reason: "r"}) {
		t.Fatal("a task_failed for held production work was treated as eval")
	}
	if recs := readEvalLog(t, hub); len(recs) != 0 {
		t.Fatalf("production frames were routed into the eval log: %+v", recs)
	}
}

// TestBoundEvalDiffCapsAndRedacts: the stored diff is byte-capped with a
// marker and token-redacted - the eval log is operator-readable and
// durable, so the same boundary rules as the task-run log's free text
// apply.
func TestBoundEvalDiffCapsAndRedacts(t *testing.T) {
	huge := strings.Repeat("+++ b/file.go\n@@ -1,2 +1,2 @@\n context\n-old\n+new\n", 6000)
	bounded := boundEvalDiff(huge)
	if len(bounded) > evalDiffMaxBytes+len(evalDiffTruncationMarker)+1024 {
		t.Fatalf("diff not capped: %d bytes", len(bounded))
	}
	if !strings.Contains(bounded, "truncated") {
		t.Fatal("capped diff does not carry the truncation marker")
	}

	withToken := "+++ b/x.go\n@@ -1 +1 @@\n-ghp_0123456789012345678901234567890123456789\n+ok\n"
	redacted := boundEvalDiff(withToken)
	if strings.Contains(redacted, "ghp_0123456789012345678901234567890123456789") {
		t.Fatalf("diff token not redacted:\n%s", redacted)
	}
}

// TestEvalDeclarationSanitizing: the capability declaration is bounded by
// the v6 queue's cap and a relay that declares nothing is unaffected (the
// protocol child's old-relays criterion).
func TestEvalDeclarationSanitizing(t *testing.T) {
	var none ContributorCapabilities
	if !none.IsZero() {
		t.Fatal("empty declaration is not zero")
	}
	if (&ContributorEvalDeclaration{}).dailyCap() != 0 {
		t.Fatal("a declaration without opt-in has budget")
	}
	san := ContributorCapabilities{Eval: &ContributorEvalDeclaration{OptIn: true, MaxPerDay: 100000}}.Sanitized()
	if san.Eval == nil || san.Eval.MaxPerDay != evalMaxDailyCap {
		t.Fatalf("max_per_day not clamped: %+v", san.Eval)
	}
	if san.Eval.dailyCap() != evalMaxDailyCap {
		t.Fatalf("clamped declaration does not report its cap: %+v", san.Eval)
	}
	noCap := ContributorCapabilities{Eval: &ContributorEvalDeclaration{OptIn: true}}.Sanitized()
	if noCap.Eval == nil || noCap.Eval.dailyCap() != evalDefaultDailyCap {
		t.Fatalf("opt-in without a cap must read as the conservative default: %+v", noCap.Eval)
	}
}

// TestEvalRunLogRotation: the eval log rotates at its cap like the task-run
// log, so a chatty relay cannot grow it unboundedly.
func TestEvalRunLogRotation(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.evalRunLogFile = filepath.Join(t.TempDir(), "eval-runs.jsonl")
	for i := 0; i < 50; i++ {
		hub.appendEvalRun(EvalRunRecord{
			EvalID: "ev-1", TaskID: "t", Username: "u",
			Outcome: evalOutcomeCompleted,
			Diff:    strings.Repeat("x", (evalRunLogMaxBytes/32)+1),
		})
	}
	if _, err := os.Stat(hub.evalRunLogPath() + ".1"); err != nil {
		t.Fatalf("eval log did not rotate: %v", err)
	}
	st, err := os.Stat(hub.evalRunLogPath())
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() >= evalRunLogMaxBytes*2 {
		t.Fatalf("eval log exceeds the rotation bound: %d", st.Size())
	}
}

// TestEvalDayStartIsUTC: the budget window boundary is UTC so a relay and a
// hub in different timezones agree on when the counter resets.
func TestEvalDayStartIsUTC(t *testing.T) {
	now, err := time.Parse(time.RFC3339, "2026-12-08T23:59:59Z")
	if err != nil {
		t.Fatal(err)
	}
	start := evalDayStart(now)
	if got := start.Format("2006-01-02"); got != "2026-12-08" {
		t.Fatalf("day start = %s, want 2026-12-08", got)
	}
	plus := now.Add(2 * time.Second)
	if got := evalDayStart(plus).Format("2006-01-02"); got != "2026-12-09" {
		t.Fatalf("day rollover = %s, want 2026-12-09", got)
	}
}

// TestEvalResultsExcludedFromRunStats: eval rows never reach the
// production run readers - the effective-models run source and run stats
// see only task_runs.jsonl.
func TestEvalResultsExcludedFromRunStats(t *testing.T) {
	hub, _, entry, sess := evalTestConn(t)
	sess.handleEvalResult(WSMessage{
		Type: "eval_result", TaskID: entry.EvalID, EvalID: entry.EvalID,
		Result: "completed", Model: "eval-only-model",
	})
	runs, rotated, err := readEffectiveModelRuns(hub.taskRunLogPath(), 0)
	if err != nil {
		t.Fatalf("readEffectiveModelRuns: %v", err)
	}
	if rotated {
		t.Fatal("unexpected rotation flag")
	}
	for _, r := range runs {
		if r.Model == "eval-only-model" {
			t.Fatalf("eval model leaked into the production run source: %+v", r)
		}
	}
	stats, total, err := readTaskRunStats(hub.taskRunLogPath(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(stats) != 0 {
		t.Fatalf("eval traffic reached run stats: total=%d stats=%d", total, len(stats))
	}
}

// TestEvalResultJSONShape pins the stored record's wire shape: the fields
// the scoring and rating passes read are stable.
func TestEvalResultJSONShape(t *testing.T) {
	hub, _, entry, sess := evalTestConn(t)
	sess.handleEvalResult(WSMessage{
		Type: "eval_result", TaskID: entry.EvalID, EvalID: entry.EvalID,
		Result: "completed", Diff: "d", EvalDurationS: 1,
		EvalUsage: map[string]*EvalRoleUsage{"executor": {InputTokens: 10, OutputTokens: 2}},
	})
	data, err := os.ReadFile(hub.evalRunLogPath())
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"ts", "eval_id", "task_id", "repo", "number", "base_sha", "username", "outcome"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("stored eval record missing %q: %v", key, raw)
		}
	}
	usage, ok := raw["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not stored: %v", raw["usage"])
	}
	if ex, ok := usage["executor"].(map[string]any); !ok || ex["input_tokens"] != float64(10) {
		t.Fatalf("per-role usage shape wrong: %v", raw["usage"])
	}
}
