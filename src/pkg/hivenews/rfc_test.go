package hivenews

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseStoryRef(t *testing.T) {
	if r, err := ParseStoryRef("2026-12-30|app-fix-1"); err != nil || r.OnDemand() || r.Date != "2026-12-30" || r.ID != "app-fix-1" {
		t.Errorf("stored = %+v %v", r, err)
	}
	r, err := ParseStoryRef("2026-12-30T01:00:00.5Z|2026-12-30T07:00:00Z|app-fix-1")
	if err != nil || !r.OnDemand() || r.ID != "app-fix-1" || r.End.Sub(r.Start) != 6*time.Hour-500*time.Millisecond {
		t.Errorf("on demand = %+v %v", r, err)
	}
	r, err = ParseStoryRef("2026-12-30T01:00:00Z|2026-12-30T07:00:00Z|2026-12-30T07:00:00.5Z|app-fix-1")
	if err != nil || !r.OnDemand() || r.ID != "app-fix-1" || r.Made.Sub(r.End) != 500*time.Millisecond {
		t.Errorf("on demand with its making = %+v %v", r, err)
	}
	for _, bad := range []string{"", "x", "2026-12-30|", "2026-12-30|../..", "2026-13-01|a", "../x|a", "2026-12-30T07:00:00Z|2026-12-30T07:00:00Z|a", "a|b|c", "a|b|c|d", "2026-12-30T01:00:00Z|2026-12-30T07:00:00Z|not-a-time|a"} {
		if _, err := ParseStoryRef(bad); !errors.Is(err, ErrBadStoryRef) {
			t.Errorf("%q = %v, want ErrBadStoryRef", bad, err)
		}
	}
}

func rfcStory(date, headline string, items ...Item) RFCStory {
	return RFCStory{Edition: Edition{Date: date}, Story: Story{ID: "s", Headline: headline, Summary: "The summary.", Why: "The reason.", Items: items}}
}

func TestDraftRFC(t *testing.T) {
	fix := Item{Repo: "o/app", Number: 1, Title: "Fix <b> the [footer](x)", URL: "https://forge.test/1", State: StateMerged}
	draft := DraftRFC([]RFCStory{
		rfcStory("2026-12-30", "app: two fixes", fix, Item{Repo: "o/app", Number: 2, Title: "Menu", URL: "javascript:alert(1)", State: StateOpen}),
		rfcStory("2026-12-29", "web: reports", fix, Item{Repo: "o/web", Number: 3, Title: "Slow", State: StateReported}),
	})
	if draft.Title != "RFC: app: two fixes (and 1 more)" {
		t.Errorf("title = %q", draft.Title)
	}
	at := -1
	for _, want := range []string{
		"## The problem", "**app: two fixes**", "The summary.", "Why it matters: The reason.", "**web: reports**",
		"## What was already done", `- [o/app#1](https://forge.test/1): Fix &lt;b> the \[footer](x)`,
		"## Still open", "- o/app#2: Menu", "- o/web#3: Slow",
		"## Proposal", "## Open questions",
		"- Edition of 2026-12-30: app: two fixes", "- Edition of 2026-12-29: web: reports",
	} {
		i := strings.Index(draft.Body, want)
		if i <= at {
			t.Fatalf("%q is missing or out of order in:\n%s", want, draft.Body)
		}
		at = i
	}
	if n := strings.Count(draft.Body, "https://forge.test/1"); n != 1 {
		t.Errorf("an item of two stories is listed %d times", n)
	}
	if strings.Contains(draft.Body, "javascript:") {
		t.Error("a link that is not a web address was kept")
	}

	onDemand := rfcStory("2026-12-30", strings.Repeat("long ", 80))
	onDemand.Edition.OnDemand = true
	onDemand.Edition.Start = time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	onDemand.Edition.End = time.Date(2026, 12, 30, 7, 0, 0, 0, time.UTC)
	one := DraftRFC([]RFCStory{onDemand})
	if n := len([]rune(one.Title)); n > maxRFCTitleRunes || !strings.HasSuffix(one.Title, "…") {
		t.Errorf("title of %d characters: %q", n, one.Title)
	}
	if !strings.Contains(one.Body, "Edition made for 2026-12-30 01:00 to 2026-12-30 07:00 UTC") {
		t.Errorf("the window is not named:\n%s", one.Body)
	}
	two := DraftRFC([]RFCStory{onDemand, onDemand})
	if n := len([]rune(two.Title)); n > maxRFCTitleRunes || !strings.HasSuffix(two.Title, "… (and 1 more)") {
		t.Errorf("title of %d characters: %q", n, two.Title)
	}
	if none := DraftRFC(nil); none.Title != "" || !strings.Contains(none.Body, "## Proposal") || strings.Contains(none.Body, "Hive News") {
		t.Errorf("empty draft = %+v", none)
	}
}

func TestNamesItemOf(t *testing.T) {
	s := Story{Items: []Item{{Repo: "o/app", Number: 1, URL: "https://forge.test/o/app/1"}, {Repo: "o/web", Number: 7}}}
	for text, want := range map[string]bool{
		"see O/App#1.":                          true,
		"https://forge.test/o/app/1":            true,
		"o/app#12 and then o/app#1":             true,
		"o/web#7":                               true,
		"o/app#12, https://forge.test/o/app/12": false,
		"nothing":                               false,
	} {
		if got := NamesItemOf(text, s); got != want {
			t.Errorf("%q = %v, want %v", text, got, want)
		}
	}
}

func TestEditionFind(t *testing.T) {
	e := Edition{Stories: []Story{{ID: "a"}, {ID: "b", Headline: "B"}}}
	if s, ok := e.Find("b"); !ok || s.Headline != "B" {
		t.Errorf("b = %+v %v", s, ok)
	}
	if _, ok := e.Find("c"); ok {
		t.Error("found a story that is not there")
	}
}
