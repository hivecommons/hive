package github

import "testing"

func TestReviewWaitsForChecks(t *testing.T) {
	const head = "abc123"
	activity := func(required []string, statuses bool, checks ...PRActivityCheck) *PRCIActivity {
		return &PRCIActivity{Head: head, RequiredKnown: len(required) > 0, Required: required, StatusesKnown: statuses, Checks: checks}
	}
	done := func(name string) PRActivityCheck {
		return PRActivityCheck{Name: name, State: "completed", Conclusion: "success"}
	}
	running := func(name string) PRActivityCheck { return PRActivityCheck{Name: name, State: "in_progress"} }
	approval := activity([]string{"build"}, true)
	approval.WorkflowApproval = &PRWorkflowApproval{Pending: 1}

	for _, tc := range []struct {
		name string
		pr   PullRequest
		want bool
	}{
		{"no evidence at all", PullRequest{HeadSHA: head}, false},
		{"status says running", PullRequest{HeadSHA: head, CIChecksRunning: true}, true},
		{"pending, no real check runs", PullRequest{HeadSHA: head, CIStatus: "pending", CIRealCheckRunsKnown: true}, false},
		{"required check running", PullRequest{HeadSHA: head, CIActivity: activity([]string{"build"}, true, running("build"))}, true},
		{"required checks passed", PullRequest{HeadSHA: head, CIActivity: activity([]string{"build"}, true, done("build"))}, false},
		{"only an optional check runs", PullRequest{HeadSHA: head, CIChecksRunning: true, CIActivity: activity([]string{"build"}, true, done("build"), running("mobile"))}, false},
		{"required check not reported yet", PullRequest{HeadSHA: head, CIStatus: "success", CIActivity: activity([]string{"build", "test"}, true, done("build"))}, true},
		{"absent required context may be an unread status", PullRequest{HeadSHA: head, CIActivity: activity([]string{"build", "test"}, false, done("build"))}, false},
		{"nothing reported on a new head", PullRequest{HeadSHA: head, CIActivity: activity([]string{"build"}, false)}, true},
		{"tide waits for the review, not the reverse", PullRequest{HeadSHA: head, CIActivity: activity([]string{"build", "tide"}, true, done("build"))}, false},
		{"required unknown, a check runs", PullRequest{HeadSHA: head, CIActivity: activity(nil, true, done("build"), running("test"))}, true},
		{"checks belong to an earlier commit", PullRequest{HeadSHA: "def456", CIActivity: activity([]string{"build"}, true, done("build"))}, true},
		{"runs held for a maintainer's approval", PullRequest{HeadSHA: head, CIActivity: approval}, false},
	} {
		if got := tc.pr.ReviewWaitsForChecks(); got != tc.want {
			t.Errorf("%s: ReviewWaitsForChecks() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
