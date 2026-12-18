//go:build !linux

package github

import (
	"io/fs"
	"time"
)

// settledAt falls back to mtime off Linux (dev builds), where the ctime field
// is not portable. The production target is Linux: settled_time_linux.go.
func settledAt(fi fs.FileInfo) time.Time { return fi.ModTime() }
