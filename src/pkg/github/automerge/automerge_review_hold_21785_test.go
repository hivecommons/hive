package automerge

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#21785: a trusted merger's `/hive approve` reply to a
// requires_human verdict on the current head released the verdict hold, but
// the enforcing review gate still held review-gate:requires-human and the
// stage route still read the decision as unanswered (085). The reply is now
// recorded as the merger's approval of the head, which both read, exactly as
// an APPROVED review on the head is. A person who is not a trusted merger
// still releases the verdict hold only.
func TestSelfAuthoredSweepHiveApproveAnswersRequiresHumanGate21785(t *testing.T) {
	after := reviewHoldVerdictAt.Add(90 * time.Minute)
	for _, tc := range []struct {
		name       string
		by         string
		wantReason string
	}{
		{name: "trusted merger replied /hive approve", by: "bob"},
		{name: "untrusted person replied /hive approve", by: "owner", wantReason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeRequiresHuman},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			front := &reviewHoldFront{comments: []reviewHoldActivity{{login: tc.by, body: "/hive approve", createdAt: after}}}
			srv := newReviewHoldFront(t, api.URL, front)
			defer srv.Close()

			var rec reviewGateRecords
			c := newReviewGateSweepClient(srv.URL, ReviewGate{
				Mode:    func() string { return ReviewGateModeEnforce },
				Verdict: func(string, int, string) ReviewGateVerdict { return reviewGateRequiresHuman },
			}, &rec)
			store := review.NewHumanChangeRequests("")
			c.humanChangeRequests = store
			c.reviewVerdictHold = verdictHoldFor("acme/widget", requiresHumanHold("sha7"))

			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			if err != nil {
				t.Fatalf("sweep err = %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			req, recorded := review.DecisionAnswerFor(store, "acme/widget", 7, "sha7")
			if tc.wantReason != "" {
				if merges != 0 || recorded {
					t.Fatalf("merges = %d, recorded = %+v; want held with no recorded decision", merges, req)
				}
				return
			}
			if merges != 1 {
				t.Fatalf("merges = %d, want one", merges)
			}
			if !recorded || !req.IsApproval() || req.Actor != "bob" || req.Source != review.HumanChangeRequestSourceDecision {
				t.Fatalf("recorded decision = %+v (found %v); want bob's approval on sha7", req, recorded)
			}
			last := rec.evals[len(rec.evals)-1]
			if last.Outcome != ReviewGateOutcomeHumanApproved || last.HumanApprover != "bob" || last.Overrode != ReviewGateOutcomeRequiresHuman {
				t.Fatalf("evaluation = %+v; want requires-human overridden by bob", last)
			}
		})
	}
}
