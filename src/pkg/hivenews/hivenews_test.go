package hivenews

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	end   = time.Date(2026, 12, 30, 6, 0, 0, 0, time.UTC)
	start = end.Add(-24 * time.Hour)
)

func item(repo string, n int, state, title string, labels ...string) Item {
	return Item{Repo: repo, Number: n, State: state, Title: title, Labels: labels, URL: "https://forge.test/" + repo + "/" + title, At: end.Add(-time.Duration(n) * time.Minute)}
}

func sample() Input {
	return Input{
		Date: "2026-12-30", Start: start, End: end, Now: end.Add(11 * time.Minute),
		Repos: []Repo{{Name: "acme/app"}, {Name: "acme/site"}, {Name: "acme/tool"}, {Name: "acme/quiet"}, {Name: "acme/secret", Private: true}},
		Items: []Item{
			item("acme/app", 1, StateMerged, "🐛 Settings: save the time zone"),
			item("acme/app", 2, StateMerged, "🐛 fix(ui): settings no longer close by themselves (#12)"),
			item("acme/app", 3, StateMerged, "🐛 [v6] Keep the settings after a restart"),
			item("acme/app", 4, StateMerged, "🐛 Crash on an empty name"),
			item("acme/app", 5, StateOpen, "✨ Dark theme"),
			item("acme/app", 1, StateOpen, "🐛 Settings: save the time zone"), // listed twice
			item("acme/app", 6, StateReported, "Login page is blank", "kind/bug"),
			item("acme/app", 20, StateMerged, "🌱 ci: run the tests on arm"),
			item("acme/site", 21, StateMerged, "ci: run the tests on arm"),
			item("acme/tool", 22, StateMerged, "ci: run the tests on arm"),
			item("acme/secret", 23, StateMerged, "ci: run the tests on arm"),
			item("acme/secret", 24, StateMerged, "🔒 Hide the customer list"),
			item("acme/unlisted", 25, StateMerged, "docs: first page"),
			item("acme/app", 0, StateMerged, "no number"),
			item("acme/app", 9, "closed", "not a state"),
		},
	}
}

func TestBuildTellsEveryItemOnce(t *testing.T) {
	e := Build(sample())
	if e.GeneratedFrom != 12 {
		t.Fatalf("generated from %d items, want 12", e.GeneratedFrom)
	}
	if e.Counts != (Counts{Merged: 10, Open: 1, Reported: 1}) {
		t.Fatalf("counts = %+v", e.Counts)
	}
	seen, ids := map[string]int{}, map[string]bool{}
	for _, s := range e.Stories {
		if ids[s.ID] || s.ID == "" {
			t.Fatalf("story id %q is empty or used twice", s.ID)
		}
		ids[s.ID] = true
		if s.Headline == "" || s.Summary == "" || s.Why == "" || s.Counts.Total() != len(s.Items) {
			t.Fatalf("incomplete story: %+v", s)
		}
		for _, it := range s.Items {
			seen[it.Repo+it.Title+string(rune('0'+it.Number%10))+it.State]++
		}
	}
	if len(seen) != e.GeneratedFrom {
		t.Fatalf("%d items told, want %d: %v", len(seen), e.GeneratedFrom, seen)
	}
	for _, id := range append([]string{e.Lead}, e.Highlights...) {
		if !ids[id] {
			t.Fatalf("front page names story %q, which does not exist", id)
		}
	}
	for _, sec := range e.Themes {
		for _, id := range sec.Stories {
			if !ids[id] {
				t.Fatalf("theme %s names story %q, which does not exist", sec.Theme, id)
			}
		}
	}
}

// A forge may number issues and pull requests apart, so the same number in
// one repository names two items and both are told.
func TestBuildKeepsAnIssueAndAChangeWithTheSameNumber(t *testing.T) {
	e := Build(Input{Date: "2026-12-30", Start: start, End: end, Now: end, Repos: []Repo{{Name: "acme/app"}},
		Items: []Item{
			{Repo: "acme/app", Number: 7, Title: "🐛 Fix the footer", State: StateMerged, At: start},
			{Repo: "acme/app", Number: 7, Title: "Login page is blank", State: StateReported, At: start},
		}})
	if e.GeneratedFrom != 2 || e.Counts != (Counts{Merged: 1, Reported: 1}) {
		t.Fatalf("edition = %d items, counts %+v, want both items", e.GeneratedFrom, e.Counts)
	}
}

