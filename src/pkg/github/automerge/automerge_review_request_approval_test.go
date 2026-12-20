package automerge

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// foldReviewChangeRequest runs one stage pass on a contributor PR whose head
// sha7 carries bob's recorded CHANGES_REQUESTED review (id 1, 01:00), with
// reviews as GitHub's review list. The contributor lane is soaking.
func foldReviewChangeRequest(t *testing.T, reviews []map[string]any) (*review.HumanChangeRequests, stageObservation) {
	t.Helper()
	api := newSelfSweepGuardAPI(t, selfSweepFixture{reviews: reviews})
	t.Cleanup(api.Close)
	c := newAutoMergeSweepClient(api.URL)
	store := review.NewHumanChangeRequests("")
	c.humanChangeRequests = store
	if err := store.Record(review.HumanChangeRequest{
		Repo: "acme/widget", Number: 7, HeadSHA: "sha7",
		Source: review.HumanChangeRequestSourceReview, SourceID: 1,
		Actor: "bob", Body: "Add the test results to the PR body.",
		RecordedAt: time.Date(2026, 10, 28, 1, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
	list := []stageObservation{{
		Lane: stageLaneContributor, Owner: "acme", Repo: "widget", Number: 7, HeadSHA: "sha7",
		AuthorKind: authorkind.Clanker, Reason: contributorLaneReasonSoaking,
		Detail: stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true}},
	}}
	c.foldRecordedDecision(context.Background(), list)
	return store, list[0]
}

// A maintainer requested changes, the author answered in the PR body, and the
// same maintainer approved the same head. The recorded review kept sending the
// PR back to its author (072) on every contributor-lane pass.
func TestFoldReviewChangeRequestYieldsToSameReviewersApproval(t *testing.T) {
	store, got := foldReviewChangeRequest(t, []map[string]any{
		delegatedReview(1, "bob", "CHANGES_REQUESTED", "sha7", "2026-10-28T01:00:00Z"),
		delegatedReview(2, "bob", "APPROVED", "sha7", "2026-10-28T02:00:00Z"),
	})
	if review.HumanChangeRequestFor(store, "acme/widget", 7, "sha7") != nil {
		t.Fatal("stage pass kept the change request after its reviewer approved the same head")
	}
	if a := review.HumanApprovalFor(store, "acme/widget", 7, "sha7"); a == nil || a.SourceID != 2 || a.Actor != "bob" {
		t.Fatalf("approval not recorded over the change request: %+v", a)
	}
	if got.Detail.HumanChangeRequester != "" {
		t.Fatalf("the stage still names %q as requesting changes", got.Detail.HumanChangeRequester)
	}
	if v := classifyStage(got); v.Stage == stagelabels.ReturnedToContributor {
		t.Fatalf("approved head was returned to its contributor: %+v", v)
	}
}

// Only the reviewer who asked for changes can take the request back, and only
// with an approval submitted after it.
func TestFoldReviewChangeRequestStandsWithoutThatReviewersApproval(t *testing.T) {
	for name, reviews := range map[string][]map[string]any{
		"another maintainer approved": {
			delegatedReview(1, "bob", "CHANGES_REQUESTED", "sha7", "2026-10-28T01:00:00Z"),
			delegatedReview(2, "carol", "APPROVED", "sha7", "2026-10-28T02:00:00Z"),
		},
		"the approval came first": {
			delegatedReview(2, "bob", "APPROVED", "sha7", "2026-10-28T00:30:00Z"),
			delegatedReview(1, "bob", "CHANGES_REQUESTED", "sha7", "2026-10-28T01:00:00Z"),
		},
	} {
		store, got := foldReviewChangeRequest(t, reviews)
		if review.HumanChangeRequestFor(store, "acme/widget", 7, "sha7") == nil {
			t.Fatalf("%s: the change request was dropped", name)
		}
		if v := classifyStage(got); v.Stage != stagelabels.ReturnedToContributor {
			t.Fatalf("%s: stage = %+v, want returned to contributor", name, v)
		}
	}
}
