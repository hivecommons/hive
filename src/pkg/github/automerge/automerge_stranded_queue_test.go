package automerge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// strandedStageFixture is hivecommons/hive#26371 on 2026-12-23: pull requests
// 2 and 3, the hive's own, were recorded as queued behind #1. Their lane is
// refused the destination guard on this pass, which is no opinion.
func strandedStageFixture(t *testing.T) (*stageAPI, *Engine, *stagelabels.Store, func() []string) {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	t.Cleanup(closeAPI)
	clock := &contributorLaneClock{at: time.Date(2026, 12, 23, 2, 15, 0, 0, time.UTC)}
	e, _, store := newStageEngine(t, apiURLOf(t, api), clock)
	e.requireCurrentBase = func(string) bool { return true }
	e.basePreparation = NewBasePreparationStore("")
	e.preparationOwnerTurns = &preparationOwnerTurns{}
	for _, n := range []int{2, 3} {
		store.ObserveHead(stageKey("acme", "widget", n), "sha", stagelabels.ReviewPending, preparationQueued(1))
	}
	pass := func() []string {
		t.Helper()
		for _, n := range []int{2, 3} {
			pr := stagePR(n, stagelabels.ReviewPending.Label(), "role/trusted", "author/hive")
			pr.Base = &gh.PullRequestBranch{Ref: gh.Ptr("main")}
			pr.State = gh.Ptr("open")
			e.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", pr, basePreparationPrefix+"merge-guard", false, errors.New("busy"))
		}
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
		var reasons []string
		for _, n := range []int{2, 3} {
			rec, _ := store.Get(stageKey("acme", "widget", n))
			if rec.Stage != stagelabels.ReviewPending {
				t.Fatalf("#%d moved to %v: only the reason may change", n, rec.Stage)
			}
			reasons = append(reasons, rec.Reason)
		}
		return reasons
	}
	return api, e, store, pass
}

func setPreparationState(t *testing.T, c *Engine, st basePreparation) {
	t.Helper()
	if err := c.preparationStore().change(preparationKey("acme", "widget", "main"), func(cur *basePreparation) error {
		*cur = st
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The front merges, and the next stage pass leaves no record naming it even
// though the lane had no opinion on the pull requests behind it.
func TestStagePassLeavesNoRecordBehindAMergedFront(t *testing.T) {
	_, e, _, pass := strandedStageFixture(t)
	setPreparationState(t, e, basePreparation{Owner: preparationCandidate{Number: 1, Head: "head1", Lane: stageLaneTrusted, Since: e.now()}})
	e.preparationOwnerTurns.claim(preparationKey("acme", "widget", "main")+"|front-open", e.now(), time.Minute)
	if got := pass(); !slices.Equal(got, []string{preparationQueued(1), preparationQueued(1)}) {
		t.Fatalf("while #1 holds the slot: %v", got)
	}
	setPreparationState(t, e, basePreparation{}) // #1 merged: its lane released the slot
	if got := pass(); !slices.Equal(got, []string{basePreparationFrontLeft, basePreparationFrontLeft}) {
		t.Fatalf("after the front merged: %v, want %s", got, basePreparationFrontLeft)
	}
	setPreparationState(t, e, basePreparation{Owner: preparationCandidate{Number: 3, Head: "sha", Lane: stageLaneSelf, Since: e.now()}})
	if got := pass(); !slices.Equal(got, []string{preparationQueued(3), basePreparationReady}) {
		t.Fatalf("with #3 the new front: %v", got)
	}
}

// A front merged by something that is not one of the hive's lanes (Tide, a
// person) is never settled by a lane. The stage pass asks GitHub.
func TestStagePassReleasesAFrontMergedOutsideTheLanes(t *testing.T) {
	api, e, _, pass := strandedStageFixture(t)
	api.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/1" {
			return false
		}
		pr := preparationPR(1, "main", "head1")
		pr.State, pr.Merged = gh.Ptr("closed"), gh.Ptr(true)
		_ = json.NewEncoder(w).Encode(pr)
		return true
	}
	setPreparationState(t, e, basePreparation{Owner: preparationCandidate{Number: 1, Head: "head1", Lane: stageLaneTrusted, Since: e.now()}})
	if got := pass(); !slices.Equal(got, []string{basePreparationFrontLeft, basePreparationFrontLeft}) {
		t.Fatalf("records = %v, want the closed front gone", got)
	}
	st, err := e.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || st.Owner.Number != 0 {
		t.Fatalf("closed front still holds the slot: %+v %v", st.Owner, err)
	}
}

// strandedTurnFixture is three hive pull requests recorded behind #9, which is
// gone, with no front on the base.
func strandedTurnFixture(t *testing.T) (*preparationAPI, *Engine, []*gh.PullRequest) {
	t.Helper()
	api, srv := newPreparationAPI(t)
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	c.requiredChecksForRepo = func(string) (map[string]bool, bool) { return map[string]bool{"build": true}, true }
	c.preparationOwnerTurns = &preparationOwnerTurns{}
	c.stageStore = stagelabels.NewStore("", c.now)
	policy := DefaultMergeTrainPolicy
	c.mergeTrainPolicy = func() MergeTrainPolicy { return policy }
	c.branchUpdatePolicy = func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true} }
	for n := 1; n <= 3; n++ {
		c.stageStore.ObserveHead(stageKey("acme", "widget", n), api.prs[n].GetHead().GetSHA(), stagelabels.ReviewPending, preparationQueued(9))
	}
	// GitHub lists newest first.
	return api, c, []*gh.PullRequest{api.prs[3], api.prs[2], api.prs[1]}
}

