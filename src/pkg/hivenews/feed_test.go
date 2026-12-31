package hivenews

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// feedFixture has three editions of work, and work recorded since.
func feedFixture(t *testing.T) (*Feed, *[]Item) {
	t.Helper()
	store := NewStore(t.TempDir())
	repos := []Repo{{Name: "acme/app"}, {Name: "acme/secret", Private: true}}
	for back := range 3 {
		stop := end.AddDate(0, 0, -back)
		var items []Item
		at := func(n int) time.Time { return stop.Add(-time.Duration(n+1) * time.Minute) }
		for n := range 4 {
			items = append(items, Item{Repo: "acme/app", Number: 1000*back + n, Title: fmt.Sprintf("🐛 Settings break %c", 'a'+n), State: StateMerged, At: at(n)})
		}
		for n := range 30 {
			items = append(items, Item{Repo: "acme/app", Number: 1000*back + 100 + n, Title: fmt.Sprintf("🐛 %s", strings.Repeat(string(rune('a'+n%26)), n+5)), State: StateMerged, At: at(10 + n)})
		}
		items = append(items, Item{Repo: "acme/secret", Number: back + 1, Title: "✨ Hidden plan", State: StateMerged, At: at(50)})
		// Open on every day: told once.
		items = append(items, Item{Repo: "acme/app", Number: 9999, Title: "✨ Dark theme", State: StateOpen, At: stop.Add(time.Hour)})
		in := Input{Date: stop.Format(DateLayout), Start: stop.Add(-24 * time.Hour), End: stop, Now: stop.Add(11 * time.Minute), Repos: repos, Items: items}
		if err := store.Publish(Build(in)); err != nil {
			t.Fatal(err)
		}
	}
	since := []Item{
		{Repo: "acme/app", Number: 9000, Title: "Login is blank", State: StateReported, At: end.Add(2 * time.Hour)},
		{Repo: "acme/app", Number: 9001, Title: "✨ Export", State: StateMerged, At: end.Add(time.Hour)},
		{Repo: "acme/app", Number: 9002, Title: "still open", State: StateOpen, At: end.Add(3 * time.Hour)},
		{Repo: "acme/app", Number: 9003, Title: "before the edition ended", State: StateMerged, At: end.Add(-time.Hour)},
	}
	return &Feed{
		Store: store, Now: func() time.Time { return end.Add(4 * time.Hour) }, Fallback: 24 * time.Hour,
		Since: func(time.Time) Collected { return Collected{Repos: repos, Items: since} },
	}, &since
}

func readFeed(t *testing.T, f *Feed, limit int, between func(page int)) []Card {
	t.Helper()
	var all []Card
	after := ""
	for n := 0; ; n++ {
		p, err := f.Page(after, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Cards) > limit || p.Next != "" && len(p.Cards) != limit {
			t.Fatalf("page %d has %d cards of %d", n, len(p.Cards), limit)
		}
		all = append(all, p.Cards...)
		if p.Next == "" {
			return all
		}
		after = p.Next
		if between != nil {
			between(n)
		}
	}
}

func cardKeys(cards []Card) []string {
	var out []string
	for _, c := range cards {
		out = append(out, c.Key)
	}
	return out
}

func TestFeedPagesJoinWithoutGapOrRepeat(t *testing.T) {
	f, _ := feedFixture(t)
	whole := readFeed(t, f, 1000, nil)
	for i, c := range whole {
		if i > 0 && c.At.After(whole[i-1].At) {
			t.Fatalf("card %d (%v) is newer than the one above it (%v)", i, c.At, whole[i-1].At)
		}
		if c.Picture == "" || c.Headline == "" || c.Summary == "" || c.Why == "" || c.ThemeTitle == "" || len(c.Items) == 0 {
			t.Fatalf("incomplete card: %+v", c)
		}
	}
	keys := cardKeys(whole)
	if sorted := slices.Compact(slices.Sorted(slices.Values(keys))); len(sorted) != len(keys) {
		t.Fatalf("%d cards, %d different keys", len(keys), len(sorted))
	}
	// 2 since; per edition a story about settings, 30 single fixes and one
	// private item; and the open item once.
	if len(whole) != 2+3*32+1 {
		t.Fatalf("%d cards: %v", len(whole), keys)
	}
	for _, limit := range []int{1, 7, 20} {
		if got := cardKeys(readFeed(t, f, limit, nil)); !slices.Equal(got, keys) {
			t.Fatalf("pages of %d give another feed:\n%v\n%v", limit, got, keys)
		}
	}
	if whole[0].Kind != CardItem || whole[0].Headline != "Login is blank" || whole[1].Headline != "Export" {
		t.Fatalf("the newest cards are %q and %q", whole[0].Headline, whole[1].Headline)
	}
}

