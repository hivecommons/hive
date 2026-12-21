package automerge

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25848: nine open pull requests sat with no stage at all
// and so in no board column. The hive's own merge/supersede wave opened three
// of them (hive/adopt-* branches, #25848 #25850 #25851) and every lane that
// looked at them recorded only a handoff reason — the trusted-author lane's
// "app-authored" and the contributor lane's "app-authored" — which resolve to
// RankNone. ApplyStageLabels skipped a RankNone item outright, so nothing
// placed it: it waited for a pass in which some lane happened to form an
// opinion, which for a hive-authored PR only the self-authored lane ever
// does and only on the other driver's schedule.
//
// The pass already holds every fact it needs to place such an item: it is a
// PR, it is open, it wears no stage label, nothing in the store remembers it
// and nothing holds it. It must reach the ladder's entry rung on the first
// pass that sees it.

// stagePassEngine is the fake-API engine the stage-pass tests drive.
type stagePassEngine struct {
	e     *Engine
	api   *stageAPI
	clock *contributorLaneClock
}

func newStagePassEngine(t *testing.T, policy StageLabelPolicy) *stagePassEngine {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	t.Cleanup(closeAPI)
	clock := &contributorLaneClock{at: time.Date(2026, 12, 21, 17, 54, 21, 0, time.UTC)}
	return &stagePassEngine{
		e:     newNudgeEngine(t, apiURLOf(t, api), clock, &fakeNudgeSink{}, policy),
		api:   api,
		clock: clock,
	}
}

// pass records one observation per lane for pr and runs the stage pass once.
func (s *stagePassEngine) pass(t *testing.T, number int, head string, lanes map[string]string, labels ...string) ([]string, StageLabelResult) {
	t.Helper()
	s.api.reset()
	for lane, reason := range lanes {
		s.e.recordStage(lane, "acme/widget", "acme", "widget", nudgePR(number, head, labels...), reason, false, nil)
	}
	result, err := s.e.ApplyStageLabels(context.Background())
	if err != nil {
		t.Fatalf("stage pass: %v", err)
	}
	return stageLabelsAfter(labels, s.api), result
}

// handoffLanes are the two reasons the governor's sweep records for a PR the
// hive authored: every lane that sees it hands it off, so no lane has an
// opinion (resolveStage → RankNone).
func handoffLanes() map[string]string {
	return map[string]string{
		stageLaneTrusted:     trustedAuthorReasonAppAuthored,
		stageLaneContributor: contributorLaneReasonAppAuthored,
	}
}

// (a) A PR no lane has an opinion about is placed on the entry rung (050
// review pending) by the first pass that sees it, rather than being left at
// stage 0 for a later pass.
func TestUnstagedPRPlacedOnEntryRungByFirstPass(t *testing.T) {
	s := newStagePassEngine(t, StageLabelPolicy{Enabled: true})

	labels, result := s.pass(t, 7, "aaa", handoffLanes())
	if got := stageLabelOf(labels); got != stagelabels.ReviewPending.Label() {
		t.Fatalf("first pass wrote %q, want %q (stage 0 is not a stage); pass=%+v", got, stagelabels.ReviewPending.Label(), result)
	}
	if result.Writes == 0 {
		t.Fatal("pass reported no writes, so the board still has no column for the PR")
	}
	rec, ok := s.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if !ok || rec.Stage != stagelabels.ReviewPending {
		t.Fatalf("store record = %+v (ok=%v), want 050 recorded", rec, ok)
	}
	if want := stagelabels.ReviewPending.Number(); want == 0 {
		t.Fatalf("entry rung %d is the stage-less value", want)
	}
}

// (c) A PR that is already staged is never re-staged or churned: the rung
// is for the never-staged item only, so a lane that hands a staged PR off
// this pass leaves it where it is and writes nothing.
func TestStagedPRNotReStagedByEntryRung(t *testing.T) {
	s := newStagePassEngine(t, StageLabelPolicy{Enabled: true})
	staged := []string{stagelabels.Fixing.Label(), stagelabels.RoleUntrusted.Label()}

	labels, result := s.pass(t, 7, "aaa", handoffLanes(), staged...)
	if got := stageLabelOf(labels); got != stagelabels.Fixing.Label() {
		t.Fatalf("staged PR moved to %q, want it left at 070", got)
	}
	if result.Writes != 0 || s.api.writes() != 0 {
		t.Fatalf("a staged PR was written to again: writes=%d api.added=%v api.removed=%v", result.Writes, s.api.added, s.api.removed)
	}
}

