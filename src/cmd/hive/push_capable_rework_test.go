package main

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#20677: PR-branch rework must only go to an agent whose mode
// can push contents. At ACMM L4 the scanner is ISSUES_ONLY (its token has no
// contents: write) while quality is ISSUES_AND_PRS.

const pushTestACMMLevel = 4

func pushTestConfig(agents ...string) *config.Config {
	cfg := escalationTestConfig()
	level := pushTestACMMLevel
	cfg.ACMMLevel = &level
	cfg.Agents = map[string]config.AgentConfig{}
	for _, name := range agents {
		cfg.Agents[name] = config.AgentConfig{Enabled: true}
	}
	return cfg
}

func alwaysAvailable(string) bool { return true }

// C1: an ISSUES_ONLY agent that is eligible (it owns the red PR, it is the
// default fixer, and it is available) is never handed the rework.
func TestResolveRedPRFixerSkipsIssuesOnlyOwner(t *testing.T) {
	cfg := pushTestConfig("scanner", "quality")
	if !cfg.AgentPushBlocked("scanner") {
		t.Fatal("precondition: scanner must be push-blocked at L4")
	}
	if got := resolveRedPRFixer(cfg, "scanner", alwaysAvailable); got != "quality" {
		t.Fatalf("fixer = %q, want the push-capable quality lane", got)
	}
	// Unattributed PRs default to the scanner: same routing.
	if got := resolveRedPRFixer(cfg, "", alwaysAvailable); got != "quality" {
		t.Fatalf("unattributed fixer = %q, want quality", got)
	}
	// An explicit review.fixer_agent that can push wins over the built-in
	// fallback lanes.
	cfg.Agents["ci-maintainer"] = config.AgentConfig{Enabled: true}
	cfg.Review.FixerAgent = "ci-maintainer"
	if got := resolveRedPRFixer(cfg, "scanner", alwaysAvailable); got != "ci-maintainer" {
		t.Fatalf("fixer = %q, want configured ci-maintainer", got)
	}
	// A configured fixer that is itself ISSUES_ONLY is skipped too.
	cfg.Agents["guide"] = config.AgentConfig{Enabled: true}
	cfg.Review.FixerAgent = "guide"
	if got := resolveRedPRFixer(cfg, "scanner", alwaysAvailable); got != "quality" {
		t.Fatalf("fixer = %q, want quality after an ISSUES_ONLY fixer_agent", got)
	}
}

func TestResolveRedPRFixerBuiltinLaneMustBeConfiguredAndEnabled(t *testing.T) {
	cfg := pushTestConfig("scanner")
	if got := resolvePushCapableRedPRFixer(cfg, "scanner"); got != "" {
		t.Fatalf("fixer = %q, want none: quality is not an agent of this hive", got)
	}
	cfg.Agents["quality"] = config.AgentConfig{Enabled: false}
	if got := resolvePushCapableRedPRFixer(cfg, "scanner"); got != "" {
		t.Fatalf("fixer = %q, want none: quality is disabled", got)
	}
	cfg.Agents["quality"] = config.AgentConfig{Enabled: true, Mode: "ISSUES_ONLY"}
	if got := resolvePushCapableRedPRFixer(cfg, "scanner"); got != "" {
		t.Fatalf("fixer = %q, want none: quality is configured ISSUES_ONLY", got)
	}
	if !noPushCapableRedPRFixer(cfg, "scanner") {
		t.Fatal("noPushCapableRedPRFixer = false, want true with no push-capable agent")
	}
}

func TestResolveRedPRFixerUnknownModeKeepsRouting(t *testing.T) {
	// No ACMM level and no mode: push capability is unknown, so routing is
	// unchanged (the owner keeps its repair).
	cfg := escalationTestConfig()
	if got := resolveRedPRFixer(cfg, "scanner", alwaysAvailable); got != "scanner" {
		t.Fatalf("fixer = %q, want scanner when the mode is unknown", got)
	}
	if noPushCapableRedPRFixer(cfg, "scanner") {
		t.Fatal("unknown mode must not escalate")
	}
}

