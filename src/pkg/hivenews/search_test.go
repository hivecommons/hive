package hivenews

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func searchEditions() []*Edition {
	mk := func(date string, stories ...Story) *Edition {
		return &Edition{Version: SchemaVersion, Date: date, Stories: stories}
	}
	item := func(n int, title, repo string) Item {
		return Item{Repo: repo, Number: n, Kind: KindMerged, Title: title,
			At: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC), Author: "worker"}
	}
	return []*Edition{
		mk("2026-12-30",
			Story{ID: "story-1", Headline: "✨ Search every edition", Summary: "1 pull request merged: org/hive#2",
				Items: []Item{item(2, "Search every edition of the news", "org/hive")}},
			Story{ID: "story-2", Headline: "🐛 Docker build broke", Summary: "1 pull request merged: org/hive#1",
				Items: []Item{item(1, "Fix the docker build", "org/hive")}},
		),
		mk("2026-12-29",
			Story{ID: "story-1", Headline: "🔒 Harden the proxy", Summary: "1 pull request merged: org/other#7",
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
		{"summary word", "merged", []string{"2026-12-30/story-1", "2026-12-30/story-2", "2026-12-29/story-1"}},
		{"item title", "docker", []string{"2026-12-30/story-2"}},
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
	editions := []*Edition{{
		Version: SchemaVersion, Date: "2026-12-30",
		Stories: []Story{{
			ID: "story-1", Headline: "🐛 Weekend roundup",
			Summary: "1 pull request merged: org/hive#9",
			Items: []Item{{Repo: "org/hive", Number: 9, Kind: KindMerged,
				Title: "Fix the docker build", Author: "worker"}},
		}},
	}}
	if got := Search(editions, "merged docker"); len(got) != 1 || got[0].StoryID != "story-1" {
		t.Fatalf("Search(%q) = %+v, want story-1", "merged docker", got)
	}
	if got := Search(editions, "merged kubernetes"); got != nil {
		t.Fatalf("Search(%q) = %+v, want no results", "merged kubernetes", got)
	}
}

func TestSearchDeterministicOrder(t *testing.T) {
	a := Search(searchEditions(), "merged")
	b := Search(searchEditions(), "merged")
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

func TestSearchStoreScansArchiveAndSkipsCorrupt(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	if err := s.Publish(testEdition("2026-12-30", "✨ Searchable story")); err != nil {
		t.Fatal(err)
	}
	if err := s.Publish(testEdition("2026-12-29", "🐛 Another fix")); err != nil {
		t.Fatal(err)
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

func TestSortEditionsNewest(t *testing.T) {
	editions := []*Edition{
		{Date: "2026-12-28"},
		{Date: "2026-12-30"},
		{Date: "2026-12-29"},
	}
	SortEditionsNewest(editions)
	var got []string
	for _, e := range editions {
		got = append(got, e.Date)
	}
	if !reflect.DeepEqual(got, []string{"2026-12-30", "2026-12-29", "2026-12-28"}) {
		t.Fatalf("dates after sort = %v, want newest first", got)
	}
}

func TestSearchSkipsNilEditions(t *testing.T) {
	editions := []*Edition{nil, searchEditions()[0]}
	got := Search(editions, "docker")
	if len(got) != 1 || got[0].StoryID != "story-2" {
		t.Fatalf("Search with a nil edition = %+v, want 2026-12-30/story-2 only", got)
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