// Another lane's full pass evaluates the stranded pull requests on their own
// lane: the oldest takes the free seat and the rest line up behind it.
func TestStrandedPullRequestsGetTheirTurn(t *testing.T) {
	api, c, prs := strandedTurnFixture(t)
	result := &AutoMergeSweepResult{}
	c.givePreparationOwnersTheirTurn(context.Background(), stageLaneTrusted, AutoMergeSweepOptions{SelfAuthoredLaneActive: true}, result, DefaultAutoMergeSweepMaxMerges, "acme", "widget", prs)
	st, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || st.Owner.Number != 1 {
		t.Fatalf("front = #%d, %v, want the oldest, #1", st.Owner.Number, err)
	}
	if len(st.Waiters) != 2 || st.Waiters[0].Number != 2 || st.Waiters[1].Number != 3 {
		t.Fatalf("line behind the front = %+v, want #2 then #3", st.Waiters)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.updates[1] != 1 || api.updates[2] != 0 || api.updates[3] != 0 {
		t.Fatalf("refreshes = %v, want only the front's", api.updates)
	}
}

func TestStrandedTurnsAreBoundedOldestFirst(t *testing.T) {
	_, c, prs := strandedTurnFixture(t)
	policy := DefaultMergeTrainPolicy
	c.mergeTrainPolicy = func() MergeTrainPolicy { return policy }
	turn := func() []int {
		targets := SweepTargets{}
		c.addStrandedQueueTurns(targets, "acme", "widget", prs)
		return targets.Numbers("acme/widget")
	}
	if policy.RequeueTurnsPerPass = 0; len(turn()) != 0 {
		t.Fatal("0 is off")
	}
	policy.RequeueTurnsPerPass = 2
	if got := turn(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("first pass = %v, want the two oldest", got)
	}
	if got := turn(); !slices.Equal(got, []int{3}) {
		t.Fatalf("second pass inside the interval = %v, want the one not yet evaluated", got)
	}
	// One whose front still holds the slot is not stranded.
	c.preparationOwnerTurns = &preparationOwnerTurns{}
	setPreparationState(t, c, basePreparation{Owner: preparationCandidate{Number: 1, Head: "head1"}})
	c.stageStore.ObserveHead(stageKey("acme", "widget", 2), "head2", stagelabels.ReviewPending, preparationQueued(1))
	if got := turn(); slices.Contains(got, 2) {
		t.Fatalf("turns = %v: #2 waits behind a front that is still there", got)
	}
}

// A turn waits for a guard another evaluation holds for a moment.
func TestStrandedTurnWaitsForTheDestinationGuard(t *testing.T) {
	_, c, _ := strandedTurnFixture(t)
	c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll = 5*time.Second, time.Millisecond
	_, release, err := hgithub.AcquireDestinationMerge(context.Background(), destinationDirectory(c), "acme/widget", "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.acquireDestinationMerge(context.Background(), "acme", "widget", 2); !errors.Is(err, hgithub.ErrDestinationMergeBusy) {
		t.Fatalf("without a turn: %v, want busy at once", err)
	}
	time.AfterFunc(20*time.Millisecond, release)
	_, unlock, err := c.acquireDestinationMerge(c.withGuardWait(context.Background()), "acme", "widget", 2)
	if err != nil {
		t.Fatalf("on its turn: %v, want the guard once it is free", err)
	}
	unlock()
}
