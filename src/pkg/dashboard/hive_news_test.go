package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hivenews"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hiveNewsFixture is a server whose status, tracker rows and merged ledger
// hold one day of work in a public and a private repository.
func hiveNewsFixture(t *testing.T, end time.Time) *Server {
	t.Helper()
	t.Setenv("HIVE_PUBLIC_REPOS", "myorg/repo1")
	old := hiveNewsDir
	hiveNewsDir = filepath.Join(t.TempDir(), "hive-news")
	t.Cleanup(func() { hiveNewsDir = old })
	isolateMergedLedger(t)
	s := newTestServer()
	s.deps = testDeps(t)
	s.status = &StatusPayload{Repos: []FrontendRepo{{Name: "repo1", Full: "myorg/repo1"}, {Name: "repo2", Full: "myorg/repo2"}, {Name: "quiet", Full: "myorg/quiet"}}}
	in, before := end.Add(-time.Hour), end.Add(-30*time.Hour)
	after := end.Add(time.Hour)
	s.stageTrackerBuildFn = func(*StatusPayload, *stagelabels.Store, time.Time) StageTrackerResponse {
		return StageTrackerResponse{Items: []StageTrackerItem{
			{Repo: "myorg/repo1", Number: 10, Kind: "pr", Title: "✨ Dark theme", UpdatedAt: &in},
			{Repo: "myorg/repo1", Number: 11, Kind: "pr", Title: "✨ Not touched today", UpdatedAt: &before},
			{Repo: "myorg/repo2", Number: 12, Kind: "issue", Title: "Secret plan", Labels: []string{"kind/bug"}, CreatedAt: &in},
			{Repo: "myorg/repo2", Number: 13, Kind: "issue", Title: "Old report", CreatedAt: &before, UpdatedAt: &in},
			{Repo: "myorg/repo2", Number: 14, Kind: "issue", Title: "Next day's plan", CreatedAt: &after},
		}}
	}
	for _, e := range []MergedLedgerEntry{
		{Repo: "myorg/repo1", Number: 1, Title: "🐛 Fix the footer", URL: "https://forge.test/1", MergedAt: in},
		{Repo: "myorg/repo2", Number: 2, Title: "🔒 Hide the list", MergedAt: end.Add(-24 * time.Hour)},
		{Repo: "myorg/repo1", Number: 3, Title: "Next day", MergedAt: end},
		{Repo: "myorg/repo1", Number: 4, Title: "Day before", MergedAt: before},
	} {
		s.mergedLedger().Record(e, end)
	}
	return s
}

func getNews(t *testing.T, s *Server, path string, into any) int {
	t.Helper()
	mux := http.NewServeMux()
	routes := &Server{mux: mux, deps: s.deps, logger: s.logger}
	registerHiveNewsRoutes(routes)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	if into != nil {
		if err := json.Unmarshal(rr.Body.Bytes(), into); err != nil {
			t.Fatalf("GET %s: %v: %s", path, err, rr.Body.String())
		}
	}
	return rr.Code
}

