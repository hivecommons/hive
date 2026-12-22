package automerge

import (
	"errors"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A base preparation lock held elsewhere past its wait fails the change with
// filelock.ErrBusy instead of parking the caller, and the change is not run.
func TestBasePreparationChangeFailsWhenItsLockIsBusy(t *testing.T) {
	s := NewBasePreparationStore(t.TempDir())
	const key = "o/r#v6"
	filelock.MarkBusyForTest(s.statePath(key) + ".lock")
	t.Cleanup(filelock.ResetForTest)
	ran := false
	err := s.change(key, func(*basePreparation) error { ran = true; return nil })
	if !errors.Is(err, filelock.ErrBusy) || ran {
		t.Fatalf("change under a busy lock = %v (ran: %v), want ErrBusy and no change", err, ran)
	}
	filelock.ResetForTest()
	if err := s.change(key, func(*basePreparation) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("change with the lock free = %v (ran: %v)", err, ran)
	}
}
