package automerge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The drain rules of hivecommons/hive#26258, at the queue that serializes a
// base's refreshes: the front yields at once when its head changes to one the
// hive's refresh does not explain and when it is not green on its current
// head within auto_merge.merge_train.front_green_within; a member that is not
// ready blocks nobody; only the front gets a new head; a stuck front never
// holds a ready member behind it.

// TestBasePreparationFrontYieldsOnHeadChange is the measured case of
// hivecommons/hive#26258: one owner whose head changed after it took the
// single refresh slot, and eighteen pull requests reading
// base-refresh:queued-behind#N behind it. The next evaluation selects an
// approved waiter as the front, and no waiter that is not the front gets a
// new head.
func TestBasePreparationFrontYieldsOnHeadChange(t *testing.T) {
	api, srv := newPreparationAPI(t)
	for n := 4; n <= 19; n++ {
		head := fmt.Sprintf("head%d", n)
		api.prs[n] = preparationPR(n, "main", head)
		api.behind[head] = 1
		api.files[n] = []*gh.CommitFile{{Filename: gh.Ptr(fmt.Sprintf("file%d.go", n))}}
	}
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	if _, _, _, err := preparationGate(c, 1, "main", "head1"); err != nil {
		t.Fatal(err)
	}
	if api.updates[1] != 1 {
		t.Fatalf("owner refresh: %v", api.updates)
	}
	for n := 2; n <= 19; n++ {
		if _, reason, stop, err := preparationGate(c, n, "main", fmt.Sprintf("head%d", n)); err != nil || !stop || reason != preparationQueued(1) {
			t.Fatalf("waiter %d: reason=%q stop=%v err=%v", n, reason, stop, err)
		}
	}
	// The owner's head changes to one the hive's recorded refresh does not
	// explain: an author's push, not the landed result of update-branch.
	api.prs[1].Head.SHA = gh.Ptr("pushed-by-author")
	// The next evaluation selects the oldest approved waiter as the front...
	if ev, reason, _, err := preparationGate(c, 2, "main", "head2"); err != nil || !ev.BranchUpdated || reason != basePreparationReady {
		t.Fatalf("successor after the front's head changed: %+v %q %v", ev, reason, err)
	}
	// ...and no waiter that is not the front gets a new head.
	for n, got := range api.updates {
		if (n == 1 || n == 2) && got != 1 || (n != 1 && n != 2) && got != 0 {
			t.Fatalf("updates = %v: non-front waiter got a new head", api.updates)
		}
	}
	// The yielded front keeps its ticket (marked not ready, on the head it
	// owes CI for) and blocks nobody: the next waiter queues behind the new
	// front, not behind it.
	snap, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil {
		t.Fatal(err)
	}
	if snap.Owner.Number != 2 {
		t.Fatalf("owner after yield = %d, want 2", snap.Owner.Number)
	}
	yielded := false
	for _, w := range snap.Waiters {
		if w.Number == 1 {
			yielded = true
			if !w.NotReady || w.Head != "pushed-by-author" {
				t.Fatalf("yielded front ticket = %+v", w)
			}
		}
	}
	if !yielded {
		t.Fatalf("yielded front lost its ticket: %+v", snap.Waiters)
	}
	if _, reason, stop, err := preparationGate(c, 3, "main", "head3"); err != nil || !stop || reason != preparationQueued(2) {
		t.Fatalf("waiter after yield: reason=%q stop=%v err=%v", reason, stop, err)
	}
}

