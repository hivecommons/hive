package dashboard

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
)

// contribute_prewalk_handoff_state_test.go: hivecommons/hive#21934. The
// planner/executor/advisor configuration an omp relay reports must stay
// visible across the prewalk handoff and a reconnect: an explicit off clears
// it, the planner stays named after the handoff while the executor becomes the
// active model at its own effort, the feed books one handoff line per actual
// transition, and a launch-time model override does not mask the handoff.

func fleetEntryFor(t *testing.T, h *ContributeWSHub, username string) FleetClanker {
	t.Helper()
	for _, c := range h.FleetSnapshot().Clankers {
		if c.GitHubUsername == username {
			return c
		}
	}
	t.Fatalf("no fleet entry for %s", username)
	return FleetClanker{}
}

func TestMergePrewalkExplicitStates(t *testing.T) {
	held := prewalkInfo{PlannerModel: prewalkPlanner, PlannerEffort: "max", ExecutorModel: prewalkExecutor, ExecutorEffort: "low", Active: prewalkRoleExecutor}

	// Unknown and empty: what was held stays (an older relay says nothing).
	got, state := mergePrewalk(held, configEnabled, WSMessage{})
	if got.PlannerModel != prewalkPlanner || got.ExecutorModel != prewalkExecutor || state != configEnabled {
		t.Fatalf("an empty report dropped the held prewalk: %+v %v", got, state)
	}
	// Explicit off clears it.
	got, state = mergePrewalk(held, configEnabled, WSMessage{PrewalkEnabled: boolPtr(false)})
	if got != (prewalkInfo{}) || state != configDisabled {
		t.Fatalf("prewalk_enabled=false did not clear: %+v %v", got, state)
	}
	if state.String() != "disabled" || configUnknown.String() != "" || configEnabled.String() != "enabled" {
		t.Fatalf("configState spelling changed: %q", state.String())
	}
	// A named pair with an observed role replaces it.
	got, state = mergePrewalk(prewalkInfo{}, configUnknown, WSMessage{
		PrewalkPlannerModel: prewalkPlanner, PrewalkExecutorModel: prewalkExecutor, PrewalkActiveRole: "Executor",
	})
	if got.PlannerModel != prewalkPlanner || got.Active != prewalkRoleExecutor || state != configEnabled {
		t.Fatalf("a named pair was not applied: %+v %v", got, state)
	}
	if r := normalizePrewalkRole("advisor"); r != "" {
		t.Fatalf("an unknown role was accepted: %q", r)
	}
}

func TestMergeAdvisorExplicitStates(t *testing.T) {
	m, e, st := mergeAdvisor("anthropic/claude-opus-5", "high", configEnabled, WSMessage{})
	if m != "anthropic/claude-opus-5" || e != "high" || st != configEnabled {
		t.Fatalf("an empty report dropped the held advisor: %q %q %v", m, e, st)
	}
	m, e, st = mergeAdvisor("anthropic/claude-opus-5", "high", configEnabled, WSMessage{AdvisorEnabled: boolPtr(false), AdvisorModel: "ignored"})
	if m != "" || e != "" || st != configDisabled {
		t.Fatalf("advisor_enabled=false did not clear: %q %q %v", m, e, st)
	}
	m, e, st = mergeAdvisor("", "", configDisabled, WSMessage{AdvisorModel: "x/y", AdvisorReasoningEffort: "low"})
	if m != "x/y" || e != "low" || st != configEnabled {
		t.Fatalf("a named advisor was not applied: %q %q %v", m, e, st)
	}
}

func TestActiveLoadoutKeepsEachRolesEffort(t *testing.T) {
	pw := prewalkInfo{PlannerModel: prewalkPlanner, PlannerEffort: "max", ExecutorModel: prewalkExecutor, ExecutorEffort: "low"}
	cases := []struct {
		name, model, effort, role       string
		wantModel, wantEffort, wantRole string
	}{
		{"planner inferred", prewalkPlanner, "max", "", prewalkPlanner, "max", prewalkRolePlanner},
		// The relay reports the executor with the planner's effort: the
		// executor runs at its own.
		{"executor inferred", prewalkExecutor, "max", "", prewalkExecutor, "low", prewalkRoleExecutor},
		// A launch-time override still names the planner, but the transcript
		// observed the handoff.
		{"override masked", prewalkPlanner, "max", prewalkRoleExecutor, prewalkExecutor, "low", prewalkRoleExecutor},
		{"third model", "other/model", "high", "", "other/model", "high", ""},
	}
	for _, tc := range cases {
		in := pw
		in.Active = tc.role
		m, e, r := activeLoadout(tc.model, tc.effort, in)
		if m != tc.wantModel || e != tc.wantEffort || r != tc.wantRole {
			t.Errorf("%s: got %q/%q/%q, want %q/%q/%q", tc.name, m, e, r, tc.wantModel, tc.wantEffort, tc.wantRole)
		}
	}
	// Without a pair nothing changes.
	if m, e, r := activeLoadout("a/b", "high", prewalkInfo{}); m != "a/b" || e != "high" || r != "" {
		t.Fatalf("no-prewalk loadout changed: %q %q %q", m, e, r)
	}
	// A final report naming the planner does not undo an observed handoff.
	held := pw
	held.Active = prewalkRoleExecutor
	if got := completionModel(prewalkPlanner, "", held); got != prewalkExecutor {
		t.Fatalf("completion reverted the handoff: %q", got)
	}
}

