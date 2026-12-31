package dashboard

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/hivenews"
)

// fakeChangedPaths is a forge's ChangedPathsReader.
type fakeChangedPaths struct {
	paths map[int][]string
	err   error
	calls []int
}

func (f *fakeChangedPaths) ChangedPaths(_ context.Context, _ string, number int) ([]string, error) {
	f.calls = append(f.calls, number)
	if f.err != nil {
		return nil, f.err
	}
	return f.paths[number], nil
}

func withHiveNewsPaths(t *testing.T, r forge.ChangedPathsReader) {
	t.Helper()
	old := hiveNewsPathsReader
	hiveNewsPathsReader = func(*Server) forge.ChangedPathsReader { return r }
	t.Cleanup(func() { hiveNewsPathsReader = old })
}

func collectedMerged(t *testing.T, s *Server, end time.Time) map[int]hivenews.Item {
	t.Helper()
	c, ok := collectHiveNews(context.Background(), s, end.Add(-24*time.Hour), end, false, false, true)
	if !ok {
		t.Fatal("collect refused")
	}
	out := map[int]hivenews.Item{}
	for _, it := range c.Items {
		if it.State == hivenews.StateMerged {
			out[it.Number] = it
		}
	}
	return out
}

func ledgerEntry(t *testing.T, s *Server, number int) MergedLedgerEntry {
	t.Helper()
	for _, e := range s.mergedLedger().Since(time.Time{}, time.Now().Add(48*time.Hour)) {
		if e.Number == number {
			return e
		}
	}
	t.Fatalf("no ledger entry #%d", number)
	return MergedLedgerEntry{}
}

// A merged pull request reaches Hive News with its labels, the issues it is
// linked to and the folders it changed; the folders are read once through the
// forge seam and kept in the merged ledger (hivecommons/hive#28897).
func TestHiveNewsCollectsGroupingSignals(t *testing.T) {
	end := time.Now().Truncate(time.Minute)
	s := hiveNewsFixture(t, end)
	s.mergedLedger().Record(MergedLedgerEntry{Repo: "myorg/repo1", Number: 20, Title: "🐛 Fix the menu", MergedAt: end.Add(-2 * time.Hour),
		Issue: 8, LinkedIssues: []int{9, 8}, Labels: []string{"area/ui"}}, end)
	reader := &fakeChangedPaths{paths: map[int][]string{1: {"web/ui/a.js", "web/ui/b.js", "docs/x.md"}, 20: {"README.md"}}}
	withHiveNewsPaths(t, reader)

	got := collectedMerged(t, s, end)
	if f := got[1].Folders; !reflect.DeepEqual(f, []string{"web/ui", "docs"}) {
		t.Fatalf("#1 folders = %q", f)
	}
	if it := got[20]; !reflect.DeepEqual(it.Labels, []string{"area/ui"}) || !reflect.DeepEqual(it.Issues, []int{9, 8}) || it.Folders != nil {
		t.Fatalf("#20 = labels %q issues %v folders %q", it.Labels, it.Issues, it.Folders)
	}
	if f := ledgerEntry(t, s, 1).Folders; !reflect.DeepEqual(f, []string{"web/ui", "docs"}) {
		t.Fatalf("the ledger did not keep #1's folders: %q", f)
	}
	// #1's folders are known now and are not read again; #20 and #2 changed
	// no folder, so they are.
	reader.calls = nil
	collectedMerged(t, s, end)
	if !reflect.DeepEqual(reader.calls, []int{20, 2}) {
		t.Fatalf("second collect read %v, want #20 and #2", reader.calls)
	}
}

// A forge that cannot list a change's files leaves the entry as it was, and
// the edition is still made.
func TestHiveNewsWithoutChangedFiles(t *testing.T) {
	end := time.Now().Truncate(time.Minute)
	for name, r := range map[string]forge.ChangedPathsReader{
		"no seam":     nil,
		"read failed": &fakeChangedPaths{err: errors.New("not supported")},
	} {
		t.Run(name, func(t *testing.T) {
			s := hiveNewsFixture(t, end)
			withHiveNewsPaths(t, r)
			got := collectedMerged(t, s, end)
			if it, ok := got[1]; !ok || it.Folders != nil {
				t.Fatalf("#1 = %+v (told %v)", it, ok)
			}
			if f := ledgerEntry(t, s, 1).Folders; f != nil {
				t.Fatalf("ledger folders = %q, want none", f)
			}
		})
	}
}

// A reader's page never reaches a code host: the folder read belongs to the
// publisher, so the Feed serves what the merged ledger already holds and the
// changed-files seam is not asked, even for an entry whose folders are not
// known yet (hivecommons/hive#28897).
func TestHiveNewsFeedAsksNoChangedPaths(t *testing.T) {
	end := time.Now().Truncate(time.Minute)
	s := hiveNewsFixture(t, end)
	reader := &fakeChangedPaths{paths: map[int][]string{1: {"web/ui/a.js"}}}
	withHiveNewsPaths(t, reader)
	var page hivenews.FeedPage
	if code := getNews(t, s, "/api/news/feed?limit=5", &page); code != http.StatusOK || len(page.Cards) == 0 {
		t.Fatalf("feed: %d, %d cards", code, len(page.Cards))
	}
	if len(reader.calls) != 0 {
		t.Fatalf("the feed read changed files for %v", reader.calls)
	}
}

// The merge record takes the labels and linked issues from the tracker's
// last row for the PR; an older entry without them still loads and merges.
func TestMergedEntryKeepsLabelsAndLinkedIssues(t *testing.T) {
	isolateMergedLedger(t)
	s := newTestServer()
	s.stageTrackerCache.items = []StageTrackerItem{{
		Repo: "myorg/repo1", Number: 30, Kind: "pr", Title: "✨ Dark theme", Labels: []string{"area/ui"},
		NestedUnder: 5, LinkedIssues: []StageTrackerLinkedIssue{{Number: 6}, {Number: 5}},
	}}
	e := s.enrichMergedEntry(MergedLedgerEntry{Repo: "myorg/repo1", Number: 30})
	if !reflect.DeepEqual(e.Labels, []string{"area/ui"}) || !reflect.DeepEqual(e.LinkedIssues, []int{5, 6}) || e.Issue != 5 {
		t.Fatalf("entry = labels %q linked %v issue %d", e.Labels, e.LinkedIssues, e.Issue)
	}
	l := newMergedLedger("")
	old := MergedLedgerEntry{Repo: "myorg/repo1", Number: 30, Title: "✨ Dark theme", MergedAt: time.Now()}
	l.Record(old, time.Now())
	l.Record(e, time.Now())
	got := l.Since(time.Time{}, time.Now().Add(time.Hour))
	if len(got) != 1 || !reflect.DeepEqual(got[0].Labels, []string{"area/ui"}) || !reflect.DeepEqual(got[0].LinkedIssues, []int{5, 6}) {
		t.Fatalf("an older entry did not take the new fields: %+v", got)
	}
	if got := mergedEntryIssues(got[0]); !reflect.DeepEqual(got, []int{5, 6}) {
		t.Fatalf("merged entry issues = %v", got)
	}
}
