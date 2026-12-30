package github

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/review"
)

const (
	// serialTestHeads is the reviewer farm the verdict path is sized for:
	// forty workers each delivering to its own pull request head.
	serialTestHeads = 40
	// serialTestForgeDelay is how long the fake forge takes to accept one
	// review post.
	serialTestForgeDelay = 150 * time.Millisecond
	// serialTestWait bounds every "eventually" in these tests.
	serialTestWait = 10 * time.Second
)

// slowForge is a forge whose review post takes a fixed time. It records how
// many posts ran at once, can hold posts until released, and can hold every
// post until a set number of them are in flight at once (the overlap latch).
type slowForge struct {
	delay   time.Duration
	running atomic.Int32
	peak    atomic.Int32
	posts   atomic.Int32
	fail    atomic.Bool
	gate    chan struct{}
	// overlap, when positive, is how many posts must be in flight at once
	// before any of them may finish: the post that sees that many peers
	// opens the latch for everyone. overlapMissed makes every post after
	// the first held-out one fail at once, so a path that serialises posts
	// fails the test instead of hanging it.
	overlap       int32
	latch         chan struct{}
	latched       atomic.Bool
	overlapMissed atomic.Bool
	mu            sync.Mutex
	posted        []string
	canceled      atomic.Int32
}

func (f *slowForge) post(ctx context.Context, repo string, number int, _ *gh.PullRequestReviewRequest) error {
	now := f.running.Add(1)
	defer f.running.Add(-1)
	for {
		peak := f.peak.Load()
		if now <= peak || f.peak.CompareAndSwap(peak, now) {
			break
		}
	}
	f.posts.Add(1)
	if f.overlap > 0 {
		if now >= f.overlap && f.latched.CompareAndSwap(false, true) {
			close(f.latch)
		}
		if !f.latched.Load() {
			if f.overlapMissed.Load() {
				return errors.New("forge posts on different heads never overlapped")
			}
			select {
			case <-f.latch:
			case <-time.After(serialTestWait):
				f.overlapMissed.Store(true)
				return fmt.Errorf("held a forge post for %s waiting for %d posts in flight at once, want verdicts on different heads to overlap", serialTestWait, f.overlap)
			case <-ctx.Done():
				f.canceled.Add(1)
				return ctx.Err()
			}
		}
	}
	if f.gate != nil {
		<-f.gate
	}
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			f.canceled.Add(1)
			return ctx.Err()
		}
	}
	if f.fail.Load() {
		return errors.New("forge said 502")
	}
	f.mu.Lock()
	f.posted = append(f.posted, fmt.Sprintf("%s#%d", repo, number))
	f.mu.Unlock()
	return nil
}

func serialTestClient(t *testing.T, forge *slowForge) *externalVerdictTestClient {
	t.Helper()
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	h.client.externalVerdictState().post = forge.post
	return h
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	testutil.Eventually(t, serialTestWait, cond, "timed out waiting for %s", what)
}

