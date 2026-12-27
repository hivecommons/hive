package stagelabels

import (
	"context"
	"testing"
)

// The incident of hivecommons/hive#26399. The issue stage pass read the issue
// while it waited for a maintainer (needs-human) and derived 045 from those
// labels. Before its write the maintainer answered and a worker took the issue.
// The 045 it then wrote parked the issue again, with nothing to take it off.
func TestEnforceDropsDecisionParkAnsweredAfterTheHint(t *testing.T) {
	park, claimed, actionable := IssueNeedsDecision.Label(), Claimed.Label(), Actionable.Label()
	f := &fakeLabeler{truth: []string{"help wanted", "approved-direction", claimed}}
	out, err := Enforce(context.Background(), f, IssueItem, "acme", "widgets", 26399,
		[]string{"help wanted", "needs-human", actionable}, Desired{Stage: IssueNeedsDecision})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 0 || len(f.added) != 0 {
		t.Fatalf("removed %v added %v, want no label write: the maintainer answered after the hint was read", f.removed, f.added)
	}
	if out.Stage != Claimed || out.Wanted != IssueNeedsDecision || out.Changed() {
		t.Fatalf("outcome %+v: want Stage 020 (what the issue wears), Wanted 045 and no change", out)
	}

	// Every other park is still written.
	for name, tc := range map[string]struct{ hint, fresh []string }{
		"still waiting":             {[]string{"needs-human", actionable}, []string{"needs-human", actionable}},
		"label gone, no decision":   {[]string{"needs-human", actionable}, []string{actionable}},
		"only an older decision":    {[]string{"needs-human", "approved-direction", actionable}, []string{"approved-direction", actionable}},
		"asked again since":         {[]string{"needs-human", actionable}, []string{"needs-human", "approved-direction", actionable}},
		"parked for another reason": {[]string{actionable}, []string{"approved-direction", actionable}},
	} {
		f := &fakeLabeler{truth: tc.fresh}
		if _, err := Enforce(context.Background(), f, IssueItem, "acme", "widgets", 26399, tc.hint, Desired{Stage: IssueNeedsDecision}); err != nil {
			t.Fatal(err)
		}
		if len(f.added) != 1 || f.added[0] != park {
			t.Errorf("%s: added %v, want the park label", name, f.added)
		}
	}
}