func TestPrewalkHandoffUnderLaunchOverrideBooksOneLine(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	conn, reg := authWithPrewalk(t, s, ts, "prewalkoverride")
	defer conn.Close()

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	holder.currentTask = &WSTaskAssign{TaskID: "ct-21934", Kind: "issue", Repo: "myorg/repo1", Number: 3}
	holder.currentTaskGen = 4
	holder.mu.Unlock()

	// AGENT_MODEL pins the planner, so Model keeps naming it after the
	// handoff; only the observed role says the executor is running.
	tick := WSMessage{Type: "task_progress", TaskID: "ct-21934", TaskGen: 4, Status: "working",
		Model: prewalkPlanner, ReasoningEffort: "max",
		PrewalkPlannerModel: prewalkPlanner, PrewalkPlannerReasoningEffort: "max",
		PrewalkExecutorModel: prewalkExecutor, PrewalkExecutorReasoningEffort: "low",
		PrewalkActiveRole: prewalkRoleExecutor}
	for i, marker := range []string{"h-1", "h-2", "h-3"} {
		tick.TmuxOutput = []string{marker}
		conn.WriteJSON(tick)
		if i == 0 {
			waitForTmux(t, holder, marker)
		}
	}
	waitForTmux(t, holder, "h-3")

	switched := activityFor(s.contributeHub, "prewalkoverride", "switched model")
	if len(switched) != 1 {
		t.Fatalf("want exactly one handoff line across repeated polls, got %d", len(switched))
	}
	if switched[0].Model != prewalkExecutor || switched[0].Effort != "low" || switched[0].PrewalkActiveRole != prewalkRoleExecutor {
		t.Fatalf("handoff line does not name the executor at its own effort: %+v", switched[0])
	}
	if switched[0].PrewalkPlannerModel != prewalkPlanner || switched[0].PrewalkPlannerEffort != "max" {
		t.Fatalf("handoff line lost the planner: %+v", switched[0])
	}

	fc := fleetEntryFor(t, s.contributeHub, "prewalkoverride")
	if fc.Model != prewalkExecutor || fc.ReasoningEffort != "low" || fc.PrewalkActiveRole != prewalkRoleExecutor {
		t.Fatalf("fleet does not show the executor as active: %+v", fc)
	}
	if fc.PrewalkPlannerModel != prewalkPlanner || fc.PrewalkPlannerEffort != "max" || fc.PrewalkState != "enabled" {
		t.Fatalf("fleet lost the planner after the handoff: %+v", fc)
	}
}

func TestExplicitOffClearsPrewalkAndAdvisorOnProgress(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	conn, reg := authWithPrewalk(t, s, ts, "prewalkoff")
	defer conn.Close()

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	holder.currentTask = &WSTaskAssign{TaskID: "ct-21934-b", Kind: "issue", Repo: "myorg/repo1", Number: 4}
	holder.currentTaskGen = 2
	holder.mu.Unlock()

	// A tick that says nothing about prewalk or the advisor keeps both.
	conn.WriteJSON(WSMessage{Type: "task_progress", TaskID: "ct-21934-b", TaskGen: 2, Status: "working",
		Model: prewalkPlanner, ReasoningEffort: "max", TmuxOutput: []string{"keep"}})
	waitForTmux(t, holder, "keep")
	fc := fleetEntryFor(t, s.contributeHub, "prewalkoff")
	if fc.PrewalkPlannerModel != prewalkPlanner || fc.AdvisorModel != prewalkPlanner {
		t.Fatalf("an unknown report cleared the pair: %+v", fc)
	}

	conn.WriteJSON(WSMessage{Type: "task_progress", TaskID: "ct-21934-b", TaskGen: 2, Status: "working",
		Model: prewalkPlanner, ReasoningEffort: "max", TmuxOutput: []string{"off"},
		PrewalkEnabled: boolPtr(false), AdvisorEnabled: boolPtr(false)})
	waitForTmux(t, holder, "off")
	fc = fleetEntryFor(t, s.contributeHub, "prewalkoff")
	if fc.PrewalkPlannerModel != "" || fc.PrewalkExecutorModel != "" || fc.PrewalkState != "disabled" {
		t.Fatalf("prewalk_enabled=false left prewalk state: %+v", fc)
	}
	if fc.AdvisorModel != "" || fc.AdvisorEffort != "" || fc.AdvisorState != "disabled" {
		t.Fatalf("advisor_enabled=false left advisor state: %+v", fc)
	}
	holder.mu.Lock()
	profAdv := holder.profile.AdvisorModel
	holder.mu.Unlock()
	if profAdv != "" {
		t.Fatalf("the stored profile kept the stale advisor %q", profAdv)
	}
}

