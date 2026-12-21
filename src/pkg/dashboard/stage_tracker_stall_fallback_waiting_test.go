package dashboard

import "testing"

// projectbluefin/server#701 and #763 on knuckle (2026-12-21): rows already in
// the operator's Waiting on you list (a 090 hand merge, 085 decision parks)
// or already labelled needs-human got the needs-human stall fallback anyway.
func TestStallFallbackSkipsARowAlreadyWaitingOnAPerson(t *testing.T) {
	cases := []struct {
		name string
		it   StageTrackerItem
	}{
		{"ready for a person's merge (server#701)", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 701, WaitingOnYou: true, WaitKind: waitKindReadyForHumanMerge}},
		{"parked on a decision", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 1, WaitingOnYou: true, WaitKind: waitKindNeedsDecision}},
		{"approval needed", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 2, WaitingOnYou: true, WaitKind: waitKindApproveNeeded}},
		{"a reviewer asked to re-review", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 3, WaitingOnYou: true, WaitKind: waitKindReReview}},
		{"another person's wait", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 4, WaitingOnYou: true, WaitKind: waitKindOther}},
		{"already labelled needs-human (server#763)", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 763, Labels: []string{"needs-human", "stage/085-needs-decision"}}},
	}
	for _, c := range cases {
		if !stallFallbackAlreadyAsksPerson(c.it) {
			t.Errorf("%s: stallFallbackAlreadyAsksPerson = false, want true (the needs-human fallback must not fire)", c.name)
		}
	}
}

// A row nobody is asked about, or one returned to its author, still gets the
// escalation: that is what the fallback is for.
func TestStallFallbackStillEscalatesARowNobodyIsAsked(t *testing.T) {
	cases := []struct {
		name string
		it   StageTrackerItem
	}{
		{"not waiting on anyone", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 5}},
		{"returned to its contributor", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 6, WaitingOnYou: true, WaitKind: waitKindReturned}},
		{"returned to an offline contributor", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 7, WaitingOnYou: true, WaitKind: waitKindReturnedOffline}},
	}
	for _, c := range cases {
		if stallFallbackAlreadyAsksPerson(c.it) {
			t.Errorf("%s: stallFallbackAlreadyAsksPerson = true, want false (the fallback must still escalate)", c.name)
		}
	}
}
