package github

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#24919: every queue entry can say when review of its head
// was requested, when each perspective ran, and when provider headroom
// throttled it, so a reader measures reviewer time per head from the API
// instead of estimating it from comment timestamps.

func TestBuildReviewQueueExposesReviewTiming(t *testing.T) {
	opened := reviewQueueTestNow.Add(-3 * time.Hour)
	first := reviewQueueTestNow.Add(-40 * time.Minute)
	second := reviewQueueTestNow.Add(-30 * time.Minute)
	settled := reviewQueueTestNow.Add(-12 * time.Minute)
	received := reviewQueueTestNow.Add(-20 * time.Minute)
	prs := []PullRequest{{Repo: "acme/a", Number: 1, Title: "fix: timed", HeadSHA: "h1", CIStatus: "success", CreatedAt: opened}}
	q := BuildReviewQueue(prs, ReviewQueueOptions{
		Org: "acme",
		Now: reviewQueueTestNow,
		Verdicts: review.Artifact{Items: []review.Aggregate{{
			Repo: "acme/a", Number: 1, HeadSHA: "h1", Verdict: review.VerdictApprove,
			ReportReceipts: []review.ReportReceipt{
				{Perspective: review.PerspectiveStyle, DispatchedAt: first, ReceivedAt: received},
			},
		}}},
		Dispatch: review.DispatchState{
			Pending: []review.PendingReview{
				{Repo: "acme/a", Number: 1, HeadSHA: "h1", Perspective: review.PerspectiveCorrectness, Dispatched: second},
			},
			Recent: []review.RecentReview{
				{Repo: "acme/a", Number: 1, HeadSHA: "h1", Perspective: review.PerspectiveSecurity, Dispatched: first, Confirmed: settled},
			},
			Throttles: []review.ReviewThrottleRecord{{
				Repo: "acme/a", Number: 1, HeadSHA: "h1", Reason: "provider-headroom",
				Intervals: []review.ReviewThrottleInterval{{Start: first, End: second, Reason: "provider-budget"}},
				StartedAt: reviewQueueTestNow.Add(-5 * time.Minute),
				LastAt:    reviewQueueTestNow,
			}},
		},
	})
	e := findEntry(t, q, "acme/a", 1)
	if !e.ReviewRequestedAt.Equal(first) {
		t.Fatalf("review_requested_at = %v, want the earliest dispatch %v", e.ReviewRequestedAt, first)
	}
	if len(e.Perspectives) != 3 {
		t.Fatalf("perspectives = %+v, want correctness (in flight), security (settled) and style (receipt)", e.Perspectives)
	}
	want := []ReviewQueuePerspective{
		{Name: string(review.PerspectiveCorrectness), StartedAt: second},
		{Name: string(review.PerspectiveSecurity), StartedAt: first, DoneAt: settled},
		{Name: string(review.PerspectiveStyle), StartedAt: first, DoneAt: received},
	}
	for i, w := range want {
		if e.Perspectives[i] != w {
			t.Fatalf("perspectives[%d] = %+v, want %+v", i, e.Perspectives[i], w)
		}
	}
	if len(e.ThrottledIntervals) != 2 {
		t.Fatalf("throttled_intervals = %+v, want the closed one and the open one", e.ThrottledIntervals)
	}
	closed, open := e.ThrottledIntervals[0], e.ThrottledIntervals[1]
	if !closed.Start.Equal(first) || !closed.End.Equal(second) || closed.Reason != "provider-budget" {
		t.Fatalf("closed interval = %+v", closed)
	}
	if !open.Start.Equal(reviewQueueTestNow.Add(-5*time.Minute)) || !open.End.IsZero() || open.Reason != "provider-headroom" {
		t.Fatalf("open interval = %+v, want the record's open hold with no end", open)
	}
}

