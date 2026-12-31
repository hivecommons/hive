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
	s.mux = http.NewServeMux()
	registerHiveNewsRoutes(s)
	rr := httptest.NewRecorder()
	s.mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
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

// Search reaches every stored edition, newest first, and each result says
// the edition and story it opens (#28899).
func TestHiveNewsSearchAcrossEditions(t *testing.T) {
	s := hiveNewsFixture(t, time.Now())
	mk := func(date, headline string) hivenews.Edition {
		return hivenews.Edition{Version: hivenews.SchemaVersion, Date: date, Headline: headline,
			Stories: []hivenews.Story{{ID: "story-1", Headline: headline,
				Summary: "1 change finished: myorg/repo1#1",
				Items:   []hivenews.Item{{Repo: "myorg/repo1", Number: 1, State: hivenews.StateMerged, Title: headline}}}}}
	}
	store := hivenews.NewStore(hiveNewsDir)
	for _, e := range []hivenews.Edition{
		mk("2026-12-30", "✨ Search every edition"),
		mk("2026-12-29", "🐛 Unrelated docker fix"),
	} {
		if err := store.Publish(e); err != nil {
			t.Fatal(err)
		}
	}
	var resp hiveNewsSearchResponse
	if code := getNews(t, s, "/api/news/search?q=edition", &resp); code != http.StatusOK {
		t.Fatalf("search: %d", code)
	}
	if resp.Query != "edition" || len(resp.Results) != 1 {
		t.Fatalf("resp = %+v", resp)
	}
	r := resp.Results[0]
	if r.EditionDate != "2026-12-30" || r.StoryID != "story-1" || r.Headline != "✨ Search every edition" {
		t.Fatalf("result = %+v", r)
	}
	if len(r.MatchedNames) != 1 || r.MatchedNames[0] != "myorg/repo1#1" {
		t.Fatalf("matched names = %v", r.MatchedNames)
	}
	// A query that matches nothing answers an empty list, not an error.
	if code := getNews(t, s, "/api/news/search?q=nothing", &resp); code != http.StatusOK || len(resp.Results) != 0 || resp.Results == nil {
		t.Fatalf("no matches: %d %+v", code, resp)
	}
}

