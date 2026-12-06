package datajanitor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
	Partial      bool      `json:"partial,omitempty"` // walk stopped at the file cap or time budget
	MeasuredAt   time.Time `json:"measured_at"`
	// SharedFS is true when statfs describes a host filesystem shared with
	// other projects rather than a dedicated data volume.
	SharedFS bool `json:"shared_fs,omitempty"`
	// RelabelApplies indicates that per-file pod-start relabeling is relevant
	// for a CephFS or network mount, or a dedicated volume under Kubernetes.
	RelabelApplies bool `json:"relabel_applies,omitempty"`
	// FileGuard is set when the file-count guard cannot be evaluated and is
	// skipped; Files is then not meaningful.
	FileGuard string `json:"file_guard,omitempty"`
}

// FileGuardNotApplicable is the FileGuard status when the filesystem is
// shared with the host and the data tree could not be counted.
const FileGuardNotApplicable = "filesystem shared; file guard not applicable"

// WalkBudget bounds how long the data-tree file count may run, so a shared
// host disk with millions of files cannot stall every guard check.
const WalkBudget = 20 * time.Second

// walkClockEvery is how many entries pass between time-budget checks.
const walkClockEvery = 1024

// inKubernetes is a seam for tests.
var inKubernetes = func() bool { return os.Getenv("KUBERNETES_SERVICE_HOST") != "" }

// Usage sources.
const (
	SourceCephFS = "cephfs"
	SourceStatfs = "statfs"
	SourceWalk   = "walk"
	// SourceStatfsWalk counts files by walking the data tree. Bytes come
	// from statfs except on a bind-mounted subdirectory, where they are
	// also counted by the walk.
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
	// Shared is true when root is not its own mount (same st_dev as its
	// parent directory), so statfs describes a filesystem shared with
	// everything else on the host.
	Shared bool
	// SubdirMount is a mount rooted below the underlying filesystem root.
	SubdirMount bool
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
	subdirMount := isSubdirMount(path)
	return fsStat{
		Shared:      subdirMount || !isOwnMount(path),
		SubdirMount: subdirMount,
		TotalBytes:  satMul(st.Blocks, bsize),
		UsedBytes:   satMul(uint64(used), bsize), //nolint:gosec // satSub is non-negative
		UsedInodes:  satSub(st.Files, st.Ffree),
		Network:     isNetworkFS(uint32(st.Type)), //nolint:gosec // fs magic is 32 bits
	}, nil
}

// isOwnMount reports whether path is the root of its own filesystem, by
// comparing its device with its parent's. When either cannot be read it
// answers true, which keeps the whole-filesystem count.
func isOwnMount(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil || abs == filepath.Dir(abs) {
		return true
	}
	a, errA := os.Stat(abs)
	b, errB := os.Stat(filepath.Dir(abs))
	if errA != nil || errB != nil {
		return true
	}
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	if !okA || !okB {
		return true
	}
	return sa.Dev != sb.Dev
}

// isSubdirMount identifies mounts rooted below the filesystem root.
func isSubdirMount(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	return subdirMountInMountinfo(string(data), abs)
}

func subdirMountInMountinfo(data, path string) bool {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	subdir := false
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		separator := 6
		for separator < len(fields) && fields[separator] != "-" {
			separator++
		}
		if separator+3 >= len(fields) || unescape.Replace(fields[4]) != path {
			continue
		}
		subdir = unescape.Replace(fields[3]) != "/"
	}
	return subdir
}

