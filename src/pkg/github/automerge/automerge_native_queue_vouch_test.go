package automerge

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#22294: a contributor-lane PR carrying lgtm that the
// contributor lane enqueued must stay queued when the lgtm queued lane
// sweeps it with no Hive queue approval. The queued lane used to withdraw
// the entry (no-hive-queue-approval) and the contributor lane enqueued it
// again on its next pass, so the merge group never finished.
func TestQueuedLaneKeepsContributorLaneQueueEntry(t *testing.T) {
	fx := validContributorFixture()
	fx.nodeID = "PR_7"
	fx.labels = []string{hgithub.AutoMergeQueuedLabel}
	api := newContributorLaneAPI(t, &fx)
	defer api.Close()
	policy := defaultContributorLanePolicy()
	clock := &contributorLaneClock{at: time.Date(2026, 10, 15, 13, 0, 0, 0, time.UTC)}
	vouches := &nativeQueueVouches{}

	contributor := newContributorLaneEngine(api.URL, policy, clock, Options{ContributorSoak: soakedTracker(clock)})
	queue := &nativeQueueFake{Transport: contributor.transport, state: hgithub.NativeMergeQueueState{ID: "PR_7", HeadRefOid: "sha7", IsMergeQueueEnabled: true}}
	contributor.transport = queue
	contributor.nativeQueueVouches = vouches
	enableNativeQueue(contributor)
	result, err := contributor.SweepContributorLaneAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil || queue.enqueues != 1 || !queue.state.IsInMergeQueue || fx.merges != 0 {
		t.Fatalf("contributor lane: result=%+v error=%v enqueues=%d queued=%v merges=%d", result, err, queue.enqueues, queue.state.IsInMergeQueue, fx.merges)
	}

	// cmd/hive builds a fresh engine for each lane.
	queued := newContributorLaneEngine(api.URL, policy, clock, Options{})
	queued.transport = queue
	queued.nativeQueueVouches = vouches
	enableNativeQueue(queued)
	_, reason, err := queued.trySweepQueuedPR(context.Background(), "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel)
	if err != nil || reason != autoMergeReasonNoHiveQueueApproval {
		t.Fatalf("queued lane: reason=%q error=%v, want %q", reason, err, autoMergeReasonNoHiveQueueApproval)
	}
	if queue.dequeues != 0 || !queue.state.IsInMergeQueue {
		t.Fatalf("queued lane withdrew the contributor lane's entry: dequeues=%d queued=%v", queue.dequeues, queue.state.IsInMergeQueue)
	}
}

// The queued lane still withdraws an entry no other lane currently vouches
// for, and every lane still withdraws a vouched entry once the PR itself
// loses eligibility.
func TestQueuedLaneWithdrawsEntriesNoOtherLaneVouchesFor(t *testing.T) {
	queuedOK := nativeQueueReason + ": queued (position 2, AWAITING_CHECKS)"
	type outcome struct {
		lane, head, reason string
		after              time.Duration
		snapshot           bool // a forge-state snapshot PR: no node ID
	}
	for _, tc := range []struct {
		name   string
		before []outcome
		reason string
		want   int
	}{
		{name: "no lane vouches", reason: autoMergeReasonNoHiveQueueApproval, want: 1},
		{name: "contributor lane vouches", before: []outcome{{lane: stageLaneContributor, head: "sha7", reason: queuedOK}}, reason: autoMergeReasonNoHiveQueueApproval},
		{name: "contributor lane vouches from a forge-state snapshot", before: []outcome{{lane: stageLaneContributor, head: "sha7", reason: queuedOK, snapshot: true}}, reason: autoMergeReasonNoHiveQueueApproval},
		{name: "trusted-author lane vouches", before: []outcome{{lane: stageLaneTrusted, head: "sha7", reason: nativeQueueReason}}, reason: "queue-approval-head-changed"},
		{name: "vouch for another head", before: []outcome{{lane: stageLaneContributor, head: "sha6", reason: queuedOK}}, reason: autoMergeReasonNoHiveQueueApproval, want: 1},
		{name: "vouching lane sees pending checks later", before: []outcome{{lane: stageLaneContributor, head: "sha7", reason: queuedOK}, {lane: stageLaneContributor, head: "sha7", reason: "check-pending"}}, reason: autoMergeReasonNoHiveQueueApproval},
		{name: "vouching lane fails a read later", before: []outcome{{lane: stageLaneContributor, head: "sha7", reason: queuedOK}, {lane: stageLaneContributor, head: "sha7", reason: "fetch-pr"}}, reason: autoMergeReasonNoHiveQueueApproval},
		{name: "transient outcome does not outlive the TTL", before: []outcome{{lane: stageLaneContributor, head: "sha7", reason: queuedOK, after: nativeQueueVouchTTL / 2}, {lane: stageLaneContributor, head: "sha7", reason: "fetch-pr", after: nativeQueueVouchTTL / 2}}, reason: autoMergeReasonNoHiveQueueApproval, want: 1},
		{name: "vouch expired", before: []outcome{{lane: stageLaneContributor, head: "sha7", reason: queuedOK, after: nativeQueueVouchTTL}}, reason: autoMergeReasonNoHiveQueueApproval, want: 1},
		{name: "queued lane's own vouch", before: []outcome{{lane: nativeQueueLaneQueued, head: "sha7", reason: queuedOK}}, reason: autoMergeReasonNoHiveQueueApproval, want: 1},
		{name: "hold withdraws a vouched entry", before: []outcome{{lane: stageLaneContributor, head: "sha7", reason: queuedOK}}, reason: "held", want: 1},
		{name: "change request withdraws a vouched entry", before: []outcome{{lane: stageLaneContributor, head: "sha7", reason: queuedOK}}, reason: "changes-requested", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f, pr, _ := nativeQueueEngine()
			now := time.Date(2026, 12, 8, 10, 28, 0, 0, time.UTC)
			c.now = func() time.Time { return now }
			c.nativeQueueVouches = &nativeQueueVouches{}
			f.state.IsInMergeQueue = true
			f.state.MergeQueueEntry = queueEntry(testHiveAppBotLogin)
			pr.User = &gh.User{Login: gh.Ptr(contributorLaneTestAuthor)}
			pr.Head = &gh.PullRequestBranch{SHA: gh.Ptr("sha7")}
			for _, o := range tc.before {
				seen := *pr
				seen.Head = &gh.PullRequestBranch{SHA: gh.Ptr(o.head)}
				if o.snapshot {
					seen.NodeID = nil
				}
				c.reconcileNativeQueueGate(context.Background(), o.lane, "acme", "widget", &seen, o.reason)
				now = now.Add(o.after)
			}
			if f.dequeues != 0 {
				t.Fatalf("a lane outcome withdrew the entry: dequeues=%d", f.dequeues)
			}
			c.reconcileNativeQueueGate(context.Background(), nativeQueueLaneQueued, "acme", "widget", pr, tc.reason)
			if f.dequeues != tc.want {
				t.Fatalf("dequeues=%d, want %d", f.dequeues, tc.want)
			}
		})
	}
}

