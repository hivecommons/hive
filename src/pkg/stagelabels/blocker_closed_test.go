package stagelabels

import (
	"testing"
	"time"
)

// The closing time survives the stage-less passes a blocked issue goes
// through, and an older closing never moves it back (hivecommons/hive#26805).
func TestNoteBlockerClosedKeepsTheLatest(t *testing.T) {
	closed := time.Date(2026, 12, 24, 13, 1, 37, 0, time.UTC)
	s := NewStore("", func() time.Time { return closed.Add(time.Minute) })
	key := Key("o/r", 391)

	s.NoteBlockerClosed(key, time.Time{})
	if _, ok := s.Get(key); ok {
		t.Fatal("a zero time must record nothing")
	}
	s.NoteBlockerClosed(key, closed)
	s.NoteBlockerClosed(key, closed.Add(-time.Hour))
	s.Observe(key, None, "")
	s.Observe(key, Actionable, "actionable")
	if rec, _ := s.Get(key); !rec.BlockerClosedAt.Equal(closed) {
		t.Fatalf("BlockerClosedAt = %v, want %v", rec.BlockerClosedAt, closed)
	}
}