// Forty reviewers delivering to forty different heads do not wait on one
// another: the forge holds every post until half the farm is in flight at
// once, which can never happen while one delivery waits for another to
// finish. Under the old process-wide lock this took forty deliveries end to
// end. The wall clock is logged but never asserted: a loaded runner (the
// race detector, parallel test shards) inflates the work around the posts,
// so a wall-clock budget fails at exactly the moment the property it stood
// for holds — run 52855142442 measured 7.05s of wall with all 40 posts
// overlapped.
func TestExternalVerdictsForDifferentHeadsDoNotWaitOnEachOther(t *testing.T) {
	forge := &slowForge{
		delay:   serialTestForgeDelay,
		overlap: serialTestHeads / 2,
		latch:   make(chan struct{}),
	}
	h := serialTestClient(t, forge)
	h.client.SetExternalVerdictLimits(serialTestHeads*2, serialTestHeads*2)

	var wg sync.WaitGroup
	outs := make([]ExternalVerdictResult, serialTestHeads)
	errs := make([]error, serialTestHeads)
	start := make(chan struct{})
	for i := 0; i < serialTestHeads; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			number := 500 + i
			outs[i], errs[i] = h.client.SubmitExternalVerdict(context.Background(),
				externalRequest("o/r", number, "granted", externalReport(t, "o/r", number, "correctness", "approve", externalTestHead)))
		}(i)
	}
	began := time.Now()
	close(start)
	wg.Wait()
	wall := time.Since(began)

	if !forge.latched.Load() {
		t.Fatalf("the forge never saw %d posts in flight at once (peak %d); verdicts on different heads waited on each other", forge.overlap, forge.peak.Load())
	}
	for i := range outs {
		if errs[i] != nil || !outs[i].OK || !outs[i].Recorded || !outs[i].CommentPosted {
			t.Fatalf("verdict %d = %+v err=%v, want posted and recorded", i, outs[i], errs[i])
		}
	}
	serial := time.Duration(serialTestHeads) * serialTestForgeDelay
	t.Logf("%d verdicts on %d heads, forge delay %s each: wall %s (one at a time would be at least %s), peak concurrent posts %d",
		serialTestHeads, serialTestHeads, serialTestForgeDelay, wall, serial, forge.peak.Load())
	if peak := forge.peak.Load(); peak < serialTestHeads/2 {
		t.Fatalf("at most %d forge posts overlapped, want most of the %d", peak, serialTestHeads)
	}
	if got := len(forge.posted); got != serialTestHeads {
		t.Fatalf("forge accepted %d posts, want %d", got, serialTestHeads)
	}
}

// Two submissions for the same head stay ordered: the second waits for the
// first to post and record, then is refused as the duplicate it is. Exactly
// one review is posted.
func TestExternalVerdictsForTheSameHeadStayOrderedAndTheDuplicateIsRefused(t *testing.T) {
	forge := &slowForge{gate: make(chan struct{})}
	h := serialTestClient(t, forge)
	report := externalReport(t, "o/r", 600, "correctness", "approve", externalTestHead)
	key := externalVerdictHeadKey("o/r", 600, externalTestHead)
	locks := &h.client.externalVerdictState().submitLocks

	type answer struct {
		out ExternalVerdictResult
		err error
	}
	answers := make(chan answer, 2)
	submit := func() {
		out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 600, "granted", report))
		answers <- answer{out, err}
	}
	go submit()
	eventually(t, "the first submission to reach the forge", func() bool { return forge.posts.Load() == 1 })
	go submit()
	eventually(t, "the second submission to queue behind the first", func() bool { return locks.waiting(key) == 2 })
	// A different head is not held up by the two above.
	forgeOther := h.client.externalVerdictState().post
	h.client.externalVerdictState().mu.Lock()
	h.client.externalVerdictState().post = func(context.Context, string, int, *gh.PullRequestReviewRequest) error { return nil }
	h.client.externalVerdictState().mu.Unlock()
	if out, err := h.client.SubmitExternalVerdict(context.Background(),
		externalRequest("o/r", 601, "granted", externalReport(t, "o/r", 601, "correctness", "approve", externalTestHead))); err != nil || !out.OK {
		t.Fatalf("a verdict on another head while #600 is in flight = %+v err=%v, want recorded", out, err)
	}
	h.client.externalVerdictState().mu.Lock()
	h.client.externalVerdictState().post = forgeOther
	h.client.externalVerdictState().mu.Unlock()
	if got := forge.posts.Load(); got != 1 {
		t.Fatalf("the second submission reached the forge (%d posts) before the first finished", got)
	}
	close(forge.gate)

	first, second := <-answers, <-answers
	if first.out.OK == second.out.OK {
		t.Fatalf("answers = %+v and %+v, want exactly one recorded", first.out, second.out)
	}
	refused := first.out
	if refused.OK {
		refused = second.out
	}
	if refused.Status != ExternalVerdictRefusedDuplicate {
		t.Fatalf("the loser = %+v, want a duplicate refusal", refused)
	}
	if got := forge.posts.Load(); got != 1 {
		t.Fatalf("forge saw %d posts for one head, want exactly 1", got)
	}
	if got := locks.waiting(key); got != 0 {
		t.Fatalf("the head's lock is still tracked by %d users after both finished", got)
	}
}

