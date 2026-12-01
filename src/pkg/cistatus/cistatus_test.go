package cistatus

import "testing"

func TestReasonIsPending(t *testing.T) {
	cases := []struct {
		reason string
		want   bool
	}{
		{"", false},
		{"check-pending", true},
		{"status-pending", true},
		{"required-check-pending: build", false},
		{"pending: 2 checks queued", true},
		{"required-check-missing: e2e", true},
		{"required-check-missing:e2e", true},
		{"ci-unverified", false},
		{"check-failing: lint", false},
		{"required-check-failing: build", false},
		{"status-failure", false},
		{"check-runs", false},
		{"pending:no-space", false},
		{"pending-review", false},
		{"check-PENDING", false},
	}
	for _, tc := range cases {
		if got := ReasonIsPending(tc.reason); got != tc.want {
			t.Errorf("ReasonIsPending(%q) = %v, want %v", tc.reason, got, tc.want)
		}
	}
}

func TestBlockedPullRequestTargetRun(t *testing.T) {
	cases := []struct {
		event, conclusion string
		want              bool
	}{
		{"pull_request_target", "startup_failure", true},
		{"PULL_REQUEST_TARGET", " startup_failure ", true},
		{"pull_request_target", "failure", false},
		{"pull_request_target", "success", false},
		{"pull_request_target", "action_required", false},
		{"pull_request", "startup_failure", false},
		{"push", "startup_failure", false},
		{"", "startup_failure", false},
		{"pull_request_target", "", false},
	}
	for _, tc := range cases {
		if got := BlockedPullRequestTargetRun(tc.event, tc.conclusion); got != tc.want {
			t.Errorf("BlockedPullRequestTargetRun(%q, %q) = %v, want %v", tc.event, tc.conclusion, got, tc.want)
		}
	}
}
