package hivenews

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// signalItem is an item with the signals Hive News groups by
// (hivecommons/hive#28897).
func signalItem(n int, state, title string, issues []int, folders []string, labels ...string) Item {
	it := item("acme/app", n, state, title, labels...)
	it.Issues, it.Folders = issues, folders
	return it
}

func buildApp(items ...Item) Edition {
	return Build(Input{Date: "2026-12-30", Start: start, End: end, Now: end, Repos: []Repo{{Name: "acme/app"}}, Items: items})
}

// storyNumbers lists, per story, the numbers of its items, and fails when an
// item is in no story or in two.
func storyNumbers(t *testing.T, e Edition) map[string][]int {
	t.Helper()
	out := map[string][]int{}
	seen := map[string]bool{}
	for _, s := range e.Stories {
		for _, it := range s.Items {
			key := it.State + "#" + it.Title
			if seen[key] {
				t.Fatalf("%s is in two stories", key)
			}
			seen[key] = true
			out[s.ID] = append(out[s.ID], it.Number)
		}
		slices.Sort(out[s.ID])
	}
	if len(seen) != e.GeneratedFrom {
		t.Fatalf("%d items in stories, want %d", len(seen), e.GeneratedFrom)
	}
	return out
}

func storyOfNumber(t *testing.T, e Edition, n int) Story {
	t.Helper()
	for _, s := range e.Stories {
		for _, it := range s.Items {
			if it.Number == n {
				return s
			}
		}
	}
	t.Fatalf("no story holds #%d", n)
	return Story{}
}

func TestTopFolders(t *testing.T) {
	paths := []string{
		"src/pkg/forge/a.go", "src/pkg/forge/b.go", "src/pkg/forge/sub/deep/c.go",
		"docs/guide.md", "README.md", "/web/app/x.js", "", "src/pkg/dashboard/d.go",
	}
	want := []string{"src/pkg/forge", "docs", "src/pkg/dashboard"}
	if got := TopFolders(paths); !reflect.DeepEqual(got, want) {
		t.Fatalf("TopFolders = %q, want %q", got, want)
	}
	rev := slices.Clone(paths)
	slices.Reverse(rev)
	if got := TopFolders(rev); !reflect.DeepEqual(got, want) {
		t.Fatalf("TopFolders in another order = %q, want %q", got, want)
	}
	if got := TopFolders([]string{"README.md", "go.mod"}); got != nil {
		t.Fatalf("files at the top have no folder, got %q", got)
	}
}

// Items linked to the same issue are one story, whatever kind of work each
// part is, and the reported issue joins the changes that answer it.
func TestStoriesGroupByLinkedIssue(t *testing.T) {
	e := buildApp(
		signalItem(10, StateMerged, "🐛 Stop the crash on save", []int{7}, nil),
		signalItem(11, StateMerged, "📖 Explain how saving works", []int{7}, nil),
		signalItem(7, StateReported, "Saving crashes the app", nil, nil),
		signalItem(12, StateMerged, "🐛 Footer overlaps the menu", nil, nil),
		// Linked to 7 through #13: one group, not two.
		signalItem(13, StateOpen, "🐛 Retry a failed save", []int{7, 8}, nil),
		signalItem(14, StateOpen, "✨ Save drafts", []int{8}, nil),
	)
	got := storyNumbers(t, e)
	s := storyOfNumber(t, e, 7)
	if !reflect.DeepEqual(got[s.ID], []int{7, 10, 11, 13, 14}) {
		t.Fatalf("issue story holds %v, want 7, 10, 11, 13 and 14 (stories %v)", got[s.ID], got)
	}
	if !strings.Contains(s.ID, "issue-7") || !strings.Contains(s.Headline, "“Saving crashes the app”") {
		t.Fatalf("issue story = %q / %q, want it named after issue 7", s.ID, s.Headline)
	}
	if storyOfNumber(t, e, 12).ID == s.ID {
		t.Fatal("an item with no link joined the issue's story")
	}
	// Without the issue itself in the edition the story names its number.
	e = buildApp(
		signalItem(10, StateMerged, "🐛 Stop the crash on save", []int{7}, nil),
		signalItem(11, StateMerged, "📖 Explain how saving works", []int{7}, nil),
	)
	if s := storyOfNumber(t, e, 10); len(s.Items) != 2 || !strings.Contains(s.Headline, "for issue #7") {
		t.Fatalf("story = %q with %d items, want both items for issue #7", s.Headline, len(s.Items))
	}
}

func TestStoriesGroupByLabel(t *testing.T) {
	e := buildApp(
		signalItem(1, StateMerged, "🐛 Menu opens twice", nil, nil, "area/ui", "kind/bug", "lgtm"),
		signalItem(2, StateMerged, "🐛 Wrong colour on hover", nil, nil, "Area/UI", "size/S"),
		signalItem(3, StateMerged, "🐛 Crash on an empty name", nil, nil, "lgtm", "size/S"),
	)
	got := storyNumbers(t, e)
	s := storyOfNumber(t, e, 1)
	if !reflect.DeepEqual(got[s.ID], []int{1, 2}) || !strings.Contains(s.Headline, "labelled “") {
		t.Fatalf("label story %q holds %v, want 1 and 2 (stories %v)", s.Headline, got[s.ID], got)
	}
	// A label about the process (lgtm, size/S) or the kind of work never
	// names a story.
	for id := range got {
		if strings.Contains(id, "label-lgtm") || strings.Contains(id, "label-size") || strings.Contains(id, "label-kind") {
			t.Fatalf("story %q is named after a process label", id)
		}
	}
}