// A submission that waits too long behind another one on its head is told so
// (overloaded, with a wait to retry after) instead of hanging; it is charged
// nothing and records nothing. A caller that hangs up while waiting gets the
// same answer at once.
func TestExternalVerdictWaitingOnItsHeadIsAnsweredOverloaded(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	state := h.client.externalVerdictState()
	key := externalVerdictHeadKey("o/r", 610, externalTestHead)
	unlock, ok := state.submitLocks.acquire(context.Background(), key, time.Second)
	if !ok {
		t.Fatal("could not take the head's lock")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	began := time.Now()
	out, err := h.client.SubmitExternalVerdict(ctx,
		externalRequest("o/r", 610, "granted", externalReport(t, "o/r", 610, "correctness", "approve", externalTestHead)))
	if err != nil || out.OK || out.Status != ExternalVerdictOverloaded {
		t.Fatalf("outcome = %+v err=%v, want overloaded", out, err)
	}
	if out.RetryAfter != externalVerdictOverloadRetryAfter {
		t.Fatalf("retry after = %s, want %s", out.RetryAfter, externalVerdictOverloadRetryAfter)
	}
	if waited := time.Since(began); waited >= externalVerdictHeadWait {
		t.Fatalf("a caller that hung up still waited %s", waited)
	}
	if len(h.posted) != 0 || len(state.limiter.reviewer["granted"]) != 0 {
		t.Fatalf("an overloaded submission posted %d reviews and was charged %d admissions, want 0 and 0",
			len(h.posted), len(state.limiter.reviewer["granted"]))
	}
	// The wait itself is bounded: a second waiter with a short wait gives up.
	if _, got := state.submitLocks.acquire(context.Background(), key, time.Millisecond); got {
		t.Fatal("a second holder took a held key")
	}
	unlock()
	if out, err := h.client.SubmitExternalVerdict(context.Background(),
		externalRequest("o/r", 610, "granted", externalReport(t, "o/r", 610, "correctness", "approve", externalTestHead))); err != nil || !out.OK {
		t.Fatalf("after the head is free = %+v err=%v, want recorded", out, err)
	}
}

// A forge failure hands the reservation back: the failed post leaves nothing
// recorded, charges nothing, and the same verdict is admitted on the retry
// even when the limits have room for only one submission.
func TestExternalVerdictForgeFailureRollsBackTheReservation(t *testing.T) {
	forge := &slowForge{}
	forge.fail.Store(true)
	h := serialTestClient(t, forge)
	h.client.SetExternalVerdictLimits(1, 1)
	state := h.client.externalVerdictState()
	report := externalReport(t, "o/r", 620, "correctness", "approve", externalTestHead)

	for attempt := 1; attempt <= 3; attempt++ {
		out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 620, "granted", report))
		if err == nil || out.Status != ExternalVerdictFailedPost || out.Recorded {
			t.Fatalf("attempt %d against a failing forge = %+v err=%v, want post_failed with nothing recorded", attempt, out, err)
		}
		if got := len(state.limiter.reviewer["granted"]) + len(state.limiter.pr[externalVerdictPRKey("o/r", 620)]); got != 0 {
			t.Fatalf("attempt %d left %d admissions charged after a failed post, want 0", attempt, got)
		}
		if externalVerdictStored(h.dir, "o/r", 620, review.PerspectiveCorrectness, externalTestHead) {
			t.Fatalf("attempt %d recorded a verdict whose post failed", attempt)
		}
	}
	forge.fail.Store(false)
	out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 620, "granted", report))
	if err != nil || !out.OK || !out.Recorded || !out.CommentPosted {
		t.Fatalf("retry once the forge is back = %+v err=%v, want posted and recorded", out, err)
	}
	if got := len(state.limiter.reviewer["granted"]); got != 1 {
		t.Fatalf("a recorded verdict is charged %d admissions, want 1", got)
	}
	// The limit of one is now spent, and still enforced.
	out, _ = h.client.SubmitExternalVerdict(context.Background(),
		externalRequest("o/r", 621, "granted", externalReport(t, "o/r", 621, "correctness", "approve", externalTestHead)))
	if out.Status != ExternalVerdictRefusedRateLimit {
		t.Fatalf("a second verdict past the limit = %+v, want rate_limited", out)
	}
}

