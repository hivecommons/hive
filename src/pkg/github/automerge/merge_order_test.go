package automerge

import (
	"context"
	"slices"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#28277: the owner's order is a) in no merge train, b) an end
// user's item, c) age. The names below are made up.
const mergeOrderEndUser = "synthetic-end-user"

var mergeOrderDay = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// mergeOrderFixture: #1 to #4 share a file, #5 to #8 share none, #9 is a
// starred train member. The higher the number, the older the pull request, so
// neither numbers nor listing order can give the right answer by accident.
//
//	#2, #6 close an issue an end user opened; #7 was opened by one.
//	#8 closes an issue older than every pull request.
func mergeOrderFixture(t *testing.T) (*Engine, []*gh.PullRequest, map[int][]string) {
	t.Helper()
	hgithub.SetEndUserResolver(func(login string) bool { return login == mergeOrderEndUser })
	t.Cleanup(func() { hgithub.SetEndUserResolver(nil) })
	c := New(nil, Options{PriorityItems: func() *hgithub.PriorityItemClassifier {
		endUser := []string{hgithub.PriorityReasonEndUser}
		return mergeTrainPriorityTestItems("acme/widget#9")().
			WithInherited(map[string][]string{"acme/widget#2": endUser, "widget#6": endUser}).
			WithIssueOpened(map[string]time.Time{"acme/widget#8": mergeOrderDay.AddDate(-1, 0, 0)})
	}})
	files := map[int][]string{}
	var prs []*gh.PullRequest
	for n := 1; n <= 9; n++ {
		pr := &gh.PullRequest{Number: gh.Ptr(n), State: gh.Ptr("open"), User: &gh.User{Login: gh.Ptr("dev")},
			CreatedAt: &gh.Timestamp{Time: mergeOrderDay.Add(-time.Duration(n) * time.Hour)}}
		files[n] = []string{"shared.go"}
		if n >= 5 && n <= 8 {
			files[n] = []string{string(rune('a'+n)) + ".go"}
		}
		if n == 7 {
			pr.User.Login = gh.Ptr(mergeOrderEndUser)
		}
		prs = append(prs, pr)
	}
	return c, prs, files
}

// The starred one, then nobody's train: end users' oldest first, then the
// oldest issue, then age; then the train in the same order.
var mergeOrderWant = []int{9, 7, 6, 8, 5, 2, 4, 3, 1}

func TestOneMergeOrderIsUsedByEveryPick(t *testing.T) {
	c, prs, files := mergeOrderFixture(t)
	numbers := func(prs []*gh.PullRequest) (out []int) {
		for _, pr := range prs {
			out = append(out, pr.GetNumber())
		}
		return out
	}
	outside := func(n int) bool { return n >= 5 && n <= 8 }
	picks := map[string]func() []int{
		"refresh slots": func() []int {
			st := &basePreparation{}
			for _, pr := range prs {
				o := c.mergeOrderOf("acme", "widget", pr)
				st.Waiting = append(st.Waiting, preparationCandidate{Number: o.Number, Created: o.Opened, Priority: o.Class, EndUser: o.EndUser, Outside: outside(o.Number)})
			}
			c.preparationOrderWaiting(st, mergeOrderDay)
			var out []int
			for _, w := range st.Waiting {
				out = append(out, w.Number)
			}
			return out
		},
		"a train pull request's members": func() []int {
			var members []mergeTrainMember
			for _, pr := range prs {
				o := c.mergeOrderOf("acme", "widget", pr)
				members = append(members, mergeTrainMember{Number: o.Number, Base: "main", Files: files[o.Number], MergeableState: "clean",
					CreatedAt: o.Opened, Priority: o.Class, EndUser: o.EndUser, OutsideFirst: true, TrainPR: true, Readiness: mergeTrainReadinessReady})
			}
			var out []int
			for _, m := range c.trainPRBatch(&groupMergeTrains(members)[0], len(prs), nil) {
				out = append(out, m.PR)
			}
			return out
		},
		"a lane's pass": func() []int {
			plan := &mergeTrainPlan{byNumber: map[int]*mergeTrainGroup{}}
			for _, pr := range prs {
				if !outside(pr.GetNumber()) {
					plan.byNumber[pr.GetNumber()] = &mergeTrainGroup{}
				}
			}
			return numbers(c.orderLanePass("acme", "widget", prs, plan))
		},
	}
	for name, pick := range picks {
		if got := pick(); !slices.Equal(got, mergeOrderWant) {
			t.Errorf("%s: %v, want %v", name, got, mergeOrderWant)
		}
	}

	// Inside a train nobody is outside: end user, then age.
	inTrain := []int{9, 2, 4, 3, 1}
	var members []mergeTrainMember
	var tickets []stackTicket
	for _, pr := range prs {
		o := c.mergeOrderOf("acme", "widget", pr)
		if outside(o.Number) {
			continue
		}
		members = append(members, mergeTrainMember{Number: o.Number, Base: "main", Files: files[o.Number], MergeableState: "clean",
			CreatedAt: o.Opened, Priority: o.Class, EndUser: o.EndUser, OutsideFirst: true, Readiness: mergeTrainReadinessReady,
			SeatedSince: mergeOrderDay.Add(time.Duration(o.Number) * time.Minute)})
		tk := stackTicket{Created: o.Opened, Priority: o.Class, EndUser: o.EndUser}
		tk.Number = o.Number
		tickets = append(tickets, tk)
	}
	if got := groupMergeTrains(members)[0].Order; !slices.Equal(got, inTrain) {
		t.Errorf("a train's order: %v, want %v", got, inTrain)
	}
	slices.SortFunc(tickets, stackTicketLess)
	for i, tk := range tickets {
		if tk.Number != inTrain[i] {
			t.Errorf("the stack's place %d is #%d, want #%d", i+1, tk.Number, inTrain[i])
		}
	}
}

func TestMergeOrderCompare(t *testing.T) {
	old, young := mergeOrderDay, mergeOrderDay.Add(time.Hour)
	for name, tc := range map[string]struct{ first, second mergeOrder }{
		"outside a train before an end user's train member": {mergeOrder{Number: 9, Outside: true, Opened: young}, mergeOrder{Number: 1, EndUser: true, Opened: old}},
		"an end user's before an older one":                 {mergeOrder{Number: 9, EndUser: true, Opened: young}, mergeOrder{Number: 1, Opened: old}},
		"older before one that was ready earlier":           {mergeOrder{Number: 9, Opened: old, Ready: young}, mergeOrder{Number: 1, Opened: young, Ready: old}},
		"ready longest breaks a tie":                        {mergeOrder{Number: 9, Opened: old, Ready: old}, mergeOrder{Number: 1, Opened: old, Ready: young}},
		"one with a ready time before one without":          {mergeOrder{Number: 9, Opened: old, Ready: old}, mergeOrder{Number: 1, Opened: old}},
		"a person's star before all three":                  {mergeOrder{Number: 9, Class: mergeTrainClassPriority, Opened: young}, mergeOrder{Number: 1, Outside: true, EndUser: true, Opened: old}},
	} {
		if tc.first.compare(tc.second) >= 0 || tc.second.compare(tc.first) <= 0 {
			t.Errorf("%s: not so", name)
		}
	}
}

// A slot left free goes to the first in the order: another ready pull request
// may pass an older one that is not being evaluated, never one the order puts
// first for being outside a train or an end user's.
func TestFreeSlotIsNotTakenPastAnEndUser(t *testing.T) {
	h := newDrainHarness(t, 4)
	h.c.priorityItems = func() *hgithub.PriorityItemClassifier {
		return mergeTrainPriorityTestItems()().WithInherited(map[string][]string{"acme/widget#4": {hgithub.PriorityReasonEndUser}})
	}
	h.gate(1)
	h.gate(2)
	h.gate(3)
	h.gate(4)
	h.refreshLands(1)
	h.merged(1)
	if ev, _, _ := h.gate(2); ev.BranchUpdated {
		t.Fatal("#2 took the slot ahead of the end user's #4")
	}
	if ev, reason, _ := h.gate(4); !ev.BranchUpdated {
		t.Fatalf("the end user's #4 did not take the free slot: %q", reason)
	}
}

// The pass guard reads the caller's turn before the selection loop runs:
// that loop deletes the caller's own ticket when its head turned
// conflicting after the gates passed it (the repair lane relaxes the
// conflict at its own gate; the loop's live read of a ticket a normal lane
// wrote does not), and the pass then waits behind the line instead of
// reading a ticket that is no longer there.
func TestPassGuardReadsTheCallersTurnBeforeTheLoopDeletesItsTicket(t *testing.T) {
	h := newDrainHarness(t, 3)
	key := preparationKey("acme", "widget", "main")
	// Tickets a normal lane call wrote: #1's with Repair=false, and #2's
	// behind it in the order (#2 opened later than #1).
	if err := h.c.preparationStore().change(key, func(st *basePreparation) error {
		st.Waiting = []preparationCandidate{
			{Number: 1, Head: "head1", Lane: stageLaneSelf, Repair: false, Since: h.now},
			{Number: 2, Head: "head2", Lane: stageLaneSelf, Repair: false, Since: h.now, Created: h.now.Add(-2 * time.Hour)},
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// #1's head went conflicting after its ticket was written.
	h.api.mu.Lock()
	h.api.prs[1].MergeableState = gh.Ptr("dirty")
	h.api.mu.Unlock()
	reason, err := h.c.admitBasePreparation(context.Background(), "acme", "widget", "main", 1, "head1", stageLaneTrusted, true)
	if err != nil {
		t.Fatalf("the repair lane's admission crashed instead of waiting: %v (reason %q)", err, reason)
	}
	if reason == "" {
		t.Fatal("the repair lane's conflicting #1 was admitted or left without a wait reason")
	}
	if err := h.c.preparationStore().change(key, func(st *basePreparation) error {
		if st.Owner.Number == 1 {
			t.Error("#1 took the slot with a head the live read calls conflicting")
		}
		if slices.ContainsFunc(st.Waiting, func(w preparationCandidate) bool { return w.Number == 1 }) {
			t.Error("#1's lapsed ticket is still in line")
		}
		if !slices.ContainsFunc(st.Waiting, func(w preparationCandidate) bool { return w.Number == 2 }) {
			t.Error("#2's ticket was lost with #1's")
		}
		return nil
	}); err != nil {
		t.Fatalf("read back: %v", err)
	}
}