func TestReconnectWithAdvisorOffClearsStoredAdvisor(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	conn, reg := authWithPrewalk(t, s, ts, "prewalkreconnect")
	conn.Close()
	testutil.Eventually(t, 2*time.Second, func() bool {
		s.contributeHub.mu.RLock()
		defer s.contributeHub.mu.RUnlock()
		for _, c := range s.contributeHub.connections {
			if c.profile != nil && c.profile.ContributorID == reg["contributor_id"] {
				return false
			}
		}
		return true
	}, "the first connection did not go away")

	conn2, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn2.Close()
	readMsg(t, conn2) // auth_challenge
	conn2.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"],
		CLIBackend: "omp", Model: prewalkPlanner, ReasoningEffort: "max",
		AdvisorEnabled: boolPtr(false), PrewalkEnabled: boolPtr(false)})
	readMsg(t, conn2) // auth_ok

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	profAdv, profEff := holder.profile.AdvisorModel, holder.profile.AdvisorEffort
	holder.mu.Unlock()
	if profAdv != "" || profEff != "" {
		t.Fatalf("stale advisor metadata survived the reconnect: %q %q", profAdv, profEff)
	}
	fc := fleetEntryFor(t, s.contributeHub, "prewalkreconnect")
	if fc.AdvisorState != "disabled" || fc.PrewalkState != "disabled" || fc.PrewalkPlannerModel != "" {
		t.Fatalf("reconnect with both off did not render as off: %+v", fc)
	}
}

// TestOperationsRendersPrewalkHandoff runs the SHIPPED Operations renderers
// (ccFormatLoadout and ccNarrate) on the records the hub now produces.
func TestOperationsRendersPrewalkHandoff(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	page := renderContributePage(t)
	script := extractJSFunc(t, page, "function esc(s){") + "\n" +
		"function ccTaskRefLink(t){return esc(t);}\n" +
		extractJSFunc(t, page, "function ccAdvisorLabel(o){") + "\n" +
		extractJSFunc(t, page, "function ccPrewalkLabel(o){") + "\n" +
		extractJSFunc(t, page, "function ccFormatLoadout(e,cls){") + "\n" +
		extractJSFunc(t, page, "function ccNarrate(e){") + "\n" +
		`const pw={cli:'omp',prewalk_planner_model:'openai-codex/gpt-6-luna',prewalk_planner_effort:'max',prewalk_executor_model:'ollama/qwen3.6-35b-a3b-text:64k',prewalk_executor_effort:'low'};
		const after=Object.assign({},pw,{model:'ollama/qwen3.6-35b-a3b-text:64k',effort:'low',prewalk_active_role:'executor'});
		const before=Object.assign({},pw,{model:'openai-codex/gpt-6-luna',effort:'max',prewalk_active_role:'planner'});
		const sw=Object.assign({},after,{action:'switched model',username:'u'});
		const plain={action:'switched model',username:'u',cli:'claude',model:'claude-opus-5',effort:'high'};
		console.log(JSON.stringify([ccFormatLoadout(after,'feed-cli'),ccFormatLoadout(before,'feed-cli'),ccNarrate(sw).body,ccNarrate(plain).body]));`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	var got []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &got); err != nil {
		t.Fatalf("could not decode node output %q: %v", out, err)
	}
	want := []string{
		` <span class="feed-cli">via omp CLI with openai-codex/gpt-6-luna (max) &rarr; prewalk &rarr; ollama/qwen3.6-35b-a3b-text:64k (low) &middot; executor active</span>`,
		` <span class="feed-cli">via omp CLI with openai-codex/gpt-6-luna (max) &rarr; prewalk &rarr; ollama/qwen3.6-35b-a3b-text:64k (low) &middot; planner active</span>`,
		`<span class="who">u</span> handed off from planner <span class="ref">openai-codex/gpt-6-luna (max)</span> to executor <span class="ref">ollama/qwen3.6-35b-a3b-text:64k (low)</span>`,
		`<span class="who">u</span> switched to <span class="ref">claude-opus-5 (high)</span>`,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d results, want %d: %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("case %d:\n got  %q\n want %q", i, got[i], want[i])
		}
	}
}
