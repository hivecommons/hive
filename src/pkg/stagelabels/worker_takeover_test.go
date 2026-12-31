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
	s.NoteTakeoverDeclined("o/r#1", "bbb", "close it", time.Time{}, t0)
	if rec, _ = s.Get("o/r#1"); rec.TakeoverOf("bbb", time.Time{}).Declined != "close it" || rec.WorkerTakeovers("bbb", time.Time{}) != 1 {
		t.Fatal("a declined step is kept beside the count, and is no takeover")
	}
	if at := s.NoteTakeoverTried("o/r#1", "bbb", time.Time{}, t0.Add(time.Hour)); !at.Equal(t0.Add(time.Hour)) {
		t.Fatalf("first failed try = %s", at)
	}
	if at := s.NoteTakeoverTried("o/r#1", "bbb", time.Time{}, t0.Add(2*time.Hour)); !at.Equal(t0.Add(time.Hour)) {
		t.Fatalf("a second failed try moved the first to %s", at)
	}
}

func TestFailingAttemptsEndAtAFix(t *testing.T) {
	s, t0 := NewStore("", nil), time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	s.Observe("o/r#1", Fixing, "check-failing:unit")
	at := func(h int, outcome string) FixAttempt {
		return FixAttempt{At: t0.Add(time.Duration(h) * time.Hour), By: "sam", Outcome: outcome}
	}
	s.EditFixAttempts("o/r#1", func([]FixAttempt) []FixAttempt {
		return []FixAttempt{at(0, FixAttemptRed), at(1, FixAttemptFixed), at(2, "no_work_needed"), at(3, FixAttemptReplaced), at(4, FixAttemptNoCommit), at(5, "")}
	})
	rec, _ := s.Get("o/r#1")
	if run := rec.FailingAttempts(time.Time{}); len(run) != 2 || !run[0].At.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("failing run = %+v, want the two failures after the fix", run)
	}
	if run := rec.FailingAttempts(t0.Add(3 * time.Hour)); len(run) != 1 {
		t.Fatalf("failing run after a decision = %+v, want one", run)
	}
	s.EditFixAttempts("o/r#1", func(l []FixAttempt) []FixAttempt { return append(l, make([]FixAttempt, FixAttemptsMax)...) })
	if rec, _ = s.Get("o/r#1"); len(rec.FixAttempts) != FixAttemptsMax {
		t.Fatalf("kept %d attempts, want %d", len(rec.FixAttempts), FixAttemptsMax)
	}
}

// Red pushes cut from the capped list still count, until a fixed one ends the run.
func TestFixAttemptsCountDroppedRedPushes(t *testing.T) {
	s := NewStore("", nil)
	s.Observe("o/r#1", Fixing, "check-failing:unit")
	s.EditFixAttempts("o/r#1", func(l []FixAttempt) []FixAttempt {
		for range FixAttemptsMax + 5 {
			l = append(l, FixAttempt{Outcome: FixAttemptRed})
		}
		return l
	})
	if rec, _ := s.Get("o/r#1"); rec.RedDropped != 5 {
		t.Fatalf("RedDropped = %d, want 5", rec.RedDropped)
	}
	s.EditFixAttempts("o/r#1", func(l []FixAttempt) []FixAttempt {
		l[0].Outcome = FixAttemptFixed // the one the next push cuts
		return append(l, FixAttempt{Outcome: FixAttemptRed})
	})
	if rec, _ := s.Get("o/r#1"); rec.RedDropped != 0 {
		t.Fatalf("RedDropped = %d after a fixed push was cut, want 0", rec.RedDropped)
	}
}

// Red pushes cut from the capped list are left out by a person's decision
// newer than them, so they cannot lengthen the pauses after it
// (hivecommons/hive#28361).
func TestDroppedRedPushesEndAtAPersonsDecision(t *testing.T) {
	s, t0 := NewStore("", nil), time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s.Observe("o/r#1", Fixing, "check-failing:unit")
	at := func(h int) FixAttempt {
		return FixAttempt{At: t0.Add(time.Duration(h) * time.Minute), EndedAt: t0.Add(time.Duration(h) * time.Minute), By: "sam", Outcome: FixAttemptRed}
	}
	s.EditFixAttempts("o/r#1", func(l []FixAttempt) []FixAttempt {
		for i := range FixAttemptsMax + 5 {
			l = append(l, at(i))
		}
		return l
	})
	rec, _ := s.Get("o/r#1")
	if rec.RedDropped != 5 {
		t.Fatalf("RedDropped = %d, want 5", rec.RedDropped)
	}
	if got := rec.RedDroppedSince(t0); got != 5 {
		t.Fatalf("RedDroppedSince(the start) = %d, want 5", got)
	}
	if got := rec.RedDroppedSince(t0.Add(4*time.Minute + 30*time.Second)); got != 0 {
		t.Fatalf("RedDroppedSince(a decision after the cut reds) = %d, want 0", got)
	}
}
