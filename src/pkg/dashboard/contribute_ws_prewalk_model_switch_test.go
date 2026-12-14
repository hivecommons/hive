package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
)

// contribute_ws_prewalk_model_switch_test.go: hivecommons/hive#21253. An omp
// contributor with prewalk on plans on one model and edits on another. The
// relay reports both, and the transcript's running model flips at the handoff.
// The hub must carry the pair to the fleet and the feed, book exactly ONE Live
// Activity line per change of primary model, and not keep the previous model's
// effort next to the new one.

const (
	prewalkPlanner  = "openai-codex/gpt-6-luna"
	prewalkExecutor = "ollama/qwen3.6-35b-a3b-text:64k"
)

func authWithPrewalk(t *testing.T, s *Server, ts *httptest.Server, username string) (*websocket.Conn, map[string]string) {
	t.Helper()
	body := `{"github_username":"` + username + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatalf("register decode: %v", err)
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	readMsg(t, conn) // auth_challenge
	conn.WriteJSON(WSMessage{
		Type: "auth_response", RegistrationToken: reg["registration_token"],
		CLIBackend: "omp", Model: prewalkPlanner, ReasoningEffort: "max",
		AdvisorModel: prewalkPlanner, AdvisorReasoningEffort: "max",
		PrewalkPlannerModel: prewalkPlanner, PrewalkPlannerReasoningEffort: "max",
		PrewalkExecutorModel: prewalkExecutor, PrewalkExecutorReasoningEffort: "low",
	})
	readMsg(t, conn) // auth_ok
	return conn, reg
}

// activityFor returns the feed entries booked for username with the action.
func activityFor(h *ContributeWSHub, username, action string) []ActivityEntry {
	h.activityMu.Lock()
	defer h.activityMu.Unlock()
	var out []ActivityEntry
	for _, e := range h.activity {
		if e.Username == username && e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// waitForTmux waits until the connection has consumed a progress report whose
// tmux output was marker. Progress reports are handled in order, so every
// report sent before it has been fully handled too.
func waitForTmux(t *testing.T, c *ContributorConnection, marker string) {
	t.Helper()
	testutil.Eventually(t, 2*time.Second, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.tmuxOutput) == 1 && c.tmuxOutput[0] == marker
	}, "progress report %s was not consumed", marker)
}

