package automerge

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// A push to a PR whose App entry is in the queue (its merge group may be
// running) leaves GitHub's entry pinned to the old head: the entry must be
// withdrawn, never reported as the new head queued, so the older head cannot
// land in place of the newer commits (hivecommons/hive#22574).
func TestNativeQueueOwnEntryForOlderHeadIsWithdrawn(t *testing.T) {
	c, f, pr, claim := nativeQueueEngine()
	if reason, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || !strings.Contains(reason, "queued") {
		t.Fatalf("enqueue: reason=%q err=%v", reason, err)
	}
	f.state.MergeQueueEntry.State = "MERGEABLE"
	// The contributor pushes; GitHub keeps the entry for sha7.
	f.state.HeadRefOid = "sha8"
	claim.Inputs = mergeClaimInputs("squash", "", "sha8", stageLaneSelf)
	reason, err := c.tryNativeQueue(context.Background(), pr, claim)
	if err != nil || reason != nativeQueueReasonOwnEntryHeadMoved {
		t.Fatalf("reason=%q err=%v, want %q", reason, err, nativeQueueReasonOwnEntryHeadMoved)
	}
	if f.dequeues != 1 || f.state.IsInMergeQueue {
		t.Fatalf("dequeues=%d in_queue=%v, the older head's entry must be withdrawn", f.dequeues, f.state.IsInMergeQueue)
	}
	// The next pass queues the new head.
	reason, err = c.tryNativeQueue(context.Background(), pr, claim)
	if err != nil || !strings.Contains(reason, "queued") || f.enqueues != 2 || f.expectedHead != "sha8" {
		t.Fatalf("requeue: reason=%q err=%v enqueues=%d head=%q", reason, err, f.enqueues, f.expectedHead)
	}
}

// The new head often fails a lane gate at first (its checks are pending),
// a reason that otherwise keeps the App's entry: the entry for the older
// head is withdrawn anyway, whichever lane saw the PR.
func TestNativeQueueGateWithdrawsOwnEntryForOlderHead(t *testing.T) {
	for _, lane := range []string{stageLaneSelf, stageLaneContributor, nativeQueueLaneQueued} {
		t.Run(lane, func(t *testing.T) {
			c, f, pr, claim := nativeQueueEngine()
			if _, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || f.enqueues != 1 {
				t.Fatalf("enqueue: err=%v enqueues=%d", err, f.enqueues)
			}
			f.state.HeadRefOid = "sha8"
			pr.Head = &gh.PullRequestBranch{SHA: gh.Ptr("sha8")}
			c.reconcileNativeQueueGate(context.Background(), lane, "acme", "widget", pr, "check-pending")
			if f.dequeues != 1 {
				t.Fatalf("dequeues=%d, the entry for the older head must be withdrawn", f.dequeues)
			}
		})
	}
}

// A PR listed before the hive queued its current head reads an older head
// than the entry's: that entry is current and stays.
func TestNativeQueueGateKeepsOwnEntryForStaleListing(t *testing.T) {
	c, f, pr, claim := nativeQueueEngine()
	f.state.HeadRefOid = "sha8"
	claim.Inputs = mergeClaimInputs("squash", "", "sha8", stageLaneSelf)
	if _, err := c.tryNativeQueue(context.Background(), pr, claim); err != nil || f.enqueues != 1 {
		t.Fatalf("enqueue: err=%v enqueues=%d", err, f.enqueues)
	}
	pr.Head = &gh.PullRequestBranch{SHA: gh.Ptr("sha7")}
	c.reconcileNativeQueueGate(context.Background(), stageLaneSelf, "acme", "widget", pr, "check-pending")
	if f.dequeues != 0 {
		t.Fatalf("dequeues=%d, the entry for the live head must stay", f.dequeues)
	}
}
