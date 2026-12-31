package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/docs#1098: four reviewers approved, one asked for a small
// change, and the workflow-file fence parked the head on a person.
func TestChangesComeBeforeALanePark(t *testing.T) {
	const head = "fa432a7"
	bundle := func(verdict string) ContributorLaneVerdict {
		return ContributorLaneVerdict{Configured: true, Verdict: "approve", VerifiedBundleHead: head, VerifiedBundleComplete: true, VerifiedBundleVerdict: verdict}
	}
	for _, tt := range []struct {
		name    string
		reason  string
		labels  []string
		verdict ContributorLaneVerdict
		parked  bool
	}{
		{name: "a reviewer asked for changes", reason: contributorLaneReasonWorkflowPath, verdict: bundle("changes_requested")},
		{name: "the folded verdict asks for changes", reason: contributorLaneReasonWorkflowPath, verdict: ContributorLaneVerdict{Configured: true, Verdict: "changes_requested"}},
		{name: "every reviewer approved", reason: contributorLaneReasonWorkflowPath, verdict: bundle("approve"), parked: true},
		{name: "rejected", reason: contributorLaneReasonWorkflowPath, verdict: ContributorLaneVerdict{Configured: true, Verdict: "reject"}, parked: true},
		{name: "a person's hold", reason: contributorLaneReasonWorkflowPath, labels: []string{"hold"}, verdict: bundle("changes_requested"), parked: true},
		{name: "a hold on the reporter", reason: contributorLaneReasonReporterTrustHold, verdict: bundle("changes_requested"), parked: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyStage(stageObservation{Lane: stageLaneContributor, Reason: tt.reason, HeadSHA: head, Labels: tt.labels,
				Detail: stageDetail{VerdictKnown: true, Verdict: tt.verdict}})
			if parked := got.Stage == stagelabels.NeedsDecision; parked != tt.parked {
				t.Fatalf("stage = %+v, want parked on a person = %v", got, tt.parked)
			}
			if !tt.parked && got.Reason != stagelabels.LaneReasonChangesRequested {
				t.Fatalf("reason = %q, want %q", got.Reason, stagelabels.LaneReasonChangesRequested)
			}
		})
	}
}
