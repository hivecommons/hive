package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An issue that rides its covering PR's stage (Mirrored, stage 085 / 090 with
// the reason "open PR #N covers it (PR at 085-needs-decision)") is blocked on
// that PR, and the PR's own row carries the human gate. Before this, both rows
// counted: the issue as a second "Needs human" and the PR in the human-gate
// bands, so one blocker read as two human gates. The issue is now reported in
// waiting_on_pr, its explanatory reason untouched, and the PR is counted once.
func TestIssueRidingItsCoveringPRWaitsOnThePR(t *testing.T) {
	coverReason := "open PR #7 covers it (PR at 085-needs-decision)"
	covered := StageTrackerItem{
		Kind: "issue", Stage: stagelabels.NeedsDecision.Number(), Mirrored: true,
		Reason: coverReason, LinkedPR: 7, Labels: []string{"stage/040-covered-by-pr"},
	}
	pr := StageTrackerItem{Kind: "pr", Stage: stagelabels.NeedsDecision.Number(), Number: 7}
	parked := StageTrackerItem{
		Kind: "issue", Stage: stagelabels.IssueNeedsDecision.Number(),
		Reason: "parked on a person: stage/045-needs-decision",
		Labels: []string{"stage/045-needs-decision"},
	}
	// A needs-human label of its own is a genuine park, whatever covers it.
	genuinelyParked := StageTrackerItem{
		Kind: "issue", Stage: stagelabels.NeedsDecision.Number(), Mirrored: true,
		Reason: coverReason, LinkedPR: 7, Labels: []string{"stage/040-covered-by-pr", "needs-human"},
	}

	cases := []struct {
		name        string
		it          StageTrackerItem
		needsHuman  bool
		waitingOnPR bool
	}{
		{"covered issue rides its PR", covered, false, true},
		{"the covering PR is the gate", pr, true, false},
		{"genuinely parked issue is a gate", parked, true, false},
		{"own needs-human label wins", genuinelyParked, true, false},
		{"covered issue at 040 is neither", StageTrackerItem{Kind: "issue", Stage: stagelabels.CoveredByPR.Number(), Reason: "open PR #7 covers it"}, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := stageTrackerNeedsHuman(c.it); got != c.needsHuman {
				t.Errorf("needsHuman = %v, want %v", got, c.needsHuman)
			}
			if got := stageTrackerIssueWaitingOnCoveringPR(c.it); got != c.waitingOnPR {
				t.Errorf("waitingOnPR = %v, want %v", got, c.waitingOnPR)
			}
			if got := stageTrackerNeedsHumanWhyFor(c.it) != nil; got != c.needsHuman {
				t.Errorf("needsHumanWhy set = %v, want %v", got, c.needsHuman)
			}
		})
	}

	items := []StageTrackerItem{covered, pr, parked, genuinelyParked}
	needsHuman, onHold, waitingOnPR := stageTrackerHumanCounts(items)
	if needsHuman != 3 || onHold != 0 || waitingOnPR != 1 {
		t.Fatalf("counts = (needsHuman %d, onHold %d, waitingOnPR %d), want (3, 0, 1)", needsHuman, onHold, waitingOnPR)
	}
	if !items[0].WaitingOnPR || items[0].NeedsHuman {
		t.Errorf("covered issue flags = (waitingOnPR %v, needsHuman %v), want (true, false)", items[0].WaitingOnPR, items[0].NeedsHuman)
	}
	if items[0].Reason != coverReason {
		t.Errorf("covered issue reason = %q, want the explanatory %q kept", items[0].Reason, coverReason)
	}

	// The waiting-on-you list counts the one decision once: the PR row.
	waits := stageTrackerWaitingOnHuman([]StageTrackerItem{covered, pr})
	if waits.Count != 1 || len(waits.Items) != 1 || waits.Items[0].Type != "pr" || waits.Items[0].Number != 7 {
		t.Fatalf("waiting_on_human = %+v, want only PR #7", waits)
	}
}
