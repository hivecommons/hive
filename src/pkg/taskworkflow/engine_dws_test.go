package taskworkflow

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const pipelineYAML = `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: pipe}
spec:
  max_active_runs: 2
  params:
    - {name: connector, default: kafka}
  steps:
    - {id: install, agent: a1, prompt: "install {{params.connector}}"}
    - {id: flows, agent: a2, depends_on: [install], prompt: "flows from {{steps.install.result}}"}
    - {id: playwright, agent: a3, depends_on: [flows], prompt: "run"}
    - id: report
      agent: a4
      run: always
      depends_on: [install, flows, playwright]
      prompt: "install={{steps.install.status}} flows={{steps.flows.status}}/{{steps.flows.result}} pw={{steps.playwright.status}} ({{steps.playwright.reason}})"
`

func TestMaxActiveRunsAllowsConcurrentRuns(t *testing.T) {
	h := newHarness(t, pipelineYAML, "a1", "a2", "a3", "a4")
	r1 := h.start("pipe", map[string]string{"connector": "kafka"})
	r2 := h.start("pipe", map[string]string{"connector": "mq"})
	if got := h.eng.ActiveRunCount("pipe"); got != 2 {
		t.Fatalf("active runs = %d, want 2", got)
	}
	if _, err := h.eng.Start("pipe", nil, Trigger{Kind: TriggerManual}); !errors.Is(err, ErrRunActive) {
		t.Fatalf("third start: err = %v, want ErrRunActive", err)
	}
	if r1.ID == r2.ID {
		t.Fatal("runs share an id")
	}
	if err := h.eng.Cancel("pipe", r1.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	h.start("pipe", nil)
}

// A failed stage 2 skips stage 3, yet the always step runs, reads every
// upstream status and reason, and the run still ends failed.
func TestAlwaysStepReportsAfterFailureAndSkip(t *testing.T) {
	h := newHarness(t, pipelineYAML, "a1", "a2", "a3", "a4")
	r := h.start("pipe", nil)
	h.tickN(2)
	if err := h.report(r, "install", true, "ace-12.0.9"); err != nil {
		t.Fatal(err)
	}
	h.tickN(2)
	if err := h.report(r, "flows", false, "flow gen crashed"); err != nil {
		t.Fatal(err)
	}
	h.tickN(3)
	h.wantStep(r, "playwright", StepSkipped)
	rep := h.wantStep(r, "report", StepRunning)
	want := "install=succeeded flows=failed/flow gen crashed pw=skipped (run stopping after a failed step)"
	if p := h.rt.lastPrompt(rep.Attempts[0].Agent); !strings.Contains(p, want) {
		t.Fatalf("report prompt lacks upstream outcomes, want %q in:\n%s", want, p)
	}
	if err := h.report(r, "report", true, "sent"); err != nil {
		t.Fatal(err)
	}
	h.tickN(2)
	if got := h.run("pipe", r.ID); got.Status != RunFailed {
		t.Fatalf("run status = %s, want failed", got.Status)
	}
}

func TestAlwaysStepAfterSuccessAndCancelSkipsIt(t *testing.T) {
	h := newHarness(t, pipelineYAML, "a1", "a2", "a3", "a4")
	r := h.start("pipe", nil)
	for _, id := range []string{"install", "flows", "playwright"} {
		h.tickN(2)
		if err := h.report(r, id, true, id+" ok"); err != nil {
			t.Fatal(err)
		}
	}
	h.tickN(2)
	h.wantStep(r, "report", StepRunning)

	r2 := h.start("pipe", nil)
	h.tickN(2)
	if err := h.eng.Cancel("pipe", r2.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	h.wantStep(r2, "report", StepCancelled)
}

func TestValidateRunAndWait(t *testing.T) {
	bad := func(yaml, want string) {
		t.Helper()
		w, err := Parse([]byte(yaml))
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range Validate(w, Env{}) {
			if strings.Contains(d.Detail, want) {
				return
			}
		}
		t.Fatalf("no diagnostic containing %q", want)
	}
	head := "apiVersion: workflow.hivecommons.dev/v1alpha1\nkind: TaskWorkflow\nmetadata: {name: x}\nspec:\n  steps:\n"
	bad(head+"    - {id: a, agent: a1, prompt: p, run: always}\n", "needs dependencies")
	bad(head+"    - {id: a, agent: a1, prompt: p, run: sometimes}\n", "must be empty or")
	bad(head+"    - {id: a, wait: callback, agent: a1}\n", "takes no agent")
	bad(head+"    - {id: a, wait: poll}\n", `wait "poll"`)
	bad("apiVersion: workflow.hivecommons.dev/v1alpha1\nkind: TaskWorkflow\nmetadata: {name: x}\nspec:\n  max_active_runs: 999\n  steps:\n    - {id: a, agent: a1, prompt: p}\n", "max_active_runs")
	bad(head+"    - {id: a, agent: a1, prompt: p}\n    - {id: b, agent: a1, depends_on: [a], prompt: \"{{steps.a.nope}}\"}\n", "unknown reference")
}

func TestResumeReusesSucceededSteps(t *testing.T) {
	h := newHarness(t, pipelineYAML, "a1", "a2", "a3", "a4")
	r := h.start("pipe", map[string]string{"connector": "mq"})
	h.tickN(2)
	_ = h.report(r, "install", true, "ace-12.0.9")
	h.tickN(2)
	_ = h.report(r, "flows", false, "boom")
	h.tickN(3)
	_ = h.report(r, "report", true, "sent")
	h.tickN(2)
	if got := h.run("pipe", r.ID); got.Status != RunFailed {
		t.Fatalf("source run status = %s", got.Status)
	}
	kicksBefore := h.rt.kicks("a1")

	res, err := h.eng.Resume("pipe", r.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if res.ResumedFrom != r.ID || res.Trigger.Kind != TriggerResume || res.Params["connector"] != "mq" {
		t.Fatalf("resumed run not linked: %+v", res)
	}
	inst := res.Step("install")
	if inst.Status != StepSucceeded || !inst.Reused || inst.Result != "ace-12.0.9" || len(inst.Attempts) != 0 {
		t.Fatalf("install not reused: %+v", inst)
	}
	for _, id := range []string{"flows", "playwright", "report"} {
		if s := res.Step(id); s.Status != StepPending || s.Reused || len(s.Attempts) != 0 {
			t.Fatalf("%s should start fresh: %+v", id, s)
		}
	}
	h.tickN(2)
	flows := h.wantStep(res, "flows", StepRunning)
	if p := h.rt.lastPrompt(flows.Attempts[0].Agent); !strings.Contains(p, "flows from ace-12.0.9") {
		t.Fatalf("reused result not substituted:\n%s", p)
	}
	if h.rt.kicks("a1") != kicksBefore {
		t.Fatal("install ran again")
	}
	if got := h.run("pipe", r.ID); got.Status != RunFailed || got.ResumedFrom != "" {
		t.Fatalf("source run was modified: %+v", got)
	}
}

func TestResumeRefusals(t *testing.T) {
	h := newHarness(t, pipelineYAML, "a1", "a2", "a3", "a4")
	r := h.start("pipe", nil)
	if _, err := h.eng.Resume("pipe", r.ID, "owner"); !errors.Is(err, ErrNotResumable) {
		t.Fatalf("active run: err = %v", err)
	}
	if err := h.eng.Cancel("pipe", r.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	def, _ := h.store.Definition("pipe")
	def.Revision++
	if err := h.store.SaveDefinition(def); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.Resume("pipe", r.ID, "owner"); !errors.Is(err, ErrSpecChanged) {
		t.Fatalf("changed spec: err = %v", err)
	}
	if _, err := h.eng.Resume("pipe", "nope", "owner"); err == nil {
		t.Fatal("unknown run resumed")
	}
}

const callbackYAML = `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: cb}
spec:
  steps:
    - {id: trigger, agent: a1, prompt: "start build {{run.id}}"}
    - {id: build, wait: callback, timeout: 2h, depends_on: [trigger]}
    - {id: verify, agent: a1, depends_on: [build], prompt: "build said {{steps.build.result}}"}
`

func TestCallbackStepCompletesAndReplays(t *testing.T) {
	h := newHarness(t, callbackYAML, "a1")
	r := h.start("cb", nil)
	h.tickN(2)
	_ = h.report(r, "trigger", true, "queued")
	h.tickN(2)
	h.wantStep(r, "build", StepRunning)
	if h.rt.kicks("a1") != 1 {
		t.Fatal("a callback step must not kick an agent")
	}
	if _, err := h.eng.CompleteWait("cb", r.ID, "trigger", true, "x", "tok"); !errors.Is(err, ErrStepNotWaiting) {
		t.Fatalf("agent step completed by callback: %v", err)
	}
	if replayed, err := h.eng.CompleteWait("cb", r.ID, "build", true, "SUCCESS #42", "tok"); err != nil || replayed {
		t.Fatalf("complete: replayed=%v err=%v", replayed, err)
	}
	if replayed, err := h.eng.CompleteWait("cb", r.ID, "build", true, "SUCCESS #42", "tok"); err != nil || !replayed {
		t.Fatalf("replay: replayed=%v err=%v", replayed, err)
	}
	if _, err := h.eng.CompleteWait("cb", r.ID, "build", false, "late", "tok"); !errors.Is(err, ErrStepNotWaiting) {
		t.Fatalf("conflicting repeat: %v", err)
	}
	h.tickN(2)
	v := h.wantStep(r, "verify", StepRunning)
	if p := h.rt.lastPrompt(v.Attempts[0].Agent); !strings.Contains(p, "build said SUCCESS #42") {
		t.Fatalf("callback result not passed on:\n%s", p)
	}
}

func TestCallbackStepFailureAndTimeout(t *testing.T) {
	h := newHarness(t, callbackYAML, "a1")
	r := h.start("cb", nil)
	h.tickN(2)
	_ = h.report(r, "trigger", true, "queued")
	h.tickN(2)
	if _, err := h.eng.CompleteWait("cb", r.ID, "build", false, "FAILURE", "tok"); err != nil {
		t.Fatal(err)
	}
	h.tickN(2)
	h.wantStep(r, "build", StepFailed)
	h.wantStep(r, "verify", StepSkipped)

	r2 := h.start("cb", nil)
	h.tickN(2)
	_ = h.report(r2, "trigger", true, "queued")
	h.tickN(2)
	h.wantStep(r2, "build", StepRunning)
	h.clock.advance(2*time.Hour + time.Minute)
	h.tickN(2)
	if s := h.wantStep(r2, "build", StepFailed); s.Reason != ReasonTimeout {
		t.Fatalf("reason = %s, want timeout", s.Reason)
	}
	if got := h.run("cb", r2.ID); got.Status != RunFailed {
		t.Fatalf("run status = %s", got.Status)
	}
}
