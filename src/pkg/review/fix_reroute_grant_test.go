package review

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/outputschema"
)

// The reroute policy (fix_reroute_grant.go): a head whose fixer spent the
// re-engagement cap earns one more bounded attempt on a fixer agent none of
// the PR's recorded attempts ran on, and parks for a person only when that
// budget is spent too or no untried agent can take the fix.

func TestRerouteBudgetOpen(t *testing.T) {
	if !RerouteBudgetOpen(escalation.MaxReEngagements, 1) {
		t.Fatal("the cap itself leaves the default budget open")
	}
	if RerouteBudgetOpen(escalation.MaxReEngagements+1, 1) {
		t.Fatal("one extra attempt spends a budget of one")
	}
	if RerouteBudgetOpen(escalation.MaxReEngagements, 0) {
		t.Fatal("a disabled budget (0) is never open")
	}
	if RerouteBudgetOpen(escalation.MaxReEngagements-1, 0) {
		t.Fatal("no budget is open below the cap either")
	}
	if !RerouteBudgetOpen(escalation.MaxReEngagements, 3) {
		t.Fatal("a budget of three is open at the cap")
	}
}

func TestNewRerouteProbeSkipsTriedAgents(t *testing.T) {
	opts := DispatchOptions{Agents: []AgentCapability{reviewer("scanner"), reviewer("quality")}, FixerFallbackAgents: []string{"quality"}}
	probe := NewRerouteProbe(opts)
	if got := probe(DispatchState{}, "acme/hive", 7); got != "scanner" {
		t.Fatalf("no attempts recorded: probe = %q, want the default fixer", got)
	}
	scannerTried := DispatchState{FixAttempts: []FixAttempt{{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Agent: "scanner", Attempts: escalation.MaxReEngagements}}}
	if got := probe(scannerTried, "acme/hive", 7); got != "quality" {
		t.Fatalf("scanner tried: probe = %q, want the fallback agent", got)
	}
	bothTried := DispatchState{FixAttempts: []FixAttempt{
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Agent: "scanner", Attempts: 3},
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Agent: "quality", Attempts: escalation.MaxReEngagements},
	}}
	if got := probe(bothTried, "acme/hive", 7); got != "" {
		t.Fatalf("every candidate tried: probe = %q, want none", got)
	}
	// Another PR's attempts never count against this one.
	if got := probe(scannerTried, "acme/hive", 8); got != "scanner" {
		t.Fatalf("another PR's attempts counted: probe = %q", got)
	}
}

func TestWithRerouteGrant(t *testing.T) {
	const repo, number, head = "acme/hive", 7, "sha1"
	state := DispatchState{FixAttempts: []FixAttempt{{Repo: repo, Number: number, HeadSHA: head, Agent: "scanner", Attempts: escalation.MaxReEngagements}}}
	exhausted := FixDispatchStatusFor(state, repo, number, head)
	if !exhausted.Exhausted() {
		t.Fatalf("setup: status = %+v, want exhausted", exhausted)
	}
	view := RerouteView{Attempts: 1, Probe: func(DispatchState, string, int) string { return "quality" }}
	if got := exhausted.WithRerouteGrant(state, view, repo, number, head); got.Exhausted() {
		t.Fatalf("an untried agent available: status = %+v, want fixable", got)
	}
	noCandidate := RerouteView{Attempts: 1, Probe: func(DispatchState, string, int) string { return "" }}
	if got := exhausted.WithRerouteGrant(state, noCandidate, repo, number, head); !got.Exhausted() {
		t.Fatalf("no untried agent: status = %+v, want exhausted", got)
	}
	disabled := RerouteView{Attempts: 0, Probe: view.Probe}
	if got := exhausted.WithRerouteGrant(state, disabled, repo, number, head); !got.Exhausted() {
		t.Fatalf("disabled budget: status = %+v, want exhausted", got)
	}
	spent := DispatchState{FixAttempts: []FixAttempt{
		{Repo: repo, Number: number, HeadSHA: head, Agent: "scanner", Attempts: escalation.MaxReEngagements},
		{Repo: repo, Number: number, HeadSHA: head, Agent: "quality", Attempts: escalation.MaxReEngagements + 1},
	}}
	spentStatus := FixDispatchStatusFor(spent, repo, number, head)
	if got := spentStatus.WithRerouteGrant(spent, view, repo, number, head); !got.Exhausted() {
		t.Fatalf("budget spent: status = %+v, want exhausted", got)
	}
}

// rerouteTestPlan is the shared shape of the dispatch tests below: a PR at
// the re-engagement cap with a changes_requested verdict on its head.
func rerouteTestPlan(t *testing.T, state DispatchState, opts DispatchOptions) DispatchPlan {
	t.Helper()
	finding := PerspectiveFinding{Perspective: PerspectiveCorrectness, Finding: outputschema.Finding{Title: "nil panic", Severity: outputschema.SeverityMedium, Summary: "guard nil input"}}
	agg := Aggregate{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictChangesRequested, Findings: []PerspectiveFinding{finding}}
	pr := dispatchPR("sha1")
	pr.Repo = "acme/hive"
	return PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{agg}}, state, opts)
}

