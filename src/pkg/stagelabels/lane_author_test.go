package stagelabels

import (
	"testing"
	"time"
)

func TestNoteLaneAuthor(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	s := NewStore("", func() time.Time { return now })
	key := Key("acme/widget", 7)
	accepts := func(head string, at time.Time) bool {
		rec, _ := s.Get(key)
		return rec.LaneAcceptsAuthor(head, at)
	}
	s.NoteLaneAuthor(key, "h1", "contributor-lane", true, now)
	if _, ok := s.Get(key); ok {
		t.Fatal("a note created a record")
	}
	s.Observe(key, ReviewPending, "check-pending")
	s.NoteLaneAuthor(key, "h1", "contributor-lane", true, now)
	if !accepts("h1", now) || accepts("h2", now) || accepts("", now) || accepts("h1", now.Add(LaneAuthorMaxAge+time.Second)) {
		t.Fatal("the note must stand for its head only, while it is renewed")
	}
	// The other lane's refusal does not undo it; its own does.
	s.NoteLaneAuthor(key, "h1", "trusted-author", false, now)
	if !accepts("h1", now) {
		t.Fatal("another lane's refusal cleared the note")
	}
	later := now.Add(LaneAuthorMaxAge)
	s.NoteLaneAuthor(key, "h1", "contributor-lane", true, later)
	if !accepts("h1", later.Add(time.Minute)) {
		t.Fatal("a renewal did not extend the note")
	}
	s.NoteLaneAuthor(key, "h1", "contributor-lane", false, later)
	if accepts("h1", later) {
		t.Fatal("the lane's own refusal left the note")
	}
}
