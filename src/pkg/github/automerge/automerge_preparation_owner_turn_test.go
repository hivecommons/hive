package automerge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// readyOwnerFixture is hivecommons/hive#26008 at 08:12 UTC on 2026-12-22: the
// App-authored PR 1 owns preparation of the destination on the self-authored
// lane, its refresh landed (head1 -> refreshed1), every check on the refreshed
// head is green, the approving verdict covers it and it contains the base tip.
// PR 2 is #26009: current, green, approved, and held behind the owner.
func readyOwnerFixture(t *testing.T) (*preparationAPI, *Engine) {
	t.Helper()
	api, c, _ := readinessFixture(t, false)
	api.mu.Lock()
	api.pending["refreshed1"] = false
	api.behind["refreshed1"] = 0
	api.behind["head2"] = 0
	api.mu.Unlock()
	c.preparationOwnerTurns = &preparationOwnerTurns{}
	return api, c
}

func mergedNumbers(events []AutoMergeSweepEvent) []int {
	out := make([]int, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.Number)
	}
	return out
}

// TestPreparationReadyOwnerMergesOnAnotherLanesPass pins the invariant of
// hivecommons/hive#26044: a pass of the lane that holds a successor behind a
// green, reviewed App-authored owner also evaluates that owner on its own
// lane, so the owner merges in that pass instead of waiting for the next
// self-authored full pass while the hold runs out.
func TestPreparationReadyOwnerMergesOnAnotherLanesPass(t *testing.T) {
	api, c := readyOwnerFixture(t)
	var logs bytes.Buffer
	c.logger = slog.New(slog.NewTextHandler(&logs, nil))

	// The trusted-author lane reaches the successor first and holds it: it
	// is in the owner's merge train (they change the same file). A pull
	// request outside the train is no longer held (hivecommons/hive#26258).
	setPreparationChangedFiles(api, 2, "file1.go")
	if _, reason, stop, err := preparationGate(c, 2, "main", "head2"); err != nil || !stop || reason != preparationQueued(1) {
		t.Fatalf("successor not held behind the ready owner: %q stop=%v err=%v", reason, stop, err)
	}
	var audited []int
	opts := AutoMergeSweepOptions{SelfAuthoredLaneActive: true, Audit: func(ev AutoMergeSweepEvent) { audited = append(audited, ev.Number) }}
	result := &AutoMergeSweepResult{}
	c.givePreparationOwnersTheirTurn(context.Background(), stageLaneTrusted, opts, result, DefaultAutoMergeSweepMaxMerges, "acme", "widget", []*gh.PullRequest{api.prs[2]})

	api.mu.Lock()
	merges, updates := api.merges[1], api.updates[1]
	otherMerges := api.merges[2] + api.merges[3]
	api.mu.Unlock()
	if merges != 1 {
		t.Fatalf("ready owner did not merge on the other lane's pass: merges=%d logs=%s", merges, logs.String())
	}
	if updates != 1 {
		t.Fatalf("owner refreshed again instead of merging: updates=%d", updates)
	}
	if otherMerges != 0 {
		t.Fatalf("the turn evaluated a PR that is not the owner: %d merges", otherMerges)
	}
	if got := mergedNumbers(result.Merged); len(got) != 1 || got[0] != 1 {
		t.Fatalf("owner's merge not counted against the calling lane's budget: %v", got)
	}
	if len(audited) != 1 || audited[0] != 1 {
		t.Fatalf("owner's merge did not reach the calling lane's audit hook: %v", audited)
	}
	if !strings.Contains(logs.String(), "automerge base preparation owner given its turn") || !strings.Contains(logs.String(), "from_lane="+stageLaneTrusted) {
		t.Fatalf("the turn is not visible in the log: %s", logs.String())
	}
	st, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
	if err != nil || st.Owner.Number != 0 {
		t.Fatalf("merged owner still holds the destination: %+v %v", st.Owner, err)
	}
}

// TestPreparationOwnerTurnGoesThroughItsOwnLanesGates: the turn changes when
// the owner is looked at, never whether it may merge. An owner whose CI is
// still running on the refreshed head (#26008 between 07:55 and 08:06) is
// evaluated and left alone.
func TestPreparationOwnerTurnGoesThroughItsOwnLanesGates(t *testing.T) {
	api, c := readyOwnerFixture(t)
	api.mu.Lock()
	api.pending["refreshed1"] = true
	api.mu.Unlock()
	result := &AutoMergeSweepResult{}
	c.givePreparationOwnersTheirTurn(context.Background(), stageLaneContributor, AutoMergeSweepOptions{SelfAuthoredLaneActive: true}, result, DefaultAutoMergeSweepMaxMerges, "acme", "widget", []*gh.PullRequest{api.prs[2]})
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.merges[1] != 0 || len(result.Merged) != 0 {
		t.Fatalf("owner with pending CI merged on its turn: merges=%d result=%v", api.merges[1], mergedNumbers(result.Merged))
	}
	if api.updates[1] != 1 {
		t.Fatalf("owner with pending CI was refreshed again: updates=%d", api.updates[1])
	}
}

