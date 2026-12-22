package github

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// A reviewer farm runs many workers behind one login, so the reviewer limit
// is sized per login from the runners that login is granted
// (hivecommons/hive#25951). These tests pin the admission side: the budget a
// resolver answers is honoured whole, an ungranted login keeps the base, and
// a refusal says when to redeliver without consuming anything.

const (
	// fleetLimitTestRunners is the fleet the granted login may run.
	fleetLimitTestRunners = 4
	// fleetLimitTestSecondHead is a newer head of the PR under review.
	fleetLimitTestSecondHead = "89abcdef0123456789abcdef0123456789abcdef"
)

// fullReviewArray is one complete review of repo#number at head: one verdict
// per built-in perspective.
func fullReviewArray(t *testing.T, repo string, number int, head string) string {
	t.Helper()
	reports := make([]string, 0, len(review.DefaultPerspectives))
	for _, perspective := range review.DefaultPerspectives {
		reports = append(reports, externalReport(t, repo, number, string(perspective), "approve", head))
	}
	return externalReportArray(t, reports...)
}

// grantFleetLogins lets both the farm login and a login with no runner grant
// submit verdicts, and sizes only the farm login's limit from its fleet.
func grantFleetLogins(h *externalVerdictTestClient, base, fleetLimit int) {
	h.client.SetExternalReviewerFunc(func(login, repo string) (bool, string) {
		if (login == "granted" || login == "ungranted") && strings.EqualFold(repo, "o/r") {
			return true, ""
		}
		return false, "no external review verdict grant for " + login + " in " + repo
	})
	h.client.SetExternalVerdictReviewerLimitFunc(func(login string) int {
		if login == "granted" {
			return fleetLimit
		}
		return base
	})
}

func TestExternalVerdictGrantedFleetDeliversOneFullReviewPerRunner(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	perspectives := len(review.DefaultPerspectives)
	// The base admits ONE full review; the fleet budget is one per runner.
	base := perspectives
	fleetLimit := fleetLimitTestRunners * perspectives
	h.client.SetExternalVerdictLimits(base, perspectives)
	grantFleetLogins(h, base, fleetLimit)

	for runner := 0; runner < fleetLimitTestRunners; runner++ {
		number := 100 + runner
		out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", number, "granted", fullReviewArray(t, "o/r", number, externalTestHead)))
		if err != nil {
			t.Fatalf("runner %d submit: %v", runner, err)
		}
		if !out.OK || out.Status != ExternalVerdictRecorded || len(out.Perspectives) != perspectives {
			t.Fatalf("runner %d outcome = %+v, want all %d perspectives recorded inside one window", runner, out, perspectives)
		}
		if out.RetryAfter != 0 {
			t.Fatalf("an admitted verdict named a retry-after of %s", out.RetryAfter)
		}
	}
	if len(h.posted) != fleetLimitTestRunners {
		t.Fatalf("posted %d reviews, want one per runner (%d)", len(h.posted), fleetLimitTestRunners)
	}

	// The derived budget is still a bound: one more full review is refused,
	// names the limit, posts nothing and says when to redeliver.
	over := 100 + fleetLimitTestRunners
	out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", over, "granted", fullReviewArray(t, "o/r", over, externalTestHead)))
	if err != nil {
		t.Fatalf("over-budget submit: %v", err)
	}
	if out.OK || out.Status != ExternalVerdictRefusedRateLimit {
		t.Fatalf("over-budget outcome = %+v, want rate_limited", out)
	}
	if out.RetryAfter <= 0 || out.RetryAfter > externalVerdictReviewerWindow {
		t.Fatalf("retry-after = %s, want a wait inside the %s window", out.RetryAfter, externalVerdictReviewerWindow)
	}
	for _, want := range []string{"external_verdict_reviewer_limit", "review.external_verdicts.reviews_per_runner_per_hour", "max_runners", "redeliver"} {
		if !strings.Contains(out.Reason, want) {
			t.Fatalf("refusal reason %q does not name %q", out.Reason, want)
		}
	}
	if len(h.posted) != fleetLimitTestRunners {
		t.Fatalf("the refused review was posted: %d reviews, want %d", len(h.posted), fleetLimitTestRunners)
	}
	if _, found := aggregateFor(t, h.dir, "o/r", over); found {
		t.Fatal("the refused review was recorded")
	}
}