// A refusal found after admission (here redundant_of) charges nothing either.
func TestExternalVerdictRefusalAfterAdmissionChargesNothing(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	state := h.client.externalVerdictState()
	report := externalReport(t, "o/r", 625, "correctness", "changes_requested", externalTestHead)
	out, err := h.client.SubmitExternalVerdict(context.Background(), ExternalVerdictRequest{
		Repo: "o/r", Number: 625, HeadSHA: externalTestHead, Login: "granted", Report: report,
	})
	if err != nil || out.OK || out.Status != ExternalVerdictRefusedShape {
		t.Fatalf("outcome = %+v err=%v, want a shape refusal for a change request with no findings", out, err)
	}
	if got := len(state.limiter.reviewer["granted"]); got != 0 {
		t.Fatalf("a refused submission is charged %d admissions, want 0", got)
	}
}

// The per-reviewer limit holds under concurrency: of many verdicts racing on
// different heads, exactly the limit are admitted and the rest are refused as
// rate limited, with nothing posted for them.
func TestExternalVerdictLimitsHoldUnderConcurrency(t *testing.T) {
	const limit = 7
	forge := &slowForge{delay: 5 * time.Millisecond}
	h := serialTestClient(t, forge)
	h.client.SetExternalVerdictLimits(limit, serialTestHeads)

	var wg sync.WaitGroup
	var admitted, limited atomic.Int32
	start := make(chan struct{})
	for i := 0; i < serialTestHeads; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			number := 700 + i
			out, err := h.client.SubmitExternalVerdict(context.Background(),
				externalRequest("o/r", number, "granted", externalReport(t, "o/r", number, "correctness", "approve", externalTestHead)))
			switch {
			case err == nil && out.OK:
				admitted.Add(1)
			case out.Status == ExternalVerdictRefusedRateLimit:
				limited.Add(1)
			default:
				t.Errorf("verdict %d = %+v err=%v, want recorded or rate_limited", i, out, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if admitted.Load() != limit || limited.Load() != serialTestHeads-limit {
		t.Fatalf("admitted %d and rate limited %d of %d, want %d and %d", admitted.Load(), limited.Load(), serialTestHeads, limit, serialTestHeads-limit)
	}
	if got := len(forge.posted); got != limit {
		t.Fatalf("forge accepted %d posts, want the %d admitted", got, limit)
	}
}

// The per-PR limit holds under concurrency too: five perspectives racing on
// one head with room for three record three.
func TestExternalVerdictPRLimitHoldsUnderConcurrencyOnOneHead(t *testing.T) {
	const limit = 3
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone"})
	h.client.SetExternalVerdictLimits(serialTestHeads, limit)
	var wg sync.WaitGroup
	var admitted, limited atomic.Int32
	for _, perspective := range review.DefaultPerspectives {
		wg.Add(1)
		go func(perspective review.Perspective) {
			defer wg.Done()
			out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(
				externalRequest("o/r", 800, "granted", externalReport(t, "o/r", 800, string(perspective), "approve", externalTestHead))))
			switch {
			case err == nil && out.OK:
				admitted.Add(1)
			case out.Status == ExternalVerdictRefusedRateLimit:
				limited.Add(1)
			default:
				t.Errorf("%s = %+v err=%v, want recorded or rate_limited", perspective, out, err)
			}
		}(perspective)
	}
	wg.Wait()
	if int(admitted.Load()) != limit || int(limited.Load()) != len(review.DefaultPerspectives)-limit {
		t.Fatalf("admitted %d and rate limited %d, want %d and %d", admitted.Load(), limited.Load(), limit, len(review.DefaultPerspectives)-limit)
	}
}

// A client that hangs up after its verdict was admitted does not leave the
// review posted but unrecorded: the post and the record finish under their
// own deadline, so the client's retry meets the duplicate guard instead of
// posting a second review.
func TestExternalVerdictClientHangUpAfterAdmissionStillRecords(t *testing.T) {
	forge := &slowForge{delay: 20 * time.Millisecond}
	h := serialTestClient(t, forge)
	ctx, cancel := context.WithCancel(context.Background())
	report := externalReport(t, "o/r", 630, "correctness", "approve", externalTestHead)
	done := make(chan ExternalVerdictResult, 1)
	go func() {
		out, _ := h.client.SubmitExternalVerdict(ctx, externalRequest("o/r", 630, "granted", report))
		done <- out
	}()
	eventually(t, "the submission to reach the forge", func() bool { return forge.posts.Load() == 1 })
	cancel()
	out := <-done
	if !out.OK || !out.Recorded || !out.CommentPosted {
		t.Fatalf("outcome after the client hung up mid-post = %+v, want posted and recorded", out)
	}
	if forge.canceled.Load() != 0 {
		t.Fatal("the client's hang-up cancelled a post that was already admitted")
	}
	retry, _ := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 630, "granted", report))
	if retry.Status != ExternalVerdictRefusedDuplicate || forge.posts.Load() != 1 {
		t.Fatalf("retry = %+v with %d posts, want a duplicate refusal and still 1 post", retry, forge.posts.Load())
	}
}

