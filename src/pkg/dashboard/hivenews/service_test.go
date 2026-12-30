package hivenews

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// fixedSources is a Sources over canned records, with a pinned clock.
type fixedSources struct {
	now    time.Time
	merged []MergedEntry
	open   []OpenItem
	repos  []Repo
	// mergedCalls counts MergedSince invocations, to observe the
	// publisher's walk.
	mergedCalls int
}

func (f *fixedSources) sources() Sources {
	return Sources{
		MergedSince: func(since, until time.Time) []MergedEntry {
			f.mergedCalls++
			var out []MergedEntry
			for _, m := range f.merged {
				if !m.MergedAt.Before(since) && !m.MergedAt.After(until) {
					out = append(out, m)
				}
			}
			return out
		},
		OpenItems: func() ([]OpenItem, bool) { return f.open, true },
		Repos:     func() []Repo { return f.repos },
		IsPublic:  func(string) bool { return true },
		Now:       func() time.Time { return f.now },
	}
}

func TestTodayServesLiveEditionForCurrentDay(t *testing.T) {
	now := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	fs := &fixedSources{
		now:    now,
		merged: []MergedEntry{{Repo: "acme/widget", Number: 1, Title: "🐛 Fix", MergedAt: now.Add(-time.Hour)}},
		open:   []OpenItem{{Repo: "acme/widget", Number: 2, Kind: "pr", Title: "🐛 Fix 2"}},
		repos:  []Repo{{Name: "acme/widget"}},
	}
	s := New(fs.sources(), NewStore(""))

	ed := s.Today()
	if !ed.Live {
		t.Error("today's front page must be marked live")
	}
	if ed.Date != "2026-12-30" {
		t.Errorf("date = %q, want the current UTC day", ed.Date)
	}
	if !ed.WindowStart.Equal(time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("window_start = %v", ed.WindowStart)
	}
	if ed.GeneratedFrom != 2 {
		t.Errorf("generated_from = %d, want merged + open items", ed.GeneratedFrom)
	}

	// The cache serves the same build within the TTL.
	again := s.Today()
	if !again.GeneratedAt.Equal(ed.GeneratedAt) {
		t.Error("today's edition must be cached between builds")
	}
}

func TestEditionPastReadsStoreTodayIsLiveFutureRefused(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	fs := &fixedSources{now: now}
	store := NewStore(t.TempDir())
	// 2026-12-28 is published; 2026-12-27 is not.
	published := sampleEdition("2026-12-28", 2)
	published.Live = false
	if err := store.Publish(published); err != nil {
		t.Fatal(err)
	}
	s := New(fs.sources(), store)

	if _, ok := s.Edition(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)); ok {
		t.Error("an unpublished past day must not resolve")
	}
	if ed, ok := s.Edition(time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)); !ok || ed.Date != "2026-12-28" {
		t.Errorf("published day must load from the store, got %v %v", ed, ok)
	}
	if ed, ok := s.Edition(now); !ok || !ed.Live {
		t.Error("today must serve the live front page")
	}
	if _, ok := s.Edition(now.Add(48 * time.Hour)); ok {
		t.Error("a future day must be refused")
	}
}