func TestExternalVerdictUngrantedLoginKeepsBaseLimit(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	perspectives := len(review.DefaultPerspectives)
	base := perspectives
	h.client.SetExternalVerdictLimits(base, perspectives)
	grantFleetLogins(h, base, fleetLimitTestRunners*perspectives)

	first, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 200, "ungranted", fullReviewArray(t, "o/r", 200, externalTestHead)))
	if err != nil || !first.OK {
		t.Fatalf("first review from the ungranted login = %+v err=%v, want admitted under the base", first, err)
	}
	second, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 201, "ungranted", fullReviewArray(t, "o/r", 201, externalTestHead)))
	if err != nil {
		t.Fatalf("second submit: %v", err)
	}
	if second.OK || second.Status != ExternalVerdictRefusedRateLimit {
		t.Fatalf("second review from the ungranted login = %+v, want rate_limited at the base of %d", second, base)
	}
	if second.RetryAfter <= 0 {
		t.Fatalf("refusal carries no retry-after: %+v", second)
	}
	// The farm login's fleet budget is its own: the ungranted login having
	// spent the base does not touch it.
	farm, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 202, "granted", fullReviewArray(t, "o/r", 202, externalTestHead)))
	if err != nil || !farm.OK {
		t.Fatalf("farm login review = %+v err=%v, want admitted", farm, err)
	}
}

// The per-login resolver can only raise a limit. A resolver answering less
// than the base, and no resolver at all, both leave the base.
func TestExternalVerdictReviewerLimitResolverOnlyRaises(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	h.client.SetExternalVerdictLimits(40, 12)
	if reviewer, pr := h.client.externalVerdictLimitsFor("granted"); reviewer != 40 || pr != 12 {
		t.Fatalf("limits with no resolver = %d,%d, want 40,12", reviewer, pr)
	}
	h.client.SetExternalVerdictReviewerLimitFunc(func(string) int { return 1 })
	if reviewer, pr := h.client.externalVerdictLimitsFor("granted"); reviewer != 40 || pr != 12 {
		t.Fatalf("limits under a lower resolver = %d,%d, want the base 40,12", reviewer, pr)
	}
	h.client.SetExternalVerdictReviewerLimitFunc(func(login string) int {
		if login == "granted" {
			return 41
		}
		return 0
	})
	if reviewer, pr := h.client.externalVerdictLimitsFor("granted"); reviewer != 41 || pr != 12 {
		t.Fatalf("limits under a higher resolver = %d,%d, want 41,12", reviewer, pr)
	}
	if reviewer, _ := h.client.externalVerdictLimitsFor("someone-else"); reviewer != 40 {
		t.Fatalf("another login's limit = %d, want the base 40", reviewer)
	}
	h.client.SetExternalVerdictReviewerLimitFunc(nil)
	if reviewer, _ := h.client.externalVerdictLimitsFor("granted"); reviewer != 40 {
		t.Fatalf("limit after the resolver was removed = %d, want the base 40", reviewer)
	}
	var nilClient *Client
	nilClient.SetExternalVerdictReviewerLimitFunc(func(string) int { return 99 })
	if reviewer, pr := nilClient.externalVerdictLimitsFor("granted"); reviewer != externalVerdictReviewerLimit || pr != externalVerdictPRLimit {
		t.Fatalf("nil client limits = %d,%d, want the package defaults", reviewer, pr)
	}
}

// One head receives a full perspective set under a per-PR limit of exactly
// that size, and the next verdict for the same PR is refused by the per-PR
// limit with a retry-after.
func TestExternalVerdictPRLimitAdmitsOneFullPerspectiveSet(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	perspectives := len(review.DefaultPerspectives)
	h.client.SetExternalVerdictLimits(perspectives*10, perspectives)

	out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 300, "granted", fullReviewArray(t, "o/r", 300, externalTestHead)))
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if !out.OK || len(out.Perspectives) != perspectives {
		t.Fatalf("outcome = %+v, want the full set of %d perspectives admitted", out, perspectives)
	}

	// A newer head of the same PR: not a duplicate, so the per-PR limit is
	// what answers.
	h.reader.pr.HeadSHA = fleetLimitTestSecondHead
	req := externalRequest("o/r", 300, "granted", externalReport(t, "o/r", 300, "correctness", "approve", fleetLimitTestSecondHead))
	req.HeadSHA = fleetLimitTestSecondHead
	again, err := h.client.SubmitExternalVerdict(context.Background(), req)
	if err != nil {
		t.Fatalf("re-review submit: %v", err)
	}
	if again.OK || again.Status != ExternalVerdictRefusedRateLimit {
		t.Fatalf("re-review outcome = %+v, want rate_limited by the per-PR limit", again)
	}
	for _, want := range []string{"external_verdict_pr_limit", "review.external_verdicts.pr_limit_per_hour", "review.external_verdicts.pr_reviews_per_hour"} {
		if !strings.Contains(again.Reason, want) {
			t.Fatalf("refusal reason %q does not name %q", again.Reason, want)
		}
	}
	if again.RetryAfter <= 0 || again.RetryAfter > externalVerdictPRWindow {
		t.Fatalf("retry-after = %s, want a wait inside the %s window", again.RetryAfter, externalVerdictPRWindow)
	}
}

