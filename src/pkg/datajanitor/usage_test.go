package datajanitor

import (
	"errors"
	"path/filepath"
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

	u, err := MeasureUsage(root, 0, 0, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if u.Source != SourceStatfsWalk || u.Files != 4 || u.Bytes != 8 || u.CapacityBytes != 0 || u.Percent != 0 || !u.SharedFS || u.RelabelApplies {
		t.Fatalf("usage = %+v", u)
	}
	u, err = MeasureUsage(root, 100, 0, testNow)
	if err != nil || u.CapacityBytes != 100 || u.Percent != 8 {
		t.Fatalf("override usage = %+v, err = %v", u, err)
	}
	u, err = MeasureUsage(root, 100, 2, testNow)
	if err != nil || !u.Partial || u.Files != 2 || u.Bytes > 8 {
		t.Fatalf("bounded usage = %+v, err = %v", u, err)
	}
	u, err = MeasureUsage(filepath.Join(root, "missing"), 100, 0, testNow)
	if err != nil || u.FileGuard != FileGuardNotApplicable || u.Files != 0 || u.Bytes != 0 || u.Percent != 0 {
		t.Fatalf("unreadable usage = %+v, err = %v", u, err)
	}
}
