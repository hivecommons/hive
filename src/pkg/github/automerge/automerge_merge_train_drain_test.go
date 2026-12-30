package automerge

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Merge trains must drain (hivecommons/hive#26258). The fixtures are the
// base-preparation ones: pull requests 1 to 3 on main, each behind by one
// commit, green and approved, each changing its own file.

// drainHarness drives the current-base gate the way a lane does, with a
// clock the test moves and a log it can read.
type drainHarness struct {
	t    *testing.T
	api  *preparationAPI
	c    *Engine
	now  time.Time
	logs *bytes.Buffer
	// policy is the live auto_merge.merge_train.* policy.
	policy MergeTrainPolicy
}

func newDrainHarness(t *testing.T, prs int) *drainHarness {
	t.Helper()
	api, srv := newPreparationAPI(t)
	api.ahead, api.parents = map[string]bool{}, map[string][]string{}
	h := &drainHarness{t: t, api: api, now: time.Date(2026, 12, 22, 22, 10, 0, 0, time.UTC), logs: &bytes.Buffer{}, policy: DefaultMergeTrainPolicy}
	h.c = preparationEngine(srv.URL, NewBasePreparationStore(""))
	h.c.now = func() time.Time { return h.now }
	h.c.mergeTrainPolicy = func() MergeTrainPolicy { return h.policy }
	h.c.logger = slog.New(slog.NewTextHandler(h.logs, nil))
	h.c.stageStore = stagelabels.NewStore("", h.c.now)
	h.c.requiredChecksForRepo = func(string) (map[string]bool, bool) { return map[string]bool{"build": true}, true }
	h.c.reviewGate = &ReviewGate{RequireApproval: func() bool { return true }, Verdict: func(_ string, number int, head string) ReviewGateVerdict {
		api.mu.Lock()
		defer api.mu.Unlock()
		exact := api.prs[number].GetHead().GetSHA() == head
		return ReviewGateVerdict{Loaded: true, Found: exact, Approved: exact}
	}}
	opened := h.now.Add(-24 * time.Hour)
	for n := 1; n <= prs; n++ {
		head := fmt.Sprintf("head%d", n)
		if api.prs[n] == nil {
			api.prs[n] = preparationPR(n, "main", head)
			api.behind[head] = 1
			api.files[n] = []*gh.CommitFile{{Filename: gh.Ptr(fmt.Sprintf("file%d.go", n))}}
		}
		// Opened in number order, a minute apart.
		api.prs[n].CreatedAt = &gh.Timestamp{Time: opened.Add(time.Duration(n) * time.Minute)}
	}
	return h
}

// gate is one lane evaluation of pull request n at its live head.
func (h *drainHarness) gate(n int) (AutoMergeSweepEvent, string, bool) {
	h.t.Helper()
	h.api.mu.Lock()
	head := h.api.prs[n].GetHead().GetSHA()
	h.api.mu.Unlock()
	ev, reason, stop, err := preparationGate(h.c, n, "main", head)
	if err != nil {
		h.t.Fatalf("gate #%d: %v", n, err)
	}
	return ev, reason, stop
}

// refreshLands makes the update-branch the hive asked for visible: a merge
// commit of the old head and the base tip, with CI running on it.
func (h *drainHarness) refreshLands(n int) string {
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	old := h.api.prs[n].GetHead().GetSHA()
	head := old + "-refreshed"
	h.api.prs[n].Head.SHA = gh.Ptr(head)
	h.api.ahead[old+"..."+head] = true
	h.api.ahead[h.api.baseSHA+"..."+head] = true
	h.api.parents[head] = []string{old, h.api.baseSHA}
	h.api.behind[head] = 0
	return head
}

// push puts a commit of somebody's on top of n's head.
func (h *drainHarness) push(n int) string {
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	old := h.api.prs[n].GetHead().GetSHA()
	head := old + "-pushed"
	h.api.prs[n].Head.SHA = gh.Ptr(head)
	for spec := range h.api.ahead {
		if base, tip, _ := strings.Cut(spec, "..."); tip == old {
			h.api.ahead[base+"..."+head] = true
		}
	}
	h.api.ahead[old+"..."+head] = true
	h.api.parents[head] = []string{old}
	h.api.behind[head] = 1
	return head
}

// merged records that n merged: its lane reports the merge and the pull
// request closes.
func (h *drainHarness) merged(n int) {
	h.api.mu.Lock()
	pr := *h.api.prs[n]
	h.api.prs[n].State = gh.Ptr("closed")
	h.api.mu.Unlock()
	h.c.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", &pr, "", true, nil)
}

// sameTrain makes every listed pull request change the first one's file.
func (h *drainHarness) sameTrain(numbers ...int) {
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	for _, n := range numbers[1:] {
		h.api.files[n] = []*gh.CommitFile{{Filename: gh.Ptr(fmt.Sprintf("file%d.go", numbers[0]))}}
	}
}

func (h *drainHarness) fronts() []int {
	var out []int
	_ = h.c.preparationStore().change(preparationKey("acme", "widget", "main"), func(st *basePreparation) error {
		for _, f := range st.fronts() {
			out = append(out, f.Number)
		}
		return nil
	})
	return out
}

func (h *drainHarness) wantYieldLog(number int, reason string, tookOver int) {
	h.t.Helper()
	for _, line := range strings.Split(h.logs.String(), "\n") {
		if strings.Contains(line, "merge train front yielded") && strings.Contains(line, fmt.Sprintf("pr=%d ", number)) &&
			strings.Contains(line, "reason="+reason) && strings.Contains(line, fmt.Sprintf("took_over=%d ", tookOver)) {
			if strings.Contains(strings.ToLower(line), "preparation") {
				h.t.Fatalf("yield line uses the retired term: %s", line)
			}
			return
		}
	}
	h.t.Fatalf("no INFO yield line for #%d reason=%s took_over=%d in:\n%s", number, reason, tookOver, h.logs.String())
}

// The measured case of #26201: the front is approved and green but parked at
// 085 needs-decision, and three approved, green pull requests wait behind it.
func TestMergeTrainFrontParkedAtNeedsDecisionYieldsAtOnce(t *testing.T) {
	h := newDrainHarness(t, 4)
	if ev, _, _ := h.gate(1); !ev.BranchUpdated {
		t.Fatal("#1 did not take the refresh slot")
	}
	for _, n := range []int{2, 3, 4} {
		if _, reason, _ := h.gate(n); reason != basePreparationSlotsInUse {
			t.Fatalf("#%d waits with %q, want the reason that names the cap: it is in no train with #1", n, reason)
		}
	}
	// Its refresh lands, and the front goes to a person: it adds a workflow
	// file. It stays approved and green.
	parked := h.refreshLands(1)
	h.api.mu.Lock()
	h.api.behind[parked] = 1 // and the base has moved again since
	h.api.prs[1].Labels = []*gh.Label{{Name: gh.Ptr(stagelabels.NeedsDecision.Label())}}
	h.api.mu.Unlock()
	h.now = h.now.Add(mergeTrainFrontSettle)

	ev, reason, _ := h.gate(2)
	if !ev.BranchUpdated {
		t.Fatalf("the next ready member did not take the slot in the same evaluation: %q", reason)
	}
	if got := h.fronts(); !slices.Equal(got, []int{2}) {
		t.Fatalf("fronts = %v, want [2]", got)
	}
	h.wantYieldLog(1, mergeTrainYieldParkedAt+stagelabels.NeedsDecision.Slug(), 2)
	if rec, ok := h.c.stageStore.Get(stagelabels.Key("acme/widget", 1)); ok && rec.TrainEjectedWhy != "" && rec.TrainEjectedWhy != mergeTrainEjectUnderRepair {
		t.Fatalf("row of the yielded front says %q", rec.TrainEjectedWhy)
	}

	// The parked pull request is the oldest, yet while its yield is recent
	// it stands behind every ready member: it cannot take the slot back.
	h.refreshLands(2)
	if _, reason, _ := h.gate(1); reason != basePreparationSlotsInUse {
		t.Fatalf("parked #1 came back with %q", reason)
	}
	if _, _, stop := h.gate(2); stop {
		t.Fatal("refreshed #2 is current and must reach its merge")
	}
	h.merged(2)
	if _, reason, _ := h.gate(1); reason != basePreparationSlotsInUse {
		t.Fatalf("parked #1 passed the ready #3: %q", reason)
	}
	if ev, _, _ := h.gate(3); !ev.BranchUpdated {
		t.Fatal("#3 did not take the slot after #2 merged")
	}
}

// The measured case of #26205: the front's head changes under it. The hive's
// own refresh is not that; somebody's push is.
func TestMergeTrainFrontYieldsOnPushButNotOnHiveRefresh(t *testing.T) {
	h := newDrainHarness(t, 3)
	h.sameTrain(1, 2, 3)
	if ev, _, _ := h.gate(1); !ev.BranchUpdated {
		t.Fatal("#1 did not take the refresh slot")
	}
	refreshed := h.refreshLands(1)
	h.api.mu.Lock()
	h.api.pending[refreshed] = true
	h.api.mu.Unlock()
	for i := 0; i < 3; i++ {
		if _, reason, _ := h.gate(2); reason != preparationQueued(1) {
			t.Fatalf("the hive's own refresh ejected the front: %q", reason)
		}
	}
	if strings.Contains(h.logs.String(), "merge train front yielded") {
		t.Fatalf("a hive refresh was logged as a yield:\n%s", h.logs.String())
	}

	pushed := h.push(1)
	h.api.mu.Lock()
	h.api.pending[pushed] = true
	h.api.mu.Unlock()
	if ev, reason, _ := h.gate(2); !ev.BranchUpdated {
		t.Fatalf("#2 still waits behind a front whose head was pushed: %q", reason)
	}
	h.wantYieldLog(1, mergeTrainYieldHeadChanged, 2)
	if rec, ok := h.c.stageStore.Get(stagelabels.Key("acme/widget", 1)); ok && rec.TrainEjectedWhy != "" && rec.TrainEjectedWhy != mergeTrainEjectHeadMoved {
		t.Fatalf("row of the yielded front says %q", rec.TrainEjectedWhy)
	}
}

// The measured shape of #26258: one front whose head changed and eighteen
// waiters. The next evaluation selects a waiter, and no waiter that is not
// the front gets a new head.
func TestMergeTrainPushedFrontWithEighteenWaiters(t *testing.T) {
	const waiters = 18
	h := newDrainHarness(t, waiters+1)
	if ev, _, _ := h.gate(1); !ev.BranchUpdated {
		t.Fatal("#1 did not take the refresh slot")
	}
	h.refreshLands(1)
	for n := 2; n <= waiters+1; n++ {
		h.sameTrain(1, n)
		if _, reason, _ := h.gate(n); reason != preparationQueued(1) {
			t.Fatalf("#%d: %q", n, reason)
		}
	}
	h.push(1)
	for n := 2; n <= waiters+1; n++ {
		ev, reason, _ := h.gate(n)
		if n == 2 && !ev.BranchUpdated {
			t.Fatalf("the oldest waiter did not take the slot: %q", reason)
		}
		if n > 2 && (ev.BranchUpdated || reason != preparationQueued(2)) {
			t.Fatalf("#%d: updated=%v reason=%q, want it queued behind #2", n, ev.BranchUpdated, reason)
		}
	}
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	for n := 3; n <= waiters+1; n++ {
		if h.api.updates[n] != 0 {
			t.Fatalf("#%d is not the front and got %d new head(s)", n, h.api.updates[n])
		}
	}
	if h.api.updates[1] != 1 || h.api.updates[2] != 1 {
		t.Fatalf("updates = %v, want one each for the two fronts", h.api.updates)
	}
}

// A front whose checks do not go green, and which so does not merge, inside
// auto_merge.merge_train.front_green_within gives the slot up.
func TestMergeTrainFrontYieldsPastFrontGreenWindow(t *testing.T) {
	for _, window := range []time.Duration{DefaultMergeTrainFrontGreenWithin, 10 * time.Minute} {
		t.Run(window.String(), func(t *testing.T) {
			h := newDrainHarness(t, 2)
			h.policy.FrontGreenWithin = window
			h.sameTrain(1, 2)
			if ev, _, _ := h.gate(1); !ev.BranchUpdated {
				t.Fatal("#1 did not take the refresh slot")
			}
			refreshed := h.refreshLands(1)
			h.api.mu.Lock()
			h.api.pending[refreshed] = true
			h.api.mu.Unlock()
			h.now = h.now.Add(window - time.Second)
			if _, reason, _ := h.gate(2); reason != preparationQueued(1) {
				t.Fatalf("inside the window: %q", reason)
			}
			h.now = h.now.Add(time.Second)
			if ev, reason, _ := h.gate(2); !ev.BranchUpdated {
				t.Fatalf("past the window #2 still waits: %q", reason)
			}
			h.wantYieldLog(1, mergeTrainYieldNotMerged, 2)
		})
	}
}

// A pull request that cannot use the slot is never chosen for it: not one
// waiting ahead of a ready member, and not one the hive already knows it
// cannot refresh.
func TestMergeTrainNotReadyPullRequestIsNeverSelectedAsFront(t *testing.T) {
	t.Run("waiting member with a failing check", func(t *testing.T) {
		h := newDrainHarness(t, 3)
		h.sameTrain(1, 2, 3)
		h.gate(1)
		h.gate(2)
		h.gate(3)
		h.c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 2, "head2", "required-check-failing:build")
		h.refreshLands(1)
		h.gate(1)
		h.merged(1)
		if ev, reason, _ := h.gate(3); !ev.BranchUpdated {
			t.Fatalf("ready #3 waits behind red #2: %q", reason)
		}
		if got := h.fronts(); !slices.Equal(got, []int{3}) {
			t.Fatalf("fronts = %v, want [3]", got)
		}
	})
	t.Run("waiting member parked for its author", func(t *testing.T) {
		h := newDrainHarness(t, 3)
		h.sameTrain(1, 2, 3)
		h.gate(1)
		h.gate(2)
		h.gate(3)
		h.c.stageStore.Observe(stagelabels.Key("acme/widget", 2), stagelabels.NeedsAuthor, "changes-requested")
		h.now = h.now.Add(mergeTrainFrontSettle)
		h.refreshLands(1)
		h.gate(1)
		h.merged(1)
		if ev, reason, _ := h.gate(3); !ev.BranchUpdated {
			t.Fatalf("ready #3 waits behind parked #2: %q", reason)
		}
	})
	t.Run("head GitHub refused to refresh", func(t *testing.T) {
		h := newDrainHarness(t, 2)
		h.c.markBranchUpdateWorkflowRefused("acme", "widget", 1, "head1", h.api.baseSHA)
		ev, reason, stop := h.gate(1)
		if !stop || ev.BranchUpdated || reason != branchUpdateWorkflowRefusalReason(false) {
			t.Fatalf("refused head: stop=%v updated=%v reason=%q", stop, ev.BranchUpdated, reason)
		}
		if got := h.fronts(); len(got) != 0 {
			t.Fatalf("a head that cannot be refreshed took the slot: %v", got)
		}
		if ev, reason, _ := h.gate(2); !ev.BranchUpdated {
			t.Fatalf("#2 did not take the free slot: %q", reason)
		}
	})
	t.Run("train seat", func(t *testing.T) {
		older := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		groups := groupMergeTrains([]mergeTrainMember{
			{Number: 1, Base: "main", Files: []string{"a.go"}, CreatedAt: older, Readiness: mergeTrainReadinessUnready},
			{Number: 2, Base: "main", Files: []string{"a.go"}, CreatedAt: older.Add(time.Hour), Readiness: mergeTrainReadinessReady},
			{Number: 3, Base: "main", Files: []string{"a.go"}, CreatedAt: older.Add(2 * time.Hour), Readiness: mergeTrainReadinessReady, Blocked: true},
		})
		if len(groups) != 1 || groups[0].Front() != 2 || !slices.Equal(groups[0].Order, []int{2}) {
			t.Fatalf("train = %+v, want only the ready #2 seated and in front", groups)
		}
	})
}

