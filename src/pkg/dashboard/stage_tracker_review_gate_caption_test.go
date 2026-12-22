package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The live rows: hivecommons/hotshot#418, #419, #421 and #423 as
// GET /api/stage-tracker served them at 12:57 UTC on 2026-12-22. The Review
// track read "Review approved" (verified-review-bundle, 5/5) while the
// caption, built from the stage record the merge lane last wrote at 12:50,
// still waited for a verdict and a free reviewer on the same head.
func hotshotGateRow(number int, head, reason, wait string) *StageTrackerItem {
	return &StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hotshot", Number: number, Head: head, Stage: trackerNumberReviewPending,
		Reason: reason, Actor: "review swarm",
		Caption:    "Review swarm requested; waiting for a verdict on the current head — " + wait,
		StageActor: &StageTrackerActor{Kind: StageActorHive, Why: "review swarm — waiting for a verdict on the current head"},
		ReviewActivity: &StageTrackerActivity{Head: head, State: "approved", Caption: "Review approved",
			Source: "verified-review-bundle", PerspectivesDone: 5, PerspectivesTotal: 5},
	}
}

func TestStageTrackerApplyReviewGateCaptionHotshotRows(t *testing.T) {
	rows := []*StageTrackerItem{
		hotshotGateRow(418, "bec4efb686ada42c4a2b98cadcdeb6dfd2ae88a6", "review-gate:awaiting-review-approval",
			"review gate: awaiting review approval — waiting for a free reviewer for 6 cycles since 07:02 UTC; promoted ahead of the queue"),
		hotshotGateRow(419, "906180614d5ca8fa10698e06f5d6f63e802b8788", "review-gate:awaiting-review-approval",
			"review gate: awaiting review approval — waiting for a free reviewer for 3 cycles since 08:05 UTC; promoted ahead of the queue"),
		hotshotGateRow(421, "66b2412aa3ad42b54c5c1e3653fd2266afc5c858", "review-gate:no-review-bundle",
			"review gate: no review bundle — waiting for a free reviewer for 7 cycles since 06:51 UTC; promoted ahead of the queue"),
		hotshotGateRow(423, "e75cf3d7bb52492e92b43fbb5c64f9e05a251118", " review-gate:no-review-bundle ",
			"review gate: no review bundle — waiting for a free reviewer for 7 cycles since 06:51 UTC; promoted ahead of the queue"),
	}
	const want = "Approved 5/5 · the merge lane held this head before the verdict was recorded and re-reads it on its next pass"
	for _, it := range rows {
		stageTrackerApplyReviewGateCaption(it)
		if it.Caption != want {
			t.Errorf("#%d caption = %q, want %q", it.Number, it.Caption, want)
		}
		for _, stale := range []string{"waiting for a verdict", "free reviewer", "no review bundle", "awaiting review approval"} {
			if strings.Contains(it.Caption, stale) {
				t.Errorf("#%d: an approved head still reads %q: %q", it.Number, stale, it.Caption)
			}
		}
		if it.Actor != "automerge lane" {
			t.Errorf("#%d actor = %q, want the automerge lane", it.Number, it.Actor)
		}
		if it.StageActor.Why != "approved — "+stageTrackerReviewGateReread {
			t.Errorf("#%d why = %q", it.Number, it.StageActor.Why)
		}
	}
}

func TestStageTrackerApplyReviewGateCaptionLeavesOtherRows(t *testing.T) {
	const head = "66b2412aa3ad42b54c5c1e3653fd2266afc5c858"
	row := func(edit func(*StageTrackerItem)) *StageTrackerItem {
		it := hotshotGateRow(421, head, "review-gate:no-review-bundle", "review gate: no review bundle")
		edit(it)
		return it
	}
	cases := []struct {
		name string
		it   *StageTrackerItem
	}{
		// The states the row was in for the six hours before the verdict.
		{"review still unassigned", row(func(it *StageTrackerItem) { it.ReviewActivity.State = "unassigned" })},
		{"review in progress", row(func(it *StageTrackerItem) { it.ReviewActivity.State = "reviewing" })},
		{"verdicts in, aggregating", row(func(it *StageTrackerItem) { it.ReviewActivity.State = "adjudicating" })},
		{"aggregate approves, evidence not verified", row(func(it *StageTrackerItem) { it.ReviewActivity.State = reviewStateUnverified })},
		{"no review track", row(func(it *StageTrackerItem) { it.ReviewActivity = nil })},
		{"approval on an earlier head", row(func(it *StageTrackerItem) { it.ReviewActivity.Head = "1111111111111111111111111111111111111111" })},
		{"a settled change request is the author's", row(func(it *StageTrackerItem) { it.Reason = "review-gate:changes-requested:style" })},
		{"dispatch disabled is an operator's", row(func(it *StageTrackerItem) { it.Reason = "review-gate:review-dispatch-disabled" })},
		{"another 050 reason", row(func(it *StageTrackerItem) { it.Reason = "required-check-pending:Linux capture tests" })},
		{"the outcome without the gate prefix", row(func(it *StageTrackerItem) { it.Reason = "no-review-bundle" })},
		{"060 keeps merge-admission words", row(func(it *StageTrackerItem) { it.Stage = trackerNumberReviewed })},
		{"an issue", row(func(it *StageTrackerItem) { it.Kind = "issue" })},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caption, actor, why := tc.it.Caption, tc.it.Actor, tc.it.StageActor.Why
			stageTrackerApplyReviewGateCaption(tc.it)
			if tc.it.Caption != caption || tc.it.Actor != actor || tc.it.StageActor.Why != why {
				t.Fatalf("row changed: caption %q actor %q why %q", tc.it.Caption, tc.it.Actor, tc.it.StageActor.Why)
			}
		})
	}
	stageTrackerApplyReviewGateCaption(nil)
}

