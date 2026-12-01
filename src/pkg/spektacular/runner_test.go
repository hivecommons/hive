package spektacular

import (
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
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/escalate"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/planning"
)

const (
	testRunKey   = "20260922132517-hcl-encoding-helpers"
	testRepo     = "myorg/repo1"
	testTaskID   = "task-8303"
	testIdentity = "c-8303"
	testPoll     = time.Minute
	testLeaseTTL = 10 * time.Minute
)

var t0 = time.Date(2026, 9, 22, 13, 0, 0, 0, time.UTC)

// scriptedExec answers `status` calls from a fixed sequence (the last entry
// repeats) and `plan file read <name> plan` from files; it records every args
// slice. ExportPlan reads the same `status` report Status does, so a plan
// stage that reaches final consumes two entries: the status poll and the
// task-list read.
type scriptedExec struct {
	mu       sync.Mutex
	statuses []string
	files    map[string]string
	calls    [][]string
	idx      int
}

func (s *scriptedExec) exec(_ context.Context, args []string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, append([]string(nil), args...))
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

func (s *scriptedExec) statusCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if len(c) >= 1 && c[0] == verbStatus {
			n++
		}
	}
	return n
}

// statusTasks is a plan's task list as the status report prints it
// (spektacular internal/plantask.ExportTask).
var statusTasks = []map[string]any{
	{"id": "T1", "title": "Add encoding helpers", "milestone": 1, "repo": map[string]string{"name": "hivecommons/hive", "location": ""}, "depends_on": []string{}, "execution": map[string]string{"type": "agent", "reason": ""}, "completed": false},
	{"id": "T2", "title": "Wire helpers into the parser", "milestone": 1, "repo": map[string]string{"name": "", "location": ""}, "depends_on": []string{"T1"}, "execution": map[string]string{"type": "agent", "reason": ""}, "completed": false},
	{"id": "T3", "title": "Sign off on the public API", "milestone": 2, "repo": map[string]string{"name": "", "location": ""}, "depends_on": []string{"T2"}, "execution": map[string]string{"type": "human", "reason": "needs a maintainer"}, "completed": false},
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

// fakeRegistry is an in-memory lease registry with the same generation and
// expiry rules the dashboard applies.
type fakeRegistry struct {
	mu         sync.Mutex
	stage      Stage
	present    bool
	gen        uint64
	listErr    error
	advanceErr error
	retryErr   error
	advances   []Stage
	receipts   []outputschema.StageReceipt
	plans      []*Plan
	retries    []Stage
	refusals   []string
}

func newFakeRegistry(stage string) *fakeRegistry {
	return &fakeRegistry{present: true, gen: 1, stage: Stage{
		RunKey: testRunKey, Artifact: testRunKey, Stage: stage, Identity: testIdentity,
		TaskID: testTaskID, Repo: testRepo, Gen: 1, ExpiresAt: t0.Add(testLeaseTTL),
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

func (f *fakeRegistry) Advance(_ context.Context, st Stage, _ ArtifactStatus, receipt outputschema.StageReceipt, plan *Plan, now time.Time) error {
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
	f.stage.ExpiresAt = now.Add(testLeaseTTL)
	return nil
}

func (f *fakeRegistry) Retry(_ context.Context, st Stage, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.retryErr != nil {
		return f.retryErr
	}
	f.retries = append(f.retries, st)
	f.gen++
	f.stage.Gen = f.gen
	f.stage.ExpiresAt = now.Add(testLeaseTTL)
	return nil
}

func (f *fakeRegistry) Refuse(_ Stage, reason string, _ *ArtifactStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusals = append(f.refusals, reason)
}

type escalations struct {
	mu     sync.Mutex
	events []escalate.Event
}

func (e *escalations) record(ev escalate.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, ev)
}

func newRunner(reg Registry, ex *scriptedExec, esc *escalations) *Runner {
	return &Runner{
		Exec:     ex.exec,
		Poll:     testPoll,
		Registry: reg,
		Escalate: esc.record,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func validateReceipt(t *testing.T, r outputschema.StageReceipt) {
	t.Helper()
	raw, err := json.Marshal(outputschema.AgentReport{
		Lane: "runs", Kind: outputschema.KindStageReceipt, Summary: "stage receipt",
		Findings: []outputschema.Finding{}, PRsOpened: []outputschema.PROpened{}, BeadsFiled: []outputschema.BeadFiled{},
		Receipt: &r,
	})
	if err != nil {
		t.Fatalf("marshal receipt: %v", err)
	}
	if _, err := outputschema.Validate(raw); err != nil {
		t.Fatalf("receipt does not satisfy outputschema: %v\n%s", err, raw)
	}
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
	// A document with no frontmatter reports no document_status: still draft.
	blank := `{"specs":[{"name":"` + testRunKey + `","document_status":"","current_step":""}]}`
	st, err := (&Runner{Exec: (&scriptedExec{statuses: []string{blank}}).exec}).Status(context.Background(), KindSpec, testRunKey)
	if err != nil || st.DocumentStatus != DocumentDraft {
		t.Fatalf("blank document_status = %+v err=%v, want draft", st, err)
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
				t.Fatalf("CLI asked for %q, want bare %q (call %v)", call[2], bare, call)
			}
		}
	}
	// Two leases spelled differently key the same stage state in the runner.
	if stageKey(Stage{RunKey: ArtifactKey(bare + ".md"), Stage: StageSpec}) != stageKey(Stage{RunKey: ArtifactKey(bare), Stage: StageSpec}) {
		t.Fatal("stage keys differ across spellings")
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
		"unknown status":  {statusJSON(KindSpec, testRunKey, DocumentStatus("archived")), new(*ContractError)},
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
	if plan.Tasks[0].Ref != "T1" || plan.Tasks[0].ID != "T1" || plan.Tasks[0].Repo != "hivecommons/hive" || plan.Tasks[0].Execution != executionAgentSuitable {
		t.Fatalf("T1 = %+v", plan.Tasks[0])
	}
	if strings.Join(ex.calls[0], " ") != "status "+testRunKey+" --format json" {
		t.Fatalf("export asked %v, want the status report", ex.calls[0])
	}
	tasks := agentparse.ParseTaskList(agentparse.SplitLines(RenderTaskList(plan)))
	if len(tasks) != 3 {
		t.Fatalf("rendered task list parsed into %d tasks: %q", len(tasks), RenderTaskList(plan))
	}
	if tasks[1].Ref != "T2" || len(tasks[1].DependsOn) != 1 || tasks[1].DependsOn[0] != "T1" || tasks[1].Execution != agentparse.ExecutionAgentSuitable {
		t.Fatalf("T2 = %+v, want depends on T1 and agent_suitable", tasks[1])
	}
	if tasks[2].Execution != agentparse.ExecutionHumanRequired {
		t.Fatalf("T3 execution = %q", tasks[2].Execution)
	}
	// A task without a ref is numbered so dependencies still resolve.
	rendered := RenderTaskList(Plan{Tasks: []PlanTask{{Title: "Untagged"}}})
	if !strings.Contains(rendered, "[T1] Untagged") {
		t.Fatalf("rendered = %q", rendered)
	}

	isContract := func(err error) bool { var ce *ContractError; return errors.As(err, &ce) }
	isNotFound := func(err error) bool { var nf *NotFoundError; return errors.As(err, &nf) }
	unknownExec := []map[string]any{{"id": "T1", "title": "x", "repo": map[string]string{"name": ""}, "depends_on": []string{}, "execution": map[string]string{"type": "robot"}}}
	for name, tc := range map[string]struct {
		body string
		want func(error) bool
	}{
		"bad json":       {`{`, isContract},
		"no plan":        {statusJSON(KindSpec, testRunKey, DocumentFinal), isNotFound},
		"draft plan":     {statusJSON(KindPlan, testRunKey, DocumentDraft), func(err error) bool { return isContract(err) && !errors.Is(err, errPlanWithoutTasks) }},
		"no tasks":       {statusReportJSON(KindPlan, testRunKey, DocumentFinal, nil), func(err error) bool { return errors.Is(err, errPlanWithoutTasks) }},
		"unknown exec":   {statusReportJSON(KindPlan, testRunKey, DocumentFinal, unknownExec), func(err error) bool { return isContract(err) && !errors.Is(err, errPlanWithoutTasks) }},
		"verb error":     {`ERR:{"error":true,"code":"backend","message":"store unreachable"}`, func(err error) bool { var ve *VerbError; return errors.As(err, &ve) }},
		"other spec":     {statusJSON(KindPlan, "other", DocumentFinal), isContract},
		"error envelope": {`{"error":true,"code":"artifact_not_found","message":"gone"}`, isNotFound},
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
	if _, err := r.ExportPlanFallback(context.Background(), " "); err == nil {
		t.Fatal("empty fallback name accepted")
	}
	if _, err := taskExecution("robot"); err == nil {
		t.Fatal("unknown execution type accepted")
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

func TestTick_DraftThenFinalAdvancesOnceAndWritesOneReceipt(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	ex := &scriptedExec{statuses: []string{
		statusJSON(KindSpec, testRunKey, DocumentDraft),
		statusJSON(KindSpec, testRunKey, DocumentDraft),
		statusJSON(KindSpec, testRunKey, DocumentFinal),
	}}
	esc := &escalations{}
	r := newRunner(reg, ex, esc)

	now := t0
	var total TickResult
	for i := 0; i < 3; i++ {
		res := r.Tick(context.Background(), now)
		total.Advanced += res.Advanced
		total.Polled += res.Polled
		now = now.Add(testPoll)
	}
	if total.Advanced != 1 || total.Polled != 3 {
		t.Fatalf("after draft, draft, final: %+v", total)
	}
	if len(reg.advances) != 1 || reg.advances[0].Stage != StageSpec || len(reg.receipts) != 1 {
		t.Fatalf("advances = %+v receipts = %d", reg.advances, len(reg.receipts))
	}
	if reg.stage.Stage != StagePlan || reg.stage.Gen != 2 {
		t.Fatalf("registry stage after advance = %+v", reg.stage)
	}
	if reg.plans[0] != nil {
		t.Fatal("a spec advance must not carry a plan import")
	}
	receipt := reg.receipts[0]
	validateReceipt(t, receipt)
	if receipt.Stage != StageSpec || receipt.Generation != 1 || receipt.WorkKey != testRepo+"!"+testRunKey || receipt.AssignmentID != testTaskID {
		t.Fatalf("receipt = %+v", receipt)
	}
	if len(esc.events) != 0 || len(reg.retries) != 0 || len(reg.refusals) != 0 {
		t.Fatalf("unexpected side effects: esc=%d retries=%d refusals=%v", len(esc.events), len(reg.retries), reg.refusals)
	}

	// The next tick polls the NEW stage (plan) under the new generation, and the
	// old spec stage is never advanced twice.
	ex.statuses = append(ex.statuses, statusJSON(KindPlan, testRunKey, DocumentDraft))
	ex.idx = len(ex.statuses) - 1
	res := r.Tick(context.Background(), now)
	if res.Advanced != 0 || res.Polled != 1 || len(reg.advances) != 1 {
		t.Fatalf("plan-stage tick = %+v advances=%d", res, len(reg.advances))
	}
	last := ex.calls[len(ex.calls)-1]
	if strings.Join(last, " ") != "status "+testRunKey+" --format json" {
		t.Fatalf("next poll asked %v, want the status report", last)
	}
}

func TestTick_NeverFinalRetriesOnceThenEscalatesWithNoThirdGeneration(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	ex := &scriptedExec{statuses: []string{statusJSON(KindPlan, testRunKey, DocumentDraft)}}
	esc := &escalations{}
	r := newRunner(reg, ex, esc)

	if res := r.Tick(context.Background(), t0); res.Retried != 0 || res.Escalated != 0 {
		t.Fatalf("first tick before expiry = %+v", res)
	}
	// First expiry: reclaim mints ONE retry generation.
	now := t0.Add(testLeaseTTL + time.Second)
	if res := r.Tick(context.Background(), now); res.Retried != 1 || res.Escalated != 0 {
		t.Fatalf("first expiry = %+v", res)
	}
	if reg.stage.Gen != 2 || len(reg.retries) != 1 {
		t.Fatalf("after first expiry gen=%d retries=%d", reg.stage.Gen, len(reg.retries))
	}
	// Second expiry: budget (2) exhausted, escalation raised, no third generation.
	now = now.Add(testLeaseTTL + time.Second)
	if res := r.Tick(context.Background(), now); res.Retried != 0 || res.Escalated != 1 {
		t.Fatalf("second expiry = %+v", res)
	}
	if len(esc.events) != 1 {
		t.Fatalf("escalations = %d, want 1", len(esc.events))
	}
	ev := esc.events[0]
	if ev.Severity != escalate.SeverityDecision || ev.RunKey != testRunKey || ev.Stage != StagePlan || ev.Gen != 2 || ev.Attempts != 2 || !ev.At.Equal(now) {
		t.Fatalf("escalation = %+v", ev)
	}
	// Any later tick is inert: no third generation, no second escalation.
	now = now.Add(testLeaseTTL + time.Second)
	if res := r.Tick(context.Background(), now); res.Polled != 0 || res.Retried != 0 || res.Escalated != 0 {
		t.Fatalf("post-escalation tick = %+v", res)
	}
	if reg.stage.Gen != 2 || len(reg.retries) != 1 || len(esc.events) != 1 || len(reg.advances) != 0 {
		t.Fatalf("third generation minted: gen=%d retries=%d esc=%d", reg.stage.Gen, len(reg.retries), len(esc.events))
	}
}

func TestTick_PlanFinalImportsStructuredPlanAsDraft(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	ex := &scriptedExec{statuses: []string{statusJSON(KindPlan, testRunKey, DocumentFinal)}}
	esc := &escalations{}
	r := newRunner(reg, ex, esc)

	if res := r.Tick(context.Background(), t0); res.Advanced != 1 {
		t.Fatalf("plan final tick = %+v", res)
	}
	if len(reg.plans) != 1 || reg.plans[0] == nil || len(reg.plans[0].Tasks) != 3 {
		t.Fatalf("plan import = %+v", reg.plans)
	}
	if reg.stage.Stage != StageImplement {
		t.Fatalf("stage after plan final = %q, want implement", reg.stage.Stage)
	}
	// The implement stage has no Spektacular document: the runner never polls it.
	before := ex.statusCalls()
	if res := r.Tick(context.Background(), t0.Add(testPoll)); res.Polled != 0 || ex.statusCalls() != before {
		t.Fatalf("implement stage was polled: %+v", res)
	}

	// The imported plan lands as a DRAFT (AutoApprove false): implement stays
	// gated until ApprovePlan, and no model is asked to redecompose.
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("bead store: %v", err)
	}
	epic, err := store.Create("hcl encoding helpers", beads.TypeEpic, beads.PriorityMedium, "architect", testRunKey)
	if err != nil {
		t.Fatalf("epic: %v", err)
	}
	result, err := planning.DecomposeFromOutput(store, epic, RenderTaskList(*reg.plans[0]), planning.Options{AutoApprove: false})
	if err != nil {
		t.Fatalf("DecomposeFromOutput: %v", err)
	}
	if len(result.Children) != 3 {
		t.Fatalf("children = %d", len(result.Children))
	}
	first, err := store.Get(result.Children[0].ID)
	if err != nil {
		t.Fatalf("first child: %v", err)
	}
	if first.Meta(planning.MetaPlanRepo) != "hivecommons/hive" {
		t.Fatalf("plan_repo = %q, want hivecommons/hive", first.Meta(planning.MetaPlanRepo))
	}
	got, _ := store.Get(epic.ID)
	if got.Meta(planning.MetaPlanStatus) != planning.PlanStatusDraft {
		t.Fatalf("plan_status = %q, want draft until ApprovePlan", got.Meta(planning.MetaPlanStatus))
	}
	if err := planning.ApprovePlan(store, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	got, _ = store.Get(epic.ID)
	if got.Meta(planning.MetaPlanStatus) != planning.PlanStatusApproved {
		t.Fatal("ApprovePlan did not approve")
	}
}

func TestTick_PlanFinalWithoutTasksFallsBackToPlanDocument(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	ex := &scriptedExec{
		statuses: []string{statusReportJSON(KindPlan, testRunKey, DocumentFinal, nil)},
		files: map[string]string{
			testRunKey: "- [T1] Add markdown fallback [agent_suitable]\n- [T2] Advance implement (depends: T1)\n",
		},
	}
	r := newRunner(reg, ex, &escalations{})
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

func TestTick_PlanFinalWithFailedExportDoesNotAdvance(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	// No task structure and no plan document to fall back to.
	ex := &scriptedExec{statuses: []string{statusReportJSON(KindPlan, testRunKey, DocumentFinal, nil)}}
	r := newRunner(reg, ex, &escalations{})
	if res := r.Tick(context.Background(), t0); res.Advanced != 0 || res.Errors != 1 {
		t.Fatalf("tick = %+v", res)
	}
	if len(reg.advances) != 0 {
		t.Fatal("advanced without a task list")
	}
	// A plan document that is no task list does not advance either.
	ex.files = map[string]string{testRunKey: "# prose only\n"}
	if res := r.Tick(context.Background(), t0.Add(testPoll)); res.Advanced != 0 || res.Errors != 1 {
		t.Fatalf("prose fallback tick = %+v", res)
	}
	// A zero-exit error envelope from the document read is an error too.
	ex.files = map[string]string{testRunKey: `{"error":true,"code":"backend","message":"store unreachable"}`}
	if _, err := r.ExportPlanFallback(context.Background(), testRunKey); err == nil {
		t.Fatal("zero-exit envelope from plan file read accepted")
	}
}

func TestTick_StalePlanStatusRefusesImplementAdvance(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	ex := &scriptedExec{statuses: []string{statusJSON(KindPlan, testRunKey, DocumentStale)}}
	r := newRunner(reg, ex, &escalations{})

	if res := r.Tick(context.Background(), t0); res.Refused != 1 || res.Advanced != 0 || res.Errors != 0 {
		t.Fatalf("stale tick = %+v", res)
	}
	if len(reg.refusals) != 1 || reg.refusals[0] != RefuseStalePlan {
		t.Fatalf("refusals = %+v", reg.refusals)
	}
	if len(reg.advances) != 0 || len(reg.plans) != 0 {
		t.Fatalf("stale plan advanced/imported: advances=%d plans=%d", len(reg.advances), len(reg.plans))
	}
}

func TestTick_FinalThenDraftRefusesStalePlan(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	reg.advanceErr = errors.New("persist failed")
	ex := &scriptedExec{statuses: []string{
		statusJSON(KindPlan, testRunKey, DocumentFinal),
		statusJSON(KindPlan, testRunKey, DocumentDraft),
	}}
	r := newRunner(reg, ex, &escalations{})

	// final observed, but the task-list read takes the second, draft, entry
	// and refuses a plan that is no longer final, so nothing advances.
	if res := r.Tick(context.Background(), t0); res.Errors != 1 || res.Advanced != 0 {
		t.Fatalf("final tick = %+v", res)
	}
	reg.advanceErr = nil
	// Same name flips back to draft: a stale plan. Refuse, never advance.
	if res := r.Tick(context.Background(), t0.Add(testPoll)); res.Refused != 1 || res.Advanced != 0 {
		t.Fatalf("draft-after-final tick = %+v", res)
	}
	if len(reg.refusals) != 1 || reg.refusals[0] != RefuseStalePlan {
		t.Fatalf("refusals = %v", reg.refusals)
	}
	// Refused stages are parked: not polled, not retried, not escalated even
	// past expiry, until the generation changes.
	if res := r.Tick(context.Background(), t0.Add(testLeaseTTL*3)); res.Polled != 0 || res.Retried != 0 || res.Escalated != 0 {
		t.Fatalf("parked tick = %+v", res)
	}
	if len(reg.advances) != 0 {
		t.Fatal("stale plan advanced")
	}
	// An operator reset (new generation) lets the runner look again.
	reg.stage.Gen = 9
	reg.stage.ExpiresAt = t0.Add(testLeaseTTL * 4)
	ex.statuses = []string{statusJSON(KindPlan, testRunKey, DocumentFinal)}
	ex.idx = 0
	if res := r.Tick(context.Background(), t0.Add(testLeaseTTL*3+testPoll)); res.Advanced != 1 {
		t.Fatalf("post-reset tick = %+v", res)
	}
}

func TestTick_VanishedAfterObservationRefusesRebind(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	ex := &scriptedExec{statuses: []string{statusJSON(KindSpec, testRunKey, DocumentDraft), notFoundJSON}}
	esc := &escalations{}
	r := newRunner(reg, ex, esc)
	r.Tick(context.Background(), t0)
	if res := r.Tick(context.Background(), t0.Add(testPoll)); res.Refused != 1 {
		t.Fatalf("vanished tick = %+v", res)
	}
	if len(reg.refusals) != 1 || reg.refusals[0] != RefuseReplacedDocument {
		t.Fatalf("refusals = %v", reg.refusals)
	}
	if len(reg.advances) != 0 || len(reg.retries) != 0 || len(esc.events) != 0 {
		t.Fatal("a replaced document must not advance, retry, or escalate on its own")
	}
}

func TestTick_MissingFromTheStartIsAnErrorAndStillExpires(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	ex := &scriptedExec{statuses: []string{notFoundJSON}}
	esc := &escalations{}
	r := &Runner{Exec: ex.exec, Poll: testPoll, MaxRetries: 1, Registry: reg, Escalate: esc.record, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if res := r.Tick(context.Background(), t0); res.Errors != 1 || res.Refused != 0 {
		t.Fatalf("missing tick = %+v", res)
	}
	// Budget of 1: the first expiry escalates straight away.
	if res := r.Tick(context.Background(), t0.Add(testLeaseTTL+time.Second)); res.Escalated != 1 || res.Retried != 0 {
		t.Fatalf("expiry tick = %+v", res)
	}
	if len(esc.events) != 1 || len(reg.refusals) != 0 {
		t.Fatalf("esc=%d refusals=%v", len(esc.events), reg.refusals)
	}
}

func TestTick_PollIntervalAndHousekeeping(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	ex := &scriptedExec{statuses: []string{statusJSON(KindSpec, testRunKey, DocumentDraft)}}
	r := newRunner(reg, ex, &escalations{})
	r.Tick(context.Background(), t0)
	if res := r.Tick(context.Background(), t0.Add(testPoll/2)); res.Polled != 0 {
		t.Fatalf("polled inside the interval: %+v", res)
	}
	if res := r.Tick(context.Background(), t0.Add(testPoll)); res.Polled != 1 {
		t.Fatalf("not polled after the interval: %+v", res)
	}
	// A stage that disappears from the registry is forgotten.
	reg.present = false
	r.Tick(context.Background(), t0.Add(2*testPoll))
	if len(r.stages) != 0 {
		t.Fatalf("stale runner state kept: %d", len(r.stages))
	}
	// Registry errors are counted, not fatal.
	reg.listErr = errors.New("registry down")
	if res := r.Tick(context.Background(), t0.Add(3*testPoll)); res.Errors != 1 {
		t.Fatalf("registry error tick = %+v", res)
	}
	// Retry failures are counted and leave the budget untouched for next time.
	reg2 := newFakeRegistry(StageSpec)
	reg2.retryErr = errors.New("persist failed")
	r2 := newRunner(reg2, &scriptedExec{statuses: []string{statusJSON(KindSpec, testRunKey, DocumentDraft)}}, &escalations{})
	if res := r2.Tick(context.Background(), t0.Add(testLeaseTTL+time.Second)); res.Errors != 1 || res.Retried != 0 {
		t.Fatalf("retry failure tick = %+v", res)
	}
	// Nil receivers and a runner without a registry are inert.
	var nilRunner *Runner
	if res := nilRunner.Tick(context.Background(), t0); res != (TickResult{}) {
		t.Fatalf("nil runner tick = %+v", res)
	}
	if res := (&Runner{}).Tick(context.Background(), t0); res != (TickResult{}) {
		t.Fatalf("registry-less tick = %+v", res)
	}
	if (&Runner{}).maxRetries() != DefaultMaxRetries || (&Runner{MaxRetries: 4}).maxRetries() != 4 {
		t.Fatal("maxRetries default/override wrong")
	}
	if (&Runner{}).logger() == nil {
		t.Fatal("logger() returned nil")
	}
	if next := nextStage(StageImplement); next != "" {
		t.Fatalf("nextStage(implement) = %q", next)
	}
}

func TestRun_TicksUntilCancelled(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	ex := &scriptedExec{statuses: []string{statusJSON(KindSpec, testRunKey, DocumentFinal)}}
	r := newRunner(reg, ex, &escalations{})
	r.Poll = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx, func() time.Time { return t0 })
	}()
	deadline := time.After(2 * time.Second)
	for {
		reg.mu.Lock()
		n := len(reg.advances)
		reg.mu.Unlock()
		if n == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("Run never advanced the stage")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	<-done
	// A zero Poll falls back to a positive ticker interval.
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	(&Runner{Registry: reg}).Run(ctx2, nil)
}

// --- Receipt ---------------------------------------------------------------

func TestBuildReceipt_FallsBackWhenStatusLacksTimes(t *testing.T) {
	st := Stage{RunKey: testRunKey, Artifact: testRunKey, Stage: StageSpec, TaskID: testTaskID, Gen: 3}
	receipt := BuildReceipt(st, ArtifactStatus{Kind: KindSpec, Name: testRunKey, DocumentStatus: DocumentFinal}, t0)
	validateReceipt(t, receipt)
	if receipt.WorkKey != testRunKey || receipt.StartedAt != t0.Format(time.RFC3339Nano) || receipt.EndedAt != receipt.StartedAt {
		t.Fatalf("receipt = %+v", receipt)
	}
	if receipt.Artifacts[0].Repo != testRunKey {
		t.Fatalf("artifact repo fell back to %q", receipt.Artifacts[0].Repo)
	}
	// updated_at is a file mtime whenever no workflow state matches the
	// artifact, so it never stands in for closed_at: without closed_at the
	// receipt ends at the advance instant.
	updated := t0.Add(time.Hour)
	now := t0.Add(2 * time.Hour)
	receipt = BuildReceipt(st, ArtifactStatus{Kind: KindSpec, Name: testRunKey, DocumentStatus: DocumentFinal, CreatedAt: t0, UpdatedAt: updated}, now)
	if receipt.EndedAt != now.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("EndedAt = %s, want the advance instant, never updated_at", receipt.EndedAt)
	}
	// Two observations of the same final document that differ only in
	// updated_at (a checkout or reformat moved the mtime) are the same input.
	a := BuildReceipt(st, ArtifactStatus{Kind: KindSpec, Name: testRunKey, DocumentStatus: DocumentFinal, CreatedAt: t0, UpdatedAt: updated, ClosedAt: t0.Add(time.Hour)}, now)
	b := BuildReceipt(st, ArtifactStatus{Kind: KindSpec, Name: testRunKey, DocumentStatus: DocumentFinal, CreatedAt: t0, ClosedAt: t0.Add(time.Hour)}, now)
	if a.InputRevision != b.InputRevision {
		t.Fatalf("InputRevision moved with updated_at: %s vs %s", a.InputRevision, b.InputRevision)
	}
	withID := BuildReceipt(st, ArtifactStatus{Kind: KindSpec, Name: "000057_old", ArtifactID: "20260922132517-a1b2c3d4-new", DocumentStatus: DocumentFinal, CreatedAt: t0, ClosedAt: t0.Add(time.Hour)}, now)
	if withID.Artifacts[0].Path != "spec/20260922132517-a1b2c3d4-new" || withID.InputRevision == a.InputRevision {
		t.Fatalf("artifact_id was not used as receipt join key: %+v", withID)
	}
	if a.Provenance.Query != "spektacular status "+testRunKey+" --format json" || a.Engine.Version != PinnedVersion || a.ContractRevision != "spektacular-status/v2" {
		t.Fatalf("provenance query = %q", a.Provenance.Query)
	}
}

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
	return func(ctx context.Context, args []string) ([]byte, error) {
		t.Setenv("SPEK_FAKE_SCENARIO", scenario)
		t.Setenv("SPEK_FAKE_STATE", state)
		return inner(ctx, args)
	}
}

func TestFixture_DraftFinalThroughBinaryExec(t *testing.T) {
	reg := newFakeRegistry(StageSpec)
	r := &Runner{Exec: fixtureExec(t, "draft-final"), Poll: testPoll, Registry: reg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var advanced int
	for i := 0; i < 3; i++ {
		advanced += r.Tick(context.Background(), t0.Add(time.Duration(i)*testPoll)).Advanced
	}
	if advanced != 1 || reg.stage.Stage != StagePlan {
		t.Fatalf("fixture draft-final: advanced=%d stage=%q", advanced, reg.stage.Stage)
	}
	// The task list round-trips through the real CLI boundary too.
	plan, err := r.ExportPlan(context.Background(), testRunKey)
	if err != nil || len(plan.Tasks) != 3 {
		t.Fatalf("fixture export: %v %+v", err, plan)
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
	r := &Runner{Exec: fixtureExec(t, "final-no-updated-at"), Poll: testPoll, Registry: reg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("fixture final-no-updated-at: %+v", res)
	}
	if len(reg.receipts) != 1 || reg.receipts[0].EndedAt != t0.Format(time.RFC3339Nano) {
		t.Fatalf("receipt ended at the advance instant expected, got %+v", reg.receipts)
	}
}

func TestFixture_LeaseSpelledAsFileAddressPollsBareName(t *testing.T) {
	// The fixture answers artifact_not_found for `<name>.md`, exactly as the
	// real store does, so an advance proves the runner asked by bare name.
	reg := newFakeRegistry(StageSpec)
	reg.stage.RunKey = testRunKey + ".md"
	reg.stage.Artifact = ArtifactKey(reg.stage.RunKey)
	r := &Runner{Exec: fixtureExec(t, "final-no-updated-at"), Poll: testPoll, Registry: reg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if res := r.Tick(context.Background(), t0); res.Advanced != 1 || res.Errors != 0 {
		t.Fatalf("fixture .md lease: %+v", res)
	}
	if _, err := (&Runner{Exec: fixtureExec(t, "draft-final")}).Status(context.Background(), KindSpec, testRunKey+"/plan.md"); err != nil {
		t.Fatalf("plan-path spelling through the fixture: %v", err)
	}
}

func TestFixture_FinalThenDraftAndNeverFinal(t *testing.T) {
	reg := newFakeRegistry(StagePlan)
	reg.advanceErr = errors.New("persist failed")
	r := &Runner{Exec: fixtureExec(t, "final-then-draft"), Poll: testPoll, Registry: reg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r.Tick(context.Background(), t0)
	reg.advanceErr = nil
	if res := r.Tick(context.Background(), t0.Add(testPoll)); res.Refused != 1 {
		t.Fatalf("fixture final-then-draft: %+v", res)
	}

	reg2 := newFakeRegistry(StageSpec)
	esc := &escalations{}
	r2 := &Runner{Exec: fixtureExec(t, "never-final"), Poll: testPoll, Registry: reg2, Escalate: esc.record, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	now := t0
	for i := 0; i < 3; i++ {
		now = now.Add(testLeaseTTL + time.Second)
		r2.Tick(context.Background(), now)
	}
	if len(reg2.retries) != 1 || len(esc.events) != 1 || reg2.stage.Gen != 2 {
		t.Fatalf("fixture never-final: retries=%d esc=%d gen=%d", len(reg2.retries), len(esc.events), reg2.stage.Gen)
	}
}

func TestBinaryExec_ReturnsStdoutOnFailure(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	out, err := BinaryExec("sh")(context.Background(), []string{"-c", `printf '{"error":"x"}'; echo oops >&2; exit 3`})
	if err == nil || !strings.Contains(string(out), `"error"`) || !strings.Contains(err.Error(), "oops") {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if out, err := BinaryExec("sh")(context.Background(), []string{"-c", "printf ok"}); err != nil || string(out) != "ok" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// --- Invariant: Hive never opens a Spektacular file -----------------------

// TestNoDirectFileAccess scans this package's non-test sources: every fact
// about an artifact must arrive through Exec. The fixture directory is the
// only place a Spektacular-shaped file exists, and nothing here reads it.
func TestNoDirectFileAccess(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"os.Open", "os.ReadFile", "os.ReadDir", "os.OpenFile", "filepath.Walk", "ioutil.Read", "testdata"}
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
				t.Fatalf("%s reaches for %q; Hive must only learn about Spektacular artifacts through Exec", name, f)
			}
		}
	}
}