// A post that outlives its deadline fails as a post failure and rolls back.
func TestExternalVerdictPostIsBoundedByItsOwnDeadline(t *testing.T) {
	ctx, cancel := externalVerdictBounded(context.Background(), time.Millisecond, false)
	defer cancel()
	forge := &slowForge{delay: serialTestWait}
	if err := forge.post(ctx, "o/r", 1, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("post under a 1ms deadline = %v, want deadline exceeded", err)
	}
	parent, stop := context.WithCancel(context.Background())
	stop()
	detached, cancelDetached := externalVerdictBounded(parent, time.Minute, false)
	defer cancelDetached()
	if detached.Err() != nil {
		t.Fatal("a detached step was cancelled by its caller")
	}
	attached, cancelAttached := externalVerdictBounded(parent, time.Minute, true)
	defer cancelAttached()
	if attached.Err() == nil {
		t.Fatal("an admission read was not cancelled by its caller")
	}
}

// The recorded-but-comment-failed case: the perspective that completes a
// head's coverage records, its aggregated post fails, and a re-submit of any
// recorded perspective posts the one owed comment instead of being refused
// as a duplicate forever.
func TestExternalVerdictOwedCommentIsRecoveredAfterAFailedPost(t *testing.T) {
	forge := &slowForge{}
	h := serialTestClient(t, forge)
	perspectives := review.DefaultPerspectives
	last := len(perspectives) - 1
	for i, perspective := range perspectives {
		forge.fail.Store(i == last)
		out, _ := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(
			externalRequest("o/r", 640, "granted", externalReport(t, "o/r", 640, string(perspective), "approve", externalTestHead))))
		if i < last && (!out.OK || !out.CommentDeferred) {
			t.Fatalf("perspective %s = %+v, want recorded with the comment deferred", perspective, out)
		}
		if i == last && (out.OK || out.Status != ExternalVerdictFailedPost || !out.Recorded || !out.CommentDeferred) {
			t.Fatalf("completing perspective with a failing forge = %+v, want post_failed, recorded, comment owed", out)
		}
	}
	if got := len(forge.posted); got != 0 {
		t.Fatalf("forge accepted %d posts while failing, want 0", got)
	}
	forge.fail.Store(false)
	out, err := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(
		externalRequest("o/r", 640, "granted", externalReport(t, "o/r", 640, string(perspectives[0]), "approve", externalTestHead))))
	if err != nil || !out.OK || out.Status != ExternalVerdictCommentRecovered || !out.CommentPosted {
		t.Fatalf("re-submit of a recorded perspective = %+v err=%v, want comment_recovered", out, err)
	}
	if got := len(forge.posted); got != 1 {
		t.Fatalf("forge accepted %d posts, want the one owed comment", got)
	}
	again, _ := h.client.SubmitExternalVerdict(context.Background(), suppressedRequest(
		externalRequest("o/r", 640, "granted", externalReport(t, "o/r", 640, string(perspectives[0]), "approve", externalTestHead))))
	if again.Status != ExternalVerdictRefusedDuplicate || len(forge.posted) != 1 {
		t.Fatalf("a repeat after the comment is posted = %+v with %d posts, want a duplicate refusal and 1 post", again, len(forge.posted))
	}
}

