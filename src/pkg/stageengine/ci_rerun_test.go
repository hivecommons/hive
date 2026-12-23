package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A spent or refused re-run parks the pull request only when CI is all that
// holds it.
func TestCIRerunParkOwnsStage(t *testing.T) {
	const optional = "ci-failed-run:Link check=cancelled"
	approved := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}}
	blocked := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: "changes_requested"}}
	at := func(s stagelabels.Stage) stageVerdict { return stageVerdict{Stage: s, Rank: stageRankOwned} }
	for _, tc := range []struct {
		name    string
		verdict stageVerdict
		reason  string
		detail  stageDetail
		want    bool
	}{
		{"unfinished optional run on an approved head", at(stagelabels.AwaitingMergeAdmission), optional, approved, true},
		{"red check on a returned head", at(stagelabels.ReturnedToContributor), "check-failure", stageDetail{}, true},
		{"review asks for changes", at(stagelabels.Fixing), optional, blocked, false},
		{"already parked", at(stagelabels.NeedsDecision), optional, approved, false},
		{"finished", stageVerdict{Terminal: true}, optional, approved, false},
		{"not a CI reason", at(stagelabels.AwaitingMergeAdmission), "behind", approved, false},
	} {
		if got := CIRerunParkOwnsStage(tc.verdict, tc.reason, tc.detail); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
