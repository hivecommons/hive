package openspec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/planengine"
)

// fixture returns a testdata/status-2.3.0 file's bytes. Every fixture is the
// pinned release's own output; see that directory's README.md for how each
// was captured.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "status-"+PinnedVersion, name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return raw
}

// scriptedExec answers each verb from the named fixture, recording the argv
// it was handed like the spektacular package's scripted stand-in.
type scriptedExec struct {
	statuses map[string]string
	calls    [][]string
}

func (s *scriptedExec) exec(_ context.Context, _ string, args []string) ([]byte, error) {
	s.calls = append(s.calls, args)
	verb := args[0]
	name := ""
	for i, a := range args {
		if a == flagChange || a == verbShow {
			if a == flagChange && i+1 < len(args) {
				name = args[i+1]
			} else if a == verbShow && i+1 < len(args) {
				name = args[i+1]
			}
		}
	}
	key := verb
	if name != "" && verb != verbList {
		key = verb + ":" + name
	}
	body, ok := s.statuses[key]
	if !ok {
		body, ok = s.statuses[verb]
	}
	if !ok {
		return nil, errors.New("openspec " + strings.Join(args, " ") + ": not scripted")
	}
	out := strings.ReplaceAll(body, "@change@", name)
	if strings.HasPrefix(out, "@fail@") {
		return []byte(strings.TrimPrefix(out, "@fail@")), errors.New("exit status 1")
	}
	return []byte(out), nil
}

func (s *scriptedExec) called(verb string) bool {
	for _, args := range s.calls {
		if len(args) > 0 && args[0] == verb {
			return true
		}
	}
	return false
}

func runnerWith(statuses map[string]string) (*Runner, *scriptedExec) {
	ex := &scriptedExec{statuses: statuses}
	return &Runner{Exec: ex.exec}, ex
}

func TestStatus_MapsArtifactsToDocumentStatus(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"status": string(fixture(t, "change-planning-complete.json")),
	})
	// Every artifact done: both stages observe final, and the completed
	// steps list the done artifact ids.
	for _, kind := range []string{KindSpec, KindPlan} {
		st, err := r.Status(context.Background(), ".", kind, "add-dark-mode")
		if err != nil {
			t.Fatalf("%s Status: %v", kind, err)
		}
		if !st.Final() || st.Name != "add-dark-mode" || st.JoinKey() != "add-dark-mode" {
			t.Fatalf("%s status = %+v, want final add-dark-mode", kind, st)
		}
		want := []string{"proposal", "specs", "design", "tasks"}
		if strings.Join(st.CompletedSteps, ",") != strings.Join(want, ",") {
			t.Fatalf("%s completed steps = %v, want %v", kind, st.CompletedSteps, want)
		}
	}
}

func TestStatus_PlanningInProgressIsDraftWithCurrentStep(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"status": string(fixture(t, "change-planning-in-progress.json")),
	})
	st, err := r.Status(context.Background(), ".", KindSpec, "add-dark-mode")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Final() {
		t.Fatalf("specs artifact should be draft while blocked: %+v", st)
	}
	if st.DocumentStatus != planengine.DocumentDraft || st.CurrentStep != "specs" {
		t.Fatalf("status = %+v, want draft with current step specs", st)
	}
	st, err = r.Status(context.Background(), ".", KindPlan, "add-dark-mode")
	if err != nil {
		t.Fatalf("Status plan: %v", err)
	}
	if st.Final() || st.CurrentStep != "tasks" {
		t.Fatalf("plan status = %+v, want draft with current step tasks", st)
	}
}

func TestStatus_MissingChangeIsNotFoundError(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"status": "@fail@" + string(fixture(t, "change-error-not-found.json")),
	})
	_, err := r.Status(context.Background(), ".", KindSpec, "nosuch")
	var nf *planengine.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
	if nf.Name != "nosuch" || !strings.Contains(nf.Message, "not found") {
		t.Fatalf("not found error = %+v", nf)
	}
}

func TestStatus_OutsideARootIsNotFoundError(t *testing.T) {
	// A fresh run has no initialized OpenSpec project yet; that is a missing
	// artifact the observer re-resolves, not a transport failure.
	r, _ := runnerWith(map[string]string{
		"status": "@fail@" + string(fixture(t, "no-openspec-root.json")),
	})
	_, err := r.Status(context.Background(), ".", KindSpec, "anything")
	var nf *planengine.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestStatus_UnknownArtifactStatusIsContractError(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"status": `{"changeName":"x","schemaName":"spec-driven","artifacts":[{"id":"specs","status":"weird"}]}`,
	})
	_, err := r.Status(context.Background(), ".", KindSpec, "x")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v, want ContractError", err)
	}
}

