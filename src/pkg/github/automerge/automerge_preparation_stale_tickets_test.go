package automerge

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func staleTicketFixture(t *testing.T) (*preparationAPI, *Engine, func(time.Duration)) {
	t.Helper()
	api, srv := newPreparationAPI(t)
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	c.stageStore = stagelabels.NewStore("", nil)
	c.preparationOwnerTurns = &preparationOwnerTurns{}
	now := time.Date(2026, 12, 24, 1, 8, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return api, c, func(d time.Duration) { now = now.Add(d) }
}

func lineOf(t *testing.T, c *Engine) (front int, waiting []int) {
	t.Helper()
	st, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range st.Waiters {
		waiting = append(waiting, w.Number)
	}
	return st.Owner.Number, waiting
}

// Pull requests merged by something other than the lanes leave the line on the
// next full pass, while the front keeps its slot; an open one keeps its place.
func TestSettleRemovesTicketsOfPullRequestsThatAreNoLongerOpen(t *testing.T) {
	api, c, _ := staleTicketFixture(t)
	reads := map[int]int{}
	api.onGet = func(_ *preparationAPI, n int) { reads[n]++ }
	closed := preparationPR(4, "main", "head4")
	closed.State, closed.Merged = gh.Ptr("closed"), gh.Ptr(true)
	api.prs[4] = closed
	api.prs[5] = preparationPR(5, "release", "head5")
	ticket := func(n int) preparationCandidate {
		return preparationCandidate{Number: n, Head: fmt.Sprintf("head%d", n), Lane: stageLaneTrusted, Since: c.now()}
	}
	setPreparationState(t, c, basePreparation{Owner: ticket(1), Waiting: []preparationCandidate{ticket(4), ticket(2), ticket(5), ticket(6), ticket(3)},
		Attempts: map[int]preparationAttempt{4: {Head: "head4"}}})
	// #3 is open but missing from the list: the read says so and it stays.
	c.settlePreparationTickets(context.Background(), "acme", "widget", []*gh.PullRequest{api.prs[1], api.prs[2]})
	if front, waiting := lineOf(t, c); front != 1 || !slices.Equal(waiting, []int{2, 3}) {
		t.Fatalf("front #%d, waiting %v; want #1 and [2 3]", front, waiting)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if reads[2] != 0 || reads[4] != 1 {
		t.Fatalf("reads = %v, want one for the merged ticket and none for a listed waiter", reads)
	}
}

// A front past its window does not keep the slot until somebody asks for it,
// and an expired waiting ticket goes with it. Nobody waiting: nothing moves.
func TestSettleReleasesAnExpiredFrontOthersWaitFor(t *testing.T) {
	for _, others := range []bool{true, false} {
		api, c, pass := staleTicketFixture(t)
		st := basePreparation{Owner: preparationCandidate{Number: 1, Head: "head1", Lane: stageLaneTrusted, Since: c.now()}}
		if others {
			st.Waiting = []preparationCandidate{{Number: 2, Head: "head2", Lane: stageLaneTrusted, Since: c.now()}}
		}
		pass(c.preparationWindow())
		if others {
			st.Waiting = append(st.Waiting, preparationCandidate{Number: 3, Head: "head3", Lane: stageLaneTrusted, Since: c.now()})
		}
		setPreparationState(t, c, st)
		c.settlePreparationTickets(context.Background(), "acme", "widget", []*gh.PullRequest{api.prs[1], api.prs[2], api.prs[3]})
		front, waiting := lineOf(t, c)
		if others && (front != 0 || !slices.Equal(waiting, []int{3})) {
			t.Fatalf("front #%d, waiting %v; want a free slot and [3]", front, waiting)
		}
		if !others && front != 1 {
			t.Fatalf("front #%d; want #1 left alone with nobody waiting", front)
		}
	}
}

// A pull request whose own ticket lapsed while it waited takes the slot when it
// is free and its turn; it used to be dropped at that moment.
func TestLapsedTicketIsRenewedWhenItsPullRequestAsks(t *testing.T) {
	_, c, pass := staleTicketFixture(t)
	setPreparationState(t, c, basePreparation{Waiting: []preparationCandidate{{Number: 2, Head: "head2", Lane: stageLaneSelf, Since: c.now()}}})
	pass(4 * time.Hour)
	if ev, reason, _, err := preparationGate(c, 2, "main", "head2"); err != nil || !ev.BranchUpdated {
		t.Fatalf("lapsed ticket: %+v %q %v, want the refresh", ev, reason, err)
	}
	if front, _ := lineOf(t, c); front != 2 {
		t.Fatalf("front #%d, want #2", front)
	}
}

// The hive's own pull request that waits for the slot itself gets a turn from
// another lane once nobody holds the slot, and not before.
func TestSlotWaiterIsStrandedOnlyWhenTheSlotIsFree(t *testing.T) {
	api, c, _ := staleTicketFixture(t)
	c.requeueTurnsPerPass = func() int { return 2 }
	c.stageStore.ObserveHead(stageKey("acme", "widget", 2), "head2", stagelabels.ReviewPending, basePreparationSlotsInUse)
	c.stageStore.ObserveHead(stageKey("acme", "widget", 3), "head3", stagelabels.ReviewPending, basePreparationGitHubCurrent)
	turn := func() []int {
		targets := SweepTargets{}
		c.addStrandedQueueTurns(targets, "acme", "widget", []*gh.PullRequest{api.prs[1], api.prs[2], api.prs[3]})
		return targets.Numbers("acme/widget")
	}
	setPreparationState(t, c, basePreparation{Owner: preparationCandidate{Number: 1, Head: "head1", Since: c.now()}})
	if got := turn(); len(got) != 0 {
		t.Fatalf("turns = %v while #1 holds the slot", got)
	}
	setPreparationState(t, c, basePreparation{})
	if got := turn(); !slices.Equal(got, []int{2, 3}) {
		t.Fatalf("turns = %v, want #2 and #3", got)
	}
}
