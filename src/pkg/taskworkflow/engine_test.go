package taskworkflow

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is a manual clock.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// fakeRuntime delivers every kick at once unless told otherwise.
type fakeRuntime struct {
	mu        sync.Mutex
	clock     *fakeClock
	views     map[string]AgentView
	prompts   map[string][]string
	undeliver map[string]bool
	kickErr   map[string]error
}

func newFakeRuntime(clock *fakeClock, agents ...string) *fakeRuntime {
	f := &fakeRuntime{clock: clock, views: map[string]AgentView{}, prompts: map[string][]string{}, undeliver: map[string]bool{}, kickErr: map[string]error{}}
	for _, a := range agents {
		f.views[a] = AgentView{Known: true, Available: true}
	}
	return f
}

func (f *fakeRuntime) Agent(name string) AgentView {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.views[name]
}

func (f *fakeRuntime) Kick(name, prompt string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.kickErr[name]; err != nil {
		return false, err
	}
	v := f.views[name]
	if f.undeliver[name] {
		v.DispatchQueuedAt, v.DispatchError = f.clock.now(), "pane busy"
	} else {
		v.LastKick, v.DispatchError = f.clock.now(), ""
	}
	f.views[name] = v
	f.prompts[name] = append(f.prompts[name], prompt)
	return true, nil
}

// endTurn marks the agent's latest turn as settled.
func (f *fakeRuntime) endTurn(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.views[name]
	v.OutcomeKickAt = v.LastKick
	f.views[name] = v
}

func (f *fakeRuntime) kicks(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts[name])
}

func (f *fakeRuntime) lastPrompt(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.prompts[name]
	if len(p) == 0 {
		return ""
	}
	return p[len(p)-1]
}

type fakeBudget struct {
	closed  bool
	records []string
}

func (b *fakeBudget) Exhausted(string) bool { return b.closed }
func (b *fakeBudget) RecordKick(a string)   { b.records = append(b.records, a) }

type harness struct {
	t      *testing.T
	clock  *fakeClock
	rt     *fakeRuntime
	budget *fakeBudget
	store  *Store
	eng    *Engine
	audits []string
}

func newHarness(t *testing.T, doc string, agents ...string) *harness {
	t.Helper()
	h := &harness{t: t, clock: &fakeClock{t: time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC)}, budget: &fakeBudget{}}
	h.rt = newFakeRuntime(h.clock, agents...)
	h.store = OpenStore(t.TempDir())
	w, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveDefinition(&Definition{Name: w.Metadata.Name, Enabled: true, Workflow: *w, SavedAt: h.clock.now()}); err != nil {
		t.Fatal(err)
	}
	h.eng = h.newEngine()
	return h
}

