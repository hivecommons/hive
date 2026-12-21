package review

import (
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
)

// Reroute grant (operator ask, 2026-12-21): a head whose fixer spent the
// re-engagement cap used to park for a person the moment the dispatcher
// refused another fix, even when a fixer agent the PR's attempts never ran
// on was sitting idle. The reroute policy spends a bounded number of extra
// attempts past the cap (review.fix_exhausted_reroute_attempts, default 1)
// dispatching to such an agent — an explicit reroute to another clanker —
// and the head parks only when that budget is spent too, or when no untried
// agent can take the fix. The regression grant (#23643) keeps precedence:
// it narrows the fix to the new findings, while the reroute changes who
// runs it.

// RerouteBudgetOpen reports whether attempts still leaves reroute budget:
// extra attempts past the re-engagement cap remain unspent.
func RerouteBudgetOpen(attempts, extra int) bool {
	return extra > 0 && attempts < escalation.MaxReEngagements+extra
}

// triedFixAgents lists the agents that ran a recorded fix for repo#number
// (pending or delivered), deduplicated and sorted, so a reroute can skip
// them and the fix prompt can name who already tried.
func triedFixAgents(state DispatchState, repo string, number int) []string {
	seen := map[string]bool{}
	var out []string
	consider := func(agent string) {
		if agent = strings.TrimSpace(agent); agent == "" || seen[agent] {
			return
		}
		seen[agent] = true
		out = append(out, agent)
	}
	for _, f := range state.Fixes {
		if f.Number == number && sameRepoLoose(f.Repo, repo) {
			consider(f.Agent)
		}
	}
	for _, f := range state.FixAttempts {
		if f.Number == number && sameRepoLoose(f.Repo, repo) {
			consider(f.Agent)
		}
	}
	sort.Strings(out)
	return out
}

// rerouteFixerFor is the agent the reroute policy sends repo#number's next
// fix to: the first candidate in selectFixerAgent's order that is usable,
// can push the PR's workflow files when it edits them, and never ran a
// recorded fix for the PR. "" when every candidate has tried or none can.
func rerouteFixerFor(state DispatchState, pr PullRequest, opts DispatchOptions, touchesWorkflows func() bool) string {
	return untriedFixerFor(state, pr, opts, func(candidate string) bool {
		return rerouteCanPushWorkflows(candidate, pr, opts, touchesWorkflows)
	})
}

// untriedFixerFor walks selectFixerAgent's candidates, in its order and
// with its push-blocked fallback lanes, and returns the first usable one no
// recorded fix for pr ran on that accept (nil: any) takes. The dispatcher
// (rerouteFixerFor) and the read-side probe (NewRerouteProbe) both
// enumerate through it, so the two cannot drift apart on who counts as a
// candidate.
func untriedFixerFor(state DispatchState, pr PullRequest, opts DispatchOptions, accept func(string) bool) string {
	tried := map[string]bool{}
	for _, agent := range triedFixAgents(state, pr.Repo, pr.Number) {
		tried[agent] = true
	}
	takes := func(candidate string) bool {
		return candidate != "" && !tried[candidate] && fixerUsable(candidate, opts) && (accept == nil || accept(candidate))
	}
	blocked := false
	for _, candidate := range fixerCandidates(pr, opts) {
		if candidate == "" {
			continue
		}
		if fixerPushBlocked(candidate, opts) {
			blocked = true
			continue
		}
		if takes(candidate) {
			return candidate
		}
	}
	// The same push-blocked fallback selectFixerAgent uses, held to the
	// same untried-agent rule.
	if blocked && opts.FixerLanePushCapable != nil {
		for _, lane := range append(append([]string(nil), PushCapableFixerFallbacks...), opts.FixerExtraLanes...) {
			if opts.FixerLanePushCapable(lane) && takes(lane) {
				return lane
			}
		}
	}
	return ""
}

// rerouteCanPushWorkflows reports whether agent may take a fix for pr when
// the PR edits .github/workflows/**: it must be able to push those files to
// the PR's repo (planFixer's rule), or the reroute would hand the fix to an
// agent whose push GitHub refuses.
func rerouteCanPushWorkflows(agent string, pr PullRequest, opts DispatchOptions, touchesWorkflows func() bool) bool {
	pushes := opts.FixerPushesWorkflows
	if pushes == nil || touchesWorkflows == nil || !touchesWorkflows() {
		return true
	}
	return pushes(agent, pr.Repo)
}

// RerouteFixReason heads a rerouted fix's prompt when no agent name is
// known; rerouteFixAggregate names the agents that already tried.
const RerouteFixReason = "Reroute: the fixer agents that already tried this pull request did not clear the review, so this attempt goes to a different agent. Fix what the review describes and change nothing else."