// TestBasePreparationFrontYieldsWhenNotGreenWithin is rule 2's second
// trigger: a front whose refresh landed and whose CI runs longer than
// auto_merge.merge_train.front_green_within yields in the same evaluation;
// inside the bound it holds, because work in flight is not yanked.
func TestBasePreparationFrontYieldsWhenNotGreenWithin(t *testing.T) {
	api, srv := newPreparationAPI(t)
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	c.mergeTrainPolicy = func() MergeTrainPolicy {
		p := DefaultMergeTrainPolicy
		p.FrontGreenWithin = 10 * time.Minute
		return p
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	// The waiter shares the front's file, so the readiness-first pass that
	// lets a disjoint ready successor overtake a pending owner does not
	// apply: only the front-green window moves it.
	api.files[3] = []*gh.CommitFile{{Filename: gh.Ptr("file1.go")}}
	if _, _, _, err := preparationGate(c, 1, "main", "head1"); err != nil {
		t.Fatal(err)
	}
	if api.updates[1] != 1 {
		t.Fatalf("owner refresh: %v", api.updates)
	}
	// The hive's refresh lands and CI on the new head is still running.
	api.prs[1].Head.SHA = gh.Ptr("refreshed1")
	api.pending["refreshed1"] = true
	now = now.Add(time.Minute)
	if _, reason, stop, err := preparationGate(c, 3, "main", "head3"); err != nil || !stop || reason != preparationQueued(1) {
		t.Fatalf("waiter inside the bound: reason=%q stop=%v err=%v", reason, stop, err)
	}
	snap, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil {
		t.Fatal(err)
	}
	if snap.Owner.Number != 1 || snap.Owner.Head != "refreshed1" {
		t.Fatalf("front did not hold inside the bound: %+v", snap.Owner)
	}
	// Past the bound the front yields and the ready member behind it fronts
	// in the same evaluation.
	now = now.Add(11 * time.Minute)
	// The oldest ready waiter (3) fronts, in order; a younger one (2) does
	// not pass it.
	if ev, reason, _, err := preparationGate(c, 3, "main", "head3"); err != nil || !ev.BranchUpdated {
		t.Fatalf("successor past the bound: %+v %q %v", ev, reason, err)
	}
	if api.updates[1] != 1 || api.updates[2] != 0 || api.updates[3] != 1 {
		t.Fatalf("updates = %v", api.updates)
	}
	snap, err = c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil {
		t.Fatal(err)
	}
	if snap.Owner.Number != 3 {
		t.Fatalf("owner past the bound = %d, want 3", snap.Owner.Number)
	}
	yielded := false
	for _, w := range snap.Waiters {
		if w.Number == 1 {
			yielded = true
			if !w.NotReady || w.Head != "refreshed1" {
				t.Fatalf("yielded front ticket = %+v", w)
			}
		}
	}
	if !yielded {
		t.Fatalf("yielded front lost its ticket: %+v", snap.Waiters)
	}
}

// TestBasePreparationDrainGuarantee is the acceptance test of
// hivecommons/hive#26258: a train (both PRs touch the same file) with a
// stuck front and a ready member behind it merges the ready member on the
// next evaluation — the stuck front yields, the ready member fronts and
// refreshes in that evaluation, and merges on the following one while the
// front is still stuck.
func TestBasePreparationDrainGuarantee(t *testing.T) {
	api, srv := newPreparationAPI(t)
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	c.reviewGate = &ReviewGate{
		RequireApproval: func() bool { return true },
		Verdict: func(_ string, _ int, _ string) ReviewGateVerdict {
			return ReviewGateVerdict{Loaded: true, Found: true, Approved: true}
		},
	}
	// One train: both members change file1.go.
	api.files[2] = []*gh.CommitFile{{Filename: gh.Ptr("file1.go")}}
	if _, _, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 1, true); err != nil {
		t.Fatal(err)
	}
	if api.updates[1] != 1 {
		t.Fatalf("front refresh: %v", api.updates)
	}
	// The front goes stuck: its head changes to one the recorded refresh
	// does not explain, and CI on the new head never goes green.
	api.prs[1].Head.SHA = gh.Ptr("stuck-head")
	api.pending["stuck-head"] = true
	api.behind["stuck-head"] = 1
	ev, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if !ev.BranchUpdated || api.updates[2] != 1 {
		t.Fatalf("ready member did not front in the same evaluation: %+v %q updates=%v", ev, reason, api.updates)
	}
	if api.updates[1] != 1 {
		t.Fatalf("the stuck front was refreshed again: %v", api.updates)
	}
	// Its refresh lands green and current; the next evaluation merges it
	// while the front is still stuck.
	api.prs[2].Head.SHA = gh.Ptr("refreshed2")
	api.behind["refreshed2"] = 0
	ev, reason, err = c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if ev.MergeSHA == "" || reason != "" || api.merges[2] != 1 || api.merges[1] != 0 {
		t.Fatalf("ready member did not merge past the stuck front: %+v %q merges=%v", ev, reason, api.merges)
	}
}

