package hivenews

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBuildDeterministic(t *testing.T) {
	// The same input, in a different order, gives the same stories in the
	// same order (#28899's determinism clause).
	a := items1()
	b := []Item{a[2], a[0], a[1], a[3]}
	ea, err := Build(BuildOptions{Date: "2026-12-30", GeneratedAt: time.Now(), Items: a})
	if err != nil {
		t.Fatal(err)
	}
	eb, err := Build(BuildOptions{Date: "2026-12-30", GeneratedAt: time.Now(), Items: b})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ea.Stories, eb.Stories) {
		t.Fatalf("stories differ for reordered input:\n%+v\n%+v", ea.Stories, eb.Stories)
	}
}

func items1() []Item {
	return []Item{
		{Repo: "org/hive", Number: 2, Kind: KindMerged, Title: "✨ Search every edition of the news",
			At: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)},
		{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "🐛 Search box lost its focus",
			At: time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)},
		{Repo: "org/other", Number: 7, Kind: KindMerged, Title: "📖 Document the docker setup",
			At: time.Date(2026, 12, 30, 7, 0, 0, 0, time.UTC)},
		{Repo: "org/other", Number: 9, Kind: KindMerged, Title: "🌱 Chore: bump docker base image",
			At: time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC)},
	}
}

func TestBuildGroupsBySharedTitleWord(t *testing.T) {
	e, err := Build(BuildOptions{Date: "2026-12-30", GeneratedAt: time.Now(), Items: items1()})
	if err != nil {
		t.Fatal(err)
	}
	// "search" joins #1 and #2; "docker" joins #7 and #9 across repos.
	if len(e.Stories) != 2 {
		t.Fatalf("got %d stories, want 2: %+v", len(e.Stories), e.Stories)
	}
	if len(e.Stories[0].Items) != 2 || e.Stories[0].Items[0].Number != 1 {
		t.Fatalf("first story = %+v, want org/hive#1+#2", e.Stories[0].Items)
	}
	if len(e.Stories[1].Items) != 2 || e.Stories[1].Items[0].Number != 7 {
		t.Fatalf("second story = %+v, want org/other#7+#9", e.Stories[1].Items)
	}
	// One item is in exactly one story.
	seen := map[string]int{}
	for _, st := range e.Stories {
		for _, it := range st.Items {
			seen[fmt.Sprintf("%s#%d", it.Repo, it.Number)]++
		}
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 distinct items, got %v", seen)
	}
	for k, n := range seen {
		if n != 1 {
			t.Fatalf("item %s appears in %d stories", k, n)
		}
	}
}

func TestBuildStoryFacts(t *testing.T) {
	e, err := Build(BuildOptions{Date: "2026-12-30", GeneratedAt: time.Now(), Items: items1()})
	if err != nil {
		t.Fatal(err)
	}
	st := e.Stories[0]
	if st.ID != "story-1" {
		t.Fatalf("story ID = %q, want story-1", st.ID)
	}
	// The headline names the group; the summary cites every item and the
	// counts — and nothing else counts as a fact.
	if st.Summary != "2 pull requests merged: org/hive#1, org/hive#2" {
		t.Fatalf("summary = %q", st.Summary)
	}
	if e.GeneratedFrom != 4 {
		t.Fatalf("GeneratedFrom = %d, want 4", e.GeneratedFrom)
	}
}

