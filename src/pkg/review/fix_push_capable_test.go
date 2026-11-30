package review

import "testing"

// hivecommons/hive#20677: CHANGES_REQUESTED rework pushes to the PR branch,
// so it never goes to an agent whose mode cannot push (an ISSUES_ONLY
// scanner), and a PR nobody can push to is held for a human at once.

func pushGateOpts(agents ...AgentCapability) DispatchOptions {
	opts := fixGateOpts(false)
	opts.FixerAgent = DefaultFixerAgent
	opts.Agents = append([]AgentCapability{reviewer("r1")}, agents...)
	opts.FixerPushBlocked = func(name string) bool { return name == DefaultFixerAgent }
	opts.FixerLanePushCapable = func(name string) bool { return name != DefaultFixerAgent }
	return opts
}

func unlanedPR(sha string) PullRequest {
	pr := dispatchPR(sha)
	pr.Lane = ""
	return pr
}

func TestFixReworkSkipsIssuesOnlyFixer(t *testing.T) {
	pr := unlanedPR("sha1")
	scanner := AgentCapability{Name: DefaultFixerAgent, Enabled: true, UsesKick: true}
	quality := AgentCapability{Name: "quality", Enabled: true, UsesKick: true}

	// Without the gate the ISSUES_ONLY scanner (eligible: enabled, kickable,
	// the configured fixer) gets the rework. That is the bug.
	opts := pushGateOpts(scanner, quality)
	ungated := opts
	ungated.FixerPushBlocked = nil
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, DispatchState{}, ungated)
	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Agent != DefaultFixerAgent {
		t.Fatalf("ungated fix kicks = %+v, want the old scanner routing", plan.FixKicks)
	}

	plan = PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, DispatchState{}, opts)
	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Agent != "quality" {
		t.Fatalf("fix kicks = %+v, want one for the push-capable quality lane", plan.FixKicks)
	}
	if len(plan.State.Fixes) != 1 || plan.State.Fixes[0].Agent != "quality" {
		t.Fatalf("pending fix = %+v, want it recorded against quality", plan.State.Fixes)
	}
	if len(plan.State.Human) != 0 {
		t.Fatalf("human holds = %+v, want none", plan.State.Human)
	}
}

func TestFixReworkNoPushCapableFixerHoldsAtOnce(t *testing.T) {
	pr := unlanedPR("sha1")
	scanner := AgentCapability{Name: DefaultFixerAgent, Enabled: true, UsesKick: true}
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, DispatchState{}, pushGateOpts(scanner))

	if len(plan.FixKicks) != 0 || len(plan.State.Fixes) != 0 {
		t.Fatalf("fix dispatched with no push-capable agent: kicks=%+v fixes=%+v", plan.FixKicks, plan.State.Fixes)
	}
	if len(plan.State.Human) != 1 || plan.State.Human[0].Reason != NoPushCapableFixerHumanDecisionReason {
		t.Fatalf("human holds = %+v, want one no-push-capable hold", plan.State.Human)
	}
	if len(plan.FixExclusions) != 1 || plan.FixExclusions[0].Reason != FixDispatchExcludedNoPushCapableFixer || plan.FixExclusions[0].Attempts != 0 {
		t.Fatalf("exclusions = %+v, want one no-push-capable exclusion with no attempt spent", plan.FixExclusions)
	}
	status := FixDispatchStatusFor(plan.State, pr.Repo, pr.Number, pr.HeadSHA)
	if status.Reason != FixDispatchExcludedNoPushCapableFixer {
		t.Fatalf("status reason = %q, want %q", status.Reason, FixDispatchExcludedNoPushCapableFixer)
	}
	if got := FixDispatchExclusionText(status); got != "no fixer agent can push to the PR branch" {
		t.Fatalf("exclusion text = %q", got)
	}
}

func TestFixReworkNoAgentsKeepsOldHold(t *testing.T) {
	pr := unlanedPR("sha1")
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, DispatchState{}, pushGateOpts())
	if len(plan.State.Human) != 1 || plan.State.Human[0].Reason != "no enabled kick-capable fixer agent is available" {
		t.Fatalf("human holds = %+v, want the existing no-enabled-fixer hold", plan.State.Human)
	}
	if len(plan.FixExclusions) != 1 || plan.FixExclusions[0].Reason != FixDispatchExcludedNoEnabledFixer {
		t.Fatalf("exclusions = %+v, want no-enabled-fixer", plan.FixExclusions)
	}
}

// A hive where nobody is push-blocked routes exactly as before: the built-in
// lanes are not tried, and an unavailable fixer stays a retry.
func TestFixReworkNoBlockedCandidateKeepsOldRouting(t *testing.T) {
	pr := unlanedPR("sha1")
	scanner := AgentCapability{Name: DefaultFixerAgent, Enabled: false, UsesKick: true}
	quality := AgentCapability{Name: "quality", Enabled: true, UsesKick: true}
	opts := pushGateOpts(scanner, quality)
	opts.FixerPushBlocked = func(string) bool { return false }
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, DispatchState{}, opts)
	if len(plan.FixKicks) != 0 {
		t.Fatalf("fix kicks = %+v, want none: no candidate was push-blocked, so quality must not be drafted", plan.FixKicks)
	}
	if len(plan.State.Human) != 1 || plan.State.Human[0].Reason != "no enabled kick-capable fixer agent is available" {
		t.Fatalf("human holds = %+v, want the old no-enabled-fixer hold", plan.State.Human)
	}
}

// A built-in lane whose own mode cannot push is never drafted.
func TestFixReworkLaneMustBePushCapable(t *testing.T) {
	pr := unlanedPR("sha1")
	scanner := AgentCapability{Name: DefaultFixerAgent, Enabled: true, UsesKick: true}
	quality := AgentCapability{Name: "quality", Enabled: true, UsesKick: true}
	opts := pushGateOpts(scanner, quality)
	opts.FixerLanePushCapable = func(string) bool { return false }
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{changesRequestedFor(pr)}}, DispatchState{}, opts)
	if len(plan.FixKicks) != 0 || len(plan.State.Human) != 1 || plan.State.Human[0].Reason != NoPushCapableFixerHumanDecisionReason {
		t.Fatalf("kicks=%+v holds=%+v, want no kick and a no-push-capable hold", plan.FixKicks, plan.State.Human)
	}
}