// TestBasePreparationYieldedFrontReturnsWhenReady: the yielding member keeps
// its place in the order (ahead of a younger waiter) and fronts again once
// its lane re-admits it ready on the new head.
func TestBasePreparationYieldedFrontReturnsWhenReady(t *testing.T) {
	api, srv := newPreparationAPI(t)
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	if _, _, _, err := preparationGate(c, 1, "main", "head1"); err != nil {
		t.Fatal(err)
	}
	// Waiters enroll in arrival order: 2 ahead of 3.
	for _, n := range []int{2, 3} {
		if _, _, _, err := preparationGate(c, n, "main", fmt.Sprintf("head%d", n)); err != nil {
			t.Fatal(err)
		}
	}
	api.prs[1].Head.SHA = gh.Ptr("pushed-by-author")
	api.behind["pushed-by-author"] = 1
	// The front's head changed: it yields, and the next waiter in order
	// fronts in the same evaluation.
	if ev, _, _, err := preparationGate(c, 2, "main", "head2"); err != nil || !ev.BranchUpdated {
		t.Fatalf("next waiter after head change: %+v %v", ev, err)
	}
	if api.updates[2] != 1 {
		t.Fatalf("updates = %v, want the next waiter fronting", api.updates)
	}
	// The yielded member's CI goes green on the pushed head and its lane
	// re-admits it: it holds a selectable ticket again, queued behind the
	// acting front.
	if _, reason, stop, err := preparationGate(c, 1, "main", "pushed-by-author"); err != nil || !stop || reason != preparationQueued(2) {
		t.Fatalf("yielded member re-admission: reason=%q stop=%v err=%v", reason, stop, err)
	}
	// The acting front's term ends; the returned member — not the younger
	// waiter — is selected next, on the head it owes the refresh for.
	api.prs[2].State = gh.Ptr("closed")
	if ev, _, _, err := preparationGate(c, 1, "main", "pushed-by-author"); err != nil || !ev.BranchUpdated {
		t.Fatalf("returned member did not front again: %+v %v", ev, err)
	}
	if api.updates[1] != 2 || api.updates[3] != 0 {
		t.Fatalf("updates = %v, want the returned member refreshed again and the younger waiter untouched", api.updates)
	}
}

// TestMergeTrainAfterFrontMergeRefreshesOnlyIncomingFront is rule 3 of
// hivecommons/hive#26258: only the front gets a new head, so of the siblings
// a front merge leaves behind, only the incoming front (the next seat) is
// refreshed; the rest wait for their own turn as front instead of paying one
// refresh per merge ahead of them.
func TestMergeTrainAfterFrontMergeRefreshesOnlyIncomingFront(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	api := &mergeTrainAPI{
		files: map[int][]string{20: {"a.go"}, 21: {"a.go"}, 22: {"a.go"}, 23: {"a.go"}},
		state: map[int]string{20: "clean", 21: "clean", 22: "clean", 23: "clean"},
	}
	srv := newMergeTrainServer(t, api)
	defer srv.Close()
	c, _ := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	prs := []*gh.PullRequest{mtPR(20, t0, ""), mtPR(21, t0.Add(time.Minute), ""), mtPR(22, t0.Add(2*time.Minute), ""), mtPR(23, t0.Add(3*time.Minute), "")}
	mtReady(c, "self", prs...)
	plan := c.planMergeTrains(context.Background(), "self", "acme/widget", "acme", "widget", prs, func(*gh.PullRequest) string { return "" })
	if !plan.isFront(20) {
		t.Fatalf("front = %v", plan.groups)
	}
	// The front merged: every sibling is now behind.
	api.mu.Lock()
	api.state[21], api.state[22], api.state[23] = "behind", "behind", "behind"
	api.mu.Unlock()
	c.mergeTrainAfterFrontMerge(context.Background(), plan, 20)
	api.mu.Lock()
	updates := append([]int(nil), api.updates...)
	api.mu.Unlock()
	if !reflect.DeepEqual(updates, []int{21}) {
		t.Fatalf("update-branch on %v, want only the incoming front [21]", updates)
	}
}

