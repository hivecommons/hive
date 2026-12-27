package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
)

// contribute_ws_prewalk_handoff_21934_test.go: hivecommons/hive#21934. Across
// an omp prewalk handoff, Operations must keep the whole planner / executor /
// advisor configuration visible while the RUNNING model moves from the
// planner to the executor, each role keeps its own effort, Live Activity books
// one handoff per task (not one per poll, not one per reconnect), a launch-time
// model report cannot hide the observed handoff, and an explicit off clears a
// role instead of leaving its last-reported model behind.

const prewalkHandoffTask = "ct-21934"

// registerPrewalkContributor registers username and returns its token and id.
func registerPrewalkContributor(t *testing.T, s *Server, username string) map[string]string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(`{"github_username":"`+username+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatalf("register decode: %v", err)
	}
	return reg
}

// dialPrewalkSession authenticates one relay session with the given auth
// frame; the token is filled in from reg.
func dialPrewalkSession(t *testing.T, ts *httptest.Server, reg map[string]string, auth WSMessage) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	readMsg(t, conn) // auth_challenge
	auth.Type = "auth_response"
	auth.RegistrationToken = reg["registration_token"]
	if err := conn.WriteJSON(auth); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	if got := readMsg(t, conn); got.Type != "auth_ok" {
		t.Fatalf("want auth_ok, got %+v", got)
	}
	return conn
}

// prewalkAuth is the auth frame of the session in the issue: Luna/max plans,
// Qwen/low executes, the advisor is configured but off.
func prewalkAuth() WSMessage {
	return WSMessage{
		CLIBackend: "omp", Model: prewalkPlanner, ReasoningEffort: "max",
		PrewalkPlannerModel: prewalkPlanner, PrewalkPlannerReasoningEffort: "max",
		PrewalkExecutorModel: prewalkExecutor, PrewalkExecutorReasoningEffort: "low",
		PrewalkState: "enabled", AdvisorState: "disabled",
	}
}

// liveConn returns contributorID's live connection, or nil.
func liveConn(h *ContributeWSHub, contributorID string) *ContributorConnection {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		if c.profile != nil && c.profile.ContributorID == contributorID {
			return c
		}
	}
	return nil
}

// reconnectPrewalk drops conn, waits until the hub has let the connection go,
// and authenticates again with auth: a relay reconnecting mid-task.
func reconnectPrewalk(t *testing.T, h *ContributeWSHub, ts *httptest.Server, reg map[string]string, conn *websocket.Conn, auth WSMessage) (*websocket.Conn, *ContributorConnection) {
	t.Helper()
	conn.Close()
	testutil.Eventually(t, 5*time.Second, func() bool {
		return liveConn(h, reg["contributor_id"]) == nil
	}, "the dropped connection was never released")
	next := dialPrewalkSession(t, ts, reg, auth)
	return next, mustConn(t, h, reg["contributor_id"])
}

// holdTask gives c the handoff task, as a lease resume would after a reconnect.
func holdTask(c *ContributorConnection) {
	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: prewalkHandoffTask, Kind: "issue", Repo: "myorg/repo1", Number: 21934}
	c.currentTaskGen = 4
	c.mu.Unlock()
}

// prewalkTick sends one progress report naming model at effort, with the
// pair, and waits until it has been handled.
func prewalkTick(t *testing.T, conn *websocket.Conn, c *ContributorConnection, model, effort, marker string) {
	t.Helper()
	tick := prewalkAuth()
	tick.Type, tick.TaskID, tick.TaskGen, tick.Status = "task_progress", prewalkHandoffTask, 4, "working"
	tick.Model, tick.ReasoningEffort, tick.TmuxOutput = model, effort, []string{marker}
	if err := conn.WriteJSON(tick); err != nil {
		t.Fatalf("progress write: %v", err)
	}
	waitForTmux(t, c, marker)
}

// fleetRow returns username's Operations fleet row.
func fleetRow(t *testing.T, h *ContributeWSHub, username string) FleetClanker {
	t.Helper()
	for _, fc := range h.FleetSnapshot().Clankers {
		if fc.GitHubUsername == username {
			return fc
		}
	}
	t.Fatalf("no fleet row for %s", username)
	return FleetClanker{}
}

func handoffLines(h *ContributeWSHub, username string) []ActivityEntry {
	var out []ActivityEntry
	for _, e := range activityFor(h, username, "switched model") {
		if e.PrewalkPhase == prewalkPhaseExecuting {
			out = append(out, e)
		}
	}
	return out
}

