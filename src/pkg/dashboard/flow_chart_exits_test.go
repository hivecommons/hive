package dashboard

import (
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestBuildExitsFlow(t *testing.T) {
	hour := func(n int) time.Time { return flowTestNow.Add(-time.Duration(n) * time.Hour) }
	closedPR := func(n int, set func(*ghpkg.PullRequest)) ghpkg.PullRequest {
		p := ghpkg.PullRequest{Repo: "o/r", Number: n, HiveAttributed: true, State: "closed", CreatedAt: hour(40), ClosedAt: hour(4)}
		if set != nil {
			set(&p)
		}
		return p
	}
	in := flowTestInputs(
		closedPR(120, nil), // turned down after a review
		closedPR(121, func(p *ghpkg.PullRequest) { p.Labels = []string{ghpkg.SupersededLabel} }),
		closedPR(122, func(p *ghpkg.PullRequest) { p.MergedAt = p.ClosedAt }),
		closedPR(123, func(p *ghpkg.PullRequest) { p.ClosedAt = hour(24 * 20) }), // before the window
		closedPR(124, func(p *ghpkg.PullRequest) { p.State, p.ClosedAt = "open", time.Time{} }),
	)
	// Issues 3 and 15 are duplicates, 4 is not planned, 5 superseded, 6 done
	// by hand, 1, 2 and 17 merged.
	in.Issues = workFlowTestInputs()
	in.Moves = flowMoves("o/r#120", hour(40), stagelabels.ReviewPending, 3, stagelabels.Reviewed, 5, stagelabels.Fixing)
	in.Moves = append(in.Moves, flowMoves("O/R#121", hour(40), stagelabels.ReviewPending, 3, stagelabels.AdoptedByHive)...)
	in.MovesFrom = hour(24 * 30)
	in.Runs = []TaskRunRecord{{Repo: "o/r", Number: 4, Outcome: "abandoned"}, {Repo: "o/r", Number: 3, Outcome: "completed"}}
	c := buildExitsFlow(in)
	checkFlow(t, c)
	want := map[string]float64{
		"Issues > Open > Neither > Duplicate":                                     1, // 3
		"Issues > PR in progress > Neither > Duplicate":                           1, // 15
		"Issues > Review > A worker gave up first > Not planned":                  1, // 4
		"Issues > Open > Neither > Replaced by something else":                    1, // 5
		"Pull requests > Review > Neither > No reason on record":                  1,
		"Pull requests > CI > The hive took it over > Replaced by something else": 1,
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
	if c.Headline != "6 of 11 issues and pull requests that closed ended without a merge, 55%. Most often: duplicate, 2. A worker had given up on 1 of them." {
		t.Errorf("headline = %s", c.Headline)
	}
	if len(c.Coverage) != 1 || c.Coverage[0].Known != 5 || c.Coverage[0].Total != 6 {
		t.Errorf("coverage = %+v", c.Coverage)
	}
	in.Repos = []string{"o/other"}
	if c = buildExitsFlow(in); len(c.Paths) != 0 || !strings.HasPrefix(c.Headline, "Nothing closed") {
		t.Errorf("another repository: %+v", c)
	}
}
