package taskworkflow

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// regressionYAML is the design's worked example (a regression-pipeline use
// case on a Bob pool).
const regressionYAML = `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata:
  name: regression
spec:
  params:
    - { name: build, required: true }
    - { name: env, default: staging }
  pools:
    bob: [bob-1, bob-2, bob-3]
  concurrency: 3
  schedule: { cron: "0 2 * * *", tz: UTC, params: { build: nightly } }
  steps:
    - id: deploy
      pool: bob
      prompt: Deploy build {{params.build}} to {{params.env}}.
      retry: { max_attempts: 3, backoff: 2m }
      timeout: 30m
    - id: gen-tests
      pool: bob
      depends_on: [deploy]
      prompt: Generate test cases for {{steps.deploy.result}}.
    - id: test-a
      pool: bob
      depends_on: [gen-tests]
      prompt: Run suite A from {{steps.gen-tests.result}} against {{steps.deploy.result}}.
      on_failure: continue
    - id: test-b
      pool: bob
      depends_on: [gen-tests]
      prompt: Run suite B from {{steps.gen-tests.result}}.
      on_failure: continue
    - id: test-c
      pool: bob
      depends_on: [gen-tests]
      prompt: Run suite C from {{steps.gen-tests.result}}.
      on_failure: continue
    - id: report
      pool: bob
      depends_on: [test-a, test-b, test-c]
      prompt: "Report for {{params.build}}: {{steps.test-a.result}} {{steps.test-b.result}} {{steps.test-c.result}}"
`

func bobEnv() Env {
	known := map[string]bool{"bob-1": true, "bob-2": true, "bob-3": true, "scanner": true}
	return Env{AgentExists: func(n string) bool { return known[n] }}
}

func mustParse(t *testing.T, s string) *TaskWorkflow {
	t.Helper()
	w, err := Parse([]byte(s))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return w
}

func codes(diags []workflowmodel.Diagnostic) []string {
	var out []string
	for _, d := range diags {
		out = append(out, d.Code)
	}
	return out
}

