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

func TestCheckSchemaRefusals(t *testing.T) {
	bad := []map[string]any{
		{"pattern": "x"},
		{"type": "thing"},
		{"type": 5},
		{"properties": "x"},
		{"properties": map[string]any{"a": "x"}},
		{"properties": map[string]any{"a": map[string]any{"type": "nope"}}},
		{"required": "a"},
		{"required": []any{1}},
		{"items": "x"},
		{"items": map[string]any{"type": "nope"}},
		{"enum": []any{}},
		{"minimum": "1"},
		{"maximum": "1"},
		{"additionalProperties": "no"},
	}
	for i, s := range bad {
		if checkSchema(s, 0) == "" {
			t.Errorf("case %d accepted: %v", i, s)
		}
	}
	deep := map[string]any{"type": "object"}
	for i := 0; i < MaxSchemaDepth+2; i++ {
		deep = map[string]any{"items": deep}
	}
	if checkSchema(deep, 0) == "" {
		t.Error("a schema nested past MaxSchemaDepth was accepted")
	}
	ok := map[string]any{"type": "object", "required": []any{"a"}, "additionalProperties": false,
		"properties": map[string]any{"a": map[string]any{"type": "array", "items": map[string]any{"type": "number", "minimum": 0.0, "maximum": 9.0}}}}
	if why := checkSchema(ok, 0); why != "" {
		t.Errorf("good schema refused: %s", why)
	}
}

func TestValidateResultKeywords(t *testing.T) {
	schema := map[string]any{
		"type": "object", "required": []any{"n"}, "additionalProperties": false,
		"properties": map[string]any{
			"n":    map[string]any{"type": "number", "minimum": 1.0, "maximum": 5.0},
			"kind": map[string]any{"enum": []any{"a", "b"}},
			"list": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
			"flag": map[string]any{"type": "boolean"},
			"none": map[string]any{"type": "null"},
		},
	}
	good := []string{`{"n":2.5}`, `{"n":1,"kind":"a","list":[1,2],"flag":true,"none":null}`}
	for _, r := range good {
		if err := ValidateResult(schema, r); err != nil {
			t.Errorf("%s refused: %v", r, err)
		}
	}
	bad := []string{`{"n":0}`, `{"n":6}`, `{"n":2,"kind":"c"}`, `{"n":2,"list":[1.5]}`, `{"n":2,"list":["x"]}`,
		`{"n":2,"extra":1}`, `{"n":2,"flag":"yes"}`, `{"n":2,"none":1}`, `[1]`, `{"n":2} trailing`, ``}
	for _, r := range bad {
		if err := ValidateResult(schema, r); err == nil {
			t.Errorf("%q accepted", r)
		}
	}
	if err := ValidateResult(schema, strings.Repeat("x", MaxResultBytes+1)); err == nil {
		t.Error("an oversized result was accepted")
	}
	if err := ValidateResult(nil, "anything"); err != nil {
		t.Errorf("no schema must accept any string: %v", err)
	}
	if err := ValidateResult(map[string]any{"type": "number"}, "3.0"); err != nil {
		t.Errorf("3.0 is a number: %v", err)
	}
	if err := ValidateResult(map[string]any{"type": "integer"}, "3.0"); err != nil {
		t.Errorf("3.0 is an integer value: %v", err)
	}
	if err := ValidateResult(map[string]any{"type": "integer"}, "3.5"); err == nil {
		t.Error("3.5 is not an integer")
	}
	if err := ValidateResult(map[string]any{"type": "string"}, "5"); err == nil {
		t.Error("a number is not a string")
	}
}

func TestResultFieldAccess(t *testing.T) {
	res := `{"s":"text","n":12,"b":true,"z":null,"o":{"k":1},"a":[10,{"x":"y"}]}`
	want := map[string]string{"s": "text", "n": "12", "b": "true", "o": `{"k":1}`, "a.0": "10", "a.1.x": "y", "a.1": `{"x":"y"}`}
	for path, w := range want {
		got, err := resultField(res, strings.Split(path, "."))
		if err != nil || got != w {
			t.Errorf("%s = %q, %v; want %q", path, got, err, w)
		}
	}
	for _, path := range []string{"z", "missing", "a.9", "a.x", "s.deeper", "o.k.deeper"} {
		if _, err := resultField(res, strings.Split(path, ".")); err == nil {
			t.Errorf("%s accepted", path)
		}
	}
	if _, err := resultField(`{"a":1} {"b":2}`, []string{"a"}); err == nil {
		t.Error("two JSON values accepted")
	}
}

func TestCompleteWaitHonorsResultSchema(t *testing.T) {
	doc := `apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata:
  name: cb
spec:
  steps:
    - id: wait
      wait: callback
      timeout: 10m
      result_schema: { type: object, required: [url] }
`
	h := newHarness(t, doc)
	r := h.start("cb", nil)
	h.tickN(2)
	if _, err := h.eng.CompleteWait("cb", r.ID, "wait", true, "not json", "token:t"); !errors.Is(err, ErrResultInvalid) {
		t.Fatalf("err = %v, want ErrResultInvalid", err)
	}
	h.wantStep(r, "wait", StepRunning)
	if _, err := h.eng.CompleteWait("cb", r.ID, "wait", true, `{"url":"https://x"}`, "token:t"); err != nil {
		t.Fatal(err)
	}
	h.wantStep(r, "wait", StepSucceeded)
}

func TestParamConstraintLimits(t *testing.T) {
	enum := make([]string, MaxParamEnum+1)
	for i := range enum {
		enum[i] = strings.Repeat("v", i+1)
	}
	for _, p := range []Param{
		{Name: "a", Enum: enum},
		{Name: "b", Enum: []string{"x", "x"}},
		{Name: "c", Pattern: strings.Repeat("a", MaxParamPatternLen+1)},
		{Name: "d", Pattern: "("},
	} {
		w := mustParse(t, protocolYAML)
		w.Spec.Params = []Param{p}
		w.Spec.Steps[0].Prompt = "x"
		w.Spec.Steps[1].Prompt = "x"
		if !HasErrors(Validate(w, Env{AgentExists: func(string) bool { return true }})) {
			t.Errorf("param %s accepted", p.Name)
		}
	}
	if err := (Param{Name: "d", Pattern: "("}).checkConstraints("x"); err == nil {
		t.Error("an invalid pattern must refuse the value")
	}
}