// Fronts of trains with disjoint files refresh side by side up to
// auto_merge.merge_train.max_concurrent_refreshes, and only where GitHub
// itself does not require up-to-date branches.
func TestMergeTrainDisjointFrontsRefreshUnderTheCap(t *testing.T) {
	t.Run("cap 1", func(t *testing.T) {
		h := newDrainHarness(t, 2)
		h.gate(1)
		if ev, reason, _ := h.gate(2); ev.BranchUpdated || reason != basePreparationSlotsInUse {
			t.Fatalf("default cap let a second front refresh: updated=%v reason=%q", ev.BranchUpdated, reason)
		}
	})
	t.Run("cap 2", func(t *testing.T) {
		h := newDrainHarness(t, 3)
		h.policy.MaxConcurrentRefreshes = 2
		h.gate(1)
		if ev, reason, _ := h.gate(2); !ev.BranchUpdated {
			t.Fatalf("disjoint #2 did not refresh beside #1: %q", reason)
		}
		if got := h.fronts(); !slices.Equal(got, []int{1, 2}) {
			t.Fatalf("fronts = %v, want [1 2]", got)
		}
		if ev, reason, _ := h.gate(3); ev.BranchUpdated || reason != basePreparationSlotsInUse {
			t.Fatalf("a third front passed the cap: updated=%v reason=%q", ev.BranchUpdated, reason)
		}
		// The first front merges: the second becomes the first, and the
		// freed slot goes to the next disjoint train.
		h.refreshLands(1)
		h.gate(1)
		h.merged(1)
		if got := h.fronts(); !slices.Equal(got, []int{2}) {
			t.Fatalf("fronts after #1 merged = %v, want [2]", got)
		}
		if ev, reason, _ := h.gate(3); !ev.BranchUpdated {
			t.Fatalf("#3 did not take the freed slot: %q", reason)
		}
	})
	t.Run("cap 2 same train", func(t *testing.T) {
		h := newDrainHarness(t, 2)
		h.policy.MaxConcurrentRefreshes = 2
		h.sameTrain(1, 2)
		h.gate(1)
		if ev, reason, _ := h.gate(2); ev.BranchUpdated || reason != preparationQueued(1) {
			t.Fatalf("a member of the front's own train refreshed beside it: updated=%v reason=%q", ev.BranchUpdated, reason)
		}
	})
	t.Run("cap 2 where GitHub requires up-to-date branches", func(t *testing.T) {
		h := newDrainHarness(t, 2)
		h.policy.MaxConcurrentRefreshes = 2
		h.c.branchUpdatePolicy = func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true} }
		h.c.memory().noteStrictBase("acme/widget", h.now)
		h.gate(1)
		if ev, reason, _ := h.gate(2); ev.BranchUpdated || reason != basePreparationGitHubCurrent {
			t.Fatalf("a second refresh on a strict base: updated=%v reason=%q", ev.BranchUpdated, reason)
		}
	})
}

