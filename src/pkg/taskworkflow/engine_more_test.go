package taskworkflow

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDispatchTimeoutRequeuesThenFails(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.rt.undeliver["a1"] = true
	for i := 0; i < maxDeliveryFailures; i++ {
		h.clock.advance(deliveryCooldown + time.Second)
		h.tickN(2)
	}
	s := h.step(r, "s")
	if s.DeliveryFailures < maxDeliveryFailures || len(s.Attempts) == 0 || s.Attempts[0].Reason != ReasonDeliveryFailed {
		t.Fatalf("failures=%d attempts=%+v", s.DeliveryFailures, s.Attempts)
	}
}

func TestDispatchNeverSettlesTimesOut(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.tickN(1)
	// The delivery never shows up: no LastKick, no error.
	v := h.rt.views["a1"]
	v.LastKick = time.Time{}
	h.rt.views["a1"] = v
	h.clock.advance(dispatchTimeout + time.Second)
	h.tickN(1)
	if s := h.step(r, "s"); s.DeliveryFailures != 1 || len(s.Attempts) != 0 {
		t.Fatalf("undelivered dispatch: %+v", s)
	}
}

func TestAgentUnavailableAndPreempted(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	h.tickN(2)
	v := h.rt.views["a1"]
	v.Available = false
	h.rt.views["a1"] = v
	h.tickN(1)
	h.clock.advance(time.Minute)
	h.tickN(1)
	s := h.step(r, "s")
	if s.Attempts[0].Reason != ReasonAgentUnavailable {
		t.Fatalf("reason = %s", s.Attempts[0].Reason)
	}

	h2 := newHarness(t, singleYAML, "a1")
	r2 := h2.start("one", nil)
	h2.tickN(2)
	v = h2.rt.views["a1"]
	v.LastKick = h2.clock.now().Add(time.Second)
	h2.rt.views["a1"] = v
	h2.clock.advance(2 * time.Second)
	h2.tickN(1)
	h2.clock.advance(time.Minute)
	h2.tickN(1)
	if s := h2.step(r2, "s"); s.Attempts[0].Reason != ReasonPreempted {
		t.Fatalf("reason = %s", s.Attempts[0].Reason)
	}
}

func TestPromptTooLongFailsWithoutKick(t *testing.T) {
	doc := `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: big}
spec:
  params: [{name: p}]
  steps:
    - {id: s, agent: a1, prompt: "{{params.p}}{{params.p}}{{params.p}}", retry: {max_attempts: 3}}
`
	h := newHarness(t, doc, "a1")
	// One param value is capped (MaxParamValueLen); three uses of it still
	// overflow the kick limit once rendered.
	r := h.start("big", map[string]string{"p": strings.Repeat("z", MaxParamValueLen)})
	h.tickN(2)
	s := h.step(r, "s")
	if s.Status != StepFailed || len(s.Attempts) != 1 || s.Attempts[0].Reason != ReasonPromptTooLong || h.rt.kicks("a1") != 0 {
		t.Fatalf("step %+v kicks=%d", s, h.rt.kicks("a1"))
	}
	if got := h.run("big", r.ID).Status; got != RunFailed {
		t.Fatalf("run = %s", got)
	}
}

func TestOwnerActionErrors(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	r := h.start("one", nil)
	if err := h.eng.Approve("one", r.ID, "s", "o"); !errors.Is(err, ErrNotAwaiting) {
		t.Fatalf("approve non-held: %v", err)
	}
	if err := h.eng.Approve("one", "r-20000101-000000-00000000", "s", "o"); !errors.Is(err, ErrRunEnded) {
		t.Fatalf("approve unknown run: %v", err)
	}
	if err := h.eng.Cancel("one", "r-20000101-000000-00000000", "o"); !errors.Is(err, ErrRunUnknown) {
		t.Fatalf("cancel unknown run: %v", err)
	}
	if _, err := h.eng.Snapshot("one", "r-20000101-000000-00000000"); !errors.Is(err, ErrRunUnknown) {
		t.Fatalf("snapshot unknown run: %v", err)
	}
	if !h.eng.ActiveRun("one") || h.eng.ActiveRun("other") {
		t.Fatal("ActiveRun")
	}
}

func TestFinishedRunsArePruned(t *testing.T) {
	h := newHarness(t, singleYAML, "a1")
	h.eng.settings = func() Settings {
		return Settings{MaxConcurrentSteps: 8, DefaultStepTimeout: time.Hour, ReportGrace: 30 * time.Second, RetentionRuns: 1, RetentionDays: 30}
	}
	for i := 0; i < 3; i++ {
		r := h.start("one", nil)
		h.tickN(2)
		if err := h.report(r, "s", true, "ok"); err != nil {
			t.Fatal(err)
		}
		h.tickN(1)
	}
	runs, err := h.store.Runs("one")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs kept = %d, %v", len(runs), err)
	}
}