// The report listing names only one pull request's files, never a
// neighbour's whose number shares a prefix, and reads no file it lists.
func TestExternalVerdictReportFilesNamesOnePullRequest(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mine := review.ReportFilePrefix("o/r", 12)
	write(mine + "b" + review.ReviewReportFileSuffix)
	write(mine + "a" + review.ReviewReportFileSuffix)
	write(review.ReportFilePrefix("o/r", 123) + "a" + review.ReviewReportFileSuffix)
	write(mine + "a.posted")
	write("unrelated.json")
	got := externalVerdictReportFiles(dir, "o/r", 12)
	want := []string{mine + "a" + review.ReviewReportFileSuffix, mine + "b" + review.ReviewReportFileSuffix}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("report files = %v, want %v", got, want)
	}
	if got := externalVerdictReportFiles(filepath.Join(dir, "missing"), "o/r", 12); len(got) != 0 {
		t.Fatalf("a missing directory listed %v, want nothing", got)
	}
}

// dropExternalVerdictTimes removes only the reservation's own admissions.
func TestDropExternalVerdictTimesRemovesOnlyTheReservation(t *testing.T) {
	at := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	earlier, later := at.Add(-time.Minute), at.Add(time.Minute)
	got := dropExternalVerdictTimes([]time.Time{earlier, at, at, at, later}, at, 2)
	if len(got) != 3 || !got[0].Equal(earlier) || !got[1].Equal(at) || !got[2].Equal(later) {
		t.Fatalf("after dropping 2 of 3 = %v, want [earlier at later]", got)
	}
	var nilLimiter *externalVerdictLimiter
	if _, _, release, ok := nilLimiter.reserveN("a", "b", at, 1, 1, time.Hour, 1, time.Hour); !ok || release == nil {
		t.Fatal("a nil limiter must admit with a usable release")
	} else {
		release()
	}
	var l externalVerdictLimiter
	_, _, release, ok := l.reserveN("a", "o/r#1", at, 2, 2, time.Hour, 2, time.Hour)
	if !ok {
		t.Fatal("reservation refused with room")
	}
	if _, _, refused, ok := l.reserveN("a", "o/r#1", at, 1, 2, time.Hour, 2, time.Hour); ok || refused != nil {
		t.Fatal("a full window admitted another reservation")
	}
	release()
	release()
	if len(l.reviewer["a"]) != 0 || len(l.pr["o/r#1"]) != 0 {
		t.Fatalf("after release reviewer=%d pr=%d, want 0 and 0", len(l.reviewer["a"]), len(l.pr["o/r#1"]))
	}
}