// A refused submission consumes nothing, so a worker that holds its verdict
// and redelivers is not charged for the refusals in between.
func TestExternalVerdictLimiterRefusalConsumesNothing(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	var limiter externalVerdictLimiter
	const limit = 7
	if reason, _, ok := limiter.admitN("farm", "o/r#1", now, 5, limit, time.Hour, limit, time.Hour); !ok {
		t.Fatalf("first set of five refused: %s", reason)
	}
	for attempt := 0; attempt < 3; attempt++ {
		reason, wait, ok := limiter.admitN("farm", "o/r#2", now, 5, limit, time.Hour, limit, time.Hour)
		if ok {
			t.Fatalf("attempt %d: a set of five was admitted with two left", attempt)
		}
		if wait != time.Hour {
			t.Fatalf("attempt %d: retry-after = %s, want the full hour until the first set ages out", attempt, wait)
		}
		if !strings.Contains(reason, "has 2 left, fewer than the 5") {
			t.Fatalf("attempt %d: reason %q does not say what is left", attempt, reason)
		}
	}
	// The two that were left are still there after three refusals.
	for i := 0; i < 2; i++ {
		if reason, ok := limiter.admit("farm", "o/r#2", now, limit, time.Hour, limit, time.Hour); !ok {
			t.Fatalf("single verdict %d refused after refusals that should have consumed nothing: %s", i, reason)
		}
	}
	if _, ok := limiter.admit("farm", "o/r#2", now, limit, time.Hour, limit, time.Hour); ok {
		t.Fatal("a verdict was admitted over the limit")
	}
}

// The retry-after is the moment the window has room for the WHOLE submission,
// and redelivering exactly then is admitted.
func TestExternalVerdictLimiterRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	const limit = 3
	fill := func() *externalVerdictLimiter {
		l := &externalVerdictLimiter{}
		for _, age := range []time.Duration{50 * time.Minute, 40 * time.Minute, 10 * time.Minute} {
			if reason, ok := l.admit("farm", "o/r#9", now.Add(-age), limit, time.Hour, limit*10, time.Hour); !ok {
				t.Fatalf("fixture admit at -%s refused: %s", age, reason)
			}
		}
		return l
	}
	for _, tc := range []struct {
		need int
		want time.Duration
	}{
		{need: 1, want: 10 * time.Minute},
		{need: 2, want: 20 * time.Minute},
		{need: 3, want: 50 * time.Minute},
	} {
		l := fill()
		reason, wait, ok := l.admitN("farm", "o/r#8", now, tc.need, limit, time.Hour, limit*10, time.Hour)
		if ok {
			t.Fatalf("need %d admitted into a full window", tc.need)
		}
		if wait != tc.want {
			t.Fatalf("need %d: retry-after = %s, want %s", tc.need, wait, tc.want)
		}
		if !strings.Contains(reason, "redeliver it in "+tc.want.String()) {
			t.Fatalf("need %d: reason %q does not name the wait", tc.need, reason)
		}
		if _, _, early := l.admitN("farm", "o/r#8", now.Add(wait-time.Second), tc.need, limit, time.Hour, limit*10, time.Hour); early {
			t.Fatalf("need %d: admitted a second before the retry-after", tc.need)
		}
		if reason, _, onTime := l.admitN("farm", "o/r#8", now.Add(wait), tc.need, limit, time.Hour, limit*10, time.Hour); !onTime {
			t.Fatalf("need %d: refused at the retry-after it was told: %s", tc.need, reason)
		}
	}

	// A submission larger than the whole window can never fit: no wait is
	// named, because redelivering it unchanged cannot succeed.
	l := fill()
	reason, wait, ok := l.admitN("farm", "o/r#8", now, limit+1, limit, time.Hour, limit*10, time.Hour)
	if ok || wait != 0 {
		t.Fatalf("oversized submission: ok=%t wait=%s, want refused with no retry-after", ok, wait)
	}
	if strings.Contains(reason, "redeliver") {
		t.Fatalf("oversized submission was told to redeliver: %q", reason)
	}

	// A slot that frees within the second is reported as the minimum wait,
	// never zero.
	edge := &externalVerdictLimiter{}
	if _, ok := edge.admit("farm", "o/r#1", now.Add(-time.Hour+200*time.Millisecond), 1, time.Hour, 10, time.Hour); !ok {
		t.Fatal("edge fixture refused")
	}
	if _, wait, ok := edge.admitN("farm", "o/r#2", now, 1, 1, time.Hour, 10, time.Hour); ok || wait != externalVerdictMinRetryAfter {
		t.Fatalf("edge: ok=%t wait=%s, want refused with the minimum %s", ok, wait, externalVerdictMinRetryAfter)
	}
}

