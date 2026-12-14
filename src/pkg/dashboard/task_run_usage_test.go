package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// #22331/#22349: the usage object a relay reports is bounded at parse time.
// Unknown role keys, negative, fractional, non-numeric and absurd values are
// dropped without failing the frame; a report with nothing usable reads as
// unknown (nil), never as zeros.
func TestRunUsageUnmarshalBoundsAndDrops(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want *RunUsage
	}{
		{
			name: "valid per-role counts are kept",
			raw:  `{"executor":{"input_tokens":10,"output_tokens":5,"cache_read_tokens":2,"cache_write_tokens":1},"advisor":{"input_tokens":3}}`,
			want: &RunUsage{
				Executor: &RunRoleUsage{Input: 10, Output: 5, CacheRead: 2, CacheWrite: 1},
				Advisor:  &RunRoleUsage{Input: 3},
			},
		},
		{
			name: "unknown role keys are dropped",
			raw:  `{"executor":{"input_tokens":7},"planner":{"input_tokens":9},"reviewer":{"input_tokens":9}}`,
			want: &RunUsage{Executor: &RunRoleUsage{Input: 7}},
		},
		{
			name: "negative counts are dropped",
			raw:  `{"executor":{"input_tokens":-5,"output_tokens":3}}`,
			want: &RunUsage{Executor: &RunRoleUsage{Output: 3}},
		},
		{
			name: "non-numeric values are dropped",
			raw:  `{"executor":{"input_tokens":"many","output_tokens":4}}`,
			want: &RunUsage{Executor: &RunRoleUsage{Output: 4}},
		},
		{
			name: "fractional values are dropped",
			raw:  `{"executor":{"input_tokens":2.5,"output_tokens":4}}`,
			want: &RunUsage{Executor: &RunRoleUsage{Output: 4}},
		},
		{
			name: "absurd values are dropped",
			raw:  `{"executor":{"input_tokens":` + jsonInt(maxRunUsageTokens+1) + `,"output_tokens":4}}`,
			want: &RunUsage{Executor: &RunRoleUsage{Output: 4}},
		},
		{
			name: "a role whose every field was dropped is absent, not zero",
			raw:  `{"executor":{"input_tokens":-1},"prewalk":{"input_tokens":2}}`,
			want: &RunUsage{Prewalk: &RunRoleUsage{Input: 2}},
		},
		{
			name: "an empty object reads as not reported",
			raw:  `{}`,
			want: nil,
		},
		{
			name: "junk reads as not reported",
			raw:  `"not an object"`,
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A pointer, the shape TaskRunRecord.Usage and WSMessage.Usage
			// use. Nothing usable must leave a value the consumers read as
			// unknown (known() false), never one that reads as reported
			// zeros - which is what the wire shape cannot express.
			var u *RunUsage
			if err := json.Unmarshal([]byte(tc.raw), &u); err != nil {
				t.Fatalf("a junk usage object must not fail the frame: %v", err)
			}
			if u != nil && !u.known() {
				u = nil
			}
			assertRunUsage(t, u, tc.want)
		})
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func assertRunUsage(t *testing.T, got, want *RunUsage) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
	if got == nil {
		return
	}
	if !equalRole(got.Executor, want.Executor) || !equalRole(got.Prewalk, want.Prewalk) || !equalRole(got.Advisor, want.Advisor) {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
}

func equalRole(a, b *RunRoleUsage) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	return *a == *b
}

// The boundary value itself is the largest count the hub stores.
func TestRunUsageAcceptsCeiling(t *testing.T) {
	raw := `{"executor":{"input_tokens":` + jsonInt(maxRunUsageTokens) + `}}`
	var u RunUsage
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	if u.Executor == nil || u.Executor.Input != maxRunUsageTokens {
		t.Fatalf("ceiling value must be kept, got %+v", u)
	}
}

