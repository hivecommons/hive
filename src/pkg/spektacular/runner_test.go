package spektacular

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agentparse"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/planengine"
)

const (
	testRunKey   = "20260922132517-hcl-encoding-helpers"
	testRepo     = "myorg/repo1"
	testTaskID   = "task-8303"
	testIdentity = "c-8303"
	testPoll     = time.Minute
	testLeaseTTL = 10 * time.Minute
	testWorkDir  = "."
)

var t0 = time.Date(2026, 9, 22, 13, 0, 0, 0, time.UTC)

// scriptedExec answers `status` calls from a fixed sequence (the last entry
// repeats), `<kind> file list` from listJSON and `plan file read <name> plan`
// from files; it records every args slice. ExportPlan reads the same
// `status` report Status does, so a plan stage that reaches final consumes
// two entries: the status poll and the task-list read.
type scriptedExec struct {
	mu       sync.Mutex
	statuses []string
	listJSON string
	files    map[string]string
	calls    [][]string
	dirs     []string
	idx      int
}

func (s *scriptedExec) exec(_ context.Context, dir string, args []string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, append([]string(nil), args...))
	s.dirs = append(s.dirs, dir)
	if len(args) >= 3 && args[1] == verbFile && args[2] == "list" {
		if s.listJSON != "" {
			return []byte(s.listJSON), nil
		}
		return []byte(`{"error":true,"code":"not_found","message":"no artifacts"}`), errors.New("exit status 1")
	}
	if len(args) == 5 && args[0] == KindPlan && args[1] == verbFile && args[2] == verbRead && args[4] == planDocument {
		if out, ok := s.files[args[3]]; ok {
			return []byte(out), nil
		}
		return []byte(`{"error":true,"code":"not_found","message":"plan ` + args[3] + ` document plan not found","resource":"` + args[3] + `"}`), errors.New("exit status 1")
	}
	if len(args) != 4 || args[0] != verbStatus || args[2] != flagFormat || args[3] != formatJSON {
		return []byte(`{"error":true,"code":"unknown_subcommand","message":"unexpected argv"}`), errors.New("exit status 1")
	}
	if len(s.statuses) == 0 {
		return nil, errors.New("no scripted status")
	}
	i := s.idx
	if i >= len(s.statuses) {
		i = len(s.statuses) - 1
	}
	s.idx++
	entry := s.statuses[i]
	if strings.HasPrefix(entry, "ERR:") {
		return []byte(strings.TrimPrefix(entry, "ERR:")), errors.New("exit status 2")
	}
	return []byte(entry), nil
}

// Plan tasks are identified by UUID `id`; the in-tree fake prints the same
// three ids.
const (
	exportTask1 = "8f1c2b7e-0000-4000-8000-000000000001"
	exportTask2 = "8f1c2b7e-0000-4000-8000-000000000002"
	exportTask3 = "8f1c2b7e-0000-4000-8000-000000000003"
)

// statusTasks is a plan's task list as the status report prints it
// (spektacular internal/plantask.ExportTask).
var statusTasks = []map[string]any{
	{"id": exportTask1, "title": "Add encoding helpers", "milestone": 1, "repo": map[string]string{"name": testRepo, "location": "."}, "depends_on": []string{}, "execution": map[string]string{"type": "agent", "reason": ""}, "completed": false},
	{"id": exportTask2, "title": "Wire helpers into the parser", "milestone": 1, "repo": map[string]string{"name": "", "location": ""}, "depends_on": []string{exportTask1}, "execution": map[string]string{"type": "agent", "reason": ""}, "completed": false},
	{"id": exportTask3, "title": "Sign off on the public API", "milestone": 2, "repo": map[string]string{"name": "", "location": ""}, "depends_on": []string{exportTask2}, "execution": map[string]string{"type": "human", "reason": "sign-off"}, "completed": false},
}

