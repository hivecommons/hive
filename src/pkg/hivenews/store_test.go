package hivenews

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testEdition(date string, headlines ...string) *Edition {
	items := make([]Item, len(headlines))
	for i, h := range headlines {
		items[i] = Item{Repo: "org/repo", Number: i + 1, Kind: KindMerged, Title: h,
			At: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	}
	e, err := Build(BuildOptions{Date: date, GeneratedAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), Items: items})
	if err != nil {
		panic(err)
	}
	return e
}

func TestStorePublishLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	e := testEdition("2026-12-30", "✨ One story")
	if err := s.Publish(e); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got := s.List(); len(got) != 1 || got[0] != "2026-12-30" {
		t.Fatalf("List = %v, want [2026-12-30]", got)
	}
	loaded, err := s.Load("2026-12-30")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Date != "2026-12-30" || len(loaded.Stories) != 1 || loaded.Version != SchemaVersion {
		t.Fatalf("loaded edition = %+v", loaded)
	}
	// The file lives at hive-news/YYYY/MM/DD.json under the store root.
	path := filepath.Join(dir, "2026", "12", "30.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("edition file missing at %s: %v", path, err)
	}
}

func TestStorePublishIsWriteOnce(t *testing.T) {
	s := NewStore(t.TempDir())
	first := testEdition("2026-12-30", "✨ First headline")
	if err := s.Publish(first); err != nil {
		t.Fatalf("Publish first: %v", err)
	}
	second := testEdition("2026-12-30", "✨ Different headline")
	if err := s.Publish(second); !errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("second Publish err = %v, want ErrAlreadyPublished", err)
	}
	loaded, err := s.Load("2026-12-30")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Stories[0].Headline != "✨ First headline" {
		t.Fatalf("published edition was rewritten: %q", loaded.Stories[0].Headline)
	}
}

func TestStoreMemoryOnly(t *testing.T) {
	s := NewStore("")
	e := testEdition("2026-12-30", "✨ Story")
	if err := s.Publish(e); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if _, err := s.Load("2026-12-29"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing edition err = %v, want ErrNotExist", err)
	}
	if err := s.Publish(e); !errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("re-publish err = %v, want ErrAlreadyPublished", err)
	}
}