// A pull request that overlaps nothing is a train of one: with a slot free
// it is not queued behind another train's front, nor behind that train's
// waiting members.
func TestMergeTrainOfOneIsNeverQueuedBehindAnotherTrain(t *testing.T) {
	h := newDrainHarness(t, 4)
	h.policy.MaxConcurrentRefreshes = 2
	h.sameTrain(1, 2, 3)
	h.gate(1)
	for _, n := range []int{2, 3} {
		if _, reason, _ := h.gate(n); reason != preparationQueued(1) {
			t.Fatalf("#%d of the front's train: %q", n, reason)
		}
	}
	if ev, reason, _ := h.gate(4); !ev.BranchUpdated {
		t.Fatalf("train of one #4 was queued: %q", reason)
	}
	if got := h.fronts(); !slices.Equal(got, []int{1, 4}) {
		t.Fatalf("fronts = %v, want [1 4]", got)
	}
	// A current pull request needs no slot at all, whatever the cap.
	h2 := newDrainHarness(t, 2)
	h2.gate(1)
	h2.api.mu.Lock()
	h2.api.behind["head2"] = 0
	h2.api.mu.Unlock()
	if _, reason, stop := h2.gate(2); stop {
		t.Fatalf("a current train of one was held: %q", reason)
	}
}