// statusReportJSON builds a `spektacular status <name> --format json` report
// in the shape of the recorded testdata/status-0.35.0 fixtures. For KindSpec
// the spec has status and no plan; for KindPlan the spec is final and its
// plan has status and tasks (nil tasks omits the list, as for a plan without
// task structure). The workflow block is the kind's workflow on name.
func statusReportJSON(kind, name string, status DocumentStatus, tasks []map[string]any) string {
	spec := map[string]any{
		"name": name, "state": "specified", "document_status": string(status), "current_step": "authoring",
		"depends_on": []string{}, "ready": true, "blocked_by": []string{}, "sources": []any{}, "published": []any{}, "plan": nil,
	}
	if kind == KindPlan {
		plan := map[string]any{"name": name, "document_status": string(status), "current_step": "authoring"}
		if tasks != nil {
			plan["tasks"] = tasks
		}
		spec["document_status"], spec["current_step"], spec["state"], spec["plan"] = "final", "finished", "in_progress", plan
	}
	raw, err := json.Marshal(map[string]any{
		"epic": nil, "error": false, "requested": name, "specs": []any{spec},
		"workflow": map[string]any{"kind": kind, "name": name, "current_step": "authoring", "completed_steps": []string{"interview"}, "updated_at": "2026-09-22T13:30:00Z"},
	})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// statusJSON is statusReportJSON with the default three-task plan.
func statusJSON(kind, name string, status DocumentStatus) string {
	return statusReportJSON(kind, name, status, statusTasks)
}

// notFoundJSON is the envelope `status` prints for a name that is no epic,
// spec or plan (recorded in testdata/status-0.35.0/not-found.json).
const notFoundJSON = `ERR:{"error":true,"code":"artifact_not_found","message":"no epic, spec or plan named \"x\" was found","resource":"x","next_action":"run ` + "`spektacular spec file list`" + ` to see what exists"}`

// fakeRegistry is an in-memory lease registry with the same generation rules
// the dashboard applies.
type fakeRegistry struct {
	mu         sync.Mutex
	stage      Stage
	present    bool
	gen        uint64
	listErr    error
	advanceErr error
	advances   []Stage
	receipts   []outputschema.StageReceipt
	plans      []*Plan
	refusals   []string
	progress   []map[string]string
}

func newFakeRegistry(stage string) *fakeRegistry {
	return &fakeRegistry{present: true, gen: 1, stage: Stage{
		RunKey: testRunKey, Artifact: testRunKey, Stage: stage, Identity: testIdentity,
		TaskID: testTaskID, Repo: testRepo, WorkDir: testWorkDir, Gen: 1,
	}}
}

func (f *fakeRegistry) ActiveStages(time.Time) ([]Stage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	if !f.present {
		return nil, nil
	}
	return []Stage{f.stage}, nil
}

func (f *fakeRegistry) Advance(_ context.Context, st Stage, _ ArtifactStatus, receipt outputschema.StageReceipt, plan *Plan, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.advanceErr != nil {
		return f.advanceErr
	}
	f.advances = append(f.advances, st)
	f.receipts = append(f.receipts, receipt)
	f.plans = append(f.plans, plan)
	f.gen++
	f.stage.Gen = f.gen
	f.stage.Stage = nextStage(st.Stage)
	return nil
}

func (f *fakeRegistry) Refuse(_ Stage, reason string, _ *ArtifactStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusals = append(f.refusals, reason)
}

func (f *fakeRegistry) RecordProgress(_ Stage, attrs map[string]string, _ time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make(map[string]string, len(attrs))
	for k, v := range attrs {
		cp[k] = v
	}
	f.progress = append(f.progress, cp)
}

// newRunner builds the Hive-owned stage observer (pkg/planengine) over this
// package's engine, so the CLI-level tests below still drive a whole tick.
func newRunner(reg Registry, ex *scriptedExec) *planengine.Runner {
	return newExecRunner(reg, ex.exec)
}

func newExecRunner(reg Registry, exec ExecFunc) *planengine.Runner {
	return &planengine.Runner{
		Engine:   NewEngine("", exec),
		Poll:     testPoll,
		Registry: reg,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// nextStage mirrors the observer's stage ordering for the fake registry.
func nextStage(stage string) string {
	switch stage {
	case StageSpec:
		return StagePlan
	case StagePlan:
		return StageImplement
	}
	return ""
}

// --- Status: contract parsing --------------------------------------------

func TestStatus_ParsesContract(t *testing.T) {
	ex := &scriptedExec{statuses: []string{statusJSON(KindPlan, testRunKey, DocumentFinal)}}
	r := &Runner{Exec: ex.exec}
	st, err := r.Status(context.Background(), KindPlan, testRunKey)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Kind != KindPlan || st.Name != testRunKey || st.JoinKey() != testRunKey || !st.Final() || st.CurrentStep != "authoring" ||
		len(st.CompletedSteps) != 1 || st.UpdatedAt.IsZero() || !st.CreatedAt.IsZero() || !st.ClosedAt.IsZero() {
		t.Fatalf("parsed status = %+v", st)
	}
	// The per-kind status verb is gone upstream: the invocation is exactly
	// the top-level `status <name> --format json`.
	want := []string{verbStatus, testRunKey, flagFormat, formatJSON}
	if got := ex.calls[0]; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("args = %v, want %v", got, want)
	}
	// The spec of the same report is read from its own entry, not the plan's,
	// and the workflow block belongs to the plan, so it adds no steps.
	spec, err := (&Runner{Exec: (&scriptedExec{statuses: []string{statusJSON(KindPlan, testRunKey, DocumentDraft)}}).exec}).Status(context.Background(), KindSpec, testRunKey)
	if err != nil || !spec.Final() || spec.CurrentStep != "finished" || len(spec.CompletedSteps) != 0 {
		t.Fatalf("spec from a plan report = %+v err=%v", spec, err)
	}
}

func TestStatus_JoinKeyPrefersArtifactID(t *testing.T) {
	if got := (ArtifactStatus{Name: "000057_old", ArtifactID: " 20260922132517-a1b2c3d4-new "}).JoinKey(); got != "20260922132517-a1b2c3d4-new" {
		t.Fatalf("JoinKey with artifact_id = %q", got)
	}
	if got := (ArtifactStatus{Name: "000057_old"}).JoinKey(); got != "000057_old" {
		t.Fatalf("JoinKey without artifact_id = %q", got)
	}
}

func TestStatus_WorkflowBlockIsOptional(t *testing.T) {
	// The workflow block is null when no workflow is in progress, may carry
	// updated_at as "" or null, and belongs to one kind and name. None of
	// that may fail the parse or change the progress decision.
	report := func(workflow string) string {
		return `{"epic":null,"error":false,"requested":"` + testRunKey + `","specs":[{"name":"` + testRunKey + `","document_status":"final","current_step":"finished","plan":null}],"workflow":` + workflow + `}`
	}
	cases := map[string]struct {
		workflow  string
		wantSteps int
	}{
		"null":             {`null`, 0},
		"null updated_at":  {`{"kind":"spec","name":"` + testRunKey + `","current_step":"review","completed_steps":["interview"],"updated_at":null}`, 1},
		"empty updated_at": {`{"kind":"spec","name":"` + testRunKey + `","current_step":"review","completed_steps":["interview"],"updated_at":""}`, 1},
		"other name":       {`{"kind":"spec","name":"other","current_step":"review","completed_steps":["interview"],"updated_at":"2026-09-22T13:30:00Z"}`, 0},
		"other kind":       {`{"kind":"plan","name":"` + testRunKey + `","current_step":"review","completed_steps":["interview"],"updated_at":"2026-09-22T13:30:00Z"}`, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st, err := (&Runner{Exec: (&scriptedExec{statuses: []string{report(tc.workflow)}}).exec}).Status(context.Background(), KindSpec, testRunKey)
			if err != nil {
				t.Fatalf("Status: %v", err)
			}
			if !st.UpdatedAt.IsZero() || !st.Final() || st.CurrentStep != "finished" || len(st.CompletedSteps) != tc.wantSteps {
				t.Fatalf("status = %+v, want %d completed steps", st, tc.wantSteps)
			}
		})
	}
	// A timestamp that is present but malformed is still a contract error.
	var ce *ContractError
	bad := report(`{"kind":"spec","name":"` + testRunKey + `","updated_at":"yesterday"}`)
	if _, err := (&Runner{Exec: (&scriptedExec{statuses: []string{bad}}).exec}).Status(context.Background(), KindSpec, testRunKey); !errors.As(err, &ce) {
		t.Fatalf("malformed timestamp err = %v (%T)", err, err)
	}
	var ft flexTime
	if err := ft.UnmarshalJSON([]byte(`42`)); err == nil {
		t.Fatal("numeric timestamp accepted")
	}
}

func TestArtifactKey(t *testing.T) {
	// The bare artifact name is the only stable join key across stages
	// (spektacular#45, #46); every file-address spelling reduces to it.
	const bare = "000057_git-commit"
	for _, in := range []string{bare, bare + ".md", bare + "/plan.md", bare + "/PLAN.MD", " " + bare + ".MD ", bare + ".markdown"} {
		if got := ArtifactKey(in); got != bare {
			t.Fatalf("ArtifactKey(%q) = %q, want %q", in, got, bare)
		}
	}
	// A dot inside a name is not an extension, and a path that does not end
	// in a markdown document (an issue-style key) is not an artifact address.
	for _, keep := range []string{"000058_v1.2-upgrade", "myorg/repo1#42", "other/repo!x:nope", bare + "/plan"} {
		if got := ArtifactKey(keep); got != keep {
			t.Fatalf("ArtifactKey(%q) = %q, want it unchanged", keep, got)
		}
	}
	if got := ArtifactKey("  "); got != "" {
		t.Fatalf("ArtifactKey(blank) = %q", got)
	}
}

func TestRunArtifactName(t *testing.T) {
	cases := map[string]string{
		"KubeStellar/Console#23735": "kubestellar-console-23735",
		"owner/repo#1":              "owner-repo-1",
		"owner/repo!ENG-7":          "owner-repo-eng-7",
		"000057_git-commit.md":      "000057_git-commit",
	}
	for in, want := range cases {
		if got := RunArtifactName(in); got != want {
			t.Fatalf("RunArtifactName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveArtifactAcceptsTimestampedIDs(t *testing.T) {
	ex := &scriptedExec{listJSON: `["20260925160000-kubestellar-console-23725.md","20260925163042-kubestellar-console-23725.md","other.md"]`}
	r := &Runner{Exec: ex.exec}
	got, err := r.ResolveArtifact(context.Background(), ".", KindSpec, "kubestellar-console-23725")
	if err != nil {
		t.Fatalf("ResolveArtifact: %v", err)
	}
	if got != "20260925163042-kubestellar-console-23725" {
		t.Fatalf("resolved = %q", got)
	}
}

func TestTickResolvesTimestampedArtifactAfterNotFound(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	reg.stage.RunKey = "kubestellar/console#23725"
	reg.stage.Artifact = "kubestellar-console-23725"
	var calls [][]string
	exec := func(_ context.Context, _ string, args []string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) >= 3 && args[1] == verbFile && args[2] == "list" {
			return []byte(`["20260925163042-kubestellar-console-23725.md"]`), nil
		}
		if len(args) >= 3 && args[0] == verbStatus && args[1] == "kubestellar-console-23725" {
			return []byte(`{"error":true,"code":"artifact_not_found","message":"missing","resource":"kubestellar-console-23725"}`), errors.New("exit status 1")
		}
		if len(args) >= 3 && args[0] == verbStatus && args[1] == "20260925163042-kubestellar-console-23725" {
			return []byte(statusJSON(KindSpec, "20260925163042-kubestellar-console-23725", DocumentFinal)), nil
		}
		return nil, fmt.Errorf("unexpected args: %v", args)
	}
	r := newExecRunner(reg, exec)
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("tick = %+v", res)
	}
	if len(calls) < 3 || calls[2][1] != "20260925163042-kubestellar-console-23725" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestStatus_JoinsByBareNameAcrossSpellings(t *testing.T) {
	// The lease may still carry a file address; the CLI is always asked for
	// the bare name, and a status answered under the bare name matches a
	// request made with the extension.
	const bare = "000057_git-commit"
	for _, spelling := range []string{bare + ".md", bare + "/plan.md", bare} {
		ex := &scriptedExec{statuses: []string{statusJSON(KindPlan, bare, DocumentFinal)}}
		r := &Runner{Exec: ex.exec}
		st, err := r.Status(context.Background(), KindPlan, spelling)
		if err != nil || st.Name != bare {
			t.Fatalf("Status(%q): %+v %v", spelling, st, err)
		}
		plan, err := r.ExportPlan(context.Background(), spelling)
		if err != nil || plan.Name != bare {
			t.Fatalf("ExportPlan(%q): %+v %v", spelling, plan, err)
		}
		for _, call := range ex.calls {
			if call[1] != bare {
				t.Fatalf("CLI asked for %q, want bare %q (call %v)", call[1], bare, call)
			}
		}
	}
	// Two leases spelled differently reduce to the same run key, so they key
	// the same stage state in the observer.
	if ArtifactKey(bare+".md") != ArtifactKey(bare) {
		t.Fatal("artifact spellings differ after normalisation")
	}
}

func TestStatus_MissingDocumentIsTyped(t *testing.T) {
	for name, body := range map[string]string{
		"artifact_not_found":  notFoundJSON,
		"file verb not_found": `ERR:{"error":true,"code":"not_found","message":"file \"x\" not found"}`,
		"legacy string error": `ERR:{"error":"plan not found","code":"not_found"}`,
		"message only":        `ERR:{"error":"no such spec: not found"}`,
		"zero exit envelope":  `{"error":true,"code":"artifact_not_found","message":"gone"}`,
	} {
		t.Run(name, func(t *testing.T) {
			ex := &scriptedExec{statuses: []string{body}}
			_, err := (&Runner{Exec: ex.exec}).Status(context.Background(), KindSpec, testRunKey)
			var nf *NotFoundError
			if !errors.As(err, &nf) || nf.Kind != KindSpec || nf.Name != testRunKey || nf.Error() == "" {
				t.Fatalf("err = %v (%T), want *NotFoundError", err, err)
			}
		})
	}
}

func TestStatus_OtherErrorsAreTyped(t *testing.T) {
	cases := map[string]struct {
		body string
		want any
	}{
		"verb error":      {`ERR:{"error":true,"code":"backend","message":"store unreachable"}`, new(*VerbError)},
		"legacy verb err": {`ERR:{"error":"store unreachable","code":"backend"}`, new(*VerbError)},
		"zero exit error": {`{"error":true,"code":"backend","message":"store unreachable"}`, new(*VerbError)},
		"non-json exit":   {`ERR:panic: boom`, new(*ContractError)},
		"empty exit":      {`ERR:`, new(*ContractError)},
		"bad json":        {`{not json`, new(*ContractError)},
		"no specs":        {`{"workflow":null}`, new(*ContractError)},
		"name mismatch":   {statusJSON(KindSpec, "other-name", DocumentDraft), new(*ContractError)},
		"unknown status":  {statusJSON(KindSpec, testRunKey, DocumentStatus("withdrawn")), new(*ContractError)},
		"exec plain fail": {`ERR:{"nope":true}`, new(*ContractError)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ex := &scriptedExec{statuses: []string{tc.body}}
			_, err := (&Runner{Exec: ex.exec}).Status(context.Background(), KindSpec, testRunKey)
			if err == nil {
				t.Fatal("expected an error")
			}
			switch want := tc.want.(type) {
			case **VerbError:
				if !errors.As(err, want) || (*want).Code != "backend" || (*want).Message != "store unreachable" || (*want).Error() == "" {
					t.Fatalf("err = %v (%T), want *VerbError", err, err)
				}
			case **ContractError:
				if !errors.As(err, want) || (*want).Error() == "" {
					t.Fatalf("err = %v (%T), want *ContractError", err, err)
				}
			}
		})
	}
	r := &Runner{Exec: (&scriptedExec{}).exec}
	if _, err := r.Status(context.Background(), "epic", testRunKey); err == nil {
		t.Fatal("unsupported kind accepted")
	}
	if _, err := r.Status(context.Background(), KindSpec, "  "); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := (&Runner{}).Status(context.Background(), KindSpec, testRunKey); err == nil {
		t.Fatal("runner without Exec did not error")
	}
	var ce *ContractError
	wrapped := &ContractError{Kind: KindSpec, Name: testRunKey, Reason: "x", Err: errors.New("inner")}
	if !errors.As(fmt.Errorf("outer: %w", wrapped), &ce) || ce.Unwrap() == nil || !strings.Contains(ce.Error(), "inner") {
		t.Fatal("ContractError does not unwrap")
	}
}

func TestStatus_PlanEntry(t *testing.T) {
	// A spec with no plan yet: the plan is missing, typed as not found.
	_, err := (&Runner{Exec: (&scriptedExec{statuses: []string{statusJSON(KindSpec, testRunKey, DocumentFinal)}}).exec}).Status(context.Background(), KindPlan, testRunKey)
	var nf *NotFoundError
	if !errors.As(err, &nf) || nf.Kind != KindPlan {
		t.Fatalf("plan of a spec with no plan: err = %v (%T)", err, err)
	}
	// A plan entry under a different name never rebinds the lease.
	other := `{"specs":[{"name":"` + testRunKey + `","document_status":"final","plan":{"name":"other","document_status":"final"}}]}`
	var ce *ContractError
	if _, err := (&Runner{Exec: (&scriptedExec{statuses: []string{other}}).exec}).Status(context.Background(), KindPlan, testRunKey); !errors.As(err, &ce) {
		t.Fatalf("plan name mismatch: err = %v (%T)", err, err)
	}
	// The stale plan of a final spec is reported stale.
	st, err := (&Runner{Exec: (&scriptedExec{statuses: []string{statusJSON(KindPlan, testRunKey, DocumentStale)}}).exec}).Status(context.Background(), KindPlan, testRunKey)
	if err != nil || st.DocumentStatus != DocumentStale {
		t.Fatalf("stale plan = %+v err=%v", st, err)
	}
}

func TestExportPlanAndRenderTaskList(t *testing.T) {
	ex := &scriptedExec{statuses: []string{statusJSON(KindPlan, testRunKey, DocumentFinal)}}
	r := &Runner{Exec: ex.exec}
	plan, err := r.ExportPlan(context.Background(), testRunKey)
	if err != nil {
		t.Fatalf("ExportPlan: %v", err)
	}
	if len(plan.Tasks) != 3 || plan.Name != testRunKey || plan.Kind != KindPlan {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.Tasks[0].Ref != exportTask1 || plan.Tasks[0].ID != exportTask1 || plan.Tasks[0].Repo != testRepo || plan.Tasks[0].Execution != executionAgentSuitable {
		t.Fatalf("task 1 = %+v", plan.Tasks[0])
	}
	if strings.Join(ex.calls[0], " ") != "status "+testRunKey+" --format json" {
		t.Fatalf("export asked %v, want the status report", ex.calls[0])
	}
	tasks := agentparse.ParseTaskList(agentparse.SplitLines(RenderTaskList(plan)))
	if len(tasks) != 3 {
		t.Fatalf("rendered task list parsed into %d tasks: %q", len(tasks), RenderTaskList(plan))
	}
	if tasks[1].Ref != exportTask2 || len(tasks[1].DependsOn) != 1 || tasks[1].DependsOn[0] != exportTask1 || tasks[1].Execution != agentparse.ExecutionAgentSuitable {
		t.Fatalf("task 2 = %+v, want depends on task 1 and agent_suitable", tasks[1])
	}
	if tasks[2].Execution != agentparse.ExecutionHumanRequired {
		t.Fatalf("task 3 execution = %q", tasks[2].Execution)
	}
	// A task without a ref is numbered so dependencies still resolve.
	rendered := RenderTaskList(Plan{Tasks: []PlanTask{{Title: "Untagged"}}})
	if !strings.Contains(rendered, "[T1] Untagged") {
		t.Fatalf("rendered = %q", rendered)
	}

	isContract := func(err error) bool { var ce *ContractError; return errors.As(err, &ce) }
	isNotFoundErr := func(err error) bool { var nf *NotFoundError; return errors.As(err, &nf) }
	unknownExec := []map[string]any{{"id": "T1", "title": "x", "repo": map[string]string{"name": ""}, "depends_on": []string{}, "execution": map[string]string{"type": "robot"}}}
	for name, tc := range map[string]struct {
		body string
		want func(error) bool
	}{
		"bad json":       {`{`, isContract},
		"no plan":        {statusJSON(KindSpec, testRunKey, DocumentFinal), isNotFoundErr},
		"draft plan":     {statusJSON(KindPlan, testRunKey, DocumentDraft), func(err error) bool { return isContract(err) && !errors.Is(err, errPlanWithoutTasks) }},
		"stale plan":     {statusJSON(KindPlan, testRunKey, DocumentStale), func(err error) bool { return isContract(err) && !errors.Is(err, errPlanWithoutTasks) }},
		"draft no tasks": {statusReportJSON(KindPlan, testRunKey, DocumentDraft, nil), func(err error) bool { return isContract(err) && !errors.Is(err, errPlanWithoutTasks) }},
		"no tasks":       {statusReportJSON(KindPlan, testRunKey, DocumentFinal, nil), func(err error) bool { return errors.Is(err, errPlanWithoutTasks) }},
		"unknown exec":   {statusReportJSON(KindPlan, testRunKey, DocumentFinal, unknownExec), func(err error) bool { return isContract(err) && !errors.Is(err, errPlanWithoutTasks) }},
		"verb error":     {`ERR:{"error":true,"code":"backend","message":"store unreachable"}`, func(err error) bool { var ve *VerbError; return errors.As(err, &ve) }},
		"other spec":     {statusJSON(KindPlan, "other", DocumentFinal), isContract},
		"error envelope": {`{"error":true,"code":"artifact_not_found","message":"gone"}`, isNotFoundErr},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&Runner{Exec: (&scriptedExec{statuses: []string{tc.body}}).exec}).ExportPlan(context.Background(), testRunKey)
			if err == nil || !tc.want(err) {
				t.Fatalf("err = %v (%T)", err, err)
			}
		})
	}
	if _, err := r.ExportPlan(context.Background(), ""); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := taskExecution("robot"); err == nil {
		t.Fatal("unknown execution type accepted")
	}
}

