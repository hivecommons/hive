package datajanitor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

func newVenvSelector(t *testing.T, s Settings) *selector {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(s.DataRoot)
	if err != nil {
		t.Fatalf("resolve data root: %v", err)
	}
	return &selector{
		s:            s,
		rootResolved: resolved,
		now:          time.Now(),
		warn:         func(string, ...any) {},
	}
}

func venvSettings(t *testing.T, maxEntries int, maxBytes int64, retention time.Duration) Settings {
	t.Helper()
	dataRoot := t.TempDir()
	s := DefaultSettings(dataRoot)
	s.VenvCacheDir = filepath.Join(dataRoot, "cache", "sandbox-venvs")
	s.VenvCacheMaxEntries = maxEntries
	s.VenvCacheMaxBytes = maxBytes
	s.VenvCacheRetention = retention
	if err := os.MkdirAll(s.VenvCacheDir, 0o770); err != nil {
		t.Fatal(err)
	}
	return s
}

// makeVenvEntry writes one cache entry with one 100-byte file and stamps its
// directory mtime, which is the executor's last-use signal.
func makeVenvEntry(t *testing.T, root, name string, mod time.Time) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "python"), make([]byte, 100), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, mod, mod); err != nil {
		t.Fatal(err)
	}
	return dir
}

func selectVenv(t *testing.T, sel *selector) []string {
	t.Helper()
	var out []string
	sel.selectVenvCache(context.Background(), func(c candidate) {
		out = append(out, filepath.Base(c.path))
	})
	return out
}

// TestVenvCacheLRUEvictsOnlyAboveEntryCap: five entries, cap three -> the two
// least-recently-used go, the newest three stay.
func TestVenvCacheLRUEvictsOnlyAboveEntryCap(t *testing.T) {
	s := venvSettings(t, 3, 0, 0)
	base := time.Now().Add(-time.Hour)
	var paths []string
	for i := 0; i < 5; i++ {
		paths = append(paths, makeVenvEntry(t, s.VenvCacheDir, "e"+itoaTest(i), base.Add(time.Duration(i)*time.Minute)))
	}
	got := selectVenv(t, newVenvSelector(t, s))
	if len(got) != 2 || got[0] != "e0" || got[1] != "e1" {
		t.Fatalf("evicted = %v, want [e0 e1]", got)
	}

	// Under the cap nothing is touched.
	s2 := venvSettings(t, 5, 0, 0)
	for i := 0; i < 5; i++ {
		makeVenvEntry(t, s2.VenvCacheDir, "e"+itoaTest(i), base.Add(time.Duration(i)*time.Minute))
	}
	if got := selectVenv(t, newVenvSelector(t, s2)); len(got) != 0 {
		t.Fatalf("evicted %v below the cap, want none", got)
	}
}

// TestVenvCacheLRUSkipsLiveEntry: an entry a running kick is using counts
// toward the cache but is never evicted; the next oldest goes instead.
func TestVenvCacheLRUSkipsLiveEntry(t *testing.T) {
	s := venvSettings(t, 3, 0, 0)
	base := time.Now().Add(-time.Hour)
	var paths []string
	for i := 0; i < 5; i++ {
		paths = append(paths, makeVenvEntry(t, s.VenvCacheDir, "e"+itoaTest(i), base.Add(time.Duration(i)*time.Minute)))
	}
	sandbox.MarkActive(paths[0])
	defer sandbox.ClearActive(paths[0])

	got := selectVenv(t, newVenvSelector(t, s))
	if len(got) != 2 || got[0] != "e1" || got[1] != "e2" {
		t.Fatalf("evicted = %v, want [e1 e2] with e0 live", got)
	}
}

// TestVenvCacheByteCapAndRetention covers the other two eviction triggers.
func TestVenvCacheByteCapAndRetention(t *testing.T) {
	s := venvSettings(t, 0, 350, 0)
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 5; i++ {
		makeVenvEntry(t, s.VenvCacheDir, "e"+itoaTest(i), base.Add(time.Duration(i)*time.Minute))
	}
	if got := selectVenv(t, newVenvSelector(t, s)); len(got) != 2 || got[0] != "e0" || got[1] != "e1" {
		t.Fatalf("byte-cap evicted = %v, want [e0 e1]", got)
	}

	s2 := venvSettings(t, 0, 0, time.Hour)
	now := time.Now()
	makeVenvEntry(t, s2.VenvCacheDir, "old", now.Add(-2*time.Hour))
	makeVenvEntry(t, s2.VenvCacheDir, "new", now)
	if got := selectVenv(t, newVenvSelector(t, s2)); len(got) != 1 || got[0] != "old" {
		t.Fatalf("retention evicted = %v, want [old]", got)
	}
}

func itoaTest(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

// TestSelectVenvCacheEdgeInputs covers the rule's guards: no cache dir, a
// missing dir, a dir that is a file, stray non-directory entries and a
// cancelled context.
func TestSelectVenvCacheEdgeInputs(t *testing.T) {
	if got := selectVenv(t, newVenvSelector(t, Settings{DataRoot: t.TempDir()})); len(got) != 0 {
		t.Fatalf("empty cache dir selected %v", got)
	}

	missing := DefaultSettings(t.TempDir())
	missing.VenvCacheDir = filepath.Join(missing.DataRoot, "cache", "missing")
	if got := selectVenv(t, newVenvSelector(t, missing)); len(got) != 0 {
		t.Fatalf("missing cache dir selected %v", got)
	}

	asFile := DefaultSettings(t.TempDir())
	asFile.VenvCacheDir = filepath.Join(asFile.DataRoot, "cache-file")
	if err := os.MkdirAll(filepath.Dir(asFile.VenvCacheDir), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(asFile.VenvCacheDir, []byte("x"), 0o660); err != nil {
		t.Fatal(err)
	}
	if got := selectVenv(t, newVenvSelector(t, asFile)); len(got) != 0 {
		t.Fatalf("file cache dir selected %v", got)
	}

	s := venvSettings(t, 0, 0, 0)
	makeVenvEntry(t, s.VenvCacheDir, "entry", time.Now())
	if err := os.WriteFile(filepath.Join(s.VenvCacheDir, "stray"), []byte("x"), 0o660); err != nil {
		t.Fatal(err)
	}
	if got := selectVenv(t, newVenvSelector(t, s)); len(got) != 0 {
		t.Fatalf("stray file or under-cap entry selected %v", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var emitted []string
	newVenvSelector(t, s).selectVenvCache(ctx, func(c candidate) { emitted = append(emitted, c.path) })
	if len(emitted) != 0 {
		t.Fatalf("cancelled run selected %v", emitted)
	}
}
