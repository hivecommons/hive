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

// hivecommons/hive#23353, seen on Danathar/appbox#253: the owner answered
// the swarm's finding with `/hive decision approve` on head A, then the
// hive merged the base in (head B, diff against base unchanged) and the
// decision was carried to B. B has no swarm aggregate, and the delta planner
// never dispatches one for a base-merge-only change, so the gate held B as
// no-review-bundle forever with human_approver empty. The carried approval
// now clears B as it cleared A; an approval that never cleared A, or one
// recorded on B itself, does not.
func TestSelfMergeReviewGateCarriedDecisionApproveClearsRefreshedHead(t *testing.T) {
	const headA, headB = "sha-decided", "sha-refreshed"
	for _, tc := range []struct {
		name        string
		decidedOn   ReviewGateVerdict
		carriedFrom string
		directOnB   bool
		wantReason  string
		wantOutcome string
		wantBy      string
	}{
		{name: "approval carried from a requires_human head", decidedOn: reviewGateRequiresHuman, carriedFrom: headA, wantOutcome: ReviewGateOutcomeHumanApproved, wantBy: "danathar"},
		{name: "approval carried from a changes_requested head", decidedOn: reviewGateChanges, carriedFrom: headA, wantOutcome: ReviewGateOutcomeHumanApproved, wantBy: "danathar"},
		{name: "approval carried from an unreviewed head", decidedOn: reviewGateNoBundle, carriedFrom: headA, wantReason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeNoBundle, wantOutcome: ReviewGateOutcomeNoBundle},
		{name: "approval recorded on the refreshed head itself", decidedOn: reviewGateRequiresHuman, wantReason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeNoBundle, wantOutcome: ReviewGateOutcomeNoBundle},
		// hivecommons/hive#23370: the owner re-approves B directly after the
		// carry; the newer direct record must not shadow the carried one.
		{name: "direct re-approval over an approval carried from a changes_requested head", decidedOn: reviewGateChanges, carriedFrom: headA, directOnB: true, wantOutcome: ReviewGateOutcomeHumanApproved, wantBy: "danathar"},
		{name: "direct re-approval over an approval carried from an unreviewed head", decidedOn: reviewGateNoBundle, carriedFrom: headA, directOnB: true, wantReason: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeNoBundle, wantOutcome: ReviewGateOutcomeNoBundle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/253/reviews" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
				}
				json.NewEncoder(w).Encode([]map[string]any{})
			}))
			defer api.Close()

			var rec reviewGateRecords
			c := newReviewGateSweepClient(api.URL, ReviewGate{
				Mode: func() string { return ReviewGateModeEnforce },
				Verdict: func(_ string, _ int, head string) ReviewGateVerdict {
					if head == headA {
						return tc.decidedOn
					}
					return reviewGateNoBundle
				},
			}, &rec)
			store := review.NewHumanChangeRequests("")
			// The record as hgithub.DecisionCarrier.Carry leaves it once it
			// has verified B is the App's base merge into A.
			if err := store.Record(review.HumanChangeRequest{
				Repo: "acme/widget", Number: 253, HeadSHA: headB, CarriedFromHead: tc.carriedFrom,
				Source: review.HumanChangeRequestSourceDecision, SourceID: 2530,
				Actor: "Danathar", Body: "approve", Kind: review.HumanChangeRequestKindApprove,
				CommentedAt: reviewHoldVerdictAt.Add(time.Hour), RecordedAt: reviewHoldVerdictAt.Add(time.Hour),
			}); err != nil {
				t.Fatalf("record: %v", err)
			}
			if tc.directOnB {
				// The owner's later approval recorded on B itself (the
				// dashboard Approve / admin item_decision path).
				if err := store.Record(review.HumanChangeRequest{
					Repo: "acme/widget", Number: 253, HeadSHA: headB,
					Source: review.HumanChangeRequestSourceDecision, SourceID: 2531,
					Actor: "Danathar", Body: "approve", Kind: review.HumanChangeRequestKindApprove,
					CommentedAt: reviewHoldVerdictAt.Add(2 * time.Hour), RecordedAt: reviewHoldVerdictAt.Add(2 * time.Hour),
				}); err != nil {
					t.Fatalf("record direct: %v", err)
				}
			}
			c.humanChangeRequests = store

			reason := c.mergeReviewGate(context.Background(), "acme/widget", "acme", "widget", stageLaneSelf, 253, nil, headB, "", false)
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			if len(rec.evals) != 1 {
				t.Fatalf("evaluations = %+v, want one", rec.evals)
			}
			e := rec.evals[0]
			if e.HeadSHA != headB || e.Outcome != tc.wantOutcome || e.HumanApprover != tc.wantBy || e.WouldHold != (tc.wantReason != "") {
				t.Fatalf("evaluation = %+v, want outcome %q human_approver %q", e, tc.wantOutcome, tc.wantBy)
			}
			if tc.wantBy != "" && e.Overrode != ReviewGateOutcomeNoBundle {
				t.Fatalf("overrode = %q, want %q", e.Overrode, ReviewGateOutcomeNoBundle)
			}
		})
	}
}
