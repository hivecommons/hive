//go:build !unix

package hivectl

import (
	"fmt"
	"io"
	"os"
)

// readStagedFile off unix (dev/Windows builds): O_NOFOLLOW/O_NONBLOCK are
// not portable, so approximate with an Lstat type check before the open and
// the same post-open fstat type/size checks, readUntrustedFile's shape. The
// production target is Linux, which uses relay_staged_read_unix.go; see
// that file for why the staged tree's files are read without following
// symlinks (#27216).
func readStagedFile(path string, maxBytes int64) ([]byte, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (%s); refusing to read it out of the stage", path, lfi.Mode().Type())
	}
	f, err := os.Open(path) // #nosec G304 -- the launch's own staged copy of the contributor's config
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
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s grew past the %d-byte cap during the read", path, maxBytes)
	}
	return data, nil
}
