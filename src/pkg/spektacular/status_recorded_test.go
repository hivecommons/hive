package spektacular

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/agentparse"
)

// The files under testdata/status-0.35.0 are real output of the pinned
// release (spektacular 0.35.0, linux/darwin builds verified against the
// release checksums.txt), recorded in a fresh `spektacular init claude`
// project for hivecommons/hive#20838:
//
//	spec-draft.json                spektacular status <spec> --format json   (spec workflow at step new, no plan)
//	plan-draft.json                ... after the spec went final and a draft task-format plan was written
//	plan-final.json                ... after the plan went final
//	plan-stale.json                ... after the plan was set stale
//	plan-final-no-tasks.json       a final plan with no task structure
//	plan-file-read-no-tasks.md     spektacular plan file read <spec> plan   for that plan
//	not-found.json                 spektacular status nosuch --format json   (exit 1)
//	spec-status-removed.json       spektacular spec status <spec>            (exit 1; the verb runs used before)
//	plan-file-read-joined.json     spektacular plan file read <spec>/plan.md (exit 1; the address runs used before)
const (
	recordedDir      = "status-0.35.0"
	recordedSpec     = "20261201151748-306bfe37-demo"
	recordedLegacy   = "20261201153000-0a1b2c3d-legacy"
	recordedTaskOne  = "0b9f6d2e-5a41-4c7b-9e08-3d1f7a6c2b95"
	recordedTaskTwo  = "7c1e4b0a-9d3f-4e2a-8b61-0f5d2c9a7e34"
	recordedTaskHand = "e4a8c3f1-2b6d-4f90-a7c5-91d0b3e6f428"
)

func recorded(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", recordedDir, name))
	if err != nil {
		t.Fatalf("read recorded fixture: %v", err)
	}
	return string(raw)
}

// recordedRunner answers `status` with the recorded file and `plan file
// read` from files, exactly as BinaryExec would hand them over: stdout plus a
// non-nil error for the files recorded with exit 1.
func recordedRunner(t *testing.T, statusFile string, files map[string]string) (*Runner, *scriptedExec) {
	t.Helper()
	body := recorded(t, statusFile)
	if strings.Contains(body, `"error": true`) {
		body = "ERR:" + body
	}
	ex := &scriptedExec{statuses: []string{body}, files: files}
	return &Runner{Exec: ex.exec}, ex
}

func TestRecorded_SpecDraftWithWorkflowInProgress(t *testing.T) {
	r, ex := recordedRunner(t, "spec-draft.json", nil)
	st, err := r.Status(context.Background(), KindSpec, recordedSpec)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.DocumentStatus != DocumentDraft || st.CurrentStep != "new" || st.Final() || st.UpdatedAt.IsZero() || len(st.CompletedSteps) != 0 {
		t.Fatalf("spec draft = %+v", st)
	}
	if got := strings.Join(ex.calls[0], " "); got != "status "+recordedSpec+" --format json" {
		t.Fatalf("argv = %q", got)
	}
	// No plan is written yet: the plan stage sees not found, not a parse error.
	r, _ = recordedRunner(t, "spec-draft.json", nil)
	_, err = r.Status(context.Background(), KindPlan, recordedSpec)
	var nf *NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("plan before it exists: err = %v (%T)", err, err)
	}
}

func TestRecorded_PlanLifecycle(t *testing.T) {
	for file, want := range map[string]struct {
		spec, plan DocumentStatus
		planStep   string
	}{
		"plan-draft.json": {DocumentFinal, DocumentDraft, ""},
		"plan-final.json": {DocumentFinal, DocumentFinal, "finished"},
		"plan-stale.json": {DocumentFinal, DocumentStale, "stale"},
	} {
		t.Run(file, func(t *testing.T) {
			r, _ := recordedRunner(t, file, nil)
			spec, err := r.Status(context.Background(), KindSpec, recordedSpec)
			if err != nil || spec.DocumentStatus != want.spec {
				t.Fatalf("spec = %+v err=%v, want %s", spec, err, want.spec)
			}
			plan, err := r.Status(context.Background(), KindPlan, recordedSpec)
			if err != nil || plan.DocumentStatus != want.plan || plan.Kind != KindPlan || plan.Name != recordedSpec {
				t.Fatalf("plan = %+v err=%v, want %s", plan, err, want.plan)
			}
			if want.planStep != "" && plan.CurrentStep != want.planStep {
				t.Fatalf("plan current_step = %q, want %q", plan.CurrentStep, want.planStep)
			}
			// The in-progress workflow is the spec's, so the plan gets no steps.
			if len(plan.CompletedSteps) != 0 || !plan.UpdatedAt.IsZero() {
				t.Fatalf("plan took the spec workflow's facts: %+v", plan)
			}
		})
	}
}