func hasCode(diags []workflowmodel.Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func TestWorkedExampleValidates(t *testing.T) {
	w := mustParse(t, regressionYAML)
	diags := Validate(w, bobEnv())
	if len(diags) != 0 {
		t.Fatalf("worked example has diagnostics: %+v", diags)
	}
	order, ok := w.TopoOrder()
	if !ok {
		t.Fatal("TopoOrder failed on an acyclic workflow")
	}
	want := "deploy gen-tests test-a test-b test-c report"
	if got := strings.Join(order, " "); got != want {
		t.Fatalf("TopoOrder = %q, want %q", got, want)
	}
	if got := w.Candidates(w.Step("deploy")); strings.Join(got, ",") != "bob-1,bob-2,bob-3" {
		t.Fatalf("Candidates = %v", got)
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	_, err := Parse([]byte(`apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: x}
spec:
  steps:
    - id: a
      agent: scanner
      prompt: hi
      dependsOn: [b]
`))
	if err == nil || !strings.Contains(err.Error(), "dependsOn") {
		t.Fatalf("want unknown-field error naming dependsOn, got %v", err)
	}
}

func TestParseJSON(t *testing.T) {
	w := mustParse(t, `{"apiVersion":"workflow.hivecommons.dev/v1alpha1","kind":"TaskWorkflow","metadata":{"name":"j"},"spec":{"steps":[{"id":"a","agent":"scanner","prompt":"go"}]}}`)
	if diags := Validate(w, bobEnv()); HasErrors(diags) {
		t.Fatalf("unexpected errors: %+v", diags)
	}
}

func TestParseEmpty(t *testing.T) {
	if _, err := Parse([]byte("  \n")); err == nil {
		t.Fatal("empty document must not parse")
	}
}

func TestParamDisplayName(t *testing.T) {
	doc := func(label string) string {
		return strings.Replace(base("    - {id: a, agent: scanner, prompt: 'go {{params.p}}'}\n"),
			"{name: p}", "{name: p, display_name: '"+label+"'}", 1)
	}
	// The limit counts characters, not bytes.
	longest := strings.Repeat("é", MaxNameLen)
	w := mustParse(t, doc(longest))
	if got := w.Spec.Params[0].DisplayName; got != longest {
		t.Fatalf("DisplayName = %q, want %q", got, longest)
	}
	if diags := Validate(w, bobEnv()); len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	if diags := Validate(mustParse(t, doc(longest+"x")), bobEnv()); !hasCode(diags, CodeLimit) {
		t.Fatalf("want limit diagnostic for long display_name, got %v", codes(diags))
	}
}

func TestParamGroup(t *testing.T) {
	doc := func(group string) string {
		return strings.Replace(base("    - {id: a, agent: scanner, prompt: 'go {{params.p}}'}\n"),
			"{name: p}", "{name: p, group: '"+group+"'}", 1)
	}
	// The section name round-trips through Parse and stays within the same
	// length limit as display_name.
	name := "Install old image"
	w := mustParse(t, doc(name))
	if got := w.Spec.Params[0].Group; got != name {
		t.Fatalf("Group = %q, want %q", got, name)
	}
	if diags := Validate(w, bobEnv()); len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	longest := strings.Repeat("é", MaxNameLen)
	if diags := Validate(mustParse(t, doc(longest+"x")), bobEnv()); !hasCode(diags, CodeLimit) {
		t.Fatalf("want limit diagnostic for long group, got %v", codes(diags))
	}
}

func base(steps string) string {
	return "apiVersion: workflow.hivecommons.dev/v1alpha1\nkind: TaskWorkflow\nmetadata: {name: t}\nspec:\n  params: [{name: p}]\n  pools: {bob: [bob-1, bob-2]}\n  steps:\n" + steps
}

func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name  string
		steps string
		code  string
	}{
		{"cycle", "    - {id: a, agent: scanner, prompt: x, depends_on: [b]}\n    - {id: b, agent: scanner, prompt: x, depends_on: [a]}\n", CodeCycle},
		{"self loop", "    - {id: a, agent: scanner, prompt: x, depends_on: [a]}\n", CodeCycle},
		{"long cycle", "    - {id: a, agent: scanner, prompt: x, depends_on: [c]}\n    - {id: b, agent: scanner, prompt: x, depends_on: [a]}\n    - {id: c, agent: scanner, prompt: x, depends_on: [b]}\n", CodeCycle},
		{"unknown dep", "    - {id: a, agent: scanner, prompt: x, depends_on: [nope]}\n", CodeUnknownDep},
		{"duplicate", "    - {id: a, agent: scanner, prompt: x}\n    - {id: a, agent: scanner, prompt: y}\n", CodeDuplicateStep},
		{"no agent", "    - {id: a, prompt: x}\n", CodeNoAgent},
		{"both agent and pool", "    - {id: a, agent: scanner, pool: bob, prompt: x}\n", CodeNoAgent},
		{"unknown agent", "    - {id: a, agent: ghost, prompt: x}\n", CodeUnknownAgent},
		{"unknown pool", "    - {id: a, pool: nope, prompt: x}\n", CodeUnknownPool},
		{"bad template", "    - {id: a, agent: scanner, prompt: '{{env.HOME}}'}\n", CodeBadTemplate},
		{"undeclared param", "    - {id: a, agent: scanner, prompt: '{{params.q}}'}\n", CodeBadTemplate},
		{"non-ancestor result", "    - {id: a, agent: scanner, prompt: x}\n    - {id: b, agent: scanner, prompt: '{{steps.a.result}}'}\n", CodeBadTemplate},
		{"bad timeout", "    - {id: a, agent: scanner, prompt: x, timeout: soon}\n", CodeBadDuration},
		{"timeout too long", "    - {id: a, agent: scanner, prompt: x, timeout: 48h}\n", CodeLimit},
		{"too many attempts", "    - {id: a, agent: scanner, prompt: x, retry: {max_attempts: 11}}\n", CodeLimit},
		{"bad on_failure", "    - {id: a, agent: scanner, prompt: x, on_failure: ignore}\n", CodeBadField},
		{"bad approval", "    - {id: a, agent: scanner, prompt: x, approval: maybe}\n", CodeBadField},
		{"bad id", "    - {id: A_1, agent: scanner, prompt: x}\n", CodeBadName},
		{"empty prompt", "    - {id: a, agent: scanner, prompt: ' '}\n", CodeInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := mustParse(t, base(tc.steps))
			diags := Validate(w, bobEnv())
			if !hasCode(diags, tc.code) {
				t.Fatalf("want %s, got %v", tc.code, codes(diags))
			}
			if !HasErrors(diags) {
				t.Fatal("HasErrors false")
			}
		})
	}
}