// When both windows are full the wait is the longer one, and a refusal by the
// per-PR window alone carries that window's wait.
func TestExternalVerdictLimiterRetryAfterCoversBothWindows(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	both := &externalVerdictLimiter{}
	// The PR window filled 5 minutes ago (by another reviewer), the reviewer
	// window 30 minutes ago (on another PR).
	if _, ok := both.admit("other", "o/r#1", now.Add(-5*time.Minute), 1, time.Hour, 1, time.Hour); !ok {
		t.Fatal("PR fixture refused")
	}
	if _, ok := both.admit("farm", "o/r#2", now.Add(-30*time.Minute), 1, time.Hour, 1, time.Hour); !ok {
		t.Fatal("reviewer fixture refused")
	}
	reason, wait, ok := both.admitN("farm", "o/r#1", now, 1, 1, time.Hour, 1, time.Hour)
	if ok {
		t.Fatal("admitted with both windows full")
	}
	if wait != 55*time.Minute {
		t.Fatalf("retry-after = %s, want 55m0s: the PR window frees last", wait)
	}
	if !strings.Contains(reason, "external_verdict_reviewer_limit") {
		t.Fatalf("reason %q should name the reviewer limit first", reason)
	}

	// The reviewer window can never admit this submission (two verdicts
	// against a reviewer limit of one), so no wait is named even though the
	// full PR window would free in time: redelivering it unchanged would be
	// refused forever.
	never := &externalVerdictLimiter{}
	if _, _, ok := never.admitN("other", "o/r#1", now.Add(-5*time.Minute), 2, 2, time.Hour, 2, time.Hour); !ok {
		t.Fatal("unretryable fixture refused")
	}
	reason, wait, ok = never.admitN("farm", "o/r#1", now, 2, 1, time.Hour, 2, time.Hour)
	if ok || wait != 0 {
		t.Fatalf("submission above the reviewer limit: ok=%t wait=%s, want refused with no retry-after", ok, wait)
	}
	if strings.Contains(reason, "redeliver") {
		t.Fatalf("submission above the reviewer limit was told to redeliver: %q", reason)
	}
	// The mirror case: the PR window can never admit it, the reviewer window
	// is full but would free.
	neverPR := &externalVerdictLimiter{}
	if _, _, ok := neverPR.admitN("farm", "o/r#2", now.Add(-5*time.Minute), 2, 2, time.Hour, 2, time.Hour); !ok {
		t.Fatal("unretryable PR fixture refused")
	}
	if reason, wait, ok := neverPR.admitN("farm", "o/r#1", now, 2, 2, time.Hour, 1, time.Hour); ok || wait != 0 || strings.Contains(reason, "redeliver") {
		t.Fatalf("submission above the PR limit: ok=%t wait=%s reason=%q, want refused with no retry-after", ok, wait, reason)
	}

	prOnly := &externalVerdictLimiter{}
	if _, ok := prOnly.admit("other", "o/r#1", now.Add(-45*time.Minute), 10, time.Hour, 1, time.Hour); !ok {
		t.Fatal("PR-only fixture refused")
	}
	reason, wait, ok = prOnly.admitN("farm", "o/r#1", now, 1, 10, time.Hour, 1, time.Hour)
	if ok || wait != 15*time.Minute {
		t.Fatalf("PR-only: ok=%t wait=%s, want refused with 15m0s", ok, wait)
	}
	if !strings.Contains(reason, "external_verdict_pr_limit") || !strings.Contains(reason, "has 0 left") {
		t.Fatalf("PR-only reason %q does not name the PR limit and what is left", reason)
	}
}

func TestExternalVerdictLimiterHelpers(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	// A window that already has the room needs no wait.
	if wait := externalVerdictRetryAfter([]time.Time{now.Add(-time.Minute)}, 3, 2, time.Hour, now); wait != 0 {
		t.Fatalf("retry-after for a window with room = %s, want 0", wait)
	}
	if got := externalVerdictRoomLeft(5, 2); got != 3 {
		t.Fatalf("room left = %d, want 3", got)
	}
	if got := externalVerdictRoomLeft(5, 5); got != 0 {
		t.Fatalf("room left in a full window = %d, want 0", got)
	}
	// A limit lowered below what the window already holds has none, never a
	// negative count.
	if got := externalVerdictRoomLeft(2, 5); got != 0 {
		t.Fatalf("room left under a lowered limit = %d, want 0", got)
	}
	var nilLimiter *externalVerdictLimiter
	if reason, wait, ok := nilLimiter.admitN("farm", "o/r#1", now, 5, 1, time.Hour, 1, time.Hour); !ok || wait != 0 || reason != "" {
		t.Fatalf("nil limiter = %q %s %t, want admitted", reason, wait, ok)
	}
}