// The edition is made from the merged ledger and the tracker, for exactly
// the window, and is served after a restart from the same directory.
func TestHiveNewsPublishesFromTheHivesRecords(t *testing.T) {
	now := time.Now()
	due := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	s := hiveNewsFixture(t, due)
	s.deps.Config.Dashboard.News.PublishAt = "00:00"
	p := hiveNewsPublisher(s)
	p.Now = func() time.Time { return due.Add(time.Hour) }

	var empty hiveNewsResponse
	if code := getNews(t, s, "/api/news", &empty); code != http.StatusOK || !empty.Enabled || empty.Edition != nil || empty.Archive == nil {
		t.Fatalf("before the first edition: %d %+v", code, empty)
	}
	if got := p.PublishDue(context.Background()); len(got) == 0 || got[0] != due.Format(hivenews.DateLayout) {
		t.Fatalf("published %v", got)
	}
	var news hiveNewsResponse
	if code := getNews(t, s, "/api/news", &news); code != http.StatusOK || news.Edition == nil {
		t.Fatalf("no edition served: %d", code)
	}
	e := news.Edition
	// Issue 14 was created after the window's end, so it waits for the next
	// edition instead of being told on two consecutive days.
	if want := (hivenews.Counts{Merged: 2, Open: 1, Reported: 1}); e.Counts != want || e.GeneratedFrom != 4 {
		t.Fatalf("counts = %+v from %d items, want %+v from 4", e.Counts, e.GeneratedFrom, want)
	}
	private := map[string]bool{}
	for _, r := range e.Repos {
		private[r.Repo] = r.Private
	}
	if len(private) != 3 || private["myorg/repo1"] || !private["myorg/repo2"] || !private["myorg/quiet"] || !e.HasPrivate {
		t.Fatalf("repositories drawn on = %v, has private %v", private, e.HasPrivate)
	}
	for _, story := range e.Stories {
		if story.Private != (story.Repos[0] == "myorg/repo2") {
			t.Fatalf("story %q of %v has private %v", story.Headline, story.Repos, story.Private)
		}
	}
	var day hivenews.Edition
	if code := getNews(t, s, "/api/news/"+strings.ReplaceAll(e.Date, "-", "/"), &day); code != http.StatusOK || day.Headline != e.Headline {
		t.Fatalf("day route: %d %q", code, day.Headline)
	}
	// Both routes draw every story's picture; the stored edition keeps none
	// (hivecommons/hive#28912).
	for name, served := range map[string]*hivenews.Edition{"newest": e, "day": &day} {
		if served.Art == nil || len(served.Art.Pictures) != len(served.Stories) || len(served.Art.Signs) != len(served.Themes) {
			t.Fatalf("%s route pictures = %+v", name, served.Art)
		}
	}
	if stored, err := hivenews.NewStore(hiveNewsDir).Get(e.Date); err != nil || stored.Art != nil {
		t.Fatalf("stored edition: %v, pictures %+v", err, stored.Art)
	}
}

func TestHiveNewsRoutesRefuse(t *testing.T) {
	s := hiveNewsFixture(t, time.Now())
	for path, want := range map[string]int{
		"/api/news/2026/02/30": http.StatusBadRequest,
		"/api/news/2026/1/xx":  http.StatusBadRequest,
		"/api/news/2020/01/01": http.StatusNotFound,
	} {
		if got := getNews(t, s, path, nil); got != want {
			t.Errorf("GET %s = %d, want %d", path, got, want)
		}
	}
	off := false
	s.deps.Config.Dashboard.News.Enabled = &off
	var news hiveNewsResponse
	if code := getNews(t, s, "/api/news", &news); code != http.StatusOK || news.Enabled {
		t.Fatalf("switched off: %d %+v", code, news)
	}
	if got := getNews(t, s, "/api/news/2020/01/01", nil); got != http.StatusNotFound {
		t.Fatalf("a day while switched off = %d", got)
	}
}

// Until the hive has read its repositories it does not know the open work,
// so it publishes nothing rather than an edition that can never be corrected.
func TestHiveNewsWaitsForTheFirstStatus(t *testing.T) {
	s := hiveNewsFixture(t, time.Now())
	s.status = nil
	if got := hiveNewsPublisher(s).PublishDue(context.Background()); got != nil {
		t.Fatalf("published %v without a status", got)
	}
}

func TestHiveNewsSectionIsWired(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`data-section="hive-news-section" data-action="ocNavigate" data-arg0="hive-news-section"><span class="oc-nav-emoji">📰</span><span class="oc-nav-text">Hive News</span>`,
		`id="hive-news-section" data-dashboard-section="hive-news-section"`,
		`'activity-monitor-section','hive-news-section','knowledge-section'`,
		`'hive-news-section': { title: '📰 Hive News', summary: 'daily summary', settingsHtml: sectionSettingsGear('Hive News', 'hiveNewsOpenSettings', 'Hive News settings: on or off, publishing time, hours covered and sections', ' data-ux-tier="beginner" aria-haspopup="dialog"') }`,
		`'hive-news-section': { heading: 'Hive News', help:`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing %q", want)
		}
	}
}