func TestPrewalkHandoffKeepsConfigurationAndMovesRunningModel(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	h := s.contributeHub
	reg := registerPrewalkContributor(t, s, "pwhandoff")

	conn := dialPrewalkSession(t, ts, reg, prewalkAuth())
	defer func() { conn.Close() }()
	c := mustConn(t, h, reg["contributor_id"])

	// Connected, no task: the pair is visible, nothing is executing yet.
	row := fleetRow(t, h, "pwhandoff")
	if row.PrewalkPhase != "" || row.PrewalkPlannerModel != prewalkPlanner || row.PrewalkExecutorModel != prewalkExecutor {
		t.Fatalf("idle row: %+v", row)
	}
	if row.AdvisorState != roleStateDisabled || row.AdvisorModel != "" || row.PrewalkState != roleStateEnabled {
		t.Fatalf("idle row role states: %+v", row)
	}

	holdTask(c)
	prewalkTick(t, conn, c, prewalkPlanner, "max", "plan")
	row = fleetRow(t, h, "pwhandoff")
	if row.Model != prewalkPlanner || row.ReasoningEffort != "max" || row.PrewalkPhase != prewalkPhasePlanning {
		t.Fatalf("planning row: %+v", row)
	}

	// The handoff, reported alongside the single launch-time effort "max":
	// the executor runs at its OWN effort.
	prewalkTick(t, conn, c, prewalkExecutor, "max", "handoff")
	row = fleetRow(t, h, "pwhandoff")
	if row.Model != prewalkExecutor || row.ReasoningEffort != "low" || row.PrewalkPhase != prewalkPhaseExecuting {
		t.Fatalf("after the handoff the executor must run at its own effort: %+v", row)
	}
	if row.PrewalkPlannerModel != prewalkPlanner || row.PrewalkPlannerEffort != "max" || row.PrewalkExecutorEffort != "low" {
		t.Fatalf("after the handoff the planner must stay visible with its own effort: %+v", row)
	}
	var lines []ActivityEntry
	testutil.Eventually(t, 2*time.Second, func() bool {
		lines = handoffLines(h, "pwhandoff")
		return len(lines) > 0
	}, "the handoff booked no Live Activity line")
	if l := lines[0]; l.Model != prewalkExecutor || l.Effort != "low" || l.PrewalkPlannerModel != prewalkPlanner || l.AdvisorState != roleStateDisabled {
		t.Fatalf("handoff line: %+v", l)
	}

	// A launch-time report naming the planner again does not undo the handoff.
	prewalkTick(t, conn, c, prewalkPlanner, "max", "override")
	prewalkTick(t, conn, c, prewalkExecutor, "max", "poll")
	row = fleetRow(t, h, "pwhandoff")
	if row.Model != prewalkExecutor || row.ReasoningEffort != "low" || row.PrewalkPhase != prewalkPhaseExecuting {
		t.Fatalf("a launch-time planner report masked the handoff: %+v", row)
	}
	if got := handoffLines(h, "pwhandoff"); len(got) != 1 {
		t.Fatalf("want one handoff line across polls, got %d", len(got))
	}
	if got := activityFor(h, "pwhandoff", "switched model"); len(got) != 1 {
		t.Fatalf("a role switch booked extra switch lines: %d", len(got))
	}

	// A reconnect resuming the same task, whose auth names the planner, is
	// still executing on Qwen and books no second handoff.
	conn, c = reconnectPrewalk(t, h, ts, reg, conn, prewalkAuth())
	holdTask(c)
	prewalkTick(t, conn, c, prewalkPlanner, "max", "reconnect")
	row = fleetRow(t, h, "pwhandoff")
	if row.Model != prewalkExecutor || row.ReasoningEffort != "low" || row.PrewalkPhase != prewalkPhaseExecuting || row.PrewalkPlannerModel != prewalkPlanner {
		t.Fatalf("after a reconnect: %+v", row)
	}
	if got := handoffLines(h, "pwhandoff"); len(got) != 1 {
		t.Fatalf("a reconnect booked another handoff: %d lines", len(got))
	}
}

