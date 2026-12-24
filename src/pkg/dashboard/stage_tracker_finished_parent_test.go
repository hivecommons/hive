package dashboard

import (
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#24873: 4 of 4 child issues closed, and the row said "Open"
// for days with nothing to press.
func TestFinishedParentAsksToBeClosed(t *testing.T) {
	it := StageTrackerItem{Kind: "issue", Repo: "acme/api", Number: 7, Stage: 5, Labels: []string{"meta-tracker"},
		Children: &ghpkg.IssueChildren{Total: 4, Completed: 4}, finishedParentWhy: "Closing finished parents is switched off for this repository."}
	it.DecisionNeeded = stageTrackerDecisionNeeded(it, nil, "")
	row, _ := stageTrackerResolveRow(it)
	if !row.NeedsDecision || row.Why != "All 4 child issues are closed. Close this tracker?" {
		t.Fatalf("row = %+v, want the close asked", row)
	}
	d := it.DecisionNeeded
	if d.Options[0].Action != decisionActionCloseIssue || !d.Options[0].Lead || !strings.Contains(d.Blocker, "switched off") {
		t.Fatalf("decision = %+v, want Close first and the reason", d)
	}
	open := it
	open.Children = &ghpkg.IssueChildren{Total: 5, Completed: 4}
	if row, _ := stageTrackerResolveRow(open); row.NeedsDecision {
		t.Fatalf("one child still open: %+v, want nothing asked", row)
	}
	closing := it
	closing.finishedParentWhy, closing.DecisionNeeded = "", nil
	if row, _ := stageTrackerResolveRow(closing); row.NeedsDecision {
		t.Fatalf("the hive closes it itself: %+v, want nothing asked", row)
	}
}
