package automerge

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stageEngineDebounce turns the debounce on for e, on the test clock.
// A zero window means off, as an unset governor.labels.stage.debounce does.
func stageEngineDebounce(e *Engine, clock *contributorLaneClock, window time.Duration) {
	e.stageEngine = &stageengine.Options{
		Now:                clock.now,
		StageLabelDebounce: func() time.Duration { return window },
	}
}

// A held stage move must not turn the owner-lane guard off. The self lane
// owns the PR's stage (070); the queued sweep's only other lane reports a
// red head (072), which is lower precedence. The move the self lane makes
// next (050) is held by the debounce, and the owner recorded on that pass
// must still be the record's stage, so the next pass's stageOwnerHolds
// keeps the owning lane's stage rather than handing the PR to the lower
// lane for the whole window (hivecommons/hive#22942).
func TestDebouncedStageMoveKeepsTheOwningLaneGuard(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, &fakeNudgeSink{}, StageLabelPolicy{Enabled: true})
	window := time.Duration(0)
	e.stageEngine = &stageengine.Options{
		Now:                clock.now,
		StageLabelDebounce: func() time.Duration { return window },
	}
	key := stageKey("acme", "widget", 7)
	labels := []string{stagelabels.ReviewPending.Label(), stagelabels.RoleTrusted.Label(), "author/clanker"}

	pass := func(lane, reason string, labels []string) []string {
		t.Helper()
		api.reset()
		e.recordStage(lane, "acme/widget", "acme", "widget", nudgePR(7, "aaa", labels...), reason, false, nil)
		e.noteStageRole("acme", "widget", 7, stagelabels.RoleTrusted)
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
		return stageLabelsAfter(labels, api)
	}

	// The self lane's tick pass sets 070 on this head and owns it (the
	// debounce is still off, so this is an ordinary write).
	labels = pass(stageLaneSelf, "check-failing:Canary", labels)
	if got := stageLabelOf(labels); got != stagelabels.Fixing.Label() {
		t.Fatalf("tick pass wrote %s, want 070", got)
	}
	owner, ok := e.stageTrackerOrShared().owner(key)
	if !ok || owner.Stage != stagelabels.Fixing || owner.Lane != stageLaneSelf {
		t.Fatalf("owner = %+v, want the self lane at 070", owner)
	}

	// Move the self lane's opinion to 050 once the reversal flap guard
	// (15m on the same head and evidence) is past. The debounce is on, so
	// the move is held. The record moves at once, and the owner the pass
	// records must be that record (050), not the zero stage of the held
	// Outcome: stageOwnerHolds compares against it, and the zero stage
	// would let a lower lane take the stage for the whole hold.
	clock.at = clock.at.Add(16 * time.Minute)
	window = 10 * time.Minute
	labels = pass(stageLaneSelf, "check-pending", labels)
	if got := stageLabelOf(labels); got != stagelabels.Fixing.Label() {
		t.Fatalf("held pass moved the label to %s, want it held at 070", got)
	}
	if rec, _ := e.stageStoreOrShared().Get(key); rec.Stage != stagelabels.ReviewPending {
		t.Fatalf("record = %s, want it moved to 050 at once", rec.Stage)
	}
	if owner, _ := e.stageTrackerOrShared().owner(key); owner.Stage != stagelabels.ReviewPending {
		t.Fatalf("owner after the held pass = %+v, want the record's 050", owner)
	}

	// The self lane is absent inside the grace (the queued sweep). A lower
	// lane's 072 for the same head waits: the guard is intact.
	clock.at = clock.at.Add(time.Minute)
	labels = pass(stageLaneContributor, "required-check-failing:Canary", labels)
	if got := stageLabelOf(labels); got != stagelabels.Fixing.Label() {
		t.Fatalf("owner guard lost during the hold: label %s, want 070", got)
	}
	if api.writes() != 0 {
		t.Fatalf("held pass wrote labels: added=%v removed=%v", api.added, api.removed)
	}

	// Past the window the self lane's held 050 move is written.
	clock.at = clock.at.Add(11 * time.Minute)
	labels = pass(stageLaneSelf, "check-pending", labels)
	if got := stageLabelOf(labels); got != stagelabels.ReviewPending.Label() {
		t.Fatalf("past the window: label %s, want 050", got)
	}
}