func TestRecorded_FinalPlanTaskList(t *testing.T) {
	r, ex := recordedRunner(t, "plan-final.json", nil)
	plan, err := r.ExportPlanWithFallback(context.Background(), recordedSpec)
	if err != nil {
		t.Fatalf("ExportPlanWithFallback: %v", err)
	}
	if len(ex.calls) != 1 {
		t.Fatalf("calls = %v, want the one status report and no file read", ex.calls)
	}
	want := []PlanTask{
		{ID: recordedTaskOne, Ref: recordedTaskOne, Repo: "smoke", Title: "Add a plan task reader", DependsOn: []string{}, Execution: executionAgentSuitable},
		{ID: recordedTaskTwo, Ref: recordedTaskTwo, Repo: "smoke", Title: "Export the task list", DependsOn: []string{recordedTaskOne}, Execution: executionAgentSuitable},
		{ID: recordedTaskHand, Ref: recordedTaskHand, Repo: "smoke", Title: "Publish the release signing key", DependsOn: []string{recordedTaskTwo}, Execution: executionHumanRequired},
	}
	if len(plan.Tasks) != len(want) {
		t.Fatalf("tasks = %+v", plan.Tasks)
	}
	for i, w := range want {
		g := plan.Tasks[i]
		if g.ID != w.ID || g.Ref != w.Ref || g.Repo != w.Repo || g.Title != w.Title || g.Execution != w.Execution || strings.Join(g.DependsOn, ",") != strings.Join(w.DependsOn, ",") {
			t.Fatalf("task %d = %+v, want %+v", i, g, w)
		}
	}
	// The UUID ids survive Hive's task-list round trip as refs and deps.
	parsed := agentparse.ParseTaskList(agentparse.SplitLines(RenderTaskList(plan)))
	if len(parsed) != 3 || parsed[1].Ref != recordedTaskTwo || len(parsed[1].DependsOn) != 1 || parsed[1].DependsOn[0] != recordedTaskOne ||
		parsed[2].Execution != agentparse.ExecutionHumanRequired {
		t.Fatalf("rendered task list parsed as %+v from %q", parsed, RenderTaskList(plan))
	}
}

func TestRecorded_PlanWithoutTasksFallsBackToDocument(t *testing.T) {
	r, ex := recordedRunner(t, "plan-final-no-tasks.json", map[string]string{recordedLegacy: recorded(t, "plan-file-read-no-tasks.md")})
	st, err := r.Status(context.Background(), KindPlan, recordedLegacy)
	if err != nil || !st.Final() || st.CurrentStep != "finished" {
		t.Fatalf("legacy plan status = %+v err=%v", st, err)
	}
	plan, err := r.ExportPlanWithFallback(context.Background(), recordedLegacy)
	if err != nil {
		t.Fatalf("ExportPlanWithFallback: %v", err)
	}
	if len(plan.Tasks) != 2 || plan.Tasks[0].Repo != "smoke" || plan.Tasks[1].Execution != executionHumanRequired || plan.Tasks[1].DependsOn[0] != "T1" {
		t.Fatalf("fallback plan = %+v", plan)
	}
	last := ex.calls[len(ex.calls)-1]
	if strings.Join(last, " ") != "plan file read "+recordedLegacy+" plan" {
		t.Fatalf("fallback read %v, want the two-argument document address", last)
	}
}

func TestRecorded_Errors(t *testing.T) {
	r, _ := recordedRunner(t, "not-found.json", nil)
	_, err := r.Status(context.Background(), KindSpec, "nosuch")
	var nf *NotFoundError
	if !errors.As(err, &nf) || !strings.Contains(nf.Message, "no epic, spec or plan") {
		t.Fatalf("not found: err = %v (%T)", err, err)
	}
	// What the runner used to ask is refused by the pinned release, which is
	// why the callers moved (hivecommons/hive#20838).
	for file, code := range map[string]string{
		"spec-status-removed.json":   "unknown_subcommand",
		"plan-file-read-joined.json": "unexpected_extension",
	} {
		env, _, ok := parseErrorEnvelope([]byte(recorded(t, file)))
		if !ok || env.Code != code {
			t.Fatalf("%s: envelope %+v ok=%v, want code %s", file, env, ok, code)
		}
	}
}
