package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Observed 2026-12-16 on hivecommons/hive#24343: the owner's relay pushed the
// review follow-ups, the review swarm parked the head at requires_human while
// the relay was offline, and the relay came back to an empty queue. The
// direction lived only in a PR comment; the fix queue carries 072 rework and
// nothing at 085. The author's next ready now offers it, and the row is not
// offered to anyone else.

const (
	authorDirectionTestHead = "fac26db900da91d9e92fcfd40f9bd0dba7ec6a9e"
	authorDirectionTestText = "replace the lock protocol with a compare-then-unlink using the existing wx retry"
)

func directionHub(t *testing.T) (*ContributeWSHub, *stagelabels.Store, *review.HumanChangeRequests) {
	t.Helper()
	hub, _, store := reworkHub(t)
	hub.fixPRReadHook = func(_ context.Context, repo string, number int) (*gh.PullRequest, error) {
		return &gh.PullRequest{
			Title:   gh.Ptr("relay: review follow-ups"),
			HTMLURL: gh.Ptr("https://github.com/org/r/pull/1"),
			Head:    &gh.PullRequestBranch{SHA: gh.Ptr(authorDirectionTestHead)},
		}, nil
	}
	fixPRStates(hub, nil)
	requests := review.NewHumanChangeRequests("")
	hub.directionRequests = func() review.HumanChangeRequestStore { return requests }
	return hub, store, requests
}

func parkAtNeedsDecision(t *testing.T, store *stagelabels.Store, author string) string {
	t.Helper()
	key := stagelabels.Key("org/r", 1)
	store.Observe(key, stagelabels.NeedsDecision, "requires_human")
	store.NoteAuthor(key, author)
	return key
}

// A direction recorded while the author's relay was away is offered on its
// next ready, and the waiting lane spent no claim while it was away.
func TestAuthorDirectionOfferedWhenRelayReturns(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	at := time.Now().Add(-time.Hour)
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText, Actor: "clubanderson", At: at,
	})

	if rec, _ := store.Get(key); rec.AuthorDirection.Count != 0 {
		t.Fatalf("an absent relay spent a claim: %+v", rec.AuthorDirection)
	}

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 {
		t.Fatalf("selectFixTask = %+v, want the parked direction as a fix-pr", msg)
	}
	pr := msg.FixPRs[0]
	if pr.Number != 1 || pr.HeadSHA != authorDirectionTestHead {
		t.Fatalf("fix_prs = %+v, want org/r#1 at %s", pr, authorDirectionTestHead)
	}
	if !strings.Contains(msg.Prompt, authorDirectionTestText) {
		t.Errorf("prompt does not carry the recorded direction:\n%s", msg.Prompt)
	}
	if rec, _ := store.Get(key); rec.AuthorDirection.Head != authorDirectionTestHead || rec.AuthorDirection.Count != 1 {
		t.Fatalf("claim not booked: %+v", rec.AuthorDirection)
	}
	if rec, _ := store.Get(key); !rec.AuthorDirection.At.Equal(at) {
		t.Fatalf("the direction's recorded time moved on claim: got %v, want %v", rec.AuthorDirection.At, at)
	}
}

// A changes-requested review recorded in the review store still feeds the
// same path when the stage record carries no direction of its own.
func TestAuthorDirectionFromReviewStore(t *testing.T) {
	hub, store, requests := directionHub(t)
	parkAtNeedsDecision(t, store, "clubanderson")
	if err := requests.Record(review.HumanChangeRequest{
		Repo: "org/r", Number: 1, HeadSHA: authorDirectionTestHead,
		Source: review.HumanChangeRequestSourceDecision, SourceID: 1,
		Actor: "reviewer", Body: authorDirectionTestText, RecordedAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR || !strings.Contains(msg.Prompt, authorDirectionTestText) {
		t.Fatalf("selectFixTask = %+v, want the review direction as a fix-pr", msg)
	}
}

// A healthy lane that already has the work is not handed it twice, and the
// row is not offered to a different contributor whose relay is idle.
func TestAuthorDirectionNotOfferedTwiceOrElsewhere(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText, At: time.Now().Add(-time.Hour),
	})

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("first ready = %+v, want the fix", msg)
	}
	if again := hub.selectFixTask(c); again != nil && again.Kind == taskKindFixPR {
		t.Fatalf("duplicate fix dispatched while it is in flight: %+v", again)
	}

	other := fixConn(hub, "someone-else", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(other); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("another contributor was offered the author's direction: %+v", msg)
	}
}