// TestNativeQueueVouchDropsOnlyOnEligibilityLoss pins which later outcomes of
// the vouching lane end its vouch: an eligibility loss or an outcome with no
// head or reason does; a transient or no-op outcome does not.
func TestNativeQueueVouchDropsOnlyOnEligibilityLoss(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 28, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, head, reason string
		kept               bool
	}{
		{name: "hold", head: "sha7", reason: "held"},
		{name: "change request", head: "sha7", reason: "changes-requested"},
		{name: "no reason", head: "sha7"},
		{name: "no head", reason: "check-pending"},
		{name: "pending checks", head: "sha7", reason: "check-pending", kept: true},
		{name: "failed read", head: "sha7", reason: "fetch-pr", kept: true},
		{name: "merge guard", head: "sha7", reason: basePreparationPrefix + "merge-guard", kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &nativeQueueVouches{}
			v.note("acme/widget#7", stageLaneContributor, "sha7", nativeQueueReason, now)
			v.note("acme/widget#7", stageLaneContributor, tc.head, tc.reason, now)
			got := v.otherLane("acme/widget#7", nativeQueueLaneQueued, "sha7", now) != ""
			if got != tc.kept {
				t.Fatalf("vouch kept=%v, want %v", got, tc.kept)
			}
		})
	}
}