// Task repos arrive as objects; planTaskRepo picks the owner/repo spelling.
func TestExportPlan_RepoObjectsAndExecutionTypes(t *testing.T) {
	tasks := []map[string]any{
		{"id": "A", "title": "A", "repo": map[string]string{"name": "hivecommons/hive", "location": "/w/hive"}, "depends_on": []string{}, "execution": map[string]string{"type": "agent"}},
		{"id": "B", "title": "B", "repo": map[string]string{"name": "hive", "location": "https://github.com/hivecommons/hive.git"}, "depends_on": []string{"A"}, "execution": map[string]string{"type": "human", "reason": "sign-off"}},
		{"id": "C", "title": "C", "repo": map[string]string{"name": "hive", "location": "/w/hive"}, "depends_on": []string{}, "execution": map[string]string{"type": "agent"}},
	}
	r := &Runner{Exec: (&scriptedExec{statuses: []string{statusReportJSON(KindPlan, testRunKey, DocumentFinal, tasks)}}).exec}
	plan, err := r.ExportPlan(context.Background(), testRunKey)
	if err != nil {
		t.Fatalf("ExportPlan: %v", err)
	}
	want := []PlanTask{
		{Ref: "A", Title: "A", Repo: "hivecommons/hive", Execution: executionAgentSuitable},
		{Ref: "B", Title: "B", Repo: "hivecommons/hive", Execution: executionHumanRequired, DependsOn: []string{"A"}},
		{Ref: "C", Title: "C", Repo: "hive", Execution: executionAgentSuitable},
	}
	if len(plan.Tasks) != len(want) {
		t.Fatalf("tasks = %+v", plan.Tasks)
	}
	for i, w := range want {
		got := plan.Tasks[i]
		if got.Ref != w.Ref || got.Title != w.Title || got.Repo != w.Repo || got.Execution != w.Execution || strings.Join(got.DependsOn, ",") != strings.Join(w.DependsOn, ",") {
			t.Fatalf("task %d = %+v, want %+v", i, got, w)
		}
	}
	// A repo that is not an object breaks the report: a contract error.
	bad := `{"specs":[{"name":"` + testRunKey + `","document_status":"final","plan":{"name":"` + testRunKey + `","document_status":"final","tasks":[{"id":"T1","repo":7}]}}]}`
	var ce *ContractError
	if _, err := (&Runner{Exec: (&scriptedExec{statuses: []string{bad}}).exec}).ExportPlan(context.Background(), testRunKey); !errors.As(err, &ce) {
		t.Fatalf("bad repo: err = %v, want ContractError", err)
	}
}

