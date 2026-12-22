package stagelabels

import (
	"path/filepath"
	"testing"
	"time"
)

// hivecommons/hive#25980: the owner direction standing on an issue, and the
// fact that a pull request opened after it has covered the issue, live on
// the stage record. An answered direction stays answered across a restart,
// a stage-less stretch and a read that no longer sees the covering pull
// request; only a newer direction stands again.
func TestStoreDirectionStandsUntilAnsweredAndStaysAnswered(t *testing.T) {
	now := time.Date(2026, 12, 22, 5, 20, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	path := filepath.Join(t.TempDir(), StateFile)
	s := NewStore(path, clock)
	const key = "hivecommons/quorum-companion#160"
	first := time.Date(2026, 12, 22, 4, 49, 0, 0, time.UTC)

	if s.NoteDirection(key, time.Time{}, false) {
		t.Fatal("no direction on an unknown issue changes nothing")
	}
	if _, ok := s.Get(key); ok {
		t.Fatal("a read with no direction must not invent a record")
	}
	if !s.NoteDirection(key, first, false) {
		t.Fatal("the first sight of a direction must report it standing")
	}
	rec, ok := s.Get(key)
	if !ok || !rec.StandingDirectionAt().Equal(first) {
		t.Fatalf("direction must stand before the issue is staged: %+v ok=%v", rec, ok)
	}
	if s.NoteDirection(key, first, false) {
		t.Fatal("re-reading the same direction is not a change")
	}
	s.Observe(key, Actionable, "owner direction")
	if rec, _ := s.Get(key); !rec.StandingDirectionAt().Equal(first) {
		t.Fatalf("staging the issue must keep the direction: %+v", rec)
	}

	// A pull request opened after the direction covers the issue.
	if !s.NoteDirection(key, first, true) {
		t.Fatal("answering the direction must report the change")
	}
	if rec, _ := s.Get(key); !rec.StandingDirectionAt().IsZero() || !rec.DirectionAnsweredAt.Equal(first) {
		t.Fatalf("an answered direction no longer stands: %+v", rec)
	}
	// The covering PR left the ledger: the same direction is still spent.
	if s.NoteDirection(key, first, false) {
		t.Fatal("a later read without the covering PR must not re-open the direction")
	}
	if rec, _ := s.Get(key); !rec.StandingDirectionAt().IsZero() {
		t.Fatalf("answered direction stood again: %+v", rec)
	}
	// A read that carries no direction keeps the answered mark.
	s.NoteDirection(key, time.Time{}, false)
	if rec, _ := s.Get(key); !rec.DirectionAnsweredAt.Equal(first) || !rec.DirectionAt.IsZero() {
		t.Fatalf("a direction-less read must keep the answered mark and clear the direction: %+v", rec)
	}
	// A stage-less stretch (likely-done, blocked) keeps it too.
	s.ForgetStage(key)
	rec, ok = s.Get(key)
	if !ok || !rec.DirectionAnsweredAt.Equal(first) || rec.Stage != None {
		t.Fatalf("ForgetStage must keep the answered mark and drop the stage: %+v ok=%v", rec, ok)
	}
	s.NoteDirection(key, first, false)
	if rec, _ := s.Get(key); !rec.StandingDirectionAt().IsZero() {
		t.Fatalf("the spent direction stood again after a stage-less stretch: %+v", rec)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	reloaded := NewStore(path, clock)
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	if rec, _ := reloaded.Get(key); !rec.StandingDirectionAt().IsZero() || !rec.DirectionAnsweredAt.Equal(first) {
		t.Fatalf("the answered mark must survive a restart: %+v", rec)
	}
	// An older answered mark never moves backwards.
	reloaded.NoteDirection(key, first.Add(-time.Hour), true)
	if rec, _ := reloaded.Get(key); !rec.DirectionAnsweredAt.Equal(first) {
		t.Fatalf("an older direction must not rewind the answered mark: %+v", rec)
	}
	// A newer direction stands again.
	second := first.Add(48 * time.Hour)
	if !reloaded.NoteDirection(key, second, false) {
		t.Fatal("a newer direction must report it standing")
	}
	if rec, _ := reloaded.Get(key); !rec.StandingDirectionAt().Equal(second) {
		t.Fatalf("a newer direction must stand: %+v", rec)
	}
}

// An issue with no direction and no lift is still dropped by ForgetStage,
// exactly as before the direction fields existed.
func TestStoreForgetStageDropsRecordWithoutDirection(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), StateFile), time.Now)
	const key = "hivecommons/hive#1"
	s.Observe(key, Actionable, "actionable")
	s.ForgetStage(key)
	if _, ok := s.Get(key); ok {
		t.Fatal("ForgetStage must drop a record that carries no direction and no lift")
	}
}