func TestBuildThemeAndRepoSections(t *testing.T) {
	e, err := Build(BuildOptions{
		Date: "2026-12-30", GeneratedAt: time.Now(), Items: items1(),
		Repos: []string{"org/hive", "org/other", "org/quiet"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Theme sections: fixed order, upkeep last, only non-empty ones.
	var themeIDs []string
	for _, sec := range e.Sections {
		if sec.Kind == SectionTheme {
			themeIDs = append(themeIDs, sec.ID)
		}
	}
	if !reflect.DeepEqual(themeIDs, []string{"theme-fixed", "theme-docs"}) {
		t.Fatalf("theme sections = %v", themeIDs)
	}
	// Repository sections: every managed repo named, quiet ones too, sorted.
	var repoTitles []string
	for _, sec := range e.Sections {
		if sec.Kind == SectionRepository {
			repoTitles = append(repoTitles, sec.Title)
		}
	}
	if !reflect.DeepEqual(repoTitles, []string{"org/hive", "org/other", "org/quiet"}) {
		t.Fatalf("repo sections = %v", repoTitles)
	}
	for _, sec := range e.Sections {
		if sec.Kind == SectionRepository && sec.Title == "org/quiet" && len(sec.StoryIDs) != 0 {
			t.Fatalf("quiet repo section carries stories: %v", sec.StoryIDs)
		}
	}
}

func TestBuildWhyItMattersPerKind(t *testing.T) {
	// #28901 slice 1: "Why it matters" says what the kind of work is for.
	// One fixed line per theme, naming no item and no result.
	e, err := Build(BuildOptions{Date: "2026-12-30", GeneratedAt: time.Now(), Items: items1()})
	if err != nil {
		t.Fatal(err)
	}
	// story-1's first item is the 🐛 fix, story-2's the 📖 docs entry.
	if got := e.Stories[0].WhyItMatters; got != "Work like this makes things behave the way they should again." {
		t.Fatalf("story-1 why = %q", got)
	}
	if got := e.Stories[1].WhyItMatters; got != "Work like this helps people understand and use the project." {
		t.Fatalf("story-2 why = %q", got)
	}
	for _, st := range e.Stories {
		if strings.Contains(st.WhyItMatters, "#") {
			t.Fatalf("why line cites an item: %q", st.WhyItMatters)
		}
	}
}

func TestBuildSourcesRecordPrivacy(t *testing.T) {
	e, err := Build(BuildOptions{
		Date: "2026-12-30", GeneratedAt: time.Now(), Items: items1(),
		Repos:    []string{"org/hive", "org/other"},
		IsPublic: func(repo string) bool { return repo == "org/hive" },
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Source{{Repo: "org/hive"}, {Repo: "org/other", Private: true}}
	if !reflect.DeepEqual(e.Sources, want) {
		t.Fatalf("sources = %+v, want %+v", e.Sources, want)
	}
}

func TestBuildWindowAndEmptyDay(t *testing.T) {
	e, err := Build(BuildOptions{Date: "2026-12-30", GeneratedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !e.WindowStart.Equal(time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window start = %v", e.WindowStart)
	}
	if !e.WindowEnd.Equal(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window end = %v", e.WindowEnd)
	}
	if len(e.Stories) != 0 || e.GeneratedFrom != 0 {
		t.Fatalf("empty day built stories: %+v", e)
	}
	if _, err := Build(BuildOptions{Date: "2026-12", GeneratedAt: time.Now()}); err == nil {
		t.Fatal("bad date should fail")
	}
}

func TestBuildSummaryCountsByKindAndAuthor(t *testing.T) {
	items := []Item{
		{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "✨ Alpha widget", At: time.Now(), AuthorKind: AuthorAgent},
		{Repo: "org/hive", Number: 2, Kind: KindOpenPR, Title: "✨ Beta widget", At: time.Now(), AuthorKind: AuthorHuman},
		{Repo: "org/hive", Number: 3, Kind: KindIssue, Title: "🐛 Gamma widget", At: time.Now(), AuthorKind: AuthorBot},
	}
	e, err := Build(BuildOptions{Date: "2026-12-30", GeneratedAt: time.Now(), Items: items})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Stories) != 1 {
		t.Fatalf("expected one story grouped on 'widget', got %d", len(e.Stories))
	}
	want := "1 pull request merged, 1 pull request still open, 1 issue opened: " +
		"org/hive#1, org/hive#2, org/hive#3. " +
		"Of these, 1 was written by an AI worker, 1 was opened by a person, 1 was opened by another bot."
	if e.Stories[0].Summary != want {
		t.Fatalf("summary =\n%q\nwant\n%q", e.Stories[0].Summary, want)
	}
}

func TestBuildHeadlineWithoutTitle(t *testing.T) {
	items := []Item{{Repo: "org/hive", Number: 5, Kind: KindMerged, At: time.Now()}}
	e, err := Build(BuildOptions{Date: "2026-12-30", GeneratedAt: time.Now(), Items: items})
	if err != nil {
		t.Fatal(err)
	}
	if e.Stories[0].Headline != "org/hive#5" {
		t.Fatalf("headline = %q, want org/hive#5", e.Stories[0].Headline)
	}
}