func TestValidateTransitiveAncestorResultIsAllowed(t *testing.T) {
	w := mustParse(t, base("    - {id: a, agent: scanner, prompt: x}\n    - {id: b, agent: scanner, prompt: x, depends_on: [a]}\n    - {id: c, agent: scanner, prompt: '{{steps.a.result}} {{run.id}} {{step.attempt}}', depends_on: [b]}\n"))
	if diags := Validate(w, bobEnv()); HasErrors(diags) {
		t.Fatalf("unexpected errors: %+v", diags)
	}
}

func TestValidateLimits(t *testing.T) {
	var b strings.Builder
	for i := 0; i <= MaxSteps; i++ {
		b.WriteString("    - {id: s" + itoa(i) + ", agent: scanner, prompt: x}\n")
	}
	w := mustParse(t, base(b.String()))
	if diags := Validate(w, bobEnv()); !hasCode(diags, CodeLimit) {
		t.Fatalf("want limit diagnostic for %d steps, got %v", MaxSteps+1, codes(diags))
	}
	long := mustParse(t, base("    - {id: a, agent: scanner, prompt: '"+strings.Repeat("y", MaxPromptLen+1)+"'}\n"))
	if diags := Validate(long, bobEnv()); !hasCode(diags, CodeLimit) {
		t.Fatalf("want limit diagnostic for long prompt, got %v", codes(diags))
	}
}

func itoa(i int) string {
	const digits = "0123456789"
	if i < 10 {
		return digits[i : i+1]
	}
	return itoa(i/10) + digits[i%10:i%10+1]
}

func TestValidateScheduleAndNotify(t *testing.T) {
	doc := `apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: s}
spec:
  params: [{name: build, required: true}]
  schedule: {cron: "not a cron", tz: Mars/Olympus}
  notify: {url: "ftp://user:pw@example.com", events: [weekly]}
  steps:
    - {id: a, agent: scanner, prompt: "{{params.build}}"}
`
	diags := Validate(mustParse(t, doc), bobEnv())
	for _, want := range []string{CodeBadSchedule, CodeMissingParam, CodeBadNotify} {
		if !hasCode(diags, want) {
			t.Errorf("want %s, got %v", want, codes(diags))
		}
	}
}

func TestValidateWarningsDoNotBlock(t *testing.T) {
	env := bobEnv()
	env.AgentHasCadence = func(string) bool { return true }
	env.AgentSandboxed = func(n string) bool { return n == "scanner" }
	w := mustParse(t, base("    - {id: a, agent: scanner, prompt: x}\n"))
	diags := Validate(w, env)
	if HasErrors(diags) {
		t.Fatalf("warnings only expected, got %+v", diags)
	}
	if !hasCode(diags, CodeAgentHasCadence) || !hasCode(diags, CodeSandboxAgent) {
		t.Fatalf("want cadence and sandbox warnings, got %v", codes(diags))
	}
}

func TestValidateNilEnvSkipsAgentChecks(t *testing.T) {
	w := mustParse(t, base("    - {id: a, agent: anyone, prompt: x}\n"))
	if diags := Validate(w, Env{}); HasErrors(diags) {
		t.Fatalf("draft validation without a hive must not check agents: %+v", diags)
	}
}