func rerouteExhaustedState(agents ...string) DispatchState {
	at := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	var out DispatchState
	for i, agent := range agents {
		attempts := 3
		if i == len(agents)-1 {
			attempts = escalation.MaxReEngagements
		}
		out.FixAttempts = append(out.FixAttempts, FixAttempt{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Agent: agent, Attempts: attempts, Dispatched: at.Add(time.Duration(i) * time.Minute)})
	}
	return out
}

func TestDispatchFixReroutesToUntriedAgent(t *testing.T) {
	// "quality" (the PR's lane) and "scanner" (the default fixer) both
	// spent the cap; "backup" never tried, so the reroute sends the fix
	// there instead of the agent planFixer would pick again.
	state := rerouteExhaustedState("quality", "scanner")
	opts := DispatchOptions{
		RequireApproval: true, FanOut: true, ProjectOrg: "acme",
		Agents:                   []AgentCapability{reviewer("r1"), reviewer("quality"), reviewer("scanner"), reviewer("backup")},
		FixerFallbackAgents:      []string{"backup"},
		ExhaustedRerouteAttempts: 1,
	}
	plan := rerouteTestPlan(t, state, opts)
	if len(plan.FixKicks) != 1 {
		t.Fatalf("reroute kicks = %d, want 1 (human holds: %+v)", len(plan.FixKicks), plan.State.Human)
	}
	kick := plan.FixKicks[0]
	if kick.Agent != "backup" {
		t.Fatalf("reroute kick agent = %q, want backup", kick.Agent)
	}
	if !strings.Contains(kick.Message, "Reroute:") || !strings.Contains(kick.Message, "quality, scanner") {
		t.Fatalf("kick prompt must name the reroute and the agents that already tried:\n%s", kick.Message)
	}
	if len(plan.State.Human) != 0 {
		t.Fatalf("a reroute available must not park: %+v", plan.State.Human)
	}
	if len(plan.State.Fixes) != 1 || plan.State.Fixes[0].Agent != "backup" || plan.State.Fixes[0].Attempts != escalation.MaxReEngagements+1 {
		t.Fatalf("pending fix = %+v, want backup at attempt %d", plan.State.Fixes, escalation.MaxReEngagements+1)
	}
}

func TestDispatchFixRerouteIsBounded(t *testing.T) {
	// The reroute budget (1) is spent: backup already took attempt 7, so
	// the head parks for a person.
	state := rerouteExhaustedState("quality", "scanner", "backup")
	state.FixAttempts[2].Attempts = escalation.MaxReEngagements + 1
	opts := DispatchOptions{
		RequireApproval: true, FanOut: true, ProjectOrg: "acme",
		Agents:                   []AgentCapability{reviewer("r1"), reviewer("quality"), reviewer("scanner"), reviewer("backup")},
		FixerFallbackAgents:      []string{"backup"},
		ExhaustedRerouteAttempts: 1,
	}
	plan := rerouteTestPlan(t, state, opts)
	if len(plan.FixKicks) != 0 || len(plan.State.Human) != 1 || plan.State.Human[0].Reason != FixAttemptsExhaustedHumanDecisionReason {
		t.Fatalf("spent reroute must park: kicks=%d human=%+v", len(plan.FixKicks), plan.State.Human)
	}
}

func TestDispatchFixRerouteParksWithoutAnUntriedAgent(t *testing.T) {
	// Every usable candidate already tried: nothing to reroute to, so the
	// head parks exactly as before the policy existed.
	state := rerouteExhaustedState("quality", "scanner")
	opts := DispatchOptions{
		RequireApproval: true, FanOut: true, ProjectOrg: "acme",
		Agents:                   []AgentCapability{reviewer("r1"), reviewer("quality"), reviewer("scanner")},
		ExhaustedRerouteAttempts: 1,
	}
	plan := rerouteTestPlan(t, state, opts)
	if len(plan.FixKicks) != 0 || len(plan.State.Human) != 1 || plan.State.Human[0].Reason != FixAttemptsExhaustedHumanDecisionReason {
		t.Fatalf("no untried agent must park: kicks=%d human=%+v", len(plan.FixKicks), plan.State.Human)
	}
}

func TestDispatchFixRerouteDisabledByDefault(t *testing.T) {
	// ExhaustedRerouteAttempts unset (0): the cap parks as before, even
	// with an untried agent available.
	state := rerouteExhaustedState("quality", "scanner")
	opts := DispatchOptions{
		RequireApproval: true, FanOut: true, ProjectOrg: "acme",
		Agents:              []AgentCapability{reviewer("r1"), reviewer("quality"), reviewer("scanner"), reviewer("backup")},
		FixerFallbackAgents: []string{"backup"},
	}
	plan := rerouteTestPlan(t, state, opts)
	if len(plan.FixKicks) != 0 || len(plan.State.Human) != 1 || plan.State.Human[0].Reason != FixAttemptsExhaustedHumanDecisionReason {
		t.Fatalf("disabled reroute must park: kicks=%d human=%+v", len(plan.FixKicks), plan.State.Human)
	}
}
