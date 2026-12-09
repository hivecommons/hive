package openspec

import (
	"context"
	"strings"
	"testing"
)

func TestEngine_IdentityAndArtifactNames(t *testing.T) {
	e := NewEngine("openspec", (&scriptedExec{}).exec)
	if e.Name() != "openspec" || e.ContractRevision() != "openspec-status/v1" || e.EngineVersion() != PinnedVersion {
		t.Fatalf("engine identity = %q %q %q", e.Name(), e.ContractRevision(), e.EngineVersion())
	}
	// The receipt names the one status verb the engine reads, for a spec and
	// a plan alike: the report covers every artifact of the change.
	for _, kind := range []string{KindSpec, KindPlan} {
		if got, want := e.ProvenanceQuery(kind, "add-dark-mode"), "openspec status --change add-dark-mode --json"; got != want {
			t.Fatalf("%s provenance query = %q, want %q", kind, got, want)
		}
	}
	// A worksource run key becomes the CLI-safe slug; every other spelling
	// is polled as given.
	cases := map[string]string{
		"Acme/Repo#42":     "acme-repo-42",
		"owner/repo!ENG-7": "owner-repo-eng-7",
		" add-dark-mode ":  "add-dark-mode",
	}
	for in, want := range cases {
		if got := e.ArtifactName(in); got != want {
			t.Fatalf("ArtifactName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEngine_AnswersThroughTheRunner(t *testing.T) {
	e := NewEngine("openspec", (&scriptedExec{statuses: map[string]string{
		"status":       string(fixture(t, "change-planning-complete.json")),
		"instructions": string(fixture(t, "apply-tasks.json")),
		"show":         string(fixture(t, "show-deltas.json")),
	}}).exec)
	ctx := context.Background()
	st, err := e.Status(ctx, ".", KindSpec, "add-dark-mode")
	if err != nil || !st.Final() {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	plan, err := e.ExportPlan(ctx, ".", "add-dark-mode")
	if err != nil || len(plan.Tasks) != 3 {
		t.Fatalf("ExportPlan = %+v, %v", plan, err)
	}
	body, err := e.ReadSpec(ctx, ".", "add-dark-mode")
	if err != nil || !strings.Contains(body, "Theme selection") {
		t.Fatalf("ReadSpec = %q, %v", body, err)
	}
}

func TestEngine_ProbeDelegatesToThePackageProbe(t *testing.T) {
	e := NewEngine("definitely-not-on-path-openspec", (&scriptedExec{}).exec)
	res, err := e.Probe(context.Background())
	if err == nil || res.Present {
		t.Fatalf("Probe of a missing binary = %+v, %v", res, err)
	}
	if res.Binary != "definitely-not-on-path-openspec" {
		t.Fatalf("probe binary = %q", res.Binary)
	}
}

func TestEngine_ResolvesSlugsThroughTheRunner(t *testing.T) {
	e := NewEngine("openspec", (&scriptedExec{statuses: map[string]string{
		"list": string(fixture(t, "list-changes.json")),
	}}).exec)
	got, err := e.ResolveArtifact(context.Background(), ".", KindSpec, "add-dark-mode")
	if err != nil || got != "add-dark-mode" {
		t.Fatalf("ResolveArtifact = %q, %v", got, err)
	}
}