// TestPreparationOwnerTurnDoesNothingWithoutAuthorityOrBudget: a hive whose
// self-authored lane is off, a spent merge budget and a nil result run
// nothing and do not use up the owner's next turn.
func TestPreparationOwnerTurnDoesNothingWithoutAuthorityOrBudget(t *testing.T) {
	spent := &AutoMergeSweepResult{Merged: []AutoMergeSweepEvent{{Number: 9}}}
	cases := []struct {
		name      string
		opts      AutoMergeSweepOptions
		result    *AutoMergeSweepResult
		maxMerges int
	}{
		{name: "self-authored lane off", opts: AutoMergeSweepOptions{}, result: &AutoMergeSweepResult{}, maxMerges: DefaultAutoMergeSweepMaxMerges},
		{name: "merge budget spent", opts: AutoMergeSweepOptions{SelfAuthoredLaneActive: true}, result: spent, maxMerges: 1},
		{name: "no result to add to", opts: AutoMergeSweepOptions{SelfAuthoredLaneActive: true}, maxMerges: DefaultAutoMergeSweepMaxMerges},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, c := readyOwnerFixture(t)
			before := 0
			if tc.result != nil {
				before = len(tc.result.Merged)
			}
			c.givePreparationOwnersTheirTurn(context.Background(), stageLaneTrusted, tc.opts, tc.result, tc.maxMerges, "acme", "widget", []*gh.PullRequest{api.prs[2]})
			api.mu.Lock()
			merges := api.merges[1]
			api.mu.Unlock()
			if merges != 0 {
				t.Fatalf("owner merged without authority or budget: merges=%d", merges)
			}
			if tc.result != nil && len(tc.result.Merged) != before {
				t.Fatalf("result changed: %v", mergedNumbers(tc.result.Merged))
			}
			if got := c.preparationOwnerTurnTargets("acme", "widget", []*gh.PullRequest{api.prs[2]}); len(got.Numbers("acme/widget")) != 1 {
				t.Fatalf("a turn that did not run used up the owner's next one: %v", got)
			}
		})
	}
}

// TestPreparationOwnerTurnTargets pins who is given a turn: only the
// self-authored owner of a destination the listed PRs target, and at most
// once per preparationOwnerTurnMinInterval.
func TestPreparationOwnerTurnTargets(t *testing.T) {
	listed := func(api *preparationAPI) []*gh.PullRequest {
		return []*gh.PullRequest{api.prs[3], api.prs[2], nil}
	}
	t.Run("self-authored owner is named once per interval", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		now := time.Now()
		c.now = func() time.Time { return now }
		if got := c.preparationOwnerTurnTargets("acme", "widget", listed(api)).Numbers("acme/widget"); len(got) != 1 || got[0] != 1 {
			t.Fatalf("owner not named: %v", got)
		}
		now = now.Add(preparationOwnerTurnMinInterval - time.Second)
		if got := c.preparationOwnerTurnTargets("acme", "widget", listed(api)); len(got) != 0 {
			t.Fatalf("owner named again inside the minimum interval: %v", got)
		}
		now = now.Add(time.Second)
		if got := c.preparationOwnerTurnTargets("acme", "widget", listed(api)).Numbers("acme/widget"); len(got) != 1 || got[0] != 1 {
			t.Fatalf("owner not named again once the interval passed: %v", got)
		}
	})
	t.Run("owner on another lane is left to that lane", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		key := preparationKey("acme", "widget", "main")
		if err := c.preparationStore().change(key, func(st *basePreparation) error {
			st.Owner.Lane = stageLaneTrusted
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := c.preparationOwnerTurnTargets("acme", "widget", listed(api)); len(got) != 0 {
			t.Fatalf("trusted-author owner named for a self-authored turn: %v", got)
		}
	})
	t.Run("destination without an owner names nothing", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		if err := c.preparationStore().change(preparationKey("acme", "widget", "main"), func(st *basePreparation) error {
			st.Owner = preparationCandidate{}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := c.preparationOwnerTurnTargets("acme", "widget", listed(api)); len(got) != 0 {
			t.Fatalf("named a PR with no owner recorded: %v", got)
		}
	})
	t.Run("owner of a destination nothing listed targets is not named", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		other := []*gh.PullRequest{preparationPR(7, "release", "head7"), {Number: gh.Ptr(8)}}
		if got := c.preparationOwnerTurnTargets("acme", "widget", other); len(got) != 0 {
			t.Fatalf("owner of main named from PRs that target release: %v", got)
		}
		if got := c.preparationOwnerTurnTargets("acme", "widget", listed(api)).Numbers("acme/widget"); len(got) != 1 {
			t.Fatalf("the unrelated pass used up the owner's turn: %v", got)
		}
	})
	t.Run("current-base gate off names nothing", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		c.requireCurrentBase = func(string) bool { return false }
		if got := c.preparationOwnerTurnTargets("acme", "widget", listed(api)); got != nil {
			t.Fatalf("named an owner on a repo without the current-base gate: %v", got)
		}
	})
}