func TestPlanFallbackParsers(t *testing.T) {
	md := []byte(`---
document_status: final
---

## Tasks

- [T1] Add API (repo: hivecommons/hive) [agent_suitable]
2. [T2] Wire runner (depends: T1) [human_required]
- [ ] Write docs (depends: T1, T2)
`)
	plan, err := ParsePlanMarkdown(testRunKey+"/plan.md", md)
	if err != nil {
		t.Fatalf("ParsePlanMarkdown: %v", err)
	}
	if plan.Name != testRunKey || len(plan.Tasks) != 3 {
		t.Fatalf("markdown plan = %+v", plan)
	}
	if plan.Tasks[0].Ref != "T1" || plan.Tasks[0].Repo != "hivecommons/hive" || plan.Tasks[0].Execution != "agent_suitable" {
		t.Fatalf("T1 = %+v", plan.Tasks[0])
	}
	if plan.Tasks[1].Execution != "human_required" || len(plan.Tasks[1].DependsOn) != 1 || plan.Tasks[1].DependsOn[0] != "T1" {
		t.Fatalf("T2 = %+v", plan.Tasks[1])
	}
	if plan.Tasks[2].Ref != "T3" || len(plan.Tasks[2].DependsOn) != 2 {
		t.Fatalf("T3 = %+v", plan.Tasks[2])
	}
	if _, err := ParsePlanMarkdown(testRunKey, []byte("# prose only")); err == nil {
		t.Fatal("prose-only plan.md parsed as tasks")
	}
}

