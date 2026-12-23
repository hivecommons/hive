package stagelabels

import (
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
)

// heldPolicyEvidence is hivecommons/hive#26180 on 2026-12-23: a hive-authored
// PR the stall fallback labelled needs-human, whose only red check is
// native-queue-policy ("is held by label needs-human; not eligible for
// admission").
func heldPolicyEvidence() Evidence {
	e := readyEvidence()
	e.AuthorKind = authorkind.Hive
	e.Cause = CauseDecision
	e.CauseReason = "marked needs-human; a person must remove the label"
	e.Checks = CheckSummary{Total: 55, Green: 54, Red: []string{"native-queue-policy"}, Known: true}
	e.HeldChecks = []string{"native-queue-policy"}
	return e
}

// TestRouteHumanNeedsHumanHoldIsNotAFailingCheck pins the incident: the held
// policy check must not send the PR to the fixing stage.
func TestRouteHumanNeedsHumanHoldIsNotAFailingCheck(t *testing.T) {
	r := RouteHuman(heldPolicyEvidence())
	if r.LaneReason != "" {
		t.Fatalf("held-only native-queue-policy red: lane reason = %q, want \"\"", r.LaneReason)
	}
	if r.Stage != NeedsDecision {
		t.Fatalf("held-only native-queue-policy red: stage = %q, want %q", r.Stage.Label(), NeedsDecision.Label())
	}
}

// TestRouteHumanNeedsHumanHoldKeepsARealRedCheck guards the neighbour: a
// real failure beside the held check is still the author's to fix, and the
// reason names the real check.
func TestRouteHumanNeedsHumanHoldKeepsARealRedCheck(t *testing.T) {
	e := heldPolicyEvidence()
	e.Checks = CheckSummary{Total: 55, Green: 53, Red: []string{"native-queue-policy", "unit"}, Known: true}
	r := RouteHuman(e)
	if r.Stage != Fixing || r.LaneReason != "check-failing:unit" {
		t.Fatalf("held policy + real red: stage = %q, lane reason = %q, want %q and \"check-failing:unit\"", r.Stage.Label(), r.LaneReason, Fixing.Label())
	}
}