func TestFeedTellsAnItemOnce(t *testing.T) {
	f, _ := feedFixture(t)
	inStory, alone := map[string]bool{}, map[string]int{}
	for _, c := range readFeed(t, f, 50, nil) {
		for _, it := range c.Items {
			if c.Kind == CardStory {
				inStory[itemKey(it)] = true
			} else {
				alone[itemKey(it)]++
			}
		}
	}
	if len(inStory) == 0 {
		t.Fatal("no story in the feed")
	}
	for key, n := range alone {
		if n > 1 || inStory[key] {
			t.Errorf("%s has %d cards of its own, in a story: %v", key, n, inStory[key])
		}
	}
	if alone["pr:acme/app#9999"] != 1 {
		t.Errorf("work that is open for days has %d cards, want 1", alone["pr:acme/app#9999"])
	}
}

func TestFeedPrivateCardsStandAlone(t *testing.T) {
	f, _ := feedFixture(t)
	private := 0
	for _, c := range readFeed(t, f, 50, nil) {
		for _, repo := range c.Repos {
			if (repo == "acme/secret") != c.Private {
				t.Fatalf("card %s of %v has private %v", c.Key, c.Repos, c.Private)
			}
		}
		if c.Private {
			private++
		}
	}
	if private != 3 {
		t.Fatalf("%d private cards, want 3", private)
	}
}

// Work that is recorded, and an edition that comes out, while someone reads
// change nothing below the place they are at.
func TestFeedKeepsAReadingWhole(t *testing.T) {
	f, since := feedFixture(t)
	want := cardKeys(readFeed(t, f, 10, nil))
	got := cardKeys(readFeed(t, f, 10, func(page int) {
		switch page {
		case 0:
			*since = append(*since, Item{Repo: "acme/app", Number: 9500, Title: "newer", State: StateMerged, At: end.Add(3 * time.Hour)})
		case 1:
			stop := end.Add(24 * time.Hour)
			e := Build(Input{Date: stop.Format(DateLayout), Start: end, End: stop, Now: stop, Repos: []Repo{{Name: "acme/app"}}, Items: *since})
			if err := f.Store.Publish(e); err != nil {
				t.Fatal(err)
			}
		}
	}))
	if !slices.Equal(got, want) {
		t.Fatalf("the reading changed:\n%v\n%v", got, want)
	}
	if first, err := f.Page("", 1); err != nil || first.Cards[0].Key == want[0] {
		t.Fatalf("a new reading does not begin with the new edition: %v, %v", first.Cards, err)
	}
}

func TestFeedWithoutEditionsAndWithADamagedOne(t *testing.T) {
	now := end
	f := &Feed{Store: NewStore(t.TempDir()), Now: func() time.Time { return now }, Fallback: 24 * time.Hour}
	if p, err := f.Page("", 5); err != nil || len(p.Cards) != 0 || p.Cards == nil || p.Next != "" {
		t.Fatalf("empty feed = %+v, %v", p, err)
	}
	f.Since = func(from time.Time) Collected {
		if !from.Equal(now.Add(-24 * time.Hour)) {
			t.Errorf("reads from %v", from)
		}
		return Collected{Items: []Item{{Repo: "acme/new", Number: 1, Title: "First", State: StateMerged, At: now.Add(-time.Hour)}}}
	}
	// A repository nothing is known about counts as private.
	if p, err := f.Page("", 5); err != nil || len(p.Cards) != 1 || !p.Cards[0].Private {
		t.Fatalf("a new hive's feed = %+v, %v", p, err)
	}

	g, _ := feedFixture(t)
	path, err := g.Store.path("2026-12-29")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	cards := readFeed(t, g, 7, nil)
	if last := cards[len(cards)-1]; !strings.Contains(last.At.Format(DateLayout), "2026-12-2") || slices.ContainsFunc(cards, func(c Card) bool { return strings.Contains(c.Key, "2026-12-29") }) {
		t.Fatalf("the feed does not go on past a damaged edition: %v", cardKeys(cards))
	}
}

