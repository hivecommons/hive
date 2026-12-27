package stagelabels

import (
	"testing"
	"time"
)

func TestDraftTakeoverRecord(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	s := NewStore("", func() time.Time { return now })
	key := Key("acme/widget", 7)
	moved := now.Add(-time.Hour)

	s.StartDraftTakeover(key, "aaa", false, moved)
	if _, ok := s.Get(key); ok {
		t.Fatal("a takeover must not create a record")
	}
	s.ObserveHead(key, "aaa", ReturnedToContributor, LaneReasonDraftIdle)
	s.StartDraftTakeover(key, "aaa", false, moved)
	s.StartDraftTakeover(key, "aaa", true, now)
	rec, _ := s.Get(key)
	if got, want := rec.TakeoverClock(), (TakeoverClock{Started: true, Head: "aaa", Since: moved}); got != want {
		t.Fatalf("clock = %+v, want the first start kept: %+v", got, want)
	}
	if rec.NudgeHead != "" || rec.NudgeCount != 0 || !rec.NudgeStart().IsZero() || !rec.LastNudgeAt.IsZero() {
		t.Fatalf("record = %+v, want no nudge: none was posted", rec)
	}

	s.MarkAdopted(key, "aaa", 90, now)
	s.EndDraftTakeover(key)
	if _, ok := s.Get(key); !ok {
		t.Fatal("a record with a copy open was forgotten")
	}
	s.ClearAdoption(key)
	s.EndDraftTakeover(key)
	if _, ok := s.Get(key); ok {
		t.Fatal("the takeover of a draft marked ready was kept")
	}

	s.ObserveHead(key, "aaa", ReturnedToContributor, "check-failing:x")
	s.EndDraftTakeover(key)
	if _, ok := s.Get(key); !ok {
		t.Fatal("a record without a takeover was forgotten")
	}
}

// A real nudge runs the clock; a takeover that starts later replaces it, so a
// nudge from before the pull request became a draft is neither counted nor
// waited on.
func TestTakeoverClockReadsTheNudgeOrTheDraft(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	s := NewStore("", func() time.Time { return now })
	key := Key("acme/widget", 7)
	if got := (Record{}).TakeoverClock(); got != (TakeoverClock{}) {
		t.Fatalf("clock of an empty record = %+v", got)
	}
	s.ObserveHead(key, "aaa", ReturnedToContributor, "check-failing:x")
	s.MarkNudged(key, "aaa", 1, true, now)
	rec, _ := s.Get(key)
	if got, want := rec.TakeoverClock(), (TakeoverClock{Started: true, Head: "aaa", Since: now, Online: true}); got != want {
		t.Fatalf("nudged clock = %+v, want %+v", got, want)
	}
	moved := now.Add(time.Hour)
	s.StartDraftTakeover(key, "aaa", false, moved)
	rec, _ = s.Get(key)
	if got, want := rec.TakeoverClock(), (TakeoverClock{Started: true, Head: "aaa", Since: moved}); got != want || rec.NudgeCount != 0 {
		t.Fatalf("draft clock = %+v with %d nudges, want %+v with none", got, rec.NudgeCount, want)
	}
}
