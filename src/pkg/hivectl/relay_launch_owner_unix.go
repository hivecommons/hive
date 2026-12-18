//go:build unix

package hivectl

import (
	"io/fs"
	"os"
	"syscall"
)

// relayOwnedByCurrentUser reports whether the file belongs to the launching
// user: the Claude re-stage writes its temporary file only into a stage root
// this user owns (#22436).
func relayOwnedByCurrentUser(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st != nil && int(st.Uid) == os.Getuid()
}
