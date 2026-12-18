package taskworkflow

import (
	"strings"
	"testing"
	"time"
)

func specDoc(spec string) string {
	return "apiVersion: workflow.hivecommons.dev/v1alpha1\nkind: TaskWorkflow\nmetadata: {name: t}\nspec:\n" + spec
}

func TestValidateSpecLevelErrors(t *testing.T) {
	cases := []struct {
		name, spec, code string
	}{
		{"concurrency", "  concurrency: 99\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeLimit},
		{"negative concurrency", "  concurrency: -1\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeLimit},
		{"bad run timeout", "  timeout: forever\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeBadDuration},
		{"long run timeout", "  timeout: 200h\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeLimit},
		{"no steps", "  steps: []\n", CodeInvalid},
		{"empty pool", "  pools: {bob: []}\n  steps: [{id: a, pool: bob, prompt: x}]\n", CodeEmptyPool},
		{"bad pool name", "  pools: {Bob_1: [scanner]}\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeBadName},
		{"dup pool member", "  pools: {bob: [bob-1, bob-1]}\n  steps: [{id: a, pool: bob, prompt: x}]\n", CodeDuplicatePoolItem},
		{"unknown pool member", "  pools: {bob: [ghost]}\n  steps: [{id: a, pool: bob, prompt: x}]\n", CodeUnknownAgent},
		{"dup param", "  params: [{name: p}, {name: p}]\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeDuplicateParam},
		{"bad param", "  params: [{name: '1p'}]\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeBadField},
		{"bad backoff", "  steps: [{id: a, agent: scanner, prompt: x, retry: {backoff: soon}}]\n", CodeBadDuration},
		{"long backoff", "  steps: [{id: a, agent: scanner, prompt: x, retry: {max_backoff: 48h}}]\n", CodeLimit},
		{"bad factor", "  steps: [{id: a, agent: scanner, prompt: x, retry: {factor: 0.5}}]\n", CodeLimit},
		{"dup dep", "  steps: [{id: a, agent: scanner, prompt: x}, {id: b, agent: scanner, prompt: x, depends_on: [a, a]}]\n", CodeBadField},
		{"schedule undeclared param", "  schedule: {cron: '0 2 * * *', tz: UTC, params: {nope: x}}\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeBadSchedule},
		{"schedule no cron no tz", "  schedule: {cron: '', tz: ''}\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeBadSchedule},
		{"notify creds", "  notify: {url: 'https://u:p@example.com/h'}\n  steps: [{id: a, agent: scanner, prompt: x}]\n", CodeBadNotify},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			diags := Validate(mustParse(t, specDoc(tc.spec)), bobEnv())
			if !hasCode(diags, tc.code) {
				t.Fatalf("want %s, got %v", tc.code, codes(diags))
			}
		})
	}
}

func TestValidateDocumentLevelErrors(t *testing.T) {
	w := mustParse(t, "apiVersion: v1\nkind: Pipeline\nmetadata: {name: t, description: '"+strings.Repeat("d", MaxDescriptionLen+1)+"'}\nspec:\n  steps: [{id: a, agent: scanner, prompt: x}]\n")
	diags := Validate(w, bobEnv())
	if !hasCode(diags, CodeInvalid) || !hasCode(diags, CodeLimit) {
		t.Fatalf("got %v", codes(diags))
	}
	if d := Validate(nil, Env{}); !hasCode(d, CodeInvalid) {
		t.Fatal("nil workflow must be invalid")
	}
}

func TestValidatePoolAndDepLimits(t *testing.T) {
	var members, deps, steps []string
	for i := 0; i <= MaxPoolMembers; i++ {
		members = append(members, "m"+itoa(i))
	}
	for i := 0; i <= MaxDependsOn; i++ {
		deps = append(deps, "s"+itoa(i))
		steps = append(steps, "{id: s"+itoa(i)+", agent: scanner, prompt: x}")
	}
	steps = append(steps, "{id: last, agent: scanner, prompt: x, depends_on: ["+strings.Join(deps, ", ")+"]}")
	doc := specDoc("  pools: {big: [" + strings.Join(members, ", ") + "]}\n  steps: [" + strings.Join(steps, ", ") + "]\n")
	diags := Validate(mustParse(t, doc), Env{})
	n := 0
	for _, d := range diags {
		if d.Code == CodeLimit {
			n++
		}
	}
	if n < 3 { // pool size, depends_on count, step count
		t.Fatalf("want pool, depends_on and step limits, got %v", codes(diags))
	}
}

func TestTopoOrderRejectsCyclesAndUnknown(t *testing.T) {
	cyc := mustParse(t, specDoc("  steps: [{id: a, agent: x, prompt: p, depends_on: [b]}, {id: b, agent: x, prompt: p, depends_on: [a]}]\n"))
	if _, ok := cyc.TopoOrder(); ok {
		t.Fatal("cycle accepted")
	}
	unk := mustParse(t, specDoc("  steps: [{id: a, agent: x, prompt: p, depends_on: [z]}]\n"))
	if _, ok := unk.TopoOrder(); ok {
		t.Fatal("unknown dependency accepted")
	}
	if got := cyc.Ancestors("a"); !got["b"] || got["a"] {
		t.Fatalf("Ancestors with a cycle = %v", got)
	}
}

func TestSpecHelpers(t *testing.T) {
	w := mustParse(t, regressionYAML)
	if w.Candidates(nil) != nil || w.Step("nope") != nil {
		t.Fatal("nil helpers")
	}
	if got := w.Candidates(&Step{Agent: "solo"}); len(got) != 1 || got[0] != "solo" {
		t.Fatalf("Candidates(agent) = %v", got)
	}
	if (Spec{Timeout: "2h"}).RunTimeout() != 2*time.Hour || (Spec{Concurrency: 2}).EffectiveConcurrency() != 2 {
		t.Fatal("spec helpers")
	}
	if !(Step{Approval: ApprovalRequired}).NeedsApproval() || (Step{OnFailure: OnFailureContinue}).EffectiveOnFailure() != OnFailureContinue {
		t.Fatal("step helpers")
	}
	if (Step{Retry: &Retry{MaxAttempts: 4}}).MaxAttempts() != 4 {
		t.Fatal("MaxAttempts")
	}
	if got := (Step{Retry: &Retry{Backoff: "1m", Factor: 3}}).BackoffBefore(3); got != 3*time.Minute {
		t.Fatalf("factor backoff = %s", got)
	}
	if got := (Step{Retry: &Retry{Backoff: "20m", Factor: 10}}).BackoffBefore(5); got != DefaultMaxBackoff {
		t.Fatalf("capped backoff = %s", got)
	}
}

func TestParseNonStringKeysAndErrors(t *testing.T) {
	// A YAML mapping with a non-string key still converts; the unknown key
	// is then refused by the strict decoder.
	if _, err := Parse([]byte("apiVersion: workflow.hivecommons.dev/v1alpha1\nkind: TaskWorkflow\nmetadata: {name: t, labels: {1: x}}\nspec: {steps: []}\n")); err != nil {
		t.Fatalf("numeric label key: %v", err)
	}
	if _, err := Parse([]byte("a: [")); err == nil {
		t.Fatal("broken YAML parsed")
	}
	if _, err := Parse([]byte("metadata: {name: [1, 2]}")); err == nil {
		t.Fatal("wrong type parsed")
	}
}

func TestFramingMentionsEveryReportForm(t *testing.T) {
	f := Framing("w", "r-1", "s", 2, 3)
	for _, want := range []string{"attempt 2 of 3", "--status succeeded", "--status failed", "--result-file"} {
		if !strings.Contains(f, want) {
			t.Errorf("framing lacks %q", want)
		}
	}
	if _, err := StepPrompt(&TaskWorkflow{}, &Step{ID: "s", Prompt: "{{params.x}}"}, RenderContext{}); err == nil {
		t.Fatal("render error not returned")
	}
}
