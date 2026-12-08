package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#22430, seen on projectbluefin/ps-printer-app#294: a
// hive-authored PR held by the swarm's reject took a maintainer's
// `/hive decision approve` recorded for its head. A GitHub APPROVED review
// on the head already cleared a changes-requested gate outcome; the
// recorded text form did not. The maintainer decision (option A) puts the
// two forms on the same footing, so the recorded approval clears the gate
// the same way.
func TestSelfMergeReviewGateRecordedDecisionApproveOverridesChangesRequested(t *testing.T) {
	reviewCalls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/7/reviews" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		reviewCalls++
		json.NewEncoder(w).Encode([]map[string]any{})
	}))
	defer api.Close()

	var rec reviewGateRecords
	c := newReviewGateSweepClient(api.URL, ReviewGate{
		Mode:    func() string { return ReviewGateModeEnforce },
		Verdict: func(string, int, string) ReviewGateVerdict { return reviewGateChanges },
	}, &rec)
	store := review.NewHumanChangeRequests("")
	if err := store.Record(review.HumanChangeRequest{
		Repo: "acme/widget", Number: 7, HeadSHA: "sha7",
		Source: review.HumanChangeRequestSourceDecision, SourceID: 4242,
		Actor: "clubanderson", Body: "The overlap with core-appliance.sh is accepted.",
		Kind:        review.HumanChangeRequestKindApprove,
		CommentedAt: reviewHoldVerdictAt.Add(time.Hour), RecordedAt: reviewHoldVerdictAt.Add(time.Hour),
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	c.humanChangeRequests = store

	reason := c.mergeReviewGate(context.Background(), "acme/widget", "acme", "widget", stageLaneSelf, 7, nil, "sha7", "", false)
	if reason != "" {
		t.Fatalf("reason = %q, want the recorded approval to clear the gate", reason)
	}
	if reviewCalls != 1 {
		t.Fatalf("review API calls = %d, want 1 (the live APPROVED-review read)", reviewCalls)
	}
	if len(rec.evals) != 1 {
		t.Fatalf("evaluations = %+v, want one", rec.evals)
	}
	e := rec.evals[0]
	if e.Outcome != ReviewGateOutcomeHumanApproved || e.HumanApprover != "clubanderson" || e.Overrode != "changes-requested:correctness,security" || e.WouldHold {
		t.Fatalf("evaluation = %+v, want the recorded approval to override the changes-requested outcome", e)
	}
}

// The review verdict hold (reviewVerdictGate) is not keyed to the current
// head, and its release scan reads GitHub reviews and `/hive approve`
// replies only. A `/hive decision approve` recorded for the head by the
// un-park sweep releases the reject hold the same way a `/hive approve`
// reply does (hivecommons/hive#22430): the reply promised the merge path,
// and the sweep records the release so the dashboard's your-turn row drops
// it with the hold.
func TestReviewVerdictGateRecordedDecisionApproveReleases(t *testing.T) {
	verdictAt := reviewHoldVerdictAt
	decisionAt := verdictAt.Add(90 * time.Minute)
	for _, tc := range []struct {
		name       string
		kind       string
		at         time.Time
		wantReason string
	}{
		{name: "approval recorded for the head after the verdict releases the hold", kind: review.HumanChangeRequestKindApprove, at: decisionAt},
		{name: "approval recorded before the verdict does not release", kind: review.HumanChangeRequestKindApprove, at: verdictAt.Add(-time.Minute), wantReason: autoMergeReasonReviewRejected},
		{name: "instruction recorded for the head is not a release", at: decisionAt, wantReason: "held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			// Nothing on GitHub releases the hold: no reviews, no comments.
			front := &reviewHoldFront{}
			srv := newReviewHoldFront(t, api.URL, front)
			defer srv.Close()

			c := newAutoMergeSweepClient(srv.URL)
			c.reviewVerdictHold = verdictHoldFor("acme/widget", ReviewVerdictHold{Held: true, Verdict: "reject", HeadSHA: "sha7", RecordedAt: verdictAt})
			store := review.NewHumanChangeRequests("")
			if err := store.Record(review.HumanChangeRequest{
				Repo: "acme/widget", Number: 7, HeadSHA: "sha7",
				Source: review.HumanChangeRequestSourceDecision, SourceID: 4242,
				Actor: "clubanderson", Body: "The overlap is accepted.",
				Kind: tc.kind, CommentedAt: tc.at, RecordedAt: tc.at,
			}); err != nil {
				t.Fatalf("record: %v", err)
			}
			c.humanChangeRequests = store
			releases := 0
			c.recordReviewHoldRelease = func(repo string, number int, release hgithub.ReviewHoldRelease) { releases++ }

			event, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			if tc.wantReason != "" {
				// An instruction standing on the head parks the PR at the
				// human-changes-requested gate before the verdict gate; any
				// hold is fine, the PR must simply not merge.
				if err != nil || reason == "" {
					t.Fatalf("reason = %q, err = %v; want held", reason, err)
				}
				if merges != 0 {
					t.Fatalf("merges = %d; want no merge over the hold", merges)
				}
				return
			}
			if err != nil || reason != "" {
				t.Fatalf("reason = %q, err = %v; want the recorded approval to release the hold", reason, err)
			}
			if event.MergeSHA != "merge7" || merges != 1 {
				t.Fatalf("event = %+v, merges = %d; want one merge", event, merges)
			}
			if releases != 1 {
				t.Fatalf("release ledger writes = %d, want 1 so the dashboard drops the row", releases)
			}
		})
	}
}
