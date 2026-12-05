package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// An item held only by the hive's own decision-needed label needs an owner
// (#21667); a person's hold or the dashboard pause still wins.
func TestCardHiveDecisionNeededHold(t *testing.T) {
	const decision = github.DefaultDecisionNeededLabel
	person := []string{github.HoldSourcePerson}
	cases := []struct {
		name    string
		labels  []string
		sources []string
		want    string
		group   string
	}{
		{"decision-needed only", []string{decision, "needs-owner", "needs-human"}, person, cardBandDecide, cardGroupYourTurn},
		{"decision-needed and hold", []string{decision, "hold"}, person, cardBandHumanHold, cardGroupWaiting},
		{"decision-needed and do-not-merge", []string{decision, "do-not-merge/hold"}, person, cardBandHumanHold, cardGroupWaiting},
		{"decision-needed and dashboard pause", []string{decision}, []string{github.HoldSourceDashboardPause}, cardBandHumanHold, cardGroupWaiting},
		{"hold only", []string{"hold"}, person, cardBandHumanHold, cardGroupWaiting},
	}
	for _, tc := range cases {
		issue := decideIssueCard(cardIssueRow{repoFull: cardTestRepo, issue: cardIssue(1, tc.labels...), held: true,
			holdSources: tc.sources, ownership: cardTestWaiting()}, cardTestInputs(nil))
		pr := cardPR(2, "alice", tc.labels...)
		pr.HoldSources = tc.sources
		prBand := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, held: true, ownership: cardTestWaiting()}, cardTestInputs(nil))
		for kind, got := range map[string]OverviewCardBand{"issue": issue, "PR": prBand} {
			if got.Key != tc.want || got.Group != tc.group {
				t.Errorf("%s, %s: band %q group %q, want %q %q", tc.name, kind, got.Key, got.Group, tc.want, tc.group)
			}
			if tc.want == cardBandDecide && (!strings.Contains(got.Reason, "owner's decision") || !strings.Contains(got.Reason, "On hold")) {
				t.Errorf("%s, %s: reason %q", tc.name, kind, got.Reason)
			}
		}
	}
}