// TestMergeTrainRefreshTurnCap is rule 6 of hivecommons/hive#26258: with the
// default cap of one refresh turn per base, the incoming front of a second
// train on the same base waits until the first turn frees (its holder merges
// or the front-green window expires) before it refreshes.
func TestMergeTrainRefreshTurnCap(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	api := &mergeTrainAPI{
		files: map[int][]string{30: {"a.go"}, 31: {"a.go"}, 40: {"b.go"}, 41: {"b.go"}},
		state: map[int]string{30: "clean", 31: "clean", 40: "clean", 41: "clean"},
	}
	srv := newMergeTrainServer(t, api)
	defer srv.Close()
	policy := DefaultMergeTrainPolicy
	policy.FrontGreenWithin = 10 * time.Minute
	c, _ := newMergeTrainEngine(t, srv.URL, policy, nil)
	clock := t0
	c.mergeTrainNow = func() time.Time { return clock }
	prs := []*gh.PullRequest{mtPR(30, t0, ""), mtPR(31, t0.Add(time.Minute), ""), mtPR(40, t0.Add(2*time.Minute), ""), mtPR(41, t0.Add(3*time.Minute), "")}
	mtReady(c, "self", prs...)
	plan := c.planMergeTrains(context.Background(), "self", "acme/widget", "acme", "widget", prs, func(*gh.PullRequest) string { return "" })
	if len(plan.groups) != 2 {
		t.Fatalf("trains = %v, want two disjoint trains", plan.groups)
	}
	// Both fronts merge in one pass; both incoming siblings are behind.
	api.mu.Lock()
	api.state[31], api.state[41] = "behind", "behind"
	api.mu.Unlock()
	c.mergeTrainAfterFrontMerge(context.Background(), plan, 30)
	c.mergeTrainAfterFrontMerge(context.Background(), plan, 40)
	api.mu.Lock()
	updates := append([]int(nil), api.updates...)
	api.mu.Unlock()
	if !reflect.DeepEqual(updates, []int{31}) {
		t.Fatalf("update-branch on %v, want only [31]: the second train's front must wait for a refresh turn", updates)
	}
	// The turn expires with the front-green window; the waiting front
	// refreshes then.
	clock = clock.Add(11 * time.Minute)
	c.mergeTrainAfterFrontMerge(context.Background(), plan, 40)
	api.mu.Lock()
	updates = append([]int(nil), api.updates...)
	api.mu.Unlock()
	if !reflect.DeepEqual(updates, []int{31, 41}) {
		t.Fatalf("update-branch on %v, want [31, 41] once the turn frees", updates)
	}
}

