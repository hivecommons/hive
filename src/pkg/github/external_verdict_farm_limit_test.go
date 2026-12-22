package github

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// External verdict rate limiting for a reviewer farm
// (hivecommons/hive#25951). A farm runs many workers behind one login,
// distinguished only by a per-worker instance. Before the fix the reviewer
// window was keyed on the login alone, so the whole fleet shared one 30 per
// hour budget however many workers it ran; the window is now keyed on
// login#instance, with a per-login aggregate sized from the grant keeping the
// abuse bound. These tests pin both sides: a granted fleet is not throttled
// to one worker's throughput, and a caller that exceeds the login's budget —
// granted more workers than it runs, or none at all — is still refused.

// Each worker instance gets its own reviewer budget: the same login's second
// worker is not refused because the first one spent the login's window.
func TestExternalVerdictLimiterKeysReviewerWindowPerInstance(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	var limiter externalVerdictLimiter
	// One admission for worker-a against its own budget of one.
	if d := limiter.admit("granted", "worker-a", "o/r#1", now, 1, time.Hour, 10, 10, time.Hour); !d.OK {
		t.Fatalf("worker-a's first verdict refused: %s", d.Reason)
	}
	// The same login's worker-b has a window of its own, so it is admitted
	// even though worker-a exhausted a limit of one.
	if d := limiter.admit("granted", "worker-b", "o/r#2", now, 1, time.Hour, 10, 10, time.Hour); !d.OK {
		t.Fatalf("worker-b's verdict refused although instances are keyed separately: %s", d.Reason)
	}
	// Worker-a's own window is still full.
	d := limiter.admit("granted", "worker-a", "o/r#3", now, 1, time.Hour, 10, 10, time.Hour)
	if d.OK {
		t.Fatal("worker-a's second verdict was admitted over its own limit of one")
	}
	if !strings.Contains(d.Reason, "external_verdict_reviewer_limit") {
		t.Fatalf("reason does not name the reviewer limit: %q", d.Reason)
	}
	// A submission without an instance keeps the historic keying: it counts
	// against the login's own window, not any worker's.
	if d := limiter.admit("granted", "", "o/r#4", now, 1, time.Hour, 10, 10, time.Hour); !d.OK {
		t.Fatalf("instance-less verdict refused: %s", d.Reason)
	}
}

// The per-login aggregate bounds every instance of one login together, so a
// client cannot multiply its budget by inventing instance names.
func TestExternalVerdictLimiterLoginAggregateBoundsInstances(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	var limiter externalVerdictLimiter
	// A login budget of two across every instance, per-worker budgets of ten.
	for i, instance := range []string{"worker-a", "worker-b"} {
		if d := limiter.admit("granted", instance, fmt.Sprintf("o/r#%d", i+1), now, 10, time.Hour, 2, 10, time.Hour); !d.OK {
			t.Fatalf("%s's verdict refused: %s", instance, d.Reason)
		}
	}
	d := limiter.admit("granted", "worker-c", "o/r#3", now, 10, time.Hour, 2, 10, time.Hour)
	if d.OK {
		t.Fatal("a third instance's verdict was admitted over the login's aggregate limit of two")
	}
	if !strings.Contains(d.Reason, "external_verdict_login_limit") {
		t.Fatalf("reason does not name the login limit: %q", d.Reason)
	}
	if !strings.Contains(d.Reason, "review.external_verdicts.login_limit_per_hour") {
		t.Fatalf("reason does not name the config field a caller must change: %q", d.Reason)
	}
	// Another login's fleet is unaffected: the aggregate is per login.
	if d := limiter.admit("other", "worker-a", "o/r#4", now, 10, time.Hour, 2, 10, time.Hour); !d.OK {
		t.Fatalf("another login's verdict refused by this login's aggregate: %s", d.Reason)
	}
}

// A rate-limited answer says how long to wait: the retry-after is the time
// until the oldest admission in the refusing window ages out, so it counts
// down as the window slides.
func TestExternalVerdictLimiterRetryAfterCountsDown(t *testing.T) {
	start := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	var limiter externalVerdictLimiter
	if d := limiter.admit("granted", "worker-a", "o/r#1", start, 1, time.Hour, 10, 10, time.Hour); !d.OK {
		t.Fatalf("first verdict refused: %s", d.Reason)
	}
	d := limiter.admit("granted", "worker-a", "o/r#2", start.Add(10*time.Minute), 1, time.Hour, 10, 10, time.Hour)
	if d.OK {
		t.Fatal("second verdict was admitted over a limit of one")
	}
	if got, want := d.RetryAfter, 50*time.Minute; got != want {
		t.Fatalf("retry-after 10 minutes into the window = %s, want %s", got, want)
	}
	d = limiter.admit("granted", "worker-a", "o/r#3", start.Add(30*time.Minute), 1, time.Hour, 10, 10, time.Hour)
	if d.OK {
		t.Fatal("third verdict was admitted over a limit of one")
	}
	if got, want := d.RetryAfter, 30*time.Minute; got != want {
		t.Fatalf("retry-after 30 minutes into the window = %s, want %s", got, want)
	}
	// Once the oldest admission ages out the window admits again.
	if d := limiter.admit("granted", "worker-a", "o/r#4", start.Add(61*time.Minute), 1, time.Hour, 10, 10, time.Hour); !d.OK {
		t.Fatalf("verdict after the window slid refused: %s", d.Reason)
	}
}