// A terminal frame carrying a usage object parses into the frame's
// role-keyed usage map with per-field bounding, and the terminal-frame
// conversion keeps only the three known roles; a frame without one leaves
// the conversion nil (unknown).
func TestWSMessageUsageBoundedOnReceipt(t *testing.T) {
	var msg WSMessage
	raw := `{"type":"task_complete","task_id":"ct-1","usage":{"executor":{"input_tokens":9,"output_tokens":-4},"rogue":{"input_tokens":1},"prewalk":{"input_tokens":"many"}}}`
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatalf("junk usage must not fail the frame: %v", err)
	}
	if msg.Type != "task_complete" || msg.TaskID != "ct-1" {
		t.Fatalf("frame fields = %q %q", msg.Type, msg.TaskID)
	}
	if got := msg.EvalUsage["executor"]; got == nil || got.InputTokens != 9 || got.OutputTokens != 0 {
		t.Fatalf("executor counts = %+v, want input 9 and the negative output dropped", got)
	}
	if got := msg.EvalUsage["prewalk"]; got == nil || *got != (EvalRoleUsage{}) {
		t.Fatalf("a role whose every count was junk must read as empty, got %+v", got)
	}
	// The terminal-frame conversion drops the unknown role and the empty one.
	assertRunUsage(t, runUsageFromEvalRoles(msg.EvalUsage), &RunUsage{Executor: &RunRoleUsage{Input: 9}})

	var bare WSMessage
	if err := json.Unmarshal([]byte(`{"type":"task_failed","task_id":"ct-2"}`), &bare); err != nil {
		t.Fatal(err)
	}
	if runUsageFromEvalRoles(bare.EvalUsage) != nil {
		t.Fatal("a relay that sends no usage must leave it unknown")
	}
}

// The stored record round-trips: usage survives the append and the read back,
// and a record without usage reads back without it - unknown, never zeros.
func TestTaskRunRecordUsageRoundTrip(t *testing.T) {
	path := scratchRunLog(t)
	var hub *ContributeWSHub
	hub.appendTaskRun(TaskRunRecord{
		TaskID:   "ct-1",
		Username: "alice",
		Backend:  "omp",
		Model:    "qwen",
		Outcome:  outcomeCompleted,
		Usage: &RunUsage{
			Executor: &RunRoleUsage{Input: 100, Output: 10},
			Advisor:  &RunRoleUsage{Input: 7},
		},
	})
	hub.appendTaskRun(TaskRunRecord{
		TaskID:   "ct-2",
		Username: "alice",
		Backend:  "codex",
		Model:    "gpt",
		Outcome:  outcomeFailed,
	})
	recs, err := readTaskRunsForUser(path, "alice", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("read back %d records, want 2", len(recs))
	}
	// Both records share a write second, so find them by task id rather
	// than relying on the newest-first ordering.
	byTask := map[string]TaskRunRecord{}
	for _, rec := range recs {
		byTask[rec.TaskID] = rec
	}
	if got := byTask["ct-2"].Usage; got != nil {
		t.Fatalf("record without usage must read back unknown, got %+v", got)
	}
	assertRunUsage(t, byTask["ct-1"].Usage, &RunUsage{
		Executor: &RunRoleUsage{Input: 100, Output: 10},
		Advisor:  &RunRoleUsage{Input: 7},
	})
	// And the on-disk line omits usage for the unknown record entirely.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("log holds %d lines, want 2", len(lines))
	}
	var withUsage, withoutUsage string
	for _, line := range lines {
		if strings.Contains(line, `"ct-1"`) {
			withUsage = line
		} else {
			withoutUsage = line
		}
	}
	if strings.Contains(withoutUsage, `"usage"`) {
		t.Fatalf("a record without usage must not write a usage key: %s", withoutUsage)
	}
	if !strings.Contains(withUsage, `"usage"`) {
		t.Fatalf("a record with usage must write it: %s", withUsage)
	}
}

