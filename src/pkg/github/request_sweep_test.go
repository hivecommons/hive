package github

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Settled files in a sticky request queue can only be removed by the hive,
// so SweepSettledRequestFiles must remove every settled kind once it is older
// than the TTL and leave fresh results, pending requests and dirs alone.
func TestSweepSettledRequestFiles(t *testing.T) {
	ttl := SettledRequestTTL
	// settledAt takes the later of mtime and ctime, and on Linux Chtimes
	// bumps the ctime to the real clock. Sweep from a "now" far enough ahead
	// that every planted mtime is after that ctime, so mtime decides.
	now := time.Now().Add(ttl + 2*time.Minute)
	old := now.Add(-ttl - time.Minute)
	fresh := now.Add(-ttl + time.Minute)

	cases := []struct {
		name  string
		mtime time.Time
		dir   bool
		kept  bool
	}{
		{"a-1.result.json", old, false, false},
		{"a-2.json.failed", old, false, false},
		{"a-3.json.rejected", old, false, false},
		{"a-4.json.bad", old, false, false},
		{"a-5.json.denied", old, false, false},
		{"a-6.result.json", fresh, false, true},
		{"a-7.json.denied", fresh, false, true},
		{"a-8.json", old, false, true},
		{"a-9.json.tmp123", old, false, true},
		{"sub.result.json", old, true, true},
	}
	dir := t.TempDir()
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name)
		if tc.dir {
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, tc.mtime, tc.mtime); err != nil {
			t.Fatal(err)
		}
	}

	SweepSettledRequestFiles(nil, dir, ttl, now)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := os.Stat(filepath.Join(dir, tc.name))
			if kept := err == nil; kept != tc.kept {
				t.Errorf("kept=%v, want %v (err=%v)", kept, tc.kept, err)
			}
		})
	}
}

// Renaming a request aside keeps its old mtime; on Linux the rename bumps the
// ctime, and the sweep must measure the TTL from that, so a request
// quarantined at the 24h retry horizon is not removed on the next pass.
func TestSweepSettledRequestFiles_RenamedAsideKept(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("settle time comes from ctime only on linux")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "a-1.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * SettledRequestTTL)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p, p+".failed"); err != nil {
		t.Fatal(err)
	}

	SweepSettledRequestFiles(nil, dir, SettledRequestTTL, time.Now())

	if _, err := os.Stat(p + ".failed"); err != nil {
		t.Fatalf("freshly quarantined request with old mtime was swept: %v", err)
	}
	// Once a full TTL has passed since the rename, it goes.
	SweepSettledRequestFiles(nil, dir, SettledRequestTTL, time.Now().Add(SettledRequestTTL+time.Minute))
	if _, err := os.Stat(p + ".failed"); !os.IsNotExist(err) {
		t.Fatalf("quarantined request kept past TTL: %v", err)
	}
}

// A missing queue is not an error: the sweep runs before the dir may exist.
func TestSweepSettledRequestFiles_MissingDir(t *testing.T) {
	SweepSettledRequestFiles(nil, filepath.Join(t.TempDir(), "absent"), SettledRequestTTL, time.Now())
}
