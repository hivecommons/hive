package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#21669: the decision gate label with no Hive record of the
// hold reads as `person`, yet it asks for a decision. A plain hold and the
// dashboard's pause stay waiting elsewhere.
func TestOwnershipDecisionGateIssueHold21669(t *testing.T) {
	const decision = github.DefaultDecisionNeededLabel
	decide := want11565{OwnershipVerbDecide, OwnershipReasonParkedNeedsDecision}
	person := []string{github.HoldSourcePerson}
	cases := []struct {
		name    string
		labels  []string
		sources []string
		want    want11565
	}{
		{"needs-human and decision-needed", []string{"needs-human", decision}, person, decide},
		{"decision-needed alone", []string{decision}, person, decide},
		{"hold only", []string{"hold"}, person, notYours11565},
		{"decision-needed and hold", []string{"needs-human", decision, "hold"}, person, notYours11565},
		{"decision-needed and hive pause label", []string{decision, github.HiveHoldLabelPrefix + "h1"}, person, notYours11565},
		{"dashboard pause", []string{"needs-human", decision}, []string{github.HoldSourceDashboardPause}, notYours11565},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := freshIssue11565(tc.labels...)
			in.held = true
			in.holdSources = tc.sources
			got := decideIssueOwnership(in, ownershipEnv11565(5))
			checkOwnership11565(t, got, tc.want)
			if tc.want == decide {
				if band := cardTurnBand(got.Verb, got.ReasonCode, ownershipKindIssue); band != cardBandDecide {
					t.Fatalf("card band = %q, want %q", band, cardBandDecide)
				}
			}
		})
	}
}
