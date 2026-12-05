package automerge

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// projectbluefin/chairlift#963, 2026-12-04 (hivecommons/hive#21529): a
// maintainer queued a hand-merge PR, the merge group failed and the merge
// queue removed it. Hours later the author was promoted into the hive's
// lane, and the hive queued the same head on the same base and bought the
// same failure: the rejection happened under a person's entry, so it was
// never recorded. The removal names the head the entry held; a merge
// queue's removal of this head counts as a rejection whoever queued it.
func TestNativeQueuePersonEnqueuedHeadRejectedIsNotRequeuedAfterPromotion(t *testing.T) {
	for _, tc := range []struct {
		name, login, typename, removedHead string
		staleOwnHead                       string
		wantRejected                       bool
	}{
		{name: "merge queue rejected the person's entry for this head", login: mergeQueueBotLogin, typename: "Bot", removedHead: "sha7", wantRejected: true},
		{name: "an own-entry mark for an older head is left over", login: mergeQueueBotLogin, typename: "Bot", removedHead: "sha7", staleOwnHead: "sha6", wantRejected: true},
		{name: "merge queue rejected an older head", login: mergeQueueBotLogin, typename: "Bot", removedHead: "sha6"},
		{name: "the removal names no head", login: mergeQueueBotLogin, typename: "Bot"},
		{name: "a person dequeued their own entry", login: "maintainer", typename: "User", removedHead: "sha7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f, pr, claim := nativeQueueEngine()
			pr.Head = &gh.PullRequestBranch{SHA: gh.Ptr("sha7")}
			enableNativeQueue(c, NativeMergeQueuePolicy{Enabled: true, SkipCurrentBaseGate: true})
			if tc.staleOwnHead != "" {
				c.noteNativeQueueOwnEntry(claim.Repo, 7, tc.staleOwnHead, "")
			}
			// A person queued the head while the PR was still theirs to
			// merge; no hive lane looked at it.
			f.state.IsInMergeQueue = true
			f.state.MergeQueueEntry = queueEntry("maintainer")
			removeFromQueue(f, "removal1", tc.login, tc.typename)
			f.state.TimelineItems.Nodes[0].BeforeCommit.Oid = tc.removedHead

			// The author is promoted: the trusted lane evaluates the head.
			claim.Inputs = mergeClaimInputs("squash", "", "sha7", stageLaneTrusted)
			reason, err := c.tryNativeQueue(context.Background(), pr, claim)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantRejected {
				if !strings.HasPrefix(reason, nativeQueueReason) || f.enqueues != 1 {
					t.Fatalf("reason=%q enqueues=%d, want the head queued", reason, f.enqueues)
				}
				return
			}
			if reason != nativeQueueReasonRejected || f.enqueues != 0 {
				t.Fatalf("reason=%q enqueues=%d, want %q and no enqueue of the head the queue already rejected", reason, f.enqueues, nativeQueueReasonRejected)
			}
			if !c.knownNativeQueueRejection(claim.Repo, 7, "sha7") {
				t.Fatal("the rejection must be remembered for sha7")
			}
			// The rejection keeps the current-base gate on, so a behind head
			// is updated instead of queued again (hivecommons/hive#19104).
			if c.nativeQueueSkipsCurrentBase(context.Background(), claim.Repo, pr) {
				t.Fatal("a rejected head must not skip the current-base gate")
			}
			if reason, _ := c.tryNativeQueue(context.Background(), pr, claim); reason != nativeQueueReasonRejected || f.enqueues != 0 {
				t.Fatalf("second pass: reason=%q enqueues=%d, want the rejection held", reason, f.enqueues)
			}
		})
	}
}