func TestBuildIsDeterministic(t *testing.T) {
	want := Build(sample())
	for range 20 {
		in := sample()
		slices.Reverse(in.Items)
		if got := Build(in); !reflect.DeepEqual(got, want) {
			t.Fatal("the same items in another order made another edition")
		}
	}
}

func TestBuildGroupsByTopicAndAcrossProjects(t *testing.T) {
	e := Build(sample())
	find := func(headline string) Story {
		t.Helper()
		for _, s := range e.Stories {
			if s.Headline == headline {
				return s
			}
		}
		var have []string
		for _, s := range e.Stories {
			have = append(have, s.Headline)
		}
		t.Fatalf("no story %q in %q", headline, have)
		return Story{}
	}
	settings := find("app: 3 problems fixed about “settings”")
	if settings.Theme != ThemeFix || settings.Items[1].Title != "Settings no longer close by themselves" {
		t.Fatalf("settings story = %+v", settings)
	}
	if s := find("Run the tests on arm: 3 projects now have this"); len(s.Repos) != 3 || s.Private || s.Theme != ThemeChecks {
		t.Fatalf("rollout = %+v", s)
	}
	if s := find("app: Dark theme"); !strings.HasPrefix(s.Why, "This is not finished yet.") {
		t.Fatalf("open work is told as finished: %q", s.Why)
	}
}

// A story is private or public as a whole, and the edition says which
// repositories it drew on.
func TestBuildKeepsPrivateTextApart(t *testing.T) {
	e := Build(sample())
	if !e.HasPrivate {
		t.Fatal("an edition with private stories does not say so")
	}
	private := map[string]bool{"acme/secret": true, "acme/unlisted": true}
	for _, s := range e.Stories {
		for _, it := range s.Items {
			if private[it.Repo] != s.Private {
				t.Fatalf("story %q (private %v) holds an item of %s", s.ID, s.Private, it.Repo)
			}
		}
	}
	got := map[string]bool{}
	for _, r := range e.Repos {
		got[r.Repo] = r.Private
	}
	if want := map[string]bool{"acme/app": false, "acme/site": false, "acme/tool": false, "acme/quiet": false, "acme/secret": true, "acme/unlisted": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repos = %v, want %v", got, want)
	}
	in := sample()
	in.Items = in.Items[:5]
	if Build(in).HasPrivate {
		t.Fatal("a quiet private repository made the edition private")
	}
}

// "12 other fixes" means nothing without the stories before it, and a list of
// version numbers is not news: neither opens the page.
func TestFrontPageIsNamedNews(t *testing.T) {
	in := sample()
	for n := 100; n < 160; n++ {
		in.Items = append(in.Items, item("acme/app", n, StateMerged, "release: v1.0."+strings.Repeat("1", n-99)), item("acme/app", 2*n+500, StateMerged, "🐛 "+string(rune('a'+n%26))+strings.Repeat("x", n-90)+" broke"))
	}
	e := Build(in)
	if len(e.Highlights) == 0 {
		t.Fatal("no highlights")
	}
	for _, id := range append([]string{e.Lead}, e.Highlights...) {
		for _, s := range e.Stories {
			if s.ID == id && (s.Theme == ThemeRelease || strings.Contains(s.Headline, " other ")) {
				t.Fatalf("front page has %q", s.Headline)
			}
		}
	}
}

// A day of nothing but releases still gets its edition, but a list of
// version numbers never opens the page: no lead, no highlights.
func TestFrontPageEmptyOnAReleaseOnlyDay(t *testing.T) {
	in := sample()
	in.Items = nil
	for n := 100; n < 110; n++ {
		in.Items = append(in.Items, item("acme/app", n, StateMerged, "release: v1.0."+strconv.Itoa(n-99)))
	}
	e := Build(in)
	if e.Lead != "" || len(e.Highlights) != 0 {
		t.Fatalf("front page = %q %v, want neither", e.Lead, e.Highlights)
	}
	if !slices.ContainsFunc(e.Stories, func(s Story) bool { return s.Theme == ThemeRelease }) {
		t.Fatal("the release stories are still told in their section")
	}
}