func TestStoreListNewestFirstAndSkipsJunk(t *testing.T) {
	dir := t.TempDir()
	for _, date := range []string{"2026-12-28", "2026-12-30", "2026-12-29"} {
		if err := NewStore(dir).Publish(testEdition(date, "✨ Story")); err != nil {
			t.Fatalf("Publish %s: %v", date, err)
		}
	}
	// Stray files that are not day JSON must not break the listing.
	os.MkdirAll(filepath.Join(dir, "2026", "notes"), 0o755)
	os.WriteFile(filepath.Join(dir, "2026", "12", "notes.json"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("x"), 0o644)
	got := NewStore(dir).List()
	want := []string{"2026-12-30", "2026-12-29", "2026-12-28"}
	if len(got) != 3 {
		t.Fatalf("List = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("List = %v, want %v", got, want)
		}
	}
}

func TestStoreRejectsBadDatesAndOnDemand(t *testing.T) {
	s := NewStore(t.TempDir())
	// Build itself rejects a non-YYYY-MM-DD date, so build a well-formed
	// edition and corrupt its date afterwards: this exercises Publish's
	// own gate, the one a hand-made or migrated edition file hits.
	bad := testEdition("2026-12-30", "✨ Story")
	bad.Date = "30-12-2026"
	if err := s.Publish(bad); err == nil {
		t.Fatal("Publish with non-YYYY-MM-DD date should fail")
	}
	onDemand := testEdition("2026-12-30", "✨ Story")
	onDemand.OnDemand = true
	if err := s.Publish(onDemand); err == nil {
		t.Fatal("Publish of an on-demand edition should fail")
	}
}

func TestStoreLoadsOlderSchemaEntries(t *testing.T) {
	// An edition file from before Sources/WhyItMatters existed still
	// loads, with the absent fields at zero values.
	dir := t.TempDir()
	path := filepath.Join(dir, "2026", "12", "30.json")
	os.MkdirAll(filepath.Dir(path), 0o755)
	old := `{"version":1,"date":"2026-12-30","window_start":"2026-12-30T00:00:00Z",
		"window_end":"2026-12-31T00:00:00Z","generated_at":"2026-12-31T00:00:00Z",
		"generated_from":1,"stories":[{"id":"story-1","headline":"✨ Old",
		"summary":"1 pull request merged: org/repo#1",
		"items":[{"repo":"org/repo","kind":"merged","number":1,"at":"2026-12-30T12:00:00Z"}]}],
		"sections":[]}`
	os.WriteFile(path, []byte(old), 0o644)
	e, err := NewStore(dir).Load("2026-12-30")
	if err != nil {
		t.Fatalf("Load older entry: %v", err)
	}
	if len(e.Sources) != 0 || e.Stories[0].WhyItMatters != "" {
		t.Fatalf("older entry did not load at zero values: %+v", e)
	}
}

func TestStoreDir(t *testing.T) {
	dir := t.TempDir()
	if got := NewStore(dir).Dir(); got != dir {
		t.Fatalf("Dir() = %q, want %q", got, dir)
	}
	if got := NewStore("").Dir(); got != "" {
		t.Fatalf("memory-only Dir() = %q, want empty", got)
	}
}

func TestStoreMemoryOnlyListAndLatest(t *testing.T) {
	s := NewStore("")
	for _, date := range []string{"2026-12-28", "2026-12-30", "2026-12-29"} {
		if err := s.Publish(testEdition(date, "✨ Story")); err != nil {
			t.Fatalf("Publish %s: %v", date, err)
		}
	}
	got := s.List()
	want := []string{"2026-12-30", "2026-12-29", "2026-12-28"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("memory-only List = %v, want %v", got, want)
	}
	e, err := s.Latest()
	if err != nil || e.Date != "2026-12-30" {
		t.Fatalf("memory-only Latest = %v, %v; want 2026-12-30", e, err)
	}
	if _, err := NewStore("").Latest(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty memory-only Latest err = %v, want ErrNotExist", err)
	}
}

func TestStoreLoadRejectsBadDate(t *testing.T) {
	s := NewStore(t.TempDir())
	if _, err := s.Load("30-12-2026"); err == nil {
		t.Fatal("Load with a non-YYYY-MM-DD date should fail")
	}
}

func TestStorePublishNilEdition(t *testing.T) {
	if err := NewStore(t.TempDir()).Publish(nil); err == nil {
		t.Fatal("Publish(nil) should fail")
	}
}

func TestStorePublishBlockedYearPath(t *testing.T) {
	dir := t.TempDir()
	// A file where the year directory belongs: even stating the edition
	// path fails, so Publish refuses rather than writing the archive.
	if err := os.WriteFile(filepath.Join(dir, "2026"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := NewStore(dir).Publish(testEdition("2026-12-30", "✨ Story"))
	if err == nil {
		t.Fatal("Publish under a blocked year path should fail")
	}
}

func TestStorePublishMkdirFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only dir is not read-only for root")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o770) })
	err := NewStore(dir).Publish(testEdition("2026-12-30", "✨ Story"))
	if err == nil {
		t.Fatal("Publish into a read-only archive root should fail")
	}
	if !strings.Contains(err.Error(), "creating") {
		t.Fatalf("Publish error = %q, want it to mention creating the archive directory", err)
	}
}

func TestStoreLatest(t *testing.T) {
	s := NewStore(t.TempDir())
	if _, err := s.Latest(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty Latest err = %v, want ErrNotExist", err)
	}
	for _, date := range []string{"2026-12-28", "2026-12-30"} {
		if err := s.Publish(testEdition(date, "✨ Story")); err != nil {
			t.Fatalf("Publish %s: %v", date, err)
		}
	}
	e, err := s.Latest()
	if err != nil || e.Date != "2026-12-30" {
		t.Fatalf("Latest = %v, %v; want 2026-12-30", e, err)
	}
}
