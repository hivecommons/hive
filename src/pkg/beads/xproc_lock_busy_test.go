package beads

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A bead store lock held elsewhere past its wait refuses the write: every
// mutation returns an error wrapping filelock.ErrBusy and beads.json is left
// as it was. A write made without the lock, from a snapshot that was not
// refreshed, drops the beads other processes saved (hivecommons/hive#4742).
func TestStoreRefusesEveryWriteWhileItsLockIsBusy(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Create("written before the lock was busy", TypeTask, PriorityMedium, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimTopic("test", TopicClaim{Key: "deps", Repo: "acme/widgets", PR: 7, Branch: "deps-1"}); err != nil {
		t.Fatal(err)
	}
	dataPath := filepath.Join(dir, beadsFileName)
	before, err := os.ReadFile(dataPath)
	if err != nil {
		t.Fatal(err)
	}

	filelock.MarkBusyForTest(filepath.Join(dir, lockFileName))
	t.Cleanup(filelock.ResetForTest)

	writes := []struct {
		name string
		run  func() error
	}{
		{"Create", func() error {
			_, err := s.Create("written while the lock was busy", TypeTask, PriorityMedium, "test", "")
			return err
		}},
		{"Update", func() error {
			return s.Update(first.ID, func(b *Bead) { b.Title = "changed while the lock was busy" })
		}},
		{"ClaimTopic", func() error {
			_, err := s.ClaimTopic("test", TopicClaim{Key: "release", Repo: "acme/widgets", PR: 8, Branch: "release-1"})
			return err
		}},
		{"ClaimTopicForBranch", func() error {
			_, err := s.ClaimTopicForBranch("test", "docs", "acme/widgets", "docs-1")
			return err
		}},
		{"ReleaseTopic", func() error {
			_, err := s.ReleaseTopic("deps", TopicStateReleased)
			return err
		}},
		{"Archive", func() error { return s.Archive(first.ID) }},
		{"CloseAll", func() error {
			_, err := s.CloseAll("closed while the lock was busy")
			return err
		}},
	}
	for _, w := range writes {
		if err := w.run(); !errors.Is(err, filelock.ErrBusy) {
			t.Errorf("%s under a busy store lock: err = %v, want an error wrapping filelock.ErrBusy", w.name, err)
		}
	}
	after, err := os.ReadFile(dataPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("beads.json changed while the store lock was busy: a write made without the lock can drop another process's beads")
	}
	if t.Failed() {
		return
	}

	// Once the lock is free the same store writes again, and nothing from the
	// refused writes is left in its memory to be written now.
	filelock.ResetForTest()
	if _, err := s.Create("written after the lock was free", TypeTask, PriorityMedium, "test", ""); err != nil {
		t.Fatalf("Create with the lock free: %v", err)
	}
	fresh, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]bool{}
	for _, b := range fresh.List(ListFilter{}) {
		titles[b.Title] = true
	}
	if len(titles) != 3 || !titles["written before the lock was busy"] || !titles["written after the lock was free"] {
		t.Fatalf("store after the lock was freed holds %v, want the first bead, the deps topic claim and the bead written after", titles)
	}
	if _, ok := fresh.Topic("deps"); !ok {
		t.Fatal("the deps topic claim must still be open: its release was refused")
	}
}

// With the lock free the store holds beads.lock for the whole write and lets
// go of it afterwards.
func TestStoreHoldsItsLockWhileItWrites(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Create("held", TypeTask, PriorityMedium, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	probe, err := os.OpenFile(filepath.Join(dir, lockFileName), os.O_CREATE|os.O_RDWR, 0660)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	heldDuringWrite := false
	if err := s.Update(b.ID, func(*Bead) {
		if syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			heldDuringWrite = true
			return
		}
		_ = syscall.Flock(int(probe.Fd()), syscall.LOCK_UN)
	}); err != nil {
		t.Fatal(err)
	}
	if !heldDuringWrite {
		t.Fatal("with the lock free the store must hold beads.lock while it writes")
	}
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the store must let go of beads.lock after the write, got %v", err)
	}
	_ = syscall.Flock(int(probe.Fd()), syscall.LOCK_UN)
}

// A lock file that cannot be opened at all (here: a directory is in its
// place) is not a busy lock. The store keeps its old fallback and records the
// bead without the lock instead of refusing it.
func TestStoreStillWritesWhenItsLockFileCannotBeOpened(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, lockFileName), 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("written with no lock file", TypeTask, PriorityMedium, "test", ""); err != nil {
		t.Fatalf("Create when the lock file cannot be opened: %v, want the bead recorded without the lock", err)
	}
	fresh, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fresh.List(ListFilter{}); len(got) != 1 || got[0].Title != "written with no lock file" {
		t.Fatalf("store holds %v, want the one bead written with no lock file", got)
	}
}
