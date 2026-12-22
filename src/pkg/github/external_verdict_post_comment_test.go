package github

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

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

// The documented progressive delivery ends with the last perspective sent
// PLAINLY (--body-file, no post_comment option). That call completes coverage,
// so it must post the aggregated body naming every perspective, not just its
// own: otherwise the one comment the reviewer promised covers one perspective
// while the hive recorded five.
func TestPlainCompletingSubmissionAggregatesEveryPerspective(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	perspectives := review.DefaultPerspectives

	for _, perspective := range perspectives[:len(perspectives)-1] {
		report := externalReport(t, "o/r", 67, string(perspective), "approve", externalTestHead)
		if out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 67, "granted", report))); err != nil || !out.OK {
			t.Fatalf("suppressed submit %s: %+v err=%v", perspective, out, err)
		}
	}
	if len(h.posted) != 0 {
		t.Fatalf("suppressed steps posted %d reviews, want 0", len(h.posted))
	}

	last := perspectives[len(perspectives)-1]
	out, err := h.client.SubmitExternalVerdict(context.Background(),
		externalRequest("o/r", 67, "granted", externalReport(t, "o/r", 67, string(last), "approve", externalTestHead)))
	if err != nil {
		t.Fatalf("plain completing submit: %v", err)
	}
	if !out.OK || !out.Recorded || !out.CommentPosted || out.CommentDeferred {
		t.Fatalf("outcome = %+v, want recorded with the comment posted", out)
	}
	if len(h.posted) != 1 {
		t.Fatalf("posted %d reviews over the whole run, want exactly 1", len(h.posted))
	}
	body := h.posted[0].GetBody()
	for _, perspective := range perspectives {
		if !strings.Contains(body, string(perspective)) {
			t.Errorf("the plain completing comment does not name perspective %q: %q", perspective, body)
		}
	}
	if !strings.Contains(body, "submitted by granted") {
		t.Errorf("the aggregated comment does not name the contributor whose grant authorized it: %q", body)
	}
}

// If the aggregated comment's post fails after the last verdict is recorded,
// the comment must stay recoverable: re-submitting the same suppressed
// perspective is refused as a duplicate verdict but posts the still-owed
// comment, and a further retry posts nothing.
func TestSuppressedAggregatedPostFailureIsRecoverable(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	perspectives := review.DefaultPerspectives
	last := perspectives[len(perspectives)-1]

	failPost := true
	failedPosts := 0
	h.client.externalVerdictState().post = func(_ context.Context, _ string, _ int, r *gh.PullRequestReviewRequest) error {
		if failPost {
			failedPosts++
			return errors.New("forge unavailable")
		}
		h.posted = append(h.posted, r)
		return nil
	}

	for _, perspective := range perspectives[:len(perspectives)-1] {
		report := externalReport(t, "o/r", 68, string(perspective), "approve", externalTestHead)
		if out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 68, "granted", report))); err != nil || !out.OK {
			t.Fatalf("suppressed submit %s: %+v err=%v", perspective, out, err)
		}
	}

	// The completing perspective records, then its aggregated post fails.
	out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(
		externalRequest("o/r", 68, "granted", externalReport(t, "o/r", 68, string(last), "approve", externalTestHead))))
	if err != nil {
		t.Fatalf("completing submit returned an error: %v", err)
	}
	if out.OK || out.Status != ExternalVerdictFailedPost {
		t.Fatalf("outcome = %+v, want a post_failed result", out)
	}
	if !out.Recorded || !out.CommentDeferred || out.CommentPosted {
		t.Fatalf("outcome = %+v, want recorded with the comment still owed", out)
	}
	if failedPosts != 1 || len(h.posted) != 0 {
		t.Fatalf("failed posts = %d, posted = %d, want 1 failure and nothing posted", failedPosts, len(h.posted))
	}

	// The retry: the duplicate guard cannot re-record, but the comment is owed.
	failPost = false
	out, err = h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(
		externalRequest("o/r", 68, "granted", externalReport(t, "o/r", 68, string(last), "approve", externalTestHead))))
	if err != nil {
		t.Fatalf("recovery submit: %v", err)
	}
	if !out.OK || out.Status != ExternalVerdictCommentRecovered || !out.CommentPosted {
		t.Fatalf("recovery outcome = %+v, want comment_recovered with the comment posted", out)
	}
	if out.Recorded {
		t.Fatalf("recovery reported a new verdict recorded; the verdicts were already on file")
	}
	if len(h.posted) != 1 {
		t.Fatalf("recovery posted %d reviews, want the one still-owed comment", len(h.posted))
	}

	// One more retry: the comment is on the PR now, so it is an ordinary
	// duplicate refusal that posts nothing.
	out, err = h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(
		externalRequest("o/r", 68, "granted", externalReport(t, "o/r", 68, string(last), "approve", externalTestHead))))
	if err != nil {
		t.Fatalf("second recovery submit: %v", err)
	}
	if out.OK || out.Status != ExternalVerdictRefusedDuplicate {
		t.Fatalf("repeat outcome = %+v, want a duplicate refusal", out)
	}
	if len(h.posted) != 1 {
		t.Fatalf("a repeat posted a second comment (%d total); the head has exactly one", len(h.posted))
	}
}