// A completion restarts the delivery interval: a fix that ran long and pushed
// nothing is not interrupted straight back into the same direction.
func TestAuthorDirectionCompletionHoldsTheNextDelivery(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText, At: time.Now().Add(-time.Hour),
	})
	if n := hub.requeueDirectedWork("clubanderson", hub.fixQueue()); n != 1 {
		t.Fatalf("requeueDirectedWork = %d, want 1", n)
	}
	// The relay finishes the task; the hub restarts the interval before the
	// next ready arrives.
	hub.holdAuthorDirection(key, time.Now())
	// RemoveFor reports a settled in-flight dispatch, not a queued removal:
	// assert the queue is empty instead of its return value.
	hub.fixQueue().RemoveFor("clubanderson", "org/r", 1, "test completion")
	if queued := hub.fixQueue().Queued("clubanderson"); len(queued) != 0 {
		t.Fatalf("the queued direction was not removed for the test: %+v", queued)
	}
	if n := hub.requeueDirectedWork("clubanderson", hub.fixQueue()); n != 0 {
		t.Fatalf("requeueDirectedWork right after completion = %d, want 0", n)
	}
}

// A spent budget leaves the row to the human path: the relay is not handed
// the same direction forever.
func TestAuthorDirectionBudgetIsBounded(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText, At: time.Now().Add(-time.Hour),
		Count: authorDirectionMaxClaims, ClaimedAt: time.Now().Add(-authorDirectionClaimInterval),
	})

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("dispatched past the direction budget: %+v", msg)
	}
}

// A direction older than the TTL is stale: the row stays at needs-decision
// for a person instead of resurfacing after a long outage.
func TestAuthorDirectionExpires(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText,
		At: time.Now().Add(-authorDirectionClaimTTL - time.Minute),
	})

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("dispatched an expired direction: %+v", msg)
	}
}

// An approval is not an instruction to push; it releases the head for a
// merger.
func TestAuthorDirectionIgnoresApproval(t *testing.T) {
	hub, store, requests := directionHub(t)
	parkAtNeedsDecision(t, store, "clubanderson")
	if err := requests.Record(review.HumanChangeRequest{
		Repo: "org/r", Number: 1, HeadSHA: authorDirectionTestHead,
		Source: review.HumanChangeRequestSourceDecision, SourceID: 1,
		Actor: "clubanderson", Kind: review.HumanChangeRequestKindApprove, RecordedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("an approval was dispatched as a fix: %+v", msg)
	}
}

// A queued direction whose row leaves 085 on the same head (a human merges,
// approves or re-decides it) is dropped at dispatch, not sent to the relay:
// the head-moved check alone cannot see it.
func TestAuthorDirectionDroppedWhenRowLeaves085(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText, At: time.Now().Add(-time.Hour),
	})
	if n := hub.requeueDirectedWork("clubanderson", hub.fixQueue()); n != 1 {
		t.Fatalf("requeueDirectedWork = %d, want 1", n)
	}
	// The row leaves 085 after the claim, on the same head.
	store.Observe(key, stagelabels.ReadyForHumanMerge, "human-merge-ready")

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("dispatched a direction whose row left 085: %+v", msg)
	}
	if queued := hub.fixQueue().Queued("clubanderson"); len(queued) != 0 {
		t.Fatalf("the queued direction was not dropped: %+v", queued)
	}
}

