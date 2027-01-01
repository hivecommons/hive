package taskworkflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/crux/logscrub"
)

func readImportFixture(t *testing.T, name, as string) ImportFileInput {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "import", name))
	if err != nil {
		t.Fatal(err)
	}
	return ImportFileInput{Path: as, Data: b}
}

func importOne(t *testing.T, f ImportFileInput, opts ImportOptions) (*ImportResult, ImportedDraft) {
	t.Helper()
	res, err := Import([]ImportFileInput{f}, opts)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(res.Drafts) != 1 {
		t.Fatalf("drafts = %d, want 1 (findings %+v)", len(res.Drafts), res.Findings)
	}
	return res, res.Drafts[0]
}

func hasFinding(fs []ImportFinding, code, step string) *ImportFinding {
	for i := range fs {
		if fs[i].Code == code && (step == "" || fs[i].Step == step) {
			return &fs[i]
		}
	}
	return nil
}

func stepIDs(w *TaskWorkflow) []string {
	var out []string
	for _, s := range w.Spec.Steps {
		out = append(out, s.ID)
	}
	return out
}

// assertDraftOnly checks the invariants every imported draft holds: no
// agent, no pool, no prompt, so validation fails until an owner completes
// it; and the YAML round-trips through Parse.
func assertDraftOnly(t *testing.T, d ImportedDraft) {
	t.Helper()
	for _, s := range d.Workflow.Spec.Steps {
		if s.Agent != "" || s.Pool != "" || s.Prompt != "" || s.Approval != "" {
			t.Errorf("step %s carries agent %q pool %q prompt %q; a draft must leave them empty", s.ID, s.Agent, s.Pool, s.Prompt)
		}
	}
	if d.Workflow.Spec.Schedule != nil || d.Workflow.Spec.Notify != nil {
		t.Error("a draft must carry no schedule and no notify target")
	}
	diags := Validate(d.Workflow, Env{})
	if !HasErrors(diags) {
		t.Error("an imported draft must not validate before an owner assigns agents and prompts")
	}
	b, err := json.Marshal(d.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		t.Fatal(err)
	}
	y, err := yaml.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(y)
	if err != nil {
		t.Fatalf("draft does not round-trip through Parse: %v\n%s", err, y)
	}
	if !reflect.DeepEqual(stepIDs(back), stepIDs(d.Workflow)) {
		t.Fatalf("round-trip steps = %v, want %v", stepIDs(back), stepIDs(d.Workflow))
	}
}

// assertNothingCarried checks that no command, URL or secret value in the
// source reaches the draft or the report.
func assertNothingCarried(t *testing.T, res *ImportResult, forbidden ...string) {
	t.Helper()
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range forbidden {
		if strings.Contains(string(b), s) {
			t.Errorf("import output carries %q from the source file", s)
		}
	}
}

