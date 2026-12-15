package actortrail

import (
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
)

// A ledger fixture with a decompose and a consolidate yields the middle
// stages: the filer, the claimer, the consolidator and the PR.
func TestBuildFromLedgerDecomposeAndConsolidate(t *testing.T) {
	in := Input{
		Kind: "issue",
		Trail: []claims.TrailEntry{
			{Stage: claims.TrailStageFiled, Role: claims.TrailRoleDecomposer, Actor: "scanner", RootRepo: "o/r", Root: 100},
			{Stage: claims.TrailStageClaimed, Role: claims.TrailRoleClaim, Actor: "architect"},
			{Stage: claims.TrailStageConsolidated, Role: claims.TrailRoleConsolidator, Actor: "bundle", PRRepo: "o/r", PR: 201, Children: []int{101, 102, 103, 104, 105, 106}},
		},
	}
	got := Build(in)
	if got == nil {
		t.Fatal("Build returned nil for a decomposed and consolidated item")
	}
	if got.Root != "o/r#100" || got.Filer != "scanner" || got.Claimer != "architect" || got.Consolidator != "bundle" || got.PR != "o/r#201" || got.Children != 6 {
		t.Fatalf("pipeline = %+v", got)
	}
	if want := "from RFC o/r#100; consolidated into PR o/r#201"; got.Note != want {
		t.Fatalf("note = %q, want %q", got.Note, want)
	}
}

// A consolidated PR row names the stages it assembled from its credit marker
// and the children it carries.
func TestBuildConsolidatedPRRow(t *testing.T) {
	in := Input{
		Kind:       "pr",
		PRRef:      "o/r#201",
		ChildCount: 6,
		Credits:    []string{"spektacular", "decomposer:scanner", "consolidator:bundle"},
	}
	got := Build(in)
	if got == nil {
		t.Fatal("Build returned nil for a consolidated PR")
	}
	if want := "consolidated 6 child issues filed by decomposer scanner"; got.Note != want {
		t.Fatalf("note = %q, want %q", got.Note, want)
	}
	if got.Children != 6 || got.PR != "o/r#201" {
		t.Fatalf("pipeline = %+v", got)
	}
}

// An ordinary PR with no pipeline signal renders nothing, so its row is
// exactly what it is today.
func TestBuildOrdinaryPRHasNoPipeline(t *testing.T) {
	if got := Build(Input{Kind: "pr", PRRef: "o/r#9", ChildCount: 1, Credits: []string{"someone"}}); got != nil {
		t.Fatalf("ordinary PR pipeline = %+v, want nil", got)
	}
	if got := Build(Input{Kind: "issue"}); got != nil {
		t.Fatalf("ordinary issue pipeline = %+v, want nil", got)
	}
}