// rerouteFixAggregate prepends the reroute's reason to agg, naming the
// agents that already tried, so the prompt and the delivered fix record
// carry what the policy did (the audit trail beside the state's own
// per-agent FixAttempt rows).
func rerouteFixAggregate(agg Aggregate, tried []string) Aggregate {
	reason := RerouteFixReason
	if len(tried) > 0 {
		reason = "Reroute: " + strings.Join(tried, ", ") + " already tried this pull request and did not clear the review, so this attempt goes to a different agent. Fix what the review describes and change nothing else."
	}
	agg.Reasons = append([]string{reason}, agg.Reasons...)
	return agg
}

// RerouteProbe names a fixer agent none of repo#number's recorded attempts
// ran on, or "" when there is none. The read side of the reroute policy
// (stage engine, tracker): it answers from the dispatch state and the
// configured agent capabilities, without a PullRequest; the dispatcher
// remains the authority (it also knows the PR's lane and runtime liveness).
type RerouteProbe func(state DispatchState, repo string, number int) string

// NewRerouteProbe builds the probe over opts' candidates through the
// dispatcher's own enumeration (untriedFixerFor). A PR's lane, its workflow
// files and runtime liveness are not known to a reader, so the probe and
// the dispatcher can still disagree; WithRerouteGrant then defers to the
// dispatcher's park (rerouteRefusedSinceLastFix).
func NewRerouteProbe(opts DispatchOptions) RerouteProbe {
	return func(state DispatchState, repo string, number int) string {
		return untriedFixerFor(state, PullRequest{Repo: repo, Number: number}, opts, nil)
	}
}

// RerouteProbeFromConfig builds the probe from the hive's configuration.
// Runtime liveness (a paused agent) is the dispatcher's to enforce: a probe
// hit the dispatcher cannot deliver parks the head on its next cycle.
func RerouteProbeFromConfig(cfg *config.Config) RerouteProbe {
	if cfg == nil {
		return nil
	}
	opts := DispatchOptions{
		FixerAgent:          cfg.Review.FixerAgent,
		FixerFallbackAgents: cfg.Review.EffectiveFixerFallbackAgents(),
		FixerPushBlocked:    cfg.AgentPushBlocked,
	}
	for name, ac := range cfg.EnabledAgents() {
		opts.Agents = append(opts.Agents, CapabilityFromConfig(name, ac))
	}
	return NewRerouteProbe(opts)
}

// RerouteView is the reroute policy as a reader sees it: how many attempts
// past the re-engagement cap may still be spent, and the probe for an
// untried fixer agent. The zero value disables the grant.
type RerouteView struct {
	Attempts int
	Probe    RerouteProbe
}

// RerouteViewFromConfig resolves the view from the hive's configuration
// (review.fix_exhausted_reroute_attempts; nil cfg disables).
func RerouteViewFromConfig(cfg *config.Config) RerouteView {
	if cfg == nil {
		return RerouteView{}
	}
	return RerouteView{Attempts: cfg.Review.EffectiveFixExhaustedRerouteAttempts(), Probe: RerouteProbeFromConfig(cfg)}
}

// WithRerouteGrant clears an exhausted status's reason while the reroute
// policy can still offer the head a fixer agent its recorded attempts never
// ran on: the budget is unspent, the probe names a candidate, and the
// dispatcher has not already refused the reroute for this head. The stage
// engine then keeps the PR fixing until the dispatcher kicks the reroute or
// parks it, mirroring the direction and regression grants.
func (s FixDispatchStatus) WithRerouteGrant(state DispatchState, view RerouteView, repo string, number int, head string) FixDispatchStatus {
	if !s.Exhausted() || !RerouteBudgetOpen(s.Attempts, view.Attempts) || view.Probe == nil {
		return s
	}
	if rerouteRefusedSinceLastFix(state, repo, number, head, s.LastDispatched) {
		return s
	}
	if view.Probe(state, repo, number) == "" {
		return s
	}
	s.Reason = ""
	return s
}

// rerouteRefusedSinceLastFix reports whether the dispatcher parked head on
// the fix cap (FixAttemptsExhaustedHumanDecisionReason) no earlier than the
// newest fix kicked for the PR. The dispatcher plans a changes_requested
// head every pass and tries the reroute before it parks, so such a hold
// means it found no untried agent it could deliver to (the PR's lane,
// workflow-file pushes, a paused agent) — things the probe cannot see.
// Without this the probe would keep clearing the exhaustion and the head
// would read as fixing while nobody works it.
func rerouteRefusedSinceLastFix(state DispatchState, repo string, number int, head string, lastDispatched time.Time) bool {
	for _, h := range state.Human {
		if h.Number != number || !sameRepoLoose(h.Repo, repo) || h.Reason != FixAttemptsExhaustedHumanDecisionReason {
			continue
		}
		if strings.TrimSpace(head) != "" && !SameHeadSHA(h.HeadSHA, head) {
			continue
		}
		if !h.UpdatedAt.Before(lastDispatched) {
			return true
		}
	}
	return false
}
