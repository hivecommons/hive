//go:build linux || darwin || freebsd || netbsd || openbsd

package doctor

import (
	"os"
	"syscall"

	"github.com/hivecommons/hive/pkg/filelock"
)

// lockFile takes an exclusive advisory lock, waiting a bounded time for it
// (pkg/filelock): on a shared volume a lock can outlive its holder, and a
// plain blocking flock would then never return.
func lockFile(f *os.File) error {
	return filelock.LockExclusive(f, filelock.DefaultWait)
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
