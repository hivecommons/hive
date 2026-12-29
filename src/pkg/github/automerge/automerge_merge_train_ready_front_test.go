package automerge

import (
	"slices"
	"testing"
	"time"
)

// Only a pull request that can merge now leads a base's line
// (hivecommons/hive#27841): one back in CI or review never makes a ready one
// wait, except the front the hive itself just brought up to date.

func (h *drainHarness) setPending(n int, pending bool) {
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	h.api.pending[h.api.prs[n].GetHead().GetSHA()] = pending
}

func (h *drainHarness) state(change func(*basePreparation)) basePreparation {
	h.t.Helper()
	var out basePreparation
	if err := h.c.preparationStore().change(preparationKey("acme", "widget", "main"), func(st *basePreparation) error {
		if change != nil {
			change(st)
		}
		out = *st
		return nil
	}); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestReadyMemberPassesTicketsStillInCI(t *testing.T) {
	h := newDrainHarness(t, 3)
	h.state(func(st *basePreparation) {
		st.Waiting = []preparationCandidate{
			{Number: 1, Head: "head1", Lane: stageLaneSelf, Since: h.now, Ready: h.now.Add(-time.Hour)},
			{Number: 3, Head: "head3", Lane: stageLaneSelf, Since: h.now, Ready: h.now.Add(-time.Hour)},
		}
	})
	h.setPending(1, true)
	h.setPending(3, true)
	if ev, reason, _ := h.gate(2); !ev.BranchUpdated {
		t.Fatalf("ready #2 waits behind two pull requests in CI: %q", reason)
	}
	st := h.state(nil)
	if st.Owner.Number != 2 || len(st.Waiting) != 2 {
		t.Fatalf("front #%d with %d waiting, want #2 and both tickets kept", st.Owner.Number, len(st.Waiting))
	}
}

func TestReadyLongestLeads(t *testing.T) {
	h := newDrainHarness(t, 3)
	h.gate(1)
	h.now = h.now.Add(time.Minute)
	h.gate(3)
	h.now = h.now.Add(time.Minute)
	h.gate(2)
	h.refreshLands(1)
	h.gate(1)
	h.merged(1)
	if ev, _, _ := h.gate(2); ev.BranchUpdated {
		t.Fatal("#2 took the slot from #3, which has been ready longer")
	}
	if ev, _, _ := h.gate(3); !ev.BranchUpdated {
		t.Fatal("#3, ready longest, did not lead")
	}
}

func TestFrontBackInCIWithoutAnUpdateGivesTheSlotUp(t *testing.T) {
	h := newDrainHarness(t, 2)
	h.state(func(st *basePreparation) {
		st.Owner = preparationCandidate{Number: 1, Head: "head1", Lane: stageLaneSelf, Since: h.now}
	})
	h.setPending(1, true)
	h.now = h.now.Add(mergeTrainFrontSettle)
	if ev, reason, _ := h.gate(2); !ev.BranchUpdated {
		t.Fatalf("#2 waits for a front that is in CI and was never updated: %q", reason)
	}
}

func TestFrontWithANewCommitIsReplacedByTheNextReadyOne(t *testing.T) {
	h := newDrainHarness(t, 2)
	h.gate(1)
	h.refreshLands(1)
	h.push(1)
	if ev, reason, _ := h.gate(2); !ev.BranchUpdated {
		t.Fatalf("#2 waits behind a front somebody pushed to: %q", reason)
	}
}

// The exception: the hive brought the front up to date and its checks run on
// that. A second update now would only start checks the front's merge throws
// away. A ready pull request that is already up to date does not wait at all.
func TestFrontReCheckedAfterTheHivesUpdateKeepsTheSlot(t *testing.T) {
	h := newDrainHarness(t, 3)
	h.gate(1)
	h.sameTrain(1, 2)
	refreshed := h.refreshLands(1)
	h.setPending(1, true)
	h.now = h.now.Add(mergeTrainFrontSettle)
	if ev, _, _ := h.gate(2); ev.BranchUpdated {
		t.Fatal("#2 was updated beside a front being re-checked")
	}
	if got := h.fronts(); !slices.Equal(got, []int{1}) {
		t.Fatalf("fronts = %v, want [1]", got)
	}
	snapshot, err := h.c.BasePreparationSnapshot("acme/widget", "main")
	if err != nil || snapshot.Owner == nil || snapshot.Owner.RefreshedHead != refreshed {
		t.Fatalf("snapshot owner = %+v %v, want the refreshed head %s", snapshot.Owner, err, refreshed)
	}
	h.api.mu.Lock()
	h.api.behind["head3"] = 0
	h.api.mu.Unlock()
	if _, reason, stop := h.gate(3); stop {
		t.Fatalf("#3 is ready and up to date and still waits: %q", reason)
	}
}
