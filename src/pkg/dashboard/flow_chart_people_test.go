package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestBuildPeopleFlow(t *testing.T) {
	hour := func(n int) time.Time { return flowTestNow.Add(-time.Duration(n) * time.Hour) }
	touch := func(key, action string, stage int, at time.Time) flowTouch {
		return flowTouch{Key: key, OperatorAction: OperatorAction{Action: action, Actor: "secret-person", Stage: stage, At: at}}
	}
	byHive := func(key, action, note string, stage int, at time.Time) flowTouch {
		return flowTouch{Key: key, OperatorAction: OperatorAction{Action: action, Actor: "the-hive", Stage: stage, At: at, Note: note}}
	}
	number := func(stage stagelabels.Stage) int {
		for _, d := range stagelabels.Table {
			if d.Stage == stage {
				return d.Number
			}
		}
		t.Fatalf("no number for %s", stage)
		return 0
	}
	in := flowTestInputs(
		ghpkg.PullRequest{Repo: "o/r", Number: 201, HiveAttributed: true, CreatedAt: hour(30), MergedAt: hour(2)},
		ghpkg.PullRequest{Repo: "o/r", Number: 202, HiveAttributed: true, CreatedAt: hour(30)},
	)
	in.Issues = workFlowTestInputs() // issue 4 closed as not planned, 1 merged
	in.Issues.Merged = []MergedLedgerEntry{
		{Repo: "o/r", Number: 201, MergedBy: "secret-person", MergedAt: hour(2)},
		{Repo: "o/r", Number: 203, MergedBy: "secret-person", MergedAt: hour(3)},
		{Repo: "o/r", Number: 204, MergedBy: MergedByHive, MergedAt: hour(3)},
		{Repo: "o/r", Number: 205, MergedBy: "helper[bot]", MergedAt: hour(3)},
		{Repo: "o/r", Number: 206, MergedBy: "secret-person", MergedAt: hour(24 * 20)},
	}
	in.Moves = flowMoves("o/r#203", hour(9), stagelabels.ReviewPending, 2, stagelabels.Reviewed, 6, stagelabels.None)
	in.Touches = []flowTouch{
		touch("o/r#201", operatorActionQueueMerge, number(stagelabels.ReadyForHumanMerge), hour(5)), // and then merged: once
		touch("o/r#202", operatorActionLetHiveDecide, number(stagelabels.NeedsDecision), hour(5)),
		touch("o/r#202", operatorActionAdoptNow, number(stagelabels.ReviewPending), hour(4)),
		touch("o/r#4", operatorActionCloseIssue, number(stagelabels.IssueNeedsDecision), hour(4)),
		touch("o/r#1", operatorActionAcceptTriage, number(stagelabels.Actionable), hour(4)),
		touch("o/r#999", "brand-new", 0, hour(4)),
		touch("o/r#202", operatorActionWatch, 0, hour(4)),
		touch("o/r#202", operatorActionHold, 0, hour(24*9)),
		touch("o/other#1", operatorActionHold, 0, hour(4)),
		// The hive's own records, not a person's: none of them may count.
		byHive("o/r#202", operatorActionLetHiveDecide, "auto: no reviewers to ask", number(stagelabels.NeedsDecision), hour(4)),
		byHive("o/r#202", operatorActionLetHiveDecide, "auto-action:decided: merge it", number(stagelabels.ReviewPending), hour(3)),
		byHive("o/r#4", operatorActionHold, "", number(stagelabels.IssueNeedsDecision), hour(3)),
	}
	in.HiveID = "the-hive"
	in.Repos = []string{"O/R"}
	c := buildPeopleFlow(in)
	checkFlow(t, c)
	want := map[string]float64{
		"Merge queue > Merged it > Merged":                        1,
		"Review > Merged it > Merged":                             1,
		"Needs a person > Let the hive decide > Still open":       1,
		"CI > Handed the work over > Still open":                  1,
		"Needs a person > Closed it > Closed, no merge on record": 1,
		"Open > Approved it > Merged":                             1,
		"Stage not on record > Something else > Not on record":    1,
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
	if c.Headline != "People stepped in 7 times, on 6 issues and pull requests. Most often they merged it: 2." {
		t.Errorf("headline = %s", c.Headline)
	}
	if len(c.Coverage) != 1 || c.Coverage[0].Known != 6 || c.Coverage[0].Total != 7 {
		t.Errorf("coverage = %+v", c.Coverage)
	}
	if raw, err := json.Marshal(c); err != nil || strings.Contains(string(raw), "secret-person") {
		t.Errorf("the chart names a person: %s, %v", raw, err)
	}
}

// Every action the dashboard can record has a band, so that a new one is
// noticed here and not as "Something else" on the card. actionHistoryLabels is
// the ledger's own list of recordable actions, so a newly added one fails here
// until it has a band; following and unfollowing stay out on purpose.
func TestPeopleFlowKnowsTheActions(t *testing.T) {
	for action := range actionHistoryLabels {
		if _, ok := flowDidOf[action]; !ok {
			t.Errorf("%s has no band", action)
		}
	}
	if c := buildPeopleFlow(flowTestInputs()); len(c.Paths) != 0 || !strings.HasPrefix(c.Headline, "No action") {
		t.Errorf("nothing = %+v", c)
	}
}