// MeasureUsage sizes root using CephFS recursive xattrs when available.
// Otherwise it uses statfs for dedicated local volumes, and a bounded tree
// walk for file counts on shared and network filesystems. Bind-mounted
// subdirectories also need tree bytes, since statfs describes the host disk.
// Capacity comes from the override, CephFS quota, or a suitable statfs total.
func MeasureUsage(root string, capacityOverride, maxFiles int64, now time.Time) (Usage, error) {
	u := Usage{MeasuredAt: now}
	st, stErr := statfs(root)
	switch b, ok := xattrInt(root, xattrRBytes); {
	case ok:
		files, _ := xattrInt(root, xattrRFiles)
		subdirs, _ := xattrInt(root, xattrRSubdirs)
		u.Bytes, u.Files, u.Source = b, files+subdirs, SourceCephFS
	case stErr == nil && !st.Network && !st.Shared && !st.SubdirMount:
		u.Bytes, u.Files, u.Source = st.UsedBytes, st.UsedInodes, SourceStatfs
	case stErr == nil:
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		bytes, files, partial, ok := countTree(root, maxFiles, WalkBudget, st.SubdirMount)
		u.Bytes, u.Files, u.Partial, u.Source = st.UsedBytes, files, partial, SourceStatfsWalk
		if st.SubdirMount {
			u.Bytes = bytes
		}
		u.SharedFS = (st.Shared || st.SubdirMount) && !st.Network
		switch {
		case ok:
		case st.SubdirMount || (st.Shared && !st.Network):
			// Never use the host-wide count for an unreadable data tree.
			u.Files, u.Partial, u.FileGuard = 0, false, FileGuardNotApplicable
		default:
			// A failed walk must not read as an empty volume: fall back to
			// the shared count, which can only over-report.
			u.Files, u.Partial, u.Source = st.UsedInodes, false, SourceStatfs
		}
	default:
		if err := walkUsage(root, maxFiles, &u); err != nil {
			return u, err
		}
	}
	u.RelabelApplies = u.Source == SourceCephFS || (stErr == nil && (st.Network || (!st.Shared && !st.SubdirMount && inKubernetes())))
	u.CapacityBytes = capacityOverride
	if u.CapacityBytes <= 0 {
		if q, ok := xattrInt(root, xattrQuota); ok && q > 0 {
			u.CapacityBytes = q
		} else if stErr == nil && !st.SubdirMount && st.TotalBytes > 0 {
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
// root, stopping after maxFiles entries or, when budget is positive, once it
// has elapsed (partial is then true). It is the file-count measurement for a
// network mount or a data directory on a shared filesystem. ok is false when
// the root could not be read at all.
func countTree(root string, maxFiles int64, budget time.Duration, countBytes bool) (bytes, files int64, partial, ok bool) {
	started := false
	deadline := time.Now().Add(budget)
	type inodeKey struct {
		dev uint64
		ino uint64
	}
	var seen map[inodeKey]struct{}
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			partial = true
			return nil // unreadable entries leave a lower-bound measurement
		}
		started = true
		files++
		if countBytes && d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				partial = true
			} else if st, ok := info.Sys().(*syscall.Stat_t); ok {
				duplicate := false
				if st.Nlink > 1 {
					key := inodeKey{dev: uint64(st.Dev), ino: st.Ino}
					_, duplicate = seen[key]
					if !duplicate {
						if seen == nil {
							seen = make(map[inodeKey]struct{})
						}
						seen[key] = struct{}{}
					}
				}
				if !duplicate {
					bytes += st.Blocks * 512
				}
			} else {
				partial = true
			}
		}
		// Entry limits apply even when a hard link contributed no bytes.
		if maxFiles > 0 && files >= maxFiles {
			partial = true
			return errWalkCap
		}
		if budget > 0 && files%walkClockEvery == 0 && time.Now().After(deadline) {
			partial = true
			return errWalkCap
		}
		return nil
	})
	if !started {
		return 0, 0, false, false
	}
	if err != nil && !errors.Is(err, errWalkCap) {
		return 0, 0, false, false
	}
	return bytes, files, partial, true
}

func walkUsage(root string, maxFiles int64, u *Usage) error {
	u.Source = SourceWalk
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			u.Partial = true
			return nil // unreadable entries leave a lower-bound measurement
		}
		u.Files++
		if maxFiles > 0 && u.Files >= maxFiles {
			u.Partial = true
			return errWalkCap
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				u.Bytes += info.Size()
			} else {
				u.Partial = true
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
