package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/config"
	githubrelay "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/taskworkflow"
)

func TestStepRequestAgent(t *testing.T) {
	procs := map[string]*crux.Process{
		"bob-1": {Name: "bob-1", UID: 2001},
		"bob-2": {Name: "bob-2", UID: 2002},
		"a":     {Name: "a", UID: 2020},
		"b":     {Name: "b", UID: 2020},
	}
	cases := []struct {
		name, agent string
		uid         int
		wantErr     string
	}{
		{"own uid", "bob-1", 2001, ""},
		{"no agent", "", 2001, "no agent named"},
		{"no per-agent uid", "bob-1", 0, "needs per-agent UIDs"},
		{"unknown uid", "bob-1", 4242, "unknown uid"},
		{"another agent's uid", "bob-1", 2002, `owned by agent "bob-2"`},
		{"shared uid", "a", 2020, "is shared by agents a, b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stepRequestAgent(tc.agent, tc.uid, procs)
			if tc.wantErr == "" {
				if err != nil || got != tc.agent {
					t.Fatalf("want %s allowed, got %q, %v", tc.agent, got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestStepRequestShape(t *testing.T) {
	good := stepDoneRequest{Agent: "a", Run: "r-20261130-020000-0a1b2c3d", Step: "s", Attempt: 1, Status: "succeeded"}
	if r := stepRequestShape(good); r != "" {
		t.Fatalf("good request refused: %s", r)
	}
	bad := []stepDoneRequest{
		{Run: "nope", Step: "s", Attempt: 1, Status: "succeeded"},
		{Run: good.Run, Step: " ", Attempt: 1, Status: "succeeded"},
		{Run: good.Run, Step: "s", Attempt: 0, Status: "succeeded"},
		{Run: good.Run, Step: "s", Attempt: 1, Status: "done"},
		{Run: good.Run, Step: "s", Attempt: 1, Op: "unknown"},
	}
	for i, req := range bad {
		if stepRequestShape(req) == "" {
			t.Errorf("case %d accepted", i)
		}
	}
	progress := stepDoneRequest{Run: good.Run, Step: "s", Attempt: 1, Op: stepOpProgress, Message: "building"}
	if r := stepRequestShape(progress); r != "" {
		t.Fatalf("progress request refused: %s", r)
	}
}

type fakeTaskMgr struct {
	procs    map[string]*crux.Process
	dispatch map[string]crux.KickDispatch
	kicked   []string
	messages []string
}

func (f *fakeTaskMgr) GetStatusFast(name string) (*crux.Process, error) {
	if p, ok := f.procs[name]; ok {
		return p, nil
	}
	return nil, errors.New("unknown agent")
}

func (f *fakeTaskMgr) KickDispatchState(name string) (crux.KickDispatch, bool) {
	d, ok := f.dispatch[name]
	return d, ok
}

func (f *fakeTaskMgr) SendKickAsync(name, message string) (bool, error) {
	f.kicked = append(f.kicked, name)
	f.messages = append(f.messages, message)
	return true, nil
}

func TestTaskRuntimeAdapter(t *testing.T) {
	kick := time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC)
	f := &fakeTaskMgr{
		procs: map[string]*crux.Process{
			"bob-1": {Name: "bob-1", State: crux.StateRunning, LastKick: &kick, KickOutcome: crux.KickOutcome{Kind: "ended", KickAt: kick}},
			"bob-2": {Name: "bob-2", State: crux.StateRunning, Paused: true},
			"bob-3": {Name: "bob-3", State: crux.StateStopped},
		},
		dispatch: map[string]crux.KickDispatch{
			"bob-1": {Phase: crux.KickPhaseFailed, QueuedAt: kick},
		},
	}
	rt := taskRuntime{mgr: f}
	v := rt.Agent("bob-1")
	if !v.Known || !v.Available || !v.LastKick.Equal(kick) || !v.OutcomeKickAt.Equal(kick) || v.DispatchError == "" {
		t.Fatalf("bob-1 view %+v", v)
	}
	if v := rt.Agent("bob-2"); v.Available {
		t.Fatal("paused agent must not be available")
	}
	if v := rt.Agent("bob-3"); v.Available {
		t.Fatal("stopped agent must not be available")
	}
	if v := rt.Agent("ghost"); v.Known {
		t.Fatal("unknown agent must not be known")
	}
	if started, err := rt.Kick("bob-1", "go"); !started || err != nil || len(f.kicked) != 1 {
		t.Fatalf("Kick = %v, %v", started, err)
	}
}

func TestTaskWorkflowSettingsDefaults(t *testing.T) {
	s := taskWorkflowSettings(config.WorkflowTasksConfig{})
	if s.MaxConcurrentSteps != config.DefaultWorkflowTasksMaxConcurrentSteps ||
		s.DefaultStepTimeout != config.DefaultWorkflowTasksStepTimeout ||
		s.ReportGrace != config.DefaultWorkflowTasksReportGrace ||
		s.RetentionRuns != config.DefaultWorkflowTasksRetentionRuns ||
		s.RetentionDays != config.DefaultWorkflowTasksRetentionDays {
		t.Fatalf("defaults %+v", s)
	}
}

func TestTaskWorkflowValidationAgentWarnings(t *testing.T) {
	yes := true
	cfg := &config.Config{}
	cfg.AgentSandbox.Enabled = true
	cfg.Agents = map[string]config.AgentConfig{
		"scheduled": {Sandbox: &config.AgentSandboxOverride{Enabled: &yes}},
		"paused":    {},
		"no-opt-in": {},
	}
	cfg.Governor.Modes = map[string]config.ModeConfig{
		"idle": {Cadences: map[string]config.Cadence{
			"scheduled": "15m", "paused": "paused",
		}},
	}
	b, _ := newDepsTestBoot(t, cfg)
	b.agentMgr = cruxtest.NewRuntime(cfg.Agents, b.logger, crux.ProjectContext{})
	b.gov = governor.New(cfg.Governor, cfg.Agents, b.logger)
	b.gov.UpdateAgents(cfg.Agents)
	eng, err := taskworkflow.NewEngine(taskworkflow.EngineOptions{
		Store: taskworkflow.OpenStore(t.TempDir()),
		Env:   b.taskWorkflowEnv,
	})
	if err != nil {
		t.Fatal(err)
	}
	validate := func(agent string) map[string]bool {
		t.Helper()
		w, err := taskworkflow.Parse([]byte("apiVersion: workflow.hivecommons.dev/v1alpha1\nkind: TaskWorkflow\nmetadata: {name: test}\nspec:\n  steps:\n    - {id: run, agent: " + agent + ", prompt: work}\n"))
		if err != nil {
			t.Fatal(err)
		}
		codes := map[string]bool{}
		for _, d := range taskworkflow.Validate(w, eng.Env()) {
			codes[d.Code] = true
		}
		return codes
	}
	for _, tc := range []struct {
		name             string
		cadence, sandbox bool
		unknown          bool
	}{
		{"scheduled", true, true, false},
		{"paused", false, false, false},
		{"no-opt-in", false, false, false},
		{"missing", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := validate(tc.name)
			if got[taskworkflow.CodeAgentHasCadence] != tc.cadence ||
				got[taskworkflow.CodeSandboxAgent] != tc.sandbox ||
				got[taskworkflow.CodeUnknownAgent] != tc.unknown {
				t.Fatalf("diagnostics = %v", got)
			}
		})
	}

	// Validation must reflect changes after the engine was constructed.
	cfg.AgentSandbox.Enabled = false
	cfg.Governor.Modes["idle"] = config.ModeConfig{Cadences: map[string]config.Cadence{"scheduled": "paused"}}
	b.gov.UpdateConfig(cfg.Governor)
	if got := validate("scheduled"); got[taskworkflow.CodeAgentHasCadence] || got[taskworkflow.CodeSandboxAgent] {
		t.Fatalf("diagnostics after disabling cadence and sandbox = %v", got)
	}
}

func TestHandleStepRequest(t *testing.T) {
	uid := os.Getuid()
	if uid <= 0 {
		t.Skip("needs a non-root uid to own the request file")
	}
	clock := time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	kick := clock
	procs := map[string]*crux.Process{
		"bob-1": {Name: "bob-1", UID: uid, State: crux.StateRunning},
		"other": {Name: "other", UID: uid + 1, State: crux.StateRunning},
	}
	mgr := &fakeTaskMgr{procs: procs}
	store := taskworkflow.OpenStore(t.TempDir())
	w, err := taskworkflow.Parse([]byte(`apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: one}
spec:
  steps:
    - {id: s, agent: bob-1, prompt: go}
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveDefinition(&taskworkflow.Definition{Name: "one", Enabled: true, Workflow: *w}); err != nil {
		t.Fatal(err)
	}
	eng, err := taskworkflow.NewEngine(taskworkflow.EngineOptions{Store: store, Runtime: taskRuntime{mgr: mgr}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	run, err := eng.Start("one", nil, taskworkflow.Trigger{Kind: taskworkflow.TriggerManual})
	if err != nil {
		t.Fatal(err)
	}
	eng.Tick() // kicks bob-1
	procs["bob-1"].LastKick = &kick
	clock = clock.Add(time.Second)
	eng.Tick() // sees the delivery

	dir := t.TempDir()
	write := func(name string, req stepDoneRequest) string {
		b, _ := json.Marshal(req)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	read := func(reqPath string) stepDoneResponse {
		b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
		if err != nil {
			t.Fatalf("no result: %v", err)
		}
		var r stepDoneResponse
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	statuses := func() map[string]*crux.Process { return procs }

	forged := write("other-1.json", stepDoneRequest{Agent: "other", Run: run.ID, Step: "s", Attempt: 1, Status: "succeeded"})
	processStepRequestsOnce(nil, dir, eng, statuses, now)
	if r := read(forged); r.OK || !strings.Contains(r.Error, "authorization denied") {
		t.Fatalf("a request naming another agent must be denied, got %+v", r)
	}
	// The sandbox's request body cannot impersonate the agent assigned to the
	// step: only its authenticated manifest determines the reporting agent.
	spoof := write("sandbox-spoof.json", stepDoneRequest{Agent: "bob-1", Run: run.ID, Step: "s", Attempt: 1, Status: "succeeded"})
	handleStepRequestAs(nil, spoof, eng, nil, now, "other")
	if r := read(spoof); r.OK {
		t.Fatal("sandbox manifest for another agent must be denied")
	}
	disabled := write("sandbox-disabled.json", stepDoneRequest{Agent: "bob-1", Run: run.ID, Step: "s", Attempt: 1, Status: "succeeded"})
	handleStepRequestAs(nil, disabled, nil, nil, now, "bob-1")
	if r := read(disabled); r.OK || !strings.Contains(r.Error, "unavailable") {
		t.Fatalf("disabled workflow runner must refuse: %+v", r)
	}

	ok := write("bob-1-2.json", stepDoneRequest{Agent: "bob-1", Run: run.ID, Step: "s", Attempt: 1, Status: "succeeded", Result: "done"})
	processStepRequestsOnce(nil, dir, eng, statuses, now)
	if r := read(ok); !r.OK || r.SchemaVersion != stepResponseSchemaVersion {
		t.Fatalf("in-pod report refused: %+v", r)
	}
	if _, err := os.Stat(ok); !os.IsNotExist(err) {
		t.Fatalf("accepted request must be removed: %v", err)
	}

	dup := write("bob-1-3.json", stepDoneRequest{Agent: "bob-1", Run: run.ID, Step: "s", Attempt: 1, Status: "failed"})
	processStepRequestsOnce(nil, dir, eng, statuses, now)
	if r := read(dup); r.OK {
		t.Fatal("a second report for the same attempt must be refused")
	}

	bad := filepath.Join(dir, "bob-1-4.json")
	if err := os.WriteFile(bad, []byte(`{"agent":"bob-1","run":"x","step":"s","attempt":1,"status":"succeeded"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	processStepRequestsOnce(nil, dir, eng, statuses, now)
	if _, err := os.Stat(bad + ".bad"); err != nil {
		t.Fatalf("malformed request not set aside: %v", err)
	}

	eng.Tick()
	got, err := eng.Snapshot("one", run.ID)
	if err != nil || got.Status != taskworkflow.RunSucceeded || got.Step("s").Result != "done" {
		t.Fatalf("run %+v, %v", got, err)
	}

	// Drive a second run through the real spool relay and sandbox handler.
	run, err = eng.Start("one", nil, taskworkflow.Trigger{Kind: taskworkflow.TriggerManual})
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	eng.Tick()
	kick = clock
	procs["bob-1"].LastKick = &kick
	clock = clock.Add(time.Second)
	eng.Tick()

	workDir := t.TempDir()
	t.Setenv("HIVE_WORK_DIR", workDir)
	manifests := crux.SandboxReviewSpoolsDir(workDir)
	if err := os.MkdirAll(manifests, 0o700); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(t.TempDir(), filepath.FromSlash(crux.SandboxReviewSpoolRelPath))
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	key := "0123456789abcdef0123456789abcdef"
	manifest, err := json.Marshal(crux.SandboxReviewSpool{Agent: "bob-1", Spool: spool, Key: key, StartedAt: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifests, "kick.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(stepDoneRequest{Agent: "other", Run: run.ID, Step: "s", Attempt: 1, Status: "succeeded", Result: "sandbox done"})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(crux.SandboxReviewEnvelope{Kind: crux.SandboxSpoolKindStep, Request: string(request), MAC: crux.SandboxSpoolMAC(key, crux.SandboxSpoolKindStep, request)})
	if err != nil {
		t.Fatal(err)
	}
	spooled := filepath.Join(spool, "step.json")
	if err := os.WriteFile(spooled, envelope, 0o600); err != nil {
		t.Fatal(err)
	}
	b := &boot{logger: slog.Default()}
	b.taskEngine.Store(eng)
	client := githubrelay.NewReviewVerdictClient(nil, slog.Default())
	client.SetSandboxStepHandler(b.handleSandboxStepRequest)
	client.ServeSandboxSpools(context.Background(), now, func(context.Context, string, string) {})
	if r := read(spooled); !r.OK || r.SchemaVersion != stepResponseSchemaVersion {
		t.Fatalf("sandbox report refused: %+v", r)
	}
	eng.Tick()
	got, err = eng.Snapshot("one", run.ID)
	if err != nil || got.Status != taskworkflow.RunSucceeded || got.Step("s").Result != "sandbox done" {
		t.Fatalf("sandbox run %+v, %v", got, err)
	}
}