func TestStatus_SchemaWithoutMappedArtifactIsContractError(t *testing.T) {
	// A custom schema that does not define the mapped artifact id must not
	// silently rebind the lease to another document.
	r, _ := runnerWith(map[string]string{
		"status": `{"changeName":"x","schemaName":"custom","artifacts":[{"id":"brief","status":"done"}]}`,
	})
	_, err := r.Status(context.Background(), ".", KindSpec, "x")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) || !strings.Contains(ce.Reason, `"specs"`) {
		t.Fatalf("err = %v, want ContractError naming the missing specs artifact", err)
	}
}

func TestStatus_RejectsUnsupportedKind(t *testing.T) {
	r, _ := runnerWith(nil)
	if _, err := r.Status(context.Background(), ".", "implement", "x"); err == nil {
		t.Fatal("expected error for unsupported kind")
	}
}

func TestResolveArtifact_MatchesExactThenNewestSuffix(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"list": string(fixture(t, "list-changes.json")),
	})
	got, err := r.ResolveArtifact(context.Background(), ".", KindSpec, "add-dark-mode")
	if err != nil || got != "add-dark-mode" {
		t.Fatalf("ResolveArtifact = %q, %v", got, err)
	}
	suffixed := `{"changes":[{"name":"20261209-add-dark-mode","lastModified":"2026-12-09T20:00:00.000Z"},{"name":"add-dark-mode","lastModified":"2026-12-08T20:00:00.000Z"}]}`
	r, _ = runnerWith(map[string]string{"list": suffixed})
	got, err = r.ResolveArtifact(context.Background(), ".", KindSpec, "add-dark-mode")
	if err != nil || got != "20261209-add-dark-mode" {
		t.Fatalf("ResolveArtifact = %q, %v, want the newest -slug match", got, err)
	}
}

func TestResolveArtifact_NoMatchIsNotFoundError(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"list": string(fixture(t, "list-changes.json")),
	})
	_, err := r.ResolveArtifact(context.Background(), ".", KindSpec, "other-slug")
	var nf *planengine.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestResolveArtifact_OutsideARootIsNotFoundError(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"list": "@fail@" + string(fixture(t, "no-openspec-root.json")),
	})
	_, err := r.ResolveArtifact(context.Background(), ".", KindSpec, "x")
	var nf *planengine.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestExportPlan_ChainsApplyTasksInDocumentOrder(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"status":       string(fixture(t, "change-planning-complete.json")),
		"instructions": string(fixture(t, "apply-tasks.json")),
	})
	plan, err := r.ExportPlan(context.Background(), ".", "add-dark-mode")
	if err != nil {
		t.Fatalf("ExportPlan: %v", err)
	}
	if plan.Kind != KindPlan || plan.Name != "add-dark-mode" || len(plan.Tasks) != 3 {
		t.Fatalf("plan = %+v (tasks %d), want 3 add-dark-mode tasks", plan, len(plan.Tasks))
	}
	// The apply contract carries no dependency edges; tasks chain to their
	// predecessor to preserve the documented document-order execution.
	for i, task := range plan.Tasks {
		if task.Execution != "agent_suitable" {
			t.Fatalf("task %d execution = %q", i, task.Execution)
		}
		if i == 0 {
			if len(task.DependsOn) != 0 {
				t.Fatalf("first task depends on %v", task.DependsOn)
			}
			continue
		}
		if strings.Join(task.DependsOn, ",") != plan.Tasks[i-1].ID {
			t.Fatalf("task %d depends on %v, want %s", i, task.DependsOn, plan.Tasks[i-1].ID)
		}
	}
	if plan.Tasks[0].Title != "1.1 Add theme context" || plan.Tasks[2].ID != "3" {
		t.Fatalf("tasks = %+v", plan.Tasks)
	}
}

func TestExportPlan_RefusesATasksArtifactThatIsNotDone(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"status": string(fixture(t, "change-planning-in-progress.json")),
	})
	_, err := r.ExportPlan(context.Background(), ".", "add-dark-mode")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) || !strings.Contains(ce.Reason, "not done") {
		t.Fatalf("err = %v, want ContractError for a not-done tasks artifact", err)
	}
}

