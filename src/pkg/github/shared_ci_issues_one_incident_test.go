package github

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// One outage is one incident (hivecommons/hive#21334): two checks red on the
// same pull requests in one pass file ONE tracking issue, and a check red on
// other pull requests still files its own.
func TestSweepSharedCIIssuesFilesOneIncidentForChecksSharingPullRequests(t *testing.T) {
	s := &sharedCIIssueServer{}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	tracker := NewSharedCIIssueTracker()
	t0 := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
	red := func(number int, checks ...string) PullRequest {
		return PullRequest{Repo: "widget", Number: number, CIStatus: "failure", FailingChecks: checks}
	}
	snap := &ActionableResult{}
	snap.PRs.Items = []PullRequest{
		red(2269, "build / all builds", "build / image (gaming)"),
		red(2284, "build / all builds"),
		red(2296, "build / image (gaming)"),
		red(2297, "build / all builds", "build / image (gaming)"),
		red(3001, "lint"),
		red(3002, "lint"),
		red(3003, "lint"),
	}
	pass := func(at time.Time) {
		t.Helper()
		if _, err := c.SweepSharedCIIssues(context.Background(), snap, SharedCIIssueOptions{
			Tracker: tracker, Now: func() time.Time { return at },
		}); err != nil {
			t.Fatal(err)
		}
	}
	pass(t0)
	pass(t0.Add(sharedCIIssueSettle + time.Minute))
	var titles []string
	for _, req := range s.created {
		title, _ := req["title"].(string)
		titles = append(titles, title)
	}
	want := []string{
		"[shared-ci] build / all builds failing across acme/widget",
		"[shared-ci] lint failing across acme/widget",
	}
	if len(titles) != len(want) || titles[0] != want[0] || titles[1] != want[1] {
		t.Fatalf("filed %d incidents %q, want %d %q: checks failing on the same pull requests are one incident", len(titles), titles, len(want), want)
	}
}