// A queued direction is dropped at dispatch when the direction itself is
// cleared and no review-store request covers the head: the row stays parked
// for a person instead of the relay acting on a settled instruction.
func TestAuthorDirectionDroppedWhenCleared(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText, At: time.Now().Add(-time.Hour),
	})
	if n := hub.requeueDirectedWork("clubanderson", hub.fixQueue()); n != 1 {
		t.Fatalf("requeueDirectedWork = %d, want 1", n)
	}
	// The direction is cleared after the claim; the review store holds
	// nothing for the head.
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{})

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("dispatched a cleared direction: %+v", msg)
	}
	if queued := hub.fixQueue().Queued("clubanderson"); len(queued) != 0 {
		t.Fatalf("the queued direction was not dropped: %+v", queued)
	}
}

// A direction replaced on the same head after the item was queued is
// delivered as the text the source holds at dispatch, not the copy the queue
// took at the ready that enqueued it.
func TestAuthorDirectionRefreshedWhenReplaced(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText, At: time.Now().Add(-time.Hour),
	})
	if n := hub.requeueDirectedWork("clubanderson", hub.fixQueue()); n != 1 {
		t.Fatalf("requeueDirectedWork = %d, want 1", n)
	}
	// A later decision replaces the direction on the same head.
	const replaced = "revert the retry helper instead and keep the lock protocol"
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: replaced, At: time.Now().Add(-30 * time.Minute),
	})

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("selectFixTask = %+v, want the replaced direction as a fix-pr", msg)
	}
	if !strings.Contains(msg.Prompt, replaced) {
		t.Errorf("prompt does not carry the direction as it reads at dispatch:\n%s", msg.Prompt)
	}
	if strings.Contains(msg.Prompt, authorDirectionTestText) {
		t.Errorf("prompt carries the replaced direction text:\n%s", msg.Prompt)
	}
}

// A direction that expired past its TTL while queued is dropped at dispatch,
// not handed to the relay after a long outage.
func TestAuthorDirectionDroppedWhenExpiredInQueue(t *testing.T) {
	hub, store, _ := directionHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText, At: time.Now().Add(-time.Hour),
	})
	if n := hub.requeueDirectedWork("clubanderson", hub.fixQueue()); n != 1 {
		t.Fatalf("requeueDirectedWork = %d, want 1", n)
	}
	// The direction ages past the TTL while the item sits queued.
	store.SetAuthorDirection(key, stagelabels.AuthorDirection{
		Head: authorDirectionTestHead, Text: authorDirectionTestText,
		At: time.Now().Add(-authorDirectionClaimTTL - time.Minute),
	})

	c := fixConn(hub, "clubanderson", fixCaps(capFixPRInterrupt), time.Now())
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("dispatched an expired direction: %+v", msg)
	}
	if queued := hub.fixQueue().Queued("clubanderson"); len(queued) != 0 {
		t.Fatalf("the queued direction was not dropped: %+v", queued)
	}
}

// The delegated decision keeps the direction for a person's PR on the stage
// record, which is what makes it claimable above.
func TestRecordAuthorDirectionOnStageRecord(t *testing.T) {
	_, srv, store := reworkHub(t)
	key := parkAtNeedsDecision(t, store, "clubanderson")
	srv.stageStore = store

	if !srv.recordAuthorDirection("org/r", 1, authorDirectionTestHead, authorDirectionTestText, "clubanderson") {
		t.Fatal("recordAuthorDirection refused a recorded row")
	}
	rec, _ := store.Get(key)
	if rec.AuthorDirection.Head != authorDirectionTestHead || rec.AuthorDirection.Text != authorDirectionTestText ||
		rec.AuthorDirection.Actor != "clubanderson" || rec.AuthorDirection.Count != 0 {
		t.Fatalf("stage direction = %+v", rec.AuthorDirection)
	}
	if srv.recordAuthorDirection("org/r", 2, "", authorDirectionTestText, "clubanderson") {
		t.Fatal("recordAuthorDirection accepted an empty head")
	}
}
