package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	rcExecutor = "ollama/qwen4-35b-a3b-q3kxl:128k"
	rcPlanner  = "openai-codex/gpt-6-luna"
)

// rcConn builds a connection in one of the four configurations, all sharing
// the same Qwen/high executor.
func rcConn(prewalk, advisor bool) *ContributorConnection {
	c := &ContributorConnection{
		profile:         &ContributorProfile{GitHubUsername: "rc-user"},
		cliBackend:      "omp",
		model:           rcExecutor,
		reasoningEffort: "high",
		prewalk:         prewalkInfo{State: roleStateDisabled},
		advisorState:    roleStateDisabled,
	}
	if prewalk {
		c.prewalk = prewalkInfo{
			PlannerModel: rcPlanner, PlannerEffort: "max",
			ExecutorModel: rcExecutor, ExecutorEffort: "high",
			State: roleStateEnabled,
		}
	}
	if advisor {
		c.advisorModel, c.advisorEffort, c.advisorState = rcPlanner, "max", roleStateEnabled
	}
	return c
}

func TestRunConfig_FourConfigurationsAreDistinct(t *testing.T) {
	var h *ContributeWSHub
	ids := map[string]string{}
	for _, tc := range []struct {
		prewalk, advisor bool
		mode             string
	}{
		{false, false, runModeSolo},
		{true, false, runModePrewalk},
		{false, true, runModeAdvisor},
		{true, true, runModePrewalkAdvisor},
	} {
		rc := h.runConfigLocked(rcConn(tc.prewalk, tc.advisor), "t-1", true)
		if rc == nil {
			t.Fatalf("nil run config for %s", tc.mode)
		}
		if rc.Version != runConfigVersion || rc.Mode != tc.mode {
			t.Errorf("%s: version/mode = %d/%q", tc.mode, rc.Version, rc.Mode)
		}
		if rc.ExecutorModel != rcExecutor || rc.ExecutorEffort != "high" {
			t.Errorf("%s: executor = %q/%q", tc.mode, rc.ExecutorModel, rc.ExecutorEffort)
		}
		if prev, dup := ids[rc.ID]; dup {
			t.Errorf("%s shares identity %s with %s", tc.mode, rc.ID, prev)
		}
		ids[rc.ID] = tc.mode
	}
}

func TestRunConfig_IdentityTracksRoleModelAndEffortOnly(t *testing.T) {
	h := &ContributeWSHub{}
	base := h.runConfigLocked(rcConn(true, false), "t-1", false)

	other := rcConn(true, false)
	other.prewalk.PlannerEffort = "high"
	if got := h.runConfigLocked(other, "t-1", false); got.ID == base.ID {
		t.Errorf("planner effort change kept identity %s", got.ID)
	}
	other = rcConn(true, false)
	other.prewalk.PlannerModel = "openai-codex/gpt-6.1-terra"
	if got := h.runConfigLocked(other, "t-1", false); got.ID == base.ID {
		t.Errorf("planner model change kept identity %s", got.ID)
	}
	other = rcConn(false, false)
	other.model = "ollama/qwen4-35b-a3b-q3kxl"
	if got, solo := h.runConfigLocked(other, "t-1", true), h.runConfigLocked(rcConn(false, false), "t-1", true); got.ID == solo.ID {
		t.Errorf("context tag stripped from identity: %s", got.ID)
	}

	// The expected handoff: planner running, then the executor. The identity
	// must not move, and usage records both roles.
	planning := rcConn(true, false)
	planning.model, planning.reasoningEffort = rcPlanner, "max"
	planning.prewalk.Phase = prewalkPhasePlanning
	planning.tmuxOutputTask = "t-2"
	before := h.runConfigLocked(planning, "t-2", false)
	if before.ID != base.ID {
		t.Errorf("running planner changed identity: %s vs %s", before.ID, base.ID)
	}
	if before.ExecutorModel != rcExecutor || before.ExecutorEffort != "high" {
		t.Errorf("planner's model/effort leaked into executor: %+v", before)
	}
	if before.Usage.Planner != runRoleUsed || before.Usage.Executor != runRoleNotObserved {
		t.Errorf("planning-only usage = %+v", before.Usage)
	}
	h.markPrewalkHandoff("t-2")
	after := h.runConfigLocked(planning, "t-2", true)
	if after.ID != base.ID {
		t.Errorf("handoff changed identity: %s vs %s", after.ID, base.ID)
	}
	if after.Usage.Planner != runRoleUsed || after.Usage.Executor != runRoleUsed {
		t.Errorf("post-handoff usage = %+v", after.Usage)
	}
	want := "omp | executor: " + rcExecutor + " (high) | prewalk: " + rcPlanner + " (max), used | advisor: off"
	if got := after.Label(); got != want {
		t.Errorf("label =\n %q\nwant\n %q", got, want)
	}
}

