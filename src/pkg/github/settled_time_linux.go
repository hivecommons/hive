//go:build linux

package github

import (
	"io/fs"
	"syscall"
	"time"
)

// settledAt returns when a settled request file reached its current name: the
// later of its mtime and ctime. Renaming a request aside (".failed",
// ".denied", ...) keeps the agent's original mtime but bumps the inode's
// ctime, so the ctime is what starts SettledRequestTTL for a quarantined file.
func settledAt(fi fs.FileInfo) time.Time {
	t := fi.ModTime()
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if c := time.Unix(int64(st.Ctim.Sec), int64(st.Ctim.Nsec)); c.After(t) {
			t = c
		}
	}
	return t
}
