package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// An issue a person labelled needs-human + decision-needed is held by the
// decision gate label alone, with no Hive record for the hold (sources =
// person). The gate asks the owner to decide, so it is your turn with DECIDE
// and lands in the card's Decide band, not "Human placed on hold"
// (hivecommons/hive#21669). A plain hold label stays a person's hold.
func TestDecisionGateHeldIssueIsDecide21669(t *testing.T) {
	env := ownershipEnv11565(5)
	gate := github.DecisionNeededLabelName()
	person := []string{github.HoldSourcePerson}

	cases := []struct {
		name     string
		labels   []string
		sources  []string
		wantVerb string
		wantBand string
	}{
		{"needs-human + decision-needed", []string{config.DefaultNeedsHumanLabel, gate}, person, OwnershipVerbDecide, cardBandDecide},
		{"decision-needed alone", []string{gate}, person, OwnershipVerbDecide, cardBandDecide},
		{"plain hold", []string{"hold"}, person, "", cardBandHumanHold},
		{"decision-needed beside a plain hold", []string{gate, "hold"}, person, "", cardBandHumanHold},
		{"decision-needed under the dashboard pause", []string{config.DefaultNeedsHumanLabel, gate}, []string{github.HoldSourcePerson, github.HoldSourceDashboardPause}, "", cardBandHumanHold},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := freshIssue11565(tc.labels...)
			in.actionable = false
			in.held = true
			in.holdSources = tc.sources
			o := decideIssueOwnershipGated(in, env)
			if tc.wantVerb == "" {
				if o.YourTurn || !o.WaitingElsewhere {
					t.Fatalf("ownership = %+v, want waiting elsewhere", o)
				}
			} else {
				checkOwnership11565(t, o, want11565{tc.wantVerb, OwnershipReasonParkedNeedsDecision})
			}

			issue := cardIssue(1, tc.labels...)
			row := cardIssueRow{repoFull: cardTestRepo, issue: issue, held: true, holdSources: tc.sources, ownership: &o}
			if got := decideIssueCard(row, cardTestInputs(nil)); got.Key != tc.wantBand {
				t.Fatalf("card band = %q (%s), want %q", got.Key, got.ReasonCode, tc.wantBand)
			}
		})
	}
}
