package github

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A review evidence lock held elsewhere past its wait degrades to the
// in-process serialization the writer already falls back to, instead of
// parking the caller.
func TestLockReviewEvidenceDirDegradesWhenTheLockIsBusy(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "evidence.json")
	lockPath := filepath.Join(dir, reviewEvidenceLockName)
	filelock.MarkBusyForTest(lockPath)
	t.Cleanup(filelock.ResetForTest)
	unlock := lockReviewEvidenceDir(bundle)
	probe, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o664)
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
	unlock = lockReviewEvidenceDir(bundle)
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("with the lock free the writer must hold it")
	}
	unlock()
}
