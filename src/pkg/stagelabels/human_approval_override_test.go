package stagelabels

import "testing"

// hivecommons/hive#22430 (option A): a trusted merger's approval of exactly
// the head (HumanApprover, head-pinned by the caller) overrides the swarm's
// changes_requested / reject on it, so the human route does not send the
// head back to its author. Without the approval the verdict still routes to
// the fixing stage.
func TestRouteHumanApprovalOverridesChangesRequestedOnHead(t *testing.T) {
	green := CheckSummary{Known: true, Total: 3, Green: 3}
	base := Evidence{Head: "6cc067b0000000000000000000000000000000", SelfAuthored: true, Verdict: VerdictChangesRequested, Cause: CauseTrust, Checks: green}

	held := RouteHuman(base)
	if held.Stage != Fixing || held.LaneReason != LaneReasonChangesRequested {
		t.Fatalf("no approval: route = %+v, want fixing on changes_requested", held)
	}

	approved := base
	approved.HumanApprover = "clubanderson"
	got := RouteHuman(approved)
	if got.Stage == Fixing || got.Stage == NeedsAuthor || got.Stage == ReturnedToContributor {
		t.Fatalf("approved head: route = %+v, want the merge path, not the author", got)
	}
	if got.Stage != ReadyForHumanMerge || got.HumanApprover != "clubanderson" {
		t.Fatalf("approved head: route = %+v, want 090 carrying the approver", got)
	}

	// A red check is still the author's, approval or not.
	red := approved
	red.Checks = CheckSummary{Known: true, Total: 3, Green: 2, Red: []string{"build"}}
	if r := RouteHuman(red); r.Stage != Fixing {
		t.Fatalf("approved head with a red check: route = %+v, want fixing", r)
	}
}
