package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// projectbluefin/chairlift#799: a change request left on an older commit
// the author pushed past waits on the reviewer. It is a person's decision
// (085), never the author's 071 / 072, so no nudge goes out and no adoption
// clock runs against an author who did the work. A needs-rebase label is
// still the author's.
func TestClassifyStageReReviewRequestedWaitsOnTheReviewer(t *testing.T) {
	reason := prstage.ReReviewRequestedReason([]string{"Danathar"})
	for _, tc := range []struct {
		name   string
		lane   string
		kind   authorkind.Kind
		labels []string
		want   stagelabels.Stage
		human  bool
	}{
		{name: "clanker PR on the contributor lane", lane: stageLaneContributor, kind: authorkind.Clanker, want: stagelabels.NeedsDecision, human: true},
		{name: "human PR on the trusted-author lane", lane: stageLaneTrusted, kind: authorkind.Human, want: stagelabels.NeedsDecision, human: true},
		{name: "needs-rebase is still the author's", lane: stageLaneContributor, kind: authorkind.Clanker, labels: []string{"needs-rebase"}, want: stagelabels.ReturnedToContributor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := ClassifyStage(stageObservation{Lane: tc.lane, Reason: reason, HeadSHA: goldenHead, AuthorKind: tc.kind, Labels: tc.labels})
			if v.Stage != tc.want || v.Human != tc.human {
				t.Fatalf("classified as %+v, want stage=%s human=%v", v, tc.want, tc.human)
			}
		})
	}
	// The head-scoped request keeps today's route: the author's turn.
	if v := ClassifyStage(stageObservation{Lane: stageLaneContributor, Reason: contributorLaneReasonChangesRequested, HeadSHA: goldenHead, AuthorKind: authorkind.Clanker}); v.Stage != stagelabels.ReturnedToContributor {
		t.Fatalf("changes requested on the head classified as %+v, want 072", v)
	}
}

// hivecommons/hive#25639: the hive's own 085 label write restarts the PR's
// checks. A pending check on the same approved head must not withdraw the
// request for the reviewer's re-review.
func TestReReviewRequestHoldsAcrossPendingChecks(t *testing.T) {
	prev := stagelabels.Record{
		Stage:        stagelabels.NeedsDecision,
		Reason:       prstage.ReReviewRequestedReason([]string{"alice"}),
		ActivityHead: goldenHead,
	}
	approved := stageObservation{
		Lane:    stageLaneSelf,
		HeadSHA: goldenHead,
		Reason:  "check-pending",
		Detail: stageDetail{
			VerdictKnown: true,
			Verdict:      ContributorLaneVerdict{Configured: true, Verdict: "approve", Approved: true},
		},
	}
	reviewed := stageVerdict{Stage: stagelabels.Reviewed, Rank: stageRankOwned}

	got, ok := PreserveNeedsDecisionOnSameHead(prev, true, approved, reviewed)
	if !ok || got.Stage != stagelabels.NeedsDecision || !got.Human || got.Reason != prev.Reason {
		t.Errorf("pending check on the same head: got %+v, ok=%v, want 085 held with reason %q", got, ok, prev.Reason)
	}

	for _, tc := range []struct {
		name    string
		mutate  func(*stageObservation)
		verdict stageVerdict
	}{
		{name: "new head", mutate: func(o *stageObservation) { o.HeadSHA = "feed5678" }, verdict: reviewed},
		{name: "red check", mutate: func(o *stageObservation) { o.Reason = "check-failing:unit" }, verdict: stageVerdict{Stage: stagelabels.Fixing, Rank: stageRankOwned}},
		{name: "fixing while a check is pending", mutate: func(*stageObservation) {}, verdict: stageVerdict{Stage: stagelabels.Fixing, Rank: stageRankOwned}},
		{name: "checks finished", mutate: func(o *stageObservation) { o.Reason = "" }, verdict: reviewed},
		{name: "trusted approval of this head", mutate: func(o *stageObservation) {
			o.Detail.HumanApprover, o.Detail.HumanApprovalHead = "alice", goldenHead
		}, verdict: reviewed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := approved
			tc.mutate(&obs)
			if got, ok := PreserveNeedsDecisionOnSameHead(prev, true, obs, tc.verdict); ok {
				t.Fatalf("must release the hold, got %+v", got)
			}
		})
	}
}