func TestDeliverReEngagementRoutesAroundIssuesOnlyOwner(t *testing.T) {
	store, _ := newTestEscalationStore(t)
	cfg := pushTestConfig("scanner", "quality")
	o := escalation.Observation{Repo: "acme/widgets", Number: 2461, Agent: "scanner", HeadSHA: "abc"}
	kicker := &fakeKicker{}
	if !deliverReEngagement(cfg, store, o, "abc", kicker, alwaysAvailable, discardLogger()) {
		t.Fatal("repair was not delivered to the push-capable lane")
	}
	if len(kicker.kicks) != 1 || kicker.kicks[0].agent != "quality" {
		t.Fatalf("kicks = %+v, want one to quality", kicker.kicks)
	}
	msg := kicker.kicks[0].message
	if !strings.Contains(msg, "cannot push to this branch") || !strings.Contains(msg, "advisory input") {
		t.Fatalf("rerouted kick does not say why or treat the owner's findings as advisory:\n%s", msg)
	}
	for _, k := range kicker.kicks {
		if k.agent == "scanner" {
			t.Fatal("ISSUES_ONLY scanner received PR-branch rework")
		}
	}
}

// C2: with no push-capable agent, the re-dispatch budget is not spent.
func TestDeliverReEngagementNoPusherSpendsNoBudget(t *testing.T) {
	store, _ := newTestEscalationStore(t)
	cfg := pushTestConfig("scanner")
	o := escalation.Observation{Repo: "acme/widgets", Number: 2619, Agent: "scanner", HeadSHA: "dc792e4"}
	kicker := &fakeKicker{}
	if deliverReEngagement(cfg, store, o, "dc792e4", kicker, alwaysAvailable, discardLogger()) {
		t.Fatal("re-engagement reported delivered with no push-capable agent")
	}
	if len(kicker.kicks) != 0 || store.ReEngagements(o.Repo, o.Number) != 0 {
		t.Fatalf("kicks=%+v re-engagements=%d, want none", kicker.kicks, store.ReEngagements(o.Repo, o.Number))
	}
}

// C2: the escalation sweep labels and escalates on the FIRST settled red pass
// when nobody can push the fix, below the distinct-SHA threshold.
func TestRunEscalationSweepEscalatesAtOnceWithoutPusher(t *testing.T) {
	newTestEscalationStore(t)
	cfg := pushTestConfig("scanner")
	cfg.Escalation.Threshold = 3
	w := &fakeIssueWriter{}
	key := escalation.Key("acme/widgets", 7)

	got := runEscalationSweep(context.Background(), cfg, w,
		actionableWith(redPR("widgets", 7, "hive-agent", "sha-1")), nil, nil, discardLogger())
	if !got[key] {
		t.Fatalf("escalated = %v, want %s escalated on the first red pass", got, key)
	}
	if len(w.comments) != 1 || !strings.Contains(w.comments[0], "no agent of this hive can push") {
		t.Fatalf("comments = %v, want one no-pusher evidence comment", w.comments)
	}
	if want := key + ": " + escalation.NeedsHumanLabel; len(w.labels) != 1 || w.labels[0] != want {
		t.Fatalf("labels = %v, want [%q]", w.labels, want)
	}

	// A push-capable lane present: no early escalation, the normal budget
	// applies.
	newTestEscalationStore(t)
	cfg = pushTestConfig("scanner", "quality")
	cfg.Escalation.Threshold = 3
	w = &fakeIssueWriter{}
	got = runEscalationSweep(context.Background(), cfg, w,
		actionableWith(redPR("widgets", 7, "hive-agent", "sha-1")), nil, nil, discardLogger())
	if got[key] || len(w.comments) != 0 || len(w.labels) != 0 {
		t.Fatalf("escalated=%v comments=%v labels=%v, want nothing while quality can push", got, w.comments, w.labels)
	}
}