// An aggregated comment can carry perspectives another login submitted. It
// must name each perspective's own reporter instead of attributing every
// report to whoever completed coverage.
func TestAggregatedCommentNamesEachPerspectivesReporter(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	h.client.SetExternalReviewerFunc(func(login, _ string) (bool, string) {
		if login == "granted" || login == "second" {
			return true, ""
		}
		return false, "no external review verdict grant for " + login
	})
	// A capped dispatch asked for exactly this two-perspective set.
	dispatched := time.Now().UTC()
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 69, HeadSHA: externalTestHead, Perspective: review.PerspectiveCorrectness, Agent: "reviewer", Dispatched: dispatched},
		{Repo: "o/r", Number: 69, HeadSHA: externalTestHead, Perspective: review.PerspectiveSecurity, Agent: "reviewer", Dispatched: dispatched},
	}})

	first := externalReport(t, "o/r", 69, "correctness", "approve", externalTestHead)
	if out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 69, "granted", first))); err != nil || !out.OK {
		t.Fatalf("first submit: %+v err=%v", out, err)
	}
	second := externalReport(t, "o/r", 69, "security", "approve", externalTestHead)
	if out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 69, "second", second))); err != nil || !out.OK {
		t.Fatalf("second submit: %+v err=%v", out, err)
	}

	if len(h.posted) != 1 {
		t.Fatalf("posted %d reviews, want the one aggregated comment", len(h.posted))
	}
	body := h.posted[0].GetBody()
	for _, want := range []string{"`correctness` by granted", "`security` by second"} {
		if !strings.Contains(body, want) {
			t.Errorf("aggregated body does not name %q; it misattributes a report: %q", want, body)
		}
	}
}

// An empty owed set is never complete: with nothing to compare against, a
// suppression must not post. This also pins the boundary the mutation runner
// found on the len(owed) == 0 guard.
func TestExternalVerdictCoverageCompleteNeedsAnOwedSet(t *testing.T) {
	report := review.PerspectiveReport{Perspective: review.PerspectiveCorrectness}
	if externalVerdictCoverageComplete([]review.PerspectiveReport{report}, nil) {
		t.Fatal("coverage was reported complete with no owed set; a suppression must never post on nothing")
	}
	if externalVerdictCoverageComplete(nil, []review.Perspective{review.PerspectiveCorrectness}) {
		t.Fatal("coverage was reported complete with no reports on file")
	}
	if !externalVerdictCoverageComplete([]review.PerspectiveReport{report}, []review.Perspective{review.PerspectiveCorrectness}) {
		t.Fatal("coverage was reported incomplete although the owed perspective is on file")
	}
}

