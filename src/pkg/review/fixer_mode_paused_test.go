package review

import "testing"

// A review fix for a PR whose lane agent the governor pauses in its current
// mode goes to the next fixer candidate (hivecommons/hive#26536). Seen on
// hivecommons/crux#318 on 2026-12-23: lane telemetry was paused in surge
// mode, the planner chose it every cycle, and the eval cycle's governor gate
// dropped the kick every cycle, so nobody fixed the PR.

const modePausedLane = "telemetry"

func modePausedPR() PullRequest {
	pr := dispatchPR("sha1")
	pr.Lane = modePausedLane
	return pr
}

// modePausedOpts is a fleet with one reviewer, the default fixer and the PR's
// lane agent. Both fixers are enabled, kick-driven and not paused in config.
func modePausedOpts(paused func(agent string) bool) DispatchOptions {
	opts := fixGateOpts(false)
	opts.Agents = append(opts.Agents, AgentCapability{Name: modePausedLane, Enabled: true, UsesKick: true})
	opts.FixerModePaused = paused
	return opts
}

func planModePaused(state DispatchState, opts DispatchOptions) DispatchPlan {
	pr := modePausedPR()
	return PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, state, opts)
}

// TestFixSkipsLaneAgentPausedInCurrentMode pins the incident: the lane agent
// is paused by the mode, so the fix goes to the default fixer.
func TestFixSkipsLaneAgentPausedInCurrentMode(t *testing.T) {
	opts := modePausedOpts(func(agent string) bool { return agent == modePausedLane })
	plan := planModePaused(DispatchState{}, opts)

	k := onlyFixKick(t, plan)
	if k.Agent != DefaultFixerAgent {
		t.Fatalf("mode-paused lane: fix kick agent = %q, want %q", k.Agent, DefaultFixerAgent)
	}
	if len(plan.State.Fixes) != 1 || plan.State.Fixes[0].Agent != DefaultFixerAgent {
		t.Fatalf("mode-paused lane: pending fixes = %+v, want one for %q", plan.State.Fixes, DefaultFixerAgent)
	}
	if len(plan.FixExclusions) != 0 || len(plan.State.Human) != 0 {
		t.Fatalf("mode-paused lane: exclusions = %+v, human holds = %+v, want none of either", plan.FixExclusions, plan.State.Human)
	}
}

// TestFixKeepsLaneAgentWhenModePauseIsNotRead guards today's routing: with
// no mode-pause read, or one that reports nobody paused, the lane agent
// keeps the fix.
func TestFixKeepsLaneAgentWhenModePauseIsNotRead(t *testing.T) {
	plan := planModePaused(DispatchState{}, modePausedOpts(nil))
	if k := onlyFixKick(t, plan); k.Agent != modePausedLane {
		t.Fatalf("nil FixerModePaused: fix kick agent = %q, want %q", k.Agent, modePausedLane)
	}

	plan = planModePaused(DispatchState{}, modePausedOpts(func(string) bool { return false }))
	if k := onlyFixKick(t, plan); k.Agent != modePausedLane {
		t.Fatalf("nobody mode-paused: fix kick agent = %q, want %q", k.Agent, modePausedLane)
	}
}

// TestFixWithEveryCandidatePausedInCurrentModeIsRetried: when the mode pauses
// every candidate no fix is kicked, and because a mode pause ends when the
// mode changes it is retryable backpressure (the no-enabled-fixer exclusion,
// no attempt spent, no pending row, no human hold), as it is when
// FixerAvailable refuses every candidate.
func TestFixWithEveryCandidatePausedInCurrentModeIsRetried(t *testing.T) {
	opts := modePausedOpts(func(string) bool { return true })
	plan := planModePaused(DispatchState{}, opts)

	if len(plan.FixKicks) != 0 || len(plan.State.Fixes) != 0 {
		t.Fatalf("every candidate mode-paused: fix kicks = %d, pending fixes = %d, want 0 and 0", len(plan.FixKicks), len(plan.State.Fixes))
	}
	if len(plan.FixExclusions) != 1 || plan.FixExclusions[0].Reason != FixDispatchExcludedNoEnabledFixer || plan.FixExclusions[0].Attempts != 0 {
		t.Fatalf("every candidate mode-paused: exclusions = %+v, want one %s with no attempt spent", plan.FixExclusions, FixDispatchExcludedNoEnabledFixer)
	}
	if len(plan.State.Human) != 0 {
		t.Fatalf("every candidate mode-paused: human holds = %+v, want none (a mode pause is temporary)", plan.State.Human)
	}

	// The mode changed and pauses nobody: the same state plans the fix.
	opts.FixerModePaused = func(string) bool { return false }
	again := planModePaused(plan.State, opts)
	if k := onlyFixKick(t, again); k.Agent != modePausedLane {
		t.Fatalf("after the mode changed: fix kick agent = %q, want %q", k.Agent, modePausedLane)
	}
}
