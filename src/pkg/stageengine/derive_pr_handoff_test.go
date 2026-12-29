package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#14482: the trusted-author tier used to hand the App's
// own PRs off under the contributor lane's reason, so a trusted-author
// observation read as if the contributor lane had routed the PR. Each tier
// now hands off under its own reason; both are no-opinion hand-offs and the
// self-authored lane's review-gate hold owns the stage.
func TestClassifyStageAppAuthoredHandoffsAreNoOpinion(t *testing.T) {
	for _, tc := range []struct {
		lane, reason string
	}{
		{stageLaneTrusted, trustedAuthorReasonAppAuthored},
		{stageLaneTrusted, prstage.TrustedAuthorReasonLeftToContributor},
		{stageLaneContributor, contributorLaneReasonAppAuthored},
	} {
		v := ClassifyStage(stageObservation{Lane: tc.lane, Reason: tc.reason, HeadSHA: goldenHead})
		if v.Rank != stageRankNone || v.Stage != stagelabels.None || v.Terminal {
			t.Fatalf("%s %q classified as %+v, want no opinion", tc.lane, tc.reason, v)
		}
	}
}

func TestResolveStageAppAuthoredHandoffsAttributeToSelfLane(t *testing.T) {
	list := []stageObservation{
		{Lane: stageLaneSelf, Reason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeNoBundle, HeadSHA: goldenHead, Detail: stageDetail{Role: stagelabels.RoleTrusted}},
		{Lane: stageLaneTrusted, Reason: trustedAuthorReasonAppAuthored, HeadSHA: goldenHead},
		{Lane: stageLaneContributor, Reason: contributorLaneReasonAppAuthored, HeadSHA: goldenHead},
	}
	v, role, obs := ResolveStage(list)
	if v.Stage != stagelabels.ReviewPending || v.Rank != stageRankOwned {
		t.Fatalf("stage = %v rank %d, want owned review-pending", v.Stage, v.Rank)
	}
	if role != stagelabels.RoleTrusted {
		t.Fatalf("role = %v, want trusted", role)
	}
	if obs.Lane != stageLaneSelf {
		t.Fatalf("attributed to lane %q, want %q", obs.Lane, stageLaneSelf)
	}
}

// hivecommons/hive#14607 kept a posted decision question above a conflicting
// lane reason ("a conflict is moot if the answer is to close it").
// hivecommons/hive#26482 reverses that for conflicts: a conflicting PR cannot
// merge whatever the person decides, so the rebase is owed now and the
// decision only gates the merge. Red CI and a changes-requested verdict keep
// parking behind the question: the answer may make them moot.
func TestClassifyStageConflictOutranksPendingDecision(t *testing.T) {
	detail := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: "requires_human", DecisionRequested: true}}
	for _, reason := range []string{"conflicting", "not-mergeable", "label:needs-rebase"} {
		v := ClassifyStage(stageObservation{Lane: stageLaneSelf, Reason: reason, HeadSHA: goldenHead, Detail: detail})
		if v.Stage != stagelabels.Fixing || v.Human || v.Reason != "" {
			t.Fatalf("%q classified as %+v, want fixing with no reason", reason, v)
		}
	}
	// A conflict spelled only by the label reaches the same fixing route.
	v := ClassifyStage(stageObservation{Lane: stageLaneSelf, Reason: "check-pending", HeadSHA: goldenHead, Labels: []string{"needs-rebase"}, Detail: detail})
	if v.Stage != stagelabels.Fixing || v.Human {
		t.Fatalf("needs-rebase label classified as %+v, want fixing", v)
	}
	// The park still holds a head whose only defect is not its base.
	for _, reason := range []string{"changes-requested", "check-failing:unit", "ci-pending"} {
		v := ClassifyStage(stageObservation{Lane: stageLaneSelf, Reason: reason, HeadSHA: goldenHead, Detail: detail})
		if v.Stage != stagelabels.NeedsDecision || !v.Human || v.Reason != StageReasonDecisionRequested {
			t.Fatalf("%q classified as %+v, want needs-decision with %s", reason, v, StageReasonDecisionRequested)
		}
	}
	plain := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: "requires_human"}}
	if v := ClassifyStage(stageObservation{Lane: stageLaneSelf, Reason: "conflicting", HeadSHA: goldenHead, Detail: plain}); v.Stage != FixingStage(stageObservation{Lane: stageLaneSelf}) {
		t.Fatalf("conflicting without a decision request classified as %+v, want fixing", v)
	}
}