// The search narrows by project and theme passed as parameters, offers only
// the choices the archive holds, and an empty query lists the choices
// without results (#28978).
func TestHiveNewsSearchNarrowing(t *testing.T) {
	s := hiveNewsFixture(t, time.Now())
	mk := func(date, repo, theme string) hivenews.Edition {
		return hivenews.Edition{Version: hivenews.SchemaVersion, Date: date, Headline: "news",
			Stories: []hivenews.Story{{ID: "story-1", Theme: theme, Headline: "Docker work", Repos: []string{repo},
				Items: []hivenews.Item{{Repo: repo, Number: 1, State: hivenews.StateMerged, Title: "Docker work"}}}}}
	}
	store := hivenews.NewStore(hiveNewsDir)
	for _, e := range []hivenews.Edition{mk("2026-12-30", "org/a", hivenews.ThemeFix), mk("2026-12-29", "org/b", hivenews.ThemeFeature)} {
		if err := store.Publish(e); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]int{
		"/api/news/search?q=docker":                             2,
		"/api/news/search?q=docker&project=org/a":               1,
		"/api/news/search?q=docker&theme=feature":               1,
		"/api/news/search?q=docker&project=org/a&theme=feature": 0,
		"/api/news/search?q=docker&project=org/a&theme=fix":     1,
		"/api/news/search?q=docker&project=nobody/none":         0,
		"/api/news/search?q=&project=org/a":                     0,
	} {
		var resp hiveNewsSearchResponse
		if code := getNews(t, s, path, &resp); code != http.StatusOK || len(resp.Results) != want {
			t.Errorf("GET %s = %d with %d results, want %d", path, code, len(resp.Results), want)
		}
		if len(resp.Choices.Projects) != 2 || len(resp.Choices.Themes) != 2 {
			t.Errorf("GET %s choices = %+v", path, resp.Choices)
		}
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
	if got := getNews(t, s, "/api/news/search?q=x", nil); got != http.StatusNotFound {
		t.Fatalf("search while switched off = %d", got)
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
// records the ask so the test can pin that the sheet is requested once. The
// picture copy registers a capturing error listener on document at load, so a
// broken photo is removed and the drawn picture under it shows.
const made = [];
global.document = { getElementById: id => els[id] || null, querySelector: () => nav, querySelectorAll: () => [], createElement: () => ({ set rel(v) { this._r = v; }, set href(v) { this._h = v; } }), head: { appendChild: n => made.push(n) }, addEventListener() {} };
global.formatDashboardDateTime = v => String(v);
global.refreshSectionCardShell = () => {}; global.showToast = m => { throw new Error(m); };
const summaries = {}; global.setSectionSummary = (id, t) => { summaries[id] = t; };
global.hiveNewsView = () => {}; global.dashboardScheduleWork = () => Promise.resolve(); global.dashboardSetInterval = () => {};
const story = (id, over) => Object.assign({ id, theme: 'fix', headline: id + ' <b>', summary: 'S', why: 'W', repos: ['o/r'], counts: {}, items: [{ repo: 'o/r', number: 1, title: 'T', url: 'https://forge.test/1', state: 'merged' }] }, over);
const art = { pictures: { s0: '<svg id="p0"></svg>' }, signs: { fix: '<svg id="sign-fix"></svg>' }, sources: { s0: 'Measured <i>' } };
const edition = date => ({ date, art, start: 'a', end: 'b', generated_at: 'c', generated_from: 9, headline: 'Head ' + date, overview: 'O', counts: {},
  lead: 's0', highlights: ['s1'], themes: [{ theme: 'fix', title: 'Problems and fixes', stories: ['s0', 's1', 's2', 's3', 's4', 's5', 's6', 's7', 's8', 's9'] }],
  repos: [{ repo: 'o/r', counts: { merged: 1 }, stories: ['s0', 's9'] }, { repo: 'o/quiet', counts: {}, stories: [] }],
  stories: [story('s0', { private: true, items: [{ repo: 'o/r', number: 2, title: 'bad', url: 'javascript:alert(1)', state: 'open' }] })].concat([1, 2, 3, 4, 5, 6, 7, 8, 9].map(n => story('s' + n, n === 1 ? { written_by: 'model' } : null))) });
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
  assert.equal(out.split('>written by an AI model<').length - 1, 1, 'a story the model wrote is marked in the Newspaper');
  for (let i = 0; i < 10; i++) assert.equal(out.split('id="news-story-s' + i + '"').length - 1, 1, 'story s' + i + ' is told once');
  assert.equal(out.split('<svg id="p0"></svg>').length - 1, 1, 'the story carries its picture');
  assert.ok(out.includes('<svg id="sign-fix"></svg>Problems and fixes'), 'the section heading carries its sign');
  assert.ok(out.includes('How we know</strong> Measured &lt;i&gt;'), 'a comparison shows its source, escaped');
  assert.ok(out.includes('Show 2 more stories'));
  assert.ok(out.includes('No news from: quiet.'));
  // A machine-made picture says so next to the picture and in its alt text.
  const genOut = hiveNewsStoryHTML(story('sg', { photo: { file: 'a'.repeat(32) + '.png', alt: 'Sunset', generated: true, model: 'gpt-image-1' } }), { fix: 'Fixes' });
  assert.ok(genOut.includes('Picture made by a machine (gpt-image-1)'), 'credit shown next to machine-made picture');
  assert.ok(genOut.includes('alt="Picture made by a machine (gpt-image-1): Sunset"'), 'alt text notes machine and model');
  const realOut = hiveNewsStoryHTML(story('sr', { photo: { file: 'b'.repeat(32) + '.png', alt: 'Real screenshot' } }), { fix: 'Fixes' });
  assert.ok(!realOut.includes('Picture made by a machine'), 'real picture has no machine credit');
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

  // A failed poll leaves an on-demand edition on the page (it has no date).
  const served = global.fetch;
  hiveNewsShow(Object.assign(edition('2026-12-31'), { on_demand: true }));
  const onDemand = host.innerHTML;
  global.fetch = async () => { throw new Error('down'); };
  await hiveNewsLoad();
  assert.equal(host.innerHTML, onDemand, 'a failed poll keeps the edition on the page');
  global.fetch = served;

  hiveNewsShow(null);
  const before = draws;
  hiveNewsShow(null);
  assert.equal(draws, before, 'before the first edition a refresh draws nothing either');
  assert.ok(host.innerHTML.includes('There is no edition yet'));

  // The controls above the paper (#28978) are drawn by the script, not
  // served in the initial HTML: the 1 MiB budget that HTML is capped at
  // (#23619) has no room for them. They are inserted before the results
  // box, once, with the ids, classes and actions the static markup carried.
  let chromeHtml = '', chromeWhere = '', chromeDraws = 0;
  els['hive-news-results'] = { hidden: true, innerHTML: '', insertAdjacentHTML: (where, html) => { chromeDraws++; chromeWhere = where; chromeHtml = html; } };
  hiveNewsControls();
  assert.equal(chromeDraws, 1, 'the controls are drawn');
  assert.equal(chromeWhere, 'beforebegin', 'they stand above the results box');
  assert.ok(chromeHtml.includes('id="hive-news-search"') && chromeHtml.includes('data-input-action="hiveNewsSearchInput"'), 'the search box carries its input action');
  assert.ok(chromeHtml.includes('aria-controls="hive-news-results"'), 'the search box says what it controls');
  assert.ok(chromeHtml.includes('id="hive-news-search-count"') && chromeHtml.includes('aria-live="polite"'), 'the result count is announced');
  assert.ok(chromeHtml.includes('id="hive-news-narrow"') && chromeHtml.includes(' hidden>'), 'the narrowing row starts hidden');
  assert.ok(chromeHtml.includes('id="hive-news-project"') && chromeHtml.includes('id="hive-news-theme"') && chromeHtml.includes('data-change-action="hiveNewsSearchInput"'), 'a pick searches again');
  assert.ok(chromeHtml.includes('data-action="hiveNewsClearNarrow" data-arg0="project"') && chromeHtml.includes('data-action="hiveNewsClearNarrow" data-arg0="theme"'), 'each choice clears on its own');
  assert.ok(chromeHtml.includes('data-action="hiveNewsView" data-arg0="paper"') && chromeHtml.includes('data-action="hiveNewsView" data-arg0="feed"'), 'the view switch is drawn');
  els['hive-news-search'] = { value: '' }; // what the inserted markup brings
  hiveNewsControls();
  assert.equal(chromeDraws, 1, 'a second call draws nothing');

  // Search (#28899): the box above the page lists matching stories from
  // every stored edition, and a result opens its story in its edition.
  els['hive-news-search'] = { value: ' docker ' };
  const resultsBox = { hidden: true, innerHTML: '' };
  els['hive-news-results'] = resultsBox;
  const searchCount = { textContent: '' };
  els['hive-news-search-count'] = searchCount;
  const pageFetch = global.fetch;
  global.fetch = async p => ({ ok: true, json: async () => p.indexOf('/api/news/search') === 0 ? {
    query: 'docker', results: [
      { edition_date: '2026-12-30', story_id: 's1', headline: 'D <b>', snippet: 'S', matched_names: ['o/r#2'] },
      { edition_date: '2026-12-29', story_id: 's2', headline: 'H', snippet: 'S2' }
    ] } : { enabled: true, edition: edition(newest), archive: list } });
  await hiveNewsSearch();
  assert.ok(resultsBox.innerHTML.includes('hive-news-result'), 'results are drawn');
  assert.ok(resultsBox.innerHTML.includes('D &lt;b&gt;'), 'result text is escaped');
  assert.ok(resultsBox.innerHTML.includes('data-action="hiveNewsOpenStory" data-arg0="2026-12-30" data-arg1="s1"'), 'a result opens its story in its edition');
  assert.equal(resultsBox.hidden, false);
  assert.equal(searchCount.textContent, '2 stories');
  global.fetch = pageFetch;
  await hiveNewsOpenStory('2026-12-29', 's2');
  assert.equal(_hiveNews.shown, '2026-12-29', 'opening a result shows its edition');
  // From the Feed, a result of the day that is already open shows the Newspaper.
  const viewBefore = global.hiveNewsView;
  let switched = '';
  global.hiveNewsView = v => { switched = v; };
  await hiveNewsOpenStory('2026-12-29', 's2');
  assert.equal(switched, 'paper', 'a result opened from the Feed switches to the Newspaper');
  global.hiveNewsView = viewBefore;
  // Narrowing (#28978): the pick goes to the API as parameters, the lists
  // hold what the archive holds, and each choice clears on its own.
  const projectSel = { value: '', innerHTML: '' }, themeSel = { value: '', innerHTML: '' };
  const projectClear = { hidden: true }, themeClear = { hidden: true }, narrow = { hidden: true };
  els['hive-news-project'] = projectSel; els['hive-news-theme'] = themeSel;
  els['hive-news-project-clear'] = projectClear; els['hive-news-theme-clear'] = themeClear;
  els['hive-news-narrow'] = narrow;
  const asked = [];
  global.fetch = async p => { asked.push(p); return { ok: true, json: async () => ({ results: [], choices: {
    projects: [{ value: 'org/a', title: 'org/a' }], themes: [{ value: 'fix', title: 'Problems fixed' }] } }) }; };
  await hiveNewsSearch();
  assert.equal(narrow.hidden, false, 'the narrowing lists show once the archive has choices');
  assert.ok(projectSel.innerHTML.includes('<option value="org/a">org/a</option>') && themeSel.innerHTML.includes('Problems fixed'));
  assert.equal(asked[0], '/api/news/search?q=docker', 'no pick, no parameter');
  projectSel.value = 'org/a'; themeSel.value = 'fix';
  await hiveNewsSearch();
  assert.equal(asked[1], '/api/news/search?q=docker&project=org%2Fa&theme=fix', 'both picks are passed as parameters');
  assert.equal(projectClear.hidden, false); assert.equal(themeClear.hidden, false);
  assert.ok(resultsBox.innerHTML.includes('No story matches in this project and theme.'), 'an empty narrowed search says so');
  await hiveNewsClearNarrow('theme');
  assert.equal(themeSel.value, '', 'the theme is cleared');
  assert.equal(projectSel.value, 'org/a', 'the project stays');
  assert.equal(asked[2], '/api/news/search?q=docker&project=org%2Fa', 'clearing one choice keeps the other');
  assert.equal(themeClear.hidden, true);
  global.fetch = pageFetch;
  // An emptied box hides the results again.
  els['hive-news-search'].value = '';
  await hiveNewsSearch();
  assert.equal(resultsBox.hidden, true);
  assert.equal(searchCount.textContent, '');
  // An answer that arrives after the box was emptied is not drawn.
  let answer;
  global.fetch = () => new Promise(done => { answer = done; });
  els['hive-news-search'].value = 'docker';
  const late = hiveNewsSearch();
  els['hive-news-search'].value = '';
  await hiveNewsSearch();
  answer({ ok: true, json: async () => ({ results: [{ edition_date: '2026-12-30', story_id: 's1', headline: 'Late', snippet: 'S' }] }) });
  await late;
  assert.equal(resultsBox.hidden, true, 'a late answer does not bring the results back');
  assert.equal(resultsBox.innerHTML, '');
  assert.equal(searchCount.textContent, '');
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
	for _, bad := range []string{`{`, `{"publishAt":"25:00"}`, `{"windowH":0}`, `{"windowH":169}`, `{"enabled":false,"windowH":500}`, `{"imageModelSpendLimitUsd":0}`, `{"imageModelSpendLimitUsd":-1}`} {
		if code, _ := callNews(t, s, http.MethodPut, hiveNewsConfigPath, bad, true); code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", bad, code)
		}
	}
	if !s.deps.Config.NewsEnabled() || s.deps.Config.NewsImageModelEnabled() {
		t.Fatal("a rejected save changed the live config or image model was not off by default")
	}

	// A save is marked, so a reload parked behind a governor cycle keeps it.
	seq := config.DashboardSaveSeq()
	code, raw := callNews(t, s, http.MethodPut, hiveNewsConfigPath,
		`{"enabled":false,"publishAt":"08:30","windowH":168,"showThemes":false,"imageModelEnabled":true,"imageModel":"dall-e-3","imageModelSpendLimitUsd":0.25}`, true)
	if code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", code, raw)
	}
	if config.DashboardSaveSeq() == seq {
		t.Error("the save did not mark the dashboard section as saved")
	}
	cfg := s.deps.Config
	if set := hiveNewsSettings(s); set.Enabled || set.PublishAt != 8*time.Hour+30*time.Minute || set.Window != 7*24*time.Hour {
		t.Errorf("settings after the save = %+v", set)
	}
	if !cfg.NewsImageModelEnabled() || cfg.NewsImageModel() != "dall-e-3" || cfg.NewsImageModelSpendLimitUSD() != 0.25 {
		t.Errorf("image model settings = enabled:%v model:%q limit:%v", cfg.NewsImageModelEnabled(), cfg.NewsImageModel(), cfg.NewsImageModelSpendLimitUSD())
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

// The Feed has what was recorded after the newest edition on top, without
// asking a code host, and pages back through the editions.
func TestHiveNewsFeedRoute(t *testing.T) {
	now := time.Now()
	due := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	s := hiveNewsFixture(t, due)
	s.deps.Config.Dashboard.News.PublishAt = "00:00"
	p := hiveNewsPublisher(s)
	p.Now = func() time.Time { return due.Add(time.Hour) }
	if got := p.PublishDue(context.Background()); len(got) == 0 {
		t.Fatal("nothing published")
	}
	var first, second hivenews.FeedPage
	if code := getNews(t, s, "/api/news/feed?limit=2", &first); code != http.StatusOK || len(first.Cards) != 2 || first.Next == "" {
		t.Fatalf("first page: %d %+v", code, first)
	}
	// Reported and merged after the edition's end: on top, not in it.
	for i, want := range []string{"Next day's plan", "Next day"} {
		if c := first.Cards[i]; c.Headline != want || c.Kind != hivenews.CardItem {
			t.Fatalf("card %d is %q (%s), want %q", i, c.Headline, c.Kind, want)
		}
	}
	if code := getNews(t, s, "/api/news/feed?limit=50&after="+url.QueryEscape(first.Next), &second); code != http.StatusOK || second.Next != "" {
		t.Fatalf("second page: %d %+v", code, second)
	}
	seen := map[string]bool{}
	for _, c := range append(first.Cards, second.Cards...) {
		if seen[c.Key] {
			t.Errorf("card %s is there twice", c.Key)
		}
		seen[c.Key] = true
		if c.Private != (c.Repos[0] == "myorg/repo2") {
			t.Errorf("card %s of %v has private %v", c.Key, c.Repos, c.Private)
		}
	}
	if len(seen) < 4 {
		t.Fatalf("the feed has %d cards: %v", len(seen), seen)
	}
	if code := getNews(t, s, "/api/news/feed?after=nonsense", nil); code != http.StatusBadRequest {
		t.Errorf("a made-up place = %d", code)
	}
	off := false
	s.deps.Config.Dashboard.News.Enabled = &off
	if code := getNews(t, s, "/api/news/feed", nil); code != http.StatusNotFound {
		t.Errorf("the feed while switched off = %d", code)
	}
}

// The Feed adds older cards below what is on the page, counts newer ones
// without drawing them, and starts again only when the reader asks.
func TestHiveNewsFeedPage(t *testing.T) {
	html := indexHTML(t)
	paper := indexSliceBetween(t, html, "    // ---- Hive News (hivecommons/hive#28901)", "    // ---- end Hive News")
	feed := indexSliceBetween(t, html, "    // ---- Hive News: the Feed (hivecommons/hive#28914)", "    // ---- end Hive News: the Feed")
	runNodeScript(t, `
const assert = require('node:assert/strict');
`+jsFunc(t, html, "esc")+`
const mk = over => Object.assign({ hidden: false, attrs: {}, _h: '', writes: 0, scrollTop: 0, rect: { top: 5000 }, focused: 0,
  get innerHTML() { return this._h; }, set innerHTML(v) { this._h = v; this.writes++; },
  insertAdjacentHTML(where, h) { assert.equal(where, 'beforeend'); this._h += h; },
  setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; }, addEventListener() {},
  getClientRects() { return feedHost.hidden ? [] : [1]; }, getBoundingClientRect() { return this.rect; },
  querySelector(q) { return q === 'button' && this._h.includes('<button') ? {} : null; }, focus() { this.focused++; } }, over);
const bar = mk(), end = mk(), firstCard = mk(), list = mk({ get firstElementChild() { return firstCard; } });
const feedHost = mk({ hidden: true, querySelector: q => ({ '.news-feed-bar': bar, '.news-feed-list': list, '.news-feed-end': end })[q], get firstElementChild() { return this._h ? bar : null; } });
const paperHost = mk(), section = mk({ id: 'hive-news-section', scrollHeight: 9000, clientHeight: 800 });
const buttons = ['paper', 'feed'].map(v => mk({ attrs: { 'data-arg0': v } }));
const els = { 'hive-news': paperHost, 'hive-news-feed': feedHost, 'hive-news-feed-end': end, 'hive-news-section': section };
global.document = { getElementById: id => els[id] || null, querySelectorAll: () => buttons, querySelector: () => null, addEventListener() {}, createElement: () => ({}), head: { appendChild() {} }, scrollingElement: mk() };
global.window = { innerHeight: 800, addEventListener() {} };
global.getComputedStyle = () => ({ overflowY: 'auto' });
const frames = []; global.requestAnimationFrame = fn => frames.push(fn);
const store = {}, tab = {}; global.hivePrefs = { text: k => store[k] || '', set: (k, v) => { store[k] = v; }, session: { get: k => tab[k] || null, set: (k, v) => { tab[k] = v; } } };
global.setTimeout = () => 1; global.sectionReaderScrolledAt = () => 0; global.sectionScrollIntended = () => {}; global.sectionToTop = s => { s.scrollTop = 0; };
global.formatDashboardDateTime = v => String(v); global.refreshSectionCardShell = global.setSectionSummary = () => {};
global.dashboardScheduleWork = () => Promise.resolve(); global.dashboardSetInterval = () => {};
const card = (n, over) => Object.assign({ key: 'k' + n, kind: 'item', at: new Date(1e12 + n * 1e6).toISOString(), theme: 'fix', theme_title: 'Problems and fixes', headline: 'H' + n + ' <b>', summary: 'S', why: 'W', repos: ['o/r'], counts: {}, picture: '<svg></svg>', items: [{ repo: 'o/r', number: n, title: 'T', url: 'https://forge.test/' + n, state: 'merged' }] }, over);
let cards = [9, 8, 7, 6, 5, 4, 3, 2, 1].map(n => card(n)), asked = [], fail = false;
cards[1] = card(8, { kind: 'story', private: true, items: [{ repo: 'o/r', number: 80, title: 'bad', url: 'javascript:alert(1)', state: 'open' }, { repo: 'o/r', number: 81, title: 'T', state: 'merged' }] });
cards[2] = card(7, { kind: 'story', written_by: 'model' });
global.fetch = async p => { asked.push(p); if (fail) throw new Error('down'); const after = new URL(p, 'http://x').searchParams.get('after'); const from = after ? cards.findIndex(c => c.key === after) + 1 : 0; const got = cards.slice(from, from + 3); return { ok: true, json: async () => ({ cards: got, next: from + 3 < cards.length ? got[2].key : '' }) }; };
`+paper+feed+`
const drawn = () => [...list.innerHTML.matchAll(/data-news-card="([^"]*)"/g)].map(m => m[1]);
const settle = async () => { for (let i = 0; i < 20; i++) await Promise.resolve(); };
const frame = async () => { frames.splice(0).forEach(fn => fn()); await settle(); };
(async () => {
  hiveNewsView('', false);
  assert.ok(feedHost.hidden && !paperHost.hidden && !store['hive.dashboard.newsView'], 'the newspaper is what a new reader gets');
  assert.equal(asked.length, 0, 'the feed is not loaded before it is asked for');
  section.scrollTop = 300;
  hiveNewsView('feed'); await settle();
  assert.ok(!feedHost.hidden && paperHost.hidden);
  assert.equal(store['hive.dashboard.newsView'], 'feed', 'the choice is remembered');
  assert.deepEqual(buttons.map(b => b.attrs['aria-pressed']), ['false', 'true']);
  assert.deepEqual(drawn(), ['k9', 'k8', 'k7']);
  assert.ok(!list.innerHTML.includes('<b>') && !list.innerHTML.includes('javascript:'), 'text is escaped and only web links are links');
  assert.equal(list.innerHTML.split('🔒 private').length - 1, 1);
  assert.equal(list.innerHTML.split('>written by an AI model<').length - 1, 1, 'a model-written story is marked in the Feed too');
  assert.ok(list.innerHTML.includes('Read the 2 items behind this story') && list.innerHTML.includes('Open #9 in r'));
  assert.equal(list.attrs['aria-busy'], 'false');

  await frame();
  assert.equal(drawn().length, 3, 'the end is far below the screen: nothing is loaded');
  end.rect = { top: 1500 };
  const before = list.innerHTML, writes = list.writes;
  hiveNewsFeedQueue(); hiveNewsFeedQueue(); await frame();
  assert.deepEqual(drawn(), ['k9', 'k8', 'k7', 'k6', 'k5', 'k4'], 'near the end the next page comes');
  assert.ok(list.innerHTML.startsWith(before) && list.writes === writes, 'the cards on the page are not drawn again');

  // Newer cards arrive while the reader is in the middle.
  end.rect = { top: 5000 }; section.scrollTop = 2000;
  await frame(); await hiveNewsFeedCheck();
  assert.equal(bar.innerHTML, '', 'nothing new, no bar');
  cards = [card(11), card(10)].concat(cards);
  const page = list.innerHTML;
  await hiveNewsFeedCheck();
  assert.ok(bar.innerHTML.includes('>2 new<'), bar.innerHTML);
  assert.ok(list.innerHTML === page && section.scrollTop === 2000, 'the page stands still');
  const barWrites = bar.writes;
  await hiveNewsFeedCheck();
  assert.equal(bar.writes, barWrites, 'the same count is not drawn again');
  end.rect = { top: 100 };
  hiveNewsFeedQueue(); await frame();
  assert.deepEqual(drawn(), ['k9', 'k8', 'k7', 'k6', 'k5', 'k4', 'k3', 'k2', 'k1'], 'reading on neither repeats nor pulls in new cards');
  assert.equal(end.innerHTML, 'That is all the news there is.');
  cards = [14, 13, 12].map(n => card(n)).concat(cards);
  await hiveNewsFeedCheck();
  assert.ok(bar.innerHTML.includes('>3+ new<'), 'a whole page of new cards may not be all');
  end.rect = { top: 5000 };
  await hiveNewsFeedNew();
  assert.deepEqual(drawn(), ['k14', 'k13', 'k12']);
  assert.ok(section.scrollTop === 0 && firstCard.focused === 1 && bar.innerHTML === '', 'the click goes to the newest card');

  // An older card that was never reached is not news.
  assert.deepEqual(hiveNewsFeedFresh([card(9), card(3)], new Set(['k9']), card(8).at), { n: 0, more: false });

  // The way back to each view's own place.
  section.scrollTop = 700;
  hiveNewsView('paper');
  assert.equal(section.scrollTop, 300);
  const count = asked.length;
  await hiveNewsFeedCheck(); hiveNewsFeedQueue(); await frame();
  assert.equal(asked.length, count, 'the feed asks nothing while the newspaper is open');
  hiveNewsView('feed'); await settle();
  assert.equal(section.scrollTop, 700);
  assert.equal(drawn().length, 3, 'the cards are still there');

  assert.ok(hiveNewsFeedKeepsPlace('hive-news-section') && !hiveNewsFeedKeepsPlace('repos-section'), 'the menu comes back to the card');
  // A reload goes down to the card the reader was at.
  Object.assign(_hiveNewsFeed, { view: '', open: false, keys: new Set(), next: '' });
  tab['hive.dashboard.newsFeedPlace'] = { key: 'k7', off: -40 };
  const cardEl = mk({ attrs: { 'data-news-card': 'k7' }, rect: { top: 900 } });
  document.querySelectorAll = q => q.includes('data-news-card') ? [cardEl] : buttons;
  section.rect = { top: 100 }; section.scrollTop = 0; asked = [];
  hiveNewsView('feed', false); await settle(); await settle();
  assert.deepEqual(drawn(), ['k14', 'k13', 'k12', 'k11', 'k10', 'k9', 'k8', 'k7', 'k6']);
  assert.equal(section.scrollTop, 840, 'the card is back where it was');
  assert.ok(asked.every(a => a.includes('limit=50')));
  hiveNewsView('paper', false); await hiveNewsFeedMore(true); hiveNewsView('feed', false);

  fail = true; end.rect = { top: 100 }; hiveNewsFeedQueue(); await frame();
  assert.ok(end.innerHTML.includes('could not be loaded') && end.innerHTML.includes('hiveNewsFeedMore'));
  const tries = asked.length; hiveNewsFeedQueue(); await frame();
  assert.equal(asked.length, tries, 'a failed page is not asked for again and again');
  fail = false; await hiveNewsFeedMore(); assert.equal(drawn().length, 6);
})().catch(err => { console.error(err); process.exit(1); });
`)
}

// A copy of a real picture is served only when the edition lists it, with
// a type from its content, and nothing else under the folder is reachable.
func TestHiveNewsServesOnlyListedPictures(t *testing.T) {
	s := hiveNewsFixture(t, time.Now())
	store := hivenews.NewStore(hiveNewsDir)
	png := append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)
	listed, unlisted := strings.Repeat("a", 32)+".png", strings.Repeat("b", 32)+".png"
	for _, f := range []string{listed, unlisted} {
		if err := store.SaveImage("2026-12-30", f, png); err != nil {
			t.Fatal(err)
		}
	}
	e := hivenews.Edition{Version: hivenews.SchemaVersion, Date: "2026-12-30", Stories: []hivenews.Story{{ID: "a", Photo: &hivenews.Photo{File: listed, Alt: "x"}}}}
	if err := store.Publish(e); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerHiveNewsRoutes(&Server{mux: mux, deps: s.deps, logger: s.logger})
	get := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr
	}
	base := "/api/news/2026/12/30/image/"
	if rr := get(base + listed); rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "image/png" || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("listed: %d %v", rr.Code, rr.Header())
	}
	for _, p := range []string{base + unlisted, base + "..%2f30.json", base + "x.png", "/api/news/2026/12/29/image/" + listed} {
		if rr := get(p); rr.Code != http.StatusNotFound {
			t.Errorf("%s answered %d", p, rr.Code)
		}
	}
}

// The narrowing lists stay out of sight until there is something to narrow:
// their display rule outranks the browser's own rule for hidden, so the sheet
// has to say it (#28978).
func TestHiveNewsNarrowRowHides(t *testing.T) {
	css, err := os.ReadFile("static/hive-news.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), ".hive-news-narrow[hidden] { display: none; }") {
		t.Fatal("hive-news.css does not hide .hive-news-narrow[hidden]")
	}
}