// (c) A PR the store already remembers is staged even when this pass lost its
// lane opinions: the record is the pass's own memory and re-deriving from a
// pass that saw nothing must not re-place the PR on the entry rung.
func TestRememberedPRNotForcedBackToEntryRung(t *testing.T) {
	s := newStagePassEngine(t, StageLabelPolicy{Enabled: true})
	key := stageKey("acme", "widget", 7)
	s.e.stageStoreOrShared().Observe(key, stagelabels.ReadyForHumanMerge, "test: recorded before this pass")

	labels, _ := s.pass(t, 7, "aaa", handoffLanes())
	if got := stageLabelOf(labels); got != "" {
		t.Fatalf("remembered PR was written to: %q, want no stage write", got)
	}
	rec, ok := s.e.stageStoreOrShared().Get(key)
	if !ok || rec.Stage != stagelabels.ReadyForHumanMerge {
		t.Fatalf("record = %+v (ok=%v), want the 090 it already had", rec, ok)
	}
}

// (b) A deliberately held PR is not forced into a stage: the hold is why it
// is not staged, and the board narrates the hold rather than the stage pass.
func TestHeldPRNotPlacedByEntryRung(t *testing.T) {
	s := newStagePassEngine(t, StageLabelPolicy{Enabled: true})

	labels, held := s.pass(t, 7, "aaa", handoffLanes(), "hold")
	if got := stageLabelOf(labels); got != "" {
		t.Fatalf("held PR was forced into %q", got)
	}
	if _, ok := s.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7)); ok {
		t.Fatal("held PR got a store record, so the board would read it as placed")
	}
	// The refused item must count as skipped exactly once more than the
	// same pass without the hold (which places the PR): the Skipped
	// counter is the pass's record of "seen, deliberately not placed", and
	// a mutation of the increment survived the suite (#17349) because no
	// test read it. The held and plain passes see the same observations
	// otherwise, so the difference isolates this one item.
	_, plain := s.pass(t, 7, "aaa", handoffLanes())
	if held.Skipped != plain.Skipped+1 {
		t.Fatalf("held pass skipped %d, plain pass skipped %d; the refused item must count once", held.Skipped, plain.Skipped)
	}
}

// The predicate itself: what the entry rung refuses and what it accepts.
func TestStageEntryRungEligibility(t *testing.T) {
	store := stagelabels.NewStore(t.TempDir()+"/stage.json", func() time.Time { return time.Now() })
	key := stageKey("acme", "widget", 7)
	open := stageObservation{Owner: "acme", Repo: "widget", Number: 7, HeadSHA: "aaa", Lane: stageLaneContributor}

	if !stageEntryRungEligible(open, store, key) {
		t.Fatal("an open, unstaged, unheld PR must be eligible for the entry rung")
	}
	if stageEntryRungEligible(stageObservation{Owner: "acme", Repo: "widget", Number: 7, Merged: true}, store, key) {
		t.Fatal("a merged PR was eligible for the rung")
	}
	if stageEntryRungEligible(stageObservation{Owner: "acme", Repo: "widget", Number: 7, Labels: []string{"hold"}}, store, key) {
		t.Fatal("a held PR was eligible for the rung")
	}
	if stageEntryRungEligible(stageObservation{Owner: "acme", Repo: "widget", Number: 7, Labels: []string{stagelabels.Claimed.Label()}}, store, key) {
		t.Fatal("an already-labelled PR was eligible for the rung")
	}
	store.Observe(key, stagelabels.ReviewPending, "test")
	if stageEntryRungEligible(open, store, key) {
		t.Fatal("a remembered PR was eligible for the rung again")
	}
}