// The merge-commit note promises `merge-method/merge`; it is posted on
// the pass that writes that label. A pass that elects the merge commit
// while its stage move is held still writes the non-stage labels, so the
// note lands with them rather than waiting for the stage move
// (hivecommons/hive#22942).
func TestDebouncedStageMovePostsMergeCommitNoteOnlyWithTheWrite(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	api.commitDetails = map[int][]stageCommitFixture{7: mixedAuthorshipCommits}
	clock := &contributorLaneClock{at: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, &fakeNudgeSink{}, StageLabelPolicy{
		Enabled:     true,
		DCORequired: func(string) (bool, bool) { return true, true },
	})
	stageEngineDebounce(e, clock, 10*time.Minute)
	key := stageKey("acme", "widget", 7)
	e.stageStoreOrShared().Observe(key, stagelabels.ReviewPending, "seeded")

	pass := func(reason string, role stagelabels.Role, labels []string) []string {
		t.Helper()
		api.reset()
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", nudgePR(7, "aaa", labels...), reason, false, nil)
		e.noteStageRole("acme", "widget", 7, role)
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
		return stageLabelsAfter(labels, api)
	}

	// A trusted role makes the mixed head elect a merge commit, and the
	// same pass derives 072 from the red check: the move is held while
	// `merge-method/merge` and the DCO label are written. The note follows
	// the label in this pass, so a later observed label cannot swallow it.
	labels := []string{stagelabels.ReviewPending.Label(), "role/trusted", "author/clanker"}
	labels = pass("required-check-failing:Canary", stagelabels.RoleTrusted, labels)
	if !containsLabel(labels, stagelabels.MergeCommitLabel) || !containsLabel(labels, stagelabels.DCOLabel) {
		t.Fatalf("non-stage labels not written on the held pass: %v", labels)
	}
	if got := stageLabelOf(labels); got != stagelabels.ReviewPending.Label() {
		t.Fatalf("held pass moved the stage label to %s, want 050", got)
	}
	if notes := mergeCommitComments(api); len(notes) != 1 {
		t.Fatalf("merge-commit note = %v, want one with the label write", notes)
	}
	if rec, _ := e.stageStoreOrShared().Get(key); !rec.MergeCommitNoted("aaa") {
		t.Fatal("the held pass wrote the label without marking its note")
	}

	// Past the window the held 072 move lands. The lane's next observation
	// carries the label written on the held pass; the note is not posted
	// again and is not swallowed by HasMergeCommitLabel.
	clock.at = clock.at.Add(11 * time.Minute)
	labels = pass("required-check-failing:Canary", stagelabels.RoleTrusted, labels)
	if got := stageLabelOf(labels); got != stagelabels.ReturnedToContributor.Label() {
		t.Fatalf("past the window: label %s, want 072", got)
	}
	if notes := mergeCommitComments(api); len(notes) != 0 {
		t.Fatalf("merge-commit note posted again after the stage move: %v", notes)
	}
}

// The 071/085 notes are retired when the PR actually leaves those stages,
// not on a pass that still wears the old stage label while the move is
// held (projectbluefin/server#653, hivecommons/hive#22942).
func TestDebouncedStageMoveDoesNotRetireLeftStageNotes(t *testing.T) {
	h, done := newLeftNotesHarness(t, true)
	defer done()
	window := time.Duration(0)
	h.e.stageEngine = &stageengine.Options{
		Now:                h.clock.now,
		StageLabelDebounce: func() time.Duration { return window },
	}
	h.at071()
	h.at085(stagelabels.NeedsAuthor.Label(), "sha")

	// The trusted merger's approval takes the record to 090, but the move
	// is held: the 085 comment still matches the label and stays live.
	window = 10 * time.Minute
	h.at090(stagelabels.NeedsDecision.Label())
	if rec := h.record(); rec.Stage != stagelabels.ReadyForHumanMerge {
		t.Fatalf("record = %s, want the store at 090", rec.Stage)
	}
	if h.record().DecisionCommentRetired || h.decisionEdits(true) != 0 {
		t.Fatalf("held pass retired the 085 note: record=%+v edits=%v", h.record(), h.api.commentEdits)
	}

	// Once the move is written, the note is retired exactly as before.
	h.clock.at = h.clock.at.Add(11 * time.Minute)
	h.sweep(stagePR(9, "role/untrusted", "author/human", stagelabels.NeedsDecision.Label()), contributorLaneReasonAuthorAssociation, stagelabels.RoleUntrusted, true)
	if !h.record().DecisionCommentRetired {
		t.Fatalf("the written move did not retire the 085 note: %+v", h.record())
	}
	if n := h.decisionEdits(true); n != 1 {
		t.Fatalf("085 comments marked superseded = %d, want 1 (edits %q)", n, h.api.commentEdits)
	}
}
