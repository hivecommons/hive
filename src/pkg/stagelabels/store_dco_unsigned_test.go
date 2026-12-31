package stagelabels

import (
	"slices"
	"testing"
	"time"
)

// The unsigned commits are kept per head, so a new push never names the old
// head's (hivecommons/hive#29175).
func TestUnsignedCommitsAreKeptPerHead(t *testing.T) {
	s := NewStore("", time.Now)
	const key = "o/r#144"
	s.NoteDCOUnsignedCommits(key, "a", []string{"c1"})
	if rec, ok := s.Get(key); ok || len(rec.DCOUnsignedCommits) != 0 {
		t.Fatalf("a note created a record: %+v", rec)
	}
	s.Observe(key, ReturnedToContributor, LaneReasonDCOMissing)
	if _, known := (Record{}).DCOUnsignedCommitsFor("a"); known {
		t.Fatal("a record from before the commits were named reads as known")
	}
	commits := []string{"c1", "c2"}
	s.NoteDCOUnsignedCommits(key, "", commits)
	s.NoteDCOUnsignedCommits(key, "a", commits)
	s.NoteDCOUnsignedCommits(key, "a", commits)
	commits[0] = "changed by the caller"
	rec, _ := s.Get(key)
	if got, known := rec.DCOUnsignedCommitsFor("a"); !known || !slices.Equal(got, []string{"c1", "c2"}) {
		t.Fatalf("commits = %q, known %v; want c1, c2", got, known)
	}
	if got, known := rec.DCOUnsignedCommitsFor("b"); known || got != nil {
		t.Fatalf("another head reads %q", got)
	}
	s.NoteDCOUnsignedCommits(key, "b", nil)
	rec, _ = s.Get(key)
	if got, known := rec.DCOUnsignedCommitsFor("b"); !known || len(got) != 0 {
		t.Fatalf("a signed head = %q, known %v; want known and empty", got, known)
	}
}
