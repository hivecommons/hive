package scheduler

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func churnLookupFor(byNumber map[int]github.IssueChurn) func(string, int) (github.IssueChurn, bool) {
	return func(_ string, number int) (github.IssueChurn, bool) {
		c, ok := byNumber[number]
		return c, ok
	}
}

func mergedChurnPR(n int) github.IssuePRRecord {
	return github.IssuePRRecord{PRNumber: n, State: github.PRStateMerged}
}

func churnIssueNumbers(issues []github.Issue) []int {
	out := make([]int, 0, len(issues))
	for _, i := range issues {
		out = append(out, i.Number)
	}
	return out
}

// hivecommons/hive#25283, 2026-12-20: three merged PRs, withheld from
// contributors for issue_churn, yet listed in the scanner's kicks all day.
func TestWithoutChurnedIssuesDropsIssueContributorsAreDenied(t *testing.T) {
	s := newCIPressureScheduler(config.CIPressureModeOff)
	s.SetIssueChurnLookup(churnLookupFor(map[int]github.IssueChurn{
		25283: {Repo: "hive", Issue: 25283, Merged: []github.IssuePRRecord{mergedChurnPR(25298), mergedChurnPR(25362), mergedChurnPR(25569)}},
		25290: {Repo: "hive", Issue: 25290, Merged: []github.IssuePRRecord{mergedChurnPR(25300)}},
	}))
	issues := []github.Issue{
		{Repo: "hive", Number: 25283, Labels: []string{"hive/verified-open"}},
		{Repo: "hive", Number: 25290},
		{Repo: "hive", Number: 25291},
	}
	got := churnIssueNumbers(s.withoutChurnedIssues("scanner", issues))
	if len(got) != 2 || got[0] != 25290 || got[1] != 25291 {
		t.Fatalf("withoutChurnedIssues must drop hive#25283 (3 merged PRs) and keep #25290 (1 merged) and #25291 (no history), got %v", got)
	}
}

func TestWithoutChurnedIssuesKeepsChurnTriagedIssue(t *testing.T) {
	s := newCIPressureScheduler(config.CIPressureModeOff)
	s.SetIssueChurnLookup(churnLookupFor(map[int]github.IssueChurn{
		25283: {Repo: "hive", Issue: 25283, Merged: []github.IssuePRRecord{mergedChurnPR(25298), mergedChurnPR(25362)}},
	}))
	issues := []github.Issue{{Repo: "hive", Number: 25283, Labels: []string{"Hive: Churn-Triaged "}}}
	if got := churnIssueNumbers(s.withoutChurnedIssues("scanner", issues)); len(got) != 1 || got[0] != 25283 {
		t.Fatalf("an issue labelled hive: churn-triaged must stay in the kick, got %v", got)
	}
}

func TestWithoutChurnedIssuesNoLookupKeepsAll(t *testing.T) {
	s := newCIPressureScheduler(config.CIPressureModeOff)
	issues := []github.Issue{{Repo: "hive", Number: 1}, {Repo: "hive", Number: 2}}
	if got := churnIssueNumbers(s.withoutChurnedIssues("scanner", issues)); len(got) != 2 {
		t.Fatalf("with no churn lookup installed every issue must stay, got %v", got)
	}
}

// hivecommons/hive#26608: an owner direction recorded after the churn
// answers it for the hive's own agents too; churn after it still withholds.
func TestWithoutChurnedIssuesHonoursOwnerDirection(t *testing.T) {
	s := newCIPressureScheduler(config.CIPressureModeOff)
	directionAt := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	before, after := directionAt.Add(-48*time.Hour), directionAt.Add(time.Hour)
	merged := func(n int, at time.Time) github.IssuePRRecord {
		return github.IssuePRRecord{PRNumber: n, State: github.PRStateMerged, PROpenedAt: at}
	}
	s.SetIssueChurnLookup(churnLookupFor(map[int]github.IssueChurn{
		137: {Repo: "forager", Issue: 137, Merged: []github.IssuePRRecord{merged(1, before), merged(2, before), merged(3, before)}},
		138: {Repo: "forager", Issue: 138, Merged: []github.IssuePRRecord{merged(4, after), merged(5, after)}},
	}))
	issues := []github.Issue{
		{Repo: "forager", Number: 137, UnparkDecisionAt: directionAt},
		{Repo: "forager", Number: 138, UnparkDecisionAt: directionAt},
	}
	if got := churnIssueNumbers(s.withoutChurnedIssues("scanner", issues)); len(got) != 1 || got[0] != 137 {
		t.Fatalf("want #137 kept (churn predates the direction) and #138 withheld (churn after it), got %v", got)
	}
}
