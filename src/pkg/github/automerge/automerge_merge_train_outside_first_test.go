package automerge

import (
	"slices"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#28277: merging a pull request that shares no file with a
// train leaves the train as tested, so it goes first. Pull requests 1 and 2
// are one train, 3 and 4 another, 5 to 7 share no file; there are two slots.
func outsideFirstHarness(t *testing.T, skipDisjoint bool) *drainHarness {
	t.Helper()
	h := newDrainHarness(t, 8)
	h.c.requireCurrentBaseStrict = func(string) bool { return false }
	h.sameTrain(1, 2)
	h.sameTrain(3, 4)
	h.policy.SkipDisjointRefresh = skipDisjoint
	// #8 has the only slot while the others get in line, trains first.
	h.policy.MaxConcurrentRefreshes = 1
	h.gate(8)
	for n := 1; n <= 7; n++ {
		h.gate(n)
		h.now = h.now.Add(time.Second)
	}
	h.refreshLands(8)
	h.merged(8)
	h.policy.MaxConcurrentRefreshes = 2
	return h
}

// slots runs lane passes over everybody until the two slots are taken.
func (h *drainHarness) slots() []int {
	for pass := 0; pass < 2; pass++ {
		for n := 1; n <= 7; n++ {
			if h.api.prs[n].GetState() == "open" {
				h.gate(n)
			}
		}
	}
	return h.fronts()
}

func (h *drainHarness) mergeFront(n int) {
	h.refreshLands(n)
	h.merged(n)
}

func TestPullRequestsOutsideTrainsTakeTheRefreshSlotsFirst(t *testing.T) {
	h := outsideFirstHarness(t, true)
	if got := h.slots(); !slices.Equal(got, []int{5, 6}) {
		t.Fatalf("slots = %v, want the two oldest outside every train", got)
	}
	h.mergeFront(5)
	if got := h.slots(); !slices.Equal(got, []int{6, 7}) {
		t.Fatalf("slots = %v, want the last one outside a train next", got)
	}
	h.mergeFront(6)
	if got := h.slots(); !slices.Equal(got, []int{7, 1}) {
		t.Fatalf("slots = %v, want the first train's front once nobody outside waits", got)
	}
	h.mergeFront(7)
	if got := h.slots(); !slices.Equal(got, []int{1, 3}) {
		t.Fatalf("slots = %v, want one front a train", got)
	}
}

// The owner's order does not depend on skip_disjoint_refresh; it follows
// outside_trains_first.
func TestOutsideTrainsFirstFollowsItsSwitch(t *testing.T) {
	if got := outsideFirstHarness(t, false).slots(); !slices.Equal(got, []int{5, 6}) {
		t.Fatalf("slots = %v, want the two outside every train", got)
	}
	h := outsideFirstHarness(t, true)
	h.policy.Handout.Enabled = false
	if got := h.slots(); !slices.Equal(got, []int{1, 3}) {
		t.Fatalf("slots = %v, want the oldest of each train with outside_trains_first off", got)
	}
}

// A dependency file makes every waiting head stale, so changing one is no
// reason to go first.
func TestOutsideTrainsFirstNotForABuildFile(t *testing.T) {
	h := outsideFirstHarness(t, true)
	h.api.files[5] = []*gh.CommitFile{{Filename: gh.Ptr("go.mod")}}
	h.c.mergeTrainFilesCache = nil
	if got := h.slots(); !slices.Equal(got, []int{6, 7}) {
		t.Fatalf("slots = %v, want #6 and #7", got)
	}
}

// Newcomers outside the trains cannot keep a train waiting past
// front_green_within.
func TestTrainFrontDoesNotStarveBehindNewcomers(t *testing.T) {
	h := outsideFirstHarness(t, true)
	h.policy.FrontGreenWithin = 3 * time.Second
	h.policy.MaxConcurrentRefreshes = 1
	// By now 1 to 4 have been ready for the bound; 5 to 7 have not.
	h.now = h.now.Add(-time.Second)
	if got := h.slots(); !slices.Equal(got, []int{1}) {
		t.Fatalf("slot = %v, want #1, the oldest and past the bound", got)
	}
}

// A merge that leaves the front as tested is neither held behind it nor
// counted against it.
func TestOutsideMergeIsNotHeldOrCountedBehindAGreenFront(t *testing.T) {
	h := newDrainHarness(t, 5)
	h.c.requireCurrentBaseStrict = func(string) bool { return false }
	h.sameTrain(1, 2)
	h.policy.SkipDisjointRefresh, h.policy.FrontMaxPasses = true, 1
	h.gate(1)
	h.refreshLands(1)
	for _, n := range []int{3, 4, 5} {
		if _, reason, stop := h.gate(n); stop && reason == preparationQueued(1) {
			t.Fatalf("#%d is held behind a front its merge does not touch", n)
		}
		h.merged(n)
	}
	snapshot, err := h.c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || snapshot.Owner.Number != 1 || snapshot.Owner.Passed != 0 {
		t.Fatalf("front = %+v (%v), want #1 passed 0 times", snapshot.Owner, err)
	}
	if _, reason, _ := h.gate(2); reason != preparationQueued(1) {
		t.Fatalf("the front's own member waits with %q, want behind #1", reason)
	}
}