// Base repair: a conflict row never goes to a push-blocked lane.
func TestRouteConflictFixAgentPushCapable(t *testing.T) {
	cfg := pushTestConfig("scanner", "quality")
	if agent, from := routeConflictFixAgent("", cfg); agent != "quality" || from != "scanner" {
		t.Fatalf("route(\"\") = (%q, %q), want (quality, scanner)", agent, from)
	}
	if agent, from := routeConflictFixAgent("scanner", cfg); agent != "quality" || from != "scanner" {
		t.Fatalf("route(scanner) = (%q, %q), want (quality, scanner)", agent, from)
	}
	cfg.Governor.Modes = map[string]config.ModeConfig{"idle": {Cadences: map[string]config.Cadence{"quality": "15m"}}}
	if agent, from := routeConflictFixAgent("quality", cfg); agent != "quality" || from != "" {
		t.Fatalf("route(quality) = (%q, %q), want (quality, \"\")", agent, from)
	}
	cfg = pushTestConfig("scanner")
	if agent, from := routeConflictFixAgent("scanner", cfg); agent != "" || from != "scanner" {
		t.Fatalf("route with no pusher = (%q, %q), want (\"\", scanner)", agent, from)
	}
	// Unknown mode: unchanged.
	if agent, from := routeConflictFixAgent("", escalationTestConfig()); agent != "scanner" || from != "" {
		t.Fatalf("route with unknown mode = (%q, %q), want (scanner, \"\")", agent, from)
	}
}

// CHANGES_REQUESTED rework: the review planner is wired with the push gate.
func TestPlanReviewDispatchFixSkipsIssuesOnlyScanner(t *testing.T) {
	redirectReviewPaths(t)
	if err := review.WriteArtifact("", review.Artifact{Items: []review.Aggregate{{
		Repo: "hivecommons/hive", Number: 4321, HeadSHA: reviewTestSHA, Verdict: review.VerdictChangesRequested,
	}}}); err != nil {
		t.Fatal(err)
	}
	cfg := reviewSwarmConfig()
	level := pushTestACMMLevel
	cfg.ACMMLevel = &level
	cfg.Agents["quality"] = config.AgentConfig{Enabled: true, Role: "quality"}
	plan := planReviewDispatch(cfg, actionableWithPR("hive-bot[bot]"), nil, nil, discardLogger())
	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Agent != "quality" {
		t.Fatalf("fix kicks = %+v, want one for quality", plan.FixKicks)
	}

	// The plan is not persisted, so planning again starts from the same
	// state, now with no push-capable agent.
	delete(cfg.Agents, "quality")
	plan = planReviewDispatch(cfg, actionableWithPR("hive-bot[bot]"), nil, nil, discardLogger())
	if len(plan.FixKicks) != 0 {
		t.Fatalf("fix kicks = %+v, want none with no push-capable agent", plan.FixKicks)
	}
	if len(plan.State.Human) != 1 || plan.State.Human[0].Reason != review.NoPushCapableFixerHumanDecisionReason {
		t.Fatalf("human holds = %+v, want an immediate no-push-capable hold", plan.State.Human)
	}
}

// C3: the fix routes around the scanner; it does not widen it. The
// scanner's mode at L4 stays ISSUES_ONLY, which mints the read-only
// `newcomer` tier (contents: read, no push). bin/git-credential-hive.sh and
// the tier map in pkg/github/app.go are not touched by this change.
func TestScannerTokenScopeUnchanged(t *testing.T) {
	cfg := pushTestConfig("scanner", "quality")
	mode := cfg.AgentInteractionMode("scanner")
	if mode != crux.ModeIssuesOnly {
		t.Fatalf("scanner mode = %s, want ISSUES_ONLY", mode)
	}
	if tier := mode.TokenTier(); tier != agentmode.TokenTierNewcomer {
		t.Fatalf("scanner token tier = %s, want %s (read-only contents)", tier, agentmode.TokenTierNewcomer)
	}
	if mode.CanPush() || !cfg.AgentPushBlocked("scanner") {
		t.Fatal("scanner must stay unable to push")
	}
}

// Nobody push-blocked (L5): an unavailable owner is not replaced by a
// built-in lane, exactly as before.
func TestResolveRedPRFixerNoBlockedCandidateKeepsRouting(t *testing.T) {
	cfg := pushTestConfig("scanner", "quality")
	level := 5
	cfg.ACMMLevel = &level
	if got := resolveRedPRFixer(cfg, "scanner", func(string) bool { return false }); got != "" {
		t.Fatalf("fixer = %q, want none: no candidate is push-blocked", got)
	}
	if got := resolveRedPRFixer(cfg, "scanner", func(n string) bool { return n == "quality" }); got != "" {
		t.Fatalf("fixer = %q, want none: quality is not a fallback unless a candidate is push-blocked", got)
	}
}