func TestEngineDefaults(t *testing.T) {
	e := &Engine{settings: func() Settings { return Settings{} }}
	c := e.cfg()
	if c.MaxConcurrentSteps != DefaultConcurrency || c.DefaultStepTimeout != time.Hour || c.ReportGrace != 30*time.Second {
		t.Fatalf("defaults %+v", c)
	}
	if !(AgentView{Known: true, Available: true}).Idle() || (AgentView{Known: true, Available: true, DispatchPending: true}).Idle() {
		t.Fatal("Idle")
	}
	if !RunCancelled.Terminal() || RunPaused.Terminal() || !StepSkipped.Terminal() || StepQueued.Terminal() {
		t.Fatal("terminal states")
	}
	if s, trunc := truncateResult("short"); s != "short" || trunc {
		t.Fatal("truncate short")
	}
}

func TestStopDuringDispatchDoesNotKickQueuedSteps(t *testing.T) {
	for _, failure := range []string{"kick", "render"} {
		t.Run(failure, func(t *testing.T) {
			doc := `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: stopping}
spec:
  params: [{name: p}]
  steps:
    - {id: first, agent: a1, prompt: "{{params.p}}{{params.p}}{{params.p}}"}
    - {id: second, agent: a2, prompt: "must not run"}
`
			h := newHarness(t, doc, "a1", "a2")
			params := map[string]string{"p": "ok"}
			if failure == "kick" {
				h.rt.kickErr["a1"] = errors.New("unavailable")
			} else {
				params["p"] = strings.Repeat("x", MaxParamValueLen)
			}
			events := map[string][]StepStatus{}
			h.eng.OnStepFinished = func(_ Run, s StepRun) { events[s.ID] = append(events[s.ID], s.Status) }
			r := h.start("stopping", params)
			h.tickN(1)
			h.wantStep(r, "first", StepFailed)
			if h.rt.kicks("a2") != 0 {
				t.Fatal("queued step dispatched after the run started stopping")
			}
			h.tickN(2)
			h.wantStep(r, "second", StepSkipped)
			for id, status := range map[string]StepStatus{"first": StepFailed, "second": StepSkipped} {
				if got := events[id]; len(got) != 1 || got[0] != status {
					t.Errorf("step %s notifications = %v, want [%s]", id, got, status)
				}
			}
		})
	}
}

func TestTerminalStepNotificationsOnCancelAndRunTimeout(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		name := "cancel"
		doc := parallelYAML
		if timeout {
			name = "timeout"
			doc = strings.Replace(doc, "spec:\n", "spec:\n  timeout: 1h\n", 1)
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, doc, "a1", "a2", "a3")
			events := map[string][]StepStatus{}
			h.eng.OnStepFinished = func(_ Run, s StepRun) { events[s.ID] = append(events[s.ID], s.Status) }
			r := h.start("par", nil)
			h.tickN(2)
			if !timeout {
				if err := h.report(r, "a", true, "done"); err != nil {
					t.Fatal(err)
				}
			}
			if timeout {
				h.clock.advance(2 * time.Hour)
				h.tickN(1)
			} else if err := h.eng.Cancel("par", r.ID, "owner"); err != nil {
				t.Fatal(err)
			}
			h.tickN(2)
			for _, s := range h.run("par", r.ID).Steps {
				if got := events[s.ID]; len(got) != 1 || got[0] != s.Status {
					t.Errorf("step %s notifications = %v, want [%s]", s.ID, got, s.Status)
				}
			}
		})
	}
}

func TestRetryInterruptedByStopEmitsFinishedOnce(t *testing.T) {
	doc := `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: retry-stop}
spec:
  steps:
    - {id: retry, agent: a1, prompt: "retry", retry: {max_attempts: 2, backoff: 1m}}
    - {id: stop, agent: a2, prompt: "stop"}
    - {id: dependent, agent: a3, prompt: "later", depends_on: [retry]}
`
	h := newHarness(t, doc, "a1", "a2", "a3")
	events := map[string][]StepStatus{}
	h.eng.OnStepFinished = func(_ Run, s StepRun) { events[s.ID] = append(events[s.ID], s.Status) }
	r := h.start("retry-stop", nil)
	h.tickN(2)
	if err := h.report(r, "retry", false, "retry me"); err != nil {
		t.Fatal(err)
	}
	h.wantStep(r, "retry", StepRetryWait)
	if err := h.report(r, "stop", false, "stop now"); err != nil {
		t.Fatal(err)
	}
	h.tickN(2)
	for id, status := range map[string]StepStatus{"retry": StepFailed, "stop": StepFailed, "dependent": StepSkipped} {
		if got := events[id]; len(got) != 1 || got[0] != status {
			t.Errorf("step %s notifications = %v, want [%s]", id, got, status)
		}
	}
}

func TestFailedDependencyEmitsSkippedNotification(t *testing.T) {
	doc := strings.Replace(parallelYAML, `id: a, agent: a1`, `id: a, on_failure: continue, agent: a1`, 1)
	h := newHarness(t, doc, "a1", "a2", "a3")
	events := map[string][]StepStatus{}
	h.eng.OnStepFinished = func(_ Run, s StepRun) { events[s.ID] = append(events[s.ID], s.Status) }
	r := h.start("par", nil)
	h.tickN(2)
	if err := h.report(r, "a", false, "failed"); err != nil {
		t.Fatal(err)
	}
	h.tickN(2)
	h.wantStep(r, "c", StepSkipped)
	if got := events["c"]; len(got) != 1 || got[0] != StepSkipped {
		t.Fatalf("skipped dependency notifications = %v", got)
	}
}
