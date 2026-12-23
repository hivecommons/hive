package knowledge

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A retro lesson lock held elsewhere past its wait degrades to in-process
// serialization instead of parking the caller, and the in-process mutex is
// still released by the returned unlock.
func TestLockRetroLessonDirDegradesWhenTheLockIsBusy(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, retroLessonLockFile)
	filelock.MarkBusyForTest(lockPath)
	t.Cleanup(filelock.ResetForTest)
	unlock := lockRetroLessonDir(dir)
	probe, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("a refused lock must leave the lock file unlocked, got %v", err)
	}
	_ = syscall.Flock(int(probe.Fd()), syscall.LOCK_UN)
	unlock()

	filelock.ResetForTest()
	unlock = lockRetroLessonDir(dir)
	if err := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("with the lock free the writer must hold it")
	}
	unlock()
}
