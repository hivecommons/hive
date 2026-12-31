package hivenews

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedNow() time.Time {
	// 2027-01-03 12:00 UTC: yesterday and older are complete days.
	return time.Date(2027, 1, 3, 12, 0, 0, 0, time.UTC)
}

func TestCatchUpPublishesMissingDaysWithItems(t *testing.T) {
	s := NewStore(t.TempDir())
	merged := map[string]int{
		"2027-01-01": 3,
		"2026-12-31": 1,
		"2027-01-02": 2, // yesterday
	}
	source := func(day time.Time) []Item {
		n := merged[day.Format("2006-01-02")]
		items := make([]Item, n)
		for i := range items {
			items[i] = Item{Repo: "org/hive", Number: i + 1, Kind: KindMerged,
				Title: fmt.Sprintf("✨ Change %d", i+1), At: day.Add(10 * time.Hour)}
		}
		return items
	}
	published, err := CatchUp(context.Background(), s, source, fixedNow(), CatchUpOptions{LookbackDays: 5})
	if err != nil {
		t.Fatal(err)
	}
	// Oldest first, empty days skipped, today skipped.
	want := []string{"2026-12-31", "2027-01-01", "2027-01-02"}
	if len(published) != 3 {
		t.Fatalf("published = %v, want %v", published, want)
	}
	for i := range want {
		if published[i] != want[i] {
			t.Fatalf("published = %v, want %v", published, want)
		}
	}
}

func TestCatchUpSkipsPublishedDays(t *testing.T) {
	s := NewStore(t.TempDir())
	source := func(day time.Time) []Item {
		return []Item{{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "✨ Change", At: day}}
	}
	if _, err := CatchUp(context.Background(), s, source, fixedNow(), CatchUpOptions{LookbackDays: 3}); err != nil {
		t.Fatal(err)
	}
	// A second run with different content must not rewrite the archive.
	source2 := func(day time.Time) []Item {
		return []Item{{Repo: "org/hive", Number: 99, Kind: KindMerged, Title: "✨ Different", At: day}}
	}
	published, err := CatchUp(context.Background(), s, source2, fixedNow(), CatchUpOptions{LookbackDays: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(published) != 0 {
		t.Fatalf("second run published %v, want nothing", published)
	}
	e, err := s.Load("2027-01-02")
	if err != nil {
		t.Fatal(err)
	}
	if e.Stories[0].Items[0].Number != 1 {
		t.Fatalf("published edition was rewritten: %+v", e.Stories[0].Items)
	}
}

func TestCatchUpBoundsLookback(t *testing.T) {
	s := NewStore(t.TempDir())
	calls := map[string]bool{}
	source := func(day time.Time) []Item {
		calls[day.Format("2006-01-02")] = true
		return []Item{{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "✨ Change", At: day}}
	}
	if _, err := CatchUp(context.Background(), s, source, fixedNow(), CatchUpOptions{LookbackDays: 3}); err != nil {
		t.Fatal(err)
	}
	// Lookback 3 from Jan 3 covers the 3 completed days ending yesterday:
	// Dec 31, Jan 1 and Jan 2; days outside must not be asked for.
	for _, d := range []string{"2026-12-31", "2027-01-01", "2027-01-02"} {
		if !calls[d] {
			t.Fatalf("day %s never asked for", d)
		}
	}
	for _, d := range []string{"2026-12-30", "2027-01-03"} {
		if calls[d] {
			t.Fatalf("day %s outside lookback was asked for", d)
		}
	}
}

func TestCatchUpContextCancel(t *testing.T) {
	s := NewStore(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	source := func(day time.Time) []Item {
		return []Item{{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "✨ Change", At: day}}
	}
	if _, err := CatchUp(ctx, s, source, fixedNow(), CatchUpOptions{LookbackDays: 3}); err == nil {
		t.Fatal("cancelled context should stop catch-up")
	}
}

func TestCatchUpCarriesReposAndPrivacy(t *testing.T) {
	s := NewStore(t.TempDir())
	source := func(day time.Time) []Item {
		return []Item{{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "✨ Change", At: day}}
	}
	_, err := CatchUp(context.Background(), s, source, fixedNow(), CatchUpOptions{
		LookbackDays: 2,
		Repos:        []string{"org/hive", "org/quiet"},
		IsPublic:     func(repo string) bool { return repo == "org/hive" },
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.Load("2027-01-02")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Sources) != 2 || e.Sources[1].Repo != "org/quiet" || !e.Sources[1].Private {
		t.Fatalf("sources = %+v", e.Sources)
	}
	var repoSections []string
	for _, sec := range e.Sections {
		if sec.Kind == SectionRepository {
			repoSections = append(repoSections, sec.Title)
		}
	}
	if len(repoSections) != 2 || repoSections[1] != "org/quiet" {
		t.Fatalf("repo sections = %v", repoSections)
	}
}

func TestCatchUpRejectsNilStoreAndSource(t *testing.T) {
	source := func(day time.Time) []Item { return nil }
	if _, err := CatchUp(context.Background(), nil, source, fixedNow(), CatchUpOptions{}); err == nil {
		t.Fatal("nil store should fail catch-up")
	}
	if _, err := CatchUp(context.Background(), NewStore(t.TempDir()), nil, fixedNow(), CatchUpOptions{}); err == nil {
		t.Fatal("nil day source should fail catch-up")
	}
}

func TestCatchUpPublishFailureStops(t *testing.T) {
	dir := t.TempDir()
	// A file where the year directory belongs: the first due day's edition
	// cannot be written, so catch-up stops with the publishing error.
	if err := os.WriteFile(filepath.Join(dir, "2027"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := func(day time.Time) []Item {
		return []Item{{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "✨ Change", At: day}}
	}
	published, err := CatchUp(context.Background(), NewStore(dir), source, fixedNow(), CatchUpOptions{LookbackDays: 2})
	if err == nil {
		t.Fatal("blocked archive should fail catch-up")
	}
	if !strings.Contains(err.Error(), "publishing") {
		t.Fatalf("error = %v, want a publishing error", err)
	}
	if len(published) != 0 {
		t.Fatalf("published = %v, want nothing", published)
	}
}

func TestCatchUpWithLogging(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	s := NewStore(t.TempDir())
	source := func(day time.Time) []Item {
		return []Item{{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "✨ Change", At: day}}
	}
	CatchUpWithLogging(context.Background(), logger, s, source, fixedNow(), CatchUpOptions{LookbackDays: 2})
	if !strings.Contains(logs.String(), "hive news catch-up published editions") {
		t.Fatalf("logs = %q, want the published-editions line", logs.String())
	}
	// A quiet pass (nothing left to publish) logs nothing.
	logs.Reset()
	CatchUpWithLogging(context.Background(), logger, s, source, fixedNow(), CatchUpOptions{LookbackDays: 2})
	if strings.Contains(logs.String(), "hive news catch-up") {
		t.Fatalf("quiet pass logged %q, want nothing", logs.String())
	}
	// A nil logger must not panic, and errors are logged, not returned.
	CatchUpWithLogging(context.Background(), nil, s, source, fixedNow(), CatchUpOptions{LookbackDays: 2})
	logs.Reset()
	CatchUpWithLogging(context.Background(), logger, nil, source, fixedNow(), CatchUpOptions{LookbackDays: 2})
	if !strings.Contains(logs.String(), "hive news catch-up stopped") {
		t.Fatalf("logs = %q, want the stopped line", logs.String())
	}
}
