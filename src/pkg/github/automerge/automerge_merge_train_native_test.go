package automerge

import (
	"context"
	"strconv"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#26268: on a native-queue base the train's seated members
// enter GitHub's merge queue in the train's order, each once every member
// ahead of it is in the queue on the hive's own entry, instead of one PR at
// a time behind a front that has to merge first.

const nativeTrainQueued = nativeQueueReason + ": queued (position 1, AWAITING_CHECKS)"

// nativeTrainFixture is an engine whose queue transport reports a native
// queue on main, and a three-member train 10 (front), 11, 12 on main.
func nativeTrainFixture(t *testing.T, queueEnabled bool) (*Engine, *mergeTrainPlan) {
	t.Helper()
	c := newAutoMergeSweepClient("http://unused.invalid")
	enableNativeQueue(c)
	c.transport = &nativeQueueFake{Transport: c.transport, state: hgithub.NativeMergeQueueState{ID: "PR_11", IsMergeQueueEnabled: queueEnabled}}
	seated := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var members []mergeTrainMember
	for i, n := range []int{10, 11, 12} {
		members = append(members, mergeTrainMember{
			Number: n, Base: "main", Head: "b", HeadSHA: nativeTrainSHA(n), Files: []string{"shared.go"},
			MergeableState: "blocked", Readiness: mergeTrainReadinessReady,
			SeatedSince: seated.Add(time.Duration(i) * time.Minute),
		})
	}
	groups := groupMergeTrains(members)
	if len(groups) != 1 || groups[0].Front() != 10 || groups[0].Position(12) != 3 {
		t.Fatalf("train = %+v, want 10, 11, 12 on main", groups)
	}
	plan := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "acme/widget", owner: "acme", repo: "widget", groups: groups, byNumber: map[int]*mergeTrainGroup{}}
	for _, n := range groups[0].Order {
		plan.byNumber[n] = &plan.groups[0]
	}
	return c, plan
}

func nativeTrainSHA(n int) string { return "sha" + strconv.Itoa(n) }

func nativeTrainPR(n int, state string) *gh.PullRequest {
	return &gh.PullRequest{
		Number: gh.Ptr(n), NodeID: gh.Ptr("PR_" + string(rune('a'+n))), MergeableState: gh.Ptr(state),
		Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")}, Head: &gh.PullRequestBranch{Ref: gh.Ptr("b"), SHA: gh.Ptr(nativeTrainSHA(n))},
	}
}

func TestMergeTrainNativeQueueAdmitsInTrainOrder(t *testing.T) {
	c, plan := nativeTrainFixture(t, true)
	ctx := context.Background()

	// Nobody queued yet: every sibling waits behind the front, as before.
	c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 10, nativeTrainSHA(10), "")
	for _, n := range []int{11, 12} {
		if !c.mergeTrainParksSibling(ctx, plan, nativeTrainPR(n, "blocked")) {
			t.Fatalf("#%d left the train while the front was not queued", n)
		}
	}

	// The front is on the hive's queue entry: the next member goes in,
	// the one behind it still waits for its turn.
	c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 10, nativeTrainSHA(10), nativeTrainQueued)
	if c.mergeTrainParksSibling(ctx, plan, nativeTrainPR(11, "blocked")) {
		t.Fatal("#11 parked although #10 ahead of it is queued")
	}
	if !c.mergeTrainParksSibling(ctx, plan, nativeTrainPR(12, "blocked")) {
		t.Fatal("#12 admitted before #11 ahead of it is queued")
	}

	// Both ahead of #12 are queued: it follows.
	c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 11, nativeTrainSHA(11), nativeQueueReason+": queued (position 2, QUEUED)")
	if c.mergeTrainParksSibling(ctx, plan, nativeTrainPR(12, "blocked")) {
		t.Fatal("#12 parked although #10 and #11 are queued")
	}

	// The front is never a sibling, so it never asks.
	if c.mergeTrainParksSibling(ctx, plan, nativeTrainPR(10, "blocked")) {
		t.Fatal("the front was parked")
	}
}

func TestMergeTrainNativeQueueKeepsSiblingParked(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		// frontQueued records the front on the hive's queue entry at its
		// current head before setup runs.
		frontQueued bool
		setup       func(c *Engine)
		queue       bool
		state       string
	}{
		{name: "base has no merge queue", frontQueued: true, queue: false, state: "blocked"},
		{name: "native queue not opted in", frontQueued: true, queue: true, state: "blocked", setup: func(c *Engine) { c.nativeMergeQueuePolicy = nil }},
		{name: "base not in the base allow-list", frontQueued: true, queue: true, state: "blocked", setup: func(c *Engine) {
			enableNativeQueue(c, NativeMergeQueuePolicy{Enabled: true, Bases: map[string]bool{"acme/widget#release": true}})
		}},
		{name: "sibling conflicts", frontQueued: true, queue: true, state: "dirty"},
		{name: "front queued at an older head", queue: true, state: "blocked", setup: func(c *Engine) {
			c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 10, "old", nativeTrainQueued)
		}},
		{name: "front enqueue refused", queue: true, state: "blocked", setup: func(c *Engine) {
			c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 10, nativeTrainSHA(10), nativeQueueReasonEnqueue)
		}},
		{name: "front queued on another lane", queue: true, state: "blocked", setup: func(c *Engine) {
			c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 10, nativeTrainSHA(10), nativeTrainQueued)
		}},
		{name: "observe-only pass", queue: true, state: "blocked", setup: func(c *Engine) {
			c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 10, nativeTrainSHA(10), nativeTrainQueued)
			c.observeOnly = true
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, plan := nativeTrainFixture(t, tc.queue)
			if tc.frontQueued {
				c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 10, nativeTrainSHA(10), nativeTrainQueued)
			}
			if tc.setup != nil {
				tc.setup(c)
			}
			if !c.mergeTrainParksSibling(ctx, plan, nativeTrainPR(11, tc.state)) {
				t.Fatal("#11 left the train")
			}
		})
	}
}

func TestMergeTrainNativeQueuedReason(t *testing.T) {
	for reason, want := range map[string]bool{
		nativeQueueReason: true,
		nativeTrainQueued: true,
		nativeQueueReasonAlreadyQueued + " (position 1, QUEUED)": false,
		nativeQueueReasonEnqueue:                                 false,
		nativeQueueReasonRead:                                    false,
		nativeQueueReasonRejected:                                false,
		"":                                                       false,
	} {
		if got := mergeTrainNativeQueued(reason); got != want {
			t.Errorf("mergeTrainNativeQueued(%q) = %v, want %v", reason, got, want)
		}
	}
}