func TestFeedCursor(t *testing.T) {
	f, _ := feedFixture(t)
	for _, bad := range []string{"x", "~~", "~~1~", "~~a~k", "2026-13-01~~1~k", "~../../etc~1~k"} {
		if _, err := f.Page(bad, 5); !errors.Is(err, ErrBadCursor) {
			t.Errorf("Page(%q) = %v, want ErrBadCursor", bad, err)
		}
	}
	// The day the reader was in is gone: the feed goes on with the one before.
	p, err := f.Page(cursor{newest: "2026-12-30", block: "2026-12-29", at: end, key: "k"}.String(), 5)
	if err != nil || len(p.Cards) != 5 {
		t.Fatalf("page = %+v, %v", p, err)
	}
	path, _ := f.Store.path("2026-12-29")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	p, err = f.Page(cursor{newest: "2026-12-30", block: "2026-12-29", at: end, key: "k"}.String(), 5)
	if err != nil || len(p.Cards) == 0 || p.Cards[0].At.After(end.AddDate(0, 0, -2)) {
		t.Fatalf("page = %v, %v", cardKeys(p.Cards), err)
	}
}

func TestFeedCardsCarryTheStoryPhoto(t *testing.T) {
	day := "2026-12-30"
	e := Edition{Date: day, End: time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC), Stories: []Story{{
		ID: "a", Theme: "feature", Items: []Item{{Repo: "o/r", Number: 7, Title: "t", State: StateMerged}},
		Photo: &Photo{File: strings.Repeat("a", 32) + ".png", Alt: "x", Repo: "o/r", Number: 7},
	}}}
	c := storyCard(e, e.Stories[0])
	if c.Photo == nil || c.Photo.Day != day || c.Photo.File != e.Stories[0].Photo.File {
		t.Fatalf("card photo = %+v", c.Photo)
	}
	if e.Stories[0].Photo.Day != "" {
		t.Fatal("the story's own photo was changed")
	}
	if dayPhoto(e, &Photo{File: "../x"}) != nil {
		t.Fatal("a bad file name was passed on")
	}
}

func TestFeedCardCarriesTheModelMark(t *testing.T) {
	e := Edition{Date: "2026-12-30", End: time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC), Stories: []Story{
		{ID: "a", Theme: "feature", WrittenBy: WrittenByModel, Items: []Item{{Repo: "o/r", Number: 7, Title: "t", State: StateMerged}}},
		{ID: "b", Theme: "feature", Items: []Item{{Repo: "o/r", Number: 8, Title: "t", State: StateMerged}}},
	}}
	if got := storyCard(e, e.Stories[0]).WrittenBy; got != WrittenByModel {
		t.Fatalf("card written_by = %q, want %q", got, WrittenByModel)
	}
	if got := storyCard(e, e.Stories[1]).WrittenBy; got != "" {
		t.Fatalf("a plain story's card written_by = %q", got)
	}
}

func TestBorrowGivesOnDemandStoriesStoredCopies(t *testing.T) {
	st := NewStore(t.TempDir())
	file := strings.Repeat("b", 32) + ".png"
	stored := Edition{Version: 1, Date: "2026-12-30", Start: time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC), End: time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC),
		Stories: []Story{{ID: "a", Items: []Item{{Repo: "O/R", Number: 7}}, Photo: &Photo{File: file, Repo: "O/R", Number: 7}}}}
	if err := st.Publish(stored); err != nil {
		t.Fatal(err)
	}
	e := Edition{Start: stored.Start, Stories: []Story{
		{ID: "x", Items: []Item{{Repo: "o/r", Number: 7}}},
		{ID: "y", Items: []Item{{Repo: "o/r", Number: 8}}},
	}}
	st.Borrow(&e)
	if p := e.Stories[0].Photo; p == nil || p.File != file || p.Day != "2026-12-30" {
		t.Fatalf("borrowed photo = %+v", p)
	}
	if e.Stories[1].Photo != nil {
		t.Fatal("a story with no stored copy got one")
	}
}