func TestValidateErrorsSortFirst(t *testing.T) {
	env := bobEnv()
	env.AgentHasCadence = func(string) bool { return true }
	w := mustParse(t, base("    - {id: a, agent: scanner, prompt: x}\n    - {id: b, agent: ghost, prompt: x}\n"))
	diags := Validate(w, env)
	if len(diags) < 2 || diags[0].Severity != workflowmodel.DiagError {
		t.Fatalf("errors must sort first: %+v", diags)
	}
}

func TestResolveParams(t *testing.T) {
	s := Spec{Params: []Param{{Name: "build", Required: true}, {Name: "env", Default: "staging"}}}
	got, err := s.ResolveParams(map[string]string{"build": "1.2"})
	if err != nil || got["build"] != "1.2" || got["env"] != "staging" {
		t.Fatalf("ResolveParams = %v, %v", got, err)
	}
	if _, err := s.ResolveParams(nil); err == nil {
		t.Fatal("missing required param must fail")
	}
	if _, err := s.ResolveParams(map[string]string{"build": "x", "extra": "y"}); err == nil {
		t.Fatal("unknown param must fail")
	}
	// Values come from run-trigger token holders and land in prompts:
	// bounded, and no control or format characters beyond newline and tab.
	if _, err := s.ResolveParams(map[string]string{"build": strings.Repeat("x", MaxParamValueLen+1)}); err == nil {
		t.Fatal("oversized param value must fail")
	}
	for _, bad := range []string{"a\x00b", "a\x1bb", "a\x7fb", "a\u202eb", "\xff"} {
		if _, err := s.ResolveParams(map[string]string{"build": bad}); err == nil {
			t.Fatalf("param value %q must fail", bad)
		}
	}
	if got, err := s.ResolveParams(map[string]string{"build": "line 1\n\tline 2 \u00e9"}); err != nil || got["build"] == "" {
		t.Fatalf("newline, tab and non-ASCII text must pass: %v", err)
	}
}

func TestBackoffBefore(t *testing.T) {
	st := Step{Retry: &Retry{MaxAttempts: 5, Backoff: "2m", MaxBackoff: "5m"}}
	want := []time.Duration{2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := st.BackoffBefore(i + 2); got != w {
			t.Errorf("BackoffBefore(%d) = %s, want %s", i+2, got, w)
		}
	}
	if got := (Step{}).BackoffBefore(2); got != DefaultBackoff {
		t.Errorf("default backoff = %s", got)
	}
	if got := (Step{Retry: &Retry{Backoff: "0s"}}).BackoffBefore(3); got != 0 {
		t.Errorf("zero backoff = %s", got)
	}
}

func TestStepDefaults(t *testing.T) {
	st := Step{}
	if st.MaxAttempts() != 1 || st.EffectiveOnFailure() != OnFailureStop || st.NeedsApproval() {
		t.Fatalf("defaults wrong: %d %s %v", st.MaxAttempts(), st.EffectiveOnFailure(), st.NeedsApproval())
	}
	if st.StepTimeout(time.Hour) != time.Hour {
		t.Fatal("default timeout not used")
	}
	if (Step{Timeout: "5m"}).StepTimeout(time.Hour) != 5*time.Minute {
		t.Fatal("step timeout ignored")
	}
	if (Spec{}).EffectiveConcurrency() != DefaultConcurrency || (Spec{}).RunTimeout() != 0 {
		t.Fatal("spec defaults wrong")
	}
}

func TestReservedNames(t *testing.T) {
	for _, n := range []string{"hooks", "validate", "settings", "import"} {
		w := mustParse(t, strings.Replace(base("    - {id: a, agent: scanner, prompt: x}\n"), "name: t}", "name: "+n+"}", 1))
		if !hasCode(Validate(w, bobEnv()), CodeBadName) {
			t.Errorf("%s must be reserved", n)
		}
		if err := OpenStore(t.TempDir()).SaveDefinition(&Definition{Name: n, Workflow: *w}); err == nil {
			t.Errorf("store saved reserved name %s", n)
		}
	}
}