func TestReadSpec_RendersTheShowDeltas(t *testing.T) {
	r, ex := runnerWith(map[string]string{
		"show": string(fixture(t, "show-deltas.json")),
	})
	body, err := r.ReadSpec(context.Background(), ".", "add-dark-mode")
	if err != nil {
		t.Fatalf("ReadSpec: %v", err)
	}
	if !ex.called(verbShow) {
		t.Fatal("ReadSpec did not run show")
	}
	for _, want := range []string{"## ADDED theme", "### Requirement: Theme selection", "The app SHALL support dark mode.", "#### Scenario: Toggle"} {
		if !strings.Contains(body, want) {
			t.Fatalf("spec body missing %q:\n%s", want, body)
		}
	}
}

func TestReadSpec_MissingChangeIsNotFoundError(t *testing.T) {
	r, _ := runnerWith(map[string]string{
		"show": "@fail@" + string(fixture(t, "change-error-not-found.json")),
	})
	_, err := r.ReadSpec(context.Background(), ".", "nosuch")
	var nf *planengine.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestReadSpec_InvalidProposalIsAVerbErrorNotSilent(t *testing.T) {
	// `show` reports an unparsable change with show_error; the spec read
	// fails loudly rather than rendering an empty body.
	r, _ := runnerWith(map[string]string{
		"show": `{"status":[{"severity":"error","code":"show_error","message":"Change must have a Why section"}]}`,
	})
	_, err := r.ReadSpec(context.Background(), ".", "add-dark-mode")
	var ve *planengine.VerbError
	if !errors.As(err, &ve) || ve.Code != errorCodeShowError {
		t.Fatalf("err = %v, want VerbError show_error", err)
	}
}

func TestStatus_SkippedArtifactCountsAsSatisfied(t *testing.T) {
	// A change declaring skip_specs reports its specs artifact as skipped;
	// OpenSpec counts a skipped artifact as satisfied without creating it,
	// so the spec stage observes final (captured from the pinned release
	// with `skip_specs: true` in the change's .openspec.yaml).
	r, _ := runnerWith(map[string]string{
		"status": string(fixture(t, "change-specs-skipped.json")),
	})
	st, err := r.Status(context.Background(), ".", KindSpec, "skip-specs")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Final() {
		t.Fatalf("skipped specs artifact should be final: %+v", st)
	}
	// The plan stage still waits: tasks is blocked on design.
	st, err = r.Status(context.Background(), ".", KindPlan, "skip-specs")
	if err != nil {
		t.Fatalf("Status plan: %v", err)
	}
	if st.Final() || st.CurrentStep != "tasks" {
		t.Fatalf("plan status = %+v, want draft tasks", st)
	}
}

func TestBinaryExec_RunsTheCommandInDirAndSurfacesStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake binary is POSIX-only")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "openspec-fake")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho '{\"changes\":[]}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exec := BinaryExec(script)
	out, err := exec(context.Background(), dir, []string{verbList, flagJSON})
	if err != nil {
		t.Fatalf("exec: %v (stderr in error)", err)
	}
	if string(out) != "{\"changes\":[]}\n" {
		t.Fatalf("stdout = %q", out)
	}

	failing := filepath.Join(dir, "openspec-fail")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\necho 'boom detail' >&2\nexit 7\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exec = BinaryExec(failing)
	out, err = exec(context.Background(), dir, []string{verbStatus})
	if err == nil || !strings.Contains(err.Error(), "exit status 7") || !strings.Contains(err.Error(), "boom detail") {
		t.Fatalf("err = %v, want exit status and stderr in it", err)
	}
	if len(out) != 0 {
		t.Fatalf("stdout = %q, want it empty", out)
	}
}

func TestStatus_NonJSONSuccessIsContractError(t *testing.T) {
	r, _ := runnerWith(map[string]string{"status": "not json at all"})
	_, err := r.Status(context.Background(), ".", KindSpec, "x")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) || ce.Reason != "status is not valid JSON" {
		t.Fatalf("err = %v, want a status JSON ContractError", err)
	}
}

func TestStatus_NonJSONFailureIsContractError(t *testing.T) {
	r, _ := runnerWith(map[string]string{"status": "@fail@garbage on stdout"})
	_, err := r.Status(context.Background(), ".", KindSpec, "x")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) || ce.Reason != "non-zero exit without a JSON status envelope" {
		t.Fatalf("err = %v, want an envelope ContractError", err)
	}
}

