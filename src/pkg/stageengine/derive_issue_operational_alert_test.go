package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An operations-family infrastructure alert derives 010-actionable even when
// it wears a needs-human / needs-decision park: the alert is operational work,
// never a question for a person (no 045).
func TestDeriveIssueOperationalAlertNeverParks(t *testing.T) {
	cases := []struct {
		name string
		mut  func(f *Facts)
	}{
		{"needs-human", func(f *Facts) { f.Park.NeedsHuman = true }},
		{"decision label", func(f *Facts) { f.Park.DecisionLabel = stagelabels.IssueNeedsDecision.Label() }},
		{"needs-human with approved direction", func(f *Facts) {
			f.Park.NeedsHuman = true
			f.Issue.ApprovedDirectionLabel = "approved-direction"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := derivedIssueFacts(func(f *Facts) {
				f.Issue.OperationalAlert = true
				tc.mut(f)
			})
			d := DeriveIssue(f)
			if d.Stage != stagelabels.Actionable {
				t.Fatalf("operational alert derived stage %v (%s), want %v", d.Stage, d.Reason, stagelabels.Actionable)
			}
		})
	}
}

// Without the operational-alert verdict the same needs-human facts still park
// at 045, so the suppression is specific to the classified alerts.
func TestDeriveIssueNeedsHumanStillParksWithoutOperationalAlert(t *testing.T) {
	f := derivedIssueFacts(func(f *Facts) { f.Park.NeedsHuman = true })
	if d := DeriveIssue(f); d.Stage != stagelabels.IssueNeedsDecision {
		t.Fatalf("plain needs-human derived %v, want %v", d.Stage, stagelabels.IssueNeedsDecision)
	}
}
