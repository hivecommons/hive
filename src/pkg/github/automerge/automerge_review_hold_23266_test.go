package automerge

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/pipeline"
)

// hivecommons/hive#23266: a `/hive decision approve` recorded for the head
// (body "approve", as the decision operator and the dashboard Approve record
// it) released the requires_human hold at the merge gate, but the release the
// sweep handed to the ledger carried the decision's text. The ledger accepts a
// comment release only by the `/hive approve` command, so nothing was written
// and pipeline.ReviewHolds kept the hold: the your-turn card stayed in Decide.
func TestReviewVerdictGateRecordedDecisionReleaseReachesPipeline23266(t *testing.T) {
	decisionAt := reviewHoldVerdictAt.Add(90 * time.Minute)
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	// Nothing on GitHub releases the hold: no reviews, no comments.
	srv := newReviewHoldFront(t, api.URL, &reviewHoldFront{})
	defer srv.Close()

	c := newAutoMergeSweepClient(srv.URL)
	c.reviewVerdictHold = verdictHoldFor("acme/widget", requiresHumanHold("sha7"))
	store := review.NewHumanChangeRequests("")
	if err := store.Record(review.HumanChangeRequest{
		Repo: "acme/widget", Number: 7, HeadSHA: "sha7",
		Source: review.HumanChangeRequestSourceDecision, SourceID: 4242,
		Actor: "owner", Body: "approve",
		Kind: review.HumanChangeRequestKindApprove, CommentedAt: decisionAt, RecordedAt: decisionAt,
	}); err != nil {
		t.Fatalf("record decision: %v", err)
	}
	c.humanChangeRequests = store
	ledger := filepath.Join(t.TempDir(), hgithub.ReviewHoldReleasesFile)
	c.recordReviewHoldRelease = func(repo string, number int, release hgithub.ReviewHoldRelease) {
		if err := hgithub.RecordReviewHoldRelease(ledger, repo, number, release); err != nil {
			t.Fatalf("record release: %v", err)
		}
	}

	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
	if err != nil || reason != "" {
		t.Fatalf("reason = %q, err = %v; want the recorded approval to release the hold", reason, err)
	}

	releases, err := hgithub.LoadReviewHoldReleases(ledger)
	if err != nil {
		t.Fatalf("load releases: %v", err)
	}
	recorded, ok := hgithub.ReviewHoldReleaseFor(releases, "acme/widget", 7)
	if !ok {
		t.Fatalf("release ledger = %+v; want the decision release recorded for acme/widget#7", releases)
	}
	verdict := review.Aggregate{
		Repo: "acme/widget", Number: 7, HeadSHA: "sha7", Verdict: review.VerdictRequiresHuman, RequiresHuman: true, RecordedAt: reviewHoldVerdictAt,
		Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveSecurity: review.VerdictRequiresHuman, review.PerspectiveCorrectness: review.VerdictApprove},
	}
	holds := pipeline.ReviewHolds(pipeline.Inputs{
		PR:          hgithub.ReviewQueueEntry{Repo: "acme/widget", Number: 7, HeadSHA: "sha7"},
		Verdicts:    []review.Aggregate{verdict},
		HoldRelease: &recorded,
	})
	if len(holds) != 0 {
		t.Fatalf("pipeline holds = %+v; want none once the merge gate released the hold", holds)
	}
}
