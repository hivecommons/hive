package dashboard

import (
	"encoding/json"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25969: the two rows #25962 did not release. Each was
// returned at 072, its author pushed, the swarm reviewed the pushed head 5/5
// with changes requested, and the hive's rebase loop gave up 2/2. The stage
// record never re-entered on the pushed head, so `reasked` is not set.

// owedFixture is hivecommons/hive#25864 as the tracker served it.
func owedFixture() StageTrackerItem {
	const head = "22914a3e92fb66cab6f966fa12369d91dba6004f"
	return StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 25864, Head: head,
		Author: "zoe", AuthorKind: authorKindClanker, Stage: stagelabels.ReturnedToContributor.Number(), Reason: "label:needs-rebase",
		Rework:         &StageTrackerRework{State: reworkStatePushed, Actor: "zoe", Evidence: reworkEvidenceCommit, Head: head},
		Rebase:         &StageTrackerRebase{Attempt: 2, Max: 2, Exhausted: true, Text: "Rebase failed · 2/2 — needs a person"},
		CIActivity:     &StageTrackerActivity{Head: head, State: "unknown"},
		ReviewActivity: &StageTrackerActivity{Head: head, State: "changes_requested", PerspectivesDone: 5, PerspectivesTotal: 5}}
}

func TestRebaseInHandOnlyWhileTheLoopHasTheHead(t *testing.T) {
	for name, tc := range map[string]struct {
		rebase *StageTrackerRebase
		want   bool
	}{
		"no rebase record":  {nil, false},
		"attempt under way": {&StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true}, true},
		"last attempt out":  {&StageTrackerRebase{Attempt: 2, Max: 2, Delivered: true}, true},
		// hivecommons/hive#26488: counted, but no worker was handed it.
		"attempt queued":    {&StageTrackerRebase{Attempt: 1, Max: 2}, false},
		"loop gave up":      {&StageTrackerRebase{Attempt: 2, Max: 2, Exhausted: true}, false},
	} {
		if got := stageTrackerRebaseInHand(StageTrackerItem{Rebase: tc.rebase}); got != tc.want {
			t.Fatalf("%s: in hand = %v, want %v", name, got, tc.want)
		}
	}
}

func TestPushedHeadTheAuthorOwesDoesNotHoldTheLane(t *testing.T) {
	it := owedFixture()
	// Before owed_by is known (the takeover gate reads the row this early)
	// the unanswered push still holds, exactly as before.
	if !stageTrackerReworkHeld(it) {
		t.Fatal("a pushed head with owed_by not yet filled must hold the rework")
	}
	stageTrackerApplyReworkOwedBy(&it)
	if it.Rework.OwedBy != reworkOwedByAuthor {
		t.Fatalf("findings on the pushed head: owed_by = %q, want %q", it.Rework.OwedBy, reworkOwedByAuthor)
	}
	if it.Rework.Reasked {
		t.Fatal("the fixture's stage record never re-entered on the pushed head")
	}
	if stageTrackerReworkHeld(it) {
		t.Fatal("a pushed head the row says the author owes must not hold the rework")
	}
	if why := stageTrackerAuthorOwnedLaneHold(it); why != "" {
		t.Fatalf("the shared lane must offer it, got %q", why)
	}
	// The lane reads the row from the tracker payload.
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	var back StageTrackerItem
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if why := stageTrackerAuthorOwnedLaneHold(back); why != "" {
		t.Fatalf("the shared lane must offer the round-tripped row, got %q", why)
	}

	// The hive reviewer owes the re-review: held.
	pending := owedFixture()
	pending.Rebase = nil
	pending.Reason = "check-pending"
	pending.ReviewActivity = &StageTrackerActivity{Head: pending.Head, State: "unassigned"}
	stageTrackerApplyReworkOwedBy(&pending)
	if pending.Rework.OwedBy != reworkOwedByHiveReviewer {
		t.Fatalf("no findings on the pushed head: owed_by = %q, want %q", pending.Rework.OwedBy, reworkOwedByHiveReviewer)
	}
	if why := stageTrackerAuthorOwnedLaneHold(pending); why != stageTrackerAdoptHeldLane {
		t.Fatalf("a push awaiting the hive's re-review must be withheld, got %q", why)
	}

	// Checks running again on the author-owed head: in CI, not offerable.
	rerun := owedFixture()
	stageTrackerApplyReworkOwedBy(&rerun)
	rerun.CIActivity = &StageTrackerActivity{Head: rerun.Head, State: "running", ChecksPending: []string{"test"}}
	if why := stageTrackerAuthorOwnedLaneHold(rerun); why != stageTrackerAdoptHeldCI {
		t.Fatalf("an author-owed head with checks running must be held as in CI, got %q", why)
	}
}

func TestExhaustedRebaseHoldsNothing(t *testing.T) {
	// The loop still has the head: held, whoever owes the next move.
	rebasing := owedFixture()
	rebasing.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true}
	stageTrackerApplyReworkOwedBy(&rebasing)
	if !stageTrackerReworkHeld(rebasing) {
		t.Fatal("a pushed head the hive is rebasing must stay held")
	}
	reasked := owedFixture()
	reasked.Rework.Reasked = true
	reasked.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true}
	if !stageTrackerReworkHeld(reasked) {
		t.Fatal("a re-asked head the hive is rebasing must stay held")
	}
	// The loop gave up: the re-asked head is free at once.
	reasked.Rebase = &StageTrackerRebase{Attempt: 2, Max: 2, Exhausted: true}
	if stageTrackerReworkHeld(reasked) {
		t.Fatal("a re-asked head whose rebase loop gave up must not be held")
	}

	// A conflict is the hive's move only while the loop has the head.
	conflict := owedFixture()
	conflict.Reason = "conflicting"
	conflict.ReviewActivity = &StageTrackerActivity{Head: conflict.Head, State: "unassigned"}
	conflict.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true}
	stageTrackerApplyReworkOwedBy(&conflict)
	if conflict.Rework.OwedBy != reworkOwedByHiveReviewer {
		t.Fatalf("conflict the hive is rebasing: owed_by = %q, want %q", conflict.Rework.OwedBy, reworkOwedByHiveReviewer)
	}
	conflict.Rebase = &StageTrackerRebase{Attempt: 2, Max: 2, Exhausted: true}
	stageTrackerApplyReworkOwedBy(&conflict)
	if conflict.Rework.OwedBy != reworkOwedByAuthor {
		t.Fatalf("conflict whose rebase loop gave up: owed_by = %q, want %q", conflict.Rework.OwedBy, reworkOwedByAuthor)
	}
	if stageTrackerReworkHeld(conflict) {
		t.Fatal("a conflict whose rebase loop gave up must not hold the rework")
	}
	// Re-asked conflict: the hive's while rebasing, the author's once it gave up.
	conflict.Rework.Reasked = true
	conflict.Rebase = &StageTrackerRebase{Attempt: 1, Max: 2, Delivered: true}
	stageTrackerApplyReworkOwedBy(&conflict)
	if conflict.Rework.OwedBy != reworkOwedByHiveReviewer {
		t.Fatalf("re-asked conflict the hive is rebasing: owed_by = %q, want %q", conflict.Rework.OwedBy, reworkOwedByHiveReviewer)
	}
}
