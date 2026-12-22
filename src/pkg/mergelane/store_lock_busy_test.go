package mergelane

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A lane record lock held elsewhere past its wait fails the update with
// filelock.ErrBusy instead of parking the caller, and the mutation is not run.
func TestUpdateFailsWhenTheLaneRecordLockIsBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lanes.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	filelock.MarkBusyForTest(path + storeLockSuffix)
	t.Cleanup(filelock.ResetForTest)
	ran := false
	err = s.update(func(map[string]*Record) error { ran = true; return nil })
	if !errors.Is(err, filelock.ErrBusy) || ran {
		t.Fatalf("update under a busy lock = %v (mutation ran: %v), want ErrBusy and no mutation", err, ran)
	}
	filelock.ResetForTest()
	if err := s.update(func(map[string]*Record) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("update with the lock free = %v (mutation ran: %v)", err, ran)
	}
}
