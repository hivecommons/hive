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
	// SourceStatfsWalk is bytes from statfs (which describes the filesystem
	// the mount lives on) and files from a walk of this hive's own tree. It
	// is the measurement for a network mount, where statfs inodes count every
	// export on the server (see MeasureUsage).
	SourceStatfsWalk = "statfs+walk"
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
	// Network is true when root is on a network filesystem (NFS or SMB).
	// statfs there describes the exported filesystem, which a server may
	// share between many exports, so UsedInodes is not this hive's file
	// count.
	Network bool
}

// maxInt64 bounds the statfs arithmetic. Some network exports report totals or
// inode counts at or above 2^63 (an 8 EiB NFS export is exactly 2^63 bytes),
// which wrap to a negative int64 when multiplied out block by block.
const maxInt64 = int64(^uint64(0) >> 1)

// satMul is a*b saturated at maxInt64 instead of wrapping.
func satMul(a, b uint64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a > uint64(maxInt64)/b {
		return maxInt64
	}
	return int64(a * b) // #nosec G115 -- satMul proved a*b <= maxInt64 above
}

// satSub is total-free, never negative and never past maxInt64.
func satSub(total, free uint64) int64 {
	if free >= total {
		return 0
	}
	d := total - free
	if d > uint64(maxInt64) {
		return maxInt64
	}
	return int64(d) // #nosec G115 -- satSub proved d <= maxInt64 above
}

// isNetworkFS reports whether a statfs filesystem type is a network mount,
// where statfs statistics belong to the server rather than to the mount.
func isNetworkFS(t uint32) bool {
	switch t {
	case unix.NFS_SUPER_MAGIC, unix.SMB_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC:
		return true
	}
	return false
}

// statfs is a seam for tests.
var statfs = func(path string) (fsStat, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return fsStat{}, err
	}
	bsize := uint64(st.Bsize) //nolint:gosec // block size is positive
	used := satSub(st.Blocks, st.Bfree)
	return fsStat{
		TotalBytes: satMul(st.Blocks, bsize),
		UsedBytes:  satMul(uint64(used), bsize), //nolint:gosec // satSub is non-negative
		UsedInodes: satSub(st.Files, st.Ffree),
		Network:    isNetworkFS(uint32(st.Type)), //nolint:gosec // fs magic is 32 bits
	}, nil
}

// MeasureUsage sizes root. On CephFS it reads the recursive xattrs. On a
// local volume it uses statfs (used blocks and inodes), which costs nothing.
// On a network mount it takes the bytes from statfs but counts this hive's own
// tree for the file count: statfs inodes on NFS/SMB describe the exported
// filesystem, and one server can export many PVCs from the same filesystem, so
// every hive on it would report the same count and trip the file guard
// together. Only when statfs fails does it walk for both. Capacity comes from
// capacityOverride, then the CephFS quota, then statfs.
func MeasureUsage(root string, capacityOverride, maxFiles int64, now time.Time) (Usage, error) {
	u := Usage{MeasuredAt: now}
	st, stErr := statfs(root)
	switch b, ok := xattrInt(root, xattrRBytes); {
	case ok:
		files, _ := xattrInt(root, xattrRFiles)
		subdirs, _ := xattrInt(root, xattrRSubdirs)
		u.Bytes, u.Files, u.Source = b, files+subdirs, SourceCephFS
	case stErr == nil && !st.Network:
		u.Bytes, u.Files, u.Source = st.UsedBytes, st.UsedInodes, SourceStatfs
	case stErr == nil:
		files, partial, ok := countTree(root, maxFiles)
		u.Bytes, u.Files, u.Partial, u.Source = st.UsedBytes, files, partial, SourceStatfsWalk
		if !ok {
			// A failed walk must not read as an empty volume: fall back to
			// the shared count, which can only over-report.
			u.Files, u.Partial, u.Source = st.UsedInodes, false, SourceStatfs
		}
	default:
		if err := walkUsage(root, maxFiles, &u); err != nil {
			return u, err
		}
	}
	u.CapacityBytes = capacityOverride
	if u.CapacityBytes <= 0 {
		if q, ok := xattrInt(root, xattrQuota); ok && q > 0 {
			u.CapacityBytes = q
		} else if stErr == nil && st.TotalBytes > 0 {
			u.CapacityBytes = st.TotalBytes
		}
	}
	if u.CapacityBytes > 0 {
		u.Percent = float64(u.Bytes) * percentScale / float64(u.CapacityBytes)
	}
	return u, nil
}

var errWalkCap = errors.New("walk cap reached")

// countTree counts the entries (files, links and directories) at or below
// root, stopping after maxFiles. It is the file-count measurement for a
// network mount, where the hive's own tree is the only thing CRI-O relabels.
// ok is false when the root could not be read at all.
func countTree(root string, maxFiles int64) (files int64, partial, ok bool) {
	started := false
	err := filepath.WalkDir(root, func(_ string, _ fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are skipped, not fatal
		}
		started = true
		files++
		if maxFiles > 0 && files >= maxFiles {
			partial = true
			return errWalkCap
		}
		return nil
	})
	if !started {
		return 0, false, false
	}
	if err != nil && !errors.Is(err, errWalkCap) {
		return 0, false, false
	}
	return files, partial, true
}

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
