package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// A pull request held only by the hive's own decision-needed label needs an
// owner (#21667), in ownership and on the card alike; a person's hold or the
// dashboard pause still wins.
func TestPRDecisionNeededHold(t *testing.T) {
	const decision = github.DefaultDecisionNeededLabel
	person := []string{github.HoldSourcePerson}
	cases := []struct {
		name    string
		labels  []string
		sources []string
		decide  bool
	}{
		{"decision-needed only", []string{decision, "needs-owner", "needs-human"}, person, true},
		{"decision-needed and hold", []string{decision, "hold"}, person, false},
		{"decision-needed and do-not-merge", []string{decision, "do-not-merge/hold"}, person, false},
		{"decision-needed and bare do-not-merge", []string{decision, "do-not-merge"}, person, false},
		{"decision-needed and other do-not-merge", []string{decision, "Do-Not-Merge/blocked-paths"}, person, false},
		{"decision-needed and dashboard pause", []string{decision}, []string{github.HoldSourceDashboardPause}, false},
		{"hold only", []string{"hold"}, person, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := cardPR(2, "alice", tc.labels...)
			pr.HoldSources = tc.sources
			o := decidePROwnership(pr, true, ownershipEnv{now: cardTestNow})
			if o.YourTurn != tc.decide || o.WaitingElsewhere == tc.decide {
				t.Fatalf("ownership = %+v, want your turn %v", o, tc.decide)
			}
			got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, held: true, ownership: &o}, cardTestInputs(nil))
			want := cardBandHumanHold
			if tc.decide {
				want = cardBandDecide
			}
			if got.Key != want {
				t.Errorf("card = %+v, want band %q", got, want)
			}
			if tc.decide && (!strings.Contains(got.Reason, "owner's decision") || !strings.Contains(got.Reason, "On hold")) {
				t.Errorf("reason %q", got.Reason)
			}
		})
	}
}

// The issue row says the same as the PR row (#21667), only when the decision
// gate is the only hold.
func TestIssueDecisionNeededHoldReason(t *testing.T) {
	const decision = github.DefaultDecisionNeededLabel
	cases := []struct {
		name   string
		labels []string
		held   bool
		want   bool
	}{
		{"held by decision-needed only", []string{decision, "needs-owner"}, true, true},
		{"decision-needed and hold", []string{decision, "hold"}, true, false},
		{"parked but not held", []string{decision}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := yourTurn(OwnershipReasonParkedNeedsDecision, "Parked until a maintainer decides")
			got := decideIssueCard(cardIssueRow{repoFull: cardTestRepo, issue: cardIssue(1, tc.labels...), held: tc.held,
				holdSources: []string{github.HoldSourcePerson}, ownership: &o}, cardTestInputs(nil))
			if got.Key != cardBandDecide {
				t.Fatalf("card = %+v, want band %q", got, cardBandDecide)
			}
			has := strings.Contains(got.Reason, "owner's decision") && strings.Contains(got.Reason, "On hold")
			if has != tc.want {
				t.Errorf("reason %q, want hold reason %v", got.Reason, tc.want)
			}
		})
	}
}
