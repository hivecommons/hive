package hivenews

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func searchEditions() []Edition {
	mk := func(date string, stories ...Story) Edition {
		return Edition{Version: SchemaVersion, Date: date, Stories: stories}
	}
	item := func(n int, title, repo string) Item {
		return Item{Repo: repo, Number: n, State: StateMerged, Title: title,
			At: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}
	}
	return []Edition{
		mk("2026-12-30",
			Story{ID: "story-1", Headline: "✨ Search every edition", Summary: "1 change finished: org/hive#2",
				Items: []Item{item(2, "Search every edition of the news", "org/hive")}},
			Story{ID: "story-2", Headline: "🐛 Docker build broke", Summary: "1 change finished: org/hive#1",
				Why:   "Work like this keeps people's work safe from mistakes.",
				Items: []Item{item(1, "Fix the docker build", "org/hive")}},
		),
		mk("2026-12-29",
			Story{ID: "story-1", Headline: "🔒 Harden the proxy", Summary: "1 change finished: org/other#7",
				Items: []Item{item(7, "Harden the proxy proof header", "org/other")}},
		),
	}
}

func TestSearchMatchesEachField(t *testing.T) {
	editions := searchEditions()
	cases := []struct {
		name  string
		query string
		want  []string // edition/story pairs, in order
	}{
		{"headline", "edition", []string{"2026-12-30/story-1"}},
		{"summary word", "finished", []string{"2026-12-30/story-1", "2026-12-30/story-2", "2026-12-29/story-1"}},
		{"why it matters", "mistakes", []string{"2026-12-30/story-2"}},
		{"item title", "proof", []string{"2026-12-29/story-1"}},
		{"repo name", "org/other", []string{"2026-12-29/story-1"}},
		{"item number bare", "7", []string{"2026-12-29/story-1"}},
		{"item number anchored", "#2", []string{"2026-12-30/story-1"}},
		{"case insensitive", "DOCKER", []string{"2026-12-30/story-2"}},
		{"all terms must match", "docker hive", []string{"2026-12-30/story-2"}},
		{"term missing everywhere", "kubernetes", nil},
		{"stopword only", "the", nil},
		{"empty", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Search(editions, tc.query)
			var keys []string
			for _, r := range got {
				keys = append(keys, r.EditionDate+"/"+r.StoryID)
			}
			if len(tc.want) == 0 {
				if len(keys) != 0 {
					t.Fatalf("Search(%q) = %v, want no results", tc.query, keys)
				}
				return
			}
			if !reflect.DeepEqual(keys, tc.want) {
				t.Fatalf("Search(%q) = %v, want %v", tc.query, keys, tc.want)
			}
		})
	}
}

func TestSearchTermsMaySpanStoryAndItemText(t *testing.T) {
	// #28899: every term must appear somewhere in the story. One term can
	// sit in the summary and another in an item's title; requiring all
	// terms in one pool or the other would miss the story.
	editions := []Edition{{
		Version: SchemaVersion, Date: "2026-12-30",
		Stories: []Story{{
			ID: "story-1", Headline: "🐛 Weekend roundup",
			Summary: "1 change finished: org/hive#9",
			Items: []Item{{Repo: "org/hive", Number: 9, State: StateMerged,
				Title: "Fix the docker build"}},
		}},
	}}
	if got := Search(editions, "finished docker"); len(got) != 1 || got[0].StoryID != "story-1" {
		t.Fatalf("Search(%q) = %+v, want story-1", "finished docker", got)
	}
	if got := Search(editions, "finished kubernetes"); got != nil {
		t.Fatalf("Search(%q) = %+v, want no results", "finished kubernetes", got)
	}
}

func TestSearchDeterministicOrder(t *testing.T) {
	a := Search(searchEditions(), "finished")
	b := Search(searchEditions(), "finished")
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("same query gave different orders:\n%+v\n%+v", a, b)
	}
	// Newest edition first, story order within an edition.
	if a[0].EditionDate != "2026-12-30" || a[0].StoryID != "story-1" || a[2].EditionDate != "2026-12-29" {
		t.Fatalf("order = %+v", a)
	}
}

func TestSearchResultOpensStoryInItsEdition(t *testing.T) {
	res := Search(searchEditions(), "proxy")
	if len(res) != 1 {
		t.Fatalf("results = %+v", res)
	}
	r := res[0]
	if r.EditionDate != "2026-12-29" || r.StoryID != "story-1" || r.Headline != "🔒 Harden the proxy" {
		t.Fatalf("result = %+v", r)
	}
	if len(r.MatchedNames) != 1 || r.MatchedNames[0] != "org/other#7" {
		t.Fatalf("matched names = %v", r.MatchedNames)
	}
}

