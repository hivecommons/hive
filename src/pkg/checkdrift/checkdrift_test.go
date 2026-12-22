package checkdrift

import (
	"strings"
	"testing"
)

// plukPublished is the workflow evidence hivecommons/pluk actually produced:
// the workflow publishes the matrix job with the runner name in the context.
func plukPublished() []PublishedContext {
	return []PublishedContext{
		{Name: "test (ubuntu-latest, 22)", Workflow: ".github/workflows/ci.yml", Event: "push"},
		{Name: "test (macos-latest, 24)", Workflow: ".github/workflows/ci.yml", Event: "push"},
		{Name: "test (ubuntu-latest, 26)", Workflow: ".github/workflows/ci.yml", Event: "push"},
	}
}

// TestPlukShapeIsDetected is the incident: protection requires the short
// matrix form, the workflow publishes the long one. Every pair must be
// reported in one finding, with the exact recommendation naming the
// published context to require instead.
func TestPlukShapeIsDetected(t *testing.T) {
	required := []string{"test (26)", "test (22)", "test (24)"}
	f := Evaluate("hivecommons/pluk", required, true, plukPublished())

	if f.Unknown {
		t.Fatalf("pluk finding reported unknown, want drift")
	}
	if len(f.Mismatches) != 3 {
		t.Fatalf("mismatches = %d (%+v), want 3", len(f.Mismatches), f.Mismatches)
	}
	want := map[string]string{
		"test (22)": "test (ubuntu-latest, 22)",
		"test (24)": "test (macos-latest, 24)",
		"test (26)": "test (ubuntu-latest, 26)",
	}
	for _, m := range f.Mismatches {
		if m.Kind != KindMatrixDetail {
			t.Errorf("%s kind = %q, want %q", m.Required, m.Kind, KindMatrixDetail)
		}
		if m.ClosestPublished != want[m.Required] {
			t.Errorf("%s closest = %q, want %q", m.Required, m.ClosestPublished, want[m.Required])
		}
		if !strings.Contains(m.Recommendation, `require "`+want[m.Required]+`" instead`) {
			t.Errorf("%s recommendation = %q, want it to name the published context to require", m.Required, m.Recommendation)
		}
	}
	// Mismatches are ordered by the required context, so the board is stable.
	if f.Mismatches[0].Required != "test (22)" || f.Mismatches[2].Required != "test (26)" {
		t.Errorf("mismatch order = %v, want sorted by required", []string{f.Mismatches[0].Required, f.Mismatches[1].Required, f.Mismatches[2].Required})
	}
}

// TestSatisfiedConfigurationReportsNothing: when every required context is
// published, the evaluator must stay silent.
func TestSatisfiedConfigurationReportsNothing(t *testing.T) {
	published := []PublishedContext{
		{Name: "unit", Workflow: ".github/workflows/ci.yml", Event: "pull_request"},
		{Name: "lint", Workflow: ".github/workflows/ci.yml", Event: "pull_request"},
	}
	f := Evaluate("acme/widget", []string{"unit", "lint"}, true, published)
	if f.Unknown || f.HasDrift() || len(f.Mismatches) != 0 {
		t.Fatalf("satisfied configuration produced %+v, want nothing", f)
	}
}

// TestScheduledWorkflowCountsAsPublished: a context produced only by a
// scheduled workflow is published, not drift.
func TestScheduledWorkflowCountsAsPublished(t *testing.T) {
	published := []PublishedContext{
		{Name: "nightly-e2e", Workflow: ".github/workflows/nightly.yml", Event: "schedule"},
	}
	f := Evaluate("acme/widget", []string{"nightly-e2e"}, true, published)
	if f.HasDrift() {
		t.Fatalf("scheduled-only context reported as drift: %+v", f)
	}
}

// TestUnreadableProtectionIsUnknown: an App that cannot read branch
// protection yields unknown, never drift.
func TestUnreadableProtectionIsUnknown(t *testing.T) {
	f := Evaluate("acme/widget", []string{"test (22)"}, false, plukPublished())
	if !f.Unknown {
		t.Fatalf("unreadable protection reported %+v, want unknown", f)
	}
	if f.HasDrift() {
		t.Fatalf("unreadable protection has drift mismatches: %+v", f.Mismatches)
	}
	if !strings.Contains(f.Summary(), "could not be read") {
		t.Fatalf("summary = %q, want it to say protection could not be read", f.Summary())
	}
}