func TestStoriesGroupByFolder(t *testing.T) {
	e := buildApp(
		signalItem(1, StateMerged, "🐛 Menu opens twice", nil, []string{"web/ui"}),
		signalItem(2, StateMerged, "🐛 Wrong colour on hover", nil, []string{"docs", "web/ui"}),
		signalItem(3, StateMerged, "🐛 Crash on an empty name", nil, []string{"server"}),
	)
	got := storyNumbers(t, e)
	s := storyOfNumber(t, e, 1)
	if !reflect.DeepEqual(got[s.ID], []int{1, 2}) || !strings.Contains(s.Headline, "in web/ui/") {
		t.Fatalf("folder story %q holds %v, want 1 and 2 (stories %v)", s.Headline, got[s.ID], got)
	}
}

// When two signals disagree the stronger one wins and the item is told once.
func TestStoriesSignalsThatDisagree(t *testing.T) {
	// 1 and 2 share a label, 2 and 3 a folder: the label decides.
	e := buildApp(
		signalItem(1, StateMerged, "🐛 Menu opens twice", nil, nil, "area/ui"),
		signalItem(2, StateMerged, "🐛 Wrong colour on hover", nil, []string{"web/core"}, "area/ui"),
		signalItem(3, StateMerged, "🐛 Crash on an empty name", nil, []string{"web/core"}),
	)
	got := storyNumbers(t, e)
	if ids := storyOfNumber(t, e, 2).ID; !reflect.DeepEqual(got[ids], []int{1, 2}) {
		t.Fatalf("label should win over the folder: %v", got)
	}
	if ids := storyOfNumber(t, e, 3).ID; !reflect.DeepEqual(got[ids], []int{3}) {
		t.Fatalf("#3 should stand alone once #2 is told with its label: %v", got)
	}
	// 4 and 5 share a label, 5 and 6 an issue: the issue decides.
	e = buildApp(
		signalItem(4, StateMerged, "🐛 Menu opens twice", nil, nil, "area/api"),
		signalItem(5, StateMerged, "🐛 Wrong colour on hover", []int{50}, nil, "area/api"),
		signalItem(6, StateMerged, "✨ Pick a colour", []int{50}, nil),
	)
	got = storyNumbers(t, e)
	if ids := storyOfNumber(t, e, 5).ID; !reflect.DeepEqual(got[ids], []int{5, 6}) {
		t.Fatalf("the issue should win over the label: %v", got)
	}
	// A shared folder beats shared words in the titles.
	e = buildApp(
		signalItem(7, StateMerged, "🐛 Settings lose the zone", nil, []string{"web/settings"}),
		signalItem(8, StateMerged, "🐛 Settings close by themselves", nil, []string{"web/settings"}),
		signalItem(9, StateMerged, "🐛 Settings reset after a restart", nil, []string{"server"}),
	)
	got = storyNumbers(t, e)
	if ids := storyOfNumber(t, e, 7).ID; !reflect.DeepEqual(got[ids], []int{7, 8}) || !strings.Contains(ids, "folder") {
		t.Fatalf("the folder should win over the words: %v", got)
	}
}

// A code host that cannot list a change's files gives no folders: the items
// are grouped by their labels and then by the words of their titles.
func TestStoriesWithoutAFileList(t *testing.T) {
	e := buildApp(
		signalItem(1, StateMerged, "🐛 Settings lose the zone", nil, nil),
		signalItem(2, StateMerged, "🐛 Settings close by themselves", nil, nil),
		signalItem(3, StateMerged, "🐛 Settings reset after a restart", nil, nil),
		signalItem(4, StateMerged, "🐛 Menu opens twice", nil, nil, "area/menu"),
		signalItem(5, StateMerged, "🐛 Menu hides the footer", nil, nil, "area/menu"),
	)
	got := storyNumbers(t, e)
	if s := storyOfNumber(t, e, 4); !reflect.DeepEqual(got[s.ID], []int{4, 5}) || !strings.Contains(s.ID, "label") {
		t.Fatalf("labels should still group: %v", got)
	}
	if s := storyOfNumber(t, e, 1); !reflect.DeepEqual(got[s.ID], []int{1, 2, 3}) || !strings.Contains(s.Headline, "“settings”") {
		t.Fatalf("titles should still group: %q %v", s.Headline, got)
	}
}

// The signals change how items are grouped, not what is stored: an edition
// keeps the shape published ones have, and the same input in any order gives
// the same stories in the same order.
func TestSignalsAreNotStoredAndDeterministic(t *testing.T) {
	items := []Item{
		signalItem(10, StateMerged, "🐛 Stop the crash on save", []int{7}, []string{"web/save"}, "area/save"),
		signalItem(11, StateMerged, "📖 Explain how saving works", []int{7}, []string{"docs"}),
		signalItem(7, StateReported, "Saving crashes the app", nil, nil, "kind/bug"),
		signalItem(12, StateMerged, "🐛 Footer overlaps the menu", nil, []string{"web/ui"}, "area/ui"),
		signalItem(13, StateMerged, "🐛 Menu opens twice", nil, []string{"web/ui"}, "area/ui"),
		signalItem(14, StateMerged, "🐛 Settings reset", nil, []string{"web/ui"}),
	}
	want := buildApp(items...)
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"labels"`, `"issues"`, `"folders"`} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("a stored edition carries %s: %s", field, raw)
		}
	}
	for range 20 {
		in := slices.Clone(items)
		slices.Reverse(in)
		if got := buildApp(in...); !reflect.DeepEqual(got, want) {
			t.Fatal("the same items in another order made other stories")
		}
	}
}