// TestMergeTrainSeatRerankInterval is rule 4 of hivecommons/hive#26258: a
// seat held at the same head longer than
// auto_merge.merge_train.rerank_interval re-ranks, so the order is re-read at
// least that often instead of resting on tenure alone.
func TestMergeTrainSeatRerankInterval(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	api := &mergeTrainAPI{
		files: map[int][]string{50: {"a.go"}, 51: {"a.go"}},
		state: map[int]string{50: "clean", 51: "clean"},
	}
	srv := newMergeTrainServer(t, api)
	defer srv.Close()
	policy := DefaultMergeTrainPolicy
	policy.RerankInterval = 10 * time.Minute
	c, _ := newMergeTrainEngine(t, srv.URL, policy, nil)
	clock := t0
	c.mergeTrainNow = func() time.Time { return clock }
	prs := []*gh.PullRequest{mtPR(50, t0, ""), mtPR(51, t0.Add(time.Minute), "")}
	mtReady(c, "self", prs...)
	plan := c.planMergeTrains(context.Background(), "self", "acme/widget", "acme", "widget", prs, func(*gh.PullRequest) string { return "" })
	if !plan.isFront(50) {
		t.Fatalf("front = %v", plan.groups)
	}
	seat, ok := c.mergeTrainSeatFor("self", "acme", "widget", 51)
	if !ok || !seat.since.Equal(t0) {
		t.Fatalf("seat = %+v ok=%v, want since %v", seat, ok, t0)
	}
	// Inside the interval the tenure holds.
	clock = clock.Add(9 * time.Minute)
	c.planMergeTrains(context.Background(), "self", "acme/widget", "acme", "widget", prs, func(*gh.PullRequest) string { return "" })
	if seat, _ = c.mergeTrainSeatFor("self", "acme", "widget", 51); !seat.since.Equal(t0) {
		t.Fatalf("seat re-ranked inside the interval: since=%v", seat.since)
	}
	// Past it the seat is re-taken and the order re-read.
	clock = clock.Add(2 * time.Minute)
	c.planMergeTrains(context.Background(), "self", "acme/widget", "acme", "widget", prs, func(*gh.PullRequest) string { return "" })
	if seat, _ = c.mergeTrainSeatFor("self", "acme", "widget", 51); !seat.since.Equal(clock) {
		t.Fatalf("seat not re-ranked past the interval: since=%v want %v", seat.since, clock)
	}
}