// One order among ready members and between trains competing for a slot:
// the priority class, then the oldest pull request, then arrival.
func TestMergeTrainOrderAmongReadyMembersAndBetweenTrains(t *testing.T) {
	t.Run("oldest ready member first, whatever the arrival order", func(t *testing.T) {
		h := newDrainHarness(t, 3)
		h.sameTrain(1, 2, 3)
		h.gate(1)
		h.gate(3) // the younger one arrives first
		h.gate(2)
		h.refreshLands(1)
		h.gate(1)
		h.merged(1)
		if ev, reason, _ := h.gate(3); ev.BranchUpdated || reason != preparationQueued(2) {
			t.Fatalf("younger #3 took the slot from older #2: updated=%v reason=%q", ev.BranchUpdated, reason)
		}
		if ev, _, _ := h.gate(2); !ev.BranchUpdated {
			t.Fatal("#2 did not take the slot")
		}
	})
	t.Run("between trains competing for the cap", func(t *testing.T) {
		h := newDrainHarness(t, 4)
		h.policy.MaxConcurrentRefreshes = 2
		h.gate(1)
		h.gate(4)
		h.gate(3)
		h.gate(2)
		if got := h.fronts(); !slices.Equal(got, []int{1, 4}) {
			t.Fatalf("fronts = %v, want [1 4]", got)
		}
		h.refreshLands(4)
		h.gate(4)
		h.merged(4)
		if ev, reason, _ := h.gate(3); ev.BranchUpdated || reason != basePreparationSlotsInUse {
			t.Fatalf("train #3 took the freed slot ahead of older train #2: updated=%v reason=%q", ev.BranchUpdated, reason)
		}
		if ev, _, _ := h.gate(2); !ev.BranchUpdated {
			t.Fatal("#2 did not take the freed slot")
		}
	})
	t.Run("comparator", func(t *testing.T) {
		t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
		cooling := func(c preparationCandidate) bool { return c.Number == 9 }
		for _, tc := range []struct {
			name string
			a, b preparationCandidate
		}{
			{"priority class leads age", preparationCandidate{Number: 7, Priority: 0, Created: t0.Add(time.Hour)}, preparationCandidate{Number: 3, Priority: 1, Created: t0}},
			{"oldest leads arrival", preparationCandidate{Number: 3, Created: t0, Since: t0.Add(2 * time.Hour)}, preparationCandidate{Number: 7, Created: t0.Add(time.Minute), Since: t0.Add(time.Hour)}},
			{"lowest number breaks a tie", preparationCandidate{Number: 3, Created: t0, Since: t0}, preparationCandidate{Number: 7, Created: t0, Since: t0}},
			{"arrival stands without opening times", preparationCandidate{Number: 7, Since: t0}, preparationCandidate{Number: 3, Since: t0.Add(time.Minute)}},
			{"a recent yield stands behind", preparationCandidate{Number: 10, Priority: 1, Created: t0.Add(time.Hour)}, preparationCandidate{Number: 9, Priority: 0, Created: t0}},
			{"a refresh that already ran keeps its place", preparationCandidate{Number: 8, Yielded: true, Created: t0.Add(time.Hour)}, preparationCandidate{Number: 2, Created: t0}},
		} {
			if !preparationTicketLess(tc.a, tc.b, cooling) || preparationTicketLess(tc.b, tc.a, cooling) {
				t.Errorf("%s: #%d must lead #%d", tc.name, tc.a.Number, tc.b.Number)
			}
		}
	})
}

