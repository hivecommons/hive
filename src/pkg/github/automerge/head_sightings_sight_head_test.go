package automerge

import (
	"testing"
	"time"
)

// SightHead is the un-park sweep's binding for a PR `/hive decision`: the
// first sighting on record wins, so a later candidate (or a later engine
// listing) never moves it, and a zero candidate only reads.
func TestHeadSightingsSightOneKeepsTheFirstSighting(t *testing.T) {
	s := NewHeadSightings("")
	first := time.Date(2026, 11, 30, 17, 25, 0, 0, time.UTC)

	if got := s.sightOne("acme/widgets", 7, "abc", time.Time{}); !got.IsZero() {
		t.Fatalf("zero candidate with no record = %s, want zero", got)
	}
	if got := s.sightOne("acme/widgets", 7, "abc", first); !got.Equal(first) {
		t.Fatalf("first sighting = %s, want %s", got, first)
	}
	if got := s.sightOne("acme/widgets", 7, "abc", first.Add(time.Hour)); !got.Equal(first) {
		t.Fatalf("later candidate moved the sighting to %s, want %s", got, first)
	}
	s.Sight("acme/widgets", map[int]string{7: "abc"}, first.Add(2*time.Hour))
	if got := s.sightOne("acme/widgets", 7, "abc", time.Time{}); !got.Equal(first) {
		t.Fatalf("read after an engine listing = %s, want %s", got, first)
	}
	if got := s.sightOne("acme/widgets", 7, "def", first.Add(3*time.Hour)); !got.Equal(first.Add(3 * time.Hour)) {
		t.Fatalf("a new head = %s, want its own sighting", got)
	}
	if got := s.sightOne("acme/widgets", 7, " ", first); !got.IsZero() {
		t.Fatalf("empty sha = %s, want zero", got)
	}
}