// --- Tick: the poll loop --------------------------------------------------

func TestTick_PlanFinalWithoutTasksFallsBackToPlanDocument(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	ex := &scriptedExec{
		statuses: []string{statusReportJSON(KindPlan, testRunKey, DocumentFinal, nil)},
		files: map[string]string{
			testRunKey: "- [T1] Add markdown fallback [agent_suitable]\n- [T2] Advance implement (depends: T1)\n",
		},
	}
	r := newRunner(reg, ex)
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("plan document fallback tick = %+v", res)
	}
	if reg.stage.Stage != StageImplement {
		t.Fatalf("stage after fallback = %q, want implement", reg.stage.Stage)
	}
	if len(reg.plans) != 1 || len(reg.plans[0].Tasks) != 2 || reg.plans[0].Tasks[1].DependsOn[0] != "T1" {
		t.Fatalf("markdown fallback plan = %+v", reg.plans)
	}
	var sawRead bool
	for _, call := range ex.calls {
		if strings.Join(call, " ") == "plan file read "+testRunKey+" plan" {
			sawRead = true
		}
	}
	if !sawRead {
		t.Fatalf("calls = %+v, want the two-argument plan document read", ex.calls)
	}
}

// spekNativePlanMD mirrors the phase-format plan.md Spektacular wrote for
// kubestellar/console#23725 on the hosted hive: phases are headings, every
// other bullet is prose or acceptance criteria.
const spekNativePlanMD = `---
created_date: "2026-09-25"
document_status: final
---

# Plan: kubestellar-console-23725

## Component Breakdown

- **` + "`dashboards.Registrar`" + `** (new) — implements the contract.
- **Five ` + "`_aliases.go`" + ` shim files** — deleted.

## Milestones & Phases

### Milestone 1: Dashboard wiring no longer depends on shims

#### - [ ] Phase 1.1: Port the dashboards domain to ` + "`handlers.Registrar`" + `

**Repo:** console

**Acceptance criteria**:
- [ ] Every dashboard endpoint responds as before.
- [ ] The shim file no longer exists.

#### - [ ] Phase 1.2: Port the persistence domain

**Repo:** kubestellar/console

- [ ] The persistence test suite passes unmodified.

### Milestone 2: Route assembly is uniform

#### - [x] Phase 2.1: Collapse route assembly to a uniform registrar list
`

func TestParsePlanMarkdown_SpektacularNativePhases(t *testing.T) {
	plan, err := ParsePlanMarkdown(testRunKey, []byte(spekNativePlanMD))
	if err != nil {
		t.Fatalf("ParsePlanMarkdown: %v", err)
	}
	if len(plan.Tasks) != 3 {
		t.Fatalf("phases parsed = %d, want 3 (acceptance/component bullets must not become tasks): %+v", len(plan.Tasks), plan.Tasks)
	}
	p1 := plan.Tasks[0]
	if p1.Ref != "P1.1" || p1.Title != "Port the dashboards domain to `handlers.Registrar`" || p1.Repo != "" || len(p1.DependsOn) != 0 || p1.Execution != "agent_suitable" {
		t.Fatalf("P1.1 = %+v (bare project name must not override the run repo)", p1)
	}
	p2 := plan.Tasks[1]
	if p2.Ref != "P1.2" || p2.Repo != "kubestellar/console" || len(p2.DependsOn) != 1 || p2.DependsOn[0] != "P1.1" {
		t.Fatalf("P1.2 = %+v", p2)
	}
	if p3 := plan.Tasks[2]; p3.Ref != "P2.1" || p3.DependsOn[0] != "P1.2" {
		t.Fatalf("P2.1 = %+v", p3)
	}
	rendered := RenderTaskList(plan)
	if !strings.Contains(rendered, "1. [P1.1] Port the dashboards domain") || !strings.Contains(rendered, "[P1.2] Port the persistence domain [repo:kubestellar/console] (depends: P1.1)") {
		t.Fatalf("rendered = %q", rendered)
	}
}

// A Spektacular-native phase plan has no task structure in the status
// report; its document still yields the phases.
func TestTick_PlanFinalPhasePlanFallsBackToDocument(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	ex := &scriptedExec{
		statuses: []string{statusReportJSON(KindPlan, testRunKey, DocumentFinal, nil)},
		files:    map[string]string{testRunKey: spekNativePlanMD},
	}
	r := newRunner(reg, ex)
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("plan final fallback tick = %+v", res)
	}
	if reg.stage.Stage != StageImplement {
		t.Fatalf("stage after fallback = %q, want implement", reg.stage.Stage)
	}
	if len(reg.plans) != 1 || len(reg.plans[0].Tasks) != 3 || reg.plans[0].Tasks[0].Ref != "P1.1" {
		t.Fatalf("fallback plan = %+v", reg.plans)
	}
}

// The live shape: the lease names the bare slug, Spektacular reports the
// timestamp-prefixed artifact id, and the plan document lives under that id.
// The fallback must read the resolved id, not the slug.
func TestTick_PlanFallbackReadsResolvedArtifactID(t *testing.T) {
	const slug, resolved = "kubestellar-console-23725", "20260925183347-kubestellar-console-23725"
	reg := newFakeRegistry(StagePlan)
	reg.stage.RunKey = "kubestellar/console#23725"
	reg.stage.Artifact = slug
	var reads []string
	exec := func(_ context.Context, _ string, args []string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[1] == verbFile && args[2] == "list":
			return []byte(`["` + resolved + `"]`), nil
		case len(args) >= 2 && args[0] == verbStatus && args[1] == slug:
			return []byte(`{"error":true,"code":"artifact_not_found","message":"missing","resource":"` + slug + `"}`), errors.New("exit status 1")
		case len(args) >= 2 && args[0] == verbStatus && args[1] == resolved:
			return []byte(statusReportJSON(KindPlan, resolved, DocumentFinal, nil)), nil
		case len(args) == 5 && args[1] == verbFile && args[2] == verbRead:
			reads = append(reads, args[3])
			if args[3] == resolved && args[4] == planDocument {
				return []byte(spekNativePlanMD), nil
			}
			return []byte(`{"error":true,"code":"not_found","message":"file ` + args[3] + ` not found"}`), errors.New("exit status 1")
		}
		return nil, fmt.Errorf("unexpected args: %v", args)
	}
	r := newExecRunner(reg, exec)
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("tick = %+v (reads %v)", res, reads)
	}
	if len(reg.plans) != 1 || len(reg.plans[0].Tasks) != 3 {
		t.Fatalf("plan = %+v", reg.plans)
	}
	for _, p := range reads {
		if p == slug {
			t.Fatalf("fallback read the bare slug %q; want %s", p, resolved)
		}
	}
}