// TestCurrentBaseGateDisjointBaseDeltaSkip is rule 5 of
// hivecommons/hive#26258: behind auto_merge.merge_train.skip_disjoint_refresh
// (default off), a head behind only by commits that touch no file the PR
// changes counts as current and merges as tested instead of paying a full CI
// run for the refresh. The skip never applies where GitHub itself requires
// up-to-date branches, on a strictly listed repository, past the base-commit
// bound, or when the delta touches a build or dependency file; every
// unreadable or truncated comparison fails closed and refreshes.
func TestCurrentBaseGateDisjointBaseDeltaSkip(t *testing.T) {
	const head = "sha-head"
	const mergeBase = "sha-mergebase"
	fileList := func(names ...string) []map[string]any {
		out := make([]map[string]any, 0, len(names))
		for _, n := range names {
			out = append(out, map[string]any{"filename": n, "status": "modified"})
		}
		return out
	}
	pr := func(state string) *gh.PullRequest {
		return &gh.PullRequest{Number: gh.Ptr(7), State: gh.Ptr("open"), MergeableState: gh.Ptr(state),
			Head: &gh.PullRequestBranch{Ref: gh.Ptr("feat/7"), SHA: gh.Ptr(head)},
			Base: &gh.PullRequestBranch{Ref: gh.Ptr("main"), SHA: gh.Ptr("base1")}}
	}
	cases := []struct {
		name         string
		skip         bool
		strict       bool
		ghBehind     bool
		behindBy     int
		headFiles    []map[string]any
		baseFiles    []map[string]any
		wantStop     bool
		wantReason   string
		wantCompares int
		wantUpdates  int
	}{
		{name: "default off still refreshes", behindBy: 2, headFiles: fileList("pkg/a.go"), baseFiles: fileList("pkg/b.go"), wantStop: true, wantReason: basePreparationReady, wantCompares: 2, wantUpdates: 1},
		{name: "disjoint delta merges as tested", skip: true, behindBy: 2, headFiles: fileList("pkg/a.go"), baseFiles: fileList("pkg/b.go", "docs/guide.md"), wantCompares: 3},
		{name: "delta touching a PR file refreshes", skip: true, behindBy: 2, headFiles: fileList("pkg/a.go"), baseFiles: fileList("pkg/a.go", "pkg/b.go"), wantStop: true, wantReason: basePreparationReady, wantCompares: 3, wantUpdates: 1},
		{name: "delta touching a dependency file refreshes", skip: true, behindBy: 2, headFiles: fileList("pkg/a.go"), baseFiles: fileList("go.mod", "go.sum"), wantStop: true, wantReason: basePreparationReady, wantCompares: 3, wantUpdates: 1},
		{name: "delta touching a workflow refreshes", skip: true, behindBy: 1, headFiles: fileList("pkg/a.go"), baseFiles: fileList(".github/workflows/ci.yml"), wantStop: true, wantReason: basePreparationReady, wantCompares: 3, wantUpdates: 1},
		{name: "base-commit bound refreshes", skip: true, behindBy: skipDisjointMaxBaseCommits + 1, headFiles: fileList("pkg/a.go"), baseFiles: fileList("pkg/b.go"), wantStop: true, wantReason: basePreparationReady, wantCompares: 2, wantUpdates: 1},
		{name: "GitHub-required up-to-date refreshes", skip: true, ghBehind: true, behindBy: 2, headFiles: fileList("pkg/a.go"), baseFiles: fileList("pkg/b.go"), wantStop: true, wantReason: basePreparationReady, wantCompares: 2, wantUpdates: 1},
		{name: "strictly listed repository refreshes", skip: true, strict: true, behindBy: 2, headFiles: fileList("pkg/a.go"), baseFiles: fileList("pkg/b.go"), wantStop: true, wantReason: basePreparationReady, wantCompares: 2, wantUpdates: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			compares, updates := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "head": map[string]string{"sha": head, "ref": "feat/7"}, "base": map[string]string{"ref": "main", "sha": "base1"}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/compare/main..."+head:
					compares++
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "diverged", "behind_by": tc.behindBy, "ahead_by": 1, "files": tc.headFiles, "merge_base_commit": map[string]string{"sha": mergeBase}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/compare/"+mergeBase+"...main":
					compares++
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "ahead", "behind_by": 0, "ahead_by": tc.behindBy, "total_commits": tc.behindBy, "files": tc.baseFiles})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
					_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]string{"sha": "base1"}})
				case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widget/pulls/7/update-branch":
					updates++
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"message":"Updating pull request branch."}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			c := newAutoMergeSweepClient(srv.URL)
			c.basePreparation = NewBasePreparationStore("")
			c.requireCurrentBase = func(repo string) bool { return strings.EqualFold(repo, "acme/widget") }
			if tc.strict {
				c.requireCurrentBaseStrict = func(string) bool { return true }
			}
			if tc.skip {
				c.mergeTrainPolicy = func() MergeTrainPolicy {
					p := DefaultMergeTrainPolicy
					p.SkipDisjointRefresh = true
					return p
				}
			}
			state := "clean"
			if tc.ghBehind {
				state = "behind"
			}
			_, reason, stop, err := c.currentBaseGate(context.Background(), "acme/widget", "acme", "widget", 7, "main", head, true, "behind", pr(state))
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if stop != tc.wantStop || reason != tc.wantReason {
				t.Fatalf("stop, reason = %v, %q; want %v, %q", stop, reason, tc.wantStop, tc.wantReason)
			}
			mu.Lock()
			defer mu.Unlock()
			if compares != tc.wantCompares || updates != tc.wantUpdates {
				t.Fatalf("compares, updates = %d, %d; want %d, %d", compares, updates, tc.wantCompares, tc.wantUpdates)
			}
		})
	}
}