func TestRunConfig_ExplicitOffDiffersFromUnreported(t *testing.T) {
	var h *ContributeWSHub
	off := h.runConfigLocked(rcConn(false, false), "t", true)
	unreported := rcConn(false, false)
	unreported.prewalk, unreported.advisorState = prewalkInfo{}, ""
	unr := h.runConfigLocked(unreported, "t", true)
	if off.Mode != runModeSolo || unr.Mode != runModeUnreported {
		t.Errorf("modes = %q / %q", off.Mode, unr.Mode)
	}
	if off.Prewalk.State != roleStateDisabled || unr.Prewalk.State != runRoleStateUnreported ||
		off.Advisor.State != roleStateDisabled || unr.Advisor.State != runRoleStateUnreported {
		t.Errorf("states off=%+v unreported=%+v", off, unr)
	}
	if off.Usage.Advisor != runRoleOff || unr.Usage.Advisor != runRoleUnreported || unr.Usage.Planner != runRoleUnreported {
		t.Errorf("usage off=%+v unreported=%+v", off.Usage, unr.Usage)
	}
	if off.ID == unr.ID {
		t.Errorf("explicit off and unreported share identity %s", off.ID)
	}
}

func TestRunConfig_LegacyRecordsLoadAsUnknown(t *testing.T) {
	path := scratchRunLog(t)
	ts := time.Now().UTC().Format(time.RFC3339)
	lines := []string{
		`{"ts":"` + ts + `","task_id":"a","username":"alice","backend":"omp","model":"openai-codex/gpt-6.1-terra","outcome":"completed","scenario":"verdict_complete"}`,
		`{"ts":"` + ts + `","task_id":"b","username":"alice","backend":"omp","model":"openai-codex/gpt-6.1-terra","effort":"medium","advisor_model":"openai-codex/gpt-6-luna","advisor_effort":"high","outcome":"completed","scenario":"verdict_complete"}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runs, err := readTaskRunsForUser(path, "alice", time.Hour, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs=%d err=%v", len(runs), err)
	}
	byID := map[string]RunConfig{}
	for _, r := range runs {
		if r.RunConfig == nil {
			t.Fatalf("legacy record %s loaded without a run config", r.TaskID)
		}
		byID[r.TaskID] = *r.RunConfig
	}
	plain := byID["a"]
	if !plain.Legacy || plain.Version != 0 || plain.Mode != runModeUnknown ||
		plain.Prewalk.State != runRoleStateUnknown || plain.Advisor.State != runRoleStateUnknown {
		t.Errorf("legacy record without metadata must be unknown, not solo: %+v", plain)
	}
	if !strings.HasPrefix(plain.ID, "legacy-") || !strings.HasPrefix(plain.Label(), "legacy | ") {
		t.Errorf("legacy record not visibly legacy: %s / %s", plain.ID, plain.Label())
	}
	adv := byID["b"]
	if adv.Advisor.State != roleStateEnabled || adv.Advisor.Model != "openai-codex/gpt-6-luna" ||
		adv.Advisor.Effort != "high" || adv.Prewalk.State != runRoleStateUnknown {
		t.Errorf("legacy advisor record = %+v", adv)
	}
	if adv.ID == plain.ID {
		t.Errorf("advisor and unassisted legacy runs share identity %s", adv.ID)
	}
	// The flat fields are untouched.
	for _, r := range runs {
		if r.TaskID == "b" && (r.AdvisorModel != "openai-codex/gpt-6-luna" || r.Effort != "medium") {
			t.Errorf("flat fields changed: %+v", r)
		}
	}
}

func TestRunConfig_PersistsOnAbandonedRun(t *testing.T) {
	path := scratchRunLog(t)
	h := &ContributeWSHub{}
	c := rcConn(true, false)
	c.tmuxOutputTask = "t-ab"
	h.markPrewalkHandoff("t-ab")
	h.appendAbandonedRun(c, &WSTaskAssign{TaskID: "t-ab", Repo: "o/r", Number: 3}, abandonCauseDisconnect, time.Now())
	runs, err := readTaskRunsForUser(path, "rc-user", time.Hour, 10)
	if err != nil || len(runs) != 1 || runs[0].RunConfig == nil {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
	rc := *runs[0].RunConfig
	if rc.Legacy || rc.Mode != runModePrewalk || rc.Prewalk.Model != rcPlanner || rc.Prewalk.Effort != "max" ||
		rc.Usage.Planner != runRoleUsed || rc.Usage.Executor != runRoleUsed {
		t.Errorf("abandoned run config = %+v", rc)
	}
	if want := h.runConfigLocked(c, "t-ab", false); rc.ID != want.ID {
		t.Errorf("identity changed across persistence: %s vs %s", rc.ID, want.ID)
	}
}

// End to end through the real websocket handlers: the configuration a relay
// reports at auth (prewalk pair, advisor explicitly off) lands on completed
// and failed run records, and survives a reload from disk.
func TestRunConfig_RecordedOnTerminalReports(t *testing.T) {
	for _, outcome := range []string{outcomeCompleted, outcomeFailed} {
		t.Run(outcome, func(t *testing.T) {
			path := scratchRunLog(t)
			s, ts := setupWSTest(t)
			defer ts.Close()

			req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(`{"github_username":"rc-e2e"}`))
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
			conn.WriteJSON(WSMessage{
				Type: "auth_response", RegistrationToken: reg["registration_token"],
				CLIBackend: "omp", Model: rcPlanner, ReasoningEffort: "max",
				PrewalkState:        roleStateEnabled,
				PrewalkPlannerModel: rcPlanner, PrewalkPlannerReasoningEffort: "max",
				PrewalkExecutorModel: rcExecutor, PrewalkExecutorReasoningEffort: "high",
				AdvisorState: roleStateDisabled,
			})
			readMsg(t, conn) // auth_ok

			s.statusMu.Lock()
			s.status = &StatusPayload{Repos: []FrontendRepo{{
				Name: "repo1", Full: "myorg/repo1",
				ActionableIssues: []any{noWorkIssue(92, "rc issue", time.Now().Add(-24*time.Hour))},
			}}}
			s.statusMu.Unlock()

			conn.WriteJSON(WSMessage{Type: "ready", Seq: 2})
			assign := readMsg(t, conn)
			if assign.Type != "task_assign" {
				t.Fatalf("expected task_assign, got %+v", assign)
			}
			if outcome == outcomeCompleted {
				conn.WriteJSON(WSMessage{
					Type: "task_complete", TaskID: assign.TaskID, TaskGen: assign.TaskGen,
					Result: "completed", Verdict: "no_work_needed", VerdictReason: "smoke",
					CompletionSignal: "verdict",
				})
			} else {
				conn.WriteJSON(WSMessage{
					Type: "task_failed", TaskID: assign.TaskID, TaskGen: assign.TaskGen,
					Reason: "planner gave up", FailureKind: TaskFailureKindTask,
				})
			}

			deadline := time.Now().Add(5 * time.Second)
			for {
				b, err := os.ReadFile(path)
				if err == nil && bytes.Contains(b, []byte("\n")) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("run log not written within 5s: err=%v", err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			runs, err := readTaskRunsForUser(path, "rc-e2e", time.Hour, 10)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs=%+v err=%v", runs, err)
			}
			rec := runs[0]
			if rec.Outcome != outcome || rec.RunConfig == nil || rec.RunConfig.Legacy {
				t.Fatalf("record = %+v", rec)
			}
			rc := *rec.RunConfig
			if rc.Version != runConfigVersion || rc.Backend != "omp" || rc.Mode != runModePrewalk ||
				rc.ExecutorModel != rcExecutor || rc.ExecutorEffort != "high" ||
				rc.Prewalk.State != roleStateEnabled || rc.Prewalk.Model != rcPlanner || rc.Prewalk.Effort != "max" ||
				rc.Advisor.State != roleStateDisabled || rc.Usage.Advisor != runRoleOff {
				t.Errorf("run config = %+v", rc)
			}
			// No progress tick ever showed either role running.
			if rc.Usage.Executor != runRoleNotObserved {
				t.Errorf("executor claimed without evidence: %+v", rc.Usage)
			}
			// The flat fields keep their meaning: the model that was running.
			if rec.Model != rcPlanner {
				t.Errorf("flat model = %q", rec.Model)
			}
		})
	}
}

func TestRunConfig_LabelDeduplicatesModelEffortSuffix(t *testing.T) {
	for _, tc := range []struct {
		name         string
		backend      string
		model        string
		effort       string
		wantExecutor string
	}{
		{
			name:         "dash suffix matching effort",
			backend:      "agy",
			model:        "gemini-4-neon-medium",
			effort:       "medium",
			wantExecutor: "gemini-4-neon (medium)",
		},
		{
			name:         "colon suffix matching effort",
			backend:      "omp",
			model:        "gpt-5.6-sol:high",
			effort:       "high",
			wantExecutor: "gpt-5.6-sol (high)",
		},
		{
			name:         "case-insensitive suffix match",
			backend:      "agy",
			model:        "Gemini-4-Neon-HIGH",
			effort:       "high",
			wantExecutor: "Gemini-4-Neon (high)",
		},
		{
			name:         "mismatched suffix preserved",
			backend:      "agy",
			model:        "gemini-4-neon-high",
			effort:       "medium",
			wantExecutor: "gemini-4-neon-high (medium)",
		},
		{
			name:         "non-effort tag preserved",
			backend:      "omp",
			model:        "ollama/qwen4-35b-a3b-q3kxl:128k",
			effort:       "high",
			wantExecutor: "ollama/qwen4-35b-a3b-q3kxl:128k (high)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := RunConfig{
				Version:        runConfigVersion,
				Backend:        tc.backend,
				ExecutorModel:  tc.model,
				ExecutorEffort: tc.effort,
				Prewalk:        RunConfigRole{State: runRoleStateUnknown},
				Advisor:        RunConfigRole{State: runRoleStateUnknown},
			}
			want := tc.backend + " | executor: " + tc.wantExecutor + " | prewalk: unknown | advisor: unknown"
			if got := rc.Label(); got != want {
				t.Errorf("Label() = %q, want %q", got, want)
			}
		})
	}
}

// A relay without a prewalk/advisor detector (every backend but OMP) reports
// neither role: the run is unreported, never solo and never the genuinely
// unknown state of a legacy record (hivecommons/hive#22873).
func TestRunConfig_UnreportedRolesAreDistinct(t *testing.T) {
	var h *ContributeWSHub
	c := &ContributorConnection{
		profile:    &ContributorProfile{GitHubUsername: "rc-user"},
		cliBackend: "claude", model: "claude-opus-5-5", reasoningEffort: "high",
	}
	rc := h.runConfigLocked(c, "t", true)
	if rc.Mode != runModeUnreported || rc.Legacy {
		t.Errorf("mode/legacy = %q/%v, want unreported, not legacy", rc.Mode, rc.Legacy)
	}
	if got, want := rc.Label(), "claude | executor: claude-opus-5-5 (high) | roles: not reported"; got != want {
		t.Errorf("label = %q, want %q", got, want)
	}
	legacy := legacyRunConfig(TaskRunRecord{Backend: "claude", Model: "claude-opus-5-5", Effort: "high"})
	if legacy.Mode != runModeUnknown || legacy.ID == rc.ID {
		t.Errorf("legacy mode %q id %s vs unreported %s", legacy.Mode, legacy.ID, rc.ID)
	}

	// One role reported, the other not: neither solo nor collapsed.
	c.advisorState = roleStateDisabled
	half := h.runConfigLocked(c, "t", true)
	if half.Mode != runModeUnreported {
		t.Errorf("half-reported mode = %q", half.Mode)
	}
	if got, want := half.Label(), "claude | executor: claude-opus-5-5 (high) | prewalk: not reported | advisor: off"; got != want {
		t.Errorf("label = %q, want %q", got, want)
	}

	// A record stored before #22873 wrote the unreported roles as unknown:
	// it is read as unreported, in the same configuration as a new run.
	old := *rc
	old.Prewalk.State, old.Advisor.State = runRoleStateUnknown, runRoleStateUnknown
	old.Usage.Planner, old.Usage.Advisor = runRoleUnknown, runRoleUnknown
	old = old.finalize()
	got := TaskRunRecord{RunConfig: &old}.EffectiveRunConfig()
	if got.ID != rc.ID || got.Mode != runModeUnreported || got.Usage.Advisor != runRoleUnreported {
		t.Errorf("stored v1 unknown read as %+v, want %+v", got, *rc)
	}
	if prModelSummarySetup(got.Mode, got.Legacy) != "roles not reported" {
		t.Errorf("summary setup = %q", prModelSummarySetup(got.Mode, got.Legacy))
	}
}

// An observed handoff is evidence that prewalk ran, even when the relay
// never reported the pair's state.
func TestRunConfig_HandoffWithoutPairIsPrewalk(t *testing.T) {
	h := &ContributeWSHub{}
	h.markPrewalkHandoff("t-h")
	c := &ContributorConnection{
		profile:    &ContributorProfile{GitHubUsername: "rc-user"},
		cliBackend: "omp", model: rcExecutor, reasoningEffort: "high",
		advisorState: roleStateDisabled,
	}
	rc := h.runConfigLocked(c, "t-h", true)
	if rc.Prewalk.State != roleStateEnabled || rc.Usage.Planner != runRoleUsed || rc.Mode != runModePrewalk {
		t.Errorf("handoff run config = %+v", rc)
	}
}

// An agy run whose relay could not read the selected model (#23090) is
// labelled unknown, never "unnamed (default)"; once the relay reports the
// model from agy's footer, the label names it and the observed effort.
func TestRunConfig_AgyModelUnknownVersusObserved(t *testing.T) {
	var h *ContributeWSHub
	c := &ContributorConnection{
		profile:    &ContributorProfile{GitHubUsername: "agy-user"},
		cliBackend: "agy", reasoningEffort: "default",
	}
	if got, want := h.runConfigLocked(c, "t", true).Label(), "agy | executor: unknown | roles: not reported"; got != want {
		t.Errorf("no model reported: label = %q, want %q", got, want)
	}

	c.model, c.reasoningEffort = "gemini-3.7-flash", "high"
	observed := h.runConfigLocked(c, "t", true)
	if got, want := observed.Label(), "agy | executor: gemini-3.7-flash (high) | roles: not reported"; got != want {
		t.Errorf("observed model: label = %q, want %q", got, want)
	}

	// A mid-session switch is a different configuration, not the same one.
	c.model, c.reasoningEffort = "gemini-3.1-pro", "low"
	switched := h.runConfigLocked(c, "t", true)
	if switched.ID == observed.ID {
		t.Errorf("switched model shares the configuration id %s", switched.ID)
	}
	if got, want := switched.Label(), "agy | executor: gemini-3.1-pro (low) | roles: not reported"; got != want {
		t.Errorf("switched model: label = %q, want %q", got, want)
	}

	// An explicit catalog id carrying its effort is not double-counted.
	c.model, c.reasoningEffort = "gemini-3.7-flash-high", "high"
	if got, want := h.runConfigLocked(c, "t", true).Label(), "agy | executor: gemini-3.7-flash (high) | roles: not reported"; got != want {
		t.Errorf("explicit catalog id: label = %q, want %q", got, want)
	}
}

// End to end through the websocket handlers (#23090): once agy's relay says
// the model is unknown because the footer is gone, the fleet card and the
// run records stop naming the last footer model. The interactive relay's
// task_complete carries no model fields, and its task_failed carries
// model_state too. A progress frame that only omits the model still keeps it
// (TestTaskProgressWithoutModelChangesNothing).
func TestAgyVanishedFooterModelIsUnknownInFleetAndRuns(t *testing.T) {
	for _, outcome := range []string{outcomeCompleted, outcomeFailed} {
		t.Run(outcome, func(t *testing.T) {
			path := scratchRunLog(t)
			s, ts := setupWSTest(t)
			defer ts.Close()

			user := "agy-footer-" + outcome
			req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(`{"github_username":"`+user+`"}`))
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
			conn.WriteJSON(WSMessage{
				Type: "auth_response", RegistrationToken: reg["registration_token"],
				CLIBackend: "agy", Model: "gemini-3.7-flash", ReasoningEffort: "high",
				ReasoningEffortSource: effortSourceObserved,
			})
			readMsg(t, conn) // auth_ok

			fleetModel := func() string {
				req := httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil)
				w := httptest.NewRecorder()
				s.mux.ServeHTTP(w, req)
				var snap FleetSnapshot
				if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
					t.Fatalf("fleet response: %v", err)
				}
				for _, c := range snap.Clankers {
					if c.GitHubUsername == user {
						return c.Model
					}
				}
				t.Fatalf("%s missing from the fleet: %s", user, w.Body.String())
				return ""
			}
			if got := fleetModel(); got != "gemini-3.7-flash" {
				t.Fatalf("fleet model while the footer shows it = %q", got)
			}

			s.statusMu.Lock()
			s.status = &StatusPayload{Repos: []FrontendRepo{{
				Name: "repo1", Full: "myorg/repo1",
				ActionableIssues: []any{noWorkIssue(93, "agy issue", time.Now().Add(-24*time.Hour))},
			}}}
			s.statusMu.Unlock()
			conn.WriteJSON(WSMessage{Type: "ready", Seq: 2})
			assign := readMsg(t, conn)
			if assign.Type != "task_assign" {
				t.Fatalf("expected task_assign, got %+v", assign)
			}

			// The footer vanished: the relay's progress tick says unknown.
			conn.WriteJSON(WSMessage{
				Type: "task_progress", TaskID: assign.TaskID, TaskGen: assign.TaskGen, Status: "working",
				ModelState: modelStateUnknown, ReasoningEffort: "default", ReasoningEffortSource: effortSourceUnknown,
			})
			holder := mustConn(t, s.contributeHub, reg["contributor_id"])
			deadline := time.Now().Add(2 * time.Second)
			for {
				holder.mu.Lock()
				cleared := holder.model == "" && holder.profile.Model == ""
				holder.mu.Unlock()
				if cleared {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("model_state unknown did not drop the last footer model")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if got := fleetModel(); got != "" {
				t.Errorf("fleet still names %q after the footer disappeared", got)
			}

			if outcome == outcomeCompleted {
				conn.WriteJSON(WSMessage{
					Type: "task_complete", TaskID: assign.TaskID, TaskGen: assign.TaskGen,
					Result: "completed", Verdict: "no_work_needed", VerdictReason: "smoke",
					CompletionSignal: "verdict",
				})
			} else {
				conn.WriteJSON(WSMessage{
					Type: "task_failed", TaskID: assign.TaskID, TaskGen: assign.TaskGen,
					Reason: "agent gave up", FailureKind: TaskFailureKindTask,
					CLIBackend: "agy", ModelState: modelStateUnknown,
				})
			}
			deadline = time.Now().Add(5 * time.Second)
			for {
				b, err := os.ReadFile(path)
				if err == nil && bytes.Contains(b, []byte("\n")) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("run log not written within 5s: err=%v", err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			runs, err := readTaskRunsForUser(path, user, time.Hour, 10)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs=%+v err=%v", runs, err)
			}
			rec := runs[0]
			if rec.Outcome != outcome || rec.RunConfig == nil {
				t.Fatalf("record = %+v", rec)
			}
			if rec.Model != "" || rec.RunConfig.ExecutorModel != "" {
				t.Errorf("run attributed to %q / executor %q, want unknown", rec.Model, rec.RunConfig.ExecutorModel)
			}
			if got, want := rec.RunConfig.Label(), "agy | executor: unknown | roles: not reported"; got != want {
				t.Errorf("run label = %q, want %q", got, want)
			}
		})
	}
}