// Projects configured with `spec.id_method: counter` name artifacts
// `000001_<slug>`; the resolver must find them so a final document advances.
func TestTick_ResolvesCounterArtifactID(t *testing.T) {
	const slug, resolved = "kubestellar-console-23725", "000001_kubestellar-console-23725"
	reg := newFakeRegistry(StageSpec)
	reg.stage.RunKey = "kubestellar/console#23725"
	reg.stage.Artifact = slug
	exec := func(_ context.Context, _ string, args []string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[1] == verbFile && args[2] == "list":
			return []byte(`["` + resolved + `.md"]`), nil
		case len(args) >= 3 && args[0] == verbStatus && args[1] == slug:
			return []byte(`{"error":true,"code":"artifact_not_found","message":"missing","resource":"` + slug + `"}`), errors.New("exit status 1")
		case len(args) >= 3 && args[0] == verbStatus && args[1] == resolved:
			return []byte(statusJSON(KindSpec, resolved, DocumentFinal)), nil
		}
		return nil, fmt.Errorf("unexpected args: %v", args)
	}
	r := newExecRunner(reg, exec)
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("tick = %+v", res)
	}
	if reg.stage.Stage != StagePlan {
		t.Fatalf("stage = %q, want plan", reg.stage.Stage)
	}
}

func TestArtifactMatchesSlug(t *testing.T) {
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"my-slug", true},
		{"20261002143509-my-slug", true},
		{"000001_my-slug", true},
		{"000001_my-slug.md", true},
		{"000001_other-slug", false},
		{"my-slug-2", false},
	} {
		if got := artifactMatchesSlug(tc.id, "my-slug"); got != tc.want {
			t.Errorf("artifactMatchesSlug(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestStatus_AcceptsEveryCLIDocumentStatus(t *testing.T) {
	for _, status := range []DocumentStatus{DocumentDraft, DocumentFinal, DocumentStale, DocumentSuperseded, DocumentArchived} {
		ex := &scriptedExec{statuses: []string{statusJSON(KindSpec, testRunKey, status)}}
		got, err := (&Runner{Exec: ex.exec}).Status(context.Background(), KindSpec, testRunKey)
		if err != nil || got.DocumentStatus != status {
			t.Fatalf("status %q: got %q err=%v", status, got.DocumentStatus, err)
		}
	}
	// A document without a document_status key is open; the CLI prints "".
	ex := &scriptedExec{statuses: []string{statusJSON(KindSpec, testRunKey, "")}}
	got, err := (&Runner{Exec: ex.exec}).Status(context.Background(), KindSpec, testRunKey)
	if err != nil || got.DocumentStatus != DocumentDraft {
		t.Fatalf("blank status: got %q err=%v", got.DocumentStatus, err)
	}
}

// --- Invariant: updated_at never decides ---------------------------------

// TestUpdatedAtNeverDecides pins the contract answer from spektacular#45:
// updated_at is a file mtime whenever no workflow state matches the artifact,
// so no progress or staleness decision in this package may read it. Only
// runner.go (the parser) may mention the field.
func TestUpdatedAtNeverDecides(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "runner.go" {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "UpdatedAt") {
			t.Fatalf("%s reads updated_at; progress is document_status/current_step/completed_steps and staleness is the lease clock", name)
		}
	}
}

// --- Fixture: the scripted CLI through BinaryExec -------------------------

// fixtureExec drives the in-tree fake, which speaks the pinned release's CLI
// (PinnedVersion).
func fixtureExec(t *testing.T, scenario string) ExecFunc {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	script, err := filepath.Abs(filepath.Join("testdata", "spektacular-fake", "spektacular"))
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "calls")
	inner := BinaryExec(script)
	return func(ctx context.Context, dir string, args []string) ([]byte, error) {
		t.Setenv("SPEK_FAKE_SCENARIO", scenario)
		t.Setenv("SPEK_FAKE_STATE", state)
		t.Setenv("SPEK_FAKE_VERSION", PinnedVersion)
		return inner(ctx, dir, args)
	}
}

// fixtureStore runs the fake's `init` and `<kind> new` verbs in a fresh
// directory and returns the directory plus the ID-prefixed artifact name the
// CLI minted for slug: the id Hive has to resolve, never the slug itself.
func fixtureStore(t *testing.T, kind, slug string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := fixtureExec(t, "draft-final")
	if _, err := run(context.Background(), dir, []string{"init", "claude", "--name", "proj"}); err != nil {
		t.Fatalf("fixture init: %v", err)
	}
	out, err := run(context.Background(), dir, []string{kind, "new", "--data", `{"name":"` + slug + `"}`})
	if err != nil {
		t.Fatalf("fixture %s new: %v", kind, err)
	}
	created, err := createdArtifactName(out)
	if err != nil {
		t.Fatalf("fixture %s new output %q: %v", kind, out, err)
	}
	if created == slug || !strings.HasSuffix(created, "-"+slug) {
		t.Fatalf("fixture %s new minted %q, want a timestamped id for %q", kind, created, slug)
	}
	return dir, created
}

