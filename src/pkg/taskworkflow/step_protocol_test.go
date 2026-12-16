package taskworkflow

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const protocolYAML = `apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata:
  name: proto
spec:
  params:
    - { name: env, default: staging, enum: [staging, prod] }
    - { name: ticket, pattern: "^ACE-[0-9]+$" }
  steps:
    - id: build
      agent: a1
      prompt: Build for {{params.env}}.
      result_schema:
        type: object
        required: [image, tests]
        properties:
          image: { type: string }
          tests: { type: integer, minimum: 0 }
    - id: ship
      agent: a2
      depends_on: [build]
      prompt: "Ship {{steps.build.result.image}} after {{steps.build.result.tests}} tests, first {{steps.build.result.list.0}}."
`

func TestParamEnumAndPatternRefusedOnStart(t *testing.T) {
	h := newHarness(t, protocolYAML, "a1", "a2")
	cases := []struct {
		params map[string]string
		want   string
	}{
		{map[string]string{"env": "dev"}, `param "env" must be one of staging, prod`},
		{map[string]string{"ticket": "nope"}, `param "ticket" must match pattern`},
	}
	for _, c := range cases {
		_, err := h.eng.Start("proto", c.params, Trigger{Kind: TriggerManual})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("params %v: err = %v, want %q", c.params, err, c.want)
		}
	}
	if _, err := h.eng.Start("proto", map[string]string{"env": "prod", "ticket": "ACE-12"}, Trigger{Kind: TriggerManual}); err != nil {
		t.Fatalf("valid params refused: %v", err)
	}
}

func TestParamDefaultMustSatisfyConstraints(t *testing.T) {
	w := mustParse(t, strings.Replace(protocolYAML, "default: staging, enum: [staging, prod]", "default: dev, enum: [staging, prod]", 1))
	if !HasErrors(Validate(w, Env{AgentExists: func(string) bool { return true }})) {
		t.Fatal("a default outside the enum must be a validation error")
	}
	w = mustParse(t, strings.Replace(protocolYAML, "type: object\n", "type: object\n        bogus: 1\n", 1))
	if !HasErrors(Validate(w, Env{AgentExists: func(string) bool { return true }})) {
		t.Fatal("an unsupported schema keyword must be a validation error")
	}
}

func TestResultSchemaGatesStepDone(t *testing.T) {
	h := newHarness(t, protocolYAML, "a1", "a2")
	r := h.start("proto", nil)
	h.tickN(2)
	for _, bad := range []string{"plain text", `{"image":"x"}`, `{"image":"x","tests":-1}`, `{"image":1,"tests":2}`} {
		if err := h.report(r, "build", true, bad); !errors.Is(err, ErrResultInvalid) {
			t.Errorf("result %q: err = %v, want ErrResultInvalid", bad, err)
		}
	}
	h.wantStep(r, "build", StepRunning)
	// A failed report is never schema-checked.
	good := `{"image":"reg/x@sha256:1","tests":12,"list":["first","second"]}`
	if err := h.report(r, "build", true, good); err != nil {
		t.Fatalf("valid result refused: %v", err)
	}
	h.tickN(2)
	if p := h.rt.lastPrompt("a2"); !strings.Contains(p, "Ship reg/x@sha256:1 after 12 tests, first first.") {
		t.Fatalf("ship prompt did not read JSON fields:\n%s", p)
	}
}

func TestMissingJSONFieldFailsRender(t *testing.T) {
	_, err := Render("{{steps.a.result.nope}}", RenderContext{Results: map[string]string{"a": `{"x":1}`}})
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v", err)
	}
	if _, err := Render("{{steps.a.result.x}}", RenderContext{Results: map[string]string{"a": "plain"}}); err == nil {
		t.Fatal("a non-JSON result must not satisfy a field reference")
	}
	got, err := Render("{{steps.a.result}} {{steps.a.result.o}}", RenderContext{Results: map[string]string{"a": `{"o":{"k":[1]}}`}})
	if err != nil || got != `{"o":{"k":[1]}} {"k":[1]}` {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestStepProgress(t *testing.T) {
	h := newHarness(t, protocolYAML, "a1", "a2")
	r := h.start("proto", nil)
	h.tickN(2)
	pct := 40
	rep := ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1, Message: "compiling", Percent: &pct, LogURL: "https://ci.example/1"}
	if err := h.eng.ApplyProgress(rep); err != nil {
		t.Fatal(err)
	}
	p := h.step(r, "build").Attempts[0].Progress
	if p == nil || p.Message != "compiling" || p.Percent == nil || *p.Percent != 40 || p.LogURL != "https://ci.example/1" {
		t.Fatalf("progress = %+v", p)
	}
	if err := h.eng.ApplyProgress(ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1, Message: "again"}); !errors.Is(err, ErrProgressRateLimited) {
		t.Fatalf("a report inside the interval must be rate limited, got %v", err)
	}
	h.clock.advance(MinProgressInterval)
	if err := h.eng.ApplyProgress(ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1, Message: "linking"}); err != nil {
		t.Fatal(err)
	}
	p = h.step(r, "build").Attempts[0].Progress
	if p.Message != "linking" || p.Percent == nil || *p.Percent != 40 {
		t.Fatalf("an omitted field must keep its value: %+v", p)
	}
	if got := h.step(r, "build").Status; got != StepRunning {
		t.Fatalf("progress changed the step status to %s", got)
	}
}

func TestStepProgressRefusals(t *testing.T) {
	h := newHarness(t, protocolYAML, "a1", "a2")
	r := h.start("proto", nil)
	h.tickN(2)
	over := 101
	cases := []struct {
		name string
		rep  ProgressReport
		want error
	}{
		{"wrong agent", ProgressReport{Agent: "a2", RunID: r.ID, StepID: "build", Attempt: 1, Message: "x"}, ErrReportNoAttempt},
		{"wrong attempt", ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 2, Message: "x"}, ErrReportNoAttempt},
		{"step not started", ProgressReport{Agent: "a2", RunID: r.ID, StepID: "ship", Attempt: 1, Message: "x"}, ErrReportNoAttempt},
		{"empty", ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1}, ErrProgressInvalid},
		{"percent", ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1, Percent: &over}, ErrProgressInvalid},
		{"long message", ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1, Message: strings.Repeat("x", MaxProgressMessageBytes+1)}, ErrProgressInvalid},
		{"newline", ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1, Message: "a\nb"}, ErrProgressInvalid},
		{"url scheme", ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1, LogURL: "javascript:alert(1)"}, ErrProgressInvalid},
	}
	for _, c := range cases {
		if err := h.eng.ApplyProgress(c.rep); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	if err := h.report(r, "build", true, `{"image":"x","tests":1}`); err != nil {
		t.Fatal(err)
	}
	h.clock.advance(time.Minute)
	if err := h.eng.ApplyProgress(ProgressReport{Agent: "a1", RunID: r.ID, StepID: "build", Attempt: 1, Message: "late"}); !errors.Is(err, ErrReportNoAttempt) {
		t.Fatalf("progress after the attempt finished must be refused, got %v", err)
	}
}
