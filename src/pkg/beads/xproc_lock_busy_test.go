package beads

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A bead store lock held elsewhere past its wait degrades to the unserialized
// write the store already falls back to, instead of parking the caller: the
// returned unlock is a no-op and the lock file is left unlocked.
func TestLockAndRefreshDegradesWhenTheLockIsBusy(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, lockFileName)
	filelock.MarkBusyForTest(lockPath)
	t.Cleanup(filelock.ResetForTest)
	s.mu.Lock()
	unlock := s.lockAndRefresh()
	s.mu.Unlock()
	probe, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0660)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("a refused lock must leave the lock file unlocked, got %v", err)
	}
	unlock()
	_ = syscall.Flock(int(probe.Fd()), syscall.LOCK_UN)

	filelock.ResetForTest()
	s.mu.Lock()
	unlock = s.lockAndRefresh()
	s.mu.Unlock()
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("with the lock free the store must hold it")
	}
	unlock()
}