func TestExplicitAdvisorOffClearsStaleAdvisor(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	h := s.contributeHub
	reg := registerPrewalkContributor(t, s, "pwadvisor")

	// An older session ran with a Luna/high advisor: the profile remembers it.
	on := prewalkAuth()
	on.AdvisorState, on.AdvisorModel, on.AdvisorReasoningEffort = "", prewalkPlanner, "high"
	conn := dialPrewalkSession(t, ts, reg, on)
	defer func() { conn.Close() }()
	c := mustConn(t, h, reg["contributor_id"])
	if row := fleetRow(t, h, "pwadvisor"); row.AdvisorModel != prewalkPlanner || row.AdvisorState != roleStateUsedEarlier {
		t.Fatalf("an advisor model with no state must read as used earlier, off now (#21979): %+v", row)
	}

	// The relay now reports the advisor explicitly off on a progress tick.
	holdTask(c)
	prewalkTick(t, conn, c, prewalkPlanner, "max", "off")
	c.mu.Lock()
	model, profModel, state := c.advisorModel, c.profile.AdvisorModel, c.advisorState
	c.mu.Unlock()
	if model != "" || profModel != "" || state != roleStateDisabled {
		t.Fatalf("explicit off must clear the connection and the profile: conn %q profile %q state %q", model, profModel, state)
	}
	if row := fleetRow(t, h, "pwadvisor"); row.AdvisorModel != "" || row.AdvisorState != roleStateDisabled || row.PrewalkPlannerModel != prewalkPlanner {
		t.Fatalf("explicit off fleet row: %+v", row)
	}

	// A reconnect that says "off" clears the advisor an older session left
	// on the stored profile, instead of keeping it as the contributor's.
	conn.Close()
	testutil.Eventually(t, 5*time.Second, func() bool {
		return liveConn(h, reg["contributor_id"]) == nil
	}, "the dropped connection was never released")
	stale, err := loadContributorProfile("pwadvisor")
	if err != nil || stale == nil {
		t.Fatalf("load profile: %v", err)
	}
	stale.AdvisorModel, stale.AdvisorEffort = prewalkPlanner, "high"
	if err := saveContributorProfile(stale); err != nil {
		t.Fatalf("save profile: %v", err)
	}
	conn = dialPrewalkSession(t, ts, reg, prewalkAuth())
	c = mustConn(t, h, reg["contributor_id"])
	c.mu.Lock()
	profModel = c.profile.AdvisorModel
	c.mu.Unlock()
	if stored, err := loadContributorProfile("pwadvisor"); err != nil || stored.AdvisorModel != "" {
		t.Fatalf("the stored profile still names the advisor: %+v %v", stored, err)
	}
	if profModel != "" {
		t.Fatalf("an explicit off at auth must clear the remembered advisor, got %q", profModel)
	}
	if row := fleetRow(t, h, "pwadvisor"); row.AdvisorModel != "" || row.AdvisorState != roleStateDisabled {
		t.Fatalf("reconnect row: %+v", row)
	}
}

func TestExplicitPrewalkOffClearsPair(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	h := s.contributeHub
	reg := registerPrewalkContributor(t, s, "pwoff")
	conn := dialPrewalkSession(t, ts, reg, prewalkAuth())
	defer conn.Close()
	c := mustConn(t, h, reg["contributor_id"])
	holdTask(c)

	// An unknown report with no pair (an older relay's tick) keeps the pair.
	tick := WSMessage{Type: "task_progress", TaskID: prewalkHandoffTask, TaskGen: 4, Status: "working",
		Model: prewalkPlanner, TmuxOutput: []string{"unknown"}}
	conn.WriteJSON(tick)
	waitForTmux(t, c, "unknown")
	if row := fleetRow(t, h, "pwoff"); row.PrewalkPlannerModel != prewalkPlanner {
		t.Fatalf("an unknown report dropped the pair: %+v", row)
	}

	tick.PrewalkState, tick.TmuxOutput = "disabled", []string{"off"}
	conn.WriteJSON(tick)
	waitForTmux(t, c, "off")
	row := fleetRow(t, h, "pwoff")
	if row.PrewalkPlannerModel != "" || row.PrewalkExecutorModel != "" || row.PrewalkState != roleStateDisabled || row.PrewalkPhase != "" {
		t.Fatalf("an explicit off must clear the pair: %+v", row)
	}
}

