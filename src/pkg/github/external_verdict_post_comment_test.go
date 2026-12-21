package github

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// Per-perspective delivery: a reviewer that judges one perspective at a time
// submits each with post_comment:false. Every submission records exactly what
// a resident verdict records, so the stage tracker's PerspectivesDone
// advances 1,2,3,4,5 instead of jumping from 0 to 5, and the submission that
// completes coverage posts the ONE aggregated comment a combined submission
// always posted.

func postCommentOption(v bool) *bool { return &v }

// suppressedRequest is one single-perspective submission that records its
// verdict and posts nothing.
func suppressedRequest(req ExternalVerdictRequest) ExternalVerdictRequest {
	req.PostComment = postCommentOption(false)
	return req
}

func TestExternalVerdictPerPerspectiveProgressPostsOneCommentAtTheEnd(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	perspectives := review.DefaultPerspectives
	last := len(perspectives) - 1

	for i, perspective := range perspectives {
		report := externalReport(t, "o/r", 60, string(perspective), "approve", externalTestHead)
		out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 60, "granted", report)))
		if err != nil {
			t.Fatalf("submit %s: %v", perspective, err)
		}
		if !out.OK || out.Status != ExternalVerdictRecorded || !out.Recorded {
			t.Fatalf("submit %s outcome = %+v, want recorded", perspective, out)
		}

		// The counter reads the recorded perspectives, exactly as the stage
		// tracker does, so it must step by one on every submission.
		agg, ok := aggregateFor(t, h.dir, "o/r", 60)
		if !ok {
			t.Fatalf("no aggregate was collected after %s", perspective)
		}
		if got := len(agg.Perspectives); got != i+1 {
			t.Fatalf("after %d submissions the aggregate holds %d perspectives, want %d: %+v", i+1, got, i+1, agg.Perspectives)
		}

		if i < last {
			if out.CommentPosted || !out.CommentDeferred {
				t.Fatalf("perspective %d/%d reported comment_posted=%v comment_deferred=%v, want deferred", i+1, len(perspectives), out.CommentPosted, out.CommentDeferred)
			}
			if len(h.posted) != 0 {
				t.Fatalf("a suppressed submission posted a review (%d so far); it must post nothing until coverage completes", len(h.posted))
			}
			if agg.Verdict != review.VerdictIncomplete {
				t.Fatalf("after %d of %d perspectives the aggregate verdict = %q, want incomplete: a partial review must not read as reviewed", i+1, len(perspectives), agg.Verdict)
			}
			continue
		}

		// The final perspective completes coverage: exactly one comment.
		if !out.CommentPosted || out.CommentDeferred {
			t.Fatalf("final submission reported comment_posted=%v comment_deferred=%v, want a posted comment", out.CommentPosted, out.CommentDeferred)
		}
		if len(h.posted) != 1 {
			t.Fatalf("posted %d reviews over the whole per-perspective run, want exactly 1", len(h.posted))
		}
		if got := h.posted[0].GetEvent(); got != "COMMENT" {
			t.Fatalf("review event = %q, want COMMENT (never an approval)", got)
		}
		body := h.posted[0].GetBody()
		for _, p := range perspectives {
			if !strings.Contains(body, string(p)) {
				t.Errorf("the one aggregated body does not name perspective %q: %q", p, body)
			}
		}
		if !strings.Contains(body, "submitted by granted") {
			t.Errorf("the aggregated body does not name the contributor whose grant authorized it: %q", body)
		}
		if agg.Verdict != review.VerdictApprove {
			t.Fatalf("with every perspective recorded the aggregate verdict = %q, want approve", agg.Verdict)
		}
	}
}

// A suppressed submission never calls the comment API. Its body may be empty:
// nothing is posted, so there is no comment to compose.
func TestSuppressedExternalVerdictNeverPosts(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	req := suppressedRequest(externalRequest("o/r", 61, "granted",
		externalReport(t, "o/r", 61, "correctness", "approve", externalTestHead)))
	req.Body = ""

	out, err := h.client.SubmitExternalVerdict(context.Background(), req)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if !out.OK || !out.Recorded {
		t.Fatalf("outcome = %+v, want recorded", out)
	}
	if out.CommentPosted {
		t.Fatalf("suppressed submission reported comment_posted=true")
	}
	if !out.CommentDeferred {
		t.Fatalf("suppressed submission reported comment_deferred=false; the comment is owed by the submission that completes coverage")
	}
	if len(h.posted) != 0 {
		t.Fatalf("suppressed submission called the comment API %d times, want 0", len(h.posted))
	}
	agg, ok := aggregateFor(t, h.dir, "o/r", 61)
	if !ok || len(agg.Perspectives) != 1 {
		t.Fatalf("aggregate = %+v (ok=%v), want the one recorded perspective", agg.Perspectives, ok)
	}
}

