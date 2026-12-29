package github

import (
	"strings"
	"testing"
	"time"
)

func TestReviewCheckWait(t *testing.T) {
	const head = "abc123"
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	limits := ReviewCheckLimits{Max: 2 * time.Hour, NoChecks: 10 * time.Minute}
	activity := func(required []string, statuses bool, checks ...PRActivityCheck) *PRCIActivity {
		return &PRCIActivity{Head: head, RequiredKnown: len(required) > 0, Required: required, StatusesKnown: statuses, Checks: checks}
	}
	done := func(name string) PRActivityCheck {
		return PRActivityCheck{Name: name, State: "completed", Conclusion: "success"}
	}
	running := func(name string) PRActivityCheck { return PRActivityCheck{Name: name, State: "in_progress"} }
	held := func(a *PRCIActivity) *PRCIActivity {
		a.WorkflowApproval = &PRWorkflowApproval{Pending: 1}
		return a
	}
	const (
		wait    = "wait"
		review  = "review"
		overdue = "overdue"
	)
	for _, tc := range []struct {
		name  string
		pr    PullRequest
		age   time.Duration
		want  string
		cause string
	}{
		{"required check running", PullRequest{CIActivity: activity([]string{"build"}, true, running("build"))}, time.Minute, wait, "build"},
		{"required checks passed", PullRequest{CIActivity: activity([]string{"build"}, true, done("build"))}, time.Minute, review, ""},
		{"only an optional check runs", PullRequest{CIActivity: activity([]string{"build"}, true, done("build"), running("mobile"))}, time.Minute, review, ""},
		{"required check not reported", PullRequest{CIStatus: "success", CIActivity: activity([]string{"build", "test"}, true, done("build"))}, time.Minute, wait, "test"},
		{"required check never reports", PullRequest{CIActivity: activity([]string{"build", "test"}, true, done("build"))}, 3 * time.Hour, overdue, "test"},
		{"absent context may be an unread status", PullRequest{CIActivity: activity([]string{"build", "test"}, false, done("build"))}, time.Minute, review, ""},
		{"tide waits for the review, not the reverse", PullRequest{CIActivity: activity([]string{"build", "tide"}, true, done("build"))}, time.Minute, review, ""},
		{"required unknown, a check runs", PullRequest{CIActivity: activity(nil, true, done("build"), running("test"))}, time.Minute, wait, "test"},
		{"optional check stuck in the queue", PullRequest{CIActivity: activity(nil, true, done("build"), running("test"))}, 3 * time.Hour, overdue, "test"},
		{"checks belong to an earlier commit", PullRequest{HeadSHA: "def456", CIActivity: activity(nil, true, done("build"))}, time.Minute, wait, "new commit"},

		// The moments after a push, with no required checks configured.
		{"no check registered yet", PullRequest{CIStatus: "pending", CIActivity: activity(nil, true)}, time.Minute, wait, "no check has started"},
		{"only a merge gate reported", PullRequest{CIStatus: "pending", CIActivity: activity(nil, true, running("tide"))}, time.Minute, wait, "no check has started"},
		{"repository without CI", PullRequest{CIStatus: "pending", CIActivity: activity(nil, true)}, 11 * time.Minute, review, ""},
		{"check listing failed", PullRequest{CIStatus: "pending"}, 11 * time.Minute, wait, "could not be read"},
		{"check listing keeps failing", PullRequest{CIStatus: "pending"}, 3 * time.Hour, overdue, "could not be read"},
		{"another forge, no statuses yet", PullRequest{CIStatus: "pending", CIRealCheckRunsKnown: true}, time.Minute, wait, "no check has started"},
		{"another forge, a status pending", PullRequest{CIStatus: "pending", CIRealCheckRunsKnown: true, CIRealCheckRuns: 1}, time.Minute, wait, "running"},

		// Checks that cannot start until somebody approves them.
		{"held workflow runs", PullRequest{CIActivity: held(activity([]string{"build"}, true))}, time.Minute, review, ""},
		{"held runs beside a running check", PullRequest{CIActivity: held(activity([]string{"build", "lint"}, true, running("lint")))}, time.Minute, wait, "lint"},
		{"prow waits for ok-to-test", PullRequest{Labels: []string{"needs-ok-to-test"}, CIActivity: activity([]string{"pull-unit"}, true)}, time.Minute, review, ""},
		{"prow, nothing required, no check", PullRequest{Labels: []string{"needs-ok-to-test"}, CIActivity: activity(nil, true)}, time.Minute, review, ""},
		{"prow held beside a running check", PullRequest{Labels: []string{"needs-ok-to-test"}, CIActivity: activity(nil, true, running("lint"))}, time.Minute, wait, "lint"},
		{"prow approved", PullRequest{Labels: []string{"needs-ok-to-test", "ok-to-test"}, CIActivity: activity([]string{"pull-unit"}, true)}, time.Minute, wait, "pull-unit"},
	} {
		if tc.pr.HeadSHA == "" {
			tc.pr.HeadSHA = head
		}
		tc.pr.HeadSeenAt = now.Add(-tc.age)
		w := tc.pr.ReviewCheckWait(limits, now)
		got := review
		if w.Waiting {
			got = wait
		} else if w.Overdue {
			got = overdue
		}
		if got != tc.want || !strings.Contains(w.Cause, tc.cause) || (tc.cause == "" && w.Cause != "") {
			t.Errorf("%s: got %s %q, want %s naming %q", tc.name, got, w.Cause, tc.want, tc.cause)
		}
	}

	stuck := PullRequest{HeadSHA: head, HeadSeenAt: now.Add(-100 * time.Hour), CIActivity: activity(nil, true, running("test"))}
	if !stuck.ReviewCheckWait(ReviewCheckLimits{}, now).Waiting {
		t.Error("with no limit a running check must hold the review for as long as it runs")
	}
}

func TestStampReviewHeadSeenIsNotMovedByLaterUpdates(t *testing.T) {
	push := time.Now().Add(-time.Hour).Truncate(time.Second)
	prs := []PullRequest{{Repo: "o/r", Number: 1, HeadSHA: "stamp-a", UpdatedAt: push}}
	StampReviewHeadSeen(prs, time.Now())
	prs[0].UpdatedAt = time.Now()
	StampReviewHeadSeen(prs, time.Now())
	if !prs[0].HeadSeenAt.Equal(push) {
		t.Fatalf("a comment moved the head's clock: %v, want %v", prs[0].HeadSeenAt, push)
	}
	prs[0].HeadSHA = "stamp-b"
	StampReviewHeadSeen(prs, time.Now())
	if prs[0].HeadSeenAt.Equal(push) {
		t.Fatal("a new head kept the old head's clock")
	}
}
