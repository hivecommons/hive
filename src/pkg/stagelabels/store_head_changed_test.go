package stagelabels

import (
	"testing"
	"time"
)

// The last head change is remembered at every stage, where LastPushAt is
// cleared by a new wait.
func TestLastHeadChangeSurvivesStageChanges(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s := NewStore("", func() time.Time { return now })
	key := Key("acme/api", 7)
	s.Observe(key, NeedsAuthor, "changes")
	s.NoteActivity(key, Activity{Head: "a", Comments: -1, Reviews: -1})
	if rec, _ := s.Get(key); !rec.LastHeadChange().IsZero() {
		t.Fatal("the first head seen is not a push")
	}
	now = now.Add(time.Hour)
	pushed := now
	s.NoteActivity(key, Activity{Head: "b", Comments: -1, Reviews: -1})
	now = now.Add(time.Hour)
	s.NoteActivity(key, Activity{Head: "b", Comments: 1, Reviews: -1})
	s.Observe(key, Fixing, "ci-red")
	if rec, _ := s.Get(key); !rec.LastHeadChange().Equal(pushed) {
		t.Fatalf("last head change = %v, want %v", rec.LastHeadChange(), pushed)
	}
}