// The builder measures nothing, so its own words may not compare. Titles are
// quoted from their authors and are taken out first.
func TestBuildMakesNoComparison(t *testing.T) {
	in := sample()
	for i, mark := range []string{"⚠️", "🔒", "✨", "🐛", "📖", "🌱 ci:", "🌱", "release: v1.2.3 ", ""} {
		for j := range 2 {
			in.Items = append(in.Items, item("acme/tool", 300+10*i+j, StateMerged, mark+" zzz"))
		}
	}
	compares := regexp.MustCompile(`(?i)\b(better|worse|faster|slower|safer|harder|easier|improv\w*|matur\w*|than|usual\w*|normal\w*)\b`)
	quoted := regexp.MustCompile(`“[^”]*”`)
	e := Build(in)
	for _, theme := range themes {
		if !slices.ContainsFunc(e.Stories, func(s Story) bool { return s.Theme == theme.theme }) && theme.theme != ThemeRelease {
			t.Errorf("no story of theme %s to read", theme.theme)
		}
	}
	texts := []string{e.Headline, e.Overview}
	for _, theme := range themes {
		texts = append(texts, theme.title, theme.one, theme.many, theme.why)
	}
	for _, s := range e.Stories {
		texts = append(texts, quoted.ReplaceAllString(s.Summary, ""), s.Why)
	}
	for _, text := range texts {
		if m := compares.FindString(text); m != "" {
			t.Errorf("%q compares (%q) without a source", text, m)
		}
	}
}

func TestBuildEmptyAndLate(t *testing.T) {
	in := sample()
	in.Items = nil
	e := Build(in)
	if e.Headline != "A quiet day: nothing was finished" || e.Lead != "" || len(e.Repos) != len(in.Repos) {
		t.Fatalf("quiet edition = %+v", e)
	}
	raw, _ := json.Marshal(e)
	for _, list := range []string{`"stories":[]`, `"themes":[]`, `"highlights":[]`} {
		if !strings.Contains(string(raw), list) {
			t.Fatalf("%s missing: a page would read null as a list", list)
		}
	}
	in = sample()
	in.Late = true
	if got := Build(in).Overview; !strings.Contains(got, "was not recorded") || strings.Contains(got, "being worked on") {
		t.Fatalf("late overview = %q", got)
	}
}

func TestClassifyAndClean(t *testing.T) {
	for _, tc := range []struct {
		title  string
		labels []string
		theme  string
		clean  string
	}{
		{"✨ Add a dark theme", nil, ThemeFeature, "Add a dark theme"},
		{"🌱 ci: let the hive ask (#12, #13)", nil, ThemeChecks, "Let the hive ask"},
		{"feat(api)!: drop the old login", nil, ThemeBreaking, "Drop the old login"},
		{"⚠️ [v6] Rename the file", nil, ThemeBreaking, "Rename the file"},
		{"release: v6.474.4", nil, ThemeRelease, "Version 6.474.4"},
		{"Blank page", []string{"kind/bug", "security"}, ThemeSecurity, "Blank page"},
		{"Fix the footer", nil, ThemeFix, "Fix the footer"},
		{"Note: this stays", nil, ThemeOther, "Note: this stays"},
		{"line\u2028one\u0007\u202e two", nil, ThemeOther, "Line one two"},
		{"🐛", nil, ThemeFix, ""},
	} {
		if got := classify(tc.title, tc.labels); got != tc.theme {
			t.Errorf("classify(%q) = %s, want %s", tc.title, got, tc.theme)
		}
		if got := clean(tc.title); got != tc.clean {
			t.Errorf("clean(%q) = %q, want %q", tc.title, got, tc.clean)
		}
	}
	if got := clean(strings.Repeat("ab ", 200)); len([]rune(got)) > maxTitleRunes {
		t.Errorf("a long title was not cut: %d runes", len([]rune(got)))
	}
}

func TestStoreKeepsEditionsAcrossARestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hive-news")
	s := NewStore(dir)
	if list, err := s.Archive(); err != nil || len(list) != 0 {
		t.Fatalf("empty store = %v, %v", list, err)
	}
	e := Build(sample())
	if err := s.Publish(e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "2026", "12", "30.json")); err != nil {
		t.Fatalf("not stored by year, month and day: %v", err)
	}
	changed := e
	changed.Headline = "Something else"
	if err := NewStore(dir).Publish(changed); !errors.Is(err, ErrPublished) {
		t.Fatalf("second publish = %v, want ErrPublished", err)
	}
	old := e
	old.Date = "2025-01-02"
	if err := s.Publish(old); err != nil {
		t.Fatal(err)
	}
	restarted := NewStore(dir)
	got, err := restarted.Get("2026-12-30")
	if err != nil || got.Headline != e.Headline || got.GeneratedFrom != e.GeneratedFrom || len(got.Stories) != len(e.Stories) {
		t.Fatalf("after a restart: %v, %q", err, got.Headline)
	}
	list, err := restarted.Archive()
	if err != nil || !reflect.DeepEqual(list, []Summary{e.Summary(), old.Summary()}) {
		t.Fatalf("archive = %+v, %v", list, err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*", "*", "*.new*"))
	if len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestStoreRefusesBadDatesAndReportsABrokenFile(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	for _, date := range []string{"", "2026-13-01", "2026-02-30", "../../etc", "2026-12-30/../29"} {
		if _, err := s.Get(date); !errors.Is(err, ErrBadDate) {
			t.Errorf("Get(%q) = %v, want ErrBadDate", date, err)
		}
		if err := s.Publish(Edition{Date: date}); !errors.Is(err, ErrBadDate) {
			t.Errorf("Publish(%q) = %v, want ErrBadDate", date, err)
		}
	}
	if _, err := s.Get("2026-12-30"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing day = %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "2026", "12"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026", "12", "29.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := s.Archive()
	if err != nil || len(list) != 1 || list[0].Date != "2026-12-29" || list[0].Headline != "This edition cannot be read" {
		t.Fatalf("archive = %+v, %v", list, err)
	}
}

func publisher(t *testing.T, now *time.Time, set *Settings, ready *bool) (*Publisher, *[]bool) {
	t.Helper()
	var opens []bool
	return &Publisher{
		Store: NewStore(t.TempDir()), Settings: func() Settings { return *set }, Now: func() time.Time { return *now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Collect: func(_ context.Context, start, end time.Time, withOpen bool) (Collected, bool) {
			opens = append(opens, withOpen)
			it := Item{Repo: "acme/app", Number: end.Day(), Title: "Work", State: StateMerged, At: start}
			return Collected{Repos: []Repo{{Name: "acme/app"}}, Items: []Item{it}}, *ready
		},
	}, &opens
}

func TestPublisherPublishesWhenDueOnce(t *testing.T) {
	zone := time.FixedZone("test", 2*3600)
	now := time.Date(2026, 12, 30, 6, 5, 0, 0, zone)
	set := Settings{Enabled: true, PublishAt: 6 * time.Hour, Window: 24 * time.Hour, Location: zone}
	ready := false
	p, opens := publisher(t, &now, &set, &ready)
	ctx := context.Background()

	if got := p.PublishDue(ctx); got != nil {
		t.Fatalf("published %v before the hive knew its work", got)
	}
	ready = true
	// 06:05 is inside the settling time, so the 30th is not due yet: the
	// 29th is published with the catchUpDays days before it.
	got := p.PublishDue(ctx)
	if len(got) != catchUpDays+1 || got[0] != "2026-12-29" || slices.Contains(got, "2026-12-30") {
		t.Fatalf("published %v", got)
	}
	now = now.Add(10 * time.Minute)
	*opens = nil
	if got := p.PublishDue(ctx); !slices.Equal(got, []string{"2026-12-30"}) {
		t.Fatalf("published %v, want the 30th", got)
	}
	if !slices.Equal(*opens, []bool{true}) {
		t.Fatalf("an edition on time was made without the open work: %v", *opens)
	}
	if got := p.PublishDue(ctx); got != nil {
		t.Fatalf("published %v again", got)
	}
	e, err := p.Store.Get("2026-12-30")
	if err != nil || e.Late || !e.End.Equal(time.Date(2026, 12, 30, 6, 0, 0, 0, zone)) || e.End.Sub(e.Start) != 24*time.Hour {
		t.Fatalf("edition = %+v, %v", e, err)
	}
	if e, err := p.Store.Get("2026-12-27"); err != nil || !e.Late {
		t.Fatalf("a missed day = late %v, %v", e.Late, err)
	}
	if next := NextDue(now, set); !next.Equal(time.Date(2026, 12, 31, 6, 0, 0, 0, zone)) {
		t.Fatalf("next = %v", next)
	}
}

// Every moment belongs to exactly one daily edition, also when the clock goes
// back (a day of 25 hours) or forward (23 hours), and when the publishing
// time is one the clock skips.
func TestWindowsFollowEachOtherAcrossClockChanges(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("no time zone data: %v", err)
	}
	for _, at := range []time.Duration{6 * time.Hour, 2*time.Hour + 30*time.Minute} {
		for _, change := range []struct {
			now   time.Time
			hours float64
		}{
			{time.Date(2026, 11, 3, 12, 0, 0, 0, zone), 25},
			{time.Date(2026, 3, 10, 12, 0, 0, 0, zone), 23},
		} {
			now, ready := change.now, true
			set := Settings{Enabled: true, PublishAt: at, Window: 24 * time.Hour, Location: zone}
			p, _ := publisher(t, &now, &set, &ready)
			dates := p.PublishDue(context.Background())
			if len(dates) != catchUpDays+1 {
				t.Fatalf("published %v", dates)
			}
			// A run on an ordinary day has to agree with the one above.
			next := now.AddDate(0, 0, 1)
			now = next
			dates = append(p.PublishDue(context.Background()), dates...)
			seen := false
			for i := range len(dates) - 1 {
				later, _ := p.Store.Get(dates[i])
				earlier, _ := p.Store.Get(dates[i+1])
				if !later.Start.Equal(earlier.End) {
					t.Errorf("publish at %v: %s begins %v, but %s ended %v", at, later.Date, later.Start, earlier.Date, earlier.End)
				}
				seen = seen || later.End.Sub(later.Start).Hours() == change.hours
			}
			if at == 6*time.Hour && !seen {
				t.Errorf("no edition of %v hours in %v", change.hours, dates)
			}
		}
	}
	// A window that is not whole days keeps its length.
	set := Settings{PublishAt: 6 * time.Hour, Window: 36 * time.Hour, Location: zone}
	last := time.Date(2026, 11, 1, 6, 0, 0, 0, zone)
	if got := last.Sub(windowStart(last, set)); got != set.Window {
		t.Errorf("a 36 hour window is %v long", got)
	}
}

func TestStoreNewestSkipsADamagedEdition(t *testing.T) {
	s := NewStore(t.TempDir())
	if _, ok := s.Newest(nil); ok {
		t.Fatal("an empty store has a newest edition")
	}
	e := Build(sample())
	if err := s.Publish(e); err != nil {
		t.Fatal(err)
	}
	damaged, err := s.path("2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(damaged, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive, err := s.Archive()
	if err != nil || len(archive) != 2 {
		t.Fatalf("archive = %+v, %v", archive, err)
	}
	if got, ok := s.Newest(archive); !ok || got.Date != e.Date {
		t.Fatalf("newest = %q, %v, want %q", got.Date, ok, e.Date)
	}
}

func TestPublisherOffPublishesNothing(t *testing.T) {
	now, ready := end.Add(time.Hour), true
	set := Settings{PublishAt: 6 * time.Hour, Window: 24 * time.Hour, Location: time.UTC}
	p, opens := publisher(t, &now, &set, &ready)
	if got := p.PublishDue(context.Background()); got != nil || len(*opens) != 0 {
		t.Fatalf("a hive with Hive News off read %d windows and published %v", len(*opens), got)
	}
}
