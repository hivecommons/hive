package github

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Settled files in a sticky request queue can only be removed by the hive,
// so SweepSettledRequestFiles must remove every settled kind once it is older
// than the TTL and leave fresh results, pending requests and dirs alone.
func TestSweepSettledRequestFiles(t *testing.T) {
	now := time.Now()
	ttl := SettledRequestTTL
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

// A missing queue is not an error: the sweep runs before the dir may exist.
func TestSweepSettledRequestFiles_MissingDir(t *testing.T) {
	SweepSettledRequestFiles(nil, filepath.Join(t.TempDir(), "absent"), SettledRequestTTL, time.Now())
}
