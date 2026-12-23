package review

import (
	"testing"
	"time"
)

// The resident fixer yields to the one-fixer rule (hivecommons/hive#26253):
// a PR a lane worker or a relay is fixing right now gets no fix kick this
// cycle, the exclusion names who holds it, and it is retryable backpressure
// (no attempt spent, no pending row, no human hold), so the fix is planned
// again once the other channel lets go.

// TestDispatchFixYieldsToHeldWorker is the core: held means no kick, an
// exclusion naming the holder, and a free re-plan next cycle.
func TestDispatchFixYieldsToHeldWorker(t *testing.T) {
	pr := dispatchPR("sha1")
	opts := fixGateOpts(false)
	opts.FixerHeld = func(repo string, number int) (string, bool) {
		if repo != "acme/hive" || number != 7 {
			t.Fatalf("FixerHeld asked for %s#%d, want acme/hive#7", repo, number)
		}
		return "alice#farm-w1", true
	}
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, DispatchState{}, opts)
	if len(plan.FixKicks) != 0 {
		t.Fatalf("fix kick dispatched for a PR a lane worker holds: %+v", plan.FixKicks)
	}
	if len(plan.State.Fixes) != 0 {
		t.Fatalf("a held PR must not gain a pending fix row: %+v", plan.State.Fixes)
	}
	if len(plan.State.Human) != 0 {
		t.Fatalf("yielding is backpressure, not a human hold: %+v", plan.State.Human)
	}
	if len(plan.FixExclusions) != 1 {
		t.Fatalf("fix exclusions = %+v, want one", plan.FixExclusions)
	}
	x := plan.FixExclusions[0]
	if x.Reason != FixDispatchExcludedHeldByWorker {
		t.Fatalf("exclusion reason = %q, want %q", x.Reason, FixDispatchExcludedHeldByWorker)
	}
	if x.HeldBy != "alice#farm-w1" {
		t.Fatalf("exclusion holder = %q, want the holder the callback named", x.HeldBy)
	}
	// Pin the literal: the cycle log's fix_excluded_reasons names this key.
	if FixDispatchExcludedHeldByWorker != "held-by-lane-worker-or-relay" {
		t.Fatalf("FixDispatchExcludedHeldByWorker = %q", FixDispatchExcludedHeldByWorker)
	}

	// Retryable: with nobody holding the PR any more, the same state plans
	// the fix the next cycle.
	opts.FixerHeld = func(string, int) (string, bool) { return "", false }
	again := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, plan.State, opts)
	if len(again.FixKicks) != 1 {
		t.Fatalf("after the holder let go, fix kicks = %+v, want one", again.FixKicks)
	}
}

// The held read wins over the planner's own pending row: whoever holds the
// PR now keeps it, so a legacy row does not make the resident fixer push a
// branch a lane worker is on.
func TestDispatchFixHeldBeatsPendingRow(t *testing.T) {
	pr := dispatchPR("sha1")
	state := DispatchState{Fixes: []PendingFix{{
		Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Agent: DefaultFixerAgent,
		Attempts: 1, Dispatched: time.Now().Add(-time.Minute),
	}}}
	opts := fixGateOpts(false)
	opts.FixerHeld = func(string, int) (string, bool) { return "relaybot#conn-7", true }
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, state, opts)
	if len(plan.FixKicks) != 0 {
		t.Fatalf("fix kick dispatched for a held PR with a pending row: %+v", plan.FixKicks)
	}
	if len(plan.FixExclusions) != 1 || plan.FixExclusions[0].Reason != FixDispatchExcludedHeldByWorker {
		t.Fatalf("exclusions = %+v, want the held-by-worker one", plan.FixExclusions)
	}
	// The pending row is left exactly as it was: the yield spends nothing.
	if len(plan.State.Fixes) != 1 || plan.State.Fixes[0].Attempts != 1 {
		t.Fatalf("the pending row was rewritten by a yield: %+v", plan.State.Fixes)
	}
}

// The read is only consulted for a fix about to be kicked: a PR whose fix is
// withheld (a person's branch) never asks who holds it, and a nil callback
// keeps the old behaviour exactly.
func TestDispatchFixHeldNotConsultedForWithheldFix(t *testing.T) {
	pr := humanPR("sha1")
	asked := false
	opts := fixGateOpts(false)
	opts.FixerHeld = func(string, int) (string, bool) { asked = true; return "", false }
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, DispatchState{}, opts)
	if asked {
		t.Fatal("FixerHeld was consulted for a PR whose fix is withheld")
	}
	if len(plan.WithheldFixes) != 1 {
		t.Fatalf("withheld fixes = %+v, want the authorship refusal to stand", plan.WithheldFixes)
	}

	agent := PlanDispatch([]PullRequest{dispatchPR("sha1")}, Artifact{Items: []Aggregate{changesRequestedFor(dispatchPR("sha1"))}}, DispatchState{}, fixGateOpts(false))
	if len(agent.FixKicks) != 1 {
		t.Fatalf("nil FixerHeld changed the plan: %+v", agent.FixKicks)
	}
}