// A redispatched perspective spans its first dispatch to its last
// settlement: the reader wants the whole time the perspective cost, not the
// last round alone.
func TestBuildReviewQueuePerspectiveSpansRedispatches(t *testing.T) {
	opened := reviewQueueTestNow.Add(-3 * time.Hour)
	first := reviewQueueTestNow.Add(-40 * time.Minute)
	second := reviewQueueTestNow.Add(-10 * time.Minute)
	settledEarly := reviewQueueTestNow.Add(-30 * time.Minute)
	settledLate := reviewQueueTestNow.Add(-5 * time.Minute)
	prs := []PullRequest{{Repo: "acme/a", Number: 2, Title: "fix: redone", HeadSHA: "h2", CIStatus: "success", CreatedAt: opened}}
	q := BuildReviewQueue(prs, ReviewQueueOptions{
		Org: "acme",
		Now: reviewQueueTestNow,
		Dispatch: review.DispatchState{Recent: []review.RecentReview{
			{Repo: "acme/a", Number: 2, HeadSHA: "h2", Perspective: review.PerspectiveCorrectness, Dispatched: first, Confirmed: settledEarly},
			{Repo: "acme/a", Number: 2, HeadSHA: "h2", Perspective: review.PerspectiveCorrectness, Dispatched: second, Confirmed: settledLate},
		}},
	})
	e := findEntry(t, q, "acme/a", 2)
	if len(e.Perspectives) != 1 {
		t.Fatalf("perspectives = %+v, want one merged correctness run", e.Perspectives)
	}
	if !e.Perspectives[0].StartedAt.Equal(first) || !e.Perspectives[0].DoneAt.Equal(settledLate) {
		t.Fatalf("perspective = %+v, want first dispatch %v to last settlement %v", e.Perspectives[0], first, settledLate)
	}
	if !e.ReviewRequestedAt.Equal(first) {
		t.Fatalf("review_requested_at = %v, want %v", e.ReviewRequestedAt, first)
	}
}

// Nothing recorded for the head — or a head the records do not know — leaves
// the timing fields empty, so a reader keeps its own fallback
// (hivecommons/hive#24919).
func TestBuildReviewQueueTimingEmptyWithoutRecords(t *testing.T) {
	opened := reviewQueueTestNow.Add(-3 * time.Hour)
	prs := []PullRequest{
		{Repo: "acme/a", Number: 3, Title: "fix: no head", CIStatus: "success", CreatedAt: opened},
		{Repo: "acme/a", Number: 4, Title: "fix: unknown head", HeadSHA: "h4", CIStatus: "success", CreatedAt: opened},
	}
	q := BuildReviewQueue(prs, ReviewQueueOptions{
		Org: "acme",
		Now: reviewQueueTestNow,
		Verdicts: review.Artifact{Items: []review.Aggregate{{
			Repo: "acme/a", Number: 4, HeadSHA: "h4", Verdict: review.VerdictApprove,
			ReportReceipts: []review.ReportReceipt{{Perspective: review.PerspectiveDocsCurrency, DispatchedAt: opened, ReceivedAt: opened}},
		}}},
		Dispatch: review.DispatchState{
			Pending: []review.PendingReview{
				{Repo: "acme/a", Number: 4, HeadSHA: "other", Perspective: review.PerspectiveCorrectness, Dispatched: opened},
			},
			Throttles: []review.ReviewThrottleRecord{
				{Repo: "acme/a", Number: 4, HeadSHA: "other", StartedAt: opened},
			},
		},
	})
	for _, n := range []int{3} {
		e := findEntry(t, q, "acme/a", n)
		if !e.ReviewRequestedAt.IsZero() || len(e.Perspectives) != 0 || len(e.ThrottledIntervals) != 0 {
			t.Fatalf("#%d carries timing it should not: requested=%v perspectives=%+v throttled=%+v", n, e.ReviewRequestedAt, e.Perspectives, e.ThrottledIntervals)
		}
	}
	// PR 4's verdict receipts still answer for its head even with no
	// dispatch row: the artifact is the durable half of the timing. The
	// pending row and throttle record keyed to a different head must not
	// leak onto it.
	e := findEntry(t, q, "acme/a", 4)
	if !e.ReviewRequestedAt.Equal(opened) || len(e.Perspectives) != 1 || e.Perspectives[0].Name != string(review.PerspectiveDocsCurrency) || len(e.ThrottledIntervals) != 0 {
		t.Fatalf("PR 4 timing = requested %v perspectives %+v throttled %+v, want the artifact receipt alone", e.ReviewRequestedAt, e.Perspectives, e.ThrottledIntervals)
	}
}