// The page is drawn from an edition with escaped text and web links only, a
// refresh with the same edition draws nothing, and a past day stays open.
func TestHiveNewsPage(t *testing.T) {
	html := indexHTML(t)
	block := indexSliceBetween(t, html, "    // ---- Hive News (hivecommons/hive#28901)", "    // ---- end Hive News")
	runNodeScript(t, `
const assert = require('node:assert/strict');
`+jsFunc(t, html, "esc")+`
const els = {};
let draws = 0;
const host = { _h: '', get innerHTML() { return this._h; }, set innerHTML(v) { this._h = v; draws++; } };
els['hive-news'] = host; els['hive-news-section'] = { hidden: false };
const nav = { hidden: false };
// The block registers a role listener on window at load and the window picker
// flips aria-pressed through querySelectorAll; the stubs stand in for both.
// The reader is not the owner, so what is the owner's stays hidden when Hive
// News is switched off.
global.window = { _hiveRole: 'read' };
// hiveNewsStyle adds /hive-news.css through createElement/head; the stub
// records the ask so the test can pin that the sheet is requested once.
const made = [];
global.document = { getElementById: id => els[id] || null, querySelector: () => nav, querySelectorAll: () => [], createElement: () => ({ set rel(v) { this._r = v; }, set href(v) { this._h = v; } }), head: { appendChild: n => made.push(n) } };
global.formatDashboardDateTime = v => String(v);
global.refreshSectionCardShell = () => {}; global.showToast = m => { throw new Error(m); };
const summaries = {}; global.setSectionSummary = (id, t) => { summaries[id] = t; };
global.dashboardScheduleWork = () => Promise.resolve(); global.dashboardSetInterval = () => {};
const story = (id, over) => Object.assign({ id, theme: 'fix', headline: id + ' <b>', summary: 'S', why: 'W', repos: ['o/r'], counts: {}, items: [{ repo: 'o/r', number: 1, title: 'T', url: 'https://forge.test/1', state: 'merged' }] }, over);
const art = { pictures: { s0: '<svg id="p0"></svg>' }, signs: { fix: '<svg id="sign-fix"></svg>' }, sources: { s0: 'Measured <i>' } };
const edition = date => ({ date, art, start: 'a', end: 'b', generated_at: 'c', generated_from: 9, headline: 'Head ' + date, overview: 'O', counts: {},
  lead: 's0', highlights: ['s1'], themes: [{ theme: 'fix', title: 'Problems and fixes', stories: ['s0', 's1', 's2', 's3', 's4', 's5', 's6', 's7', 's8', 's9'] }],
  repos: [{ repo: 'o/r', counts: { merged: 1 }, stories: ['s0', 's9'] }, { repo: 'o/quiet', counts: {}, stories: [] }],
  stories: [story('s0', { private: true, items: [{ repo: 'o/r', number: 2, title: 'bad', url: 'javascript:alert(1)', state: 'open' }] })].concat([1, 2, 3, 4, 5, 6, 7, 8, 9].map(n => story('s' + n))) });
const archive = ['2026-12-30', '2026-12-29', '2025-11-02'].map(date => ({ date, headline: 'Head ' + date }));
let newest = '2026-12-30', list = archive;
global.fetch = async p => ({ ok: true, json: async () => p === '/api/news' ? { enabled: true, edition: edition(newest), archive: list } : edition(p.slice('/api/news/'.length).replace(/\//g, '-')) });
`+block+`
(async () => {
  await hiveNewsLoad();
  assert.equal(made.length, 1, 'the news stylesheet is asked for once');
  assert.equal(made[0]._h, '/hive-news.css', 'the stylesheet is the served hive-news sheet');
  const out = host.innerHTML;
  assert.ok(out.includes('Generated from 9 items at c'), 'the edition says what it was made from');
  assert.ok(out.includes('s0 &lt;b&gt;') && !out.includes('<b>'), 'text is escaped');
  assert.ok(!out.includes('javascript:') && out.includes('href="https://forge.test/1"'), 'only web links are links');
  assert.equal(out.split('🔒 private').length - 1, 1);
  for (let i = 0; i < 10; i++) assert.equal(out.split('id="news-story-s' + i + '"').length - 1, 1, 'story s' + i + ' is told once');
  assert.equal(out.split('<svg id="p0"></svg>').length - 1, 1, 'the story carries its picture');
  assert.ok(out.includes('<svg id="sign-fix"></svg>Problems and fixes'), 'the section heading carries its sign');
  assert.ok(out.includes('How we know</strong> Measured &lt;i&gt;'), 'a comparison shows its source, escaped');
  assert.ok(out.includes('Show 2 more stories'));
  assert.ok(out.includes('No news from: quiet.'));
  // The archive's folds are pinned by their data-keep keys, not their labels:
  // hiveNewsDate renders the month name through formatDashboardDateTime, which
  // this test stubs as a pass-through (5ced1222), so the label text is not the
  // month name here.
  assert.deepEqual([...out.matchAll(/<details[^>]*data-keep="news:archive:([^"]*)"[^>]* open>/g)].map(m => m[1]), ['2026', '2026-12'], 'the archive opens at the edition on the page');
  assert.ok(summaries['hive-news-section'].endsWith('Head 2026-12-30'));

  await hiveNewsLoad();
  assert.equal(draws, 1, 'a refresh with the same edition draws nothing');
  await hiveNewsOpen('2026-12-29');
  assert.equal(_hiveNews.shown, '2026-12-29');
  newest = '2026-12-31'; list = [{ date: newest, headline: 'New' }].concat(archive);
  await hiveNewsLoad();
  assert.equal(_hiveNews.shown, '2026-12-29', 'a reader of a past day keeps it when a new edition is out');
  assert.equal(draws, 2);
  await hiveNewsOpen('2026-12-31');
  await hiveNewsLoad();
  assert.equal(draws, 3);
  await hiveNewsOpen('../x');
  assert.equal(draws, 3);

  hiveNewsShow(null);
  const before = draws;
  hiveNewsShow(null);
  assert.equal(draws, before, 'before the first edition a refresh draws nothing either');
  assert.ok(host.innerHTML.includes('There is no edition yet'));
  global.fetch = async () => ({ ok: true, json: async () => ({ enabled: false, archive: [] }) });
  await hiveNewsLoad();
  assert.ok(els['hive-news-section'].hidden && nav.hidden, 'switched off, the section and its menu entry go');
})().catch(err => { console.error(err); process.exit(1); });
`)
}

