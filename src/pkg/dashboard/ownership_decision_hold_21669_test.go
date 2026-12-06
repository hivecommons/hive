package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

func TestIssueDecisionGateOwnershipAndCard(t *testing.T) {
	github.SetHiveGateLabelNames("", "owner-choice")
	t.Cleanup(func() { github.SetHiveGateLabelNames("", "") })
	cases := []struct {
		name            string
		labels, sources []string
		verb, band      string
	}{
		{"decision gate", []string{"needs-human", "decision-needed"}, []string{github.HoldSourcePerson}, OwnershipVerbDecide, cardBandDecide},
		{"renamed gate", []string{"needs-human", "owner-choice"}, []string{github.HoldSourcePerson}, OwnershipVerbDecide, cardBandDecide},
		{"plain hold", []string{"hold"}, []string{github.HoldSourcePerson}, "", cardBandHumanHold},
		{"hold and decision", []string{"hold", "needs-human", "owner-choice"}, []string{github.HoldSourcePerson}, "", cardBandHumanHold},
		{"do not merge and decision", []string{"do-not-merge", "needs-human", "owner-choice"}, []string{github.HoldSourcePerson}, "", cardBandHumanHold},
		{"do not merge sublabel and decision", []string{"DO-NOT-MERGE/review", "needs-human", "owner-choice"}, []string{github.HoldSourcePerson}, "", cardBandHumanHold},
		{"dashboard pause", []string{"needs-human", "owner-choice"}, []string{github.HoldSourcePerson, github.HoldSourceDashboardPause}, "", cardBandHumanHold},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := issueOwnershipInput{repo: cardTestRepo, number: 1, labels: tc.labels, held: true, holdSources: tc.sources}
			o := decideIssueOwnershipGated(in, ownershipEnv{now: cardTestNow})
			if o.Verb != tc.verb || o.YourTurn != (tc.verb != "") || o.WaitingElsewhere != (tc.verb == "") {
				t.Fatalf("ownership = %+v, want verb %q", o, tc.verb)
			}
			row := cardIssueRow{repoFull: cardTestRepo, issue: cardIssue(1, tc.labels...), held: true, holdSources: tc.sources, ownership: &o}
			if got := decideIssueCard(row, cardTestInputs(nil)); got.Key != tc.band {
				t.Errorf("card = %+v, want band %q", got, tc.band)
			}
		})
	}
}

func TestIssueDecisionGateWaitingOnHivePR(t *testing.T) {
	labels := []string{"needs-human", "decision-needed"}
	sources := []string{github.HoldSourcePerson}
	in := issueOwnershipInput{repo: cardTestRepo, number: 1, labels: labels, held: true, holdSources: sources, hiveClosingPR: 42}
	o := decideIssueOwnershipGated(in, ownershipEnv{now: cardTestNow})
	if !o.WaitingElsewhere {
		t.Fatalf("ownership = %+v, want waiting on PR", o)
	}
	row := cardIssueRow{repoFull: cardTestRepo, issue: cardIssue(1, labels...), held: true, holdSources: sources, hiveClosingPR: 42, ownership: &o}
	if got := decideIssueCard(row, cardTestInputs(nil)); got.Key != cardBandCoveredByPR {
		t.Errorf("card = %+v, want covered by PR", got)
	}
}
