package automerge

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#22430 (option A), seen on projectbluefin/ps-printer-app#294:
// the swarm rejected the hive's own PR at head sha7 and a trusted maintainer
// answered `/hive decision approve`. The recorded approval of sha7 now
// overrides the reject at the review verdict hold and at the enforcing merge
// review gate, as a GitHub Approve review on sha7 already does, so the PR
// merges. The approval is head-pinned: one recorded for an earlier head
// releases nothing on sha7.
func TestSelfAuthoredSweepRecordedApprovalOverridesReject22430(t *testing.T) {
	after := reviewHoldVerdictAt.Add(30 * time.Minute)
	rejectGate := ReviewGateVerdict{Loaded: true, Found: true, Verdict: "reject"}
	rejectHold := ReviewVerdictHold{Held: true, Verdict: "reject", HeadSHA: "sha7", RecordedAt: reviewHoldVerdictAt}
	for _, tc := range []struct {
		name         string
		hold         bool
		approvalHead string
		wantReason   string
	}{
		{name: "approval on the head releases the hold and the gate", hold: true, approvalHead: "sha7"},
		{name: "approval on the head clears the gate", approvalHead: "sha7"},
		{name: "approval on an earlier head: the hold stands", hold: true, approvalHead: "sha6", wantReason: autoMergeReasonReviewRejected},
		{name: "approval on an earlier head: the gate holds", approvalHead: "sha6", wantReason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeChangesRequested},
		{name: "no approval: the gate holds", wantReason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeChangesRequested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			srv := newReviewHoldFront(t, api.URL, &reviewHoldFront{})
			defer srv.Close()

			var rec reviewGateRecords
			c := newReviewGateSweepClient(srv.URL, ReviewGate{
				Mode:    func() string { return ReviewGateModeEnforce },
				Verdict: func(string, int, string) ReviewGateVerdict { return rejectGate },
			}, &rec)
			store := review.NewHumanChangeRequests("")
			c.humanChangeRequests = store
			if tc.hold {
				c.reviewVerdictHold = verdictHoldFor("acme/widget", rejectHold)
			}
			if tc.approvalHead != "" {
				if err := store.Record(review.HumanChangeRequest{
					Repo: "acme/widget", Number: 7, HeadSHA: tc.approvalHead,
					Source: review.HumanChangeRequestSourceDecision, SourceID: 4242,
					Actor: "clubanderson", Body: "approve", Kind: review.HumanChangeRequestKindApprove,
					RecordedAt: after, CommentedAt: after,
				}); err != nil {
					t.Fatal(err)
				}
			}

			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			if err != nil {
				t.Fatalf("sweep err = %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			if tc.wantReason != "" {
				if merges != 0 {
					t.Fatalf("merges = %d, want none while the reject stands on the head", merges)
				}
				return
			}
			if merges != 1 {
				t.Fatalf("merges = %d, want one", merges)
			}
			last := rec.evals[len(rec.evals)-1]
			if last.Outcome != ReviewGateOutcomeHumanApproved || last.HumanApprover != "clubanderson" || last.Overrode != ReviewGateOutcomeChangesRequested {
				t.Fatalf("evaluation = %+v; want the reject (changes-requested) overridden by clubanderson", last)
			}
		})
	}
}
