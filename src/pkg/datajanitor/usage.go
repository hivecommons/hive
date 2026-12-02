package datajanitor

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Usage is the size of the data volume at one point in time.
type Usage struct {
	Bytes         int64   `json:"bytes"`
	Files         int64   `json:"files"`
	CapacityBytes int64   `json:"capacity_bytes,omitempty"`
	Percent       float64 `json:"percent,omitempty"`
	// FilesPercent is Files as a share of the file-count guard; zero when
	// that guard is disabled.
	FilesPercent float64   `json:"files_percent,omitempty"`
	Source       string    `json:"source"`            // "cephfs", "statfs" or "walk"
	Partial      bool      `json:"partial,omitempty"` // walk stopped at the file cap
	MeasuredAt   time.Time `json:"measured_at"`
}

// Usage sources.
const (
	SourceCephFS = "cephfs"
	SourceStatfs = "statfs"
	SourceWalk   = "walk"
)

// CephFS exposes recursive statistics as virtual xattrs on every directory,
// so the whole volume is measured with a couple of reads instead of a walk.
const (
	xattrRBytes   = "ceph.dir.rbytes"
	xattrRFiles   = "ceph.dir.rfiles"
	xattrRSubdirs = "ceph.dir.rsubdirs"
	xattrQuota    = "ceph.quota.max_bytes"
	xattrBufSize  = 64
	percentScale  = 100
)

// xattrInt reads a numeric xattr. getxattr is a seam for tests.
var getxattr = unix.Getxattr

func xattrInt(path, name string) (int64, bool) {
	buf := make([]byte, xattrBufSize)
	n, err := getxattr(path, name, buf)
	if err != nil || n <= 0 {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(buf[:n])), 10, 64)
	return v, err == nil
}

// fsStat is the part of statfs the janitor uses.
type fsStat struct {
	TotalBytes, UsedBytes, UsedInodes int64
}

// statfs is a seam for tests.
var statfs = func(path string) (fsStat, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return fsStat{}, err
	}
	bsize := int64(st.Bsize) //nolint:gosec // block size fits in int64
	return fsStat{
		TotalBytes: int64(st.Blocks) * bsize,          //nolint:gosec // block counts fit in int64
		UsedBytes:  int64(st.Blocks-st.Bfree) * bsize, //nolint:gosec // block counts fit in int64
		UsedInodes: int64(st.Files) - int64(st.Ffree), //nolint:gosec // inode counts fit in int64
	}, nil
}

// MeasureUsage sizes root. On CephFS it reads the recursive xattrs. Anywhere
// else it uses statfs (used blocks and inodes of the volume holding root),
// which costs nothing; only when statfs fails does it walk the tree, stopping
// after maxFiles entries. Capacity comes from capacityOverride, then the
// CephFS quota, then statfs.
func MeasureUsage(root string, capacityOverride, maxFiles int64, now time.Time) (Usage, error) {
	u := Usage{MeasuredAt: now}
	st, stErr := statfs(root)
	switch b, ok := xattrInt(root, xattrRBytes); {
	case ok:
		files, _ := xattrInt(root, xattrRFiles)
		subdirs, _ := xattrInt(root, xattrRSubdirs)
		u.Bytes, u.Files, u.Source = b, files+subdirs, SourceCephFS
	case stErr == nil:
		u.Bytes, u.Files, u.Source = st.UsedBytes, st.UsedInodes, SourceStatfs
	default:
		if err := walkUsage(root, maxFiles, &u); err != nil {
			return u, err
		}
	}
	u.CapacityBytes = capacityOverride
	if u.CapacityBytes <= 0 {
		if q, ok := xattrInt(root, xattrQuota); ok && q > 0 {
			u.CapacityBytes = q
		} else if stErr == nil {
			u.CapacityBytes = st.TotalBytes
		}
	}
	if u.CapacityBytes > 0 {
		u.Percent = float64(u.Bytes) * percentScale / float64(u.CapacityBytes)
	}
	return u, nil
}

var errWalkCap = errors.New("walk cap reached")

func walkUsage(root string, maxFiles int64, u *Usage) error {
	u.Source = SourceWalk
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are skipped, not fatal
		}
		u.Files++
		if maxFiles > 0 && u.Files >= maxFiles {
			u.Partial = true
			return errWalkCap
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				u.Bytes += info.Size()
			}
		}
		return nil
	})
	if errors.Is(err, errWalkCap) {
		return nil
	}
	return err
}

// treeSize returns the bytes held by regular files and the number of entries
// (files, links and directories) at or below path, without following links.
func treeSize(path string) (bytes, files, dirs int64) {
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			dirs++
			return nil
		}
		files++
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				bytes += info.Size()
			}
		}
		return nil
	})
	return bytes, files, dirs
}