func TestSearchSkipsAnUnreadableEdition(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	for _, day := range []struct {
		date     string
		headline string
	}{
		{"2026-12-30", "✨ Searchable story"},
		{"2026-12-29", "🐛 Another fix"},
	} {
		e := Edition{Version: SchemaVersion, Date: day.date, Headline: day.headline,
			Stories: []Story{{ID: "story-1", Headline: day.headline, Items: []Item{{Repo: "org/hive", Number: 1, Title: day.headline}}}}}
		if err := s.Publish(e); err != nil {
			t.Fatal(err)
		}
	}
	// A corrupt edition file must not blank the search.
	corrupt := filepath.Join(dir, "2026", "12", "28.json")
	os.MkdirAll(filepath.Dir(corrupt), 0o755)
	os.WriteFile(corrupt, []byte("{not json"), 0o644)

	got := SearchStore(s, "searchable")
	if len(got) != 1 || got[0].EditionDate != "2026-12-30" {
		t.Fatalf("SearchStore = %+v", got)
	}
	if got2 := SearchStore(s, "another"); len(got2) != 1 || got2[0].EditionDate != "2026-12-29" {
		t.Fatalf("SearchStore = %+v", got2)
	}
	if got3 := SearchStore(nil, "x"); got3 != nil {
		t.Fatalf("nil store = %+v", got3)
	}
}

func TestSearchTerms(t *testing.T) {
	cases := []struct {
		query string
		want  []string
	}{
		{"", nil},
		{"the", nil},
		{"Docker BUILD", []string{"docker", "build"}},
		{"#28899", []string{"28899"}},
		{"28899 news", []string{"28899", "news"}},
		{"a ci", []string{"ci"}},
	}
	for _, tc := range cases {
		if got := searchTerms(tc.query); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("searchTerms(%q) = %v, want %v", tc.query, got, tc.want)
		}
	}
}

func narrowEditions() []Edition {
	es := searchEditions()
	es[0].Stories[0].Theme, es[0].Stories[0].Repos = ThemeFeature, []string{"org/hive"}
	es[0].Stories[1].Theme, es[0].Stories[1].Repos = ThemeFix, []string{"org/hive"}
	es[1].Stories[0].Theme, es[1].Stories[0].Repos = ThemeSecurity, []string{"org/other"}
	return es
}

func TestSearchNarrowedByProjectAndTheme(t *testing.T) {
	es := narrowEditions()
	count := func(query string, f SearchFilter) int { return len(Search(es, query, f)) }

	if got := count("docker", SearchFilter{}); got != 1 {
		t.Fatalf("unfiltered docker = %d", got)
	}
	if got := count("proxy", SearchFilter{Project: "org/hive"}); got != 0 {
		t.Errorf("proxy in org/hive = %d, want 0", got)
	}
	if got := count("proxy", SearchFilter{Project: "org/other"}); got != 1 {
		t.Errorf("proxy in org/other = %d, want 1", got)
	}
	if got := count("edition", SearchFilter{Theme: ThemeFeature}); got != 1 {
		t.Errorf("edition by theme feature = %d, want 1", got)
	}
	if got := count("docker", SearchFilter{Theme: ThemeFeature}); got != 0 {
		t.Errorf("docker by theme feature = %d, want 0", got)
	}
	if got := count("docker", SearchFilter{Project: "org/hive", Theme: ThemeFix}); got != 1 {
		t.Errorf("docker by both = %d, want 1", got)
	}
	if got := count("docker", SearchFilter{Project: "org/other", Theme: ThemeFix}); got != 0 {
		t.Errorf("docker, wrong project and right theme = %d, want 0", got)
	}
	if got := count("docker", SearchFilter{Project: "nobody/nothing"}); got != 0 {
		t.Errorf("unknown project = %d, want 0", got)
	}
}

func TestChoicesOfOffersOnlyWhatExists(t *testing.T) {
	c := ChoicesOf(narrowEditions())
	var projects, themes []string
	for _, p := range c.Projects {
		projects = append(projects, p.Value)
	}
	for _, th := range c.Themes {
		themes = append(themes, th.Value+"="+th.Title)
	}
	if !reflect.DeepEqual(projects, []string{"org/hive", "org/other"}) {
		t.Errorf("projects = %v", projects)
	}
	if len(themes) != 3 || themes[0] != ThemeSecurity+"="+themeOf(ThemeSecurity).title {
		t.Errorf("themes = %v", themes)
	}
	if e := ChoicesOf(nil); e.Projects == nil || e.Themes == nil || len(e.Projects)+len(e.Themes) != 0 {
		t.Errorf("empty choices = %+v", e)
	}
	if e := StoreChoices(nil); len(e.Projects) != 0 {
		t.Errorf("nil store = %+v", e)
	}
}
