package cistatus

import (
	"testing"

	"github.com/hivecommons/hive/pkg/checkdrift"
)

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

// TestReasonAwaitsCheck: every reason ReasonIsPending counts as waiting —
// the checks are running, queued or not yet reported — except a confirmed
// reporting stall, whose check has provably stopped. The keep/leave
// decision on a running fix task hangs on this split (review of
// hivecommons/hive#27141): an unverified read must keep what a running
// check keeps, a confirmed stall must not.
func TestReasonAwaitsCheck(t *testing.T) {
	cases := []struct {
		reason string
		want   bool
	}{
		{"", false},
		{"check-pending", true},
		{"status-pending", true},
		{"required-check-pending:build", true},
		{"pending: 2 checks queued", true},
		{"required-check-missing:e2e", true},
		{"ci-reporting-unverified:check=\"build\" head-read: api-http-502 (permission/rate-limit/unavailable; not a CI verdict) owner-action-required", true},
		{"ci-reporting-stalled:check=\"build\" check-id=1 owner-action-required", false},
		{"ci-unverified", false},
		{"check-failing: lint", false},
		{"review-gate:awaiting-review-approval", false},
	}
	for _, tc := range cases {
		if got := ReasonAwaitsCheck(tc.reason); got != tc.want {
			t.Errorf("ReasonAwaitsCheck(%q) = %v, want %v", tc.reason, got, tc.want)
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

// TestCutRequiredCheckMissing: the drift-refined form names the same missing
// context as the bare form, so every refiner keyed on the bare prefix sees it.
func TestCutRequiredCheckMissing(t *testing.T) {
	cases := []struct {
		reason  string
		missing string
		ok      bool
	}{
		{"required-check-missing:test (22)", "test (22)", true},
		{"required-check-missing-unpublished:test (22)", "test (22)", true},
		{"required-check-pending:test (22)", "", false},
		{"required-check-skipped:test (22)", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		missing, ok := CutRequiredCheckMissing(tc.reason)
		if missing != tc.missing || ok != tc.ok {
			t.Errorf("CutRequiredCheckMissing(%q) = %q, %v; want %q, %v", tc.reason, missing, ok, tc.missing, tc.ok)
		}
		if got := IsRequiredCheckMissing(tc.reason); got != tc.ok {
			t.Errorf("IsRequiredCheckMissing(%q) = %v, want %v", tc.reason, got, tc.ok)
		}
	}
}

// TestRequiredCheckMissingReason: the one constructor applies the drift
// refinement exactly when the checkdrift snapshot has proved the context
// unsatisfiable for the repository, so a construction site cannot forget it
// (hivecommons/hive#25813 review).
func TestRequiredCheckMissingReason(t *testing.T) {
	t.Cleanup(func() { checkdrift.Replace(nil) })
	checkdrift.Replace([]checkdrift.Finding{{
		Repo:       "o/r",
		Mismatches: []checkdrift.Mismatch{{Required: "test (22)", Kind: checkdrift.KindMatrixDetail}},
	}})
	cases := []struct {
		repo, missing, want string
	}{
		{"o/r", "test (22)", "required-check-missing-unpublished:test (22)"},
		{"o/r", "build", "required-check-missing:build"},
		{"other/r", "test (22)", "required-check-missing:test (22)"},
	}
	for _, tc := range cases {
		if got := RequiredCheckMissingReason(tc.repo, tc.missing); got != tc.want {
			t.Errorf("RequiredCheckMissingReason(%q, %q) = %q, want %q", tc.repo, tc.missing, got, tc.want)
		}
	}
}