// TestPreparationOwnerWaitsForBusyDestinationGuard pins the second half of
// hivecommons/hive#26044. At 08:30:37 UTC the self-authored pass reached
// #26008 while the contributor lane held the destination guard for the two
// seconds it took to evaluate another PR, and the owner's only evaluation in
// 35 minutes was dropped. The owner now waits for the guard; every other PR
// still fails at once, as TestPreparationSweepAndRelayShareDestinationGuard
// requires.
func TestPreparationOwnerWaitsForBusyDestinationGuard(t *testing.T) {
	const testPoll = 5 * time.Millisecond
	const testWait = 2 * time.Second
	hold := func(t *testing.T) func() {
		t.Helper()
		_, release, err := hgithub.AcquireDestinationMerge(context.Background(), "", "acme/widget", "main")
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	t.Run("owner takes its turn once the guard is free", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll = testWait, testPoll
		release := hold(t)
		released := make(chan struct{})
		// The other lane finishes its evaluation a few polls into the wait.
		time.AfterFunc(10*testPoll, func() {
			defer close(released)
			release()
		})
		_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 1, true)
		<-released
		if err != nil || reason != "" {
			t.Fatalf("owner did not merge after the guard was released: %q %v", reason, err)
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		if api.merges[1] != 1 {
			t.Fatalf("owner merges=%d", api.merges[1])
		}
	})
	t.Run("a PR that is not the owner still fails at once", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll = time.Hour, testPoll
		defer hold(t)()
		done := make(chan error, 1)
		go func() {
			_, _, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 2, true)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, hgithub.ErrDestinationMergeBusy) {
				t.Fatalf("non-owner did not report the busy guard: %v", err)
			}
		case <-time.After(testWait):
			t.Fatal("a PR that is not the owner waited for the destination guard")
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		if api.merges[2] != 0 || api.updates[2] != 0 {
			t.Fatalf("guard allowed mutation: merges=%v updates=%v", api.merges, api.updates)
		}
	})
	t.Run("owner gives up after the bounded wait and says so", func(t *testing.T) {
		api, c := readyOwnerFixture(t)
		c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll = 10*testPoll, testPoll
		var logs bytes.Buffer
		c.logger = slog.New(slog.NewTextHandler(&logs, nil))
		defer hold(t)()
		for attempt := 1; attempt <= 2; attempt++ {
			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 1, true)
			if !errors.Is(err, hgithub.ErrDestinationMergeBusy) || reason != basePreparationPrefix+"merge-guard" {
				t.Fatalf("attempt %d: owner escaped a guard that stayed busy: %q %v", attempt, reason, err)
			}
			if got := strings.Count(logs.String(), "automerge base preparation owner lost its turn to the destination guard"); got != attempt {
				t.Fatalf("attempt %d: lost turn logged %d times: %s", attempt, got, logs.String())
			}
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		if api.merges[1] != 0 {
			t.Fatalf("owner merged without the guard: %d", api.merges[1])
		}
	})
	t.Run("a cancelled sweep stops waiting", func(t *testing.T) {
		_, c := readyOwnerFixture(t)
		// Neither timer can fire, so only the cancelled context ends the wait.
		c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll = time.Hour, time.Hour
		defer hold(t)()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := make(chan error, 1)
		go func() {
			_, unlock, err := c.waitDestinationMergeForOwner(ctx, "acme", "widget", "main", 1)
			if unlock != nil {
				unlock()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled wait returned %v", err)
			}
		case <-time.After(testWait):
			t.Fatal("owner kept waiting after its sweep was cancelled")
		}
	})
}