func TestImportGitHubActionsMapsTheDAG(t *testing.T) {
	res, d := importOne(t, readImportFixture(t, "gha-ci.yml", ".github/workflows/ci.yml"), ImportOptions{})
	w := d.Workflow
	if got, want := stepIDs(w), []string{"lint", "test", "build-image", "deploy", "notify"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
	if got := w.Step("build-image").DependsOn; !reflect.DeepEqual(got, []string{"lint", "test"}) {
		t.Errorf("build-image depends_on = %v", got)
	}
	if got := w.Step("deploy").DependsOn; !reflect.DeepEqual(got, []string{"build-image"}) {
		t.Errorf("deploy depends_on = %v (needs a renamed job must follow the rename)", got)
	}
	if got := w.Step("lint").Timeout; got != "10m0s" {
		t.Errorf("lint timeout = %q, want timeout-minutes mapped", got)
	}
	if d.StepSources["build-image"] != "build_image" {
		t.Errorf("step_sources = %v", d.StepSources)
	}
	if w.Metadata.Name != "ci" || !strings.Contains(w.Metadata.Description, "Draft") {
		t.Errorf("metadata = %+v", w.Metadata)
	}
	if d.Source.System != ImportSystemGitHubActions || d.Source.PipelineID != "gha-github-workflows-ci" {
		t.Errorf("source = %+v", d.Source)
	}
	if hasFinding(d.Findings, ImportCodeIDRenamed, "build-image") == nil {
		t.Error("a renamed job id must be reported")
	}
	assertDraftOnly(t, d)
	assertNothingCarried(t, res, "go test", "docker build", "curl", "evil.example", "golangci", "ghp_", "AKIAABCDEFGHIJKLMNOP")
}

func TestImportGitHubActionsReportsUnsupported(t *testing.T) {
	_, d := importOne(t, readImportFixture(t, "gha-ci.yml", ".github/workflows/ci.yml"), ImportOptions{})
	for _, c := range []struct{ code, step string }{
		{ImportCodeMatrix, "test"},
		{ImportCodeServices, "test"},
		{ImportCodeIfCondition, "build-image"},
		{ImportCodeResults, "build-image"},
		{ImportCodeEnvironment, "deploy"},
		{ImportCodeReusableWorkflow, "deploy"},
		{ImportCodeContinueOnError, "notify"},
		{ImportCodeContainer, "notify"},
		{ImportCodeStepCommands, "lint"},
		{ImportCodeTriggers, ""},
		{ImportCodeConcurrency, ""},
	} {
		f := hasFinding(d.Findings, c.code, c.step)
		if f == nil {
			t.Errorf("missing finding %s on %q", c.code, c.step)
			continue
		}
		if f.Severity == "" || f.Detail == "" || f.Path != ".github/workflows/ci.yml" {
			t.Errorf("finding %s is not explicit: %+v", c.code, f)
		}
	}
	if f := hasFinding(d.Findings, ImportCodeTriggers, ""); f == nil || !strings.Contains(f.Detail, "0 3 * * 1") {
		t.Errorf("the schedule must be reported, not carried: %+v", f)
	}
}

func TestImportGitHubActionsSecretsBecomePlaceholders(t *testing.T) {
	_, d := importOne(t, readImportFixture(t, "gha-ci.yml", ".github/workflows/ci.yml"), ImportOptions{})
	want := map[string]string{
		"CODECOV_TOKEN":     "test",
		"GHCR_TOKEN":        "build-image",
		"REGISTRY_PASSWORD": "",
	}
	for name, step := range want {
		found := false
		for _, f := range d.Findings {
			if f.Code == ImportCodeSecretReference && f.Step == step && f.Placeholder == "<secret:"+name+">" && f.Severity == ImportUnsupported {
				found = true
			}
		}
		if !found {
			t.Errorf("secret %s on %q is not reported with a placeholder", name, step)
		}
	}
	if f := hasFinding(d.Findings, ImportCodeSecretReference, "deploy"); f == nil || !strings.Contains(f.Detail, "inherit") {
		t.Errorf("secrets: inherit must be reported: %+v", f)
	}

	params := map[string]Param{}
	for _, p := range d.Workflow.Spec.Params {
		params[p.Name] = p
	}
	if p := params["go-version"]; p.Default != "1.23" || p.Required {
		t.Errorf("go-version = %+v", p)
	}
	if p := params["log_level"]; p.Default != "info" {
		t.Errorf("log_level = %+v", p)
	}
	if hasFinding(d.Findings, ImportCodeParamType, "") == nil {
		t.Error("a choice input must be reported as lossy")
	}
	for _, name := range []string{"deploy_token", "region_hint"} {
		p, ok := params[name]
		if !ok || p.Default != "" || !p.Required {
			t.Errorf("%s = %+v; a credential-looking default must be dropped and the param required", name, p)
		}
		found := false
		for _, f := range d.Findings {
			if f.Code == ImportCodeSecretDefault && f.Source == name && f.Placeholder == "<secret:"+name+">" {
				found = true
			}
		}
		if !found {
			t.Errorf("dropped default of %s is not reported", name)
		}
	}
}

func TestImportTektonMapsTheDAG(t *testing.T) {
	res, d := importOne(t, readImportFixture(t, "tekton-docker-build.yaml", ".tekton/docker-build.yaml"), ImportOptions{Name: "nightly-build"})
	w := d.Workflow
	if w.Metadata.Name != "nightly-build" {
		t.Errorf("name = %q, want the requested name", w.Metadata.Name)
	}
	if got, want := stepIDs(w), []string{"init", "clone-repository", "build-container", "scan", "show-summary"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
	deps := map[string][]string{
		"clone-repository": {"init"},
		"build-container":  {"clone-repository"},
		"scan":             {"build-container"},
		"show-summary":     {"init", "clone-repository", "build-container", "scan"},
	}
	for id, want := range deps {
		if got := w.Step(id).DependsOn; !reflect.DeepEqual(got, want) {
			t.Errorf("%s depends_on = %v, want %v", id, got, want)
		}
	}
	clone := w.Step("clone-repository")
	if clone.Retry == nil || clone.Retry.MaxAttempts != 3 || clone.Timeout != "30m0s" {
		t.Errorf("clone retry/timeout = %+v %q, want retries 2 as 3 attempts and 30m", clone.Retry, clone.Timeout)
	}
	if got := w.Step("build-container").Timeout; got != MaxStepTimeout.String() {
		t.Errorf("build-container timeout = %q, want capped at %s", got, MaxStepTimeout)
	}
	for _, s := range w.Spec.Steps {
		if s.OnFailure != "" {
			t.Errorf("step %s on_failure = %q; finally must not rewrite upstream failure policy", s.ID, s.OnFailure)
		}
	}
	assertDraftOnly(t, d)
	assertNothingCarried(t, res, "buildah bud", "rm -rf", "hunter2", "s3cr3t-value", "quay.io/buildah")
}

func TestImportTektonReportsUnsupported(t *testing.T) {
	res, d := importOne(t, readImportFixture(t, "tekton-docker-build.yaml", ".tekton/docker-build.yaml"), ImportOptions{})
	for _, c := range []struct{ code, step, severity string }{
		{ImportCodeRemoteTask, "init", ImportInfo},
		{ImportCodeWhenExpression, "clone-repository", ImportUnsupported},
		{ImportCodeWorkspaces, "clone-repository", ImportUnsupported},
		{ImportCodeResults, "build-container", ImportUnsupported},
		{ImportCodeTimeout, "build-container", ImportLossy},
		{ImportCodeMatrix, "scan", ImportUnsupported},
		{ImportCodeOnError, "scan", ImportUnsupported},
		{ImportCodeFinallyNotGuaranteed, "show-summary", ImportLossy},
		{ImportCodeResults, "", ImportUnsupported},
		{ImportCodeWorkspaces, "", ImportUnsupported},
	} {
		f := hasFinding(d.Findings, c.code, c.step)
		if f == nil {
			t.Errorf("missing finding %s on %q", c.code, c.step)
			continue
		}
		if c.step != "" && f.Severity != c.severity {
			t.Errorf("finding %s on %s severity = %s, want %s", c.code, c.step, f.Severity, c.severity)
		}
	}
	if f := hasFinding(d.Findings, ImportCodeSecretReference, "build-container"); f == nil || f.Placeholder != "<secret:registry-credentials>" {
		t.Errorf("secretKeyRef must become a placeholder: %+v", f)
	}
	if hasFinding(res.Findings, ImportCodeSecretResource, "") == nil {
		t.Error("a Secret document must be reported as skipped")
	}
	params := map[string]Param{}
	for _, p := range d.Workflow.Spec.Params {
		params[p.Name] = p
	}
	if !params["git-url"].Required || params["revision"].Required {
		t.Errorf("params = %+v; a param without a default is required", params)
	}
	if p := params["registry-token"]; p.Default != "" || !p.Required {
		t.Errorf("registry-token = %+v; a credential default must be dropped", p)
	}
	if hasFinding(d.Findings, ImportCodeParamType, "") == nil {
		t.Error("an array param must be reported")
	}
}

func TestImportLimits(t *testing.T) {
	small := ImportFileInput{Path: ".github/workflows/a.yml", Data: []byte("on: push\njobs: {a: {runs-on: x, steps: [{run: x}]}}\n")}
	many := make([]ImportFileInput, MaxImportFiles+1)
	for i := range many {
		many[i] = small
		many[i].Path = fmt.Sprintf(".github/workflows/w%d.yml", i)
	}
	if _, err := Import(many, ImportOptions{}); !errors.Is(err, ErrImportTooLarge) {
		t.Errorf("too many files: err = %v", err)
	}
	big := ImportFileInput{Path: ".github/workflows/big.yml", Data: make([]byte, MaxImportFileBytes+1)}
	if _, err := Import([]ImportFileInput{big}, ImportOptions{}); !errors.Is(err, ErrImportTooLarge) {
		t.Errorf("file too large: err = %v", err)
	}
	var total []ImportFileInput
	for i := 0; i*MaxImportFileBytes <= MaxImportTotalBytes; i++ {
		total = append(total, ImportFileInput{Path: fmt.Sprintf(".github/workflows/t%d.yml", i), Data: make([]byte, MaxImportFileBytes)})
	}
	if _, err := Import(total, ImportOptions{}); !errors.Is(err, ErrImportTooLarge) {
		t.Errorf("total too large: err = %v", err)
	}
	if _, err := Import(nil, ImportOptions{}); err == nil {
		t.Error("no files must be an error")
	}
	if _, err := Import([]ImportFileInput{small}, ImportOptions{System: "jenkins"}); err == nil {
		t.Error("an unknown system must be an error")
	}

	var b strings.Builder
	b.WriteString("on: push\njobs:\n")
	for i := 0; i <= MaxSteps; i++ {
		fmt.Fprintf(&b, "  j%d: {runs-on: x, steps: [{run: x}]}\n", i)
	}
	res, err := Import([]ImportFileInput{{Path: ".github/workflows/huge.yml", Data: []byte(b.String())}}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Drafts) != 0 || hasFinding(res.Findings, ImportCodeTooManySteps, "") == nil {
		t.Errorf("a pipeline over %d steps must give no draft and a finding: %+v", MaxSteps, res)
	}
}

func TestImportUnrecognisedAndBroken(t *testing.T) {
	res, err := Import([]ImportFileInput{
		{Path: "README.md", Data: []byte("# hello")},
		{Path: ".github/workflows/bad.yml", Data: []byte("on: [push\njobs: {")},
		{Path: "values.yaml", Data: []byte("replicas: 3\n")},
	}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Drafts) != 0 {
		t.Fatalf("drafts = %+v", res.Drafts)
	}
	if hasFinding(res.Findings, ImportCodeUnrecognised, "") == nil || hasFinding(res.Findings, ImportCodeParse, "") == nil {
		t.Errorf("findings = %+v", res.Findings)
	}
}

func TestImportNamesAndFilter(t *testing.T) {
	gha := readImportFixture(t, "gha-ci.yml", ".github/workflows/ci.yml")
	tkn := readImportFixture(t, "tekton-docker-build.yaml", ".tekton/docker-build.yaml")
	res, err := Import([]ImportFileInput{tkn, gha}, ImportOptions{Name: "Imported"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Drafts) != 2 {
		t.Fatalf("drafts = %d", len(res.Drafts))
	}
	seen := map[string]bool{}
	for _, d := range res.Drafts {
		n := d.Workflow.Metadata.Name
		if !idRe.MatchString(n) || seen[n] || !strings.HasPrefix(n, "imported-") {
			t.Errorf("draft name %q is not a valid unique prefixed name", n)
		}
		seen[n] = true
	}
	res, err = Import([]ImportFileInput{tkn, gha}, ImportOptions{Pipeline: "docker-build"})
	if err != nil || len(res.Drafts) != 1 || res.Drafts[0].Source.System != ImportSystemTekton {
		t.Fatalf("pipeline filter: %v %+v", err, res)
	}
	// A pipeline named like a route segment gets a usable name.
	hooks := ImportFileInput{Path: ".github/workflows/hooks.yml", Data: []byte("name: hooks\non: push\njobs: {a: {runs-on: x, steps: [{run: x}]}}\n")}
	res, err = Import([]ImportFileInput{hooks}, ImportOptions{})
	if err != nil || len(res.Drafts) != 1 || ReservedName(res.Drafts[0].Workflow.Metadata.Name) || !idRe.MatchString(res.Drafts[0].Workflow.Metadata.Name) {
		t.Fatalf("reserved name: %v %+v", err, res)
	}
	// A forced system parses a file outside .github/workflows.
	moved := gha
	moved.Path = "ci/pipeline.yml"
	res, err = Import([]ImportFileInput{moved}, ImportOptions{System: ImportSystemGitHubActions})
	if err != nil || len(res.Drafts) != 1 {
		t.Fatalf("forced system: %v %+v", err, res)
	}
}

func TestImportHelpers(t *testing.T) {
	used := map[string]bool{}
	long := strings.Repeat("a", 80)
	first := uniqueID(sanitizeID(long), used)
	second := uniqueID(sanitizeID(long), used)
	if len(first) > MaxNameLen || len(second) > MaxNameLen || first == second || !idRe.MatchString(second) {
		t.Errorf("uniqueID = %q, %q", first, second)
	}
	if got := sanitizeID("Build_Image!!"); got != "build-image" {
		t.Errorf("sanitizeID = %q", got)
	}
	if got := sanitizeParamName("9 lives.v2"); !paramNameRe.MatchString(got) {
		t.Errorf("sanitizeParamName = %q", got)
	}
	for _, c := range []struct {
		name, value string
		want        bool
	}{
		{"api_key", "x", true},
		{"region", "us-east-1", false},
		{"region", "-----BEGIN RSA PRIVATE KEY-----", true},
		{"build", "github_pat_ABCDEFGHIJKLMNOPQRSTUVWX", true},
		{"build", "glp" + "at-" + strings.Repeat("a", 20), true},
		{"build", "glp" + "at-xxx", false},
		{"build", "glp" + "at-not-a-name", false},
		{"build", "nightly", false},
	} {
		if got := looksSecret(c.name, c.value); got != c.want {
			t.Errorf("looksSecret(%q, %q) = %v", c.name, c.value, got)
		}
	}
	if got := clip("héllo", 2); got != "h..." {
		t.Errorf("clip = %q", got)
	}
	if n, ok := intOf("3"); !ok || n != 3 {
		t.Error("intOf string")
	}
	if _, ok := intOf(1.5); ok {
		t.Error("intOf fraction")
	}
}

func TestSecretValueResCoveredByLogscrub(t *testing.T) {
	// One runtime-assembled credential sample per secretValueRes entry so any
	// new shape added to the importer must also be scrubbed by logscrub.
	samples := []string{
		"gh" + "p_" + strings.Repeat("a", 20),
		"github_" + "pat_" + strings.Repeat("a", 20),
		"AKIA" + strings.Repeat("A", 16),
		"xox" + "b-1234567890-abcdef",
		"sk-" + strings.Repeat("a", 20),
		"glp" + "at-" + strings.Repeat("a", 20),
		"-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----",
		"eyJ" + strings.Repeat("a", 20) + "." + strings.Repeat("b", 20) + "." + strings.Repeat("c", 20),
	}
	if len(samples) != len(secretValueRes) {
		t.Fatalf("samples (%d) != secretValueRes (%d); update this test when adding a credential shape", len(samples), len(secretValueRes))
	}
	for i, sample := range samples {
		if !secretValueRes[i].MatchString(sample) {
			t.Fatalf("sample %d (%q) does not match secretValueRes[%d] (%s)", i, sample, i, secretValueRes[i])
		}
		if !looksSecret("param", sample) {
			t.Fatalf("looksSecret(\"param\", %q) = false, want true", sample)
		}
		if got := logscrub.ScrubString(sample); !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("logscrub.ScrubString(%q) = %q, want [REDACTED] (every importer secret shape must be scrubbed by logscrub)", sample, got)
		}
	}
}

func TestImportReviewHardening(t *testing.T) {
	// Duplicate keys: no draft, rather than a draft missing its findings.
	dup := "on: push\njobs:\n  a: {runs-on: x, steps: [{run: x}], env: {K: '${{ secrets.HIDDEN }}'}}\n  a: {runs-on: y}\n"
	res, err := Import([]ImportFileInput{{Path: ".github/workflows/dup.yml", Data: []byte(dup)}}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Drafts) != 0 || (hasFinding(res.Findings, ImportCodeIncomplete, "") == nil && hasFinding(res.Findings, ImportCodeParse, "") == nil) {
		t.Fatalf("duplicate keys: %+v", res)
	}

	// Path length is limited.
	if _, err := Import([]ImportFileInput{{Path: strings.Repeat("p", MaxImportPathLen+1) + ".yml", Data: []byte("on: push")}}, ImportOptions{}); !errors.Is(err, ErrImportTooLarge) {
		t.Fatalf("long path: %v", err)
	}

	// Secrets in a bare if:, a long default, a duplicate param after
	// renaming, and an absurd timeout.
	gha := `name: x
on:
  workflow_dispatch:
    inputs:
      a.b: {default: one}
      a_b: {default: two}
      notes: {default: "` + strings.Repeat("n", maxImportDefaultLen+1) + `"}
      ssh_key: {default: abc}
jobs:
  deploy:
    if: secrets.DEPLOY_KEY != ''
    timeout-minutes: 9223372036854775807
    runs-on: x
    steps: [{run: x}]
`
	_, d := importOne(t, ImportFileInput{Path: ".github/workflows/x.yml", Data: []byte(gha)}, ImportOptions{})
	if f := hasFinding(d.Findings, ImportCodeSecretReference, "deploy"); f == nil || f.Placeholder != "<secret:DEPLOY_KEY>" {
		t.Errorf("a secret in a bare if: must be reported: %+v", d.Findings)
	}
	if hasFinding(d.Findings, ImportCodeParamDefault, "") == nil {
		t.Error("a long default must be reported")
	}
	params := map[string]Param{}
	for _, p := range d.Workflow.Spec.Params {
		params[p.Name] = p
	}
	if params["notes"].Default != "" || !params["notes"].Required || params["ssh_key"].Default != "" {
		t.Errorf("params = %+v", params)
	}
	renamed := 0
	for _, f := range d.Findings {
		if f.Code == ImportCodeParamRenamed && f.Severity == ImportUnsupported {
			renamed++
		}
	}
	if renamed != 1 {
		t.Errorf("a param dropped after renaming must be reported once: %+v", d.Findings)
	}
	if got := d.Workflow.Step("deploy").Timeout; got != MaxStepTimeout.String() {
		t.Errorf("huge timeout-minutes = %q, want capped", got)
	}

	// Tekton: Pipelines-as-Code triggers, a secret workspace binding and
	// run params on the PipelineRun, a git resolver URL with credentials,
	// and retries that would overflow.
	tkn := `apiVersion: tekton.dev/v1
kind: Pipeline
metadata: {name: build}
spec:
  tasks:
    - name: fetch
      retries: 9223372036854775807
      taskRef:
        resolver: git
        params:
          - {name: url, value: "https://user:hunter2@git.example/tasks.git"}
          - {name: pathInRepo, value: task.yaml}
---
apiVersion: tekton.dev/v1
kind: PipelineRun
metadata:
  name: build-on-push
  annotations:
    pipelinesascode.tekton.dev/on-event: "[push]"
spec:
  pipelineRef: {name: build}
  params:
    - {name: revision, value: main}
  workspaces:
    - name: git-auth
      secret: {secretName: pac-git-basic-auth}
`
	res, d = importOne(t, ImportFileInput{Path: ".tekton/build.yaml", Data: []byte(tkn)}, ImportOptions{})
	if hasFinding(d.Findings, ImportCodeTriggers, "") == nil {
		t.Error("Tekton triggers must be reported")
	}
	found := false
	for _, f := range d.Findings {
		if f.Code == ImportCodeSecretReference && f.Placeholder == "<secret:pac-git-basic-auth>" {
			found = true
		}
	}
	if !found {
		t.Errorf("a PipelineRun secret workspace must be reported: %+v", d.Findings)
	}
	if hasFinding(d.Findings, ImportCodeRunParams, "") == nil {
		t.Error("PipelineRun params must be reported")
	}
	if st := d.Workflow.Step("fetch"); st.Retry == nil || st.Retry.MaxAttempts != MaxAttemptsLimit {
		t.Errorf("huge retries = %+v, want capped", st.Retry)
	}
	assertNothingCarried(t, res, "hunter2")
}
