package automerge

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The reviewer's changes-requested verdict is one nudge class whichever
// stage pass names it (hivecommons/hive#24357): on #24341 the reason
// alternated between `reviewer-verdict:changes_requested` and
// `contributor-lane:changes-requested` on one unchanged head, and every
// flip was a fresh first nudge that queued the fix again for a relay that
// had already given up on it.
func TestNudgeDueChangesRequestedSpellingsAreOneClass(t *testing.T) {
	now := time.Date(2026, 12, 16, 11, 43, 0, 0, time.UTC)
	spellings := []string{stagelabels.LaneReasonChangesRequested, contributorLaneReasonChangesRequested}
	for i, first := range spellings {
		other := spellings[1-i]
		rec := stagelabels.Record{NudgeHead: "29da37fe", NudgeReason: stagelabels.NudgeReasonSlug(first), NudgeReasonCount: 1, NudgeReasonAt: now.Add(-4 * time.Minute)}
		if n, ok := nudgeDue(rec, "29da37fe", other, 72*time.Hour, now); ok {
			t.Errorf("nudged for %q, then %q on the same head inside the repeat interval: nudgeDue = (%d, true), want not due", first, other, n)
		}
		if n, ok := nudgeDue(rec, "29da37fe", other, 72*time.Hour, now.Add(73*time.Hour)); !ok || n != 2 {
			t.Errorf("%q then %q after the repeat interval: nudgeDue = (%d, %v), want the repeat reminder (2, true)", first, other, n, ok)
		}
		if n, ok := nudgeDue(rec, "b0b0b0b0", other, 72*time.Hour, now); !ok || n != 0 {
			t.Errorf("%q then %q on a new head: nudgeDue = (%d, %v), want an uncounted rewrite (0, true)", first, other, n, ok)
		}
	}
	// A person's Request changes review is a different ask: still its own class.
	rec := stagelabels.Record{NudgeHead: "29da37fe", NudgeReason: stagelabels.NudgeReasonChangesRequested, NudgeReasonCount: 1, NudgeReasonAt: now}
	if n, ok := nudgeDue(rec, "29da37fe", autoMergeReasonHumanChangesRequested, 72*time.Hour, now); !ok || n != 1 {
		t.Errorf("human changes requested after the reviewer verdict: nudgeDue = (%d, %v), want a new class (1, true)", n, ok)
	}
}

// After the relay gives up on the fix, a stage pass that only alternates
// between the two changes-requested spellings does not queue the PR again
// (hivecommons/hive#24357).
func TestContributorNudgeChangesRequestedFlapDoesNotRequeue(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	api.statefulComments = true
	clock := &contributorLaneClock{at: time.Date(2026, 12, 16, 8, 21, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "boundary", Online: true, RelayFailed: true, RelayError: "agent stopped on an API failure a retry cannot clear"}}
	policy := StageLabelPolicy{Enabled: true, ContributorNudge: true, RenudgeInterval: 72 * time.Hour}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, policy)
	observe := func(reason string, labels ...string) {
		t.Helper()
		api.reset()
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", nudgePR(7, "29da37fe", labels...), reason, false, nil)
		e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
		// Both passes resolved the reviewer's changes_requested verdict on
		// this head; without it the stage pass does not stage the
		// reviewer-verdict spelling at all.
		e.noteStageVerdict("acme", "widget", 7, ContributorLaneVerdict{Configured: true, Verdict: "changes_requested"})
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	observe(stagelabels.LaneReasonChangesRequested)
	if len(sink.nudges) != 1 {
		t.Fatalf("first nudge: sink=%d, want one dispatch", len(sink.nudges))
	}
	in072 := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	for i := range 6 {
		reason := contributorLaneReasonChangesRequested
		if i%2 == 1 {
			reason = stagelabels.LaneReasonChangesRequested
		}
		clock.advance(4 * time.Minute)
		observe(reason, in072...)
		if len(sink.nudges) != 1 {
			t.Fatalf("flap %d to %q on the same head: sink=%d, want no re-dispatch", i, reason, len(sink.nudges))
		}
	}
	rec, _ := e.stageStore.Get(stageKey("acme", "widget", 7))
	if rec.NudgeReason != stagelabels.NudgeReasonChangesRequested || rec.NudgeReasonCount != 1 {
		t.Fatalf("ledger after the flap: %+v", rec)
	}
}