// createdArtifactName decodes the artifact id `<kind> new` minted. The pinned
// release answers `spec new` with {"error":false,"instruction","spec_name",
// "spec_path","step":"new"}, so the id lives under `<kind>_name`; `name` is
// accepted as a fallback.
func createdArtifactName(out []byte) (string, error) {
	var created struct {
		SpecName string `json:"spec_name"`
		PlanName string `json:"plan_name"`
		Name     string `json:"name"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &created); err != nil {
		return "", err
	}
	for _, id := range []string{created.SpecName, created.PlanName, created.Name} {
		if id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("no spec_name, plan_name or name member in %q", out)
}

// TestFixture_StoreBackedResolutionAndRead drives the resolver and the file
// verbs through the fake binary instead of a scriptedExec stub (#10074): the
// store holds a timestamped id, so the bare slug is artifact_not_found and
// `file list` is what turns it into the real artifact name.
func TestFixture_StoreBackedResolutionAndRead(t *testing.T) {
	dir, id := fixtureStore(t, KindSpec, "hcl-encoding-helpers")
	r := &Runner{Exec: fixtureExec(t, "draft-final")}
	if _, err := r.statusInDir(context.Background(), dir, KindSpec, "hcl-encoding-helpers"); !isNotFound(err) {
		t.Fatalf("bare slug status against a timestamped store: %v (%T)", err, err)
	}
	resolved, err := r.ResolveArtifact(context.Background(), dir, KindSpec, "hcl-encoding-helpers")
	if err != nil || resolved != id {
		t.Fatalf("ResolveArtifact = %q, %v; want %q", resolved, err, id)
	}
	st, err := r.statusInDir(context.Background(), dir, KindSpec, id)
	if err != nil || st.DocumentStatus != DocumentDraft {
		t.Fatalf("resolved status = %+v, %v", st, err)
	}
	// The spec has no plan yet: the plan is not found.
	if _, err := r.statusInDir(context.Background(), dir, KindPlan, id); !isNotFound(err) {
		t.Fatalf("plan of a spec without one: %v (%T)", err, err)
	}
	// `file read` refuses an extension; the reader retries the bare address.
	if _, err := r.readFileOnceInDir(context.Background(), dir, KindSpec, id, id+".md"); !isUnexpectedExtension(err) {
		t.Fatalf("file read with an extension: %v (%T)", err, err)
	}
	body, err := r.readSpecInDir(context.Background(), dir, id)
	if err != nil || !strings.Contains(body, id) {
		t.Fatalf("spec file read = %q, %v", body, err)
	}
}

// TestFixture_PlanTasksAndDocumentFallback: a task-format plan's tasks come
// from the status report; a plan without task headings falls back to the
// plan document through `plan file read <id> plan`.
func TestFixture_PlanTasksAndDocumentFallback(t *testing.T) {
	dir, id := fixtureStore(t, KindSpec, "hcl-encoding-helpers")
	planDir := filepath.Join(dir, ".spektacular", "plans", id)
	if err := os.MkdirAll(planDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planDoc := "---\ndocument_status: final\n---\n\n- [T1] Add encoding helpers (repo: myorg/repo1) [agent_suitable]\n- [T2] Wire helpers into the parser (depends: T1) [agent_suitable]\n"
	if err := os.WriteFile(filepath.Join(planDir, "plan.md"), []byte(planDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	// The task list is only read from a final plan (#20858).
	r := &Runner{Exec: fixtureExec(t, "final")}
	if _, err := r.exportPlanInDir(context.Background(), dir, id); !errors.Is(err, errPlanWithoutTasks) {
		t.Fatalf("plan without task headings: %v (%T)", err, err)
	}
	plan, err := r.exportPlanWithFallbackInDir(context.Background(), dir, id)
	if err != nil || len(plan.Tasks) != 2 || plan.Tasks[0].Repo != testRepo {
		t.Fatalf("fallback plan = %+v, %v", plan, err)
	}

	taskDoc := "---\ndocument_status: final\n---\n\n## Milestones & Tasks\n\n#### - [ ] Task: Add encoding helpers\n"
	if err := os.WriteFile(filepath.Join(planDir, "plan.md"), []byte(taskDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	exported, err := r.exportPlanInDir(context.Background(), dir, id)
	if err != nil || len(exported.Tasks) != 3 {
		t.Fatalf("task-format plan = %+v, %v", exported, err)
	}
	if exported.Tasks[0].ID != exportTask1 || exported.Tasks[1].DependsOn[0] != exported.Tasks[0].ID || exported.Tasks[2].Execution != executionHumanRequired {
		t.Fatalf("tasks = %+v", exported.Tasks)
	}
	if _, err := r.exportPlanInDir(context.Background(), dir, "hcl-encoding-helpers"); !isNotFound(err) {
		t.Fatalf("export of an unresolved slug: %v (%T)", err, err)
	}
}

func TestFixture_StaleIsReported(t *testing.T) {
	st, err := (&Runner{Exec: fixtureExec(t, "stale-plan")}).Status(context.Background(), KindPlan, testRunKey)
	if err != nil || st.DocumentStatus != DocumentStale {
		t.Fatalf("stale status = %+v, %v", st, err)
	}
}

func TestFixture_RemovedVerbsAreRefused(t *testing.T) {
	run := fixtureExec(t, "draft-final")
	for _, args := range [][]string{{KindSpec, "status", testRunKey}, {KindPlan, "status", testRunKey}} {
		out, err := run(context.Background(), "", args)
		env, _, ok := parseErrorEnvelope(out)
		if err == nil || !ok || env.Code != "unknown_subcommand" {
			t.Fatalf("%v: out=%q err=%v, want unknown_subcommand", args, out, err)
		}
	}
}

func TestFixture_DraftFinalThroughBinaryExec(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	r := newExecRunner(reg, fixtureExec(t, "draft-final"))
	var advanced int
	for i := 0; i < 3; i++ {
		advanced += r.Tick(context.Background(), t0.Add(time.Duration(i)*testPoll)).Advanced
	}
	if advanced != 1 || reg.stage.Stage != StagePlan {
		t.Fatalf("fixture draft-final: advanced=%d stage=%q", advanced, reg.stage.Stage)
	}
	// The task list round-trips through the real CLI boundary too.
	plan, err := (&Runner{Exec: fixtureExec(t, "final")}).ExportPlan(context.Background(), testRunKey)
	if err != nil || len(plan.Tasks) != 3 {
		t.Fatalf("fixture export: %v %+v", err, plan)
	}
	if plan.Tasks[0].Repo != testRepo || plan.Tasks[0].Execution != executionAgentSuitable || plan.Tasks[2].Execution != executionHumanRequired {
		t.Fatalf("fixture export object fields: %+v", plan.Tasks)
	}
}

func TestFixture_MissingIsTypedNotFound(t *testing.T) {
	r := &Runner{Exec: fixtureExec(t, "missing")}
	_, err := r.Status(context.Background(), KindPlan, testRunKey)
	var nf *NotFoundError
	if !errors.As(err, &nf) || !strings.Contains(nf.Message, "no epic, spec or plan") {
		t.Fatalf("fixture missing: err = %v (%T)", err, err)
	}
}

func TestFixture_FinalWithoutUpdatedAtAdvances(t *testing.T) {
	// The fixture reports no workflow block for a closed artifact; the
	// advance is decided on document_status alone, and with no close date in
	// the report the receipt ends at the advance instant.
	reg := newFakeRegistry(StageSpec)
	r := newExecRunner(reg, fixtureExec(t, "final-no-updated-at"))
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("fixture final-no-updated-at: %+v", res)
	}
	if len(reg.receipts) != 1 || reg.receipts[0].EndedAt != t0.Format(time.RFC3339Nano) {
		t.Fatalf("receipt should end at the advance instant, got %+v", reg.receipts)
	}
}

func TestFixture_LeaseSpelledAsFileAddressPollsBareName(t *testing.T) {
	// The fixture answers artifact_not_found for `<name>.md`, exactly as the
	// real resolver does, so an advance proves the runner asked by bare name.
	reg := newFakeRegistry(StageSpec)
	reg.stage.RunKey = testRunKey + ".md"
	reg.stage.Artifact = ArtifactKey(reg.stage.RunKey)
	r := newExecRunner(reg, fixtureExec(t, "final-no-updated-at"))
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("fixture .md lease: %+v", res)
	}
	if _, err := (&Runner{Exec: fixtureExec(t, "draft-final")}).Status(context.Background(), KindSpec, testRunKey+"/plan.md"); err != nil {
		t.Fatalf("plan-path spelling through the fixture: %v", err)
	}
}

func TestFixture_FinalThenDraftAndNeverFinal(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	reg.advanceErr = errors.New("persist failed")
	r := newExecRunner(reg, fixtureExec(t, "final-then-draft"))
	r.Tick(context.Background(), t0)
	reg.advanceErr = nil
	if res := r.Tick(context.Background(), t0.Add(testPoll)); res.Refused != 1 {
		t.Fatalf("fixture final-then-draft: %+v", res)
	}

	// A never-final document leaves the lease alone: no advance, no refusal,
	// no new generation, however far past the lease window the runner ticks.
	reg2 := newFakeRegistry(StageSpec)
	r2 := newExecRunner(reg2, fixtureExec(t, "never-final"))
	now := t0
	for i := 0; i < 3; i++ {
		res := r2.Tick(context.Background(), now)
		if res.Polled != 1 || res.Advanced != 0 || res.Refused != 0 || res.Errors != 0 {
			t.Fatalf("fixture never-final tick %d: %+v", i, res)
		}
		now = now.Add(testLeaseTTL + time.Second)
	}
	if len(reg2.advances) != 0 || len(reg2.refusals) != 0 || reg2.stage.Gen != 1 {
		t.Fatalf("fixture never-final: advances=%d refusals=%v gen=%d", len(reg2.advances), reg2.refusals, reg2.stage.Gen)
	}
}

func TestFixture_SupersededAndArchivedPark(t *testing.T) {
	for scenario, reason := range map[string]string{"superseded": RefuseReplacedDocument, "archived": RefuseArchivedDocument} {
		reg := newFakeRegistry(StagePlan)
		r := newExecRunner(reg, fixtureExec(t, scenario))
		if res := r.Tick(context.Background(), t0); res.Refused != 1 || res.Errors != 0 || res.Advanced != 0 {
			t.Fatalf("fixture %s: %+v", scenario, res)
		}
		if len(reg.refusals) != 1 || reg.refusals[0] != reason {
			t.Fatalf("fixture %s: refusals = %v", scenario, reg.refusals)
		}
	}
}

func TestBinaryExec_ReturnsStdoutOnFailure(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	out, err := BinaryExec("sh")(context.Background(), "", []string{"-c", `printf '{"error":"x"}'; echo oops >&2; exit 3`})
	if err == nil || !strings.Contains(string(out), `"error"`) || !strings.Contains(err.Error(), "oops") {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if out, err := BinaryExec("sh")(context.Background(), "", []string{"-c", "printf ok"}); err != nil || string(out) != "ok" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// --- Invariant: Hive never reads Spektacular document bodies ---------------

// TestNoDirectSpekDocumentReads scans this package's non-test sources: status
// facts still arrive through Exec. The v0.22 timestamped-id fallback may walk
// project directories to discover artifact names, but must not read document
// bodies or test fixtures.
func TestNoDirectFileAccess(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"os.Open", "os.ReadFile", "os.ReadDir", "os.OpenFile", "ioutil.Read", "testdata"}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range forbidden {
			if strings.Contains(string(src), f) {
				t.Fatalf("%s reaches for %q; Hive must not read Spektacular document bodies directly", name, f)
			}
		}
	}
}

// --- Unclaimed admission leases -------------------------------------------

func TestBinaryExec_Deadline(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		parentTimeout, execTimeout time.Duration
	}{
		// The deadline must leave sh time to start and print before it is
		// killed: 50ms flaked on loaded race runners with empty stdout
		// (#24351).
		{"per invocation", time.Hour, time.Second},
		{"earlier caller", time.Second, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), tc.parentTimeout)
			defer cancel()
			start := time.Now()
			out, err := binaryExec("sh", tc.execTimeout, 20*time.Millisecond)(ctx, "", []string{"-c", "printf partial; exec sleep 30"})
			if !errors.Is(err, context.DeadlineExceeded) || string(out) != "partial" {
				t.Fatalf("got %q, %v; want partial stdout and deadline exceeded", out, err)
			}
			if time.Since(start) > 10*time.Second {
				t.Fatal("invocation did not return promptly")
			}
		})
	}
}

func TestBinaryExec_BoundsInheritedOutputPipes(t *testing.T) {
	start := time.Now()
	out, err := binaryExec("sh", time.Second, 20*time.Millisecond)(context.Background(), "", []string{"-c", "sleep 5 & echo $!"})
	// The child holds stdout/stderr open after the shell exits. Clean it up.
	var pid int
	if _, scanErr := fmt.Sscan(string(out), &pid); scanErr != nil {
		t.Fatalf("child pid: %q: %v", out, scanErr)
	}
	child, findErr := os.FindProcess(pid)
	if findErr != nil {
		t.Fatal(findErr)
	}
	defer child.Kill()
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("got %v, want exec.ErrWaitDelay", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("inherited output pipes blocked invocation")
	}
}

func TestPlanTaskRepo(t *testing.T) {
	for _, tc := range []struct{ name, location, want string }{
		{"owner/repo", "", "owner/repo"},
		{"repo", "git@github.com:owner/repo.git", "owner/repo"},
		{"repo", "github.com/owner/repo/", "owner/repo"},
		{"repo", "/abs/path/repo", "repo"},
		{"repo", "", "repo"},
	} {
		if got := planTaskRepo(tc.name, tc.location); got != tc.want {
			t.Errorf("planTaskRepo(%q, %q) = %q, want %q", tc.name, tc.location, got, tc.want)
		}
	}
}

// unexpectedExtensionExec mimics the pinned CLI's `file read`:
// extension-bearing paths are rejected and the extension-less address is
// served; `status` reports a plan without task structure.
func unexpectedExtensionExec(files map[string]string, reads *[]string) ExecFunc {
	return func(_ context.Context, _ string, args []string) ([]byte, error) {
		if len(args) >= 2 && args[0] == verbStatus {
			return []byte(statusReportJSON(KindPlan, args[1], DocumentFinal, nil)), nil
		}
		if len(args) >= 4 && args[1] == verbFile && args[2] == verbRead {
			path := strings.Join(args[3:], "/")
			*reads = append(*reads, path)
			if filepath.Ext(args[3]) != "" {
				return []byte(`{"error":true,"code":"unexpected_extension","message":"path must not carry an extension"}`), errors.New("exit status 1")
			}
			if out, ok := files[path]; ok {
				return []byte(out), nil
			}
			return []byte(`{"error":true,"code":"not_found","message":"file not found"}`), errors.New("exit status 1")
		}
		return nil, fmt.Errorf("unexpected args: %v", args)
	}
}

func TestReadSpec_RetriesWithoutExtension(t *testing.T) {
	var reads []string
	r := &Runner{Exec: unexpectedExtensionExec(map[string]string{"feature-x": "# spec body"}, &reads)}
	body, err := r.ReadSpec(context.Background(), "feature-x")
	if err != nil || body != "# spec body" {
		t.Fatalf("ReadSpec = %q, %v", body, err)
	}
	if strings.Join(reads, ",") != "feature-x.md,feature-x" {
		t.Fatalf("reads = %v", reads)
	}
	reads = nil
	if _, err := r.ReadSpec(context.Background(), "missing"); !isNotFound(err) {
		t.Fatalf("missing spec err = %v, want not found", err)
	}
	if _, err := r.readFileInDir(context.Background(), "", KindSpec, "x", ".md"); !isUnexpectedExtension(err) {
		t.Fatalf("extension-only path err = %v, want unexpected_extension without retry", err)
	}
}

func TestExportPlanWithFallback_PlanWithoutTasksReadsTheDocument(t *testing.T) {
	var reads []string
	r := &Runner{Exec: unexpectedExtensionExec(map[string]string{"feature-y/plan": spekNativePlanMD}, &reads)}
	plan, err := r.ExportPlanWithFallback(context.Background(), "feature-y")
	if err != nil {
		t.Fatalf("ExportPlanWithFallback: %v (reads %v)", err, reads)
	}
	if len(plan.Tasks) != 3 || plan.Tasks[0].Ref != "P1.1" {
		t.Fatalf("plan = %+v", plan)
	}
	if got := strings.Join(reads, ","); got != "feature-y/plan" {
		t.Fatalf("reads = %s", got)
	}
	// No document either: the error names both failures.
	reads = nil
	r = &Runner{Exec: unexpectedExtensionExec(nil, &reads)}
	if _, err := r.ExportPlanWithFallback(context.Background(), "feature-z"); err == nil || !strings.Contains(err.Error(), "fallback failed") {
		t.Fatalf("missing document err = %v", err)
	}
}
