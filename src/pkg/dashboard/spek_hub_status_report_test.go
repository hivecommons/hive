package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// spekStatusReportJSON is a `spektacular status <name> --format json` report
// in the shape of the pinned release (pkg/spektacular/testdata/status-0.35.0):
// for StageSpec the spec has documentStatus and no plan; for StagePlan the
// spec is final and its plan has documentStatus. The workflow block is the
// stage's workflow on name.
func spekStatusReportJSON(stage, name, documentStatus, currentStep string) []byte {
	spec := map[string]any{"name": name, "state": "specified", "document_status": documentStatus, "current_step": currentStep, "depends_on": []string{}, "plan": nil}
	if stage == StagePlan {
		spec["document_status"], spec["current_step"] = "final", "finished"
		spec["plan"] = map[string]any{"name": name, "document_status": documentStatus, "current_step": currentStep}
	}
	raw, err := json.Marshal(map[string]any{
		"epic": nil, "error": false, "requested": name, "specs": []any{spec},
		"workflow": map[string]any{"kind": stage, "name": name, "current_step": currentStep, "completed_steps": []string{"interview"}, "updated_at": "2026-09-22T13:30:00Z"},
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func TestSpekHubExecutorStatusReadsTheReport(t *testing.T) {
	answer := func(body []byte, err error) *SpekHubExecutor {
		e := &SpekHubExecutor{}
		e.Exec = func(_ context.Context, _ string, _ []string, _ string, _ ...string) ([]byte, error) {
			return body, err
		}
		return e
	}
	ctx := context.Background()

	// Spec: its own entry, with the workflow's completed steps.
	st, err := answer(spekStatusReportJSON(StageSpec, "s-1", "draft", "interview"), nil).spekStatus(ctx, "w", nil, StageSpec, "s-1")
	if err != nil || st.Name != "s-1" || st.DocumentStatus != "draft" || st.CurrentStep != "interview" || len(st.CompletedSteps) != 1 || st.Raw["name"] != "s-1" {
		t.Fatalf("spec status = %+v, %v", st, err)
	}

	// Plan: the spec's plan entry; the spec workflow adds no steps to it.
	st, err = answer(spekStatusReportJSON(StagePlan, "s-1", "final", "finished"), nil).spekStatus(ctx, "w", nil, StagePlan, "s-1")
	if err != nil || st.DocumentStatus != "final" || st.CurrentStep != "finished" || len(st.CompletedSteps) != 1 {
		t.Fatalf("plan status = %+v, %v", st, err)
	}
	if _, isPlan := st.Raw["tasks"]; isPlan || st.Raw["name"] != "s-1" {
		t.Fatalf("plan raw = %+v", st.Raw)
	}

	// A spec with no plan yet: not found, which the executor treats as missing.
	if _, err := answer(spekStatusReportJSON(StageSpec, "s-1", "final", ""), nil).spekStatus(ctx, "w", nil, StagePlan, "s-1"); !isSpekArtifactNotFound(err) {
		t.Fatalf("plan before it exists: %v", err)
	}

	// An epic report lists several specs; one not named is not found.
	epic := []byte(`{"specs":[{"name":"a","document_status":"final"},{"name":"b","document_status":"draft"}],"workflow":null}`)
	if st, err := answer(epic, nil).spekStatus(ctx, "w", nil, StageSpec, "b"); err != nil || st.DocumentStatus != "draft" || st.CompletedSteps != nil {
		t.Fatalf("epic member = %+v, %v", st, err)
	}
	if _, err := answer(epic, nil).spekStatus(ctx, "w", nil, StageSpec, "c"); !isSpekArtifactNotFound(err) {
		t.Fatalf("spec missing from an epic report: %v", err)
	}

	// A file-address spelling of the requested name matches its bare entry.
	if st, err := answer(epic, nil).spekStatus(ctx, "w", nil, StageSpec, "b.md"); err != nil || st.Name != "b" {
		t.Fatalf("file-address spelling = %+v, %v", st, err)
	}

	// CLI failures and malformed output surface as errors.
	if _, err := answer([]byte(`{"error":true,"code":"artifact_not_found"}`), errors.New("exit status 1")).spekStatus(ctx, "w", nil, StageSpec, "x"); err == nil || !strings.Contains(err.Error(), "spektacular status x") {
		t.Fatalf("exec failure: %v", err)
	}
	for name, body := range map[string]string{
		"not json":   `{`,
		"bad spec":   `{"specs":[7]}`,
		"bad plan":   `{"specs":[{"name":"x","plan":7}]}`,
		"null specs": `{"workflow":null}`,
	} {
		if _, err := answer([]byte(body), nil).spekStatus(ctx, "w", nil, StagePlan, "x"); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

// TestSpekHubExecutorStatusNeverRebinds pins hivecommons/hive#20858: upstream
// resolves a plan name through its `spec:` frontmatter and an epic name to its
// members, so `status X` can list one spec S != X with S's own plan. The hub
// must not report S's status as X's (the observer refuses the same report,
// #8227), so neither a lone differently named spec nor a plan named for
// another artifact is accepted.
func TestSpekHubExecutorStatusNeverRebinds(t *testing.T) {
	answer := func(body []byte) *SpekHubExecutor {
		e := &SpekHubExecutor{}
		e.Exec = func(_ context.Context, _ string, _ []string, _ string, _ ...string) ([]byte, error) {
			return body, nil
		}
		return e
	}
	ctx := context.Background()

	// A single spec with a different name: refused for both stages, even
	// though its document (and its plan) are final.
	other := spekStatusReportJSON(StagePlan, "other-spec", "final", "finished")
	for _, kind := range []string{StageSpec, StagePlan} {
		st, err := answer(other).spekStatus(ctx, "w", nil, kind, "x")
		if err == nil {
			t.Fatalf("%s: single spec %q accepted as %q: %+v", kind, "other-spec", "x", st)
		}
		if !strings.Contains(err.Error(), `no spec named "x"`) {
			t.Fatalf("%s: err = %v, want the unlisted-spec refusal", kind, err)
		}
	}

	// A plan name resolved through `spec:` frontmatter: the report lists the
	// spec the plan names, whose own plan is final. Asking for the plan name
	// must not return that spec's plan.
	frontmatter := []byte(`{"requested":"p-1","specs":[{"name":"s-1","document_status":"final","plan":{"name":"s-1","document_status":"final","current_step":"finished"}}],"workflow":null}`)
	if st, err := answer(frontmatter).spekStatus(ctx, "w", nil, StagePlan, "p-1"); err == nil {
		t.Fatalf("plan resolved through spec: frontmatter attributed to p-1: %+v", st)
	}

	// The spec matches but its plan carries another name: refused, never
	// reported as the requested artifact's plan.
	mismatched := []byte(`{"specs":[{"name":"s-1","document_status":"final","plan":{"name":"s-2","document_status":"final"}}],"workflow":null}`)
	st, err := answer(mismatched).spekStatus(ctx, "w", nil, StagePlan, "s-1")
	if err == nil || !strings.Contains(err.Error(), `plan "s-2" does not match requested "s-1"`) {
		t.Fatalf("mismatched plan = %+v, %v", st, err)
	}
	if isSpekArtifactNotFound(err) {
		t.Fatalf("mismatched plan read as missing: %v", err)
	}

	// An epic name resolves to its members: a report for the epic lists only
	// member specs, none of which is the epic itself.
	epic := []byte(`{"epic":{"name":"e-1"},"requested":"e-1","specs":[{"name":"m-1","document_status":"final","plan":{"name":"m-1","document_status":"final"}}],"workflow":null}`)
	for _, kind := range []string{StageSpec, StagePlan} {
		if st, err := answer(epic).spekStatus(ctx, "w", nil, kind, "e-1"); err == nil {
			t.Fatalf("%s: epic member attributed to the epic: %+v", kind, st)
		}
	}
}