// totalTokens sums every reported count, for the run-level medians.
func TestRunUsageTotalTokens(t *testing.T) {
	var nilUsage *RunUsage
	if nilUsage.totalTokens() != 0 {
		t.Fatal("nil usage has no total")
	}
	u := &RunUsage{
		Executor: &RunRoleUsage{Input: 10, Output: 5, CacheRead: 2, CacheWrite: 1},
		Prewalk:  &RunRoleUsage{Input: 3},
	}
	if got := u.totalTokens(); got != 21 {
		t.Fatalf("totalTokens = %d, want 21", got)
	}
	if !u.known() {
		t.Fatal("usage with a role is known")
	}
}

// End to end over the real WebSocket handler (#22331): a task_complete whose
// usage object mixes valid counts with junk must land in the run log with
// exactly the bounded counts, and a completion without usage must land with
// none. The frame itself must never be rejected over its usage.
func TestWSTaskCompleteStoresBoundedUsage(t *testing.T) {
	path := scratchRunLog(t)
	s, ts := setupWSTest(t)
	defer ts.Close()

	body := `{"github_username":"usage-user"}`
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatalf("register response: %v", err)
	}

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"], CLIBackend: "claude", Model: "claude-opus-5"})
	readMsg(t, conn) // auth_ok

	hold := func(taskID string) {
		t.Helper()
		s.contributeHub.mu.RLock()
		var c *ContributorConnection
		for _, candidate := range s.contributeHub.connections {
			c = candidate
		}
		s.contributeHub.mu.RUnlock()
		if c == nil {
			t.Fatal("no live contributor connection")
		}
		c.mu.Lock()
		c.currentTask = &WSTaskAssign{TaskID: taskID, Kind: "issue", Repo: "acme/widgets", Number: 1}
		c.mu.Unlock()
	}
	recordFor := func(taskID string) *TaskRunRecord {
		t.Helper()
		recs, err := readTaskRunsForUser(path, "usage-user", 0, 10)
		if err != nil {
			return nil
		}
		for i := range recs {
			if recs[i].TaskID == taskID {
				return &recs[i]
			}
		}
		return nil
	}

	// One RAW frame whose usage mixes valid counts with junk: an unknown
	// role, a negative count, a string and an over-ceiling value. The hub
	// must drop the junk, keep the counts and still accept the completion.
	hold("ct-usage-1")
	raw := `{"type":"task_complete","task_id":"ct-usage-1","result":"done","usage":{` +
		`"executor":{"input_tokens":500,"output_tokens":50,"cache_read_tokens":5},` +
		`"advisor":{"input_tokens":20},` +
		`"reviewer":{"input_tokens":1},` +
		`"prewalk":{"input_tokens":-7,"output_tokens":"many","cache_read_tokens":` + jsonInt(maxRunUsageTokens+1) + `}}}`
	if err := conn.WriteMessage(websocket.TextMessage, []byte(raw)); err != nil {
		t.Fatalf("write raw frame: %v", err)
	}
	waitFor(t, func() bool { return recordFor("ct-usage-1") != nil }, "the usage-bearing record to reach the run log")
	rec := recordFor("ct-usage-1")
	assertRunUsage(t, rec.Usage, &RunUsage{
		Executor: &RunRoleUsage{Input: 500, Output: 50, CacheRead: 5},
		Advisor:  &RunRoleUsage{Input: 20},
	})
	// The per-role totals the rank_by=cost machinery reads (#22335) are
	// derived from the detailed report at the record boundary.
	if rec.TokenUsage == nil || rec.TokenUsage.Executor != 555 || rec.TokenUsage.Advisor != 20 || rec.TokenUsage.Prewalk != 0 {
		t.Fatalf("derived token_usage = %+v, want executor 555 and advisor 20", rec.TokenUsage)
	}

	// A second completion with no usage at all: unknown, never zeros.
	hold("ct-usage-2")
	conn.WriteJSON(WSMessage{Type: "task_complete", TaskID: "ct-usage-2", Result: "done"})
	waitFor(t, func() bool { return recordFor("ct-usage-2") != nil }, "the usage-less record to reach the run log")
	if rec := recordFor("ct-usage-2"); rec.Usage != nil {
		t.Fatalf("a completion without usage must store none, got %+v", rec.Usage)
	}
}