// Drain guarantee: with N ready members and nothing changing from outside,
// every pass over the queue advances it (a refresh starts or a member
// merges) and the queue is empty after N merges. Evaluated in train order
// that is one merge per pass after the first; in any other order it is never
// slower than a refresh pass and a merge pass per member. Every member gets
// exactly one new head.
func TestMergeTrainDrainsInNSteps(t *testing.T) {
	for _, tc := range []struct {
		name     string
		members  int
		cap      int
		oneTrain bool
		shuffle  int64
	}{
		{"one member", 1, 1, true, 0},
		{"one train of five in order", 5, 1, true, 0},
		{"five trains of one in order", 5, 1, false, 0},
		{"one train of six shuffled", 6, 1, true, 26258},
		{"six trains of one shuffled", 6, 1, false, 26205},
		{"six trains of one, two slots, shuffled", 6, 2, false, 26201},
		{"one train of six, two slots, shuffled", 6, 2, true, 26250},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDrainHarness(t, tc.members)
			h.policy.MaxConcurrentRefreshes = tc.cap
			open := make([]int, tc.members)
			for i := range open {
				open[i] = i + 1
			}
			if tc.oneTrain {
				h.sameTrain(open...)
			}
			var rng *rand.Rand
			if tc.shuffle != 0 {
				rng = rand.New(rand.NewSource(tc.shuffle))
			}
			passes, mergedTotal := 0, 0
			for len(open) > 0 {
				passes++
				if passes > 2*tc.members+1 {
					t.Fatalf("not drained after %d passes; %d still open, fronts %v", passes-1, len(open), h.fronts())
				}
				order := slices.Clone(open)
				if rng != nil {
					rng.Shuffle(len(order), func(a, b int) { order[a], order[b] = order[b], order[a] })
				}
				advanced := false
				for _, n := range order {
					ev, reason, stop := h.gate(n)
					switch {
					case !stop:
						h.merged(n)
						open = slices.DeleteFunc(open, func(m int) bool { return m == n })
						mergedTotal++
						advanced = true
					case ev.BranchUpdated:
						h.refreshLands(n)
						advanced = true
					case !strings.HasPrefix(reason, basePreparationPrefix+"queued-behind#") && reason != basePreparationSlotsInUse:
						t.Fatalf("pass %d: #%d waits with %q, which names neither who is ahead nor the limit", passes, n, reason)
					}
				}
				if !advanced {
					t.Fatalf("pass %d advanced nothing; open %v, fronts %v", passes, open, h.fronts())
				}
				h.now = h.now.Add(time.Minute)
			}
			if mergedTotal != tc.members {
				t.Fatalf("merged %d of %d", mergedTotal, tc.members)
			}
			if tc.shuffle == 0 && passes != tc.members+1 {
				t.Fatalf("in train order the queue took %d passes, want %d (one refresh pass, then a merge per pass)", passes, tc.members+1)
			}
			h.api.mu.Lock()
			defer h.api.mu.Unlock()
			for n := 1; n <= tc.members; n++ {
				if tc.cap == 1 && h.api.updates[n] != 1 {
					t.Fatalf("#%d got %d new heads, want exactly 1", n, h.api.updates[n])
				}
			}
		})
	}
}

// The front's own lane finding it unable to use the slot is a yield too: it
// is logged the same way and the member rejoins behind the ready ones.
func TestMergeTrainFrontYieldsOnItsOwnLanesVerdict(t *testing.T) {
	h := newDrainHarness(t, 3)
	h.sameTrain(1, 2, 3)
	h.gate(1)
	h.gate(2)
	h.gate(3)
	// Its refresh lands, the base moves again, and its lane parks it.
	refreshed := h.refreshLands(1)
	h.api.mu.Lock()
	h.api.behind[refreshed] = 1
	pr := *h.api.prs[1]
	h.api.mu.Unlock()
	h.c.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", &pr, "decision-needed:workflow-change", false, nil)
	if got := h.fronts(); len(got) != 0 {
		t.Fatalf("fronts = %v after the front's lane parked it", got)
	}
	if !strings.Contains(h.logs.String(), "merge train front yielded") || !strings.Contains(h.logs.String(), "reason=decision-needed:workflow-change") {
		t.Fatalf("no yield line:\n%s", h.logs.String())
	}
	// It comes straight back (still approved and green), but behind #2 and #3.
	if _, reason, _ := h.gate(1); reason != preparationQueued(2) {
		t.Fatalf("parked #1 took the slot back: %q", reason)
	}
	if ev, _, _ := h.gate(2); !ev.BranchUpdated {
		t.Fatal("#2 did not take the slot")
	}
}

