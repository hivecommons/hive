//go:build linux || darwin || freebsd || netbsd || openbsd

package doctor

import (
	"os"
	"syscall"
)

// lockFile takes an exclusive advisory lock. The lock is released by the OS
// when the file closes, so a crashed doctor run cannot leave a stale lock.
func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
