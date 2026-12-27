package automerge

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// On hivecommons/hive on 2026-12-26, #27212 and #27217 took turns with the
// refresh slot of v6 for more than four hours. Each held it for at least the
// one-hour window, which is longer than a yield was remembered, so the older of
// the two always led again and three approved pull requests never had a turn.
func TestMergeTrainFrontThatYieldedWaitsForEveryOlderMember(t *testing.T) {
	h := newDrainHarness(t, 1)
	opened := h.now.Add(-time.Hour)
	line := func(headOf1 string) []preparationCandidate {
		var waiting []preparationCandidate
		for n := 1; n <= 4; n++ {
			head := fmt.Sprintf("head%d", n)
			if n == 1 {
				head = headOf1
			}
			waiting = append(waiting, preparationCandidate{Number: n, Head: head, Since: h.now, Created: opened.Add(time.Duration(n) * time.Minute)})
		}
		return waiting
	}
	numbers := func(waiting []preparationCandidate) []int {
		var out []int
		for _, w := range waiting {
			out = append(out, w.Number)
		}
		return out
	}

	st := &basePreparation{}
	var turns []int
	for range 6 {
		st.Waiting = line("head1")
		h.c.preparationOrderWaiting(st, h.now)
		front := st.Waiting[0]
		turns = append(turns, front.Number)
		// It does not merge inside the window and gives the slot up.
		h.now = h.now.Add(h.c.preparationWindow())
		h.c.preparationNoteYield(st, front.Number, front.Head, mergeTrainYieldSlotExpired, h.now)
	}
	if want := []int{1, 2, 3, 4, 1, 2}; !slices.Equal(turns, want) {
		t.Fatalf("fronts in turn = %v, want %v", turns, want)
	}

	// A pull request opened after those yields does not pass the ones that
	// yielded, so nobody waits for ever.
	h.now = h.now.Add(DefaultMergeTrainFrontGreenWithin + time.Minute)
	st.Waiting = append(line("head1"), preparationCandidate{Number: 5, Head: "head5", Since: h.now, Created: h.now.Add(-time.Minute)})
	h.c.preparationOrderWaiting(st, h.now)
	if got, want := numbers(st.Waiting), []int{3, 4, 1, 2, 5}; !slices.Equal(got, want) {
		t.Fatalf("line with a new pull request = %v, want %v", got, want)
	}

	// A new head clears the yield: #1 has its old place back.
	st.Waiting = line("head1-pushed")
	h.c.preparationOrderWaiting(st, h.now)
	if got, want := numbers(st.Waiting), []int{1, 3, 4, 2}; !slices.Equal(got, want) {
		t.Fatalf("line after a push to #1 = %v, want %v", got, want)
	}
}

// The class is compared before the opening time, so two priority members that
// cannot merge in time must not swap the slot ahead of the ordinary ones
// (hivecommons/hive#27404).
func TestMergeTrainPriorityFrontThatYieldedWaitsForOrdinaryMembers(t *testing.T) {
	h := newDrainHarness(t, 1)
	opened := h.now.Add(-time.Hour)
	member := func(number int, head string, class int) preparationCandidate {
		return preparationCandidate{Number: number, Head: head, Since: h.now, Created: opened.Add(time.Duration(number) * time.Minute), Priority: class}
	}
	// The ordinary members are the older ones: only the class puts #3 and #4 first.
	line := func(headOf3 string) []preparationCandidate {
		return []preparationCandidate{
			member(1, "head1", mergeTrainClassOrdinary),
			member(2, "head2", mergeTrainClassOrdinary),
			member(3, headOf3, mergeTrainClassPriority),
			member(4, "head4", mergeTrainClassPriority),
		}
	}
	order := func(st *basePreparation) []int {
		h.c.preparationOrderWaiting(st, h.now)
		var out []int
		for _, w := range st.Waiting {
			out = append(out, w.Number)
		}
		return out
	}

	st := &basePreparation{}
	var turns []int
	for range 6 {
		st.Waiting = line("head3")
		turns = append(turns, order(st)[0])
		front := st.Waiting[0]
		h.now = h.now.Add(h.c.preparationWindow())
		h.c.preparationNoteYield(st, front.Number, front.Head, mergeTrainYieldSlotExpired, h.now)
	}
	if want := []int{3, 4, 1, 2, 3, 4}; !slices.Equal(turns, want) {
		t.Fatalf("fronts in turn = %v, want %v", turns, want)
	}

	// A priority member that has not yielded still leads.
	h.now = h.now.Add(DefaultMergeTrainFrontGreenWithin + time.Minute)
	fresh := member(5, "head5", mergeTrainClassPriority)
	fresh.Created = h.now.Add(-time.Minute)
	st.Waiting = append(line("head3"), fresh)
	if got, want := order(st), []int{5, 1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("line with a new priority pull request = %v, want %v", got, want)
	}
	for _, w := range st.Waiting {
		if want := w.Number >= 3; (w.Priority == mergeTrainClassPriority) != want {
			t.Errorf("stored class of #%d = %d; ordering must not change the ticket", w.Number, w.Priority)
		}
	}

	// A new head gives #3 its class back.
	st.Waiting = line("head3-pushed")
	if got, want := order(st), []int{3, 1, 2, 4}; !slices.Equal(got, want) {
		t.Fatalf("line after a push to #3 = %v, want %v", got, want)
	}
}