// The login-limit resolver: nil keeps the fail-closed historic bound (the
// per-worker reviewer limit), an installed value applies, and a non-positive
// answer falls back to the reviewer limit rather than disabling the bound.
func TestExternalVerdictLoginLimitFuncDefaultAndOverride(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	if got := h.client.externalVerdictLoginLimit("granted"); got != externalVerdictReviewerLimit {
		t.Fatalf("default login limit = %d, want the reviewer limit %d", got, externalVerdictReviewerLimit)
	}
	h.client.SetExternalVerdictLoginLimitFunc(func(login string) int {
		if login == "granted" {
			return 240
		}
		return 30
	})
	if got := h.client.externalVerdictLoginLimit("granted"); got != 240 {
		t.Fatalf("installed login limit = %d, want 240", got)
	}
	if got := h.client.externalVerdictLoginLimit("other"); got != 30 {
		t.Fatalf("other login's limit = %d, want 30", got)
	}
	h.client.SetExternalVerdictLoginLimitFunc(func(login string) int { return 0 })
	if got := h.client.externalVerdictLoginLimit("granted"); got != externalVerdictReviewerLimit {
		t.Fatalf("non-positive resolver answer = %d, want the fail-closed reviewer limit %d", got, externalVerdictReviewerLimit)
	}
}

// The scenario the issue measured: a login granted a fleet of workers, each
// running one full five-perspective review inside one window. With the
// per-instance keying and a grant-sized login budget, every one of them
// lands; a worker beyond the grant's budget is still refused, with a
// retry-after the client can wait out.
func TestExternalVerdictFarmInstancesEachDeliverFullReview(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	perspectives := review.DefaultPerspectives
	// A grant for four workers (max_runners 4) at a per-worker budget of
	// exactly one five-perspective review: the login budget the grant derives
	// is 4 × 5 = 20 admissions per hour, so four full reviews fit inside one
	// window and a fifth worker's does not.
	const workers = 4
	h.client.SetExternalVerdictLimits(len(perspectives), externalVerdictPRLimit)
	h.client.SetExternalVerdictLoginLimitFunc(func(string) int { return workers * len(perspectives) })
	for w := 1; w <= workers; w++ {
		instance := fmt.Sprintf("worker-%d", w)
		// Each worker reviews its own PR: the duplicate guard is per
		// PR/head/perspective, and the farm's claims serialize workers on to
		// different PRs exactly this way. Perspectives are delivered
		// suppressed with the last one posting, the per-perspective shape
		// the farm's reviewer runs, so each PR ends with exactly one
		// aggregated comment.
		number := 500 + w
		for i, perspective := range perspectives {
			req := externalRequest("o/r", number, "granted", externalReport(t, "o/r", number, string(perspective), "approve", externalTestHead))
			req.Instance = instance
			if i < len(perspectives)-1 {
				req = suppressedRequest(req)
			}
			out, err := h.client.SubmitExternalVerdict(context.Background(), req)
			if err != nil {
				t.Fatalf("%s submit %s: %v", instance, perspective, err)
			}
			if !out.OK || out.Status != ExternalVerdictRecorded {
				t.Fatalf("%s perspective %s outcome = %+v, want recorded; a granted fleet must not be throttled to one worker's budget", instance, perspective, out)
			}
		}
	}
	// A fifth worker beyond the grant's budget is refused by the login
	// aggregate — not by any worker's own window, which is empty for this
	// worker and holds exactly its own review's five for the others.
	req := externalRequest("o/r", 600, "granted", externalReport(t, "o/r", 600, "correctness", "approve", externalTestHead))
	req.Instance = "worker-5"
	out, err := h.client.SubmitExternalVerdict(context.Background(), req)
	if err != nil {
		t.Fatalf("over-budget submit: %v", err)
	}
	if out.OK || out.Status != ExternalVerdictRefusedRateLimit {
		t.Fatalf("over-budget outcome = %+v, want rate_limited", out)
	}
	if !strings.Contains(out.Reason, "external_verdict_login_limit") {
		t.Fatalf("reason does not name the login limit: %q", out.Reason)
	}
	if out.RetryAfterSeconds <= 0 {
		t.Fatalf("rate-limited outcome carries retry_after_s = %d, want a positive wait", out.RetryAfterSeconds)
	}
	if out.RetryAfterSeconds > 3600 {
		t.Fatalf("retry_after_s = %d, want at most the one-hour window", out.RetryAfterSeconds)
	}
	if len(h.posted) != workers {
		t.Fatalf("posted %d reviews, want one per fully reviewed PR (%d)", len(h.posted), workers)
	}
}
