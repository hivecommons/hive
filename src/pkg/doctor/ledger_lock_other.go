//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd

package doctor

import "os"

// lockFile is a no-op on platforms without flock. The doctor's documented
// platforms are the unix ones; this keeps a cross-compile from failing while
// making the weaker guarantee explicit.
func lockFile(*os.File) error { return nil }

func unlockFile(*os.File) error { return nil }
