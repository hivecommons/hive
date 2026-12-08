package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#22430 (option A), seen on projectbluefin/ps-printer-app#294:
// a trusted maintainer's approval recorded for head H (a `/hive decision
// approve`, folded into HumanApprover / HumanApprovalHead) overrides the
// swarm's reject / changes_requested on H, as a GitHub Approve review on H
// already does at the merge gate. The PR follows the lane's own reason (095
// while it soaks, 090 when a person must press merge) instead of 070. The
// approval is head-pinned: one recorded for another head overrides nothing.
func TestClassifyStageHumanApprovalOverridesBlockingVerdictOnHead(t *testing.T) {
	reject := ContributorLaneVerdict{Configured: true, Verdict: "reject"}
	changes := ContributorLaneVerdict{Configured: true, Verdict: "changes_requested"}
	const oldHead = "0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0"
	fixing := FixingStage(stageObservation{Lane: stageLaneSelf})
	cases := []struct {
		name       string
		reason     string
		detail     stageDetail
		wantStage  stagelabels.Stage
		wantReason string
	}{
		{
			name:      "reject, approved on the head, soaking → 095",
			reason:    contributorLaneReasonSoaking,
			detail:    stageDetail{VerdictKnown: true, Verdict: reject, HumanApprover: "clubanderson", HumanApprovalHead: goldenHead},
			wantStage: stagelabels.PreMergeSoak,
		},
		{
			name:      "changes_requested, approved on the head, soaking → 095",
			reason:    contributorLaneReasonSoaking,
			detail:    stageDetail{VerdictKnown: true, Verdict: changes, HumanApprover: "clubanderson", HumanApprovalHead: goldenHead},
			wantStage: stagelabels.PreMergeSoak,
		},
		{
			name:      "reject, approved on the head, auto-merge off → 090",
			reason:    "repo-auto-merge-disabled",
			detail:    stageDetail{VerdictKnown: true, Verdict: reject, HumanApprover: "clubanderson", HumanApprovalHead: goldenHead},
			wantStage: stagelabels.ReadyForHumanMerge,
		},
		{
			name:       "reject, approval recorded for an older head → still fixing",
			reason:     contributorLaneReasonSoaking,
			detail:     stageDetail{VerdictKnown: true, Verdict: reject, HumanApprover: "clubanderson", HumanApprovalHead: oldHead},
			wantStage:  fixing,
			wantReason: "reviewer-verdict:reject",
		},
		{
			name:       "reject, no approval → fixing as before",
			reason:     contributorLaneReasonSoaking,
			detail:     stageDetail{VerdictKnown: true, Verdict: reject},
			wantStage:  fixing,
			wantReason: "reviewer-verdict:reject",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := ClassifyStage(stageObservation{Lane: stageLaneSelf, Reason: tc.reason, HeadSHA: goldenHead, Detail: tc.detail})
			if v.Stage != tc.wantStage {
				t.Fatalf("classified as %+v, want stage %s", v, tc.wantStage)
			}
			if tc.wantReason != "" && v.Reason != tc.wantReason {
				t.Fatalf("classified as %+v, want reason %q", v, tc.wantReason)
			}
		})
	}
}

// The override is head-pinned in the helpers every derivation reads.
func TestVerdictBlocksHeadIsHeadPinned(t *testing.T) {
	d := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Verdict: "reject"}, HumanApprover: "clubanderson", HumanApprovalHead: goldenHead}
	if !VerdictBlocks(d) {
		t.Fatal("VerdictBlocks = false; the verdict itself still asks for changes")
	}
	if VerdictBlocksHead(d, goldenHead) || !TrustedHumanApprovedOverBlock(d, goldenHead) {
		t.Fatal("an approval on the head did not override the reject on it")
	}
	if !VerdictBlocksHead(d, "f00dfeed") || TrustedHumanApprovedOverBlock(d, "f00dfeed") {
		t.Fatal("an approval on another head overrode the reject on a new head")
	}
	if TrustedHumanApprovedRequiresHuman(d, goldenHead) {
		t.Fatal("a reject read as an answered requires_human question")
	}
}
