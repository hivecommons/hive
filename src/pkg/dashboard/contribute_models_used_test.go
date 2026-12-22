package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// contribute_models_used_test.go - hivecommons/hive#25038: the relay reports
// every model its task's own session records show the run used
// (models_used), the hub bounds and stores it on the run record, and the
// effective-models rows aggregate the turn counts so a reader can see when a
// row's runs were not one model alone.

func TestSanitizeModelsUsed(t *testing.T) {
	got := sanitizeModelsUsed([]RunModelUsage{
		{Model: "anthropic/claude-opus-5", Turns: 42, Tokens: 51000, SubagentTurns: 0},
		{Model: "  anthropic/claude-haiku-5  ", Turns: 14, Tokens: 900, SubagentTurns: 14},
		{Model: "", Turns: 5},                                       // no model: dropped
		{Model: "no-turns", Turns: 0},                               // no turns: dropped
		{Model: "negative", Turns: -3},                              // dropped
		{Model: "absurd", Turns: modelsUsedMaxTurns + 1},            // dropped
		{Model: "subagent-above-turns", Turns: 2, SubagentTurns: 9}, // subagent count clamped off
	})
	want := []RunModelUsage{
		{Model: "anthropic/claude-opus-5", Turns: 42, Tokens: 51000},
		{Model: "anthropic/claude-haiku-5", Turns: 14, Tokens: 900, SubagentTurns: 14},
		{Model: "subagent-above-turns", Turns: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("sanitizeModelsUsed kept %d rows, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if sanitizeModelsUsed(nil) != nil {
		t.Error("nil report must stay nil")
	}
	if sanitizeModelsUsed([]RunModelUsage{{Model: "x", Turns: 0}}) != nil {
		t.Error("report with no usable row must become nil")
	}
	// More rows than the cap keep the most-used models, most turns first.
	many := make([]RunModelUsage, modelsUsedMaxRows+4)
	for i := range many {
		many[i] = RunModelUsage{Model: string(rune('a'+i%26)) + "-" + string(rune('0'+i/26)), Turns: i + 1}
	}
	capped := sanitizeModelsUsed(many)
	if len(capped) != modelsUsedMaxRows {
		t.Fatalf("capped to %d rows, want %d", len(capped), modelsUsedMaxRows)
	}
	for i := 1; i < len(capped); i++ {
		if capped[i-1].Turns < capped[i].Turns {
			t.Fatalf("rows not sorted by turns desc: %+v", capped)
		}
	}
}

func TestModelsUsedRunRecordRoundTrip(t *testing.T) {
	in := TaskRunRecord{Model: "anthropic/claude-opus-5", ModelsUsed: []RunModelUsage{
		{Model: "anthropic/claude-opus-5", Turns: 42, Tokens: 51000},
		{Model: "anthropic/claude-haiku-5", Turns: 14, Tokens: 900, SubagentTurns: 14},
	}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out TaskRunRecord
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.ModelsUsed) != len(in.ModelsUsed) || out.ModelsUsed[1] != in.ModelsUsed[1] {
		t.Errorf("round trip = %+v", out.ModelsUsed)
	}
	legacy, _ := json.Marshal(TaskRunRecord{Model: "m"})
	if strings.Contains(string(legacy), "models_used") {
		t.Errorf("legacy record gained fields: %s", legacy)
	}
}

// A terminal frame's breakdown is booked on the run record, sanitized, for a
// completion and a failure alike.
//
// Each case is its own subtest on purpose: setupWSTest redirects the
// contributor store through t.Setenv and registers its teardown (hub close,
// wait for every HandleWS to unwind, then restore the globals), and a plain
// loop switches the redirect to the next case's directory while the previous
// case's deferred profile writes are still in flight. A late write then lands
// in the new directory, the next register answers "Already registered" with
// no registration_token, and the auth handshake fails as "no live
// connection" — a flake, not a verdict about the booking.
func TestTerminalFrameModelsUsedBooked(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame WSMessage
	}{
		{"complete", WSMessage{Type: "task_complete", Result: "completed", ModelsUsed: []RunModelUsage{
			{Model: "anthropic/claude-opus-5", Turns: 42, Tokens: 51000},
			{Model: "anthropic/claude-haiku-5", Turns: 14, SubagentTurns: 14},
			{Model: "junk", Turns: -1},
		}}},
		{"failed", WSMessage{Type: "task_failed", Reason: "tests failed", ModelsUsed: []RunModelUsage{
			{Model: "anthropic/claude-opus-5", Turns: 7},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := scratchRunLog(t)
			s, ts := setupWSTest(t)
			user := "terminalmodelsused"
			conn, reg := authWithModelSource(t, s, ts, user, modelSourceObserved, "")
			defer conn.Close()
			defer ts.Close()
			holder := mustConn(t, s.contributeHub, reg["contributor_id"])
			holder.mu.Lock()
			holder.currentTask = &WSTaskAssign{TaskID: "t-models-used", Kind: "issue", Repo: "acme/widgets", Number: 1}
			holder.mu.Unlock()
			frame := tc.frame
			frame.TaskID = "t-models-used"
			if err := conn.WriteJSON(frame); err != nil {
				t.Fatalf("send %s: %v", frame.Type, err)
			}
			var rec *TaskRunRecord
			waitFor(t, func() bool {
				recs, err := readTaskRunsForUser(path, user, time.Hour, 10)
				if err != nil {
					return false
				}
				for i := range recs {
					if recs[i].TaskID == "t-models-used" {
						rec = &recs[i]
						return true
					}
				}
				return false
			}, "run record with models_used")
			wantRows := sanitizeModelsUsed(tc.frame.ModelsUsed)
			if len(rec.ModelsUsed) != len(wantRows) {
				t.Fatalf("booked %d rows, want %d: %+v", len(rec.ModelsUsed), len(wantRows), rec.ModelsUsed)
			}
			for i := range wantRows {
				if rec.ModelsUsed[i] != wantRows[i] {
					t.Errorf("row %d = %+v, want %+v", i, rec.ModelsUsed[i], wantRows[i])
				}
			}
		})
	}
}

// A task_progress frame refreshes the live breakdown, so a run that ends
// with no terminal frame (abandoned, disconnected) is booked with the last
// report rather than none.
func TestProgressRefreshesModelsUsed(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	conn, reg := authWithModelSource(t, s, ts, "progressmodelsused", modelSourceObserved, "")
	defer conn.Close()
	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	holder.currentTask = &WSTaskAssign{TaskID: "t-progress-models", Kind: "issue", Repo: "acme/widgets", Number: 1}
	holder.mu.Unlock()
	if err := conn.WriteJSON(WSMessage{Type: "task_progress", TaskID: "t-progress-models", ModelsUsed: []RunModelUsage{
		{Model: "anthropic/claude-opus-5", Turns: 3},
	}}); err != nil {
		t.Fatalf("send task_progress: %v", err)
	}
	waitFor(t, func() bool {
		holder.mu.Lock()
		defer holder.mu.Unlock()
		return len(holder.modelsUsed) == 1 && holder.modelsUsed[0].Turns == 3
	}, "live models_used on the connection")
}

// The breakdown belongs to one task: a frame that carries none (an older
// relay) keeps the last report for the SAME task, and the first frame naming
// a different task drops it, so the next task's records never carry the
// previous task's breakdown.
func TestSetModelsUsedTaskScoped(t *testing.T) {
	c := &ContributorConnection{}
	rows := []RunModelUsage{{Model: "anthropic/claude-opus-5", Turns: 3}}
	c.setModelsUsedLocked("t-a", rows)
	if len(c.modelsUsed) != 1 || c.modelsUsed[0].Turns != 3 {
		t.Fatalf("report not recorded: %+v", c.modelsUsed)
	}
	c.setModelsUsedLocked("t-a", nil)
	if len(c.modelsUsed) != 1 {
		t.Fatal("a frame without models_used wiped the same task's report")
	}
	c.setModelsUsedLocked("t-b", nil)
	if c.modelsUsed != nil || c.modelsUsedTask != "t-b" {
		t.Fatalf("a frame for a different task kept the old report: %+v (%q)", c.modelsUsed, c.modelsUsedTask)
	}
	c.setModelsUsedLocked("", rows)
	if len(c.modelsUsed) != 1 {
		t.Fatal("a frame with no task id must not drop the report")
	}
}

// The rankings aggregation: a row's runs' models_used turn counts become the
// row's mixed-model evidence, other models counted against the record's own
// canonical model, rework runs excluded like every other run count.
func TestEffectiveRunStatsModelsUsedTurns(t *testing.T) {
	runs := []TaskRunRecord{
		{Model: "claude-opus-5", Backend: "claude", Outcome: outcomeCompleted, ModelsUsed: []RunModelUsage{
			{Model: "claude-opus-5", Turns: 40},
			{Model: "claude-haiku-5", Turns: 10, SubagentTurns: 10},
		}},
		{Model: "claude-opus-5", Backend: "claude", Outcome: outcomeCompleted, ModelsUsed: []RunModelUsage{
			{Model: "claude-opus-5", Turns: 50},
		}},
		// A rework run's breakdown never joins the primary row's tally.
		{Model: "claude-opus-5", Backend: "claude", Outcome: outcomeCompleted, Kind: taskKindFixPR, ModelsUsed: []RunModelUsage{
			{Model: "claude-haiku-5", Turns: 99, SubagentTurns: 99},
		}},
		// A run with no breakdown (older relay) contributes nothing.
		{Model: "claude-opus-5", Backend: "claude", Outcome: outcomeCompleted},
	}
	st := onlyRunStats(t, runs)
	if st.turnsTotal != 100 || st.turnsOther != 10 {
		t.Fatalf("turns = %d total / %d other, want 100/10", st.turnsTotal, st.turnsOther)
	}
	row := contributeEffectiveModelRow{Model: "claude-opus-5"}
	row.setRunStats(st)
	if row.TurnCount != 100 || row.OtherModelTurns != 10 {
		t.Fatalf("row turns = %d/%d, want 100/10", row.TurnCount, row.OtherModelTurns)
	}
	if row.OtherModelTurnShare < 0.0999 || row.OtherModelTurnShare > 0.1001 {
		t.Fatalf("other-model turn share = %v, want 0.1", row.OtherModelTurnShare)
	}
	// No run reporting a breakdown leaves the row's fields unset (unknown).
	none := onlyRunStats(t, runs[:1])
	none.turnsTotal, none.turnsOther = 0, 0
	bare := contributeEffectiveModelRow{Model: "claude-opus-5"}
	bare.setRunStats(none)
	if bare.TurnCount != 0 || bare.OtherModelTurns != 0 || bare.OtherModelTurnShare != 0 {
		t.Fatalf("row without breakdown = %d/%d/%v", bare.TurnCount, bare.OtherModelTurns, bare.OtherModelTurnShare)
	}
}

// The run-history API serves the stored breakdown unchanged.
func TestContributeRunsServesModelsUsed(t *testing.T) {
	rec := TaskRunRecord{TS: time.Now().UTC().Format(time.RFC3339), Username: "runsmodels", TaskID: "t-1", Outcome: outcomeCompleted, Model: "claude-opus-5",
		ModelsUsed: []RunModelUsage{{Model: "claude-haiku-5", Turns: 14, SubagentTurns: 14}}}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	s, ts := setupWSTest(t)
	defer ts.Close()
	writeTaskRunLog(t, s, []string{string(b)})
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/contribute/runs?username=runsmodels", nil)
	s.mux.ServeHTTP(w, r)
	body := w.Body.String()
	for _, want := range []string{`"models_used":[{"model":"claude-haiku-5","turns":14,"subagent_turns":14}]`} {
		if !strings.Contains(body, want) {
			t.Errorf("run history lacks %s: %s", want, body)
		}
	}
}
