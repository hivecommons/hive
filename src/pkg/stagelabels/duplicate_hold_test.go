package stagelabels

import (
	"path/filepath"
	"testing"
	"time"
)

// hivecommons/hive#29023: the one-PR-per-issue hold on the stage record —
// set, cleared, read back, and reloaded from disk.
func TestStoreDuplicateHold(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "stages.json")
	s := NewStore(path, func() time.Time { return t0 })

	// A key with no record keeps none: the hold is only ever written for a
	// PR the stage pass has seen.
	s.SetDuplicateHold("missing", DuplicateHold{Winner: 28979})
	if _, ok := s.Get("missing"); ok {
		t.Fatal("SetDuplicateHold created a record")
	}
	var nilStore *Store
	if got := nilStore.DuplicateHeldBy("acme/widget", 28983); got != 0 {
		t.Fatalf("nil store held = #%d, want 0", got)
	}

	key := Key("acme/widget", 28983)
	s.Observe(key, ReturnedToContributor, "check-failing:unit")
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	s.SetDuplicateHold(key, DuplicateHold{}) // nothing to clear: stays clean
	if s.Dirty() {
		t.Fatal("clearing an empty hold marked the store dirty")
	}
	if got := s.DuplicateHeldBy("acme/widget", 28983); got != 0 {
		t.Fatalf("held = #%d, want 0", got)
	}
	if got := s.DuplicateHeldBy("acme/widget", 0); got != 0 {
		t.Fatalf("held = #%d, want 0 for no PR", got)
	}
	if got := s.DuplicateHeldBy("acme/widget", 28984); got != 0 {
		t.Fatalf("held = #%d, want 0 for an unheld PR", got)
	}

	hold := DuplicateHold{Winner: 28979, Issue: 28931}
	s.SetDuplicateHold(key, hold)
	if !s.Dirty() {
		t.Fatal("recording a hold left the store clean")
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if got := s.DuplicateHeldBy("acme/widget", 28983); got != 28979 {
		t.Fatalf("held = #%d, want #28979", got)
	}
	if r, _ := s.Get(key); r.DuplicateHold != hold {
		t.Fatalf("record = %+v, want %+v", r.DuplicateHold, hold)
	}
	s.SetDuplicateHold(key, hold) // same value: no rewrite
	if s.Dirty() {
		t.Fatal("rewriting the same hold marked the store dirty")
	}

	// The hold lasts on disk, and the zero value clears it.
	reloaded := NewStore(path, func() time.Time { return t0 })
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.DuplicateHeldBy("acme/widget", 28983); got != 28979 {
		t.Fatalf("reloaded held = #%d, want #28979", got)
	}
	reloaded.SetDuplicateHold(key, DuplicateHold{})
	if got := reloaded.DuplicateHeldBy("acme/widget", 28983); got != 0 {
		t.Fatalf("after the clear = #%d, want 0", got)
	}
}