// TestUnpublishedContextNamesClosest: a context nothing close publishes is
// drift with a closest-name hint when one exists.
func TestUnpublishedContextNamesClosest(t *testing.T) {
	published := []PublishedContext{{Name: "build-and-test", Workflow: ".github/workflows/ci.yml", Event: "push"}}
	f := Evaluate("acme/widget", []string{"build"}, true, published)
	if len(f.Mismatches) != 1 {
		t.Fatalf("mismatches = %+v, want 1", f.Mismatches)
	}
	m := f.Mismatches[0]
	if m.Kind != KindUnpublished {
		t.Errorf("kind = %q, want %q", m.Kind, KindUnpublished)
	}
	if m.ClosestPublished != "build-and-test" {
		t.Errorf("closest = %q, want build-and-test", m.ClosestPublished)
	}
}

// TestStoreRecordsUnsatisfiable pins the lookup EvaluateCommitCI uses to
// rewrite its reason.
func TestStoreRecordsUnsatisfiable(t *testing.T) {
	t.Cleanup(func() { Replace(nil) })
	// pluk also publishes a plain `unit` context, so the required `unit` is
	// satisfied and must not be recorded alongside the matrix-detail drift.
	published := append(plukPublished(), PublishedContext{Name: "unit", Workflow: ".github/workflows/ci.yml", Event: "pull_request"})
	Replace([]Finding{
		Evaluate("HiveCommons/Pluk", []string{"test (22)", "unit"}, true, published),
		Evaluate("acme/widget", []string{"unit"}, true, []PublishedContext{{Name: "unit"}}),
	})
	if !Unsatisfiable("hivecommons/pluk", "test (22)") {
		t.Error("test (22) should be recorded unsatisfiable for pluk")
	}
	if Unsatisfiable("hivecommons/pluk", "unit") {
		t.Error("unit is published and must not be recorded unsatisfiable")
	}
	if Unsatisfiable("acme/widget", "test (22)") {
		t.Error("satisfied repository must not leak another repo's mismatch")
	}
	findings := Findings()
	if len(findings) != 1 || findings[0].Repo != "HiveCommons/Pluk" {
		t.Fatalf("findings = %+v, want only pluk", findings)
	}
}

// TestSummaryRendersEachShape pins the one-liner the dashboard health rows
// show for every finding shape: unknown with and without a detail, and drift
// with a closest published context and with nothing close at all.
func TestSummaryRendersEachShape(t *testing.T) {
	if got := (Finding{Repo: "acme/widget", Unknown: true}).Summary(); got != "branch protection could not be read" {
		t.Errorf("bare unknown summary = %q, want the generic sentence", got)
	}
	if got := (Finding{Repo: "acme/widget", Unknown: true, Detail: "403 from the protection endpoint"}).Summary(); got != "403 from the protection endpoint" {
		t.Errorf("unknown summary = %q, want its detail", got)
	}
	// `zzz` shares no prefix with anything pluk published, so it exercises
	// both the "(nothing published)" clause and the no-closest
	// recommendation; `test (22)` exercises the matrix-detail clause.
	f := Evaluate("acme/widget", []string{"test (22)", "zzz"}, true, plukPublished())
	want := `test (22) -> test (ubuntu-latest, 22); zzz -> (nothing published)`
	if got := f.Summary(); got != want {
		t.Errorf("drift summary = %q, want %q", got, want)
	}
	var none Mismatch
	for _, m := range f.Mismatches {
		if m.Required == "zzz" {
			none = m
		}
	}
	if none.ClosestPublished != "" || none.Kind != KindUnpublished || !strings.Contains(none.Recommendation, "no workflow has published it") {
		t.Errorf("zzz mismatch = %+v, want the no-closest unpublished recommendation", none)
	}
}

// TestCountsSplitsDriftFromUnknown: the aggregate the public health surface
// serves counts drifted and unknown repositories separately, and satisfied
// repositories (which Replace still stores) count as neither.
func TestCountsSplitsDriftFromUnknown(t *testing.T) {
	t.Cleanup(func() { Replace(nil) })
	Replace([]Finding{
		{Repo: "acme/drifted", Mismatches: []Mismatch{{Required: "test (22)", Kind: KindMatrixDetail}}},
		{Repo: "acme/unknown", Unknown: true, Detail: "unreadable"},
		{Repo: "acme/satisfied"},
	})
	drifted, unknown := Counts()
	if drifted != 1 || unknown != 1 {
		t.Fatalf("Counts() = %d drifted, %d unknown; want 1, 1", drifted, unknown)
	}
}