// The duplicate guard is unchanged: the same perspective for the same head is
// still refused, suppressed or not, and the refusal posts nothing.
func TestSuppressedExternalVerdictDuplicateStillRefused(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	report := externalReport(t, "o/r", 62, "security", "approve", externalTestHead)

	if out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 62, "granted", report))); err != nil || !out.OK {
		t.Fatalf("first submit: %+v err=%v", out, err)
	}
	out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 62, "granted", report)))
	if err != nil {
		t.Fatalf("second submit: %v", err)
	}
	if out.OK || out.Status != ExternalVerdictRefusedDuplicate {
		t.Fatalf("duplicate outcome = %+v, want a duplicate refusal", out)
	}
	if out.Recorded || out.CommentPosted {
		t.Fatalf("duplicate reported recorded=%v comment_posted=%v, want both false", out.Recorded, out.CommentPosted)
	}
	if len(h.posted) != 0 {
		t.Fatalf("posted %d reviews, want 0", len(h.posted))
	}
}

// A partial set is not a review: two of the five perspectives record and
// count, but the aggregate stays incomplete and nothing is posted, so the PR
// is never marked reviewed on a half-done set.
func TestPartialPerPerspectiveSubmissionDoesNotMarkReviewed(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	for _, perspective := range []string{"correctness", "security"} {
		report := externalReport(t, "o/r", 63, perspective, "approve", externalTestHead)
		if out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 63, "granted", report))); err != nil || !out.OK {
			t.Fatalf("submit %s: %+v err=%v", perspective, out, err)
		}
	}
	agg, ok := aggregateFor(t, h.dir, "o/r", 63)
	if !ok {
		t.Fatal("no aggregate was collected for the PR")
	}
	if len(agg.Perspectives) != 2 {
		t.Fatalf("aggregate holds %d perspectives, want the two recorded", len(agg.Perspectives))
	}
	if agg.Verdict != review.VerdictIncomplete || agg.MergeEligible {
		t.Fatalf("a partial review produced verdict=%q merge_eligible=%v, want incomplete and not merge eligible", agg.Verdict, agg.MergeEligible)
	}
	if len(h.posted) != 0 {
		t.Fatalf("partial set posted %d reviews, want 0", len(h.posted))
	}
}

// The historic single-array call is unchanged: no option means post
// immediately, one comment for the whole array, nothing deferred.
func TestExternalVerdictArrayWithoutOptionStillPostsImmediately(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	array := externalReportArray(t,
		externalReport(t, "o/r", 64, "correctness", "approve", externalTestHead),
		externalReport(t, "o/r", 64, "security", "approve", externalTestHead),
	)

	out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 64, "granted", array))
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if !out.OK || !out.Recorded || !out.CommentPosted || out.CommentDeferred {
		t.Fatalf("outcome = %+v, want recorded with the comment posted immediately", out)
	}
	if len(h.posted) != 1 {
		t.Fatalf("posted %d reviews, want exactly 1", len(h.posted))
	}
}

// A head the planner asked for a smaller set on is owed only what was asked:
// the aggregated comment posts when that set is covered, not only when the
// whole configured set is.
func TestExternalVerdictCoverageFollowsTheAskedSet(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	// Seed AFTER the fixture, which installs its own empty dispatch state.
	dispatched := time.Now().UTC()
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 65, HeadSHA: externalTestHead, Perspective: review.PerspectiveCorrectness, Agent: "reviewer", Dispatched: dispatched},
		{Repo: "o/r", Number: 65, HeadSHA: externalTestHead, Perspective: review.PerspectiveSecurity, Agent: "reviewer", Dispatched: dispatched},
	}})

	for _, perspective := range []string{"correctness", "security"} {
		report := externalReport(t, "o/r", 65, perspective, "approve", externalTestHead)
		out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 65, "granted", report)))
		if err != nil || !out.OK {
			t.Fatalf("submit %s: %+v err=%v", perspective, out, err)
		}
	}
	if len(h.posted) != 1 {
		t.Fatalf("posted %d reviews, want the one aggregated comment once the asked set was covered", len(h.posted))
	}
}