func TestStatus_ZeroExitErrorEnvelopeIsClassified(t *testing.T) {
	// `show` can print its failure envelope with a zero exit; every verb
	// classifies the envelope the same way either way.
	r, _ := runnerWith(map[string]string{
		"status": string(fixture(t, "change-error-not-found.json")),
	})
	_, err := r.Status(context.Background(), ".", KindSpec, "nosuch")
	var nf *planengine.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestStatus_EmptyNameIsContractError(t *testing.T) {
	r, _ := runnerWith(nil)
	if _, err := r.Status(context.Background(), ".", KindSpec, "  "); err == nil {
		t.Fatal("expected error for an empty artifact name")
	}
	var ce *planengine.ContractError
	if _, err := r.Status(context.Background(), ".", KindSpec, " "); !errors.As(err, &ce) {
		t.Fatalf("err = %v, want ContractError", err)
	}
}

func TestRunnerWithoutExecFailsClosed(t *testing.T) {
	r := &Runner{}
	if _, err := r.Status(context.Background(), ".", KindSpec, "x"); err == nil || !strings.Contains(err.Error(), "no Exec") {
		t.Fatalf("err = %v, want the no-Exec error", err)
	}
}

func TestResolveArtifact_InvalidJSONListIsContractError(t *testing.T) {
	r, _ := runnerWith(map[string]string{"list": "nope"})
	_, err := r.ResolveArtifact(context.Background(), ".", KindSpec, "x")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) || ce.Reason != "list is not valid JSON" {
		t.Fatalf("err = %v, want a list JSON ContractError", err)
	}
}

func TestResolveArtifact_EmptyNameIsContractError(t *testing.T) {
	r, _ := runnerWith(nil)
	if _, err := r.ResolveArtifact(context.Background(), ".", KindSpec, " "); err == nil {
		t.Fatal("expected error for an empty slug")
	}
}

func TestExportPlan_FailurePaths(t *testing.T) {
	// The status read itself fails.
	r, _ := runnerWith(map[string]string{
		"status": "@fail@" + string(fixture(t, "change-error-not-found.json")),
	})
	if _, err := r.ExportPlan(context.Background(), ".", "nosuch"); err == nil {
		t.Fatal("expected the status failure to propagate")
	}
	// The apply instructions carry an error envelope.
	r, _ = runnerWith(map[string]string{
		"status":       string(fixture(t, "change-planning-complete.json")),
		"instructions": "@fail@" + string(fixture(t, "change-error-not-found.json")),
	})
	if _, err := r.ExportPlan(context.Background(), ".", "add-dark-mode"); err == nil {
		t.Fatal("expected the apply failure to propagate")
	}
	// The apply instructions are not JSON.
	r, _ = runnerWith(map[string]string{
		"status":       string(fixture(t, "change-planning-complete.json")),
		"instructions": "html, somehow",
	})
	_, err := r.ExportPlan(context.Background(), ".", "add-dark-mode")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) || ce.Reason != "apply instructions are not valid JSON" {
		t.Fatalf("err = %v, want an apply JSON ContractError", err)
	}
	// The apply instructions list no tasks.
	r, _ = runnerWith(map[string]string{
		"status":       string(fixture(t, "change-planning-complete.json")),
		"instructions": `{"changeName":"add-dark-mode","tasks":[]}`,
	})
	_, err = r.ExportPlan(context.Background(), ".", "add-dark-mode")
	if !errors.As(err, &ce) || ce.Reason != "apply instructions carry no tasks" {
		t.Fatalf("err = %v, want a no-tasks ContractError", err)
	}
	// An empty artifact name.
	r, _ = runnerWith(nil)
	if _, err := r.ExportPlan(context.Background(), ".", " "); err == nil {
		t.Fatal("expected error for an empty artifact name")
	}
}

func TestReadSpec_NonJSONIsContractError(t *testing.T) {
	r, _ := runnerWith(map[string]string{"show": "<html>"})
	_, err := r.ReadSpec(context.Background(), ".", "x")
	var ce *planengine.ContractError
	if !errors.As(err, &ce) || ce.Reason != "show is not valid JSON" {
		t.Fatalf("err = %v, want a show JSON ContractError", err)
	}
}

func TestReadSpec_RendersEmptyDeltasToAnEmptyBody(t *testing.T) {
	r, _ := runnerWith(map[string]string{"show": `{"id":"x","title":"","deltaCount":0,"deltas":[]}`})
	body, err := r.ReadSpec(context.Background(), ".", "x")
	if err != nil || body != "" {
		t.Fatalf("ReadSpec = %q, %v, want an empty body", body, err)
	}
}
