package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hivenews"
)

// isolateHiveNews points the edition store at a temp dir for the test's
// lifetime, so a hive pod's live /data/hive-news is never touched.
func isolateHiveNews(t *testing.T) string {
	t.Helper()
	old := hiveNewsDir
	hiveNewsDir = t.TempDir()
	t.Cleanup(func() { hiveNewsDir = old })
	return hiveNewsDir
}

func hiveNewsTestServer(t *testing.T) *Server {
	t.Helper()
	isolateMergedLedger(t)
	isolateHiveNews(t)
	s := NewServer(0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.deps = &Dependencies{Config: &config.Config{}}
	return s
}

func hiveNewsRequest(s *Server, role, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("X-Hive-User", "alice")
	req.Header.Set("X-Hive-Role", role)
	if role == config.RoleOwner {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	return w
}

// hiveNewsPublishFixture publishes one edition per date with a single
// story whose headline is the given title.
func hiveNewsPublishFixture(t *testing.T, s *Server, date, title string) {
	t.Helper()
	e, err := hivenews.Build(hivenews.BuildOptions{
		Date:        date,
		GeneratedAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		Items: []hivenews.Item{{
			Repo: "acme/hive", Number: 1, Kind: hivenews.KindMerged, Title: title,
			At: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.hiveNews().Publish(e); err != nil {
		t.Fatal(err)
	}
}

func TestHiveNewsRoutesRequireMergerOrOwner(t *testing.T) {
	s := hiveNewsTestServer(t)
	s.registerHiveNewsRoutes()
	for _, target := range []string{"/api/hive-news/editions", "/api/hive-news/editions/2026-12-30", "/api/hive-news/search?q=x"} {
		for _, role := range []string{"", config.RoleRead, config.RoleReadWrite} {
			if w := hiveNewsRequest(s, role, target); w.Code != http.StatusForbidden {
				t.Errorf("%s role %q: status %d, want 403", target, role, w.Code)
			}
		}
		if w := hiveNewsRequest(s, config.RoleOwner, target); w.Code == http.StatusForbidden {
			t.Errorf("%s owner: status 403", target)
		}
	}
}

func TestHiveNewsEditionsListsArchiveNewestFirst(t *testing.T) {
	s := hiveNewsTestServer(t)
	s.registerHiveNewsRoutes()
	// Pin the clock so "today" never collides with a fixture date, whatever
	// day the test runs.
	old := hiveNewsClock
	hiveNewsClock = func() time.Time { return time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { hiveNewsClock = old })
	hiveNewsPublishFixture(t, s, "2026-12-28", "✨ Older story")
	hiveNewsPublishFixture(t, s, "2026-12-30", "🐛 Newer story")
	w := hiveNewsRequest(s, config.RoleOwner, "/api/hive-news/editions")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Editions []hiveNewsEditionSummary `json:"editions"`
		Today    *hivenews.Edition        `json:"today"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Editions) != 2 || resp.Editions[0].Date != "2026-12-30" || resp.Editions[1].Date != "2026-12-28" {
		t.Fatalf("editions = %+v", resp.Editions)
	}
	if resp.Editions[0].Headline != "🐛 Newer story" || resp.Editions[0].GeneratedFrom != 1 {
		t.Fatalf("newest row = %+v", resp.Editions[0])
	}
	// Today is the on-demand page: present, marked, never archived.
	if resp.Today == nil || !resp.Today.OnDemand {
		t.Fatalf("today = %+v", resp.Today)
	}
	if s.hiveNews().Has(resp.Today.Date) {
		t.Fatal("today's on-demand edition must not be archived")
	}
}

func TestHiveNewsEditionByDate(t *testing.T) {
	s := hiveNewsTestServer(t)
	s.registerHiveNewsRoutes()
	hiveNewsPublishFixture(t, s, "2026-12-30", "✨ The story")
	w := hiveNewsRequest(s, config.RoleOwner, "/api/hive-news/editions/2026-12-30")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var e hivenews.Edition
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.Date != "2026-12-30" || len(e.Stories) != 1 || e.Stories[0].Headline != "✨ The story" {
		t.Fatalf("edition = %+v", e)
	}
	if w := hiveNewsRequest(s, config.RoleOwner, "/api/hive-news/editions/2020-01-01"); w.Code != http.StatusNotFound {
		t.Fatalf("missing edition status %d, want 404", w.Code)
	}
}

func TestHiveNewsSearchAcrossEditions(t *testing.T) {
	s := hiveNewsTestServer(t)
	s.registerHiveNewsRoutes()
	hiveNewsPublishFixture(t, s, "2026-12-30", "✨ Search every edition")
	hiveNewsPublishFixture(t, s, "2026-12-29", "🐛 Unrelated docker fix")
	w := hiveNewsRequest(s, config.RoleOwner, "/api/hive-news/search?q=edition")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Query   string                  `json:"query"`
		Results []hivenews.SearchResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Query != "edition" || len(resp.Results) != 1 {
		t.Fatalf("resp = %+v", resp)
	}
	r := resp.Results[0]
	if r.EditionDate != "2026-12-30" || r.StoryID != "story-1" || r.Headline != "✨ Search every edition" {
		t.Fatalf("result = %+v", r)
	}
	// A query that matches nothing answers an empty list, not an error.
	w = hiveNewsRequest(s, config.RoleOwner, "/api/hive-news/search?q=nothing")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 0 {
		t.Fatalf("results = %+v", resp.Results)
	}
}

func TestHiveNewsItemsFromMergedLedger(t *testing.T) {
	s := hiveNewsTestServer(t)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s.mergedLedger().Record(MergedLedgerEntry{
		Repo: "acme/hive", Number: 7, Title: "✨ Change", URL: "https://example.com/pr/7",
		MergedAt: now.Add(-time.Hour), Author: "worker", AuthorKind: MergedAuthorAgent, Issue: 3,
	}, now)
	items := hiveNewsItems(s, now.Add(24*time.Hour*-1), now)
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	it := items[0]
	if it.Repo != "acme/hive" || it.Number != 7 || it.Kind != hivenews.KindMerged ||
		it.Title != "✨ Change" || it.URL != "https://example.com/pr/7" ||
		it.AuthorKind != hivenews.AuthorAgent || it.Issue != 3 {
		t.Fatalf("item = %+v", it)
	}
	// The URL is passed through, never hand-built: an entry without one
	// stays empty. Since lists newest first, so the later-merged URL-less
	// entry leads the second call's result.
	s.mergedLedger().Record(MergedLedgerEntry{Repo: "acme/hive", Number: 8, MergedAt: now.Add(-30 * time.Minute)}, now)
	items = hiveNewsItems(s, now.Add(-24*time.Hour), now)
	if len(items) != 2 || items[0].Number != 8 || items[1].Number != 7 {
		t.Fatalf("items = %+v", items)
	}
	if items[0].URL != "" {
		t.Fatalf("entry without URL got one: %+v", items[0])
	}
}

func TestHiveNewsTodayBuildsFromLedger(t *testing.T) {
	s := hiveNewsTestServer(t)
	old := hiveNewsClock
	hiveNewsClock = func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { hiveNewsClock = old })

	s.mergedLedger().Record(MergedLedgerEntry{
		Repo: "acme/hive", Number: 7, Title: "✨ Today's change",
		MergedAt: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC), AuthorKind: MergedAuthorAgent,
	}, hiveNewsClock())

	e := hiveNewsToday(s, hiveNewsClock())
	if e == nil {
		t.Fatal("today edition is nil")
	}
	if e.Date != "2026-12-30" || !e.OnDemand || e.GeneratedFrom != 1 {
		t.Fatalf("today = %+v", e)
	}
	if len(e.Stories) != 1 || e.Stories[0].Headline != "✨ Today's change" {
		t.Fatalf("stories = %+v", e.Stories)
	}
	// A merged PR from yesterday is not in today's page.
	s.mergedLedger().Record(MergedLedgerEntry{
		Repo: "acme/hive", Number: 6, Title: "🌱 Yesterday",
		MergedAt: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC),
	}, hiveNewsClock())
	if e := hiveNewsToday(s, hiveNewsClock()); e.GeneratedFrom != 1 {
		t.Fatalf("today drew on yesterday: %+v", e)
	}
}

func TestHiveNewsPublisherCatchUpFromLedger(t *testing.T) {
	s := hiveNewsTestServer(t)
	now := time.Date(2027, 1, 3, 12, 0, 0, 0, time.UTC)
	// Two merges two days apart: two editions due.
	for _, e := range []MergedLedgerEntry{
		{Repo: "acme/hive", Number: 1, Title: "✨ First", MergedAt: time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)},
		{Repo: "acme/hive", Number: 2, Title: "🐛 Second", MergedAt: time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)},
	} {
		s.mergedLedger().Record(e, now)
	}
	published, err := hivenews.CatchUp(context.Background(), s.hiveNews(), func(day time.Time) []hivenews.Item {
		return hiveNewsItems(s, day, day.Add(24*time.Hour))
	}, now, hivenews.CatchUpOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(published) != 2 || published[0] != "2027-01-01" || published[1] != "2027-01-02" {
		t.Fatalf("published = %v", published)
	}
	// The editions carry the ledger's facts.
	e, err := s.hiveNews().Load("2027-01-01")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Stories) != 1 || e.Stories[0].Items[0].Number != 1 {
		t.Fatalf("edition = %+v", e)
	}
	// A second pass publishes nothing new.
	published, err = hivenews.CatchUp(context.Background(), s.hiveNews(), func(day time.Time) []hivenews.Item {
		return hiveNewsItems(s, day, day.Add(24*time.Hour))
	}, now, hivenews.CatchUpOptions{})
	if err != nil || len(published) != 0 {
		t.Fatalf("second pass published %v (err %v)", published, err)
	}
}
