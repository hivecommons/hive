package stagelabels

import (
	"testing"
	"time"
)

// hivecommons/hive#29180: a push that leaves the conflict keeps its clock, so
// the hive's copy after hub.pr_copy_after waits from when the conflict began,
// not from the latest push. A conflict back within ConflictReturnWithin goes on
// from that same beginning.
func TestNoteConflictKeepsItsClockAcrossPushes(t *testing.T) {
	s, t0 := NewStore("", nil), time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	if at := s.NoteConflict("o/r#1", true, t0); !at.IsZero() {
		t.Fatal("a conflict was noted without a record")
	}
	s.Observe("o/r#1", ReturnedToContributor, LaneReasonConflicting)
	if at := s.NoteConflict("o/r#1", true, t0); !at.Equal(t0) {
		t.Fatalf("the conflict began at %s, want %s", at, t0)
	}
	if at := s.NoteConflict("o/r#1", true, t0.Add(20*time.Minute)); !at.Equal(t0) {
		t.Fatalf("a push that left the conflict moved its beginning to %s", at)
	}
	solved := t0.Add(40 * time.Minute)
	if at := s.NoteConflict("o/r#1", false, solved); !at.IsZero() {
		t.Fatalf("a solved conflict still began at %s", at)
	}
	rec, _ := s.Get("o/r#1")
	if !rec.ConflictingSince().IsZero() || rec.Conflict.Cleared.IsZero() {
		t.Fatal("a solved conflict must read as not conflicting and keep when it was cleared")
	}
	// Still solved on a later sweep: the cleared clock is kept for the day.
	if at := s.NoteConflict("o/r#1", false, solved.Add(time.Hour)); !at.IsZero() {
		t.Fatalf("a sweep of a solved conflict began at %s", at)
	}
	// A conflict back within the day goes on from when it first began.
	if at := s.NoteConflict("o/r#1", true, solved.Add(2*time.Hour)); !at.Equal(t0) {
		t.Fatalf("a conflict back within the day began at %s, want %s", at, t0)
	}
	if rec, _ = s.Get("o/r#1"); !rec.ConflictingSince().Equal(t0) || !rec.Conflict.Cleared.IsZero() {
		t.Fatal("a conflict back within the day must go on from its first beginning")
	}
}

// A conflict that stays away longer than ConflictReturnWithin starts over,
// whether or not a sweep noted the quiet branch in between.
func TestAConflictBackAfterTheDayStartsOver(t *testing.T) {
	s, t0 := NewStore("", nil), time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	s.Observe("o/r#1", ReturnedToContributor, LaneReasonConflicting)
	s.NoteConflict("o/r#1", true, t0)
	solved := t0.Add(20 * time.Minute)
	s.NoteConflict("o/r#1", false, solved)
	// Back after the day with no sweep in between: a new clock.
	late := solved.Add(ConflictReturnWithin + time.Hour)
	if at := s.NoteConflict("o/r#1", true, late); !at.Equal(late) {
		t.Fatalf("a conflict back after the day began at %s, want %s", at, late)
	}
	// Once the day has passed on a solved conflict, the clock is dropped
	// entirely, so the next conflict also starts from scratch.
	solvedAgain := late.Add(20 * time.Minute)
	s.NoteConflict("o/r#1", false, solvedAgain)
	rec, _ := s.Get("o/r#1")
	if rec.Conflict.Since.IsZero() || rec.Conflict.Cleared.IsZero() {
		t.Fatal("the second conflict must be cleared before the clock is dropped")
	}
	s.NoteConflict("o/r#1", false, solvedAgain.Add(ConflictReturnWithin+time.Minute))
	if rec, _ = s.Get("o/r#1"); !rec.Conflict.Since.IsZero() || !rec.Conflict.Cleared.IsZero() {
		t.Fatalf("the clock was kept until %s after its conflict was solved", rec.Conflict.Cleared)
	}
}
