package hivenews

import (
	"reflect"
	"testing"
	"time"
)

func TestEditionStoryByID(t *testing.T) {
	e := testEdition("2026-12-30", "✨ First", "🐛 Second")
	if st := e.Story("story-2"); st == nil || st.Headline != "🐛 Second" {
		t.Fatalf("Story(story-2) = %+v, want the 🐛 Second story", st)
	}
	if st := e.Story("story-9"); st != nil {
		t.Fatalf("Story(story-9) = %+v, want nil for an unknown ID", st)
	}
	var missing *Edition
	if st := missing.Story("story-1"); st != nil {
		t.Fatalf("Story on a nil edition = %+v, want nil", st)
	}
}

func TestEditionStoryIDsBySectionKind(t *testing.T) {
	e, err := Build(BuildOptions{
		Date:        "2026-12-30",
		GeneratedAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		Items: []Item{
			{Repo: "org/hive", Number: 1, Kind: KindMerged, Title: "✨ Alpha caliper",
				At: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)},
			{Repo: "org/hive", Number: 2, Kind: KindMerged, Title: "🐛 Beta flange",
				At: time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)},
		},
		Repos: []string{"org/hive"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// story-1 (the ✨ item) sits in theme-new, story-2 (the 🐛 item) in
	// theme-fixed, and both sit in org/hive's repository section; each list
	// names them in render order.
	if got := e.StoryIDs(SectionTheme); !reflect.DeepEqual(got, []string{"story-1", "story-2"}) {
		t.Fatalf("theme story IDs = %v, want [story-1 story-2]", got)
	}
	if got := e.StoryIDs(SectionRepository); !reflect.DeepEqual(got, []string{"story-1", "story-2"}) {
		t.Fatalf("repository story IDs = %v, want [story-1 story-2]", got)
	}
	if got := e.StoryIDs("no-such-kind"); len(got) != 0 {
		t.Fatalf("unknown-kind story IDs = %v, want none", got)
	}
	var missing *Edition
	if got := missing.StoryIDs(SectionTheme); got != nil {
		t.Fatalf("StoryIDs on a nil edition = %v, want nil", got)
	}
}
