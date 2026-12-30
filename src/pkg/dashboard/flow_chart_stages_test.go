package dashboard

import (
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// flowMoves is one item's moves, each some hours after the first.
func flowMoves(key string, start time.Time, first stagelabels.Stage, then ...any) []stagelabels.Move {
	out := []stagelabels.Move{{Key: key, To: first, At: start}}
	for i := 0; i < len(then); i += 2 {
		hours, stage := then[i].(int), then[i+1].(stagelabels.Stage)
		out = append(out, stagelabels.Move{Key: key, From: out[len(out)-1].To, To: stage, At: start.Add(time.Duration(hours) * time.Hour)})
	}
	return out
}

func flowStageInputs() flowInputs {
	day := func(n int) time.Time { return flowTestNow.Add(-time.Duration(n*24) * time.Hour) }
	in := flowTestInputs(ghpkg.PullRequest{Repo: "o/r", Number: 13, State: "closed", CreatedAt: day(5), ClosedAt: day(4).Add(3 * time.Hour)})
	in.MovesFrom = day(30)
	in.Moves = append(in.Moves, flowMoves("o/r#10", day(3), stagelabels.ReviewPending, 4, stagelabels.Fixing, 5, stagelabels.ReviewPending, 7, stagelabels.Reviewed,
		8, stagelabels.MergeQueue, 11, stagelabels.ReviewPending, 12, stagelabels.MergeQueue, 13, stagelabels.None)...)
	// Began before the window and still stands where it stood.
	in.Moves = append(in.Moves, flowMoves("o/r#11", day(9), stagelabels.ReviewPending, 24, stagelabels.NeedsDecision)...)
	// An issue counts until its pull request opens: 5 h claimed and 2 h of
	// writing that led to one, not the hour a worker went back to it, and 2 h
	// claimed and given up.
	in.Moves = append(in.Moves, flowMoves("o/r#12", day(2), stagelabels.Actionable, 1, stagelabels.Claimed, 6, stagelabels.PRInProgress, 8, stagelabels.CoveredByPR, 9, stagelabels.PRInProgress, 10, stagelabels.CoveredByPR, 20, stagelabels.Actionable, 21, stagelabels.Claimed, 23, stagelabels.Actionable)...)
	// Its stage lingers after it was closed.
	in.Moves = append(in.Moves, flowMoves("o/r#13", day(4), stagelabels.ReviewPending)...)
	// Ended before the window; another repository.
	in.Moves = append(in.Moves, flowMoves("o/r#14", day(12), stagelabels.ReviewPending, 5, stagelabels.Fixing, 6, stagelabels.None)...)
	in.Moves = append(in.Moves, flowMoves("o/other#15", day(2), stagelabels.ReviewPending, 5, stagelabels.Fixing)...)
	in.Repos = []string{"o/r"}
	return in
}

func TestBuildStageTimeFlow(t *testing.T) {
	c := buildStageTimeFlow(flowStageInputs())
	checkFlow(t, c)
	want := map[string]float64{
		"Pull request being written > Went on":           2,
		"CI, or waiting for a review > Came back":        4,
		"CI, or waiting for a review > Went on":          2 + 1,
		"CI, or waiting for a review > Merged or closed": 3,
		"Being fixed > Went on":                          1,
		"Reviewed > Went on":                             1,
		"Merge queue > Came back":                        3,
		"Merge queue > Merged or closed":                 1,
		"Needs a person > Still there":                   7 * 24,
		"Claimed > Went on":                              5,
		"Claimed > Came back":                            2,
	}
	got := flowPaths(c)
	for k, v := range want {
		if d := got[k] - v; d > 0.01 || d < -0.01 {
			t.Errorf("%s = %v h, want %v", k, got[k], v)
		}
		delete(got, k)
	}
	if len(got) != 0 {
		t.Errorf("more than expected: %v", got)
	}
	if !strings.HasPrefix(c.Headline, `Most time went to "Needs a person": 168 of 193 hours, 87%. One stay, of 8 days.`) {
		t.Errorf("headline = %s", c.Headline)
	}
	if len(c.Coverage) != 1 || c.Coverage[0].Known != 4 || c.Coverage[0].Total != 4 {
		t.Errorf("coverage = %+v", c.Coverage)
	}
	if len(c.Notes) != 0 {
		t.Errorf("a record older than the window needs no note: %v", c.Notes)
	}
}

func TestBuildReturnsFlow(t *testing.T) {
	in := flowStageInputs()
	// A third return, and one whose beginning is not on record.
	start := flowTestNow.Add(-20 * time.Hour)
	in.Moves = append(in.Moves, flowMoves("o/r#16", start, stagelabels.ReviewPending, 1, stagelabels.Fixing, 2, stagelabels.ReviewPending, 3, stagelabels.Fixing, 4, stagelabels.ReviewPending, 5, stagelabels.ReturnedToContributor)...)
	in.Moves = append(in.Moves, stagelabels.Move{Key: "o/r#17", From: stagelabels.Fixing, To: stagelabels.ReviewPending, At: start})
	in.MovesFrom = start
	c := buildReturnsFlow(in)
	checkFlow(t, c)
	want := map[string]float64{
		"CI, or waiting for a review > Being fixed > First time":          2,
		"CI, or waiting for a review > Being fixed > Second time":         1,
		"CI, or waiting for a review > Being fixed > Third time or later": 1,
		"Merge queue > CI, or waiting for a review > Second time":         1,
	}
	got := flowPaths(c)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
		delete(got, k)
	}
	if len(got) != 0 {
		t.Errorf("more than expected: %v", got)
	}
	if c.Headline != `2 of 5 pull requests came back at least once, 40%. Most often from "CI, or waiting for a review" to "Being fixed": 4 of 5 returns.` {
		t.Errorf("headline = %s", c.Headline)
	}
	if len(c.Coverage) != 1 || c.Coverage[0].Known != 4 || c.Coverage[0].Total != 5 {
		t.Errorf("coverage = %+v", c.Coverage)
	}
	if len(c.Notes) != 1 || !strings.Contains(c.Notes[0], "28 Dec 2026, 16:00 UTC") {
		t.Errorf("notes = %v", c.Notes)
	}
}

func TestStageFlowsOfNothing(t *testing.T) {
	for _, c := range []FlowChart{buildStageTimeFlow(flowTestInputs()), buildReturnsFlow(flowTestInputs())} {
		if len(c.Paths) != 0 || c.Paths == nil || !strings.HasPrefix(c.Headline, "No stage changes") {
			t.Errorf("%s = %+v", c.ID, c)
		}
	}
	in := flowTestInputs()
	in.Moves = flowMoves("o/r#1", flowTestNow.Add(-time.Hour), stagelabels.ReviewPending)
	if c := buildReturnsFlow(in); c.Headline != "None of 1 pull request came back." {
		t.Errorf("headline = %s", c.Headline)
	}
}
