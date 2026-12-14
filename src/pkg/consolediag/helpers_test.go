package consolediag

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClampHelpers(t *testing.T) {
	for _, tc := range []struct{ in, want int }{{-5, 0}, {0, 0}, {7, 7}, {math.MaxInt32, math.MaxInt32}, {math.MaxInt, math.MaxInt32}} {
		if got := clampClientCount(tc.in); got != tc.want {
			t.Errorf("clampClientCount(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
	if got := clampGapCount(math.MaxUint64); got != math.MaxInt32 {
		t.Errorf("clampGapCount(max) = %d", got)
	}
	for _, tc := range []struct {
		in, want int
		capped   bool
	}{{0, DefaultLines, false}, {-1, DefaultLines, false}, {5, 5, false}, {MaxLines + 1, MaxLines, true}} {
		if got, capped := ClampLines(tc.in); got != tc.want || capped != tc.capped {
			t.Errorf("ClampLines(%d) = %d,%v", tc.in, got, capped)
		}
	}
}

func TestNegativeClientGapCountIsRejected(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	s := newTestStore(t, t.TempDir(), c, Options{})
	if r := mustIngest(t, s, alice, []Entry{{Origin: OriginRelay, Gap: GapDropped, Count: -3}}); r.Rejected != 1 {
		t.Fatalf("negative count = %+v", r)
	}
	res := s.Read(Query{})
	if len(res.Lines) != 1 || res.Lines[0].GapReason != GapRejected {
		t.Fatalf("gap = %+v", res.Lines)
	}
}

func TestValidateCursor(t *testing.T) {
	if err := ValidateCursor("  "); err != nil {
		t.Fatal(err)
	}
	if err := ValidateCursor(encodeCursor(cursor{Before: 9})); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"zz", "7b7d", encodeCursor(cursor{})} {
		if err := ValidateCursor(bad); !errors.Is(err, errBadCursor) {
			t.Errorf("ValidateCursor(%q) = %v", bad, err)
		}
	}
}

func TestNotAvailable(t *testing.T) {
	res := NotAvailable(Query{Contributor: "bob"}, "no store", time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	if res.Status != StatusNotAvailable || res.Reason != "no store" || res.Complete() {
		t.Fatalf("not available = %+v", res)
	}
}

func TestStripControls(t *testing.T) {
	for in, want := range map[string]string{
		"plain\ttext":          "plain\ttext",
		"\x1b[31mred\x1b[0m":   "red",
		"a\nb\rc\x00d\x7fe":    "a b cde",
		"bell\x07 end\x1b":     "bell end",
		"tab\tand\nnewline ok": "tab\tand newline ok",
	} {
		if got := stripControls(in); got != want {
			t.Errorf("stripControls(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeLevelClipAndCut(t *testing.T) {
	for in, want := range map[string]string{"DEBUG": "debug", " warning ": "warn", "error": "error", "trace": ""} {
		if got := normalizeLevel(in); got != want {
			t.Errorf("normalizeLevel(%q) = %q", in, got)
		}
	}
	if got := clip("  abcdef  ", 3); got != "abc" {
		t.Errorf("clip = %q", got)
	}
	if got := clip(" ab ", 3); got != "ab" {
		t.Errorf("clip short = %q", got)
	}
	if got := cutUTF8("éé", 3); got != "é" {
		t.Errorf("cutUTF8 = %q", got)
	}
	if got := cutUTF8("ab", 5); got != "ab" {
		t.Errorf("cutUTF8 short = %q", got)
	}
	if got := cutUTF8("é", 1); got != "" {
		t.Errorf("cutUTF8 mid-rune = %q", got)
	}
}

func TestSegmentFirstID(t *testing.T) {
	if id, ok := segmentFirstID("/x/seg-000000000000002a.jsonl"); !ok || id != 42 {
		t.Fatalf("segmentFirstID = %d %v", id, ok)
	}
	if _, ok := segmentFirstID("/x/seg-nothex.jsonl"); ok {
		t.Fatal("non-hex name parsed")
	}
}

func TestRemoveDeadSegments(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	s := newTestStore(t, dir, c, Options{})
	_ = s.Close()
	for _, name := range []string{"seg-0000000000000001.jsonl", "seg-0000000000000010.jsonl", "seg-0000000000000020.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	s.evictedThrough = 0x10 - 1
	s.removeDeadSegmentsLocked()
	s.mu.Unlock()
	segs, err := s.segments()
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 2 || filepath.Base(segs[0]) != "seg-0000000000000010.jsonl" {
		t.Fatalf("segments after removal = %v", segs)
	}
	// A directory that has vanished is tolerated.
	_ = os.RemoveAll(dir)
	s.mu.Lock()
	s.removeDeadSegmentsLocked()
	s.mu.Unlock()
}

func TestOpenErrors(t *testing.T) {
	if _, err := Open(" ", Options{}); err == nil {
		t.Fatal("empty dir accepted")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(file, "sub"), Options{}); err == nil {
		t.Fatal("dir under a file accepted")
	}
}

func TestStoreDefaultClock(t *testing.T) {
	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if d := time.Since(s.now()); d < 0 || d > time.Minute {
		t.Fatalf("now drift %v", d)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSetSharingErrorsAndNoop(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	s := newTestStore(t, t.TempDir(), c, Options{})
	if err := s.SetSharing("alice", "i", "maybe"); err == nil {
		t.Fatal("unknown state accepted")
	}
	if err := s.SetSharing(" @ ", "i", SharingEnabled); err == nil {
		t.Fatal("empty contributor accepted")
	}
	if err := s.SetSharing("alice", "i", SharingEnabled); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour)
	if err := s.SetSharing("@Alice", "i", SharingEnabled); err != nil {
		t.Fatal(err)
	}
	if st := s.Read(Query{Contributor: "alice"}).ClientStates; len(st) != 1 || !st[0].Since.Equal(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("repeat state changed since: %+v", st)
	}
}

func TestPersistFailureKeepsMemory(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	s := newTestStore(t, dir, c, Options{})
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if f, err := os.Create(filepath.Join(dir, "probe")); err == nil {
		_ = f.Close()
		t.Skip("directory permissions not enforced (running as root)")
	}
	mustIngest(t, s, alice, lines("r1", "", 1, 2))
	res := s.Read(Query{})
	if res.LineCount != 2 || !strings.Contains(res.StorageError, "memory only") {
		t.Fatalf("persist failure = %d %q", res.LineCount, res.StorageError)
	}
}

type failWriter struct{ after int }

func (w *failWriter) Write(p []byte) (int, error) {
	if w.after <= 0 {
		return 0, errors.New("write failed")
	}
	w.after--
	return len(p), nil
}

func TestWritersReportErrors(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	s := newTestStore(t, t.TempDir(), c, Options{})
	mustIngest(t, s, alice, lines("r1", "", 1, 2))
	res := s.Read(Query{})
	h := HeaderOf("hive", Query{}, res)
	if err := WriteJSONL(&failWriter{}, h, res); err == nil {
		t.Fatal("header write error lost")
	}
	if err := WriteJSONL(&failWriter{after: 1}, h, res); err == nil {
		t.Fatal("line write error lost")
	}
	if err := WriteText(&failWriter{}, h, res); err == nil {
		t.Fatal("text write error lost")
	}
	var buf bytes.Buffer
	if err := WriteText(&buf, h, res); err != nil || !strings.Contains(buf.String(), "line 002") {
		t.Fatalf("text = %v %q", err, buf.String())
	}
}
