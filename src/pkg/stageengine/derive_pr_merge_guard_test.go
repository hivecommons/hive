package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// hivecommons/hive#25548, 2026-12-20 00:59Z: the contributor lane had the PR
// queued (050). On the next pass it could not take the destination-merge
// lock, and the trusted-author lane's weak untrusted-author-role 090 stood
// in for it, asking a person to merge a PR the hive was about to merge.
func TestResolveStageMergeGuardKeepsTheStage(t *testing.T) {
	detail := stageDetail{
		VerdictKnown: true,
		Verdict:      ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"},
	}
	guard := stageObservation{Lane: stageLaneContributor, HeadSHA: "3f0d42f3", Reason: prstage.StageReasonBaseRefreshMergeGuard, Err: true, Detail: detail}
	weak := stageObservation{Lane: stageLaneTrusted, HeadSHA: "3f0d42f3", Reason: "untrusted-author-role", Detail: detail}
	if v := ClassifyStage(weak); v.Rank == stageRankNone || v.Rank >= stageRankOwned {
		t.Fatalf("precondition: untrusted-author-role classified %+v, want a weak opinion", v)
	}
	list := []stageObservation{weak, guard}
	if v, _, _ := ResolveStage(list); v.Rank != stageRankNone {
		t.Fatalf("ResolveStage = %+v, want no opinion", v)
	}
	if d := derivePR(FactsFromPRObservations(list)); !d.Abstain || d.Reason != prstage.StageReasonBaseRefreshMergeGuard {
		t.Fatalf("derivePR = %+v, want abstain on %q", d, prstage.StageReasonBaseRefreshMergeGuard)
	}
	owned := stageObservation{Lane: stageLaneTrusted, HeadSHA: "3f0d42f3", Reason: "required-check-failing:build", Detail: detail}
	if v, _, _ := ResolveStage([]stageObservation{owned, guard}); v.Rank != stageRankOwned || v.Stage != FixingStage(owned) {
		t.Fatalf("owned opinion with a merge-guard pass = %+v, want owned %v", v, FixingStage(owned))
	}
}
