package stagelabels

import (
	"testing"
	"time"
)

func TestWorkerTakeoversCountPerHeadAndDecision(t *testing.T) {
	s, t0 := NewStore("", nil), time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	if _, ok := s.NoteWorkerTakeover("o/r#1", "aaa", time.Time{}, t0); ok {
		t.Fatal("a takeover was counted without a record")
	}
	s.Observe("o/r#1", Fixing, "conflicting")
	for want := 1; want <= 2; want++ {
		if n, ok := s.NoteWorkerTakeover("o/r#1", "aaa", time.Time{}, t0); !ok || n != want {
			t.Fatalf("count = %d, %v; want %d", n, ok, want)
		}
	}
	rec, _ := s.Get("o/r#1")
	if rec.WorkerTakeovers("aaa", t0.Add(time.Second)) != 0 || rec.WorkerTakeovers("bbb", time.Time{}) != 0 {
		t.Fatal("a later decision and a new head must both start the count over")
	}
	if n, _ := s.NoteWorkerTakeover("o/r#1", "bbb", time.Time{}, t0); n != 1 {
		t.Fatalf("first takeover of a new head = %d, want 1", n)
	}
}
