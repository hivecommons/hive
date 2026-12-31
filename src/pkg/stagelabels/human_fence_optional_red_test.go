package stagelabels

import (
	"strings"
	"testing"
)

// A pull request the lane holds for an owner's approval of a workflow
// change (the workflow-path fence an approval releases,
// hivecommons/hive#28409) with its required checks green and a check the
// base does not require red: the red check often cannot pass before the
// merge (it reads an image the merge publishes), so it must not send the
// head to the fixing stage — the approval ask keeps the PR and the digest
// names the red check for the owner to weigh. Danathar/arch-bootc#923 sat
// at 070 "the hive fixing this head" for half a day with nobody working it
// and no ask in the owner's inbox (hivecommons/hive#29149).
func TestRouteHumanWorkflowFenceApprovalOverOptionalRed(t *testing.T) {
	const cause = "the PR edits CI workflow / action files: awaiting owner approval"
	fenced := func() Evidence {
		e := readyEvidence()
		e.Checks = CheckSummary{Total: 3, Green: 1, Red: []string{"Published gnome image is signed by this repository's key", "Upgrade gnome"}, Known: true}
		e.SelfAuthored = true
		e.Cause, e.CauseReason, e.LaneReason = CauseDecision, cause, "contributor-lane:workflow-path"
		e.ManualMerge = true
		e.ApprovalReleasesFence = true
		e.ApprovalOverOptionalRed = true
		return e
	}

	// The ask keeps the PR: 085 under the fence's own cause, never a
	// repair stage, with the red checks left in the digest.
	r := RouteHuman(fenced())
	if r.Stage != NeedsDecision || !r.ManualMerge || !r.ApprovalReleasesFence {
		t.Fatalf("route = %+v, want 085 under the releasable workflow-path fence", r)
	}
	if r.LaneReason != "" {
		t.Fatalf("lane reason = %q, want it empty so the lane's own fence reason is kept", r.LaneReason)
	}
	for _, reason := range r.Reasons {
		if strings.HasPrefix(reason, "red checks:") {
			t.Fatalf("route asks the author to fix a check the owner must weigh: %+v", r)
		}
	}
	if !containsString(r.Reasons, cause) {
		t.Fatalf("route reasons = %q, want the fence's approval ask", r.Reasons)
	}
	if !strings.Contains(r.Summary, "1/3 checks green, red: Published gnome image is signed by this repository's key, Upgrade gnome") {
		t.Fatalf("summary = %q, want the red checks named for the owner", r.Summary)
	}
	got := DecisionComment(r)
	for _, want := range []string{
		"Needs a decision, not a merge",
		cause,
		"a trusted merger approves this head (`abc1234`) with a GitHub **Approve** review",
		"1/3 checks green, red: Published gnome image is signed by this repository's key, Upgrade gnome",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("085 comment missing %q:\n%s", want, got)
		}
	}

	// A red check the required set holds (or a set that could not be read:
	// the flag stays false) is red CI as before: the author's to fix.
	required := fenced()
	required.ApprovalOverOptionalRed = false
	if r := RouteHuman(required); r.Stage != Fixing || r.LaneReason != "check-failing:Published gnome image is signed by this repository's key" {
		t.Fatalf("red required check under the fence: route = %+v, want 070 check-failing", r)
	}

	// What stops the merge itself still goes back to the author, with the
	// ask gone: a missing sign-off is the author's to add.
	dco := fenced()
	dco.DCO = DCONo
	if r := RouteHuman(dco); r.Stage != Fixing || r.LaneReason != LaneReasonDCOMissing || len(r.Reasons) != 1 {
		t.Fatalf("missing DCO under the fence: route = %+v, want 070 for the sign-off alone", r)
	}

	// A reviewer's changes request is the author's to answer, not the
	// owner's approval's to override.
	changes := fenced()
	changes.Verdict = VerdictChangesRequested
	if r := RouteHuman(changes); r.Stage != Fixing || r.LaneReason != LaneReasonChangesRequested {
		t.Fatalf("changes requested under the fence: route = %+v, want 070 for the verdict", r)
	}

	// The flag means nothing without the fence it names: a plain head with
	// a red check is red CI, whoever would approve it. The head stays
	// self-authored, as the fenced ones above, so its repair stage is 070
	// (FixingStageFor picks 071/072 by author kind otherwise).
	stray := readyEvidence()
	stray.Checks = CheckSummary{Total: 3, Green: 2, Red: []string{"e2e"}, Known: true}
	stray.SelfAuthored = true
	stray.ApprovalOverOptionalRed = true
	if r := RouteHuman(stray); r.Stage != Fixing || r.LaneReason != "check-failing:e2e" {
		t.Fatalf("stray flag without a fence: route = %+v, want 070 check-failing:e2e", r)
	}
}
