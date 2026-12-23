package github

import (
	"context"
	"errors"
	"fmt"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// githubDeferral (hivecommons/hive#26189) classifies the failures a
// retry-later caller logs at Debug instead of Warn: a deadline or
// cancellation, a pacing shed, a critical-reserve refusal (an ErrPacingShed
// match, apibudget_reserve.go) and a GitHub rate limit. A definite refusal
// is not a deferral.
func TestGitHubDeferral(t *testing.T) {
	transport := func(err error) error {
		return fmt.Errorf(`Get "https://api.github.com/repos/o/r/issues/42": %w`, err)
	}
	reserve := &apiBudgetReserveError{msg: ErrAPIBudgetReserve.Error() + " (caller hive, 246 core calls left, critical 250, reset in 3m14s)"}
	for _, tc := range []struct {
		err          error
		wantReason   string
		wantDeferred bool
	}{
		{context.DeadlineExceeded, "deadline", true},
		{fmt.Errorf("stage engine: write o/r#42: %w", context.DeadlineExceeded), "deadline", true},
		{context.Canceled, "deadline", true},
		{transport(reserve), "api pacing", true},
		{transport(ErrPacingShed), "api pacing", true},
		{transport(&gh.RateLimitError{}), "api pacing", true},
		{errors.New("GET https://api.github.com/repos/o/r: 403 Resource not accessible by integration"), "", false},
	} {
		reason, ok := githubDeferral(tc.err)
		if ok != tc.wantDeferred || reason != tc.wantReason {
			t.Errorf("githubDeferral(%v) = %q, %v; want %q, %v", tc.err, reason, ok, tc.wantReason, tc.wantDeferred)
		}
	}
}
