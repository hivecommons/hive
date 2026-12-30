package hivenews

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func sampleEdition(date string, merged int) Edition {
	day, err := ParseDay(date)
	if err != nil {
		panic(err)
	}
	return Build(Facts{
		Date:        date,
		WindowStart: day,
		WindowEnd:   day.Add(24 * time.Hour),
		GeneratedAt: day.Add(25 * time.Hour),
		Merged: []MergedEntry{
			{Repo: "acme/widget", Number: 1, Title: "🐛 Fix", MergedAt: day.Add(time.Hour)},
			{Repo: "acme/widget", Number: 2, Title: "🐛 Fix", MergedAt: day.Add(2 * time.Hour)},
		}[:merged],
		IsPublic: func(string) bool { return true },
	})
}

func TestStorePublishLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	day := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	ed := sampleEdition("2026-12-30", 2)

	if err := s.Publish(ed); err != nil {
		t.Fatalf("publish: %v", err)
	}
	// The file lands at hive-news/YYYY/MM/DD.json under the store's root.
	want := filepath.Join(dir, "2026", "12", "30.json")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("edition file missing at %s: %v", want, err)
	}
	got, ok := s.Load(day)
	if !ok {
		t.Fatal("load after publish: not found")
	}
	if got.Date != ed.Date || got.GeneratedFrom != ed.GeneratedFrom || len(got.Stories) != len(ed.Stories) {
		t.Errorf("round trip drifted: got %+v want %+v", got, ed)
	}
	if !s.Has(day) {
		t.Error("Has must report the published day")
	}
}

// A published edition never changes: a second Publish refuses, and the
// file on disk keeps its first content.
func TestStorePublishIsImmutable(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	day := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	if err := s.Publish(sampleEdition("2026-12-30", 2)); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	before, err := os.ReadFile(s.DayPath(day))
	if err != nil {
		t.Fatal(err)
	}
	err = s.Publish(sampleEdition("2026-12-30", 1))
	if err != ErrAlreadyPublished {
		t.Fatalf("second publish error = %v, want ErrAlreadyPublished", err)
	}
	after, err := os.ReadFile(s.DayPath(day))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("a published edition must never change on disk")
	}
}

func TestStoreArchiveListsNewestFirstWithCounts(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	for _, date := range []string{"2026-12-28", "2026-12-30", "2026-12-29"} {
		if err := s.Publish(sampleEdition(date, 2)); err != nil {
			t.Fatalf("publish %s: %v", date, err)
		}
	}
	days := s.Archive()
	if len(days) != 3 {
		t.Fatalf("archive days = %d, want 3", len(days))
	}
	if days[0].Date != "2026-12-30" || days[1].Date != "2026-12-29" || days[2].Date != "2026-12-28" {
		t.Errorf("archive order = %v, want newest first", days)
	}
	top := days[0]
	if top.Headline == "" {
		t.Error("each archive day must carry its lead headline")
	}
	if top.Merged != 2 || top.Stories != 1 || top.Items != 2 {
		t.Errorf("archive counts = %+v, want merged 2 stories 1 items 2", top)
	}
}

// A directory the store cannot read yields an empty list, not an error.
func TestStoreArchiveMissingDir(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "nope"))
	if days := s.Archive(); days != nil {
		t.Errorf("archive = %v, want nil for a missing directory", days)
	}
}

// An empty directory keeps everything in memory: no file is written, Load
// misses, the archive is empty.
func TestStoreMemoryOnly(t *testing.T) {
	s := NewStore("")
	ed := sampleEdition("2026-12-30", 2)
	if err := s.Publish(ed); err != nil {
		t.Fatalf("memory-only publish must be a no-op, got %v", err)
	}
	if _, ok := s.Load(time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)); ok {
		t.Error("memory-only store must not load")
	}
	if days := s.Archive(); days != nil {
		t.Errorf("memory-only archive = %v, want nil", days)
	}
}

func TestStoreSkipsUnreadableAndForeignFiles(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	if err := s.Publish(sampleEdition("2026-12-30", 2)); err != nil {
		t.Fatal(err)
	}
	// A stray file in the tree must not break or enter the list.
	month := filepath.Join(dir, "2026", "12")
	if err := os.MkdirAll(month, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(month, "notes.txt"), []byte("not an edition"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(month, "99.json"), []byte("not a date"), 0o644); err != nil {
		t.Fatal(err)
	}
	days := s.Archive()
	if len(days) != 1 || days[0].Date != "2026-12-30" {
		t.Errorf("archive = %+v, want only the published day", days)
	}
}

func TestParseDayAndDayNumber(t *testing.T) {
	if _, err := ParseDay("2026-12-30"); err != nil {
		t.Errorf("valid date rejected: %v", err)
	}
	for _, bad := range []string{"2026-13-01", "26-12-30", "2026/12/30", "2026-12-30x", "", "2026-12-3"} {
		if _, err := ParseDay(bad); err == nil {
			t.Errorf("ParseDay(%q) accepted an invalid date", bad)
		}
	}
	day := time.Date(2026, 12, 30, 15, 45, 0, 0, time.UTC)
	if got := DayNumber(day); got != "2026-12-30" {
		t.Errorf("DayNumber = %q", got)
	}
	if got := UTCDay(day); !got.Equal(time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("UTCDay = %v", got)
	}
}