func TestHandlers(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	fs := &fixedSources{
		now:    now,
		merged: []MergedEntry{{Repo: "acme/widget", Number: 1, Title: "🐛 Fix", MergedAt: now.Add(-time.Hour)}},
		repos:  []Repo{{Name: "acme/widget"}},
	}
	store := NewStore(t.TempDir())
	published := sampleEdition("2026-12-29", 2)
	if err := store.Publish(published); err != nil {
		t.Fatal(err)
	}
	s := New(fs.sources(), store)

	// GET /api/hive-news — today's live edition.
	rec := httptest.NewRecorder()
	s.HandleToday(rec, httptest.NewRequest(http.MethodGet, "/api/hive-news", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("today status = %d", rec.Code)
	}
	var today Edition
	if json.Unmarshal(rec.Body.Bytes(), &today) != nil {
		t.Fatalf("today body not JSON: %s", rec.Body)
	}
	if !today.Live || today.Date != "2026-12-30" {
		t.Errorf("today edition = %v live=%v", today.Date, today.Live)
	}

	// GET /api/hive-news/archive — the published list.
	rec = httptest.NewRecorder()
	s.HandleArchive(rec, httptest.NewRequest(http.MethodGet, "/api/hive-news/archive", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("archive status = %d", rec.Code)
	}
	var archive struct {
		Days []ArchiveDay `json:"days"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &archive) != nil {
		t.Fatalf("archive body not JSON: %s", rec.Body)
	}
	if len(archive.Days) != 1 || archive.Days[0].Date != "2026-12-29" {
		t.Errorf("archive days = %+v", archive.Days)
	}

	// GET /api/hive-news/edition/{date}.
	req := httptest.NewRequest(http.MethodGet, "/api/hive-news/edition/2026-12-29", nil)
	req.SetPathValue("date", "2026-12-29")
	rec = httptest.NewRecorder()
	s.HandleEdition(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("edition status = %d body %s", rec.Code, rec.Body)
	}
	var ed Edition
	if json.Unmarshal(rec.Body.Bytes(), &ed) != nil || ed.Date != "2026-12-29" {
		t.Fatalf("edition body = %s", rec.Body)
	}

	for _, bad := range []string{"not-a-date", "2026-13-40", "2026/12/29"} {
		req := httptest.NewRequest(http.MethodGet, "/api/hive-news/edition/"+bad, nil)
		req.SetPathValue("date", bad)
		rec := httptest.NewRecorder()
		s.HandleEdition(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("edition %q status = %d, want 400", bad, rec.Code)
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/api/hive-news/edition/2026-12-27", nil)
	req.SetPathValue("date", "2026-12-27")
	rec = httptest.NewRecorder()
	s.HandleEdition(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unpublished edition status = %d, want 404", rec.Code)
	}
}

// The publisher publishes yesterday once its day has ended, with the
// activity monitor's current list as its open work.
func TestPublishDuePublishesYesterday(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 5, 0, 0, time.UTC) // five past midnight
	yesterday := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	fs := &fixedSources{
		now:    now,
		merged: []MergedEntry{{Repo: "acme/widget", Number: 1, Title: "🐛 Fix", MergedAt: yesterday}},
		open:   []OpenItem{{Repo: "acme/widget", Number: 2, Kind: "pr", Title: "🐛 Fix 2"}},
	}
	store := NewStore(t.TempDir())
	s := New(fs.sources(), store)

	s.publishDue()

	ed, ok := store.Load(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	if !ok {
		t.Fatal("yesterday's edition was not published")
	}
	if ed.Live {
		t.Error("a published edition must not be marked live")
	}
	if ed.Late {
		t.Error("an edition published right after its day is not late")
	}
	if ed.GeneratedFrom != 2 {
		t.Errorf("generated_from = %d, want the merge and the open item", ed.GeneratedFrom)
	}
}

// A day the hive missed while it was down is published when it is back,
// from the merge record alone: it leaves out "still being worked on".
func TestPublishDueBackfillsMissedDaysWithoutOpenWork(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	fs := &fixedSources{
		now: now,
		merged: []MergedEntry{
			{Repo: "acme/widget", Number: 1, Title: "🐛 Fix", MergedAt: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)},
			{Repo: "acme/widget", Number: 2, Title: "🐛 Fix", MergedAt: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)},
		},
		open: []OpenItem{{Repo: "acme/widget", Number: 3, Kind: "pr", Title: "Still open"}},
	}
	store := NewStore(t.TempDir())
	s := New(fs.sources(), store)

	s.publishDue()

	for _, date := range []string{"2026-12-29", "2026-12-27", "2026-12-25"} {
		day, err := ParseDay(date)
		if err != nil {
			t.Fatal(err)
		}
		ed, ok := store.Load(day)
		if !ok {
			t.Errorf("missed day %s was not backfilled", date)
			continue
		}
		if !ed.Late && date != "2026-12-29" {
			t.Errorf("backfilled edition %s must be marked late", date)
		}
		for _, story := range ed.Stories {
			if story.Open > 0 {
				t.Errorf("a late edition must leave out still-open work, got %+v", story)
			}
		}
	}

	// A missed day the merge record says nothing about stays unpublished:
	// the archive lists the days there is an edition for.
	if store.Has(mustDay(t, "2026-12-28")) {
		t.Error("a quiet missed day must not be backfilled as an empty edition")
	}
	if store.Has(mustDay(t, "2026-01-01")) {
		t.Error("a day outside the merge record must not be backfilled")
	}
}

// A later pass only looks at days that ended since: the already-handled
// days are not rebuilt.
func TestPublishDueSecondPassSkipsHandledDays(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 5, 0, 0, time.UTC)
	fs := &fixedSources{
		now:    now,
		merged: []MergedEntry{{Repo: "acme/widget", Number: 1, Title: "🐛 Fix", MergedAt: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}},
	}
	store := NewStore(t.TempDir())
	s := New(fs.sources(), store)

	s.publishDue()
	first := fs.mergedCalls
	s.publishDue()
	if fs.mergedCalls != first {
		t.Errorf("second pass made %d more merge-record reads; already-handled days must be skipped", fs.mergedCalls-first)
	}
}

// A memory-only store (no data volume) publishes nothing, and the
// publisher starts and stops without writing.
func TestStartPublisherMemoryOnlyIsNoop(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 5, 0, 0, time.UTC)
	fs := &fixedSources{
		now:    now,
		merged: []MergedEntry{{Repo: "acme/widget", Number: 1, Title: "🐛 Fix", MergedAt: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}},
	}
	s := New(fs.sources(), NewStore(""))
	ctx, cancel := context.WithCancel(context.Background())
	s.StartPublisher(ctx)
	cancel()

	// Without a store directory the publisher must not run a single pass:
	// the merge record is never read, and yesterday's merged work neither
	// loads nor appears in the archive.
	if fs.mergedCalls != 0 {
		t.Errorf("the memory-only publisher read the merge record %d time(s); it must not run without a data volume", fs.mergedCalls)
	}
	if _, ok := s.Edition(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)); ok {
		t.Error("a memory-only store must not serve a published edition")
	}
	if days := s.Archive(); len(days) != 0 {
		t.Errorf("a memory-only archive = %+v; nothing is published without a data volume", days)
	}
}

func mustDay(t *testing.T, date string) time.Time {
	t.Helper()
	day, err := ParseDay(date)
	if err != nil {
		t.Fatal(err)
	}
	return day
}
