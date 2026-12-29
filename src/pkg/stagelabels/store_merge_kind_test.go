package stagelabels

import (
	"testing"
	"time"
)

// A merge kind holds only for the head it was named on, "" clears it, and
// naming one for an untracked item does not create a record.
func TestSetMergeKindIsKeyedToTheHead(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	s := NewStore("", func() time.Time { return now })
	key := Key("acme/api", 7)

	s.SetMergeKind(key, "a", "adopters")
	if _, ok := s.Get(key); ok {
		t.Fatal("naming a kind created a record")
	}

	s.Observe(key, NeedsAuthor, "changes")
	s.SetMergeKind(key, "a", "adopters")
	rec, _ := s.Get(key)
	if got := rec.MergeKindFor("a"); got != "adopters" {
		t.Fatalf("kind for the named head = %q, want adopters", got)
	}
	if got := rec.MergeKindFor("b"); got != "" {
		t.Fatalf("kind for a later head = %q, want none", got)
	}
	if got := rec.MergeKindFor(""); got != "" {
		t.Fatalf("kind for an unknown head = %q, want none", got)
	}

	s.SetMergeKind(key, "a", "")
	rec, _ = s.Get(key)
	if got := rec.MergeKindFor("a"); got != "" {
		t.Fatalf("kind after clearing = %q, want none", got)
	}
}
