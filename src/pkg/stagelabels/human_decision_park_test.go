package stagelabels

import "testing"

// TestRouteHumanDecisionParkStaysAt085: a PR an agent parked for a person's
// decision (needs-human with stage/085-needs-decision) while its reviewer
// verdict and CI were still pending stays at 085. Before
// hivecommons/hive#23096 the pending verdict routed it to 050, which removed
// the 085 label and let the PR go on to merge without the owner's answer.
func TestRouteHumanDecisionParkStaysAt085(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verdict VerdictState
		fresh   bool
	}{
		{"verdict pending, CI running", VerdictPending, false},
		{"fresh head", VerdictPending, true},
		{"approved, CI running", VerdictApproved, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Evidence{
				Head:           "0123456789abcdef",
				HeadFresh:      tc.fresh,
				Verdict:        tc.verdict,
				Checks:         CheckSummary{Known: true, Total: 3, Pending: 2, Green: 1},
				DecisionParked: true,
			}
			r := RouteHuman(e)
			if r.Stage != NeedsDecision {
				t.Fatalf("stage = %v (reasons %v), want %v: a decision park must survive reconciliation", r.Stage, r.Reasons, NeedsDecision)
			}
			if !containsString(r.Reasons, DecisionParkedReason) {
				t.Fatalf("reasons = %v, want %q", r.Reasons, DecisionParkedReason)
			}
		})
	}
}

// TestRouteHumanPendingVerdictWithoutParkIsReviewPending is the control: the
// same evidence without the decision park still waits for its verdict at 050.
func TestRouteHumanPendingVerdictWithoutParkIsReviewPending(t *testing.T) {
	e := Evidence{
		Head:    "0123456789abcdef",
		Verdict: VerdictPending,
		Checks:  CheckSummary{Known: true, Total: 3, Pending: 2, Green: 1},
	}
	if r := RouteHuman(e); r.Stage != ReviewPending {
		t.Fatalf("stage = %v, want %v", r.Stage, ReviewPending)
	}
}