// callNews serves one Hive News request on s, as the owner or as a reader.
func callNews(t *testing.T, s *Server, method, path, body string, owner bool) (int, []byte) {
	t.Helper()
	s.mux = http.NewServeMux()
	registerHiveNewsRoutes(s)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if owner {
		req.Header.Set("X-Hive-Role", "owner")
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	rr := httptest.NewRecorder()
	s.mux.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

// The settings route is the owner's, checks the whole body before it changes
// anything, and a save counts at once and is written to hive.yaml.
func TestHiveNewsSettingsRoute(t *testing.T) {
	s := newTestServer()
	s.deps = testDeps(t)
	s.deps.Config.SourcePath = filepath.Join(t.TempDir(), "hive.yaml")

	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if code, _ := callNews(t, s, method, hiveNewsConfigPath, `{}`, false); code != http.StatusForbidden {
			t.Errorf("%s without the owner role = %d, want 403", method, code)
		}
	}
	for _, bad := range []string{`{`, `{"publishAt":"25:00"}`, `{"windowH":0}`, `{"windowH":169}`, `{"enabled":false,"windowH":500}`} {
		if code, _ := callNews(t, s, http.MethodPut, hiveNewsConfigPath, bad, true); code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", bad, code)
		}
	}
	if !s.deps.Config.NewsEnabled() {
		t.Fatal("a rejected save changed the live config")
	}

	code, raw := callNews(t, s, http.MethodPut, hiveNewsConfigPath,
		`{"enabled":false,"publishAt":"08:30","windowH":168,"showThemes":false}`, true)
	if code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", code, raw)
	}
	cfg := s.deps.Config
	if set := hiveNewsSettings(s); set.Enabled || set.PublishAt != 8*time.Hour+30*time.Minute || set.Window != 7*24*time.Hour {
		t.Errorf("settings after the save = %+v", set)
	}
	if got := cfg.NewsShownSections(); got != (config.NewsSections{Highlights: true, Projects: true}) {
		t.Errorf("sections = %+v", got)
	}
	if saved, err := os.ReadFile(cfg.SourcePath); err != nil || !strings.Contains(string(saved), "publish_at:") || !strings.Contains(string(saved), "show_themes: false") {
		t.Errorf("hive.yaml does not hold the settings (%v):\n%s", err, saved)
	}
	if code, _ := callNews(t, s, http.MethodGet, "/api/news/on-demand?hours=24", "", false); code != http.StatusNotFound {
		t.Errorf("on demand while off = %d, want 404", code)
	}

	s.deps.Config.SourcePath = ""
	if code, _ := callNews(t, s, http.MethodPut, hiveNewsConfigPath, `{"enabled":true}`, true); code != http.StatusConflict || cfg.NewsEnabled() {
		t.Errorf("a save that cannot be written = %d, enabled %v; want 409 and no change", code, cfg.NewsEnabled())
	}
}