// The seat-follows-refresh bound of hivecommons/hive#26257 is a setting.
func TestMergeTrainRefreshedSeatWindowIsASetting(t *testing.T) {
	if mergeTrainRefreshSeatWindow != DefaultMergeTrainRefreshedSeatWindow || DefaultMergeTrainPolicy.RefreshedSeatWindow != DefaultMergeTrainRefreshedSeatWindow {
		t.Fatal("the default seat window drifted from the policy default")
	}
	if DefaultMergeTrainFrontGreenWithin != config.DefaultMergeTrainFrontGreenWithin ||
		DefaultMergeTrainMaxConcurrentRefreshes != config.DefaultMergeTrainMaxConcurrentRefreshes ||
		DefaultMergeTrainSkipDisjointMaxBaseCommits != config.DefaultMergeTrainSkipDisjointMaxBaseCommits ||
		DefaultMergeTrainPolicy.SkipDisjointMaxBaseCommits != DefaultMergeTrainSkipDisjointMaxBaseCommits ||
		DefaultMergeTrainRefreshedSeatWindow != config.DefaultMergeTrainRefreshedSeatWindow {
		t.Fatal("the merge-train defaults drifted from the config package's")
	}
	policy := DefaultMergeTrainPolicy
	c := New(nil, Options{MergeTrain: func() MergeTrainPolicy { return policy }})
	if got := c.mergeTrainRefreshedSeatWindow(); got != DefaultMergeTrainRefreshedSeatWindow {
		t.Fatalf("default window = %v", got)
	}
	policy.RefreshedSeatWindow = 5 * time.Minute
	if got := c.mergeTrainRefreshedSeatWindow(); got != 5*time.Minute {
		t.Fatalf("configured window = %v", got)
	}
	at := time.Date(2026, 12, 22, 22, 0, 0, 0, time.UTC)
	seat := mergeTrainSeat{sha: "old", since: at, refreshedFrom: "old", refreshedAt: at}
	if !mergeTrainSeatCarriedWithin(seat, "new", at.Add(4*time.Minute), 5*time.Minute) || mergeTrainSeatCarriedWithin(seat, "new", at.Add(5*time.Minute), 5*time.Minute) {
		t.Fatal("the seat does not follow the configured window")
	}
	policy.FrontGreenWithin, policy.MaxConcurrentRefreshes = 0, 0
	if c.mergeTrainFrontGreenWithin() != DefaultMergeTrainFrontGreenWithin || c.mergeTrainMaxConcurrentRefreshes("acme/widget") != DefaultMergeTrainMaxConcurrentRefreshes {
		t.Fatal("unset settings do not fall back to their defaults")
	}
}

// auto_merge.merge_train.skip_disjoint_refresh: off by default, and when on
// only for a base delta that touches neither the pull request's files nor a
// build or dependency file, and never where the base must be current.
func TestCurrentBaseGateSkipDisjointRefresh(t *testing.T) {
	mergeBase := "mergebase1"
	headSide := func(behind int) *gh.CommitsComparison {
		return &gh.CommitsComparison{BehindBy: gh.Ptr(behind), MergeBaseCommit: &gh.RepositoryCommit{SHA: gh.Ptr(mergeBase)},
			Files: []*gh.CommitFile{{Filename: gh.Ptr("pkg/ours.go")}}}
	}
	for _, tc := range []struct {
		name   string
		on     bool
		limit  int
		behind int
		delta  []*gh.CommitFile
		tune   func(h *drainHarness, pr *gh.PullRequest)
		want   bool
	}{
		{name: "off by default", delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}}},
		{name: "disjoint delta", on: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}}, want: true},
		{name: "delta touches our file", on: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/ours.go")}}},
		{name: "delta renames our file", on: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/new.go"), PreviousFilename: gh.Ptr("pkg/ours.go")}}},
		{name: "delta touches a dependency file", on: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("src/go.mod")}}},
		{name: "delta touches a workflow", on: true, delta: []*gh.CommitFile{{Filename: gh.Ptr(".github/workflows/ci.yml")}}},
		{name: "too far behind", on: true, behind: DefaultMergeTrainSkipDisjointMaxBaseCommits + 1, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}}},
		{name: "at the default limit", on: true, behind: DefaultMergeTrainSkipDisjointMaxBaseCommits, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}}, want: true},
		{name: "past the default, inside a raised limit", on: true, limit: 50, behind: 50, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}}, want: true},
		{name: "past a raised limit", on: true, limit: 50, behind: 51, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}}},
		{name: "past a lowered limit", on: true, limit: 2, behind: 3, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}}},
		{name: "a raised limit alone turns nothing on", limit: 50, behind: 1, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}}},
		{name: "a raised limit keeps the overlap check", on: true, limit: 50, behind: 20, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/ours.go")}}},
		{name: "a raised limit keeps the workflow check", on: true, limit: 50, behind: 20, delta: []*gh.CommitFile{{Filename: gh.Ptr(".github/workflows/ci.yml")}}},
		{name: "unreadable delta", on: true},
		{name: "GitHub reports the head behind", on: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}},
			tune: func(_ *drainHarness, pr *gh.PullRequest) { pr.MergeableState = gh.Ptr("behind") }},
		{name: "strict base observed", on: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}},
			tune: func(h *drainHarness, _ *gh.PullRequest) {
				h.c.branchUpdatePolicy = func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true} }
				h.c.memory().noteStrictBase("acme/widget", h.now)
			}},
		{name: "repository listed in require_current_base", on: true, delta: []*gh.CommitFile{{Filename: gh.Ptr("pkg/theirs.go")}},
			tune: func(h *drainHarness, _ *gh.PullRequest) {
				h.c.requireCurrentBaseStrict = func(string) bool { return true }
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDrainHarness(t, 1)
			h.c.requireCurrentBaseStrict = func(string) bool { return false }
			h.policy.SkipDisjointRefresh = tc.on
			h.policy.SkipDisjointMaxBaseCommits = tc.limit
			if tc.delta != nil {
				h.api.baseDelta[mergeBase+"...main"] = tc.delta
			}
			pr := preparationPR(1, "main", "head1")
			if tc.tune != nil {
				tc.tune(h, pr)
			}
			behind := tc.behind
			if behind == 0 {
				behind = 1
			}
			if got := h.c.behindOnlyByDisjointBaseDelta(context.Background(), "acme", "widget", "main", headSide(behind), pr); got != tc.want {
				t.Fatalf("skip = %v, want %v", got, tc.want)
			}
		})
	}
	for path, want := range map[string]bool{
		"go.mod": true, "src/go.sum": true, "web/package.json": true, ".github/workflows/ci.yml": true, "deploy/Dockerfile.hive": true,
		"docker-compose.yml": true, "Makefile": true, "src/pkg/a.go": false, "docs/go.mod.md": false, "": false, "../go.mod": false,
	} {
		if got := isBuildOrDependencyPath(path); got != want {
			t.Errorf("isBuildOrDependencyPath(%q) = %v, want %v", path, got, want)
		}
	}
}

