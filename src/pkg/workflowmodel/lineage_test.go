package workflowmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

// lineageModel is a compiling model carrying a lineage block, for the
// reader and compile-equivalence tests (hivecommons/hive#28760).
func lineageModel() *Model {
	m := HiveDefault(testScope())
	m.Metadata.Lineage = &Lineage{
		Forge:      LineageForge{Kind: "github", Host: "github.com"},
		Repository: "example/repo",
		Commit:     "0123abc",
		ReadAt:     "2026-12-30",
		DerivedFrom: []LineageSource{
			{Kind: LineageKindGitHubActions, Path: ".github/workflows/ci.yml"},
			{Kind: LineageKindBranchRules},
		},
		Made:        &LineageMade{How: LineageHowIngested, Tool: "workflow-ingest", Version: "1"},
		EditedSince: true,
		Assumptions: []LineageAssumption{{
			ID: "approvals-from-code-owners", Fact: "approvals by role",
			Text: "Approvals are counted from code-owner reviews", NativeOn: []string{"github"},
			Elsewhere: "List the people of the role in the workflow",
		}},
	}
	return m
}

func TestLineageJSONRoundTrip(t *testing.T) {
	m := lineageModel()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back Model
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Metadata.Lineage == nil {
		t.Fatal("lineage lost in round trip")
	}
	got, want := *back.Metadata.Lineage, *m.Metadata.Lineage
	if got.Forge != want.Forge || got.Repository != want.Repository || got.Commit != want.Commit ||
		got.ReadAt != want.ReadAt || len(got.DerivedFrom) != 2 || len(got.Assumptions) != 1 ||
		got.Assumptions[0].Fact != want.Assumptions[0].Fact || !got.EditedSince {
		t.Fatalf("round trip changed the lineage: %+v", got)
	}
}

func TestLineageAbsentLeavesJSONUnchanged(t *testing.T) {
	without := HiveDefault(testScope())
	b, err := json.Marshal(without)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "lineage") {
		t.Fatalf("a model without a lineage block must not grow one: %s", b)
	}
}

// TestLineageChangesNoVerdict pins the acceptance that a bundle with and
// without the block compiles to the same profile and so gives the same
// transcripts (#28760): the compiler runs on spec alone.
func TestLineageChangesNoVerdict(t *testing.T) {
	with := lineageModel()
	without := HiveDefault(testScope())
	if with.Hash() != without.Hash() {
		t.Fatal("lineage must not change the spec hash")
	}
	pWith, diags, err := Compile(with)
	if err != nil {
		t.Fatal(err)
	}
	pWithout, _, err := Compile(without)
	if err != nil {
		t.Fatal(err)
	}
	if len(diags) != 0 {
		t.Fatalf("lineage must not add diagnostics: %v", diags)
	}
	a, _ := json.Marshal(pWith)
	b, _ := json.Marshal(pWithout)
	if string(a) != string(b) {
		t.Fatal("a model with and without a lineage block must compile to the same profile")
	}
}
