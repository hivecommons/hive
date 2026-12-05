package datajanitor

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSubdirMountInMountinfo(t *testing.T) {
	const data = `garbage
36 25 8:1 / /data rw,relatime - ext4 /dev/sda rw
37 25 8:1 /var/lib/local\040path /data\040space rw shared:1 master:2 - ext4 /dev/sda rw
38 25 8:1 /a\134b /data\134dir rw - ext4 /dev/sda rw
39 25 8:1 /sub /stack rw - ext4 /dev/sda rw
40 25 8:1 / /stack rw - ext4 /dev/sda rw
41 25 8:1 /sub /invalid rw - ext4
`
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/data", false},
		{"/data space", true},
		{`/data\dir`, true},
		{"/stack", false},
		{"/invalid", false},
		{"/data space/child", false},
	} {
		if got := subdirMountInMountinfo(data, tc.path); got != tc.want {
			t.Errorf("mount %q: got %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestMeasureUsageSubdirMount(t *testing.T) {
	old := getxattr
	getxattr = func(string, string, []byte) (int, error) { return 0, errors.New("no xattr") }
	t.Cleanup(func() { getxattr = old })
	stubStatfs(t, fsStat{TotalBytes: 10000, UsedBytes: 9000, UsedInodes: 5000000, Shared: true, SubdirMount: true})
	root := t.TempDir()
	write(t, filepath.Join(root, "file"), "12345")
	write(t, filepath.Join(root, "dir", "file"), "123")
	wantBytes := allocatedBytes(t, filepath.Join(root, "file")) + allocatedBytes(t, filepath.Join(root, "dir", "file"))
	capacity := wantBytes + 100

	u, err := MeasureUsage(root, 0, 0, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if u.Source != SourceStatfsWalk || u.Files != 4 || u.Bytes != wantBytes || u.CapacityBytes != 0 || u.Percent != 0 || !u.SharedFS || u.RelabelApplies {
		t.Fatalf("usage = %+v", u)
	}
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	linked, err := MeasureUsage(link, 0, 0, testNow)
	if err != nil || linked.Files != u.Files || linked.Bytes != u.Bytes || linked.Partial {
		t.Fatalf("symlinked root usage = %+v, err = %v; want %+v", linked, err, u)
	}
	u, err = MeasureUsage(root, capacity, 0, testNow)
	if err != nil || u.CapacityBytes != capacity || u.Percent != float64(wantBytes)*percentScale/float64(capacity) {
		t.Fatalf("override usage = %+v, err = %v", u, err)
	}
	u, err = MeasureUsage(root, capacity, 2, testNow)
	if err != nil || !u.Partial || u.Files != 2 || u.Bytes > wantBytes {
		t.Fatalf("bounded usage = %+v, err = %v", u, err)
	}
	u, err = MeasureUsage(filepath.Join(root, "missing"), 100, 0, testNow)
	if err != nil || u.FileGuard != FileGuardNotApplicable || u.Files != 0 || u.Bytes != 0 || u.Percent != 0 {
		t.Fatalf("unreadable usage = %+v, err = %v", u, err)
	}
}

func allocatedBytes(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Blocks * 512
}

func TestCountTreeAllocatedBytesAndHardLinks(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("data"); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 30); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(root, "c")); err != nil {
		t.Fatal(err)
	}
	want := allocatedBytes(t, path)
	if want >= 1<<30 {
		t.Fatal("test filesystem did not create a sparse file")
	}
	bytes, files, partial, ok := countTree(root, 0, 0, true)
	if !ok || partial || files != 4 || bytes != want {
		t.Fatalf("countTree = %d bytes, %d files, partial=%v, ok=%v; want %d bytes, 4 files", bytes, files, partial, ok, want)
	}
	bytes, files, partial, ok = countTree(root, 3, 0, true)
	if !ok || !partial || files != 3 || bytes != want {
		t.Fatalf("bounded countTree = %d bytes, %d files, partial=%v, ok=%v; want %d bytes, 3 files", bytes, files, partial, ok, want)
	}
	bytes, files, partial, ok = countTree(root, 0, 0, false)
	if !ok || partial || files != 4 || bytes != 0 {
		t.Fatalf("file-only countTree = %d bytes, %d files, partial=%v, ok=%v", bytes, files, partial, ok)
	}
}