// A capped dispatch (review.max_perspectives_per_pr) completes the head's
// asked set before every configured perspective has arrived. The extra
// suppressed submissions must not post a second aggregated comment for the
// same review: the head's one comment is recorded as posted the moment it
// lands.
func TestCappedAskedSetPostsOneCommentForExtraPerspectives(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	dispatched := time.Now().UTC()
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		{Repo: "o/r", Number: 70, HeadSHA: externalTestHead, Perspective: review.PerspectiveCorrectness, Agent: "reviewer", Dispatched: dispatched},
		{Repo: "o/r", Number: 70, HeadSHA: externalTestHead, Perspective: review.PerspectiveSecurity, Agent: "reviewer", Dispatched: dispatched},
	}})

	for i, perspective := range review.DefaultPerspectives {
		report := externalReport(t, "o/r", 70, string(perspective), "approve", externalTestHead)
		out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 70, "granted", report)))
		if err != nil || !out.OK {
			t.Fatalf("suppressed submit %s: %+v err=%v", perspective, out, err)
		}
		if i == 1 && len(h.posted) != 1 {
			// The planner asked for exactly these two perspectives: the head's
			// one comment is owed as soon as they are both on file, not only
			// when the remaining configured perspectives arrive.
			t.Fatalf("after the asked set of 2 perspectives %d comments were posted, want the 1 that is owed", len(h.posted))
		}
	}

	if len(h.posted) != 1 {
		t.Fatalf("the capped set posted %d aggregated comments over five perspective verdicts, want exactly 1", len(h.posted))
	}
	body := h.posted[0].GetBody()
	for _, owed := range []string{"correctness", "security"} {
		if !strings.Contains(body, "`"+owed+"`") {
			t.Errorf("the one aggregated comment does not name the owed perspective %q: %q", owed, body)
		}
	}
}

// A PLAIN repeat recovers the still-owed aggregated comment too: a caller that
// retries the perspective with --body-file (no post_comment option) must not
// be left with a refused duplicate and no comment.
func TestPlainDuplicateRecoversOwedComment(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	perspectives := review.DefaultPerspectives
	last := perspectives[len(perspectives)-1]

	failPost := true
	h.client.externalVerdictState().post = func(_ context.Context, _ string, _ int, r *gh.PullRequestReviewRequest) error {
		if failPost {
			return errors.New("forge unavailable")
		}
		h.posted = append(h.posted, r)
		return nil
	}
	for _, perspective := range perspectives[:len(perspectives)-1] {
		report := externalReport(t, "o/r", 71, string(perspective), "approve", externalTestHead)
		if out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(externalRequest("o/r", 71, "granted", report))); err != nil || !out.OK {
			t.Fatalf("suppressed submit %s: %+v err=%v", perspective, out, err)
		}
	}
	if out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(
		externalRequest("o/r", 71, "granted", externalReport(t, "o/r", 71, string(last), "approve", externalTestHead)))); err != nil || out.OK {
		t.Fatalf("completing submit: %+v err=%v, want a failed post", out, err)
	}

	failPost = false
	out, err := h.client.SubmitExternalVerdict(context.Background(),
		externalRequest("o/r", 71, "granted", externalReport(t, "o/r", 71, string(last), "approve", externalTestHead)))
	if err != nil {
		t.Fatalf("plain retry: %v", err)
	}
	if !out.OK || out.Status != ExternalVerdictCommentRecovered || !out.CommentPosted {
		t.Fatalf("plain retry outcome = %+v, want comment_recovered with the comment posted", out)
	}
	if len(h.posted) != 1 {
		t.Fatalf("plain retry posted %d reviews, want the one owed comment", len(h.posted))
	}
}

// externalVerdictReporters names each distinct submitter once and ignores a
// report written before the relay stamped one, which is what decides whether
// the aggregated footer names per-perspective reporters at all.
func TestExternalVerdictReportersDedupesAndSkipsEmpty(t *testing.T) {
	got := externalVerdictReporters([]review.PerspectiveReport{
		{Perspective: review.PerspectiveCorrectness, ReporterAgent: ""},
		{Perspective: review.PerspectiveSecurity, ReporterAgent: "alice"},
		{Perspective: review.PerspectiveStyle, ReporterAgent: " alice "},
		{Perspective: review.PerspectiveDocsCurrency, ReporterAgent: "bob"},
	})
	if len(got) != 2 || got[0] != "alice" || got[1] != "bob" {
		t.Fatalf("reporters = %v, want [alice bob]: distinct names once, in order, empty skipped", got)
	}
}