func TestPrewalkPairReachesJoinedActivityAndFleet(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	conn, reg := authWithPrewalk(t, s, ts, "prewalkjoin")
	defer conn.Close()

	var joined []ActivityEntry
	testutil.Eventually(t, 2*time.Second, func() bool {
		joined = activityFor(s.contributeHub, "prewalkjoin", "joined")
		return len(joined) > 0
	}, "no joined entry was booked")
	if len(joined) != 1 {
		t.Fatalf("want one joined entry, got %d", len(joined))
	}
	j := joined[0]
	if j.PrewalkPlannerModel != prewalkPlanner || j.PrewalkPlannerEffort != "max" ||
		j.PrewalkExecutorModel != prewalkExecutor || j.PrewalkExecutorEffort != "low" {
		t.Fatalf("joined entry does not name the prewalk pair: %+v", j)
	}

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	pw := holder.prewalk
	holder.mu.Unlock()
	if pw.PlannerModel != prewalkPlanner || pw.ExecutorModel != prewalkExecutor || pw.ExecutorEffort != "low" {
		t.Fatalf("connection does not carry the prewalk pair: %+v", pw)
	}

	raw, err := json.Marshal(FleetClanker{PrewalkPlannerModel: pw.PlannerModel, PrewalkExecutorModel: pw.ExecutorModel})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"prewalk_planner_model":"`+prewalkPlanner+`"`) ||
		!strings.Contains(string(raw), `"prewalk_executor_model":"`+prewalkExecutor+`"`) {
		t.Fatalf("fleet JSON does not carry the prewalk pair: %s", raw)
	}
}

func TestTaskProgressModelSwitchBooksOneActivityLine(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	conn, reg := authWithPrewalk(t, s, ts, "prewalkswitch")
	defer conn.Close()

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	holder.currentTask = &WSTaskAssign{TaskID: "ct-21253", Kind: "issue", Repo: "myorg/repo1", Number: 1}
	holder.currentTaskGen = 5
	holder.mu.Unlock()

	// The connect-time model again: not a change, no line.
	conn.WriteJSON(WSMessage{Type: "task_progress", TaskID: "ct-21253", TaskGen: 5, Status: "working",
		Model: prewalkPlanner, ReasoningEffort: "max", TmuxOutput: []string{"tick-0"}})
	waitForTmux(t, holder, "tick-0")
	if got := activityFor(s.contributeHub, "prewalkswitch", "switched model"); len(got) != 0 {
		t.Fatalf("an unchanged model booked %d switch lines", len(got))
	}

	// omp hands off to the executor at the first edit.
	switchTick := WSMessage{Type: "task_progress", TaskID: "ct-21253", TaskGen: 5, Status: "working",
		Model: prewalkExecutor, ReasoningEffort: "low", TmuxOutput: []string{"tick-1"},
		PrewalkPlannerModel: prewalkPlanner, PrewalkPlannerReasoningEffort: "max",
		PrewalkExecutorModel: prewalkExecutor, PrewalkExecutorReasoningEffort: "low"}
	conn.WriteJSON(switchTick)
	waitForTmux(t, holder, "tick-1")
	var switched []ActivityEntry
	testutil.Eventually(t, 2*time.Second, func() bool {
		switched = activityFor(s.contributeHub, "prewalkswitch", "switched model")
		return len(switched) > 0
	}, "the model switch booked no Live Activity line")
	if len(switched) != 1 {
		t.Fatalf("want exactly one switch line, got %d", len(switched))
	}
	if switched[0].Model != prewalkExecutor || switched[0].Effort != "low" || switched[0].CLI != "omp" {
		t.Fatalf("switch line does not name the new model: %+v", switched[0])
	}
	if switched[0].PrewalkPlannerModel != prewalkPlanner || switched[0].PrewalkExecutorModel != prewalkExecutor {
		t.Fatalf("switch line does not carry the prewalk pair: %+v", switched[0])
	}

	// A second identical tick is not a new change.
	// tick-3 is only a fence: once it is consumed, tick-2 has been handled
	// in full, including anything it would have booked after the lock.
	switchTick.TmuxOutput = []string{"tick-2"}
	conn.WriteJSON(switchTick)
	switchTick.TmuxOutput = []string{"tick-3"}
	conn.WriteJSON(switchTick)
	waitForTmux(t, holder, "tick-3")
	if got := activityFor(s.contributeHub, "prewalkswitch", "switched model"); len(got) != 1 {
		t.Fatalf("a repeated tick with the same model added a line: %d switch lines", len(got))
	}
}

func TestTaskProgressModelSwitchDropsPreviousEffort(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	conn, reg := authWithModel(t, s, ts, "effortswitch", "claude-sonnet-5", "high")
	defer conn.Close()

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	holder.currentTask = &WSTaskAssign{TaskID: "ct-21253-b", Kind: "issue", Repo: "myorg/repo1", Number: 2}
	holder.currentTaskGen = 2
	holder.mu.Unlock()

	// A switch to a model with no detected effort: "high" was the old
	// model's, so it must not be shown next to the new one.
	conn.WriteJSON(WSMessage{Type: "task_progress", TaskID: "ct-21253-b", TaskGen: 2, Status: "working",
		Model: "claude-opus-5", TmuxOutput: []string{"switch"}})
	waitForTmux(t, holder, "switch")
	holder.mu.Lock()
	model, effort := holder.model, holder.reasoningEffort
	holder.mu.Unlock()
	if model != "claude-opus-5" || effort != "" {
		t.Fatalf("after a switch with no effort, got %q/%q (want claude-opus-5 and no effort)", model, effort)
	}
}
