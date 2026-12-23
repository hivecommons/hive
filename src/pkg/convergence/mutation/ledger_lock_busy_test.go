package mutation

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A claim ledger lock held elsewhere past its wait fails the operation with
// filelock.ErrBusy instead of parking the caller.
func TestLedgerLockBusyFailsInsteadOfBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.json")
	l, err := OpenLedger(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	filelock.MarkBusyForTest(path + ledgerLockFileSuffix)
	t.Cleanup(filelock.ResetForTest)
	l.mu.Lock()
	unlock, err := l.lockAndRefreshLocked()
	l.mu.Unlock()
	if !errors.Is(err, filelock.ErrBusy) || unlock != nil {
		t.Fatalf("ledger lock under a busy lock = %v, want ErrBusy and no unlock", err)
	}
	filelock.ResetForTest()
	l.mu.Lock()
	unlock, err = l.lockAndRefreshLocked()
	l.mu.Unlock()
	if err != nil {
		t.Fatalf("ledger lock with the lock free: %v", err)
	}
	unlock()
}
