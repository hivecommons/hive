package forge

import "testing"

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
	f := Facts(KindGitea)
	if len(f) != 1 || f[0] != FactApprovalsByLabel {
		t.Fatalf("Facts(gitea) = %v", f)
	}
	f[0] = FactApprovalsByRole
	if Facts(KindGitea)[0] != FactApprovalsByLabel {
		t.Fatal("Facts must return a copy")
	}
}
