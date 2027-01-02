package forge

import (
	"slices"
	"testing"
)

// TestAdapterFacts pins what each adapter reports (hivecommons/hive#28760):
// the answer to "does this forge offer this fact?" comes from the adapters
// here, so a workflow bound on a forge without a fact it assumes warns.
func TestAdapterFacts(t *testing.T) {
	cases := []struct {
		kind Kind
		fact Fact
		want bool
	}{
		{KindGitHub, FactApprovalsByRole, true},
		{KindGitHub, FactApprovalsByLabel, false},
		{KindGitLab, FactApprovalsByRole, false},
		{KindGitea, FactApprovalsByRole, false},
		{KindGitea, FactApprovalsByLabel, true},
		{KindForgejo, FactApprovalsByRole, false},
		{KindForgejo, FactApprovalsByLabel, true},
		{KindGitHub, FactMergeBlockReason, true},
		{KindGitLab, FactMergeBlockReason, false},
		{KindGitea, FactRequiredChecks, false},
		// Every adapter's merge path accepts all three neutral merge
		// strategies (hivecommons/hive#28729), so a stream may declare
		// any of them on any forge.
		{KindGitHub, FactMergeStrategyMerge, true},
		{KindGitLab, FactMergeStrategySquash, true},
		{KindGitea, FactMergeStrategyRebase, true},
		{KindForgejo, FactMergeStrategyMerge, true},
		// The empty kind defaults to GitHub, the same default NewForge takes.
		{Kind(""), FactApprovalsByRole, true},
		// An unknown kind reports nothing.
		{Kind("sourcehut"), FactApprovalsByRole, false},
		{Kind("sourcehut"), FactApprovalsByLabel, false},
	}
	for _, c := range cases {
		if got := ReportsFact(c.kind, c.fact); got != c.want {
			t.Errorf("ReportsFact(%q, %q) = %v, want %v", c.kind, c.fact, got, c.want)
		}
	}
	// A fact no adapter knows is reported by none.
	for _, kind := range []Kind{KindGitHub, KindGitLab, KindGitea, KindForgejo} {
		if ReportsFact(kind, Fact("merge queue")) {
			t.Errorf("%s reports an undeclared fact", kind)
		}
	}
	// Facts returns a copy a caller cannot mutate the adapter through.
	// Gitea reports the label approval fact plus every merge strategy
	// (gitea_forge.go).
	f := Facts(KindGitea)
	want := append([]Fact{FactApprovalsByLabel}, mergeStrategyFacts...)
	if !slices.Equal(f, want) {
		t.Fatalf("Facts(gitea) = %v, want %v", f, want)
	}
	f[0] = FactApprovalsByRole
	if Facts(KindGitea)[0] != FactApprovalsByLabel {
		t.Fatal("Facts must return a copy")
	}
}

// TestMergeStrategyFact pins the mapping a stream's merge method goes through
// (hivecommons/hive#28729): each of workflowmodel's neutral strategies
// reports its fact, and a method outside that vocabulary reports none, so a
// stream naming it is warned about instead of guessed at.
func TestMergeStrategyFact(t *testing.T) {
	cases := []struct {
		method string
		want   Fact
	}{
		{string(MergeStrategyMerge), FactMergeStrategyMerge},
		{string(MergeStrategySquash), FactMergeStrategySquash},
		{string(MergeStrategyRebase), FactMergeStrategyRebase},
		// Empty leaves the merge to a person and reports no fact.
		{"", ""},
		// A spelling outside the vocabulary is nobody's guess.
		{"fast-forward", ""},
	}
	for _, c := range cases {
		if got := MergeStrategyFact(c.method); got != c.want {
			t.Errorf("MergeStrategyFact(%q) = %q, want %q", c.method, got, c.want)
		}
	}
}
