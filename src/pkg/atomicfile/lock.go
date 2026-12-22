package atomicfile

import (
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Lock is a best-effort advisory cross-process exclusive lock on a lock file
// at path (created if missing, with its directory). It exists for the
// read-merge-replace cycle a JSON store shared by several pods on one
// ReadWriteMany volume needs: WriteFile makes one replacement crash-safe,
// but two processes that each read the old file and rename their own copy
// over it still lose whichever records landed in between. Holding this lock
// across the read-modify-write serializes those cycles against each other.
//
// The lock is a separate file from the data it guards because WriteFile
// replaces the data file by rename — a lock taken on the data file itself
// would be left attached to the orphaned inode. It is taken with flock(2)
// in non-blocking mode and retried until wait elapses, so a holder that
// never returns cannot wedge the caller longer than the caller's own
// budget, and it is released by process exit, so a crashed holder cannot
// wedge the store.
//
// It returns a func that releases the lock, or nil when the lock could not
// be taken within wait (or the lock file could not be created at all). nil
// does not mean the volume is single-writer — on NFSv3 flock is not
// dependable (hivecommons/hive#13046) — so a caller must decide how to
// degrade; the hive's merged stores proceed with their merge and log,
// because refusing to write at all would drop this process's state during
// every pod roll.
func Lock(path string, wait time.Duration) func() {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil
	}
	deadline := time.Now().Add(wait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			_ = f.Close()
			return nil
		}
		if wait <= 0 || !time.Now().Before(deadline) {
			_ = f.Close()
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}
