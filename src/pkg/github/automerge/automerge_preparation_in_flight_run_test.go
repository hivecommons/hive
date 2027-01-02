package automerge

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// A front that is green and approved and only waits for a workflow run the
// merge gate still holds on its head — an advisory one, or one the gate
// cannot prove advisory — lets a ready pull request have the refresh slot,
// when that one's merge leaves the front as tested. The merge gate still
// holds the front.
func TestInFlightRunDoesNotHoldTheRefreshSlot(t *testing.T) {
	const front = "refreshed1"
	started := time.Now().Add(-5 * time.Minute)
	const suite = 12
	run := func(status, conclusion string) map[string]any {
		return ciRunWithSuite(1, 9, "Mutation (advisory)", front, "pull_request", status, conclusion, started, time.Minute, suite)
	}
	running := run("in_progress", "")
	// A run the gate classifies required (its check is in the declared
	// required set) holds without the advisory bound; the rule passes the
	// slot for it too, because the gate — not the slot — is what waits.
	requiredRunning := ciRunWithSuite(2, 10, "build-all", front, "pull_request", "in_progress", "", started, time.Minute, suite)
	for _, tc := range []struct {
		name         string
		skipDisjoint bool
		run          map[string]any
		checks       map[int64][]string
		change       func(t *testing.T, api *preparationAPI, c *Engine)
		frontLane    string
		frontUnready bool
		want         bool
	}{
		{name: "advisory run in flight", skipDisjoint: true, run: running, want: true},
		{name: "a run the gate cannot prove advisory", skipDisjoint: true, run: requiredRunning,
			checks: map[int64][]string{suite: {"build"}}, want: true},
		{name: "the other pull request mentions more issues", skipDisjoint: true, run: running, want: true,
			change: func(_ *testing.T, api *preparationAPI, _ *Engine) {
				api.prs[2].Body = gh.Ptr("Fixes #102\n\nSplit out of #77.")
			}},
		{name: "the other pull request is not green", skipDisjoint: true, run: running,
			change: func(_ *testing.T, api *preparationAPI, _ *Engine) { api.pending["head2"] = true }},
		{name: "a merge would make the front stale", run: running},
		{name: "nothing in flight: the front merges now", skipDisjoint: true, run: run("completed", "success")},
		{name: "a failed run is not a wait", skipDisjoint: true, run: run("completed", "failure")},
		{name: "a build file disturbs the front", skipDisjoint: true, run: running,
			change: func(_ *testing.T, api *preparationAPI, _ *Engine) { setPreparationChangedFiles(api, 2, "go.mod") }},
		{name: "a shared file", skipDisjoint: true, run: running,
			change: func(_ *testing.T, api *preparationAPI, _ *Engine) { setPreparationChangedFiles(api, 2, "file1.go") }},
		{name: "the front's CI evidence is missing", skipDisjoint: true, run: running, frontUnready: true,
			change: func(_ *testing.T, api *preparationAPI, _ *Engine) { api.missing[front] = true }},
		{name: "the front is in the contributor lane", skipDisjoint: true, run: running, frontUnready: true, frontLane: stageLaneContributor,
			change: func(t *testing.T, _ *preparationAPI, c *Engine) {
				if err := c.preparationStore().change(preparationKey("acme", "widget", "main"), func(st *basePreparation) error {
					st.Owner.Lane = stageLaneContributor
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, c, _ := readinessFixture(t, false)
			api.pending[front] = false
			if tc.change != nil {
				tc.change(t, api, c)
			}
			policy := DefaultMergeTrainPolicy
			policy.SkipDisjointRefresh = tc.skipDisjoint
			c.requireCurrentBaseStrict = nil
			c.mergeTrainPolicy = func() MergeTrainPolicy { return policy }
			enableCIAwareness(c, testCIAwarenessPolicy())
			c.ciAwarenessCache.heads = map[string]ciHeadRunsEntry{
				"acme/widget@" + front + "|" + api.prs[1].GetHead().GetRef(): {runs: decodeCIRuns(t, tc.run), at: c.clock()},
			}
			checks := tc.checks
			if checks == nil {
				checks = map[int64][]string{suite: {"mutation"}}
			}
			c.ciAwarenessCache.checks = map[string]ciHeadChecksEntry{
				"acme/widget@" + front + "|checks": {checks: ciCheckInventory(checks), at: c.clock()},
			}
			lane := tc.frontLane
			if lane == "" {
				lane = stageLaneSelf
			}
			ready, known := c.preparationReadiness(context.Background(), "acme", "widget", api.prs[1], lane)
			if tc.frontUnready {
				// The front-side guard the rule reads: a front whose readiness
				// is unknown, be it missing evidence or a lane without a
				// readiness reading, is not passed.
				if ready || known {
					t.Fatalf("the front must not be ready here: ready=%v known=%v", ready, known)
				}
			} else if !ready || !known {
				t.Fatalf("the front must be green and approved: ready=%v known=%v", ready, known)
			}

			ev, reason, _, err := preparationGate(c, 2, "main", "head2")
			if err != nil || ev.BranchUpdated != tc.want {
				t.Fatalf("slot given = %v (%q, %v), want %v", ev.BranchUpdated, reason, err, tc.want)
			}
			st, err := c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
			if err != nil {
				t.Fatal(err)
			}
			if !tc.want {
				if st.Owner.Number != 1 {
					t.Fatalf("front lost the slot: %+v", st)
				}
				return
			}
			if st.Owner.Number != 2 || len(st.Waiters) != 1 || st.Waiters[0].Number != 1 || !st.Waiters[0].Yielded {
				t.Fatalf("the front must keep its place in line: %+v", st)
			}
			if held, err := c.ciAwarenessMergeGate(context.Background(), "acme", "widget", api.prs[1], front); err != nil || held == "" {
				t.Fatalf("the merge gate must still hold the front: %q %v", held, err)
			}
		})
	}
}
