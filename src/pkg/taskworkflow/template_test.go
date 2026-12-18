package taskworkflow

import (
	"strings"
	"testing"
)

func TestRenderSubstitutes(t *testing.T) {
	ctx := RenderContext{
		Workflow: "regression", RunID: "r-1", StepID: "gen-tests", Attempt: 2,
		Params:  map[string]string{"build": "1.4.2"},
		Results: map[string]string{"deploy": "https://staging.example.com"},
	}
	got, err := Render("b={{params.build}} url={{ steps.deploy.result }} {{run.id}}/{{step.id}}#{{step.attempt}} in {{workflow.name}}", ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := "b=1.4.2 url=https://staging.example.com r-1/gen-tests#2 in regression"
	if got != want {
		t.Fatalf("Render = %q, want %q", got, want)
	}
}

func TestRenderValuesAreNotReexpanded(t *testing.T) {
	got, err := Render("{{params.x}}", RenderContext{Params: map[string]string{"x": "{{params.y}}"}})
	if err != nil || got != "{{params.y}}" {
		t.Fatalf("a value must be inserted verbatim, got %q, %v", got, err)
	}
}

func TestRenderMissingValuesFail(t *testing.T) {
	for _, p := range []string{"{{params.nope}}", "{{steps.deploy.result}}", "{{whatever}}"} {
		if _, err := Render(p, RenderContext{}); err == nil {
			t.Errorf("Render(%q) must fail", p)
		}
	}
}

func TestStepPromptFramingAndLimit(t *testing.T) {
	w := &TaskWorkflow{Metadata: Metadata{Name: "regression"}}
	st := &Step{ID: "deploy", Prompt: "Deploy {{params.build}}", Retry: &Retry{MaxAttempts: 3}}
	text, err := StepPrompt(w, st, RenderContext{RunID: "r-9", Attempt: 1, Params: map[string]string{"build": "b1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"run r-9, step deploy, attempt 1 of 3",
		"hive-step-done --run r-9 --step deploy --attempt 1 --status succeeded",
		"--status failed",
		"Deploy b1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("prompt missing %q:\n%s", want, text)
		}
	}
	big := &Step{ID: "x", Prompt: "{{params.p}}"}
	_, err = StepPrompt(w, big, RenderContext{RunID: "r", Attempt: 1, Params: map[string]string{"p": strings.Repeat("z", MaxKickPromptLen)}})
	if err == nil || !strings.Contains(err.Error(), "kick limit") {
		t.Fatalf("over-limit prompt must fail with the kick limit, got %v", err)
	}
}

func TestTemplateRefsClassifies(t *testing.T) {
	refs, bad := templateRefs("{{params.a}} {{steps.b.result}} {{run.id}} {{steps.c.output}} {{params.}}")
	if len(refs) != 3 || len(bad) != 2 {
		t.Fatalf("refs=%+v bad=%v", refs, bad)
	}
}
