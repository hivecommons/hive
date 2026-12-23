package hivectl

import (
	"errors"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A profiles lock held elsewhere past its wait fails the command with
// filelock.ErrBusy instead of parking it, and a free lock is taken and
// released.
func TestProfilesLockBusyFailsInsteadOfBlocking(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	filelock.MarkBusyForTest(store.LockPath())
	t.Cleanup(filelock.ResetForTest)
	release, err := store.lock()
	if !errors.Is(err, filelock.ErrBusy) || release != nil {
		t.Fatalf("lock under a busy lock = %v, want ErrBusy and no release", err)
	}
	filelock.ResetForTest()
	release, err = store.lock()
	if err != nil {
		t.Fatalf("lock with the lock free: %v", err)
	}
	release()
	again, err := store.lock()
	if err != nil {
		t.Fatalf("the released lock must be free again: %v", err)
	}
	again()
}
