package automerge

import (
	"fmt"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#26258, measured case: one repository on a base under the
// current-base rule held one pull request in the single refresh slot —
// approved, its head changed after it took the slot, CI running — while 18
// pull requests read base-refresh:queued-behind#N, 15 of them approved, the
// oldest having waited 216 minutes. The front-yield rule releases such an
// owner at once, so the next evaluation selects an approved waiter, no
// waiter that is not the front gets a new head, and the yielded member
// keeps its place in the waiting order.
func TestBasePreparationOwnerHeadChangeYieldsToApprovedWaiter(t *testing.T) {
	api, srv := newPreparationAPI(t)
	// The measured shape: the owner #1 plus waiters #2..#19.
	for n := 4; n <= 19; n++ {
		head := fmt.Sprintf("head%d", n)
		api.prs[n] = preparationPR(n, "main", head)
		api.behind[head] = 1
		api.files[n] = []*gh.CommitFile{{Filename: gh.Ptr(fmt.Sprintf("file%d.go", n))}}
	}
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	c.reviewGate = &ReviewGate{
		RequireApproval: func() bool { return true },
		Verdict: func(_ string, n int, _ string) ReviewGateVerdict {
			// The owner is approved; so are 15 of the 18 waiters.
			approved := n == 1 || (n >= 2 && n <= 16)
			return ReviewGateVerdict{Loaded: true, Found: true, Approved: approved}
		},
	}
	// #1 takes the single refresh slot.
	if ev, _, _, err := preparationGate(c, 1, "main", "head1"); err != nil || !ev.BranchUpdated {
		t.Fatalf("owner refresh: %+v %v", ev, err)
	}
	// 18 pull requests queue behind the owner.
	for n := 2; n <= 19; n++ {
		if _, reason, stop, err := preparationGate(c, n, "main", fmt.Sprintf("head%d", n)); err != nil || !stop || reason != preparationQueued(1) {
			t.Fatalf("waiter %d queued: reason=%q stop=%v err=%v", n, reason, stop, err)
		}
	}
	// The owner's head changes after it took the slot (a push, not the
	// hive's refresh) and CI on the new head is running.
	api.prs[1].Head.SHA = gh.Ptr("pushed1")
	api.pending["pushed1"] = true
	// The next evaluation selects an approved waiter...
	if ev, _, _, err := preparationGate(c, 2, "main", "head2"); err != nil || !ev.BranchUpdated {
		t.Fatalf("the approved waiter did not take the refresh slot: %+v %v", ev, err)
	}
	// ...and no waiter that is not the front gets a new head.
	for n := 3; n <= 19; n++ {
		if _, reason, stop, err := preparationGate(c, n, "main", fmt.Sprintf("head%d", n)); err != nil || !stop || reason != preparationQueued(2) {
			t.Fatalf("waiter %d after the yield: reason=%q stop=%v err=%v", n, reason, stop, err)
		}
	}
	if api.updates[1] != 1 || api.updates[2] != 1 {
		t.Fatalf("refresh stampede: %v", api.updates)
	}
	for n := 3; n <= 19; n++ {
		if api.updates[n] != 0 {
			t.Fatalf("waiter %d got a new head: %v", n, api.updates)
		}
	}
	// The yielding member keeps its place at the front of the waiting order,
	// flagged so it blocks nobody while its head is not ready.
	st, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || len(st.Waiters) == 0 || st.Waiters[0].Number != 1 || st.Waiters[0].Head != "pushed1" || !st.Waiters[0].YieldedNotReady {
		t.Fatalf("yielded owner lost its place: %+v %v", st, err)
	}
	// Once its head is ready it takes its turn again: it still waits behind
	// the front that took the slot, at its kept place.
	api.pending["pushed1"] = false
	if _, reason, stop, err := preparationGate(c, 1, "main", "pushed1"); err != nil || !stop || reason != preparationQueued(2) {
		t.Fatalf("the yielded owner lost its waiting place: reason=%q stop=%v err=%v", reason, stop, err)
	}
	st, err = c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || len(st.Waiters) == 0 || st.Waiters[0].Number != 1 {
		t.Fatalf("the yielded owner must stay first in line: %+v %v", st, err)
	}
}

// An owner whose changed head is the hive's own recorded bot refresh keeps
// the slot (that refresh is the work the slot exists to finish), and one
// that is ready on its changed head keeps it too (its refresh is
// productive): only a changed head that is known not ready yields. The
// waiter shares the owner's file, so nothing but the yield itself can ever
// hand it the slot.
func TestBasePreparationOwnerKeepsSlotForOwnRefreshOrReadyHead(t *testing.T) {
	for _, tc := range []struct {
		name      string
		newHead   string
		pending   bool
		wantYield bool
	}{
		{name: "the hive's own recorded refresh keeps the slot", newHead: "refreshed1", pending: true},
		{name: "a ready changed head keeps the slot", newHead: "pushed1"},
		{name: "a not-ready changed head yields", newHead: "pushed1", pending: true, wantYield: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, srv := newPreparationAPI(t)
			c := preparationEngine(srv.URL, NewBasePreparationStore(""))
			// The waiter overlaps the owner's file, so it can only take the
			// slot through the yield, never through preparationMayPass.
			api.files[2] = []*gh.CommitFile{{Filename: gh.Ptr("file1.go")}}
			if ev, _, _, err := preparationGate(c, 1, "main", "head1"); err != nil || !ev.BranchUpdated {
				t.Fatalf("owner refresh: %+v %v", ev, err)
			}
			api.prs[1].Head.SHA = gh.Ptr(tc.newHead)
			if tc.pending {
				api.pending[tc.newHead] = true
			}
			ev, _, err := preparationGate(c, 2, "main", "head2")
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantYield {
				if !ev.BranchUpdated {
					t.Fatalf("a not-ready changed head held the refresh slot")
				}
				return
			}
			if ev.BranchUpdated {
				t.Fatalf("the owner lost its slot although it keeps it")
			}
		})
	}
}