func TestHiveNewsPickedWindow(t *testing.T) {
	now := time.Date(2026, 3, 10, 15, 0, 0, 0, time.UTC)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	for query, want := range map[string][2]time.Time{
		"hours=6":                       {now.Add(-6 * time.Hour), now},
		"hours=168":                     {now.Add(-168 * time.Hour), now},
		"from=2026-03-01&to=2026-03-02": {day(1), day(3)},
		"from=2026-03-10&to=2026-03-20": {day(10), now},
	} {
		q, _ := url.ParseQuery(query)
		start, end, err := hiveNewsPickedWindow(q, now, time.UTC)
		if err != nil || !start.Equal(want[0]) || !end.Equal(want[1]) {
			t.Errorf("%s = %v to %v (%v), want %v to %v", query, start, end, err, want[0], want[1])
		}
	}
	for _, query := range []string{"", "hours=0", "hours=169", "hours=x", "from=2026-03-01", "from=2026-03-02&to=2026-03-01", "from=2026-03-11&to=2026-03-12", "from=1&to=2"} {
		q, _ := url.ParseQuery(query)
		if _, _, err := hiveNewsPickedWindow(q, now, time.UTC); err == nil {
			t.Errorf("%q was accepted", query)
		}
	}
}

// An on-demand edition is marked, is not written to the archive, changes no
// published edition and says when the merge record does not reach back far
// enough.
func TestHiveNewsOnDemandIsNotArchived(t *testing.T) {
	now := time.Now()
	s := hiveNewsFixture(t, now)

	read := func(query string) hiveNewsOnDemandResponse {
		t.Helper()
		code, raw := callNews(t, s, http.MethodGet, "/api/news/on-demand?"+query, "", false)
		var resp hiveNewsOnDemandResponse
		if err := json.Unmarshal(raw, &resp); code != http.StatusOK || err != nil {
			t.Fatalf("%s = %d (%v): %s", query, code, err, raw)
		}
		return resp
	}
	day := read("hours=24")
	if e := day.Edition; !e.OnDemand || e.GeneratedFrom != 4 || e.Counts.Merged != 2 || len(e.Repos) != 3 {
		t.Errorf("on demand edition = %+v", e)
	}
	// An on-demand edition is drawn on the same page, so it is illustrated
	// like a published one (hivecommons/hive#28912).
	if day.Edition.Art == nil || len(day.Edition.Art.Pictures) != len(day.Edition.Stories) || len(day.Edition.Art.Signs) != len(day.Edition.Themes) {
		t.Errorf("on demand pictures = %+v", day.Edition.Art)
	}
	if day.RecordShort {
		t.Error("a 24 hour window is inside the record")
	}
	if week := read("hours=168"); !week.RecordShort || week.RecordSince == nil {
		t.Errorf("a window longer than the record must say so: %+v", week)
	}
	store := hivenews.NewStore(hiveNewsDir)
	if archive, err := store.Archive(); err != nil || len(archive) != 0 {
		t.Fatalf("an on-demand edition was archived: %v %v", archive, err)
	}

	published := hivenews.Edition{Version: hivenews.SchemaVersion, Date: now.Format(hivenews.DateLayout), Headline: "Published"}
	if err := store.Publish(published); err != nil {
		t.Fatal(err)
	}
	read("hours=24")
	if got, err := store.Get(published.Date); err != nil || got.Headline != "Published" || got.OnDemand {
		t.Errorf("the published edition changed: %+v %v", got, err)
	}
	if archive, _ := store.Archive(); len(archive) != 1 {
		t.Errorf("archive = %v, want only the published edition", archive)
	}
}