func TestStageTrackerApplyReviewGateCaptionWithoutACountOrAHiveActor(t *testing.T) {
	it := hotshotGateRow(421, "66b2412aa3ad42b54c5c1e3653fd2266afc5c858", "review-gate:no-review-bundle", "review gate: no review bundle")
	it.ReviewActivity.PerspectivesDone, it.ReviewActivity.PerspectivesTotal = 0, 0
	it.StageActor = &StageTrackerActor{Kind: StageActorHuman, Why: "a person's"}
	stageTrackerApplyReviewGateCaption(it)
	if it.Caption != "Approved · "+stageTrackerReviewGateReread {
		t.Fatalf("caption = %q", it.Caption)
	}
	if it.StageActor.Why != "a person's" {
		t.Fatalf("a person's next move was rewritten: %q", it.StageActor.Why)
	}
	it.StageActor = nil
	stageTrackerApplyReviewGateCaption(it)
	if it.Caption != "Approved · "+stageTrackerReviewGateReread {
		t.Fatalf("caption without a stage actor = %q", it.Caption)
	}
}

// The whole payload, not the helper: a 050 PR whose stage record still holds
// the merge lane's review-gate:no-review-bundle while review-verdicts.json
// approves the same head is served with the approved caption, and falls back
// to the stage's words when the approval is for another head.
func TestStageTrackerPayloadApprovedHeadDoesNotWaitForAVerdict(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 57, 0, 0, time.UTC)
	const (
		number   = 103
		head     = "66b2412aa3ad42b54c5c1e3653fd2266afc5c858"
		previous = "614794eb6d87db9b9375b98bbbce8a3072df2a08"
	)
	s, store := stageTrackerFixture(t, now)
	isolateReviewLedger(t)
	setTrackerPRHead(t, s, number, head)
	store.Observe(stagelabels.Key("acme/console", number), stagelabels.ReviewPending, "review-gate:no-review-bundle")

	caption := func() (string, string) {
		t.Helper()
		s.invalidateStageTrackerCache()
		body, _, _, _ := s.stageTrackerPayload(s.status, now)
		var resp StageTrackerResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode tracker: %v", err)
		}
		for _, it := range resp.Items {
			if it.Kind == "pr" && it.Number == number {
				if it.Reason != "review-gate:no-review-bundle" || it.ReviewActivity == nil {
					t.Fatalf("row reason %q, review %+v", it.Reason, it.ReviewActivity)
				}
				return it.Caption, it.ReviewActivity.State
			}
		}
		t.Fatalf("pr #%d missing from the tracker", number)
		return "", ""
	}

	// Before any verdict the row waits on the swarm, as it should.
	if got, state := caption(); state == "approved" || !strings.Contains(got, "waiting for a verdict on the current head") {
		t.Fatalf("unreviewed head: state %q caption %q", state, got)
	}

	perspectives := map[review.Perspective]review.Verdict{}
	for _, p := range review.DefaultPerspectives {
		perspectives[p] = review.VerdictApprove
	}
	write := func(aggHead string) {
		t.Helper()
		if err := review.WriteArtifact("", review.Artifact{Items: []review.Aggregate{{
			Repo: "acme/console", Number: number, HeadSHA: aggHead, Verdict: review.VerdictApprove, MergeEligible: true,
			RecordedAt: now.Add(-time.Minute), Perspectives: perspectives,
			Delta: &review.DeltaReviewInfo{PreviousHead: previous, Trivial: true, Note: "identical tree"},
		}}}); err != nil {
			t.Fatal(err)
		}
	}
	write(head)
	got, state := caption()
	if state != "approved" {
		t.Fatalf("review state = %q, want approved", state)
	}
	if !strings.HasSuffix(got, stageTrackerReviewGateReread) || strings.Contains(got, "waiting for a verdict") || strings.Contains(got, "no review bundle") {
		t.Fatalf("approved head caption = %q", got)
	}

	// The approval is for the previous head: this one is still unreviewed.
	write(previous)
	if got, state := caption(); state == "approved" || strings.Contains(got, stageTrackerReviewGateReread) {
		t.Fatalf("approval on another head: state %q caption %q", state, got)
	}
}