// A push-capable fallback that is disabled is not a pusher: the PR escalates
// at once and no row is handed to it.
func TestDisabledFallbackIsNotAPusher(t *testing.T) {
	cfg := pushTestConfig("scanner")
	cfg.Agents["contributor"] = config.AgentConfig{Enabled: false, Mode: "ISSUES_AND_PRS"}
	cfg.Review.FixerFallbackAgents = []string{"contributor"}
	if !noPushCapableRedPRFixer(cfg, "scanner") {
		t.Fatal("a disabled fallback must not count as a pusher")
	}
	if agent, _ := routePushCapableRepair("scanner", "", cfg); agent != "" {
		t.Fatalf("repair routed to %q, want nobody", agent)
	}
	cfg.Agents["contributor"] = config.AgentConfig{Enabled: true, Mode: "ISSUES_AND_PRS"}
	if noPushCapableRedPRFixer(cfg, "scanner") {
		t.Fatal("an enabled push-capable fallback is a pusher")
	}
}

// The escalation sweep resolves the owner like the ci-failing row does: an
// unattributed PR whose branch names a push-capable lane is not escalated.
func TestRunEscalationSweepOwnerFromBranchLane(t *testing.T) {
	newTestEscalationStore(t)
	cfg := pushTestConfig("scanner", "contributor")
	cfg.Agents["contributor"] = config.AgentConfig{Enabled: true, Mode: "ISSUES_AND_PRS"}
	w := &fakeIssueWriter{}
	pr := redPR("widgets", 9, "hive-agent", "sha-1")
	pr.HeadRef = "contributor/fix-thing"
	got := runEscalationSweep(context.Background(), cfg, w, actionableWith(pr), nil, nil, discardLogger())
	if got[escalation.Key("acme/widgets", 9)] || len(w.comments) != 0 {
		t.Fatalf("escalated=%v comments=%v, want none: the branch's lane can push", got, w.comments)
	}
}

func TestOnceSetFirst(t *testing.T) {
	o := &onceSet{seen: map[string]bool{}}
	if !o.first("a") || o.first("a") || !o.first("b") {
		t.Fatal("onceSet must report only the first sighting of each key")
	}
}

// A red PR's ci-failing row (the FIX-BEFORE-NEW block) moves off a
// push-blocked owner the same way.
func TestRoutePushCapableRepair(t *testing.T) {
	cfg := pushTestConfig("scanner", "quality")
	if agent, from := routePushCapableRepair("quality", "", cfg); agent != "quality" || from != "" {
		t.Fatalf("push-capable owner moved: (%q, %q)", agent, from)
	}
	if agent, from := routePushCapableRepair("scanner", "", cfg); agent != "quality" || from != "scanner" {
		t.Fatalf("route(scanner) = (%q, %q), want (quality, scanner)", agent, from)
	}
	if agent, from := routePushCapableRepair("scanner", "strategist", cfg); agent != "quality" || from != "strategist" {
		t.Fatalf("an earlier reroute must keep its origin: (%q, %q)", agent, from)
	}
	if agent, from := routePushCapableRepair("scanner", "", nil); agent != "scanner" || from != "" {
		t.Fatalf("nil config must not route: (%q, %q)", agent, from)
	}
}

// hivecommons/hive#24923: a custom push-capable builder is a last-resort
// fixer, and a hive with none is warned about at startup.
func TestResolveRedPRFixerFallsBackToCustomPushCapableAgent(t *testing.T) {
	cfg := pushTestConfig("scanner", "deps")
	cfg.Agents["deps"] = config.AgentConfig{Enabled: true, Mode: "ISSUES_AND_PRS"}
	if got := resolveRedPRFixer(cfg, "scanner", alwaysAvailable); got != "deps" {
		t.Fatalf("fixer = %q, want custom push-capable deps", got)
	}
	if w := fixerConfigWarnings(cfg); len(w) != 0 {
		t.Fatalf("unexpected warnings: %v", w)
	}
}

func TestFixerConfigWarningsAndDetail(t *testing.T) {
	cfg := pushTestConfig("scanner", "guide")
	w := fixerConfigWarnings(cfg)
	if len(w) == 0 || !strings.Contains(w[0], "review.fixer_agent") {
		t.Fatalf("warnings = %v, want a review.fixer_agent hint", w)
	}
	d := noPusherDetail(cfg, "scanner")
	if d == nil || d.Owner != "scanner" || len(d.Candidates) == 0 {
		t.Fatalf("detail = %+v", d)
	}
}
