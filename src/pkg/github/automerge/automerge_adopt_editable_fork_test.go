package automerge

import (
	"testing"
	"time"
)

// hivecommons/hive#24311: the adopt engine refused every fork head at the
// supersede step, so an editable fork the hive could not push in place (a
// conflict needs a base sync the App's REST token cannot do) could never be
// taken over, however explicitly a maintainer asked. An operator's adopt (the
// adoption/supersede request or the forced Adopt now) now supersedes an
// editable fork into a hive copy; the automatic clock still refuses, and a
// fork without maintainer edits still refuses for every trigger.
func TestOperatorAdoptSupersedesEditableFork(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "spawn", Online: false}, adoptPolicy())
	defer done()
	h.adopt.allowMaintainerEdits(7, true)
	key := stageKey("acme", "widget", 7)
	labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	store := h.e.stageStoreOrShared()
	h.observe(forkPR(7, "aaa"), "check-failing:unit")
	store.NoteAdoptionForced(key, "clubanderson", h.clock.now())
	h.api.reset()
	h.clock.advance(time.Second)
	h.observe(forkPR(7, "aaa", append(labels, "adoption/supersede")...), "check-failing:unit")

	if len(h.adopt.pulls) != 1 {
		t.Fatalf("operator Adopt did not supersede the editable fork: pulls=%v added=%v", h.adopt.pulls, h.api.added)
	}
	if got := h.adopt.refs["refs/heads/hive/adopt-7"]; got != "aaa" {
		t.Fatalf("adopt branch sha=%q (the author's commits must be carried unchanged)", got)
	}
	rec, _ := store.Get(key)
	if rec.AdoptedHead != "aaa" || rec.AdoptReason != AdoptReasonOperatorForced || rec.ForkRehomeRefused("aaa") {
		t.Fatalf("record after the operator's fork adopt: %+v", rec)
	}
}

func TestOperatorAdoptRefusesLockedFork(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "spawn", Online: false}, adoptPolicy())
	defer done()
	h.adopt.allowMaintainerEdits(7, false)
	key := stageKey("acme", "widget", 7)
	labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	store := h.e.stageStoreOrShared()
	h.observe(forkPR(7, "aaa"), "check-failing:unit")
	store.NoteAdoptionForced(key, "clubanderson", h.clock.now())
	h.api.reset()
	h.clock.advance(time.Second)
	h.observe(forkPR(7, "aaa", append(labels, "adoption/supersede")...), "check-failing:unit")

	if len(h.adopt.pulls) != 0 || len(h.adopt.refs) != 0 {
		t.Fatalf("a fork without maintainer edits was re-homed: pulls=%v refs=%v", h.adopt.pulls, h.adopt.refs)
	}
	if rec, _ := store.Get(key); !rec.ForkRehomeRefused("aaa") {
		t.Fatalf("a locked fork must stay refused, record %+v", rec)
	}
}

// The policy gate stays: the maintainer-policy release still wins for a fork,
// and the automatic clock is not an operator request.
func TestAutomaticAdoptNeverRehomesAFork(t *testing.T) {
	if operatorAdoptRequest(AdoptReasonOffline) || operatorAdoptRequest(AdoptReasonGrace) || operatorAdoptRequest(AdoptReasonUnregistered) {
		t.Fatal("an automatic adoption reason must not count as an operator request")
	}
	if !operatorAdoptRequest(AdoptReasonOperator) || !operatorAdoptRequest(AdoptReasonOperatorForced) || !operatorAdoptRequest(AdoptReasonPersonTimer) {
		t.Fatal("an operator request must permit the editable-fork takeover")
	}
}

// Re-homing an editable fork is still publishing the head upstream, so the
// workflow-path fence holds exactly as for a base-repo head: the operator's
// adopt is refused as one recorded attempt and nothing is pushed or opened.
func TestOperatorAdoptEditableForkDefersToWorkflowFence(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{}, adoptPolicy())
	defer done()
	h.adopt.allowMaintainerEdits(7, true)
	h.adopt.prFiles = []map[string]any{{"filename": ".github/workflows/ci.yml", "status": "modified"}}
	h.observe(forkPR(7, "aaa"), "check-failing:unit")
	key := stageKey("acme", "widget", 7)
	labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	store := h.e.stageStoreOrShared()
	store.NoteAdoptionForced(key, "clubanderson", h.clock.now())
	h.api.reset()
	h.clock.advance(time.Second)
	h.observe(forkPR(7, "aaa", append(labels, "adoption/supersede")...), "check-failing:unit")
	if h.adopt.refAttempts != 0 || len(h.adopt.refs) != 0 || len(h.adopt.pulls) != 0 {
		t.Fatalf("workflow-path fork head published: attempts=%d refs=%v pulls=%v", h.adopt.refAttempts, h.adopt.refs, h.adopt.pulls)
	}
	if c := workflowRefusedComments(h.api); len(c) != 1 {
		t.Fatalf("refusal notes = %d, want one: %v", len(c), h.api.comments)
	}
	if rec, _ := store.Get(key); rec.AdoptedBy != 0 || rec.AdoptEscalatedReason != adoptionWorkflowRefusedReason {
		t.Fatalf("workflow fence not recorded for the editable fork: %+v", rec)
	}
}
