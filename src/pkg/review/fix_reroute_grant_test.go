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

func TestNewRerouteProbeFollowsTheDispatcherEnumeration(t *testing.T) {
	// A push-blocked candidate is never offered, and the push-capable
	// fallback lanes selectFixerAgent uses are, exactly as rerouteFixerFor
	// enumerates them.
	lane := "ci-maintainer"
	opts := DispatchOptions{
		Agents:               []AgentCapability{reviewer(DefaultFixerAgent), reviewer("pushless"), reviewer(lane)},
		FixerFallbackAgents:  []string{"pushless"},
		FixerPushBlocked:     func(name string) bool { return name == "pushless" },
		FixerLanePushCapable: func(name string) bool { return name == lane },
	}
	state := DispatchState{FixAttempts: []FixAttempt{{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Agent: DefaultFixerAgent, Attempts: escalation.MaxReEngagements}}}
	pr := PullRequest{Repo: "acme/hive", Number: 7, HeadSHA: "sha1"}
	probe := NewRerouteProbe(opts)
	got := probe(state, "acme/hive", 7)
	if got == "pushless" {
		t.Fatal("the probe offered a push-blocked candidate")
	}
	if want := rerouteFixerFor(state, pr, opts, nil); got != want || got != lane {
		t.Fatalf("probe = %q, dispatcher = %q, want both %q", got, want, lane)
	}
}

func TestWithRerouteGrantDefersToTheDispatchersPark(t *testing.T) {
	const repo, number, head = "acme/hive", 7, "sha1"
	kicked := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	state := DispatchState{FixAttempts: []FixAttempt{{Repo: repo, Number: number, HeadSHA: head, Agent: "scanner", Attempts: escalation.MaxReEngagements, Dispatched: kicked}}}
	view := RerouteView{Attempts: 1, Probe: func(DispatchState, string, int) string { return "quality" }}
	// The dispatcher planned the head after the last kick and parked it:
	// it found no untried agent it could deliver to, whatever the probe
	// says, so the head must not read as fixing.
	parked := state
	parked.Human = []HumanReviewHold{{Repo: repo, Number: number, HeadSHA: head, Reason: FixAttemptsExhaustedHumanDecisionReason, UpdatedAt: kicked.Add(time.Minute)}}
	status := FixDispatchStatusFor(parked, repo, number, head)
	if got := status.WithRerouteGrant(parked, view, repo, number, head); !got.Exhausted() {
		t.Fatalf("dispatcher parked the head: status = %+v, want exhausted", got)
	}
	// A park on another head, or one older than the newest kick, is not
	// a refusal of this reroute.
	other := state
	other.Human = []HumanReviewHold{{Repo: repo, Number: number, HeadSHA: "sha0", Reason: FixAttemptsExhaustedHumanDecisionReason, UpdatedAt: kicked.Add(time.Minute)}}
	if got := FixDispatchStatusFor(other, repo, number, head).WithRerouteGrant(other, view, repo, number, head); got.Exhausted() {
		t.Fatalf("another head's park: status = %+v, want fixable", got)
	}
	stale := state
	stale.Human = []HumanReviewHold{{Repo: repo, Number: number, HeadSHA: head, Reason: FixAttemptsExhaustedHumanDecisionReason, UpdatedAt: kicked.Add(-time.Minute)}}
	if got := FixDispatchStatusFor(stale, repo, number, head).WithRerouteGrant(stale, view, repo, number, head); got.Exhausted() {
		t.Fatalf("a park older than the last kick: status = %+v, want fixable", got)
	}
	unrelated := state
	unrelated.Human = []HumanReviewHold{{Repo: repo, Number: number, HeadSHA: head, Reason: NoPushCapableFixerHumanDecisionReason, UpdatedAt: kicked.Add(time.Minute)}}
	if got := FixDispatchStatusFor(unrelated, repo, number, head).WithRerouteGrant(unrelated, view, repo, number, head); got.Exhausted() {
		t.Fatalf("a hold for another reason: status = %+v, want fixable", got)
	}
}

func TestRerouteIsRecordedOnTheFixAndItsAttempt(t *testing.T) {
	state := rerouteExhaustedState("quality", "scanner")
	opts := DispatchOptions{
		RequireApproval: true, FanOut: true, ProjectOrg: "acme",
		Agents:                   []AgentCapability{reviewer("r1"), reviewer("quality"), reviewer("scanner"), reviewer("backup")},
		FixerFallbackAgents:      []string{"backup"},
		ExhaustedRerouteAttempts: 1,
	}
	plan := rerouteTestPlan(t, state, opts)
	if len(plan.State.Fixes) != 1 || !plan.State.Fixes[0].Reroute {
		t.Fatalf("rerouted pending fix must be marked: %+v", plan.State.Fixes)
	}
	delivered := ConfirmDelivered(plan.State, plan.FixKicks, plan.FixKicks)
	var rerouted []FixAttempt
	for _, f := range delivered.FixAttempts {
		if f.Reroute {
			rerouted = append(rerouted, f)
		}
	}
	if len(rerouted) != 1 || rerouted[0].Agent != "backup" {
		t.Fatalf("delivered reroute attempt must stay marked: %+v", delivered.FixAttempts)
	}
	// Pending row and delivered row are one attempt, not two.
	if got := FixDispatchStatusFor(delivered, "acme/hive", 7, "sha1").Rerouted; got != 1 {
		t.Fatalf("Rerouted = %d, want 1", got)
	}
	// An attempt past the cap the reroute did not dispatch (a regression
	// or direction grant) is never counted.
	granted := DispatchState{FixAttempts: []FixAttempt{
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Agent: "scanner", Attempts: escalation.MaxReEngagements},
		{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Agent: "scanner", Attempts: escalation.MaxReEngagements + 1},
	}}
	if got := FixDispatchStatusFor(granted, "acme/hive", 7, "sha1").Rerouted; got != 0 {
		t.Fatalf("grant attempt counted as a reroute: Rerouted = %d", got)
	}
}
