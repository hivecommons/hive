package speckit

import (
	"context"
	"strings"
	"testing"
)

func TestEngine_IdentityAndArtifactNames(t *testing.T) {
	e := NewEngine("specify")
	if e.Name() != "speckit" || e.ContractRevision() != "speckit-status/v1" || e.EngineVersion() != PinnedVersion {
		t.Fatalf("engine identity = %q %q %q", e.Name(), e.ContractRevision(), e.EngineVersion())
	}
	// The receipt names the state that reproduces the status: the feature's
	// mapped artifact file.
	if got, want := e.ProvenanceQuery(KindSpec, "001-photo-albums"), "speckit feature 001-photo-albums artifact spec.md"; got != want {
		t.Fatalf("spec provenance query = %q, want %q", got, want)
	}
	if got, want := e.ProvenanceQuery(KindPlan, "001-photo-albums"), "speckit feature 001-photo-albums artifact tasks.md"; got != want {
		t.Fatalf("plan provenance query = %q, want %q", got, want)
	}
	// A worksource run key becomes the CLI-safe slug; every other spelling
	// is polled as given.
	cases := map[string]string{
		"Acme/Repo#42":       "acme-repo-42",
		"owner/repo!ENG-7":   "owner-repo-eng-7",
		" 001-photo-albums ": "001-photo-albums",
	}
	for in, want := range cases {
		if got := e.ArtifactName(in); got != want {
			t.Fatalf("ArtifactName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEngine_AnswersFromTheProjectState(t *testing.T) {
	dir := featureFixture(t, t.TempDir(), true)
	e := NewEngine("specify")
	ctx := context.Background()
	st, err := e.Status(ctx, dir, KindSpec, "001-photo-albums")
	if err != nil || !st.Final() {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	plan, err := e.ExportPlan(ctx, dir, "001-photo-albums")
	if err != nil || len(plan.Tasks) != 7 {
		t.Fatalf("ExportPlan = %+v, %v", plan, err)
	}
	body, err := e.ReadSpec(ctx, dir, "001-photo-albums")
	if err != nil || !strings.Contains(body, "Photo Album Organization") {
		t.Fatalf("ReadSpec = %q, %v", body, err)
	}
	resolved, err := e.ResolveArtifact(ctx, dir, KindSpec, "photo-albums")
	if err != nil || resolved != "001-photo-albums" {
		t.Fatalf("ResolveArtifact = %q, %v", resolved, err)
	}
}

func TestEngine_ProbeDelegatesToThePackageProbe(t *testing.T) {
	e := NewEngine("definitely-not-on-path-specify")
	res, err := e.Probe(context.Background())
	if err == nil || res.Present {
		t.Fatalf("Probe of a missing binary = %+v, %v", res, err)
	}
	if res.Binary != "definitely-not-on-path-specify" {
		t.Fatalf("probe binary = %q", res.Binary)
	}
}
