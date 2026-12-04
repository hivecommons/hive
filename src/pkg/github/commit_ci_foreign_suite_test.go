package github

import (
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func suiteRun(id, suite int64, conclusion string, prs ...int) *gh.CheckRun {
	cr := &gh.CheckRun{ID: gh.Ptr(id), Name: gh.Ptr("gate"), HeadSHA: gh.Ptr("head"),
		App: &gh.App{ID: gh.Ptr(int64(15368))}, Status: gh.Ptr("completed"), Conclusion: gh.Ptr(conclusion),
		CheckSuite: &gh.CheckSuite{ID: gh.Ptr(suite)}}
	for _, n := range prs {
		cr.PullRequests = append(cr.PullRequests, &gh.PullRequest{Number: gh.Ptr(n)})
	}
	return cr
}

func TestLatestCheckRunsForPRForeignSuite(t *testing.T) {
	red := suiteRun(1, 100, "failure")
	cases := []struct {
		name string
		pr   int
		runs []*gh.CheckRun
		want string
	}{
		{"red plain", 7, []*gh.CheckRun{red}, "failure"},
		{"later success in another suite does not hide red", 7, []*gh.CheckRun{red, suiteRun(2, 200, "success")}, "failure"},
		{"later success in another suite, unrelated PR", 7, []*gh.CheckRun{red, suiteRun(2, 200, "success", 9)}, "failure"},
		{"rerun in same suite turns green", 7, []*gh.CheckRun{red, suiteRun(2, 100, "success")}, "success"},
		{"PR-linked suite turns green", 7, []*gh.CheckRun{red, suiteRun(2, 200, "success", 7)}, "success"},
		{"no PR number keeps old rule", 0, []*gh.CheckRun{red, suiteRun(2, 200, "success")}, "success"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := latestCheckRunsForPR(tc.runs, tc.pr)
			if len(got) != 1 || got[0].GetConclusion() != tc.want {
				t.Fatalf("got %v, want conclusion %s", got, tc.want)
			}
		})
	}
}

func TestActivityCheckRunsForPRForeignSuite(t *testing.T) {
	runs := []*gh.CheckRun{suiteRun(1, 100, "failure", 7), suiteRun(2, 200, "success")}
	got := activityCheckRunsForPR(runs, 7)
	if len(got) != 1 || got[0].GetConclusion() != "failure" {
		t.Fatalf("ci_activity must keep the PR's red run, got %v", got)
	}
	got = activityCheckRunsForPR(runs, 0)
	if len(got) != 1 || got[0].GetConclusion() != "success" {
		t.Fatalf("no PR number keeps old rule, got %v", got)
	}
}