func (h *harness) newEngine() *Engine {
	known := map[string]bool{}
	for a := range h.rt.views {
		known[a] = true
	}
	e, err := NewEngine(EngineOptions{
		Store: h.store, Runtime: h.rt, Budget: h.budget, Now: h.clock.now,
		Audit: func(action, user, agent, detail string) { h.audits = append(h.audits, action+" "+detail) },
		Settings: func() Settings {
			return Settings{MaxConcurrentSteps: 8, DefaultStepTimeout: time.Hour, ReportGrace: 30 * time.Second, RetentionRuns: 50, RetentionDays: 30}
		},
		Env: func() Env { return Env{AgentExists: func(n string) bool { return known[n] }} },
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return e
}

func (h *harness) start(name string, params map[string]string) *Run {
	h.t.Helper()
	r, err := h.eng.Start(name, params, Trigger{Kind: TriggerManual, By: "owner"})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) run(name, id string) *Run {
	h.t.Helper()
	r, err := h.eng.Snapshot(name, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) step(r *Run, id string) *StepRun {
	h.t.Helper()
	s := h.run(r.Workflow, r.ID).Step(id)
	if s == nil {
		h.t.Fatalf("no step %s", id)
	}
	return s
}

// tickN ticks n times, a second apart.
func (h *harness) tickN(n int) {
	for i := 0; i < n; i++ {
		h.eng.Tick()
		h.clock.advance(time.Second)
	}
}

func (h *harness) report(r *Run, step string, ok bool, result string) error {
	s := h.step(r, step)
	a := s.Attempts[len(s.Attempts)-1]
	return h.eng.ApplyReport(Report{Agent: a.Agent, RunID: r.ID, StepID: step, Attempt: a.N, Succeeded: ok, Result: result})
}

func (h *harness) wantStep(r *Run, id string, want StepStatus) *StepRun {
	h.t.Helper()
	s := h.step(r, id)
	if s.Status != want {
		h.t.Fatalf("step %s status = %s (%s), want %s", id, s.Status, s.Reason, want)
	}
	return s
}

func TestWorkedExampleRetriesThenFansOut(t *testing.T) {
	h := newHarness(t, regressionYAML, "bob-1", "bob-2", "bob-3")
	r := h.start("regression", map[string]string{"build": "1.4.2"})

	h.tickN(2)
	dep := h.wantStep(r, "deploy", StepRunning)
	first := dep.Attempts[0].Agent
	if dep.Attempts[0].Status != AttemptRunning || dep.Attempts[0].KickedAt == nil {
		t.Fatalf("deploy attempt not running: %+v", dep.Attempts[0])
	}
	if p := h.rt.lastPrompt(first); !strings.Contains(p, "Deploy build 1.4.2 to staging") || !strings.Contains(p, "attempt 1 of 3") {
		t.Fatalf("deploy prompt wrong:\n%s", p)
	}
	h.wantStep(r, "gen-tests", StepPending)

	// First attempt fails: retry after the 2m backoff, on another agent.
	if err := h.report(r, "deploy", false, "cluster unreachable"); err != nil {
		t.Fatal(err)
	}
	h.wantStep(r, "deploy", StepRetryWait)
	h.tickN(3)
	h.wantStep(r, "deploy", StepRetryWait)
	h.clock.advance(2 * time.Minute)
	h.tickN(2)
	dep = h.wantStep(r, "deploy", StepRunning)
	if len(dep.Attempts) != 2 || dep.Attempts[1].Agent == first {
		t.Fatalf("retry should run on another free pool member: %+v", dep.Attempts)
	}
	if err := h.report(r, "deploy", true, "https://staging.example.com"); err != nil {
		t.Fatal(err)
	}

	h.tickN(2)
	gen := h.wantStep(r, "gen-tests", StepRunning)
	if p := h.rt.lastPrompt(gen.Attempts[0].Agent); !strings.Contains(p, "for https://staging.example.com") {
		t.Fatalf("gen-tests prompt lacks the deploy result:\n%s", p)
	}
	if err := h.report(r, "gen-tests", true, "plan.md"); err != nil {
		t.Fatal(err)
	}

	h.tickN(2)
	agents := map[string]bool{}
	for _, id := range []string{"test-a", "test-b", "test-c"} {
		s := h.wantStep(r, id, StepRunning)
		agents[s.Attempts[0].Agent] = true
	}
	if len(agents) != 3 {
		t.Fatalf("three tests should run in parallel on three agents, got %v", agents)
	}
	for _, id := range []string{"test-a", "test-b", "test-c"} {
		if err := h.report(r, id, true, id+" passed"); err != nil {
			t.Fatal(err)
		}
	}
	h.tickN(2)
	rep := h.wantStep(r, "report", StepRunning)
	if p := h.rt.lastPrompt(rep.Attempts[0].Agent); !strings.Contains(p, "test-a passed test-b passed test-c passed") {
		t.Fatalf("report prompt lacks test results:\n%s", p)
	}
	if err := h.report(r, "report", true, "all green"); err != nil {
		t.Fatal(err)
	}
	h.tickN(1)
	final := h.run("regression", r.ID)
	if final.Status != RunSucceeded || final.FinishedAt == nil {
		t.Fatalf("run status = %s", final.Status)
	}
	if h.eng.ActiveRun("regression") {
		t.Fatal("finished run still active")
	}
	if len(h.budget.records) != 7 {
		t.Fatalf("every kick must count as spend: %d records", len(h.budget.records))
	}
}

func TestDeployExhaustedRetriesBlocksTests(t *testing.T) {
	h := newHarness(t, regressionYAML, "bob-1", "bob-2", "bob-3")
	r := h.start("regression", map[string]string{"build": "x"})
	for attempt := 1; attempt <= 3; attempt++ {
		h.clock.advance(10 * time.Minute)
		h.tickN(2)
		h.wantStep(r, "deploy", StepRunning)
		if err := h.report(r, "deploy", false, "boom"); err != nil {
			t.Fatal(err)
		}
	}
	h.tickN(1)
	final := h.run("regression", r.ID)
	if final.Status != RunFailed {
		t.Fatalf("run = %s, want failed", final.Status)
	}
	for _, id := range []string{"gen-tests", "test-a", "test-b", "test-c", "report"} {
		if s := final.Step(id); s.Status != StepSkipped || len(s.Attempts) != 0 {
			t.Fatalf("step %s = %s with %d attempts; nothing may run after deploy fails", id, s.Status, len(s.Attempts))
		}
	}
}

func TestContinuePolicySkipsOnlyDependants(t *testing.T) {
	h := newHarness(t, regressionYAML, "bob-1", "bob-2", "bob-3")
	r := h.start("regression", map[string]string{"build": "x"})
	h.tickN(2)
	_ = h.report(r, "deploy", true, "url")
	h.tickN(2)
	_ = h.report(r, "gen-tests", true, "plan")
	h.tickN(2)
	_ = h.report(r, "test-a", false, "3 failures")
	h.tickN(1)
	h.wantStep(r, "test-a", StepFailed)
	h.wantStep(r, "test-b", StepRunning)
	_ = h.report(r, "test-b", true, "ok")
	_ = h.report(r, "test-c", true, "ok")
	h.tickN(2)
	h.wantStep(r, "report", StepSkipped)
	if got := h.run("regression", r.ID).Status; got != RunFailed {
		t.Fatalf("run = %s, want failed", got)
	}
}

const parallelYAML = `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: par}
spec:
  steps:
    - {id: a, agent: a1, prompt: "a"}
    - {id: b, agent: a2, prompt: "b"}
    - {id: c, agent: a1, prompt: "c {{steps.a.result}}", depends_on: [a]}
    - {id: d, agent: a3, prompt: "d", depends_on: [b]}
`

func TestStopPolicyLetsRunningFinishAndSkipsTheRest(t *testing.T) {
	h := newHarness(t, parallelYAML, "a1", "a2", "a3")
	r := h.start("par", nil)
	h.tickN(2)
	h.wantStep(r, "a", StepRunning)
	h.wantStep(r, "b", StepRunning)
	_ = h.report(r, "a", false, "no")
	h.tickN(1)
	h.wantStep(r, "a", StepFailed)
	h.wantStep(r, "c", StepSkipped)
	h.wantStep(r, "b", StepRunning)
	_ = h.report(r, "b", true, "ok")
	h.tickN(1)
	h.wantStep(r, "d", StepSkipped)
	if got := h.run("par", r.ID).Status; got != RunFailed {
		t.Fatalf("run = %s", got)
	}
	if h.rt.kicks("a3") != 0 {
		t.Fatal("no new step may start once a stop step failed")
	}
}

func TestReportRefusals(t *testing.T) {
	h := newHarness(t, parallelYAML, "a1", "a2", "a3")
	r := h.start("par", nil)
	h.tickN(2)
	cases := []Report{
		{Agent: "a2", RunID: r.ID, StepID: "a", Attempt: 1, Succeeded: true},     // wrong agent
		{Agent: "a1", RunID: r.ID, StepID: "a", Attempt: 2, Succeeded: true},     // wrong attempt
		{Agent: "a1", RunID: r.ID, StepID: "zz", Attempt: 1, Succeeded: true},    // unknown step
		{Agent: "a1", RunID: "r-nope", StepID: "a", Attempt: 1, Succeeded: true}, // unknown run
		{Agent: "a1", RunID: r.ID, StepID: "c", Attempt: 1, Succeeded: true},     // not started
	}
	for i, rep := range cases {
		if err := h.eng.ApplyReport(rep); !errors.Is(err, ErrReportNoAttempt) {
			t.Errorf("case %d: want refusal, got %v", i, err)
		}
	}
	if err := h.eng.ApplyReport(Report{Agent: "a1", RunID: r.ID, StepID: "a", Attempt: 1, Succeeded: true, Result: "r"}); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.ApplyReport(Report{Agent: "a1", RunID: r.ID, StepID: "a", Attempt: 1, Succeeded: false}); !errors.Is(err, ErrReportNoAttempt) {
		t.Fatalf("a second report for the same attempt must be refused, got %v", err)
	}
	refused := 0
	for _, a := range h.audits {
		if strings.HasPrefix(a, AuditStepReportRefused) {
			refused++
		}
	}
	if refused != len(cases)+1 {
		t.Fatalf("every refusal must be audited: %d of %d", refused, len(cases)+1)
	}
}

const singleYAML = `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: one}
spec:
  steps:
    - {id: s, agent: a1, prompt: "go", timeout: 10m, retry: {max_attempts: 2, backoff: 1m}}
`

func TestTimeoutFailsAttemptAndRetries(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.tickN(2)
	h.clock.advance(11 * time.Minute)
	h.tickN(1)
	s := h.wantStep(r, "s", StepRetryWait)
	if s.Attempts[0].Reason != ReasonTimeout {
		t.Fatalf("reason = %s", s.Attempts[0].Reason)
	}
	// A late report for the timed-out attempt is refused.
	if err := h.eng.ApplyReport(Report{Agent: "a1", RunID: r.ID, StepID: "s", Attempt: 1, Succeeded: true}); err == nil {
		t.Fatal("late report accepted")
	}
}

func TestTurnEndWithoutReportFails(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.tickN(2)
	h.rt.endTurn("a1")
	h.tickN(1)
	h.wantStep(r, "s", StepRunning) // within the grace
	h.clock.advance(31 * time.Second)
	h.tickN(1)
	s := h.wantStep(r, "s", StepRetryWait)
	if s.Attempts[0].Reason != ReasonNoReport {
		t.Fatalf("reason = %s", s.Attempts[0].Reason)
	}
}

func TestReportWithinGraceAfterTurnEndIsAccepted(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.tickN(2)
	h.rt.endTurn("a1")
	h.tickN(3)
	if err := h.report(r, "s", true, "done"); err != nil {
		t.Fatal(err)
	}
	h.tickN(1)
	if got := h.run("one", r.ID).Status; got != RunSucceeded {
		t.Fatalf("run = %s", got)
	}
}

// saveCopy saves doc again under another name, enabled.
func (h *harness) saveCopy(doc, name string) {
	h.t.Helper()
	w, err := Parse([]byte(strings.Replace(doc, "name: one", "name: "+name, 1)))
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.store.SaveDefinition(&Definition{Name: name, Enabled: true, Workflow: *w, SavedAt: h.clock.now()}); err != nil {
		h.t.Fatal(err)
	}
}

func TestBusyAgentQueuesAcrossRuns(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	h.saveCopy(singleYAML, "two")
	r1 := h.start("one", nil)
	h.clock.advance(time.Second)
	r2 := h.start("two", nil)
	h.tickN(2)
	h.wantStep(r1, "s", StepRunning)
	h.wantStep(r2, "s", StepQueued)
	_ = h.report(r1, "s", true, "ok")
	h.tickN(2)
	h.wantStep(r2, "s", StepRunning)
}

// A workflow never has two active runs, whatever starts them, and the
// hive-wide cap on active runs holds across workflows.
func TestStartRefusesOverlapAndHiveCap(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	h.saveCopy(singleYAML, "two")
	h.saveCopy(singleYAML, "three")
	r1 := h.start("one", nil)
	if _, err := h.eng.Start("one", nil, Trigger{Kind: TriggerToken}); !errors.Is(err, ErrRunActive) {
		t.Fatalf("second active run of one workflow: err = %v", err)
	}
	h.eng.settings = func() Settings { return Settings{MaxActiveRuns: 2} }
	h.start("two", nil)
	if _, err := h.eng.Start("three", nil, Trigger{Kind: TriggerManual}); !errors.Is(err, ErrTooManyRuns) {
		t.Fatalf("start past the hive cap: err = %v", err)
	}
	if err := h.eng.Cancel("one", r1.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	h.start("three", nil)
	if _, err := h.eng.Start("one", nil, Trigger{Kind: TriggerManual}); !errors.Is(err, ErrTooManyRuns) {
		t.Fatalf("two of two slots in use: err = %v", err)
	}
}

func TestUndeliveredKickDoesNotUseAnAttempt(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.rt.undeliver["a1"] = true
	h.tickN(2)
	s := h.wantStep(r, "s", StepQueued)
	if len(s.Attempts) != 0 || s.DeliveryFailures != 1 {
		t.Fatalf("attempts=%d failures=%d", len(s.Attempts), s.DeliveryFailures)
	}
	h.rt.undeliver["a1"] = false
	h.clock.advance(deliveryCooldown)
	h.tickN(2)
	s = h.wantStep(r, "s", StepRunning)
	if s.Attempts[0].N != 1 {
		t.Fatalf("first real attempt should be 1, got %d", s.Attempts[0].N)
	}
}

func TestBudgetPausesRatherThanFails(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	h.budget.closed = true
	r := h.start("one", nil)
	h.tickN(3)
	got := h.run("one", r.ID)
	if got.Status != RunPaused || got.PausedReason != "budget" || h.rt.kicks("a1") != 0 {
		t.Fatalf("run = %s/%s kicks=%d", got.Status, got.PausedReason, h.rt.kicks("a1"))
	}
	h.budget.closed = false
	h.tickN(2)
	if got := h.run("one", r.ID); got.Status != RunRunning {
		t.Fatalf("run did not resume: %s", got.Status)
	}
	h.wantStep(r, "s", StepRunning)
}

const approvalYAML = `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: gated}
spec:
  steps:
    - {id: s, agent: a1, prompt: "go", approval: required}
`

func TestApprovalHoldsStep(t *testing.T) {
	h := newHarness(t, approvalYAML, "a1")
	r := h.start("gated", nil)
	h.tickN(3)
	h.wantStep(r, "s", StepAwaitingApproval)
	if h.rt.kicks("a1") != 0 {
		t.Fatal("held step was kicked")
	}
	if err := h.eng.Approve("gated", r.ID, "s", "owner"); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.Approve("gated", r.ID, "s", "owner"); !errors.Is(err, ErrNotAwaiting) {
		t.Fatalf("second approve: %v", err)
	}
	h.tickN(2)
	if s := h.wantStep(r, "s", StepRunning); s.ApprovedBy != "owner" {
		t.Fatalf("approved_by = %q", s.ApprovedBy)
	}
}

func TestCancel(t *testing.T) {
	h := newHarness(t, parallelYAML, "a1", "a2", "a3")
	r := h.start("par", nil)
	h.tickN(2)
	if err := h.eng.Cancel("par", r.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	got := h.run("par", r.ID)
	if got.Status != RunCancelled {
		t.Fatalf("run = %s", got.Status)
	}
	for _, s := range got.Steps {
		if s.Status != StepCancelled {
			t.Fatalf("step %s = %s", s.ID, s.Status)
		}
	}
	if err := h.eng.Cancel("par", r.ID, "owner"); !errors.Is(err, ErrRunEnded) {
		t.Fatalf("cancel of ended run: %v", err)
	}
}

func TestStartRefusals(t *testing.T) {
	h := newHarness(t, regressionYAML, "bob-1", "bob-2", "bob-3")
	if _, err := h.eng.Start("regression", nil, Trigger{Kind: TriggerManual}); err == nil {
		t.Fatal("missing required param accepted")
	}
	if _, err := h.eng.Start("nope", nil, Trigger{Kind: TriggerManual}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown workflow: %v", err)
	}
	d, _ := h.store.Definition("regression")
	d.Enabled = false
	_ = h.store.SaveDefinition(d)
	if _, err := h.eng.Start("regression", map[string]string{"build": "x"}, Trigger{Kind: TriggerManual}); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("disabled workflow: %v", err)
	}
}

func TestRestartReloadsActiveRuns(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.tickN(2)
	h.eng = h.newEngine()
	if !h.eng.ActiveRun("one") {
		t.Fatal("active run not reloaded")
	}
	if err := h.report(r, "s", true, "ok"); err != nil {
		t.Fatal(err)
	}
	h.tickN(1)
	if got := h.run("one", r.ID).Status; got != RunSucceeded {
		t.Fatalf("run = %s", got)
	}
}

func TestKickErrorFailsAttempt(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	h.rt.kickErr["a1"] = errors.New("agent is paused")
	r := h.start("one", nil)
	h.tickN(1)
	s := h.wantStep(r, "s", StepRetryWait)
	if s.Attempts[0].Reason != ReasonAgentUnavailable {
		t.Fatalf("reason = %s", s.Attempts[0].Reason)
	}
}

func TestRunTimeout(t *testing.T) {
	doc := strings.Replace(singleYAML, "spec:\n", "spec:\n  timeout: 1h\n", 1)
	h := newHarness(t, doc, "a1")
	r := h.start("one", nil)
	h.tickN(2)
	h.clock.advance(2 * time.Hour)
	h.tickN(1)
	got := h.run("one", r.ID)
	if got.Status != RunFailed || got.Step("s").Attempts[0].Reason != ReasonRunTimeout {
		t.Fatalf("run = %s, step = %+v", got.Status, got.Step("s"))
	}
}

func TestResultTruncated(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.tickN(2)
	if err := h.report(r, "s", true, strings.Repeat("é", MaxResultBytes)); err != nil {
		t.Fatal(err)
	}
	s := h.step(r, "s")
	if !s.ResultTruncated || len(s.Result) > MaxResultBytes {
		t.Fatalf("truncated=%v len=%d", s.ResultTruncated, len(s.Result))
	}
}

func TestFinishCallbacks(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	var runs, steps int
	h.eng.OnRunFinished = func(Run) { runs++ }
	h.eng.OnStepFinished = func(Run, StepRun) { steps++ }
	r := h.start("one", nil)
	h.tickN(2)
	_ = h.report(r, "s", true, "ok")
	h.tickN(1)
	if runs != 1 || steps != 1 {
		t.Fatalf("runs=%d steps=%d", runs, steps)
	}
}