// TestOpsCardRendersPrewalkHandoff runs the real renderClankers and ccNarrate
// over the fleet rows and the Live Activity line of the lifecycle in the
// issue, so the operator-visible text is pinned, not only the payload.
func TestOpsCardRendersPrewalkHandoff(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := opsPageBody(t)
	script := `
const assert = require('node:assert/strict');
var ccDeferredClankers = null, ccKnownClankers = {}, adminEnabled = false, ccOpenPanes = {}, CLANKER_REWORK_INLINE_MAX = 3;
const fleet = { querySelector() { return null; }, set innerHTML(v) { this.html = v; } };
const document = { getElementById(id) { return id === 'clanker-list' ? fleet : {}; } };
function ccUpdateArmy() {}
function ccRenderInterestRoster() {}
function rel() { return '5m ago'; }
function tierBadge() { return ''; }
function capabilityLine() { return ''; }
function protocolLine() { return ''; }
function knowledgeLine() { return ''; }
function clankerInterestsLine() { return ''; }
function clankerFailureLine() { return ''; }
function clankerPaneBlock() { return ''; }
function clankerCapacityLine() { return ''; }
function clankerInFlightLines() { return ''; }
function clankerIdleLine() { return ''; }
function clankerPendingReworkLine() { return ''; }
function clankerReworkDetailLine() { return ''; }
function ccPaneSelectionActive() { return false; }
function ccPaneScrollsRead() { return {}; }
function ccPaneScrollsRestore() {}
function ccTaskRefLink(t) { return t; }
` + extractJSFunc(t, body, "function esc(s){") + "\n" +
		jsFunc(t, body, "ccEffortWithSource") + "\n" +
		jsFunc(t, body, "ccModelWithSource") + "\n" +
		jsFunc(t, body, "ccAdvisorLabel") + "\n" +
		jsFunc(t, body, "ccPrewalkLabel") + "\n" +
		jsFunc(t, body, "ccPrewalkActiveLabel") + "\n" +
		jsFunc(t, body, "ccFormatLoadout") + "\n" +
		jsFunc(t, body, "ccPersonName") + "\n" +
		jsFunc(t, body, "ccNarrate") + "\n" +
		jsFunc(t, body, "ccPersonName") + "\n" +
		jsFunc(t, body, "clankerBodySections") + "\n" +
		jsFunc(t, body, "clankerCardHTML") + "\n" +
		jsFunc(t, body, "renderClankers") + `
const luna = 'openai-codex/gpt-6-luna', qwen = 'ollama/qwen4-35b-a3b-q3kxl:128k';
const base = {github_username: 'knuckle', cli_backend: 'omp', prewalk_planner_model: luna, prewalk_planner_effort: 'max',
  prewalk_executor_model: qwen, prewalk_executor_effort: 'high', prewalk_state: 'enabled', advisor_state: 'disabled'};
const pair = luna + ' (max) &rarr; prewalk &rarr; ' + qwen + ' (high)';
function sub(row) { renderClankers([Object.assign({}, base, row)]); return fleet.html; }

let html = sub({model: luna, reasoning_effort: 'max'});
assert.ok(html.includes('omp &middot; selected ' + luna + ' (max) &middot; ' + pair + ' &middot; advisor off'), 'idle: a selection, the pair, advisor off\n' + html);

html = sub({model: luna, reasoning_effort: 'max', prewalk_phase: 'planning', current_task: {task_id: 't'}});
assert.ok(html.includes('omp &middot; planning on ' + luna + ' (max) &middot; ' + pair + ' &middot; advisor off'), 'planning\n' + html);

html = sub({model: qwen, reasoning_effort: 'high', prewalk_phase: 'executing', current_task: {task_id: 't'}});
assert.ok(html.includes('omp &middot; executing on ' + qwen + ' (high) &middot; ' + pair + ' &middot; advisor off'), 'after the handoff the planner stays and Qwen runs at its own effort\n' + html);
assert.ok(!html.includes(qwen + ' (max)'), "Luna's effort never follows the handoff onto Qwen");

html = sub({model: qwen, reasoning_effort: 'high', prewalk_phase: 'executing', advisor_state: 'enabled', advisor_model: luna, advisor_effort: 'max'});
assert.ok(html.includes(pair + ' &middot; advisor ' + luna + ' (max)'), 'an enabled advisor is named with its own effort\n' + html);

// #21979: a model with no relay state is used earlier in the run, off now.
html = sub({model: qwen, advisor_state: 'used_earlier', advisor_model: luna, advisor_effort: 'max'});
assert.ok(html.includes('advisor ' + luna + ' (max), used earlier, off now'), 'an advisor off now keeps its model and says so\n' + html);

// An older hub/relay sent no state: nothing about the advisor is invented.
html = sub({model: qwen, advisor_state: undefined});
assert.ok(!html.includes('advisor off') && !html.includes('advisor ' + luna), 'unknown advisor state renders nothing\n' + html);

const line = ccNarrate({action: 'switched model', username: 'knuckle', cli: 'omp', model: qwen, effort: 'high',
  prewalk_planner_model: luna, prewalk_planner_effort: 'max', prewalk_executor_model: qwen, prewalk_executor_effort: 'high',
  prewalk_phase: 'executing', advisor_state: 'disabled', timestamp: 'now'});
assert.equal(line.body, '<span class="who">' + ccPersonName('knuckle') + '</span> handed off from prewalk planner <span class="ref"><span class="cc-loadout-model">' + luna + '</span> (max)</span> to executor <span class="ref"><span class="cc-loadout-model">' + qwen + '</span> (high &middot; unknown)</span> <span class="ref">+ advisor off</span>');
const plain = ccNarrate({action: 'switched model', username: 'x', cli: 'claude', model: 'claude-opus-5', timestamp: 'now'});
assert.equal(plain.body, '<span class="who">' + ccPersonName('x') + '</span> switched to <span class="ref"><span class="cc-loadout-model">claude-opus-5</span></span>', 'a plain switch reads as before');
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("operations render: %v\n%s", err, out)
	}
}
