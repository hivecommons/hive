package proverlap

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

func newTestStore(t *testing.T, path string) (*Store, *clock) {
	t.Helper()
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{at: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	s.SetClock(c.now)
	return s, c
}

// Sight counts a pull request's heads and answers whether the head's file
// list is stored; Observe stores it.
func TestStoreSightAndObserve(t *testing.T) {
	s, c := newTestStore(t, "")
	if s.Sight("Acme/Widget", 7, "h1") {
		t.Fatal("an unseen head must not be known")
	}
	if s.Sight("acme/widget", 7, "h1") {
		t.Fatal("sighting twice does not make the file list known")
	}
	s.Observe(Head{Repo: "acme/widget", Number: 7, Base: "v6", SHA: "h1", Files: []FileChange{known("a.go", LineRange{1, 2})}})
	if !s.Sight("acme/widget", 7, "h1") {
		t.Fatal("an observed head must be known")
	}
	first := c.at
	c.at = c.at.Add(time.Hour)
	if s.Sight("acme/widget", 7, "h2") {
		t.Fatal("a new head must not be known")
	}
	rec, ok := s.Record("acme/widget", 7)
	if !ok || rec.Heads != 2 || rec.CurrentSHA != "h2" || rec.Head.SHA != "h1" || !rec.FirstHeadAt.Equal(first) || !rec.SeenAt.Equal(c.at) || rec.SiblingRebases != 0 {
		t.Fatalf("record = %+v", rec)
	}
	heads, pending := s.Heads("acme/widget", map[int]string{7: "h2", 8: "x"})
	if len(heads) != 0 || pending != 2 {
		t.Fatalf("heads for a head not yet read = %v pending %d, want none and 2", heads, pending)
	}
	heads, pending = s.Heads("ACME/widget", map[int]string{7: "h1"})
	if len(heads) != 1 || pending != 0 || heads[0].Repo != "acme/widget" || heads[0].ObservedAt.IsZero() {
		t.Fatalf("heads = %+v pending %d", heads, pending)
	}
	// Refused input changes nothing.
	if s.Sight("acme/widget", 0, "h") || s.Sight("acme/widget", 9, " ") {
		t.Fatal("a sighting without a number or head must be refused")
	}
	s.Observe(Head{Repo: "acme/widget", Number: 0, SHA: "h"})
	s.Observe(Head{Repo: "acme/widget", Number: 9, SHA: " "})
	if _, ok := s.Record("acme/widget", 9); ok {
		t.Fatal("refused input was recorded")
	}
	// An observation for a pull request never sighted starts its record.
	s.Observe(Head{Repo: "acme/widget", Number: 11, SHA: "z"})
	if rec, _ := s.Record("acme/widget", 11); rec.Heads != 1 || rec.CurrentSHA != "z" || rec.FirstHeadAt.IsZero() {
		t.Fatalf("record started by Observe = %+v", rec)
	}
}

// A merge becomes one Outcome, and the next new head of a pull request that
// changes the same lines counts as a rebase that merge caused.
func TestStoreMergedOutcomeAndSiblingRebase(t *testing.T) {
	s, c := newTestStore(t, "")
	see := func(n int, sha string, files ...FileChange) {
		s.Sight("acme/widget", n, sha)
		s.Observe(Head{Repo: "acme/widget", Number: n, Base: "v6", SHA: sha, Files: files})
	}
	see(1, "a1", known("a.go", LineRange{10, 20}))
	see(2, "b1", known("a.go", LineRange{12, 14}))
	see(3, "c1", known("a.go", LineRange{900, 901}))
	see(4, "d1", known("solo.go", LineRange{1, 2}))
	start := c.at
	c.at = c.at.Add(90 * time.Minute)
	s.Sight("acme/widget", 1, "a2") // a second head whose file list is pending
	s.Observe(Head{Repo: "acme/widget", Number: 1, Base: "v6", SHA: "a2", Files: []FileChange{known("a.go", LineRange{10, 20})}})
	opts := Options{AdjacentLines: 0}
	s.Merged("acme/widget", 1, c.at, opts)
	s.Merged("acme/widget", 1, c.at, opts) // the record is gone: nothing
	s.Merged("acme/widget", 99, c.at, opts)
	s.Merged("acme/widget", 0, c.at, opts)
	outcomes := s.Outcomes("Acme/Widget")
	want := Outcome{Repo: "acme/widget", Number: 1, TrainID: "v6#1", TrainSize: 2, Heads: 2, FirstHeadAt: start, MergedAt: c.at}
	if len(outcomes) != 1 || !reflect.DeepEqual(outcomes[0], want) {
		t.Fatalf("outcomes = %+v\nwant one %+v", outcomes, want)
	}
	if got := outcomes[0].Minutes(); got != 90 {
		t.Fatalf("minutes from first head to merge = %v, want 90", got)
	}
	if _, ok := s.Record("acme/widget", 1); ok {
		t.Fatal("a merged pull request keeps no open record")
	}
	// #2 changed the same lines: its next head is a sibling rebase. #3 only
	// shared the file: its next head is not.
	s.Sight("acme/widget", 2, "b1")
	if rec, _ := s.Record("acme/widget", 2); rec.SiblingRebases != 0 || !reflect.DeepEqual(rec.PendingCauses, []int{1}) {
		t.Fatalf("#2 before its new head = %+v", rec)
	}
	s.Sight("acme/widget", 2, "b2")
	s.Sight("acme/widget", 2, "b3")
	s.Sight("acme/widget", 3, "c2")
	if rec, _ := s.Record("acme/widget", 2); rec.SiblingRebases != 1 || rec.Heads != 3 || len(rec.PendingCauses) != 0 {
		t.Fatalf("#2 after two new heads = %+v, want one sibling rebase", rec)
	}
	if rec, _ := s.Record("acme/widget", 3); rec.SiblingRebases != 0 {
		t.Fatalf("#3 = %+v, want no sibling rebase", rec)
	}
	// Listed once more after the merge was recorded: still one outcome.
	s.Sight("acme/widget", 1, "a2")
	s.Merged("acme/widget", 1, c.at.Add(time.Minute), opts)
	if got := s.Outcomes("acme/widget"); len(got) != 1 {
		t.Fatalf("outcomes after a repeated merge = %+v, want one", got)
	}
	if _, ok := s.Record("acme/widget", 1); ok {
		t.Fatal("the re-listed merged pull request must be dropped again")
	}
	// A pull request outside every train merges solo; a zero merge time is now.
	s.Merged("acme/widget", 4, time.Time{}, opts)
	got := s.Outcomes("acme/widget")
	if len(got) != 2 || got[1].TrainID != "" || !got[1].MergedAt.Equal(c.at) {
		t.Fatalf("solo outcome = %+v", got)
	}
	if other := s.Outcomes("acme/other"); len(other) != 0 {
		t.Fatalf("another repository's outcomes = %+v", other)
	}
	inTrain, solo := Summarize(append(got, Outcome{Repo: "acme/widget", Number: 5, TrainID: "v6#5", Heads: 4, SiblingRebases: 2, FirstHeadAt: start, MergedAt: start.Add(30 * time.Minute)}))
	if inTrain != (Summary{Merged: 2, HeadsPerPR: 3, SiblingRebases: 2, MinutesPerPR: 60}) {
		t.Fatalf("in-train summary = %+v", inTrain)
	}
	if solo != (Summary{Merged: 1, HeadsPerPR: 1, MinutesPerPR: 90}) {
		t.Fatalf("solo summary = %+v", solo)
	}
	if a, b := Summarize(nil); a != (Summary{}) || b != (Summary{}) {
		t.Fatalf("empty summary = %+v %+v", a, b)
	}
	if m := (Outcome{MergedAt: start}).Minutes(); m != 0 {
		t.Fatalf("minutes without a first head = %v", m)
	}
	if m := (Outcome{FirstHeadAt: start, MergedAt: start.Add(-time.Minute)}).Minutes(); m != 0 {
		t.Fatalf("minutes for a merge before the first head = %v", m)
	}
}

// The store survives a restart, drops what it has not heard of for the
// retention window, and reports an unreadable file.
func TestStorePersistenceAndPrune(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "pr-overlap.json")
	s, c := newTestStore(t, path)
	s.Sight("acme/widget", 1, "a1")
	s.Observe(Head{Repo: "acme/widget", Number: 1, Base: "v6", SHA: "a1", Files: []FileChange{known("a.go", LineRange{1, 2})}})
	s.Sight("acme/widget", 2, "b1")
	s.Merged("acme/widget", 2, c.at, Options{})

	again, c2 := newTestStore(t, path)
	c2.at = c.at
	if !again.Sight("acme/widget", 1, "a1") || len(again.Outcomes("acme/widget")) != 1 {
		t.Fatal("state was not reloaded")
	}
	c2.at = c2.at.Add(DefaultRetention - time.Minute)
	again.Prune()
	if _, ok := again.Record("acme/widget", 1); !ok || len(again.Outcomes("acme/widget")) != 1 {
		t.Fatal("pruned inside the retention window")
	}
	c2.at = c2.at.Add(2 * time.Minute)
	again.Prune()
	if _, ok := again.Record("acme/widget", 1); ok || len(again.Outcomes("acme/widget")) != 0 {
		t.Fatal("not pruned past the retention window")
	}
	reloaded, _ := newTestStore(t, path)
	if _, ok := reloaded.Record("acme/widget", 1); ok {
		t.Fatal("the prune was not saved")
	}

	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(bad); err == nil {
		t.Fatal("an unreadable state file must be an error")
	}
	if _, err := NewStore(t.TempDir()); err == nil {
		t.Fatal("a directory as the state file must be an error")
	}
	empty := filepath.Join(t.TempDir(), "empty.json")
	if err := os.WriteFile(empty, []byte(`{"prs":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fromNull, _ := newTestStore(t, empty)
	if fromNull.Sight("acme/widget", 1, "a1") {
		t.Fatal("a null map must load as empty")
	}
}

// A nil store is inert, so a caller without one needs no guard.
func TestNilStore(t *testing.T) {
	var s *Store
	if s.Sight("r", 1, "h") {
		t.Fatal("nil store knows nothing")
	}
	s.Observe(Head{Repo: "r", Number: 1, SHA: "h"})
	s.Merged("r", 1, time.Time{}, Options{})
	s.Prune()
	if heads, pending := s.Heads("r", map[int]string{1: "h"}); heads != nil || pending != 1 {
		t.Fatalf("nil store heads = %v %d", heads, pending)
	}
	if _, ok := s.Record("r", 1); ok || s.Outcomes("r") != nil {
		t.Fatal("nil store returned data")
	}
}
