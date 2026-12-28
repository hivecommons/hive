//go:build unix

package hivectl

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// readStagedFile reads one file out of a container-writable staged tree
// without following a symlink out of it (#27216): the open refuses the link
// itself (O_NOFOLLOW fails with ELOOP) and never blocks on a FIFO
// (O_NONBLOCK is a no-op for regular files), and the type and size checks
// run on the open descriptor's fstat, so nothing can be swapped in between
// the checks and the read. The staged config dir is the container's config
// dir, so its contents are relay-written, not launcher-written: a link there
// to an absolute host path is followed by a plain host-side read, and the
// bytes would be saved into the instance dir and staged into the container
// again on the next rootless launch — any host-user-readable file handed
// into the container.
func readStagedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- the launch's own staged copy of the contributor's config, and O_NOFOLLOW keeps the read inside it
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (%s); refusing to read it out of the stage", path, fi.Mode().Type())
	}
	if fi.Size() > maxBytes {
		return nil, fmt.Errorf("%s is %d bytes, past the %d-byte cap on staged reads", path, fi.Size(), maxBytes)
	}
	// LimitReader caps the read even if the file grows after the fstat.
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s grew past the %d-byte cap during the read", path, maxBytes)
	}
	return data, nil
}
