//go:build linux || darwin || freebsd || netbsd || openbsd

package doctor

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// A doctor ledger lock held elsewhere past its wait fails the operation with
// filelock.ErrBusy instead of parking the run, and the guarded step is not
// executed.
func TestFileLedgerLockBusyFailsInsteadOfBlocking(t *testing.T) {
	ledger := FileLedger{HiveID: "h", Path: filepath.Join(t.TempDir(), "ledger.json")}
	filelock.MarkBusyForTest(ledger.path() + ".lock")
	t.Cleanup(filelock.ResetForTest)
	ran := false
	err := ledger.withLock(func() error { ran = true; return nil })
	if !errors.Is(err, filelock.ErrBusy) || ran {
		t.Fatalf("withLock under a busy lock = %v (ran: %v), want ErrBusy and no run", err, ran)
	}
	filelock.ResetForTest()
	if err := ledger.withLock(func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("withLock with the lock free = %v (ran: %v)", err, ran)
	}
}