// Work in flight is not yanked: a front whose refresh is claimed and not
// visible yet, or has landed and waits for CI and review on the new head,
// keeps the slot whatever the lanes recorded meanwhile.
func TestMergeTrainFrontWithRefreshInFlightKeepsTheSlot(t *testing.T) {
	h := newDrainHarness(t, 2)
	h.sameTrain(1, 2)
	h.gate(1)
	// Claimed, not landed: the lane's verdict still describes the old head.
	h.c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 1, "head1", "required-check-failing:build")
	if _, reason, _ := h.gate(2); reason != preparationQueued(1) {
		t.Fatalf("a claimed refresh was yanked: %q", reason)
	}
	// Landed: CI runs, then the review of the refreshed head is awaited, and
	// the stage record still reads 070 from before the refresh.
	refreshed := h.refreshLands(1)
	h.api.mu.Lock()
	h.api.pending[refreshed] = true
	h.api.mu.Unlock()
	h.c.stageStore.Observe(stagelabels.Key("acme/widget", 1), stagelabels.Fixing, "required-check-failing:build")
	h.now = h.now.Add(2 * mergeTrainFrontSettle)
	for _, verdict := range []string{"required-check-pending:build", autoMergeReasonReviewGatePrefix + ReviewGateOutcomeAwaiting, autoMergeReasonReviewGatePrefix + ReviewGateOutcomeNoBundle} {
		h.c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", 1, refreshed, verdict)
		if _, reason, _ := h.gate(2); reason != preparationQueued(1) {
			t.Fatalf("front waiting on %q lost the slot: %q", verdict, reason)
		}
	}
	if strings.Contains(h.logs.String(), "merge train front yielded") {
		t.Fatalf("a refresh in flight was logged as a yield:\n%s", h.logs.String())
	}
	// A cap that comes down sends the latest parallel front back in line.
	h2 := newDrainHarness(t, 2)
	h2.policy.MaxConcurrentRefreshes = 2
	h2.gate(1)
	h2.gate(2)
	h2.policy.MaxConcurrentRefreshes = 1
	if _, reason, _ := h2.gate(2); reason != basePreparationSlotsInUse || !slices.Equal(h2.fronts(), []int{1}) {
		t.Fatalf("lowered cap: reason=%q fronts=%v", reason, h2.fronts())
	}
}

// gateWithPR is gate with the pull request payload the lane evaluated, which
// the disjoint-refresh skip needs.
func (h *drainHarness) gateWithPR(n int) (AutoMergeSweepEvent, string, bool) {
	h.t.Helper()
	h.api.mu.Lock()
	pr := *h.api.prs[n]
	h.api.mu.Unlock()
	ev, reason, stop, err := h.c.currentBaseGate(context.Background(), "acme/widget", "acme", "widget", n, "main", pr.GetHead().GetSHA(), true, "behind", &pr)
	if err != nil {
		h.t.Fatalf("gate #%d: %v", n, err)
	}
	return ev, reason, stop
}

// Not every pull request is in a merge train. One that overlaps no other is
// never queued behind an unrelated train's front: it merges on its own when
// it is current, takes a free refresh slot when it is not, and when no slot
// is free its row names the limit, not a pull request it has nothing to do
// with (hivecommons/hive#26258).
func TestMergeTrainUnrelatedPullRequestIsNotQueuedBehindATrain(t *testing.T) {
	// A train of three (#1 in front, mid-refresh) and the unrelated #4.
	train := func(t *testing.T) *drainHarness {
		h := newDrainHarness(t, 4)
		// The cap is the subject here, not who goes first.
		h.policy.Handout.Enabled = false
		h.sameTrain(1, 2, 3)
		h.gate(1)
		refreshed := h.refreshLands(1)
		h.api.mu.Lock()
		h.api.pending[refreshed] = true
		h.api.mu.Unlock()
		for _, n := range []int{2, 3} {
			if _, reason, _ := h.gate(n); reason != preparationQueued(1) {
				t.Fatalf("train member #%d: %q, want it queued behind its own front", n, reason)
			}
		}
		return h
	}
	t.Run("current: merges while the train is mid-refresh", func(t *testing.T) {
		h := train(t)
		h.api.mu.Lock()
		h.api.behind["head4"] = 0
		h.api.mu.Unlock()
		if _, reason, stop := h.gateWithPR(4); stop {
			t.Fatalf("unrelated, current #4 was held behind the train: %q", reason)
		}
		if h.api.updates[4] != 0 {
			t.Fatal("a current pull request was refreshed")
		}
	})
	t.Run("base moved in its files, cap 2: refreshes beside the train's front", func(t *testing.T) {
		h := train(t)
		h.policy.MaxConcurrentRefreshes = 2
		if ev, reason, _ := h.gateWithPR(4); !ev.BranchUpdated {
			t.Fatalf("unrelated #4 waited for the train: %q", reason)
		}
		if got := h.fronts(); !slices.Equal(got, []int{1, 4}) {
			t.Fatalf("fronts = %v, want [1 4]", got)
		}
	})
	t.Run("base moved in its files, cap 1: waits, and the reason names the cap", func(t *testing.T) {
		h := train(t)
		ev, reason, stop := h.gateWithPR(4)
		if !stop || ev.BranchUpdated || reason != basePreparationSlotsInUse {
			t.Fatalf("stop=%v updated=%v reason=%q, want %q", stop, ev.BranchUpdated, reason, basePreparationSlotsInUse)
		}
		if strings.Contains(reason, "#") || strings.Contains(reason, "preparation") {
			t.Fatalf("reason %q names a pull request or uses the retired term", reason)
		}
		// When the train's front merges, #4 is passed by nobody it is
		// unrelated to: the members of that train are older, so they lead.
		if !strings.HasPrefix(reason, basePreparationPrefix) || !branchUpdateLineReason(reason) {
			t.Fatalf("reason %q is not read as a wait for a branch update", reason)
		}
	})
	t.Run("skip_disjoint_refresh off: a base move outside its files still refreshes", func(t *testing.T) {
		h := train(t)
		h.c.requireCurrentBaseStrict = func(string) bool { return false }
		h.api.headSide = map[string]map[string]any{"main...head4": {
			"merge_base_commit": map[string]string{"sha": "mb4"}, "files": []map[string]string{{"filename": "file4.go"}}}}
		h.api.baseDelta["mb4...main"] = []*gh.CommitFile{{Filename: gh.Ptr("file9.go")}}
		if _, reason, stop := h.gateWithPR(4); !stop || reason != basePreparationSlotsInUse {
			t.Fatalf("with the switch off #4 must wait for a refresh: stop=%v reason=%q", stop, reason)
		}
		// Only the owner's explicit switch lets it merge as tested.
		h.policy.SkipDisjointRefresh = true
		if _, reason, stop := h.gateWithPR(4); stop {
			t.Fatalf("with the switch on a disjoint base move still held #4: %q", reason)
		}
		if h.api.updates[4] != 0 {
			t.Fatal("#4 was refreshed")
		}
	})
	t.Run("GitHub requires up-to-date branches: one per base tip, and the row says so", func(t *testing.T) {
		h := train(t)
		h.policy.MaxConcurrentRefreshes = 2
		h.policy.SkipDisjointRefresh = true
		h.c.branchUpdatePolicy = func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true} }
		h.c.memory().noteStrictBase("acme/widget", h.now)
		ev, reason, stop := h.gateWithPR(4)
		if !stop || ev.BranchUpdated || reason != basePreparationGitHubCurrent {
			t.Fatalf("stop=%v updated=%v reason=%q, want %q", stop, ev.BranchUpdated, reason, basePreparationGitHubCurrent)
		}
		if got := h.fronts(); !slices.Equal(got, []int{1}) {
			t.Fatalf("fronts = %v, want [1]", got)
		}
	})
}

