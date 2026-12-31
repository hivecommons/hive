package autobalance

import (
	"testing"
	"time"
)

var viewNow = time.Date(2026, 12, 31, 15, 20, 0, 0, time.UTC)

var viewStages = []string{"CI", "Review"}

func viewItem(key, repo, author string, endUser bool, stage string) FlowItem {
	return FlowItem{Key: key, Stage: stage, Working: stage != "", Tags: FlowTags{Repo: repo, Workflow: "default@1", Author: author, EndUser: endUser}}
}

// viewRecord is a day of a board that hardly changes: at 14:50 "new" came and
// "gone" left.
func viewRecord(hours int) (items []FlowItem, lines []FlowLine) {
	items = []FlowItem{viewItem("a", "acme/console", FlowAuthorHive, false, "CI"), viewItem("b", "acme/console", FlowAuthorContributor, true, "Review"),
		viewItem("c", "acme/docs", FlowAuthorHive, false, "CI"), viewItem("d", "acme/docs", "", false, ""), viewItem("new", "acme/docs", FlowAuthorHive, false, "CI")}
	gone := viewItem("gone", "acme/console", FlowAuthorHive, false, "CI")
	for h := hours; h >= 0; h-- {
		at := viewNow.Truncate(time.Hour).Add(-time.Duration(h)*time.Hour + time.Minute)
		if h == 0 {
			moved := viewNow.Add(-30 * time.Minute)
			lines = append(lines, FlowLine{At: moved, Kind: FlowLineIn, Key: "new", FlowTags: items[4].Tags}, FlowLine{At: moved, Kind: FlowLineOut, Key: "gone", FlowTags: gone.Tags})
		}
		board := append([]FlowItem{}, items[:4]...)
		if h == 0 {
			board = append(board, items[4])
		} else {
			board = append(board, gone)
		}
		for _, it := range board {
			lines = append(lines, FlowLine{At: at, Kind: FlowLineRead, FlowTags: it.Tags, Stage: it.Stage, Working: it.Working, Count: 1})
		}
	}
	return items, lines
}

// The values of each filter add up to "All", with what cannot be told apart.
func TestViewFlowAddsUp(t *testing.T) {
	items, lines := viewRecord(30)
	merged := []FlowEvent{{Key: "gone", Repo: "acme/console", At: viewNow.Add(-30 * time.Minute)}}
	opened := []FlowEvent{{Key: "new", Repo: "acme/docs", At: viewNow.Add(-35 * time.Minute)}}
	view := func(f FlowFilter) FlowView { return ViewFlow(f, items, lines, opened, merged, viewStages, viewNow) }
	all := view(FlowFilter{})
	if all.Open != 5 || all.Working != 4 || *all.Merged != 1 || *all.Produced != 1 || all.Change == nil || *all.Change != 0 {
		t.Fatalf("all = %+v", all)
	}
	for name, parts := range map[string][]FlowFilter{
		"repo": {{Repo: "ACME/console"}, {Repo: "acme/docs"}},
		"for":  {{For: FlowForEndUser}, {For: FlowForInternal}},
	} {
		open, working, now, before := 0, 0, 0, 0
		for _, f := range parts {
			v := view(f)
			open, working = open+v.Open, working+v.Working
			now, before = now+*v.OpenSeries[23], before+*v.OpenSeries[5]
		}
		if open != all.Open || working != all.Working || now != *all.OpenSeries[23] || before != *all.OpenSeries[5] {
			t.Errorf("%s: %d open, %d working, %d and %d in the series, want what All has", name, open, working, now, before)
		}
	}
	hive, people := view(FlowFilter{Author: FlowAuthorHive}), view(FlowFilter{Author: FlowAuthorContributor})
	if hive.Open != 3 || people.Open != 1 {
		t.Errorf("hive %d, contributor %d: want 3 and 1, and the one nobody can tell in neither", hive.Open, people.Open)
	}
	if both := view(FlowFilter{Repo: "acme/docs", Author: FlowAuthorHive}); both.Open != 2 || *both.Merged != 0 || *both.Produced != 1 || *both.Change != 1 || both.Stages[0] != 2 {
		t.Errorf("two filters together: %+v", both)
	}
}

// What the record does not cover is not known, and never the number of All.
func TestViewFlowWithoutHistory(t *testing.T) {
	items, lines := viewRecord(0)
	merged := []FlowEvent{{Key: "gone", Repo: "acme/console", At: viewNow.Add(-50 * time.Minute)}, {Key: "never seen", Repo: "acme/console", At: viewNow.Add(-5 * time.Hour)}}
	v := ViewFlow(FlowFilter{Author: FlowAuthorHive}, items, lines, nil, merged, viewStages, viewNow)
	if v.Merged != nil || v.Produced != nil || v.Change != nil {
		t.Errorf("merged %v, produced %v, change %v from a record half an hour old", v.Merged, v.Produced, v.Change)
	}
	if v.Open != 3 || v.OpenSeries[23] == nil || v.OpenSeries[22] != nil || v.Hours[22].Counts != nil || v.MergedSeries[18] != nil {
		t.Errorf("the board now is known and no hour before it: %+v", v)
	}
	// The merges of a repository are on record without the tags.
	repo := ViewFlow(FlowFilter{Repo: "acme/console"}, items, nil, nil, merged, viewStages, viewNow)
	if repo.Merged == nil || *repo.Merged != 1 || repo.MergedSeries[18] == nil || *repo.MergedSeries[18] != 1 || repo.OpenSeries[23] != nil || !repo.Began.IsZero() {
		t.Errorf("one repository without a record: %+v", repo)
	}
}

func TestViewFlowSaysWhatItCannotTell(t *testing.T) {
	items, lines := viewRecord(30)
	merged := []FlowEvent{{Key: "quick", Repo: "acme/docs", At: viewNow.Add(-10 * time.Minute)}}
	if v := ViewFlow(FlowFilter{Author: FlowAuthorHive}, items, lines, nil, merged, viewStages, viewNow); *v.Merged != 0 || v.Untold != 1 {
		t.Errorf("merged %d, untold %d: want a change that never stood on the board counted apart", *v.Merged, v.Untold)
	}
}

// A crash between the two writes notes a move again with a later time.
func TestFlowMovesCountsARepeatOnce(t *testing.T) {
	at := func(m int) time.Time { return viewNow.Add(time.Duration(m) * time.Minute) }
	in, out := flowMoves([]FlowLine{{Kind: FlowLineIn, Key: "a", At: at(0)}, {Kind: FlowLineIn, Key: "a", At: at(5)}, {Kind: FlowLineOut, Key: "a", At: at(6)},
		{Kind: FlowLineOut, Key: "a", At: at(7)}, {Kind: FlowLineIn, Key: "a", At: at(9)}, {Kind: FlowLineStay, Key: "a", At: at(10)}})
	if len(in) != 2 || len(out) != 1 {
		t.Errorf("in %v, out %v: want it to come, leave and come again", in, out)
	}
}

func TestFlowFilterValid(t *testing.T) {
	for f, want := range map[FlowFilter]bool{{}: true, {For: FlowForInternal, Author: FlowAuthorHive}: true, {For: "everyone"}: false, {Author: "renovate"}: false} {
		if f.Valid() != want {
			t.Errorf("%+v valid = %v", f, !want)
		}
	}
}