// A pull request outside the front's merge train merges past a front that is
// green on its refresh; the train's own members keep their order. The front
// keeps its slot and is refreshed again, and after
// auto_merge.merge_train.front_max_passes such merges in a row it goes first.
func TestMergeTrainUnrelatedPullRequestMergesPastAGreenFront(t *testing.T) {
	// #1 fronts the train {1, 2} and is green on its refresh; #3 to #6 are
	// unrelated, current and ready.
	setup := func(t *testing.T) *drainHarness {
		h := newDrainHarness(t, 6)
		h.sameTrain(1, 2)
		h.gate(1)
		h.refreshLands(1)
		h.api.mu.Lock()
		for n := 3; n <= 6; n++ {
			h.api.behind[fmt.Sprintf("head%d", n)] = 0
		}
		h.api.mu.Unlock()
		return h
	}
	t.Run("unrelated merges, related waits, the front keeps its slot", func(t *testing.T) {
		h := setup(t)
		if _, reason, stop := h.gate(2); !stop || reason != preparationQueued(1) {
			t.Fatalf("the train's own member did not keep its place behind the front: %q stop=%v", reason, stop)
		}
		if _, reason, stop := h.gate(3); stop {
			t.Fatalf("unrelated, ready #3 was held behind the green front: %q", reason)
		}
		// Late in the front's window the unrelated one merges and moves the base.
		h.now = h.now.Add(DefaultMergeTrainFrontGreenWithin - time.Minute)
		h.merged(3)
		if got := h.fronts(); !slices.Equal(got, []int{1}) {
			t.Fatalf("fronts = %v: the passed front lost its slot", got)
		}
		if !strings.Contains(h.logs.String(), "merge train front passed by a pull request outside its train") || !strings.Contains(h.logs.String(), "passes=1") {
			t.Fatalf("the pass is not logged:\n%s", h.logs.String())
		}
		// The time the pass cost does not count against the front's window.
		h.now = h.now.Add(2 * time.Minute)
		if _, reason, _ := h.gate(2); reason != preparationQueued(1) {
			t.Fatalf("the passed front was sent to the back: %q", reason)
		}
		// It is refreshed again as the front, and its row says why.
		h.api.mu.Lock()
		h.api.behind[h.api.prs[1].GetHead().GetSHA()] = 1
		h.api.mu.Unlock()
		ev, reason, _ := h.gate(1)
		want := basePreparationPassedPrefix + "1/" + fmt.Sprint(DefaultMergeTrainFrontMaxPasses)
		if !ev.BranchUpdated || reason != want {
			t.Fatalf("second refresh of the front: updated=%v reason=%q, want %q", ev.BranchUpdated, reason, want)
		}
		if h.api.updates[1] != 2 || !slices.Equal(h.fronts(), []int{1}) {
			t.Fatalf("updates=%v fronts=%v", h.api.updates, h.fronts())
		}
		if !preparationKeepsOwner(reason, nil) || !branchUpdateLineReason(reason) {
			t.Fatalf("reason %q is not read as the front's own wait", reason)
		}
	})
	t.Run("the pass limit", func(t *testing.T) {
		h := setup(t)
		h.policy.FrontMaxPasses = 2
		for _, n := range []int{3, 4} {
			if _, reason, stop := h.gate(n); stop {
				t.Fatalf("#%d held inside the limit: %q", n, reason)
			}
			h.merged(n)
		}
		if _, reason, stop := h.gate(5); !stop || reason != preparationQueued(1) {
			t.Fatalf("a third unrelated merge passed a front already passed twice: %q stop=%v", reason, stop)
		}
		h.policy.FrontMaxPasses = 0 // no limit
		if _, reason, stop := h.gate(5); stop {
			t.Fatalf("with no limit #5 was held: %q", reason)
		}
	})
	if DefaultMergeTrainFrontMaxPasses != config.DefaultMergeTrainFrontMaxPasses || DefaultMergeTrainPolicy.FrontMaxPasses != DefaultMergeTrainFrontMaxPasses {
		t.Fatal("front_max_passes default drifted")
	}
}
