package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/classify"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/escalate"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/evidence/benchmarks"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/notify"
	"github.com/hivecommons/hive/pkg/perspsrc"
	"github.com/hivecommons/hive/pkg/planning"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/rotation"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/tracing"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/worksource"
	"go.opentelemetry.io/otel/attribute"
)

var (
	escalationStoreOnce sync.Once
	escalationStore     *escalation.Store
)

// getEscalationStore lazily loads the shared fix-loop ledger (staleness clock +
// distinct-SHA attempt counts + re-engagement caps). It is the SINGLE
// loop-safety/dedup authority shared by the re-engagement paths (#2 merge
// watcher, #3 claim release, #4 reaper) and the human-escalation sweep, so they
// all agree on which red PRs are stale, how many times each has been
// re-nudged, and which have crossed the human-escalation threshold.
func getEscalationStore() *escalation.Store {
	escalationStoreOnce.Do(func() {
		escalationStore = escalation.Load(escalation.DefaultLedgerPath)
	})
	return escalationStore
}

// reviewerPassedHead is the head the reviewer lane's escalation ledger records
// a pass on for this PR, "" when the lane has never passed on it. The review
// planner reads the `reviewer-passed` label as an approval only when this is
// the PR's current head: the label is not bound to a commit, the ledger is.
func reviewerPassedHead(fullRepo string, number int) string {
	store := getEscalationStore()
	if store == nil {
		return ""
	}
	sha, _, ok := store.ReviewerPass(fullRepo, number)
	if !ok {
		return ""
	}
	return sha
}

// hivePRObservations projects the enumerated hive-authored PRs into escalation
// observations (repo fully-qualified, Red == a required check failed). Shared
// by recordRedStaleness and the reaper so both classify PRs identically.
//
// owners maps "org/repo#number" to the agent that opened the PR (see
// auditPRAgents); pass nil when ownership is not needed. Shared/base CI
// breakage is classified across every PR in the pass before human and
// non-Hive observations are removed. A green PR is counter-evidence, and an
// independent human-authored PR must confirm the shared failure.
func hivePRObservations(cfg *config.Config, actionable *github.ActionableResult, owners map[string]string) []escalation.Observation {
	if actionable == nil {
		return nil
	}
	all := allEscalationObservations(cfg, actionable, owners)
	agentObs := all[:0]
	for i, pr := range actionable.PRs.Items {
		// A merge train's own pull request is the merge engine's: it splits a
		// red one, and a fix pushed there closes it (hivecommons/hive#28351).
		// A person's pull request on a borrowed train branch name is an
		// ordinary one, so it keeps its observation.
		if hive := isHiveAgentAuthor(cfg, pr.Author); hive && !pr.IsTrainBranchPR(hive) {
			agentObs = append(agentObs, all[i])
		}
	}
	return agentObs
}

func allEscalationObservations(cfg *config.Config, actionable *github.ActionableResult, owners map[string]string) []escalation.Observation {
	all := make([]escalation.Observation, 0, len(actionable.PRs.Items)+len(actionable.PRs.Held))
	for _, pr := range actionable.PRs.Items {
		all = append(all, escalationObservation(cfg, pr, owners))
	}
	for _, pr := range actionable.PRs.Held {
		all = append(all, escalationObservation(cfg, pr, owners))
	}
	escalation.MarkSharedFailures(all)
	return all
}

// escalationObservation projects one enumerated PR into the fix-loop ledger's
// view of it. Red means a required check concluded failure. Pending means this
// pass could not conclude CI at all — checks still running, no check runs, or
// (per EnrichCIStatus) the check-run fetch errored — which the ledger must
// treat as "no information", never as "went green". A PR red only on checks
// outside a known required set (an advisory continue-on-error job) is Pending
// too: not Red, so it draws no fix kick, spends no re-dispatch budget and is
// never escalated, but not green either, so the ledger keeps its history and
// a needs-human label stays where it is. Labeled mirrors the forge's
// needs-human label so the ledger and the label can never disagree about
// whether a PR has already been handed to a human. Labels carry the PR's
// current forge labels so Sweep can reconcile reviewer-lane verdicts
// (label-only edits: needs-human removed, reviewer-passed added) back into
// the ledger (#5511, gap G1).
//
// RequiredGreen narrows that advisory-only Pending case to a settled head
// whose every required check passed (requiredChecksGreenOnly), which is what
// lets Sweep lift a needs-human the hive raised itself without waiting for
// the advisory check to turn green too.
func escalationObservation(cfg *config.Config, pr github.PullRequest, owners map[string]string) escalation.Observation {
	repo := pr.Repo
	if !strings.Contains(repo, "/") && cfg.Project.Org != "" {
		repo = cfg.Project.Org + "/" + repo
	}
	heldOnly := heldOnlyByNeedsHuman(pr)
	red := pr.HasFailingRequiredCheck() && !heldOnly
	return escalation.Observation{
		Repo:               repo,
		Number:             pr.Number,
		HeadSHA:            pr.HeadSHA,
		HeadTree:           pr.HeadTree,
		Red:                red,
		Pending:            !red && !heldOnly && pr.CIStatus != "success",
		CIRunning:          red && pr.CIChecksRunning,
		Labeled:            escalation.HasNeedsHumanLabel(pr.Labels),
		Excerpt:            pr.CIFailureExcerpt,
		Labels:             pr.Labels,
		FailingChecks:      pr.FailingChecks,
		Agent:              owners[escalation.Key(repo, pr.Number)],
		IndependentControl: isIndependentCIControl(cfg, pr),
		TransientTriaged:   red && pr.TransientCITriaged,
		RequiredGreen:      !red && requiredChecksGreenOnly(pr),
		AwaitingDecision:   needsDecisionParkLabel(pr.Labels) != "",
	}
}

// heldOnlyByNeedsHuman reports a settled head whose only failing check is
// native-queue-policy, failing only because needs-human is on the PR: the
// policy script refuses a needs-human PR before it reads any evidence
// (.github/scripts/native-queue-policy.cjs ineligibleReason), so while the
// label is on that check cannot pass and its red says nothing about the
// code. Without this, the hive's own needs-human kept its escalation "red"
// on a repository with no required checks, and the green un-park never
// fired (hivecommons/hive#25403, seen on #25338). The failure message read
// for the check — the annotations, or the excerpt a restored listing keeps —
// must name needs-human as the only blocking label, so a red provider, a
// draft, another hold or a fork head still reads as red.
func heldOnlyByNeedsHuman(pr github.PullRequest) bool {
	if pr.CIStatus != "failure" || pr.CIChecksRunning || !escalation.HasNeedsHumanLabel(pr.Labels) {
		return false
	}
	return len(pr.FailingChecks) == 1 && pr.RedOnlyForNeedsHuman(pr.FailingChecks[0])
}

// requiredChecksGreenOnly reports a head whose CI has settled red while
// every failing check lies outside the base branch's required set and every
// required check passed, on a PR GitHub reports mergeable with only checks it
// does not require failing. All of these must hold:
//   - CI concluded failure with no check still running (CIChecksRunning; a
//     head with no failure that is still running is "pending", never this);
//   - the required set the hive resolved for the base branch (rulesets,
//     classic protection, or declared auto_merge.required_checks) is known,
//     non-empty and fully reported with none failing
//     (OnlyNonRequiredChecksFailing), and each required check completed on
//     the head with conclusion success, neutral or skipped
//     (ProtectionFacts.RequiredChecksPassed), so a required check that was
//     cancelled, timed out, never ran or is still queued keeps it false;
//   - GitHub reports the PR mergeable, with mergeable_state "unstable":
//     mergeable, with only checks it does not require failing;
//   - the reviewer lane left no verdict that keeps needs-human in place on
//     purpose (reviewer-recommend-close, reviewer-handoff).
//
// The facts come from the enumeration pass's own CI enrichment: no API call.
func requiredChecksGreenOnly(pr github.PullRequest) bool {
	return pr.CIStatus == "failure" &&
		!pr.CIChecksRunning &&
		pr.OnlyNonRequiredChecksFailing() &&
		pr.Protection.RequiredChecksPassed &&
		pr.Mergeable == github.MergeableYes &&
		strings.EqualFold(pr.MergeableState, "unstable") &&
		!hasAnyLabel(pr.Labels, scheduler.ReviewerRecommendCloseLabel, scheduler.ReviewerHandoffLabel)
}

// hasAnyLabel reports whether labels carries any of want, ignoring case.
func hasAnyLabel(labels []string, want ...string) bool {
	return slices.ContainsFunc(labels, func(l string) bool {
		return slices.ContainsFunc(want, func(w string) bool { return strings.EqualFold(l, w) })
	})
}

// redPRFixOwner resolves who should be asked to repair a red PR: the agent the
// audit trail attributes it to, or — when that agent is unattributed — the
// fleet's primary PR creator, exactly the default formatRedPRFixData applies
// to an unattributed ci-failing.json row. Keeping the two in step is what lets
// a hook predicate (`t.agent == "scanner"`) and the FIX-BEFORE-NEW block name
// the same owner (hivecommons/hive#9474).
func redPRFixOwner(agent string) string {
	if agent = strings.TrimSpace(agent); agent != "" {
		return agent
	}
	return review.DefaultFixerAgent
}

// isHiveAgentAuthor reports whether a PR author is one of OUR agents — the
// configured ai_author, the App bot identity agents author as, or another
// bot account — excluding the dependency bots (github.IsDependencyBotAuthor):
// nothing in the hive opened those and no hive agent iterates on them, so a
// red one is not a fix loop to break — escalating it only pages a human with
// "1 distinct fix attempts" about a crate bump the bot rebases on its own.
// Shared by every fix-loop path (staleness clock, reaper, escalation sweep)
// so they classify PRs identically.
func isHiveAgentAuthor(cfg *config.Config, author string) bool {
	if author == "" {
		return false
	}
	if author == cfg.Project.AIAuthor {
		return true
	}
	if eff := cfg.EffectiveAIAuthor(); eff != "" && author == eff {
		return true
	}
	return strings.HasSuffix(author, "[bot]") && !github.IsDependencyBotAuthor(author)
}

// isIndependentCIControl reports whether a PR supplies human-authored evidence
// independent of Hive. Bot-authored and Hive-attributed contributor-relay PRs
// cannot prove that a failure also affects unrelated human work.
func isIndependentCIControl(cfg *config.Config, pr github.PullRequest) bool {
	return !isHiveAgentAuthor(cfg, pr.Author) && !pr.AuthorNonHuman && !pr.HiveAttributed
}

// recordRedStaleness updates the shared staleness clock (first-seen-red per red
// head SHA) for every hive-authored PR in this pass. It must run before the
// claim guard and the reaper so their StaleRed() reads reflect the current tick.
// A disabled escalation subsystem skips it (the whole fix-loop machinery is off).
//
// It also fires the escalation_red hook for each red PR, WITH the owning agent
// on the payload: the catalog and hooks.md have always documented `agent` on
// this transition, but nothing ever set it, so a predicate like
// `t.agent == "scanner"` could never match (hivecommons/hive#9474).
func recordRedStaleness(cfg *config.Config, actionable *github.ActionableResult) {
	if cfg.Escalation.Disabled || actionable == nil {
		return
	}
	owners := auditPRAgents(cfg.Project.Org, time.Now().Add(-auditPRAttributionWindow), "")
	obs := hivePRObservations(cfg, actionable, owners)
	getEscalationStore().ObserveRed(obs)
	// Trusted-bot PRs are folded in only so their transient-triaged head can
	// owe the one re-run (dependency_bot_transient_rerun.go); they fire no
	// hook and stay out of the fix loop.
	if botObs := dbrTrustedBotObservations(cfg, actionable); len(botObs) > 0 {
		getEscalationStore().ObserveRed(botObs)
	}
	for _, ob := range obs {
		if !ob.Red {
			continue
		}
		hookDispatcher().Fire(context.Background(), hooks.Payload{
			Transition: hooks.TransitionEscalationRed,
			Repo:       ob.Repo,
			Agent:      redPRFixOwner(ob.Agent),
			Reason:     "required CI check red",
			Attrs: map[string]string{
				hooks.AttrPR: strconv.Itoa(ob.Number),
				"head_sha":   ob.HeadSHA,
				"excerpt":    ob.Excerpt,
			},
		})
	}
}

// fixKicker is the out-of-band kick path the re-engagement lanes deliver
// through. crux.Runtime satisfies it via agentKicker, which is the same
// adapter the governor tick's replan lane uses.
type fixKicker interface {
	Kick(agent, message string) error
}

// agentAvailability reports whether a kick could reach an agent: it must be
// present and unpaused in the runtime, and not paused in every governor mode.
// Busy-agent fallback remains opt-in.
func agentAvailability(cfg *config.Config, mgr crux.Runtime) func(string) bool {
	return func(name string) bool {
		if name == "" || (cfg != nil && !cadenceReachable(cfg, name)) {
			return false
		}
		useFallbacks := cfg != nil && cfg.Review.EffectiveFixerFallbackAfterUndeliverable() != 0
		if useFallbacks && !configuredFixerAgent(cfg, name) {
			return false
		}
		if mgr == nil {
			return true
		}
		// An audit owner can outlive its runtime entry, e.g. after scale-down.
		// IsPaused alone returns false for both an unpaused agent and a missing one.
		st, err := mgr.GetStatusFast(name)
		if err != nil || st == nil || st.Paused || st.State == crux.StatePaused {
			return false
		}
		if !useFallbacks {
			return true
		}
		now := time.Now()
		if st.ProviderErrorBackoffUntil.After(now) {
			return false
		}
		// A fallback already refusing input cannot pick up another repair.
		if name != redPRFixOwner(cfg.Review.FixerAgent) && slices.Contains(cfg.Review.EffectiveFixerFallbackAgents(), name) && st.KicksUndeliverable > 0 {
			return false
		}
		return !fixerUndeliverable(cfg.Review, st, now)
	}
}

// fixerUndeliverable only reads the busy episode; it never interrupts the
// agent's turn. Old transcript activity alone must not disqualify an idle
// agent, and a missing transcript is unknown rather than proof of silence.
func fixerUndeliverable(cfg config.ReviewConfig, st *crux.Process, now time.Time) bool {
	threshold := cfg.EffectiveFixerFallbackAfterUndeliverable()
	if threshold == 0 || st == nil || st.KicksUndeliverable == 0 {
		return false
	}
	return st.KicksUndeliverable >= threshold ||
		(!st.LastTranscriptActivity.IsZero() && now.Sub(st.LastTranscriptActivity) >= st.Config.EffectiveBusyNoActivityThreshold())
}

// reviewFixerAvailability adds runtime liveness only for opted-in hives.
func reviewFixerAvailability(cfg *config.Config, mgr crux.Runtime) func(string) bool {
	if cfg.Review.EffectiveFixerFallbackAfterUndeliverable() == 0 {
		return nil
	}
	return agentAvailability(cfg, mgr)
}

// cadenceReachable reports whether ANY governor mode gives the agent a cadence
// that is not paused/off. An agent with no cadence entry at all is treated as
// reachable: "nothing schedules it" is a fleet-configuration signal of its own
// (NoCadenceAgents), and refusing to route repairs to it would silently widen
// this gate into an agent-disablement policy.
func cadenceReachable(cfg *config.Config, name string) bool {
	configured := false
	for mode := range cfg.Governor.Modes {
		cad := cfg.CadenceValueForMode(name, mode)
		if cad == "" {
			continue
		}
		configured = true
		if !cad.IsPaused() {
			return true
		}
	}
	return !configured
}

// ownerReEngageCooldown is the minimum spacing between two re-engagements of a
// PR owned by this agent: its slowest configured cadence, so a budget of six
// attempts cannot be spent inside a single cadence window where no kick the
// owner could answer would ever fit. The escalation store floors it at
// ReEngageCooldown and caps it at MaxReEngageCooldown.
func ownerReEngageCooldown(cfg *config.Config, name string) time.Duration {
	if cfg == nil || name == "" {
		return 0
	}
	var slowest time.Duration
	for mode := range cfg.Governor.Modes {
		cad := cfg.CadenceValueForMode(name, mode)
		if cad == "" || cad.IsPaused() {
			continue
		}
		d, err := time.ParseDuration(strings.TrimSpace(cad.Interval()))
		if err == nil && d > slowest {
			slowest = d
		}
	}
	return slowest
}

// resolveRedPRFixer picks the agent a stuck red PR's fix kick should go to: its
// owner, else the configured review fixer agent, else the fleet's default
// fixer, then the optional fallback list. Busy candidates are excluded by
// agentAvailability only when that list is configured.
// It returns "" when no candidate is reachable, which tells the caller to leave
// the PR alone rather than spend budget nobody can answer.
//
// A candidate whose mode cannot push to a PR branch (config.AgentPushBlocked,
// e.g. an ISSUES_ONLY scanner) is never chosen: its token is minted without
// contents: write, so the rework could never land (hivecommons/hive#20677).
// Only when a candidate was skipped for that reason are the enabled builder
// lanes in review.PushCapableFixerFallbacks tried last, so a hive where nobody
// is push-blocked routes exactly as before.
func resolveRedPRFixer(cfg *config.Config, owner string, available func(string) bool) string {
	return resolveRedPRFixerWith(cfg, owner, available, false)
}

// resolvePushCapableRedPRFixer asks about capability, not liveness: the
// first candidate that could take the PR's rework once it is free. Unlike
// resolveRedPRFixer with a nil availability, a candidate must also be a
// configured, enabled, unpaused, kickable agent, so a disabled fallback never
// counts as a pusher.
func resolvePushCapableRedPRFixer(cfg *config.Config, owner string) string {
	return resolveRedPRFixerWith(cfg, owner, nil, true)
}

func resolveRedPRFixerWith(cfg *config.Config, owner string, available func(string) bool, requireConfigured bool) string {
	candidates := []string{redPRFixOwner(owner), strings.TrimSpace(cfg.Review.FixerAgent), review.DefaultFixerAgent}
	candidates = append(candidates, cfg.Review.EffectiveFixerFallbackAgents()...)
	blocked := false
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if cfg.AgentPushBlocked(c) {
			blocked = true
			continue
		}
		if requireConfigured && !configuredFixerAgent(cfg, c) {
			continue
		}
		if available == nil || available(c) {
			return c
		}
	}
	if !blocked {
		return ""
	}
	for _, c := range append(append([]string(nil), review.PushCapableFixerFallbacks...), extraPushCapableFixerLanes(cfg)...) {
		if !pushCapableBuilderLane(cfg, c) {
			continue
		}
		if available == nil || available(c) {
			return c
		}
	}
	return ""
}

// extraPushCapableFixerLanes lists, sorted, the configured push-capable agents
// beyond the built-in fallback lanes. When the owner and every configured
// fixer cannot push, the hive uses one of these rather than stopping, so a
// hive whose builders have custom names still repairs its red PRs
// (hivecommons/hive#24923).
func extraPushCapableFixerLanes(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	for name := range cfg.Agents {
		if slices.Contains(review.PushCapableFixerFallbacks, name) || !pushCapableBuilderLane(cfg, name) {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// fixerCandidatePushCapableReason is the Reason of a candidate that can take a fix.
const fixerCandidatePushCapableReason = "push-capable"

// fixerCandidateStatus classifies one fixer candidate: its mode and either why
// the hive would refuse it or fixerCandidatePushCapableReason. The escalation
// comment and `hive doctor` share it so they cannot drift.
func fixerCandidateStatus(cfg *config.Config, name string) escalation.FixerCandidate {
	c := escalation.FixerCandidate{Name: name}
	switch ac, ok := cfg.Agents[name]; {
	case !ok:
		c.Reason = "not configured in this hive"
	case !ac.Enabled:
		c.Reason = "disabled"
	case ac.Paused:
		c.Reason = "paused"
	case ac.OnDemand || !ac.UsesGovernorKick():
		c.Reason = "not kick-driven, so it cannot receive a fix kick"
	default:
		c.Mode = cfg.AgentInteractionMode(name).String()
		if cfg.AgentPushBlocked(name) {
			c.Reason = "its credential cannot push contents in this mode"
		} else {
			c.Reason = fixerCandidatePushCapableReason
		}
	}
	return c
}

// noPusherDetail explains why no fixer could take a PR owned by owner: the
// owner and its mode, each candidate and why it was refused, and the agent to
// name as review.fixer_agent.
func noPusherDetail(cfg *config.Config, owner string) *escalation.NoPusherDetail {
	if cfg == nil {
		return nil
	}
	owner = redPRFixOwner(owner)
	d := &escalation.NoPusherDetail{Owner: owner, OwnerMode: cfg.AgentInteractionMode(owner).String()}
	names := []string{owner, strings.TrimSpace(cfg.Review.FixerAgent), review.DefaultFixerAgent}
	names = append(names, cfg.Review.EffectiveFixerFallbackAgents()...)
	names = append(names, review.PushCapableFixerFallbacks...)
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		c := fixerCandidateStatus(cfg, name)
		d.Candidates = append(d.Candidates, c)
	}
	// Prefer an agent that already pushes; otherwise raise the mode of the
	// first configured kick-driven builder.
	var raise string
	var agentNames []string
	for name := range cfg.Agents {
		agentNames = append(agentNames, name)
	}
	sort.Strings(agentNames)
	for _, name := range agentNames {
		if !configuredFixerAgent(cfg, name) {
			continue
		}
		if cfg.AgentInteractionMode(name).CanPush() {
			d.Suggested, d.SuggestedMode = name, ""
			return d
		}
		if raise == "" && cfg.AgentInteractionMode(name).CanCreateIssues() {
			raise = name
		}
	}
	if raise != "" {
		d.Suggested, d.SuggestedMode = raise, "ISSUES_AND_PRS"
	}
	return d
}

// fixerConfigWarnings names every enabled agent whose red PRs the hive could
// not repair: its mode cannot push and no fixer resolves for it. It lets an
// operator learn at startup, not when a PR is already escalated.
func fixerConfigWarnings(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	var names []string
	for name, ac := range cfg.Agents {
		if ac.Enabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if noPushCapableRedPRFixer(cfg, name) {
			out = append(out, fmt.Sprintf("red PRs owned by agent %q cannot be repaired: its mode %s cannot push and no push-capable fixer is configured; set review.fixer_agent to an enabled agent in mode ISSUES_AND_PRS or above", name, cfg.AgentInteractionMode(name)))
		}
	}
	return out
}

// draftFixesFor converts the draft fix branches recorded for a PR.
func draftFixesFor(repo string, number int) []escalation.DraftFix {
	var out []escalation.DraftFix
	for _, d := range github.DraftFixesFor(repo, number) {
		out = append(out, escalation.DraftFix{Branch: d.Branch})
	}
	return out
}

// configuredFixerAgent reports whether name is an agent of this hive that a
// fix kick could reach once it is free: configured, enabled, not paused, not
// on-demand, and taking governor kicks.
func configuredFixerAgent(cfg *config.Config, name string) bool {
	if cfg == nil {
		return false
	}
	ac, ok := cfg.Agents[name]
	return ok && ac.Enabled && !ac.Paused && !ac.OnDemand && ac.UsesGovernorKick()
}

// noPushCapableReworkReason is the hand-to-a-person reason PR rework records
// when the agent that opened the PR cannot push in its mode and no
// push-capable agent can take the rework (hivecommons/hive#20677).
const noPushCapableReworkReason = "the agent that opened it cannot push to the PR branch in its mode and no push-capable agent is available"

// pushCapableBuilderLane reports whether a built-in fallback lane may take
// PR-branch rework: it must be a configured, enabled, unpaused agent whose
// mode can push. Unlike the configured candidates, a built-in name the hive
// never configured is not an agent at all.
func pushCapableBuilderLane(cfg *config.Config, name string) bool {
	return configuredFixerAgent(cfg, name) && cfg.AgentInteractionMode(name).CanPush()
}

// noPushCapableRedPRFixer reports whether a red PR has NO agent that could push
// its repair, whatever their runtime liveness: every candidate's mode is
// push-blocked. The escalation sweep hands such a PR to a human at once rather
// than spending its re-dispatch budget on agents that cannot push
// (hivecommons/hive#20677). Busy or paused agents do not count here: that is
// backpressure, retried on a later pass.
func noPushCapableRedPRFixer(cfg *config.Config, owner string) bool {
	if cfg == nil || !cfg.AgentPushBlocked(redPRFixOwner(owner)) {
		return false
	}
	return resolvePushCapableRedPRFixer(cfg, owner) == ""
}

// redPRFixOwnSignoffExec is the `git rebase --exec` step the no-dco repair
// advice names (stagelabels.OwnSignoffRebaseExec): it signs off only the
// agent's own commits, never a person's (hivecommons/hive#19102).
const redPRFixOwnSignoffExec = stagelabels.OwnSignoffRebaseExec

// redPRFixKick renders the targeted FIX-BEFORE-NEW kick a re-engagement
// delivers. It names ONE PR — the stuck one — with its evidence, so the kick is
// answerable on its own rather than relying on the owner's next cadence kick
// happening to carry the ci-failing.json block.
//
// held says whether the hive's ACMM gate holds the PR for a maintainer
// (shouldHoldAgentPR): then green CI does not merge it, and the kick must not
// promise that it will (hivecommons/hive#20044).
func redPRFixKick(o escalation.Observation, rerouted, held bool) string {
	return redPRFixKickFor(o, rerouted, false, held)
}

// redPRFixKickFor is redPRFixKick with the reason a rerouted repair left its
// owner: ownerCannotPush says the owner's mode cannot push to the branch
// (hivecommons/hive#20677), so the owner's findings on the PR are input to
// this repair rather than the repair itself.
func redPRFixKickFor(o escalation.Observation, rerouted, ownerCannotPush, held bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "🔴 FIX-BEFORE-NEW — %s#%d is red and has not moved\n\n", o.Repo, o.Number)
	switch {
	case rerouted && ownerCannotPush:
		fmt.Fprintf(&b, "Its owning agent (%s) cannot push to this branch in its current mode, so this repair is routed to you. Treat any findings it left on the PR as advisory input.\n\n", redPRFixOwner(o.Agent))
	case rerouted:
		fmt.Fprintf(&b, "Its owning agent (%s) is not reachable right now, so this repair is routed to you.\n\n", redPRFixOwner(o.Agent))
	}
	b.WriteString("Repair it BEFORE claiming new issues or opening any new PR:\n")
	// `no-dco` is written on every managed repo but gates only where DCO is
	// enforced (hivecommons/hive#12544): a re-sign is the first repair only
	// when a DCO check is among the failures. Elsewhere — a Renovate-style
	// bot branch in a repo with no DCO gate — demanding a force-pushed
	// re-sign would rewrite a branch nothing asked to change.
	if slices.Contains(o.Labels, stagelabels.NoDCOLabel) {
		if slices.ContainsFunc(o.FailingChecks, github.IsDCOContext) {
			fmt.Fprintf(&b, "  FIRST (required): the PR is %s, a commit is missing its Signed-off-by. Sign off ONLY the commits you authored: gh pr checkout %d --repo %s → git rebase <base> --exec %s → git push --force-with-lease\n", stagelabels.NoDCOLabel, o.Number, o.Repo, redPRFixOwnSignoffExec)
			b.WriteString("  NEVER add your Signed-off-by to a commit someone else wrote (git rebase --signoff signs every commit in the range, theirs too): leave their commits as they are and comment on the PR asking the author to sign them off.\n")
			b.WriteString("  THEN fix any failing CI the same way.\n")
		} else {
			fmt.Fprintf(&b, "  Note: the PR carries %s, but no DCO check is failing here; re-sign its commits only if this repository asks for it. Fix the failing CI first.\n", stagelabels.NoDCOLabel)
		}
	}
	fmt.Fprintf(&b, "  gh pr checkout %d --repo %s → fix → git commit -s → git push\n", o.Number, o.Repo)
	// The merge-request re-engagement path reaches this kick for a person's
	// PR too (hivecommons/hive#19110: a coverage fix pushed as the lane
	// failed the squash sign-off check), and the hook knows no author.
	b.WriteString("  If the PR's author is a person, not the hive App or a bot: " + stagelabels.PersonPRAgentCommitRule + "\n")
	b.WriteString("Push to the SAME branch. Do NOT open a replacement PR.\n")
	b.WriteString("After the push, STOP: do not watch, poll, or sleep on CI (no gh run watch/view loops).\n")
	if held {
		fmt.Fprintf(&b, "At this level the PR carries `%s`, so green CI does not merge it: it merges after a maintainer reviews it and removes that label; if checks are still queued, end the turn.\n", github.ReadyForReviewLabelName())
	} else {
		b.WriteString("The automerge sweep merges the PR once it is green; if checks are still queued, end the turn.\n")
	}
	// An infra verdict must reach the hive as a marker, not prose: four
	// "infrastructure, not this change" comments on projectbluefin/common#1647
	// were invisible to the fix loop, which kicked again until the PR
	// escalated, and a lane then pushed an empty "retrigger CI" commit.
	b.WriteString("If the failure is infrastructure, not this change (runner lost, no space left, a package\n")
	b.WriteString("mirror or download dropping the connection): do NOT push anything — no empty, no-op or\n")
	b.WriteString("\"retrigger CI\" commit; a push re-arms review fences and can dismiss approvals. Leave ONE\n")
	fmt.Fprintf(&b, "comment with the evidence that ends with the transient_marker printed by\n  hive-baseline-check.sh %s '<failing check>' %d --json\n", o.Repo, o.Number)
	b.WriteString("(one per failing check), then end the turn. Once every failing check carries one, Hive\n")
	b.WriteString("re-runs the failed jobs itself, once.\n")
	b.WriteString("If the fix needs something only a person can decide (an instruction on the PR rules it out), push nothing: leave one comment that names the decision and ends with \"Reply `/hive decision …` to unblock it.\" (the exact reply), then end the turn. While the PR is parked for that decision, this head is not re-dispatched.\n")
	if o.HeadSHA != "" {
		fmt.Fprintf(&b, "\nhead: %s\n", o.HeadSHA)
	}
	if len(o.FailingChecks) > 0 {
		fmt.Fprintf(&b, "failing: %s\n", strings.Join(o.FailingChecks, ", "))
	}
	if excerpt := strings.TrimSpace(o.Excerpt); excerpt != "" {
		if runes := []rune(excerpt); len(runes) > redPRFixKickExcerptRunes {
			excerpt = string(runes[:redPRFixKickExcerptRunes]) + "…"
		}
		fmt.Fprintf(&b, "\nevidence:\n%s\n", excerpt)
	}
	return b.String()
}

// redPRFixKickExcerptRunes bounds the CI evidence carried in a targeted fix
// kick, matching the FIX-BEFORE-NEW block's own budget.
const redPRFixKickExcerptRunes = 400

// mergeReEngageHook builds the Fix #2 re-engagement callback for the merge
// watcher. It normalizes the repo, resolves the PR's owner, DELIVERS a targeted
// fix kick to it (or to the fallback fixer when the owner is unreachable), and
// only then records the attempt under the shared escalation store's per-red-SHA
// cap. Passing an empty head SHA tells the store to reuse the red head SHA it
// last observed for this PR (the eval cycle's ObserveRed keeps it current), so
// the merge watcher does not need to re-fetch the head. Returns false when the
// cap is exhausted or no kick could be delivered, so the watcher can log that
// the escalation path now owns the PR. A disabled escalation subsystem yields a
// nil hook (watcher falls back to quarantine-only).
//
// Delivery is the point: before hivecommons/hive#9472 this only incremented a
// counter, so a PR could be escalated as "6 automated fix re-dispatches" having
// never been mentioned to any agent.
func mergeReEngageHook(cfg *config.Config, kicker fixKicker, available func(string) bool, logger *slog.Logger) github.MergeReEngageFunc {
	if cfg.Escalation.Disabled {
		return nil
	}
	fullRepo := func(repo string) string {
		if !strings.Contains(repo, "/") && cfg.Project.Org != "" {
			return cfg.Project.Org + "/" + repo
		}
		return repo
	}
	return func(repo string, number int) bool {
		full := fullRepo(repo)
		owners := auditPRAgents(cfg.Project.Org, time.Now().Add(-auditPRAttributionWindow), "")
		o := escalation.Observation{
			Repo:   full,
			Number: number,
			Agent:  owners[escalation.Key(full, number)],
		}
		// Empty head SHA: reuse the store's tracked current red SHA for this PR
		// (do not reset the cap counter). The eval cycle records it via
		// ObserveRed; if the store has never seen this PR red, the store still
		// allows the first MaxReEngagements nudges.
		return deliverReEngagement(cfg, getEscalationStore(), o, "", kicker, available, logger)
	}
}

// agentNoteHook records every agent note the issue-request relay posts in the
// escalation store, against the PR's tracked red head: a note saying that
// head is blocked on a person's decision holds re-dispatch while the PR is
// parked for it, and the escalation comment quotes the latest note
// (hivecommons/hive#22265). A disabled escalation subsystem yields nil.
func agentNoteHook(cfg *config.Config) github.AgentNoteFunc {
	if cfg.Escalation.Disabled {
		return nil
	}
	return func(repo string, number int, agent, body string) {
		if !strings.Contains(repo, "/") && cfg.Project.Org != "" {
			repo = cfg.Project.Org + "/" + repo
		}
		getEscalationStore().RecordAgentNote(repo, number, agent, body)
	}
}

// agentNoteOn is the latest agent note recorded on the observed head, nil
// when there is none.
func agentNoteOn(o escalation.Observation) *escalation.AgentNote {
	if n, ok := getEscalationStore().AgentNoteOn(o.Repo, o.Number, o.HeadSHA); ok {
		return &n
	}
	return nil
}

// deliverReEngagement is the one place a fix re-dispatch is both SENT and
// COUNTED. It resolves a reachable fixer, checks the budget without spending
// it, delivers the kick, and only records the attempt once the kick was
// accepted: an undeliverable kick (agent not running, provider backoff,
// restart) must not consume a PR's budget and strand it in needs-human
// (hivecommons/hive#9472).
func deliverReEngagement(
	cfg *config.Config,
	store *escalation.Store,
	o escalation.Observation,
	headSHA string,
	kicker fixKicker,
	available func(string) bool,
	logger *slog.Logger,
) bool {
	if store.TransientRerunOwed(o.Repo, o.Number, headSHA) {
		// An agent already triaged this head's failure as infrastructure;
		// a fix kick could only produce the same comment again and spend
		// the budget that escalates the PR (projectbluefin/common#1647).
		// rerunTransientTriagedPRs re-runs the failed jobs instead.
		if logger != nil {
			logger.Debug("re-engagement held: failure triaged as transient, hive re-runs the failed jobs",
				"repo", o.Repo, "pr", o.Number)
		}
		return false
	}
	if store.TransientRerunRefused(o.Repo, o.Number, headSHA) {
		// Same triage, but GitHub refused the re-run: a fixer can only repeat
		// that nothing needs changing. The next escalation sweep asks a person
		// to re-run the jobs.
		if logger != nil {
			logger.Debug("re-engagement held: failure triaged as transient, the hive may not re-run the failed jobs",
				"repo", o.Repo, "pr", o.Number)
		}
		return false
	}
	fixer := resolveRedPRFixer(cfg, o.Agent, available)
	if fixer == "" {
		// Nobody can be asked right now. Charging budget here is what escalated
		// red strategist PRs on a pack that pauses strategist in every mode.
		if logger != nil {
			logger.Info("re-engagement skipped: no reachable fixer agent",
				"repo", o.Repo, "pr", o.Number, "owner", redPRFixOwner(o.Agent))
		}
		return false
	}
	if !store.ReEngageEligible(o.Repo, o.Number, headSHA, ownerReEngageCooldown(cfg, fixer)) {
		return false
	}
	if kicker == nil {
		return false
	}
	// The repository's own level decides the hold (hivecommons/hive#28677): a
	// repository held below the hive's level is written at that level, so a PR
	// there is held as it would be if the whole hive ran at it.
	held := shouldHoldAgentPR(redPRFixOwner(o.Agent), o.Repo, cfg.EffectiveACMMLevelForRepo(o.Repo), cfg.AgentOwnsRepo, cfg.IsRedTeamAgent)
	kick := redPRFixKickFor(o, fixer != redPRFixOwner(o.Agent), cfg.AgentPushBlocked(redPRFixOwner(o.Agent)), held)
	if err := kicker.Kick(fixer, kick); err != nil {
		if logger != nil {
			level := slog.LevelWarn
			// Active-turn and pool contention are expected backpressure: retry on
			// a later sweep. Keep below WARN so slogfeed does not file a runtime
			// defect for a busy agent or healthy shared pool (#15350, #23575).
			if isKickBackpressureErr(err) {
				level = slog.LevelInfo
			}
			logger.Log(context.Background(), level, "re-engagement kick undeliverable; budget not charged",
				"repo", o.Repo, "pr", o.Number, "agent", fixer, "error", err)
		}
		return false
	}
	if logger != nil && fixer != redPRFixOwner(o.Agent) {
		logger.Info("re-engagement routed to fallback fixer", "repo", o.Repo, "pr", o.Number,
			"owner", redPRFixOwner(o.Agent), "agent", fixer)
	}
	store.RecordReEngagement(o.Repo, o.Number)
	return true
}

// deliverDiagnosedFix sends the one extra fix dispatch a PR the hive
// escalated at the fix-loop cap earns once a hive agent's triage names the
// fix (escalation.NoteNamesFix), carrying that diagnosis in the kick. The
// grant is spent only when the kick is delivered, and never again for the
// same escalation: the PR keeps needs-human, a green head lifts it through
// the ordinary un-park, and a still red head stays with the person
// (hivecommons/hive#23854). A diagnosis written against an older head is not
// delivered: its line numbers may be stale after a push.
func deliverDiagnosedFix(
	cfg *config.Config,
	store *escalation.Store,
	o escalation.Observation,
	kicker fixKicker,
	available func(string) bool,
	logger *slog.Logger,
) {
	note, ok := store.DiagnosedFixDue(o.Repo, o.Number)
	if !ok || kicker == nil {
		return
	}
	if note.SHA != "" && o.HeadSHA != "" && note.SHA != o.HeadSHA {
		if logger != nil {
			logger.Info("diagnosed fix skipped: head moved since the diagnosis",
				"repo", o.Repo, "pr", o.Number, "diagnosed_sha", note.SHA, "head_sha", o.HeadSHA)
		}
		return
	}
	fixer := resolveRedPRFixer(cfg, o.Agent, available)
	if fixer == "" {
		return
	}
	// The repository's own level decides the hold (hivecommons/hive#28677): a
	// repository held below the hive's level is written at that level, so a PR
	// there is held as it would be if the whole hive ran at it.
	held := shouldHoldAgentPR(redPRFixOwner(o.Agent), o.Repo, cfg.EffectiveACMMLevelForRepo(o.Repo), cfg.AgentOwnsRepo, cfg.IsRedTeamAgent)
	kick := redPRFixKickFor(o, fixer != redPRFixOwner(o.Agent), cfg.AgentPushBlocked(redPRFixOwner(o.Agent)), held) +
		diagnosedFixKickSection(note)
	if err := kicker.Kick(fixer, kick); err != nil {
		if logger != nil {
			// Same level policy as deliverReEngagement: backpressure stays at
			// INFO so slogfeed does not file a defect for a busy agent.
			level := slog.LevelWarn
			if isKickBackpressureErr(err) {
				level = slog.LevelInfo
			}
			logger.Log(context.Background(), level, "diagnosed fix kick undeliverable; grant not spent",
				"repo", o.Repo, "pr", o.Number, "agent", fixer, "error", err)
		}
		return
	}
	store.RecordDiagnosedFixSent(o.Repo, o.Number)
	if logger != nil {
		logger.Info("escalated PR: one diagnosed fix dispatched",
			"repo", o.Repo, "pr", o.Number, "agent", fixer, "diagnosed_by", note.Agent)
	}
}

// diagnosedFixKickSection tells the fixer why an escalated PR is being
// dispatched and quotes the diagnosis it must apply.
func diagnosedFixKickSection(n escalation.AgentNote) string {
	var b strings.Builder
	who := "a hive agent"
	if n.Agent != "" {
		who = "`" + n.Agent + "`"
	}
	fmt.Fprintf(&b, "\nThis PR carries `%s`: the fix loop escalated it at its cap. After the escalation %s posted a FIX_DIFF diagnosis naming the fix, so the hive grants this ONE more fix pass. Apply the diagnosis below, push to the same branch, and leave the `%s` label in place: it comes off by itself once CI is green on the head. If the diagnosis does not hold, comment on the PR saying why and push nothing more; no further automated pass follows.\n\n", escalation.NeedsHumanLabel, who, escalation.NeedsHumanLabel)
	b.WriteString("Diagnosis:\n\n")
	for _, line := range strings.Split(n.Text, "\n") {
		if line == "" {
			b.WriteString(">\n")
			continue
		}
		b.WriteString("> " + line + "\n")
	}
	return b.String()
}

// reapStuckRedPRs is Fix #4: the governor's backstop sweep. For each
// hive-authored PR that is red on a required check AND stale (StaleRed) AND not
// already escalated to a human, it DELIVERS a targeted FIX-BEFORE-NEW kick to
// the PR's owner (or the fallback fixer when the owner is unreachable) and
// records the re-engagement only if that kick was accepted — deduped and capped
// via the escalation store. Entirely generic: it keys only off check state +
// staleness, never a linter.
func reapStuckRedPRs(
	cfg *config.Config,
	actionable *github.ActionableResult,
	escalatedPRs map[string]bool,
	kicker fixKicker,
	available func(string) bool,
	logger *slog.Logger,
) {
	if cfg.Escalation.Disabled || actionable == nil {
		return
	}
	store := getEscalationStore()
	owners := auditPRAgents(cfg.Project.Org, time.Now().Add(-auditPRAttributionWindow), "")
	for _, o := range hivePRObservations(cfg, actionable, owners) {
		if !o.Red {
			continue
		}
		if o.Shared {
			// Every failing check is red across the fleet: the PR is not
			// broken, a shared incident is. Nudging its owner to "fix" it
			// wastes budget on work that cannot succeed (hivecommons/hive#9473).
			continue
		}
		key := escalation.Key(o.Repo, o.Number)
		if escalatedPRs[key] {
			// Already handed to a human (needs-human label); kick builders skip
			// it and we must not re-dispatch automated fixes, except the one
			// dispatch a fix-naming diagnosis earns (hivecommons/hive#23854).
			deliverDiagnosedFix(cfg, store, o, kicker, available, logger)
			continue
		}
		if !store.StaleRed(o.Repo, o.Number, o.HeadSHA) {
			continue // still churning (fresh red SHA) — leave it to the fix agent
		}
		if !deliverReEngagement(cfg, store, o, o.HeadSHA, kicker, available, logger) {
			// Cap reached, cooldown not elapsed, or nothing could be delivered.
			// The distinct-SHA escalation path owns it from here.
			continue
		}
		logger.Info("reaper: re-dispatched fix for stuck red PR",
			"repo", o.Repo, "pr", o.Number, "head_sha", o.HeadSHA,
			"re_engagements", store.ReEngagements(o.Repo, o.Number))
	}
}

// runEscalationSweep folds this enumeration pass into the fix-loop breaker
// ledger and fires the one-time escalation actions (evidence comment +
// needs-human label + ntfy) for any agent-authored PR that just crossed the
// threshold of distinct failed fix attempts. Returns the full set of
// escalated PR keys so the work-list writers can flag them. Deterministic by
// design: no agent judgment is involved in counting, evidence, or the
// stop-order. Human-authored PRs are never escalated.
//
// The two forge writes go through forge.IssueWriter rather than *github.Client
// so the evidence lands on whichever forge the hive is actually configured for
// (see governorForge in forgewire.go). On a GitHub hive the writer IS the
// *github.Client this used to take, so nothing about that path changed.
//
// rec receives a KindBlocked lifecycle event for each newly-escalated PR
// (#5656); a nil rec is a no-op, matching the other timeline producers.
func runEscalationSweep(
	ctx context.Context,
	cfg *config.Config,
	writer forge.IssueWriter,
	actionable *github.ActionableResult,
	notifier *notify.Notifier,
	rec lifecycleRecorder,
	logger *slog.Logger,
) map[string]bool {
	escalated := map[string]bool{}
	if cfg.Escalation.Disabled || writer == nil || actionable == nil {
		return escalated
	}
	// The fix attempts on a red head are spent: under the one rule
	// (hivecommons/hive#27691) that is the stuck state, not a question. The
	// label still takes the pull request out of the fix lanes.
	ctx = github.WithParkIntent(ctx, github.ParkIntent{
		Producer: "escalation-sweep",
		Facts:    askpolicy.Facts{Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, CI: askpolicy.CIRed, WorkerFailed: true},
		Tried:    askpolicy.StepsSpent(),
	})
	getEscalationStore()

	type prMeta struct{ checks []string }
	meta := map[string]prMeta{}
	prByKey := map[string]*github.PullRequest{}
	owners := auditPRAgents(cfg.Project.Org, time.Now().Add(-auditPRAttributionWindow), "")
	all := allEscalationObservations(cfg, actionable, owners)
	itemCount := len(actionable.PRs.Items)

	obs := all[:0]
	for i, o := range all {
		var pr *github.PullRequest
		if i < itemCount {
			pr = &actionable.PRs.Items[i]
		} else {
			pr = &actionable.PRs.Held[i-itemCount]
		}
		if pr.IsTrainBranchPR(isHiveAgentAuthor(cfg, pr.Author)) {
			continue // the merge engine's own; never a fixer's or a person's
		}
		if pr.ReporterTrustReason != "" {
			escalationStore.SetReporterTrustReason(o.Repo, o.Number, pr.ReporterTrustReason)
		}
		if (i >= itemCount || !isHiveAgentAuthor(cfg, pr.Author)) && pr.ReporterTrustReason == "" {
			continue
		}
		// No agent can push this PR's repair: escalate now instead of
		// re-dispatching rework that would be refused (#20677).
		// Resolve the owner the way the ci-failing row does (prFixAgent), so
		// the sweep and the FIX-BEFORE-NEW row agree on who can push.
		o.NoPushCapableFixer = o.Red && noPushCapableRedPRFixer(cfg, prFixAgent(*pr, o.Agent))
		obs = append(obs, o)
		meta[escalation.Key(o.Repo, o.Number)] = prMeta{checks: o.FailingChecks}
		prByKey[escalation.Key(o.Repo, o.Number)] = pr
	}
	for i := range obs {
		confirmRequiredGreenLabelProvenance(ctx, writer, &obs[i], logger)
	}
	results := escalationStore.Sweep(obs, cfg.Escalation.EffectiveThreshold())

	for _, o := range obs {
		key := escalation.Key(o.Repo, o.Number)
		r, ok := results[key]
		if !ok {
			continue
		}
		if r.Unparked {
			// The sweep returned this PR to the automated lane by itself: its
			// head went green, every required check passed on a head red
			// only on non-required checks (an escalation the hive raised),
			// or the shared incident it escalated over cleared. Take the
			// label off (retried on later passes until a pass sees it gone)
			// and say why, once.
			unparkEscalatedPR(ctx, writer, o, r, logger)
			continue
		}
		if r.Escalated {
			escalated[key] = true
		}
		if r.NeedsLabel && !o.Labeled {
			// Escalated on an earlier pass but the label never landed (the
			// AddLabels call failed). Retry the LABEL ONLY — the evidence
			// comment already reached the human and must not be repeated.
			if err := writer.AddLabels(ctx, o.Repo, o.Number, []string{escalation.NeedsHumanLabel}); err != nil {
				logger.Warn("escalation label retry failed", "repo", o.Repo, "pr", o.Number, "error", err)
			} else {
				escalationStore.MarkLabelApplied(o.Repo, o.Number)
			}
		}
		if !r.NewlyEscala {
			continue
		}
		escalated[key] = true
		excerpt := o.Excerpt
		if excerpt == "" {
			excerpt = escalationStore.Excerpt(o.Repo, o.Number)
		}
		// A PR that re-escalates AFTER a reviewer-lane pass reaches its human
		// with a structured hand-off note (#5617 item 3): what the reviewer
		// left on the branch, when, and that no second automated pass is
		// coming. Before this, the only thing distinguishing that hand-off
		// from a first escalation was the label set.
		ev := escalation.Evidence{
			Attempts:      r.Attempts,
			FailingChecks: meta[key].checks,
			SharedChecks:  r.SharedChecks,
			Excerpt:       excerpt,
			Exhausted:     r.Exhausted,
			ReEngagements: r.ReEngagements,
			NoPusher:      r.NoPusher,
			RerunRefused:  r.RerunRefused,
			DraftFixes:    draftFixesFor(o.Repo, o.Number),
			AgentNote:     agentNoteOn(o),
		}
		if r.NoPusher {
			ev.NoPusherDetail = noPusherDetail(cfg, prFixAgent(*prByKey[key], o.Agent))
		}
		body := escalation.CommentBody(ev)
		afterReviewerPass := false
		if sha, at, ok := escalationStore.ReviewerPass(o.Repo, o.Number); ok {
			body = escalation.HandoffCommentBody(ev, escalation.ReviewerHandoff{SHA: sha, At: at})
			afterReviewerPass = true
		}
		if err := writer.CreateIssueComment(ctx, o.Repo, o.Number, body); err != nil {
			// Retry next pass rather than marking escalated with no comment:
			// the whole point is that the evidence reaches a human.
			logger.Warn("escalation comment failed; will retry next pass",
				"repo", o.Repo, "pr", o.Number, "error", err)
			continue
		}
		// Mark escalated BEFORE the label call: once the comment is on the
		// PR, nothing may post it again, whatever happens to the label.
		escalationStore.MarkEscalated(o.Repo, o.Number)
		if err := writer.AddLabels(ctx, o.Repo, o.Number, []string{escalation.NeedsHumanLabel}); err != nil {
			logger.Warn("escalation label failed; will retry next pass", "repo", o.Repo, "pr", o.Number, "error", err)
		} else {
			escalationStore.MarkLabelApplied(o.Repo, o.Number)
		}
		// The escalation IS the real "blocked" lifecycle signal (#5656): a PR
		// out of automated fix attempts, handed to a human. Record it on the
		// item's journey so the panel's Blocked counter reflects reality, not
		// just hook annotations.
		recordBlocked(ctx, rec, cfg.Project.Org, o.Repo, o.Number, r.Attempts, meta[key].checks)
		logger.Info("fix loop escalated to human",
			"repo", o.Repo, "pr", o.Number, "attempts", r.Attempts,
			"failing_checks", strings.Join(meta[key].checks, ","),
			"no_push_capable_fixer", r.NoPusher,
			"rerun_refused", r.RerunRefused)
		if notifier != nil {
			title := "Fix loop escalated"
			detail := fmt.Sprintf("%s#%d red on %d fix attempts — needs a human (see PR comment for the raw error)", o.Repo, o.Number, r.Attempts)
			if r.NoPusher {
				detail = fmt.Sprintf("%s#%d is red and no agent of this hive can push its fix — needs a human (see PR comment)", o.Repo, o.Number)
			}
			if r.RerunRefused {
				detail = fmt.Sprintf("%s#%d is red on an infrastructure failure and the hive may not re-run its checks — a person must re-run them (see PR comment)", o.Repo, o.Number)
			}
			if afterReviewerPass && !r.RerunRefused {
				// Materially more urgent than a first escalation: a reviewer
				// has already had its one pass, so nothing automated remains
				// behind this page.
				title = "Fix loop escalated after reviewer pass"
				detail = fmt.Sprintf("%s#%d red again on %d fix attempts since the reviewer's pass — no further automated pass will run (see PR comment)", o.Repo, o.Number, r.Attempts)
			}
			notifier.Send(title, detail, notify.PriorityHigh)
		}
	}
	return escalated
}

// confirmRequiredGreenLabelProvenance guards the required-green lift
// (Observation.RequiredGreen): before Sweep may remove a needs-human the
// ledger says the hive raised, the newest needs-human event on the PR must
// be the hive App's own `labeled`, read with the same helper the stale-red
// pass uses (staleRedLabelActorReader). It reads only for an observation the
// lift would otherwise act on (labeled, required-green, and
// RequiredGreenLiftDue), so a PR costs at most one events listing per
// un-park. Everything else fails closed by clearing o.RequiredGreen: a
// writer that cannot read label events, or a read error (retried next
// pass). A label a person put back last disowns the escalation
// (DisownEscalation), so it is never read again and never lifted.
func confirmRequiredGreenLabelProvenance(ctx context.Context, writer forge.IssueWriter, o *escalation.Observation, logger *slog.Logger) {
	if !o.RequiredGreen || !o.Labeled || !escalationStore.RequiredGreenLiftDue(o.Repo, o.Number) {
		return
	}
	reader, ok := writer.(staleRedLabelActorReader)
	if !ok {
		o.RequiredGreen = false
		return
	}
	own, err := reader.StaleRedNeedsHumanLabeledByApp(ctx, o.Repo, o.Number)
	if err != nil {
		o.RequiredGreen = false
		logger.Warn("required-green un-park held: could not read the needs-human label events; retrying next pass",
			"repo", o.Repo, "pr", o.Number, "error", err)
		return
	}
	if !own {
		o.RequiredGreen = false
		escalationStore.DisownEscalation(o.Repo, o.Number)
		logger.Info("required-green un-park skipped: needs-human was not last added by the hive App",
			"repo", o.Repo, "pr", o.Number)
	}
}

// labelRemover is the optional forge capability the auto-un-park path needs.
// Every real adapter (GitHub, GitLab, Gitea) implements RemoveLabel on
// forge.Forge; the narrow IssueWriter the sweep takes does not declare it, so
// a writer that cannot remove labels simply leaves the PR labeled and logs.
type labelRemover interface {
	RemoveLabel(ctx context.Context, repo string, number int, label string) error
}

// unparkEscalatedPR performs the forge side of an automatic un-park: the
// needs-human label comes off, and — on the pass that decided it — a one-line
// comment says why. Before hivecommons/hive#9473 nothing did this: a PR
// escalated over a base-branch or runner outage stayed parked after the
// incident cleared, and a labeled PR that went green stayed parked forever,
// because the labeled branch returned before the green branch.
func unparkEscalatedPR(ctx context.Context, writer forge.IssueWriter, o escalation.Observation, r escalation.Result, logger *slog.Logger) {
	remover, ok := writer.(labelRemover)
	if !ok {
		logger.Warn("cannot un-park escalated PR: forge writer cannot remove labels",
			"repo", o.Repo, "pr", o.Number)
		return
	}
	if err := remover.RemoveLabel(ctx, o.Repo, o.Number, escalation.NeedsHumanLabel); err != nil {
		// Retried on the next pass: the ledger keeps asking until a pass
		// observes the label gone.
		logger.Warn("un-park label removal failed; will retry next pass",
			"repo", o.Repo, "pr", o.Number, "error", err)
		return
	}
	if r.UnparkReason == "" {
		return // label-removal retry: the comment was posted on the deciding pass
	}
	if err := writer.CreateIssueComment(ctx, o.Repo, o.Number, escalation.UnparkCommentBody(r.UnparkReason)); err != nil {
		logger.Warn("un-park comment failed", "repo", o.Repo, "pr", o.Number, "error", err)
	}
	logger.Info("escalation un-parked", "repo", o.Repo, "pr", o.Number, "reason", r.UnparkReason)
}

// autoMergeSweepInterval is the minimum spacing between label-queued
// auto-merge sweeps. The sweep piggybacks on the governor eval tick, which can
// fire much more often than once a minute; this floor keeps the sweep from
// hammering the GitHub API on short eval intervals.
const autoMergeSweepInterval = time.Minute

// autoMergeSweepTickBudget is how long the queued automerge sweep may wait
// for its first pacing slot before the sweep is shed to the next cycle.
const autoMergeSweepTickBudget = 5 * time.Second

// taskListSweepInterval is the minimum spacing between task-list sweeps. The
// sweep enumerates every open issue in every repo — much heavier than the
// auto-merge sweep's label-scoped query — and "done" moves at PR-merge cadence,
// so a 15-minute floor keeps the API cost modest while still closing completed
// epics on the same day the last box gets ticked.
const taskListSweepInterval = 15 * time.Minute

// supersessionSweepInterval is the minimum spacing between sweeps that retire
// open PRs whose claimed issue was already closed by a different merged PR.
// It walks open PRs and may inspect issue timelines and file lists, so it uses
// the same conservative cadence as the task-list sweep.
const supersessionSweepInterval = 15 * time.Minute

// duplicateFixSweepInterval is the minimum spacing between sweeps that
// resolve two open PRs fixing the same issue (hivecommons/hive#14799). It
// reuses the open-PR listing the pre-dispatch guard caches and reads check
// runs per pair, so it runs on the supersession cadence.
const duplicateFixSweepInterval = 15 * time.Minute

// dedupeActionSweepInterval is the minimum spacing between dedupe-action
// sweeps (hivecommons/hive#26376). The dedupe agent files its checklists on
// a daily cadence, so a half-hour sweep reacts well inside one agent pass
// while keeping the per-repo checklist search cheap.
const dedupeActionSweepInterval = 30 * time.Minute

// sharedCIRerunInterval is the minimum spacing between shared-CI rerun
// sweeps. Each pass lists recently closed issues per repo and only walks open
// PRs when a [shared-ci] incident closed inside the lookback window, so it
// shares the supersession sweep's cadence.
const sharedCIRerunInterval = 15 * time.Minute

// duplicateSweepInterval is the minimum spacing between duplicate sweeps. It
// is an hour rather than the task-list sweep's fifteen minutes for two
// reasons. Cost: the sweep fingerprints the changed-file set of every open PR,
// which on a large queue is the heaviest read the hive performs (the head-SHA
// cache makes steady-state passes nearly free, but a cold pass is not).
// Signal: duplicates accumulate at human-PR-opening cadence, so nothing is
// lost by noticing one an hour later, while a tighter loop only multiplies the
// chance of editing a suggestion under a reader's cursor.
const duplicateSweepInterval = time.Hour

// runAutoMergeSweepIfDue drains the label-queued auto-merge queue (the human
// "Approved ... for Hive auto-merge" path) at most once per
// autoMergeSweepInterval. All merge-eligibility decisions — queue-approval
// trust, the trusted-merger tier gate (SetMergerAuthorizer), check
// verification — live inside SweepQueuedAutoMerges; this function is only the
// scheduler and the dashboard audit sink.
// rotationTrigger is the PausedTrigger stamped on strand-pauses so rotation's
// auto-resume never resumes a pause it did not create.
const rotationTrigger = "provider-rotation"

// runRotationCheck applies RFC #3958 provider rotation after an eval cycle:
// for each agent not mid-task whose provider was positively measured as
// exhausted for it — its plan used up, or the weekly limit for the agent's
// own model (#26668) — move it to a backend with headroom (any tier);
// when nothing has headroom, pause it loudly (strand). Stranded agents are
// auto-resumed when their provider recovers headroom. Never runs mid-task:
// only idle agents are candidates.
//
// Providers whose probe fails open, or that have none, use the availability
// observed from their agents' own failures (#21342). When no probed provider
// has headroom for the agent, governor.rotation.fallback_ladder targets are
// tried in order before stranding, and each agent's own backend and model
// are restored after the fallback hold window.
func runRotationCheck(ctx context.Context, cfg *config.Config, rotMgr *rotation.Manager, gov *governor.Governor, agentMgr crux.Runtime, logger *slog.Logger) {
	if rotMgr == nil || !cfg.Governor.Rotation.Enabled {
		return
	}
	govState := gov.GetState()
	statuses := agentMgr.AllStatuses()
	rotMgr.SetObservedAvailability(rotation.ObservedAvailabilityFromProcesses(statuses))
	for name, proc := range statuses {
		backend := proc.Config.Backend
		if proc.BackendOverride != "" {
			backend = proc.BackendOverride
		}

		// Auto-resume: a stranded agent whose provider recovered.
		if proc.Paused && proc.PausedTrigger == rotationTrigger {
			if rotMgr.StrandRecoveredForModel(backend, rotationModel(proc)) {
				if err := agentMgr.Resume(ctx, name, rotationTrigger, "provider or model headroom recovered"); err != nil {
					logger.Warn("rotation: auto-resume failed", "agent", name, "error", err)
				} else {
					logger.Info("rotation: auto-resumed stranded agent", "agent", name, "backend", backend)
				}
			}
			continue
		}
		if proc.Paused {
			continue // never touch an operator pause
		}
		// Never rotate mid-task: only idle agents are candidates.
		if proc.State == crux.StateRunning {
			continue
		}

		cadenceS := 0
		if interval := governorShortestActiveInterval(govState, name); interval > 0 {
			cadenceS = int(interval / time.Second)
		}

		if a, due := rotMgr.FallbackRestoreDue(name); due && !rotMgr.ExhaustedForModel(a.OrigBackend, rotationRestoreModel(proc, a)) {
			restoreRotationFallback(agentMgr, rotMgr, name, a, logger)
			continue
		}

		if !rotMgr.ExhaustedForModel(backend, rotationModel(proc)) {
			continue
		}
		_, onLadder := rotMgr.FallbackFor(name)
		next := ""
		if !onLadder {
			next = rotMgr.NextBackendForModel(name, backend, rotationModel(proc), cadenceS)
		}
		if next == "" {
			if target, idx, ok := rotMgr.NextFallback(name, backend); ok {
				if err := agentMgr.SetBackendOverride(name, target.Backend); err != nil {
					logger.Warn("rotation: fallback backend override failed", "agent", name, "to", target.Backend, "error", err)
					continue
				}
				if err := agentMgr.SetModelOverride(name, target.Model); err != nil {
					logger.Warn("rotation: fallback model override failed", "agent", name, "model", target.Model, "error", err)
					// Undo the backend move so the agent never runs the fallback
					// model on the wrong backend; the next cycle retries.
					if rerr := agentMgr.SetBackendOverride(name, proc.BackendOverride); rerr != nil {
						logger.Warn("rotation: fallback backend rollback failed", "agent", name, "error", rerr)
					}
					continue
				}
				rotMgr.RecordFallback(name, idx, backend, proc.BackendOverride, proc.ModelOverride)
				logger.Info("rotation: moved agent down fallback ladder", "agent", name, "from", backend, "to", target.Backend, "model", target.Model, "rung", idx)
				continue
			}
			if a, ok := rotMgr.FallbackFor(name); ok {
				// Ladder spent: put the agent back on its own backend so the
				// strand below auto-resumes when that provider, or the agent's
				// model limit, recovers.
				restoreRotationFallback(agentMgr, rotMgr, name, a, logger)
			}
			// Strand loudly: pause so the agent burns nothing until its
			// provider or model limit recovers; the loop above auto-resumes it.
			if err := agentMgr.Pause(name, rotationTrigger, "no headroom on any provider or for the agent's model (RFC #3958)"); err != nil {
				logger.Warn("rotation: strand-pause failed", "agent", name, "error", err)
			} else {
				logger.Info("rotation: stranding agent, no headroom for its provider or model", "agent", name, "backend", backend, "model", rotationModel(proc))
			}
			continue
		}
		if err := agentMgr.SetBackendOverride(name, next); err != nil {
			logger.Warn("rotation: backend override failed", "agent", name, "to", next, "error", err)
			continue
		}
		logger.Info("rotation: moved agent to new backend", "agent", name, "from", backend, "to", next)
	}
}

// restoreRotationFallback puts an agent parked on the rotation fallback ladder
// back on its own backend and model overrides (#21342).
func restoreRotationFallback(agentMgr crux.Runtime, rotMgr *rotation.Manager, name string, a rotation.FallbackAssignment, logger *slog.Logger) {
	if err := agentMgr.SetBackendOverride(name, a.OrigBackendOverride); err != nil {
		logger.Warn("rotation: fallback restore failed", "agent", name, "to", a.OrigBackend, "error", err)
		return
	}
	if err := agentMgr.SetModelOverride(name, a.OrigModelOverride); err != nil {
		// Keep the assignment so the next cycle retries the restore.
		logger.Warn("rotation: fallback model restore failed", "agent", name, "error", err)
		return
	}
	rotMgr.ClearFallback(name)
	logger.Info("rotation: restored agent from fallback ladder", "agent", name, "backend", a.OrigBackend)
}

// runAutoMergeSweepIfDue runs the governor's automerge sweep: the queued,
// trusted-author and contributor lanes, then the stage-label pass. cfg is
// the configuration the pass runs on (a sweep worker's snapshot); live is
// the hive's config. The per-repository auto-merge switch is on only when
// both say on (applyStageDriverOptions). A nil live means cfg.
func runAutoMergeSweepIfDue(ctx context.Context, ghClient *github.Client, cfg, live *config.Config, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < autoMergeSweepInterval {
		return
	}
	// Housekeeping against the pacer: while a caution window has the pacing
	// queue deeper than this sweep could wait, skip the sweep (it is due
	// again next cycle) rather than queue behind the enumeration.
	if github.ShedLowPriorityTick("automerge:queued-sweep", autoMergeSweepTickBudget) {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	ctx = github.WithPacingClass(ctx, github.PacingLow)
	// governor.automerge covers the queued, trusted-author and contributor-
	// lane sweeps plus the stage-label pass that follows them. The sweep runs
	// on its own cadence in the run loop, so this is a sibling of
	// governor.eval_cycle rather than a child.
	ctx, sweepSpan := tracing.StartSpan(ctx, "governor.automerge")
	defer sweepSpan.End()
	opts := governorAutoMergeOptions(cfg, live, dashSrv, logger)
	syncStageEngineMode(cfg, ghClient, logger)
	audit := func(event automerge.AutoMergeSweepEvent) {
		if dashSrv == nil {
			return
		}
		detail := fmt.Sprintf("repo=%s, pr=%d, author=%s, queued_by=%s, label=%s, tier=%s, head_sha=%s, merge_sha=%s",
			event.Repo, event.Number, event.Author, event.QueuedBy, event.Label, event.Tier, event.HeadSHA, event.MergeSHA)
		dashSrv.AuditLogRecord("system", "automerge-sweep-merged", detail, "", event.Repo, event.Number)
	}
	result, err := automerge.SweepQueuedAutoMerges(ctx, ghClient, opts, automerge.AutoMergeSweepOptions{
		MaxMerges: automerge.DefaultAutoMergeSweepMaxMerges,
		Audit:     audit,
	})
	if err != nil {
		logger.Warn("automerge sweep failed", "error", err)
		return
	}
	if len(result.Merged) > 0 || result.Seen > 0 {
		logger.Info("automerge sweep complete", "seen", result.Seen, "merged", len(result.Merged), "skipped", result.Skipped)
	}
	sweepSpan.SetAttributes(
		attribute.Int("hive.automerge.seen", result.Seen),
		attribute.Int("hive.automerge.merged", len(result.Merged)),
		attribute.Int("hive.automerge.skipped", result.Skipped))
	remaining := automerge.DefaultAutoMergeSweepMaxMerges - len(result.Merged)
	if remaining > 0 && opts.TrustedAuthorPolicy().Enabled {
		trustedResult, trustedErr := automerge.SweepTrustedAuthorAutoMerges(ctx, ghClient, opts, automerge.AutoMergeSweepOptions{
			MaxMerges:              remaining,
			Audit:                  audit,
			SelfAuthoredLaneActive: cfg != nil && cfg.AutoMerge.SelfAuthoredAutoMergeAllowed(cfg.ACMMLevel),
		})
		if trustedErr != nil {
			logger.Warn("trusted-author automerge sweep failed", "error", trustedErr)
		} else {
			result.Seen += trustedResult.Seen
			result.Skipped += trustedResult.Skipped
			result.Merged = append(result.Merged, trustedResult.Merged...)
			if len(trustedResult.Merged) > 0 || trustedResult.Seen > 0 {
				logger.Info("trusted-author automerge sweep complete", "seen", trustedResult.Seen, "merged", len(trustedResult.Merged), "skipped", trustedResult.Skipped)
			}
		}
	}
	remaining = automerge.DefaultAutoMergeSweepMaxMerges - len(result.Merged)
	if remaining > 0 && opts.ContributorLanePolicy().Enabled {
		laneResult, laneErr := automerge.SweepContributorLaneAutoMerges(ctx, ghClient, opts, automerge.AutoMergeSweepOptions{
			MaxMerges:              remaining,
			Audit:                  audit,
			SelfAuthoredLaneActive: cfg != nil && cfg.AutoMerge.SelfAuthoredAutoMergeAllowed(cfg.ACMMLevel),
		})
		if laneErr != nil {
			logger.Warn("contributor-lane automerge sweep failed", "error", laneErr)
		} else {
			result.Seen += laneResult.Seen
			result.Skipped += laneResult.Skipped
			result.Merged = append(result.Merged, laneResult.Merged...)
			if len(laneResult.Merged) > 0 || laneResult.Seen > 0 {
				logger.Info("contributor-lane automerge sweep complete", "seen", laneResult.Seen, "merged", len(laneResult.Merged), "skipped", laneResult.Skipped)
			}
		}
	}
	// Stage labels (#12429): the lanes above each recorded their per-PR
	// reason into the process-shared tracker; one pass writes the labels.
	if stageResult, stageErr := automerge.ApplyStageLabels(ctx, ghClient, opts); stageErr != nil {
		logger.Warn("stage labels reconcile failed", "error", stageErr, "items", stageResult.Items, "writes", stageResult.Writes)
	} else if stageResult.Writes+stageResult.Comments > 0 {
		logger.Info("stage labels reconciled", "items", stageResult.Items, "writes", stageResult.Writes, "comments", stageResult.Comments, "healed", stageResult.Healed)
	}
	hookDispatcher().Fire(context.Background(), hooks.Payload{
		Transition: hooks.TransitionSweepCompleted,
		Reason:     "queued automerge sweep complete",
		Attrs: map[string]string{
			"seen":    strconv.Itoa(result.Seen),
			"merged":  strconv.Itoa(len(result.Merged)),
			"skipped": strconv.Itoa(result.Skipped),
		},
	})
}

// governorAutoMergeOptions builds the governor automerge sweep's engine
// options: its queued, trusted-author and contributor lanes, and the
// stage-label pass that follows them. The stage pass's inputs come from
// applyStageDriverOptions, the helper the engine loop (bootAgentsWith)
// uses too, so both drivers route a PR to the same stage
// (TestStageDriversShareStageOptions). live is the hive's config, which the
// per-repository auto-merge switch is also read from
// (applyStageDriverOptions); nil means cfg.
func governorAutoMergeOptions(cfg, live *config.Config, dashSrv *dashboard.Server, logger *slog.Logger) automerge.Options {
	opts := automerge.Options{
		Logger:                   logger,
		ReviewVerdictHold:        reviewVerdictHoldFunc(logger),
		RecordReviewHoldRelease:  reviewHoldReleaseRecorder(logger),
		MergeQueueBases:          hiveMergeQueueBases,
		IntegrationAdmission:     dashSrv.IntegrationNativeAdmission,
		IntegrationExecution:     dashSrv.IntegrationExecutionRoute,
		IntegrationFilesObserved: dashSrv.IntegrationObserveFiles,
		SelfSatisfyAudit:         selfSatisfyAuditFunc(func() *dashboard.Server { return dashSrv }),
		// Review gate (#12592): the gate the ticker engine gets (main.go).
		// Without it this engine's trusted-author lane merged a head
		// governor.review_gate.mode: enforce (or review.require_approval)
		// should have held (hivecommons/hive#19421).
		ReviewGate: selfMergeReviewGate(cfg, logger, func(e automerge.ReviewGateEvaluation) {
			if dashSrv != nil {
				dashSrv.AuditLogRecord("system", reviewEvaluatedAuditAction, reviewEvaluatedAuditDetail(e), "", e.Repo, e.Number)
			}
		}),
	}
	applyStageDriverOptions(&opts, cfg, live, logger)
	opts.ScanCommitClosingKeywords = true
	// hub.priority_items: the same classifier the engine loop's merge train
	// reads (TestStageDriversWirePriorityItems). Safe on a nil server.
	opts.PriorityItems = dashSrv.PriorityItemClassifier
	// hivecommons/hive#12436: the contribute hub is the stage-072 nudge sink
	// (relay fix-pr tasks). Guarded so a nil hub never becomes a typed-nil
	// interface.
	if hub := dashSrv.ContributeHub(); hub != nil {
		opts.ContributorNudge = hub
	}
	if cfg != nil {
		opts.QueueOnApproveAndUnhold = func(repo string) bool {
			return cfg.AutoMerge.QueueOnApproveAndUnholdAllowed(repo, repoLevelPtr(cfg, repo))
		}
		opts.RepoOnGitHub = func(repo string) bool { return cfg.RepoOnGitHub(repo) }
		opts.RequireCurrentBaseStrict = func(repo string) bool { return cfg.AutoMerge.RequireCurrentBaseStrictFor(repo) }
		opts.MergeForwardTrustedHuman = func(repo string) bool { return cfg.AutoMerge.MergeForwardTrustedHumanFor(repo) }
		opts.MergeTrain = func() automerge.MergeTrainPolicy { return mergeTrainPolicyFrom(cfg) }
		opts.TrustedBotSkipReview = func() bool { return cfg.AutoMerge.TrustedBotSkipsReview() }
		opts.NativeMergeQueue = func() automerge.NativeMergeQueuePolicy {
			q := cfg.AutoMerge.NativeMergeQueue
			return automerge.NativeMergeQueuePolicy{Enabled: q.Enabled, Repos: q.RepoSet(), Bases: q.BaseSet(), SkipCurrentBaseGate: q.SkipCurrentBaseGate, ProbeTTL: q.EffectiveProbeTTL()}
		}
		opts.TrainPullRequest = func() automerge.TrainPullRequestPolicy {
			t := cfg.AutoMerge.TrainPullRequest
			return automerge.TrainPullRequestPolicy{Enabled: t.Enabled, Repos: t.RepoSet(), Bases: t.BaseSet(), BatchSize: t.EffectiveBatchSize(), MaxBuilds: t.EffectiveMaxBuilds(), ProofTTL: t.EffectiveProofTTL(), CheckEvery: t.EffectiveCheckEvery(), MemberWait: t.EffectiveMemberWait(), PartnerWait: t.EffectivePartnerWait(),
				OnlyWhenFaster: t.OpensOnlyWhenFaster(), SingleMergeTime: t.EffectiveSingleMergeTime(), MinSaving: t.EffectiveMinSaving()}
		}
	}
	return opts
}

// legacyFleetReportSweepInterval is how often the hive that watches the
// fleet-report repo looks for standalone "Fleet report:" issues to close.
const legacyFleetReportSweepInterval = github.LegacyFleetReportSweepInterval

// hiveWatchesRepo reports whether repo is one of project.repos.
func hiveWatchesRepo(cfg *config.Config, repo string) bool {
	if cfg == nil {
		return false
	}
	for _, r := range cfg.Project.Repos {
		if strings.EqualFold(strings.TrimSpace(r), strings.TrimSpace(repo)) {
			return true
		}
	}
	return false
}

// runLegacyFleetReportSweepIfDue closes standalone "Fleet report:" issues a
// spoke still on a pre-#13470 build filed directly in the report repo
// (hivecommons/hive#13567). Only the hive that watches that repo runs it —
// it is the one with write access there — at most once per
// legacyFleetReportSweepInterval.
func runLegacyFleetReportSweepIfDue(ctx context.Context, ghClient *github.Client, cfg *config.Config, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil || cfg == nil {
		return
	}
	repo := cfg.Governor.FleetReport.EffectiveRepo()
	if !hiveWatchesRepo(cfg, repo) {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < legacyFleetReportSweepInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	result, err := ghClient.SweepLegacyFleetReportIssues(ctx, github.LegacyFleetReportSweepOptions{
		Repo: repo,
		Audit: func(event github.LegacyFleetReportSweepEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, issue=%d, author=%s, title=%s", event.Repo, event.Number, event.Author, event.Title)
			dashSrv.AuditLogRecord("system", "legacy-fleet-report-closed", detail, "", event.Repo, event.Number)
		},
	})
	if err != nil {
		logger.Warn("legacy fleet report sweep failed", "error", err)
		return
	}
	for _, e := range result.Errors {
		logger.Warn("legacy fleet report sweep: issue skipped", "detail", e)
	}
	if len(result.Closed) > 0 {
		logger.Info("legacy fleet report sweep complete", "scanned", result.Scanned, "closed", len(result.Closed), "skipped", result.Skipped)
	}
}

// runTaskListSweepIfDue closes hive-filed issues whose task-list bodies are
// fully ticked, at most once per taskListSweepInterval. The finding-granularity
// policy (guidance now in every issue-filing template) tells agents to encode
// multi-part deliverables as `- [ ]` boxes; this is the sink that turns those
// boxes into closures. All safety gates — hive-filed only, at-least-one-box,
// all-boxes-ticked, hold-label respected, per-tick cap — live inside
// SweepCompletedTaskListIssues; this function is only the scheduler and the
// dashboard audit sink, mirroring runAutoMergeSweepIfDue above.
func runTaskListSweepIfDue(ctx context.Context, ghClient *github.Client, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < taskListSweepInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	result, err := ghClient.SweepCompletedTaskListIssues(ctx, github.TaskListSweepOptions{
		MaxCloses: github.DefaultTaskListSweepMaxCloses,
		Audit: func(event github.TaskListSweepEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, issue=%d, author=%s, boxes=%d",
				event.Repo, event.Number, event.Author, event.TotalBoxes)
			dashSrv.AuditLogRecord("system", "task-list-sweep-closed", detail, "", event.Repo, event.Number)
		},
	})
	if err != nil {
		logger.Warn("task-list sweep failed", "error", err)
		return
	}
	if len(result.Closed) > 0 || result.Seen > 0 {
		logger.Info("task-list sweep complete", "seen", result.Seen, "closed", len(result.Closed), "skipped", result.Skipped)
	}
	hookDispatcher().Fire(context.Background(), hooks.Payload{
		Transition: hooks.TransitionSweepCompleted,
		Reason:     "task-list sweep complete",
		Attrs: map[string]string{
			"seen":    strconv.Itoa(result.Seen),
			"closed":  strconv.Itoa(len(result.Closed)),
			"skipped": strconv.Itoa(result.Skipped),
		},
	})
}

func runSupersessionSweepIfDue(ctx context.Context, ghClient *github.Client, cfg *config.Config, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < supersessionSweepInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	var supersessionCfg config.SupersessionSweepConfig
	if cfg != nil {
		supersessionCfg = cfg.SupersessionSweep
	}
	result, err := ghClient.SweepSupersededOpenPRs(ctx, github.SupersessionSweepOptions{
		MaxActions:            github.DefaultSupersessionSweepMaxActions,
		CloseContributorPRs:   supersessionCfg.CloseContributorPRs,
		CloseHeldDuplicatePRs: supersessionCfg.CloseHeldDuplicatePRs,
		GracePeriod:           supersessionCfg.GracePeriod,
		HumanChangeRequests:   review.DefaultHumanChangeRequests(),
		DuplicateHeldBy:       stagelabels.Shared().DuplicateHeldBy,
		AutoCloseSuperseded:   func() bool { return cfg == nil || cfg.Governor.AutoCloseSupersededEnabled() },
		ACMMLevelForRepo: func(repo string) int {
			if cfg == nil {
				return 0
			}
			return cfg.EffectiveACMMLevelForRepo(repo)
		},
		Audit: func(event github.SupersessionSweepEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, pr=%d, issue=%s#%d, closer_pr=%d, action=%s",
				event.Repo, event.Number, event.IssueRepo, event.Issue, event.CloserPR, event.Action)
			if event.Outcome != "" {
				detail += ", reason=" + event.Outcome
			}
			if len(event.ExtraFiles) > 0 {
				detail += ", extra_files=" + strings.Join(event.ExtraFiles, ";")
			}
			if event.Reason != "" {
				detail += ", reason=" + event.Reason
			}
			dashSrv.AuditLogRecord("system", github.SupersessionSweepAuditPrefix+event.Action, detail, "", event.Repo, event.Number)
		},
	})
	if err != nil {
		logger.Warn("supersession sweep failed", "error", err)
		return
	}
	if len(result.Closed) > 0 || len(result.Commented) > 0 || len(result.Resolved) > 0 || result.Seen > 0 {
		logger.Info("supersession sweep complete", "seen", result.Seen, "closed", len(result.Closed), "commented", len(result.Commented), "resolved", len(result.Resolved), "skipped", result.Skipped)
	}
	hookDispatcher().Fire(context.Background(), hooks.Payload{
		Transition: hooks.TransitionSweepCompleted,
		Reason:     "supersession sweep complete",
		Attrs: map[string]string{
			"seen":      strconv.Itoa(result.Seen),
			"closed":    strconv.Itoa(len(result.Closed)),
			"commented": strconv.Itoa(len(result.Commented)),
			"resolved":  strconv.Itoa(len(result.Resolved)),
			"skipped":   strconv.Itoa(result.Skipped),
		},
	})
}

// runDuplicateFixSweepIfDue resolves same-issue duplicate open PRs
// (hivecommons/hive#14799, hivecommons/hive#26367) at most once per
// duplicateFixSweepInterval: on each base line the most ready PR stays
// (merge labels, head approval, green checks, a green mergeable fresh head,
// the more complete diff, then the older), every other hive PR is closed as
// duplicate-of:<keeper>, a person's PR gets the comment only, a close the
// sweep announced but could not finish is retried, and the rare
// keeper-red-loser-green case is parked for the owner. It follows the
// pre-dispatch guard's switch: scanner.skip_issues_with_open_pr off turns
// this off too, since both exist to keep one issue on one PR.
func runDuplicateFixSweepIfDue(ctx context.Context, ghClient *github.Client, cfg *config.Config, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	if cfg != nil && !cfg.Scanner.IsSkipIssuesWithOpenPR() {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < duplicateFixSweepInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	result, err := ghClient.SweepDuplicateFixPRs(ctx, github.DuplicateFixSweepOptions{
		MaxActions: github.DefaultDuplicateFixSweepMaxActions,
		Audit: func(event github.DuplicateFixEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, pr=%d, issue=%s#%d, keeper_pr=%d, action=%s, reason=%s",
				event.Repo, event.Number, event.IssueRepo, event.Issue, event.KeeperPR, event.Action, event.Reason)
			dashSrv.AuditLogRecord("system", github.DuplicateFixSweepAuditPrefix+event.Action, detail, "", event.Repo, event.Number)
		},
	})
	if err != nil {
		logger.Warn("duplicate-fix sweep failed", "error", err)
		return
	}
	if result.Pairs > 0 {
		logger.Info("duplicate-fix sweep complete", "pairs", result.Pairs, "closed", len(result.Closed), "commented", len(result.Commented), "escalated", len(result.Escalated), "skipped", result.Skipped)
	}
}

// runDedupeActionSweepIfDue acts on the dedupe agent's verified findings
// (hivecommons/hive#26376). Off unless scanner.act_on_dedupe_findings is
// set: the agent's checklist stays a recommendation until the operator opts
// in. On, it reads each open checklist the hive's own App wrote, re-verifies
// every row itself (both PRs open on the same base with the subject adding
// nothing the survivor lacks; an App-filed issue with no claim, open pull
// request, hold label or newer person comment), and performs the write.
func runDedupeActionSweepIfDue(ctx context.Context, ghClient *github.Client, cfg *config.Config, dashSrv *dashboard.Server, logger *slog.Logger) {
	if ghClient == nil || cfg == nil || !cfg.Scanner.IsActOnDedupeFindings() {
		return
	}
	result, err := ghClient.SweepDedupeChecklistActions(ctx, github.DedupeActionSweepOptions{
		MaxActions: github.DefaultDedupeActionSweepMaxActions,
		Audit: func(event github.DedupeActionEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, checklist=%d, row=%s, number=%d, survivor=%d, action=%s, reason=%s",
				event.Repo, event.Checklist, event.RowKind, event.Number, event.Survivor, event.Action, event.Reason)
			dashSrv.AuditLogRecord("system", github.DedupeActionSweepAuditPrefix+event.Action, detail, "", event.Repo, event.Number)
		},
	})
	if err != nil {
		logger.Warn("dedupe-action sweep failed", "error", err)
		return
	}
	if result.Rows > 0 {
		logger.Info("dedupe-action sweep complete", "checklists", result.Checklists, "rows", result.Rows, "closed", result.Closed, "commented", result.Commented, "escalated", result.Escalated, "suppressed", result.Suppressed, "skipped", result.Skipped)
	}
}

// requiredCheckDriftSweepInterval is how often the guard re-reads branch
// protection and recent workflow evidence. A configuration change is rare,
// so this is cheap housekeeping rather than a hot path.
const requiredCheckDriftSweepInterval = 20 * time.Minute

// runRequiredCheckDriftSweepIfDue detects a branch-protection configuration
// no workflow can satisfy (hivecommons/pluk: protection required
// `test (22)` while the workflow published `test (ubuntu-latest, 22)`).
// It never edits protection; each finding is logged with the exact
// recommendation and recorded for the dashboard health surface and the
// commit-CI reason rewrite.
func runRequiredCheckDriftSweepIfDue(ctx context.Context, ghClient *github.Client, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < requiredCheckDriftSweepInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	result, err := ghClient.SweepRequiredCheckDrift(ctx, github.RequiredCheckDriftOptions{})
	if err != nil {
		logger.Warn("required-check drift sweep failed", "error", err)
		return
	}
	drift, unknown := 0, 0
	for _, f := range result.Findings {
		if f.Unknown {
			unknown++
			logger.Info("required-check drift unknown: branch protection could not be read", "repo", f.Repo, "detail", f.Summary())
			continue
		}
		for _, m := range f.Mismatches {
			drift++
			logger.Warn("required-check drift: no workflow publishes the required context",
				"repo", f.Repo,
				"required", m.Required,
				"closest_published", m.ClosestPublished,
				"kind", m.Kind,
				"recommendation", m.Recommendation)
		}
	}
	if result.Scanned > 0 {
		logger.Info("required-check drift sweep complete", "scanned", result.Scanned, "drift", drift, "unknown", unknown)
	}
}

// runSharedCIRerunSweepIfDue re-runs failed jobs on open PRs deferred to a
// [shared-ci] incident that has since closed (hivecommons/hive#12253), at most
// once per sharedCIRerunInterval. Gates and dedupe live in
// SweepSharedCIReruns; this is the scheduler and dashboard audit sink.
func runSharedCIRerunSweepIfDue(ctx context.Context, ghClient *github.Client, cfg *config.Config, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	if cfg != nil && !cfg.SharedCIRerun.IsEnabled() {
		return
	}
	// CI pressure (#22650): enforce parks the shared-CI re-runs on each
	// repo whose queue is busy or worse (SkipRepo, before any API call).
	// When every watched repo is parked the sweep returns without spending
	// its interval, so the re-runs go out on the first sweep after the
	// level drops; otherwise the parked repos wait for the next sweep.
	gate := newCIPressureGate(cfg, "shared_ci_rerun", logger)
	if cfg != nil && gate.allParked(cfg.ActiveRepos()) {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < sharedCIRerunInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	result, err := ghClient.SweepSharedCIReruns(ctx, github.SharedCIRerunOptions{
		MaxPRs:   github.DefaultSharedCIRerunMaxPRs,
		SkipRepo: gate.parked,
		Audit: func(event github.SharedCIRerunEvent) {
			if dashSrv == nil {
				return
			}
			incidents := make([]string, len(event.Incidents))
			for i, n := range event.Incidents {
				incidents[i] = "#" + strconv.Itoa(n)
			}
			detail := fmt.Sprintf("repo=%s, pr=%d, incident=%s, head=%s, runs=%d",
				event.Repo, event.Number, strings.Join(incidents, ","), event.HeadSHA, len(event.RunIDs))
			if event.BaseUpdated {
				detail += ", base_updated=true"
			}
			dashSrv.AuditLogRecord("system", "shared-ci-rerun", detail, "", event.Repo, event.Number)
		},
	})
	if err != nil {
		logger.Warn("shared-ci rerun sweep failed", "error", err)
		return
	}
	if len(result.Rerun) > 0 {
		logger.Info("shared-ci rerun sweep complete", "incidents", result.Incidents, "seen", result.Seen, "rerun", len(result.Rerun), "skipped", result.Skipped)
	}
}

// blockedIssuesSweepInterval is how often the periodic sweep reconciles open
// issues carrying the `blocked` label.
const blockedIssuesSweepInterval = 5 * time.Minute

func runBlockedIssuesSweepIfDue(ctx context.Context, ghClient *github.Client, cfg *config.Config, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < blockedIssuesSweepInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	var repos []string
	if cfg != nil {
		repos = cfg.Project.Repos
	}
	res, err := ghClient.SweepBlockedIssues(ctx, github.BlockedSweepOptions{Repos: repos})
	if err != nil {
		logger.Warn("blocked issues reconciliation sweep failed", "error", err)
	} else if res.Unblocked+res.Retargeted+res.Stripped+res.OwnerSteps+res.Errors > 0 {
		logger.Info("blocked issues reconciliation sweep complete", "items", res.Items, "unblocked", res.Unblocked, "retargeted", res.Retargeted, "help_wanted_stripped", res.Stripped, "owner_steps_taken", res.OwnerSteps, "errors", res.Errors)
	}
	// The same sweep holds PRs on the open pull requests their Depends-on
	// lines name, and optionally waits for builds after they land.
	prRes, err := ghClient.SweepBlockedPRDependencies(ctx, github.BlockedSweepOptions{Repos: repos, WaitForBaseChecks: cfg.WaitForBaseChecks})
	if err != nil {
		logger.Warn("blocked PR dependency sweep: a repository could not be listed", "error", err)
	}
	if prRes.Placed+prRes.Marked+prRes.Unblocked+prRes.Suppressed+prRes.Errors > 0 {
		logger.Info("blocked PR dependency sweep complete", "prs", prRes.PRs, "placed", prRes.Placed, "marked", prRes.Marked, "released_by_person", prRes.Released, "unblocked", prRes.Unblocked, "suppressed", prRes.Suppressed, "errors", prRes.Errors)
	}
}

// runDuplicateSweepIfDue clusters open PRs by changed-file set and suggests
// which one to keep, at most once per duplicateSweepInterval
// (hivecommons/hive#7469 capability B).
//
// Fail-closed and opt-in at both levels. `duplicate_sweep.enabled` is off by
// default, so a hive that has not asked for this performs no extra API calls
// at all; `duplicate_sweep.post_comments` is a SECOND, separately-off grant
// for the write, so the natural first configuration is a report-only pass an
// operator can read in the log before the hive says anything on a
// contributor's PR.
//
// The sweep only ever comments. It does not close, label, approve or merge,
// and the reviewer gains no permission from its existence: the write is the
// hive's own App token going through the same canary-gated, scrubbed comment
// path every other hive-authored comment uses.
func runDuplicateSweepIfDue(ctx context.Context, cfg *config.Config, ghClient *github.Client, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil || cfg == nil || !cfg.DuplicateSweep.Enabled {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < duplicateSweepInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	result, err := ghClient.SweepDuplicatePRs(ctx, github.DuplicateSweepOptions{
		PostComments:  cfg.DuplicateSweep.PostComments,
		MaxComments:   cfg.DuplicateSweep.MaxComments,
		MaxPRsPerRepo: cfg.DuplicateSweep.MaxPRsPerRepo,
		BotAuthors:    cfg.DuplicateSweep.BotAuthors,
		Audit: func(event github.DuplicateSweepEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, survivor=%d, superseded=%d, confidence=%s, commented=%d",
				event.Repo, event.Survivor, len(event.Superseded), event.Confidence, len(event.Commented))
			dashSrv.AuditLogRecord("system", "duplicate-sweep-suggested", detail, "", event.Repo, event.Survivor)
		},
	})
	if err != nil {
		logger.Warn("duplicate sweep reported a problem", "error", err)
	}
	if result == nil {
		return
	}
	if len(result.Clusters) > 0 || result.Scanned > 0 {
		logger.Info("duplicate sweep complete",
			"scanned", result.Scanned,
			"skipped", result.Skipped,
			"clusters", len(result.Clusters),
			"commented", result.Commented,
			"post_comments", cfg.DuplicateSweep.PostComments)
	}
	hookDispatcher().Fire(context.Background(), hooks.Payload{
		Transition: hooks.TransitionSweepCompleted,
		Reason:     "duplicate sweep complete",
		Attrs: map[string]string{
			"scanned":   strconv.Itoa(result.Scanned),
			"clusters":  strconv.Itoa(len(result.Clusters)),
			"commented": strconv.Itoa(result.Commented),
		},
	})
}

// sentinelSweepInterval is the reconcile cadence of the full sentinel pass
// (#13379). `pull_request` opened/synchronize/reopened webhooks evaluate the
// named PR as they arrive (runSentinelPREvent); the full pass enumerates
// open PRs from the forgestate cache, skips every head it already evaluated
// without a GitHub call, and exists to catch a PR whose delivery was lost.
// Fifteen minutes bounds how long such a PR sits unlabelled.
const sentinelSweepInterval = github.SentinelReconcileInterval

// sentinelSweepOptions is the one option set both sentinel entry points use,
// so the webhook path and the reconcile pass cannot disagree on label,
// trust or rules. live is the hive's config, which the promotion rules also
// read the per-repository auto-merge switch from (promotionRulesFunc); nil
// means cfg.
func sentinelSweepOptions(cfg, live *config.Config, ghClient *github.Client, dashSrv *dashboard.Server) github.SentinelSweepOptions {
	sc := cfg.Sentinel
	// The Matrix line source only ever sees patches when dashboard.matrix is
	// active (#15934); otherwise PatchObserver stays nil and nothing is kept.
	var patchObserver func(github.SentinelPatchObservation)
	if dashSrv != nil {
		patchObserver = dashSrv.MatrixObserver(cfg.Dashboard.Matrix)
	}
	return github.SentinelSweepOptions{
		PatchObserver:       patchObserver,
		Label:               sc.LabelOrDefault(),
		LabelColor:          config.DefaultSentinelLabelColor,
		LabelDescription:    config.DefaultSentinelLabelDescription,
		Evaluator:           sc.EvaluatorConfig(),
		TrustedAuthor:       sentinelTrustedAuthorFunc(cfg, ghClient),
		TrustedAuthorsBlock: sc.TrustedAuthorsBlock,
		RepoAllowed:         sc.RepoAllowed,
		MaxActions:          sc.MaxActionsOrDefault(),
		// sentinel.auto_refine (#22248): opt-in, default off.
		AutoRefine: sc.AutoRefine,
		Audit: func(event github.SentinelSweepEvent) {
			if dashSrv == nil {
				return
			}
			if event.Cleared {
				// The current head is clean and the hive removed its own
				// label. The ring keeps the earlier head's finding for
				// audit; only the clearance is logged (#19262).
				detail := fmt.Sprintf("repo=%s, pr=%d, author=%s, head=%s, cleared_head=%s",
					event.Repo, event.Number, event.Author, event.HeadSHA, event.ClearedHead)
				dashSrv.AuditLogRecord("system", github.SentinelAlertClearedAuditAction, detail, "", event.Repo, event.Number)
				return
			}
			if event.Released {
				// A maintainer released a sentinel hold as reviewed-benign;
				// the sweep honoured it and recorded the (path, shape)
				// pairs for the Security tab's refinement proposals
				// (#22246). Nothing was written to GitHub for the release.
				detail := fmt.Sprintf("repo=%s, pr=%d, author=%s, head=%s, released_by=%s, paths=%s",
					event.Repo, event.Number, event.Author, event.HeadSHA, event.ReleasedBy, event.ReleaseRecordSummary())
				dashSrv.AuditLogRecord("system", "sentinel-release", detail, "", event.Repo, event.Number)
				// Opt-in auto-refinement (#22248): every pair refined
				// because of this release is audited with the releases
				// at distinct heads that backed it; the journal on the
				// Security tab carries the same list and its Revert.
				for _, auto := range event.AutoRefined {
					supporting := make([]string, 0, len(auto.Releases))
					for _, rel := range auto.Releases {
						supporting = append(supporting, fmt.Sprintf("%s#%d@%s by %s", rel.Repo, rel.Number, rel.Head, rel.ReleasedBy))
					}
					autoDetail := fmt.Sprintf("path=%s, shape=%s, releases=%s", auto.Path, auto.Shape, strings.Join(supporting, "; "))
					dashSrv.AuditLogRecord("system", "sentinel-auto-refine", autoDetail, "", event.Repo, event.Number)
				}
				return
			}
			// Findings the write-back gate refused still reach the Security
			// tab and /api/sentinel: the scan happened, only the GitHub
			// write did not (#writeback containment).
			dashSrv.RecordSentinelFinding(event)
			detail := fmt.Sprintf("repo=%s, pr=%d, author=%s, head=%s, rules=%s",
				event.Repo, event.Number, event.Author, event.HeadSHA, strings.Join(event.Rules(), ","))
			action := "sentinel-alert"
			if event.Suppressed {
				action = "sentinel-finding-suppressed"
				detail += ", suppressed=" + event.SuppressedReason
			}
			dashSrv.AuditLogRecord("system", action, detail, "", event.Repo, event.Number)
		},
		// Per-repo sensitive paths (project.repo_policies[].sentinel_sensitive_paths).
		SensitivePathsForRepo: sentinelRepoSensitivePathsFunc(cfg),
		// Branch-promotion rules (auto_merge.promotions), gated exactly like
		// the promotion merge lane (promotionRulesFunc), and only while the
		// self-authored sweep is running over this client.
		PromotionsForRepo: sentinelPromotionRulesFunc(cfg, live, ghClient),
	}
}

// sentinelRepoSensitivePathsFunc resolves Sentinel's sensitive-path globs for
// one "owner/repo": its project.repo_policies[].sentinel_sensitive_paths
// override, else the hive-wide sentinel.sensitive_paths (or the shipped
// defaults).
func sentinelRepoSensitivePathsFunc(cfg *config.Config) func(repo string) []string {
	return func(repo string) []string {
		paths, _ := cfg.RepoSentinelSensitivePaths(repo)
		return paths
	}
}

// runSentinelPREvent is the dashboard.Dependencies.SentinelPREvent hook: a
// verified `pull_request` opened/synchronize/reopened delivery evaluates
// that one PR now, reading only it and its files. Default on with the
// sweep; `sentinel.enabled: false` disables both.
func runSentinelPREvent(ctx context.Context, ghClient *github.Client, cfg *config.Config, dashSrv *dashboard.Server, repo string, number int, logger *slog.Logger) {
	if ghClient == nil || cfg == nil || !cfg.Sentinel.IsEnabled() {
		return
	}
	// The webhook path is handed the hive's live config.
	result, err := ghClient.SweepSentinelPR(ctx, repo, number, sentinelSweepOptions(cfg, cfg, ghClient, dashSrv))
	if err != nil {
		logger.Warn("sentinel webhook evaluation failed", "repo", repo, "pr", number, "error", err)
		return
	}
	logSentinelResult(result, logger)
}

// runSentinelSweepIfDue flags open PRs that look like security overrides,
// privilege escalation or codebase damage (pkg/sentinel) at most once per
// sentinelSweepInterval. Default on; `sentinel.enabled: false` disables it.
// cfg is the configuration the pass runs on (a sweep worker's snapshot);
// live is the hive's config (sentinelSweepOptions).
func runSentinelSweepIfDue(ctx context.Context, ghClient *github.Client, cfg, live *config.Config, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil || cfg == nil || !cfg.Sentinel.IsEnabled() {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() && now.Sub(*lastRun) < sentinelSweepInterval {
		return
	}
	if lastRun != nil {
		*lastRun = now
	}
	result, err := ghClient.SweepSentinel(ctx, sentinelSweepOptions(cfg, live, ghClient, dashSrv))
	if err != nil {
		logger.Warn("sentinel sweep failed", "error", err)
		return
	}
	logSentinelResult(result, logger)
	if dashSrv != nil && cfg.Dashboard.Matrix.Active() {
		dashSrv.RecordMatrixIngest(time.Now(), matrixIngestInterval)
	}
	if len(result.Flagged) > 0 || len(result.Notified) > 0 || len(result.Remediated) > 0 || len(result.Cleared) > 0 || len(result.Released) > 0 || result.Seen > 0 {
		logger.Info("sentinel sweep complete", "seen", result.Seen, "flagged", len(result.Flagged), "notified", len(result.Notified), "suppressed", len(result.Suppressed), "remediated", len(result.Remediated), "cleared", len(result.Cleared), "released", len(result.Released), "skipped", result.Skipped, "errors", len(result.Errors), "cached_repos", result.CachedRepos, "listed_repos", result.ListedRepos)
	}
	hookDispatcher().Fire(context.Background(), hooks.Payload{
		Transition: hooks.TransitionSweepCompleted,
		Reason:     "sentinel sweep complete",
		Attrs: map[string]string{
			"seen":       strconv.Itoa(result.Seen),
			"flagged":    strconv.Itoa(len(result.Flagged)),
			"notified":   strconv.Itoa(len(result.Notified)),
			"remediated": strconv.Itoa(len(result.Remediated)),
			"skipped":    strconv.Itoa(result.Skipped),
		},
	})
}

func logSentinelResult(result *github.SentinelSweepResult, logger *slog.Logger) {
	for _, e := range result.Errors {
		logger.Warn("sentinel sweep: PR skipped", "detail", e)
	}
	for _, ev := range result.Flagged {
		logger.Warn("sentinel alert", "repo", ev.Repo, "pr", ev.Number, "author", ev.Author, "rules", strings.Join(ev.Rules(), ","))
	}
	for _, ev := range result.Notified {
		logger.Info("sentinel notice", "repo", ev.Repo, "pr", ev.Number, "author", ev.Author, "trusted_reason", ev.TrustedReason, "rules", strings.Join(ev.Rules(), ","))
	}
	for _, ev := range result.Remediated {
		logger.Info("sentinel unflagged trusted author PR", "repo", ev.Repo, "pr", ev.Number, "author", ev.Author, "trusted_reason", ev.TrustedReason, "head", ev.HeadSHA)
	}
	for _, ev := range result.Cleared {
		logger.Info("sentinel cleared alert on clean head", "repo", ev.Repo, "pr", ev.Number, "author", ev.Author, "head", ev.HeadSHA, "cleared_head", ev.ClearedHead)
	}
	for _, ev := range result.Released {
		logger.Info("sentinel release observed", "repo", ev.Repo, "pr", ev.Number, "author", ev.Author, "head", ev.HeadSHA, "released_by", ev.ReleasedBy, "recorded", ev.ReleaseRecordSummary())
	}
}

// issueUnparkSweepInterval is the minimum spacing between un-park sweeps. A
// maintainer who replies "/hive approve" is waiting for something to happen, so
// this runs more often than the task-list sweep; it only reads the comments of
// issues that are actually parked, which keeps the API cost proportional to the
// backlog a person is waiting on.
const issueUnparkSweepInterval = 5 * time.Minute

// issueUnparkSweepWebhookInterval is the minimum spacing when an `issues`
// webhook has marked a label change (hivecommons/hive#11313): a maintainer who
// just added `triage/accepted` should not wait out the polling interval, but a
// burst of label events must not turn into a sweep per event.
const issueUnparkSweepWebhookInterval = 30 * time.Second

// runIssueUnparkSweepIfDue re-queues parked issues a maintainer has answered
// with a `/hive` command, and keeps the "What to reply" block current on every
// parked issue (hivecommons/hive#9879). Every gate — human author, live write
// permission, first-line command, recent unedited comment, per-tick cap — lives
// inside SweepIssueUnparkCommands; this function is only the scheduler and the
// dashboard audit sink, mirroring runTaskListSweepIfDue above. Repos with
// project.repo_policies[].label_driven skip the notice and keep their parking
// labels (hivecommons/hive#10537). cfg is the configuration the pass runs on
// (a sweep worker's snapshot); live is the hive's config. The `/hive approve`
// reply reads the repository's auto-merge switch from both
// (repoAutoMergeEnabledFunc); a nil live means cfg.
func runIssueUnparkSweepIfDue(ctx context.Context, ghClient *github.Client, cfg, live *config.Config, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	now := time.Now()
	if lastRun != nil && !lastRun.IsZero() {
		since := now.Sub(*lastRun)
		if since < issueUnparkSweepWebhookInterval {
			return
		}
		if since < issueUnparkSweepInterval && github.TakeDirtyIssueCount() == 0 {
			return
		}
	}
	if lastRun != nil {
		*lastRun = now
	}
	// Capability blockers recorded before the hive could check them, or
	// before the permission was granted, are re-checked at the same cadence
	// (and on the first pass after start), so a false "App lacks workflows
	// permission" clears itself (projectbluefin/testsuite#1059).
	if released, err := ghClient.SweepWorkflowsBlockers(ctx); err != nil {
		logger.Warn("workflows blocker re-check: labelling released items failed", "released", len(released), "error", err)
	} else if len(released) > 0 {
		logger.Info("workflows blocker re-check released items", "released", len(released))
	}
	// A push or a person's comment since an item got stuck lifts its stuck
	// record (hivecommons/hive#27747).
	if lifted, err := ghClient.SweepStuckLifts(ctx, ""); err != nil {
		logger.Warn("one rule: some stuck items could not be checked for a lift", "lifted", len(lifted), "error", err)
	} else if len(lifted) > 0 {
		logger.Info("one rule: stuck records lifted", "items", lifted)
	}
	// A hand-off the adjudicator left standing, or never ruled on, becomes
	// stuck (hivecommons/hive#27747).
	if stuck, err := ghClient.SweepAdjudicationHandOffs(ctx); err != nil {
		logger.Warn("one rule: some hand-offs to the adjudicator could not be checked", "stuck", len(stuck), "error", err)
	} else if len(stuck) > 0 {
		logger.Info("one rule: hand-offs to the adjudicator ended stuck", "items", stuck)
	}
	// `/hive approve` on a PR is answered with what the merge lane will do
	// with it (hivecommons/hive#13087); the engine here only reads policy.
	approveOpts := automerge.Options{
		MergerAuthorizer:       automerge.NewMergerAuthorizer(cfg),
		TrustedAuthorizer:      automerge.NewTrustedAuthorizer(cfg),
		TrustedAuthorPolicy:    trustedAuthorPolicyFunc(cfg),
		ContributorLanePolicy:  contributorLanePolicyFunc(cfg),
		ContributorLaneVerdict: contributorLaneVerdictFunc(cfg, logger),
	}
	if cfg != nil {
		// Read as the governor's merge lanes read it
		// (repoAutoMergeEnabledFunc): off as soon as either config says
		// off, so the reply does not promise a merge in a repository whose
		// switch was just turned off.
		approveOpts.RepoAutoMergeEnabled = repoAutoMergeEnabledFunc(cfg, live)
		approveOpts.HumanMergePaths = func(repo string) []string { return humanMergePathsFor(cfg, repo) }
		approveOpts.HumanMergePinOnly = func(repo string) (config.PinOnlyException, bool) { return humanMergePinOnlyFor(cfg, repo) }
		approveOpts.HumanMergeOwnerApproval = func(repo string) bool { return cfg.AutoMerge.HumanMergeOwnerApprovalFor(repo) }
		approveOpts.DecisionGate = func(repo string) automerge.DecisionGatePolicy { return decisionGateFor(cfg, repo) }
		approveOpts.HumanMergeRule = func() prstage.HumanMergeRule { return humanMergeRuleFor(cfg) }
		approveOpts.TrustedBotAuthors = func() map[string]bool { return cfg.AutoMerge.TrustedBotAuthorSet() }
		approveOpts.TrustedBotSkipReview = func() bool { return cfg.AutoMerge.TrustedBotSkipsReview() }
	}
	approveEngine := automerge.New(ghClient, approveOpts)
	// A bound workflow model's replies are accepted as `/hive <verb>`
	// (hivecommons/hive#17620); unbound repositories see no change.
	var workflowFor func(owner, repo string) *workflowmodel.Profile
	if cfg != nil {
		workflowFor = stageEngineOptions(cfg, logger).WorkflowFor
	}
	result, err := ghClient.SweepIssueUnparkCommands(ctx, github.IssueUnparkSweepOptions{
		PRApproveReply:       approveEngine.PRApproveReply,
		PRReplyOptions:       true,
		MaxActions:           github.DefaultIssueUnparkSweepMaxActions,
		WorkflowFor:          workflowFor,
		LabelDriven:          issueUnparkLabelDriven(cfg),
		LabelApproval:        labelApprovalPolicyResolver(cfg),
		ReleaseOnApprove:     issueReleaseOnApprove(cfg),
		ReleaseVersionSource: issueReleaseVersionSource(cfg),
		LabelApprovalAudit: func(event github.IssueLabelApprovalEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, issue=%d, label=%s, actor=%s, trust=%s, removed=%s, released=%t, pending=%t",
				event.Repo, event.Number, event.Label, event.Actor, event.TrustReason, strings.Join(event.Removed, ","), event.Released, event.Pending)
			dashSrv.AuditLogRecord("system", "issue-approved-by-label", detail, "", event.Repo, event.Number)
		},
		Audit: func(event github.IssueUnparkEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, issue=%d, actor=%s, decision=%s",
				event.Repo, event.Number, event.Actor, event.Decision)
			dashSrv.AuditLogRecord("system", "issue-unparked-by-reply", detail, "", event.Repo, event.Number)
		},
		ClosedAudit: func(event github.IssueUnparkEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, issue=%d, actor=%s", event.Repo, event.Number, event.Actor)
			dashSrv.AuditLogRecord("system", "issue-closed-by-fixed", detail, "", event.Repo, event.Number)
		},
		// `/hive decision` on a hive-authored PR at 085 (hivecommons/hive#13041)
		// is routed to the fix lane under the automerge lane's merger trust.
		HumanChangeRequests: review.DefaultHumanChangeRequests(),
		TrustedMerger:       automerge.NewMergerAuthorizer(cfg),
		// A PR whose verdict asks a person takes the answer whatever its
		// stage label says.
		PRDecisionAsked: prDecisionAskedFunc(cfg, logger),
		// `/hive decision reroute` on a PR parked for a decision runs the
		// dashboard's Reroute (hivecommons/hive#23077).
		PRReroute: func(ctx context.Context, repo string, number int, actor, to string) string {
			return dashSrv.RerouteFromDecision(ctx, repo, number, actor, to)
		},
		PRAudit: func(event github.PullRequestDecisionEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, pr=%d, head=%s, actor=%s, decision=%s",
				event.Repo, event.Number, event.HeadSHA, event.Actor, event.Decision)
			dashSrv.AuditLogRecord("system", "pr-decision-routed-to-fix", detail, "", event.Repo, event.Number)
		},
	})
	if err != nil {
		// A pass with one failed repository still worked the others: its
		// summary below still reports what they did.
		logger.Warn("issue un-park sweep failed", "error", err)
	}
	if result == nil {
		return
	}
	for _, held := range result.Held {
		dashSrv.RecordHeldByCommand(held.Repo, held.Number, held.Actor, held.Decision)
	}
	if len(result.Unparked) > 0 || len(result.Closed) > 0 || result.Replies > 0 || len(result.LabelApproved) > 0 || len(result.PRDecisions) > 0 {
		logger.Info("issue un-park sweep complete",
			"seen", result.Seen, "unparked", len(result.Unparked), "closed", len(result.Closed), "label_approved", len(result.LabelApproved), "pr_decisions", len(result.PRDecisions), "replies", result.Replies, "skipped", result.Skipped)
	}
}

// closedIssueStageSweepInterval spaces the closed-issue clean-up. A closed
// issue wearing stage/045 is a stale dashboard row, not a person waiting, so
// this runs at the task-list cadence; each pass is one listing per repo.
const closedIssueStageSweepInterval = 10 * time.Minute

// closedIssueStageSweepSlack widens each pass's `since` so an issue that
// closed while the previous pass was running is not missed.
const closedIssueStageSweepSlack = 10 * time.Minute

// runClosedIssueStageSweepIfDue strips hive stage and park labels from issues
// that closed while carrying them (hivecommons/homebrew-hive#127): the
// issue-stage reconciler only visits open issues, so a `Fixes #N` merge or a
// by-hand close left `stage/045-needs-decision` behind and the tracker kept
// reading it as a pending decision. Every rule lives in
// SweepClosedIssueStageLabels; this is the scheduler and audit sink.
func runClosedIssueStageSweepIfDue(ctx context.Context, ghClient *github.Client, dashSrv *dashboard.Server, lastRun *time.Time, logger *slog.Logger) {
	if ghClient == nil {
		return
	}
	now := time.Now()
	var since time.Time
	if lastRun != nil && !lastRun.IsZero() {
		if now.Sub(*lastRun) < closedIssueStageSweepInterval {
			return
		}
		since = lastRun.Add(-closedIssueStageSweepSlack)
	}
	if lastRun != nil {
		*lastRun = now
	}
	result, err := ghClient.SweepClosedIssueStageLabels(ctx, github.ClosedIssueStageSweepOptions{
		Since:      since,
		MaxActions: github.DefaultClosedIssueStageSweepMaxActions,
		Audit: func(event github.ClosedIssueStageEvent) {
			if dashSrv == nil {
				return
			}
			detail := fmt.Sprintf("repo=%s, issue=%d, stage=%s, needs_human=%t",
				event.Repo, event.Number, strings.Join(event.Stage, ","), event.NeedsHuman)
			dashSrv.AuditLogRecord("system", "closed-issue-stage-cleared", detail, "", event.Repo, event.Number)
		},
	})
	if err != nil {
		logger.Warn("closed-issue stage sweep failed", "error", err)
	} else if result != nil && (len(result.Cleaned) > 0 || result.Skipped > 0) {
		logger.Info("closed-issue stage sweep complete", "seen", result.Seen, "cleaned", len(result.Cleaned), "skipped", result.Skipped)
	}
	runReviewBacklogSplitSweep(ctx, ghClient, dashSrv, since, logger)
}

// runReviewBacklogSplitSweep re-files still-unchecked review findings folded
// into an issue that has since closed (hivecommons/hive#13914). It shares the
// closed-issue sweep's cadence and window; every rule lives in
// SweepReviewBacklogSplits. It then runs the one-off
// BackfillReviewBacklogSplits for hosts closed before that window
// (hivecommons/hive#13947), a no-op once the ledger records it complete.
func runReviewBacklogSplitSweep(ctx context.Context, ghClient *github.Client, dashSrv *dashboard.Server, since time.Time, logger *slog.Logger) {
	audit := func(event github.ReviewBacklogSplitEvent) {
		if dashSrv == nil {
			return
		}
		detail := fmt.Sprintf("repo=%s, host=%d, issue=%d, reused=%t, key=%s",
			event.Repo, event.Host, event.Number, event.Reused, event.Key)
		dashSrv.AuditLogRecord("system", "review-backlog-split", detail, "", event.Repo, event.Host)
	}
	result, err := ghClient.SweepReviewBacklogSplits(ctx, github.ReviewBacklogSplitSweepOptions{
		Since:      since,
		MaxActions: github.DefaultReviewBacklogSplitMaxActions,
		Audit:      audit,
	})
	if err != nil {
		logger.Warn("review backlog split sweep failed", "error", err)
		return
	}
	if result != nil && (len(result.Split) > 0 || result.Skipped > 0 || result.Deferred > 0) {
		logger.Info("review backlog split sweep complete", "hosts", result.Hosts, "split", len(result.Split), "skipped", result.Skipped, "deferred", result.Deferred)
	}
	backfill, err := ghClient.BackfillReviewBacklogSplits(ctx, github.ReviewBacklogSplitSweepOptions{
		MaxActions: github.DefaultReviewBacklogSplitMaxActions,
		Audit:      audit,
	})
	if err != nil {
		logger.Warn("review backlog split backfill failed", "error", err)
		return
	}
	if backfill != nil && (len(backfill.Split) > 0 || backfill.Skipped > 0 || backfill.Deferred > 0) {
		logger.Info("review backlog split backfill pass complete", "hosts", backfill.Hosts, "split", len(backfill.Split), "skipped", backfill.Skipped, "deferred", backfill.Deferred)
	}
}

// labelApprovalPolicyResolver reads label-driven approval settings
// (hivecommons/hive#11313) live from cfg. It answers ok=false for every repo
// without project.repo_policies[].label_driven, which keeps the feature off
// there; a nil cfg (tests) opts nothing in.
func labelApprovalPolicyResolver(cfg *config.Config) func(repo string) (github.LabelApprovalPolicy, bool) {
	return func(repo string) (github.LabelApprovalPolicy, bool) {
		if cfg == nil {
			return github.LabelApprovalPolicy{}, false
		}
		labels := cfg.LabelDrivenApprovalLabels(repo)
		if len(labels) == 0 {
			return github.LabelApprovalPolicy{}, false
		}
		return github.LabelApprovalPolicy{
			Labels:              labels,
			TrustOrgMembers:     cfg.LabelDrivenTrustOrgMembers(),
			TrustedBots:         cfg.LabelDrivenTrustedBots(),
			SupersedeParkActors: cfg.LabelDrivenSupersedeParkActors(repo),
		}, true
	}
}

var (
	ciFailingPath      = scheduler.CIFailingPath
	intentVerdictsPath = "/var/run/hive-metrics/intent-verdicts.json"
)

// claimLedger holds the duplicate-PR guard's persisted issue→PR claim mapping
// across eval cycles. It is loaded lazily on first use (and retried on a load
// failure) rather than at startup, so a missing or corrupt /data ledger can
// never block the hive from booting.
var (
	claimLedgerOnce   sync.Once
	claimLedger       *github.ClaimLedger
	claimLedgerPath   = github.ClaimLedgerPath
	claimLedgerLoader = github.LoadClaimLedger
)

// hiveIdentity determines which PR authors count as "this hive", so only our
// own PRs suppress work. Two accounts can open PRs on our behalf:
//   - project.ai_author — the account agents push and open PRs as
//   - the GitHub App bot login ("<app-slug>[bot]") when the hive authenticates
//     as an installation, which is what actually authors PRs in that mode
func hiveIdentity(cfg *config.Config) github.HiveIdentity {
	id := github.HiveIdentity{AIAuthor: cfg.Project.AIAuthor}
	if slug := cfg.GitHub.ResolvedAppSlug(); slug != "" {
		id.AppLogin = slug + "[bot]"
	}
	return id
}

// issueStageSyncTimeout bounds one eval pass's issue stage-label sync so a
// rate-limit pacing queue cannot stall the run loop (hivecommons/hive#12983).
const issueStageSyncTimeout = 2 * time.Minute

// recheckSoakHubURL is the hub the soak triage probes, "" when this hive has
// no hub (the probe then reads the spoke's own /api/version).
func recheckSoakHubURL(cfg *config.Config) string {
	if cfg == nil || !cfg.HubView().Enabled {
		return ""
	}
	return cfg.HubView().URL
}

// reconcileLedgerCoverRecords runs github.BackfillCoveredByLedger with the
// cycle's red+stale valve. It is not an optional step: with webhook-driven
// cached cycles the reconcile pass (and the stage sweep with it) can be
// hours apart, and a record at 010 under an open covering PR re-offers the
// issue to the scanner for all of that time.
func reconcileLedgerCoverRecords(ctx context.Context, cfg *config.Config, ghClient *github.Client, actionable *github.ActionableResult, logger *slog.Logger) {
	ledger := getClaimLedger(logger)
	if ledger == nil || ledger.Len() == 0 || ghClient == nil {
		return
	}
	backfillCtx, cancel := context.WithTimeout(ctx, issueStageSyncTimeout)
	defer cancel()
	res := ghClient.BackfillCoveredByLedger(backfillCtx, ledger, claimingPRRedStale(cfg, actionable))
	if res.Covered+res.Errors > 0 && logger != nil {
		logger.Info("stage backfill: issue records reconciled with the claim ledger",
			"checked", res.Checked, "covered", res.Covered, "skipped_red_stale", res.SkippedRedStale,
			"skipped_not_open", res.SkippedNotOpen, "errors", res.Errors)
	}
}

// applyReadOnlyClaimGuards filters the actionable set by the claims already
// recorded: open-PR claims from the persisted ledger and live contributor
// issue claims. It is read-only toward GitHub and the ledger (no claim scan,
// no label or closing-link writes, no stage facts), so it is safe on a cycle
// planning from a wholly stale snapshot, where it is the only protection
// against re-offering an issue claimed since the last good enumeration. It
// deliberately does NOT run github.ApplyDuplicatePRGuardScoped, whose
// SyncIssuePRClaimLabels step writes to GitHub from the snapshot's membership.
func applyReadOnlyClaimGuards(
	cfg *config.Config,
	actionable *github.ActionableResult,
	logger *slog.Logger,
) {
	if actionable == nil {
		return
	}
	if ledger := getClaimLedger(logger); ledger != nil {
		restoreForge := withholdForgeIssues(cfg, actionable)
		github.FilterClaimedIssues(actionable, ledger, claimingPRRedStale(cfg, actionable), logger)
		restoreForge()
	}
	if cfg != nil && cfg.Governor.Claims.Enabled {
		if withheld := contributorClaimGuard.Load().FilterLiveIssueClaims(actionable, time.Now(), logger); withheld > 0 && logger != nil {
			logger.Info("issue-claim guard applied", "withheld", withheld)
		}
	}
}

// applyDuplicatePRGuard filters issues already claimed by an open hive-authored
// PR out of the actionable set. Failures are logged, never fatal: the guard is
// a safety net, and a broken net must not take the hive down with it.
func applyDuplicatePRGuard(
	ctx context.Context,
	cfg *config.Config,
	ghClient *github.Client,
	actionable *github.ActionableResult,
	logger *slog.Logger,
) {
	// The PR-claim guard runs FIRST: an open PR that fixes the issue is the
	// stronger evidence, and the guards below only walk what is still in
	// the actionable set. With the live-claim filter ahead of it, an issue
	// whose agent claim was still live when its PR opened was withheld as
	// "claimed" before the ledger could bucket it "claimed_by_pr", so every
	// sweep re-derived 020 under the PR-opened 040 and the stage store
	// recorded a spurious regression (hivecommons/hive#13174 et al.). The
	// ledger's open-issue set (OpenIssuesOf) likewise needs the full list.
	// On a mixed hive the GitHub-writing steps below see only the issues on
	// GitHub, and the claim scan lists only repos on GitHub: a forge issue's
	// number must never be labelled, commented on or closed on a same-named
	// GitHub repo (hivecommons/hive#20690). A GitHub-only hive withholds
	// nothing and scans every repo, as before.
	ledger := getClaimLedger(logger)
	if ledger != nil {
		restoreForge := withholdForgeIssues(cfg, actionable)
		github.ApplyDuplicatePRGuardScoped(ctx, ghClient, ledger, hiveIdentity(cfg), actionable, claimingPRRedStale(cfg, actionable), claimScanReposFor(cfg), logger)
		restoreForge()
	}
	// #8380: a LIVE issue claim covers an issue the same way an open PR does,
	// for every kick prompt (the scanner's included). The claim fields are
	// only ever set while governor.claims.enabled is on, so with the feature
	// off this touches nothing.
	// hivecommons/hive#13579: a contributor claim on an issue in flap
	// cool-off, or one that has starved hive agents past the configured
	// window with no PR, is advisory — the issue stays actionable.
	if cfg != nil && cfg.Governor.Claims.Enabled {
		if withheld := contributorClaimGuard.Load().FilterLiveIssueClaims(actionable, time.Now(), logger); withheld > 0 {
			logger.Info("issue-claim guard applied", "withheld", withheld)
		}
	}
	if ledger == nil {
		return
	}
	defer withholdForgeIssues(cfg, actionable)()
	// The in-progress sweep runs after the PR-claim guard so an issue whose
	// PR just opened sheds the start mark here, and a lapsed mark frees the
	// issue before kicks are built. Independent of governor.claims: the
	// label is read from the issue, the marker from the comment, on every hive.
	if withheld := github.SweepInProgressIssues(ctx, ghClient, actionable, time.Now(), logger); withheld > 0 {
		logger.Info("in-progress guard applied", "withheld", withheld)
	}
	// hivecommons/hive#12436: with every bucket final, mirror the cycle's
	// decision about each open issue onto its stage/NNN label (and strip the
	// retired claimed / hive/in-progress / 🐝 covered by PR labels).
	// hivecommons/hive#12983: the run loop holds cfgReloadMu for the whole
	// pass, so bound the sync; a paced request whose slot would miss the
	// deadline fails fast and the best-effort sync retries next cycle.
	// Built after the in-progress sweep, whose withholds it must see.
	ghSweepView := githubIssueSweepView(cfg, actionable)
	stageCtx, stageCancel := context.WithTimeout(ctx, issueStageSyncTimeout)
	stageCtx, stageSpan := tracing.StartSpan(stageCtx, "governor.stage_labels")
	syncStageEngineMode(cfg, ghClient, logger)
	res := github.SyncIssueStageLabelsWith(stageCtx, ghClient, ghSweepView, nil, time.Now(), logger, stageEngineOptions(cfg, logger))
	stageSpan.SetAttributes(
		attribute.Int("hive.stage_labels.items", res.Items),
		attribute.Int("hive.stage_labels.writes", res.Writes))
	stageSpan.End()
	stageCancel()
	if res.Writes+res.Comments > 0 {
		logger.Info("issue stage labels applied", "items", res.Items, "writes", res.Writes, "comments", res.Comments, "healed", res.Healed)
	}
	// hivecommons/hive#13093: issues parked on an unmerged PR come back once
	// that PR settles, and never advertise `help wanted` while parked.
	// hivecommons/hive#13311: ops-tracking soak checklists past their
	// recheck-after deadline get evidence from the hub (or this spoke).
	github.SetRecheckSoakProbe(github.NewHTTPSoakProbe(recheckSoakHubURL(cfg), fmt.Sprintf("http://localhost:%d", cfg.Dashboard.Port), nil))
	blockedCtx, blockedCancel := context.WithTimeout(ctx, issueStageSyncTimeout)
	// hivecommons/hive#13833: review-backlog items wait on the PR they were
	// filed from in every destination; lift them when it merges, and when it
	// closes unmerged unblock them with a re-triage note (never auto-close).
	// Runs first so the items get the sweep's own note rather than the
	// generic one from the sweep below.
	if rb := github.ReconcileReviewBacklogBlocks(blockedCtx, ghClient, logger); rb.Lifted+rb.Retriaged+rb.Errors > 0 {
		logger.Info("review backlog blocks reconciled", "checked", rb.Checked, "lifted", rb.Lifted, "retriaged", rb.Retriaged, "errors", rb.Errors)
	}
	if br := github.ReconcileBlockedIssues(blockedCtx, ghClient, ghSweepView, logger); br.Unblocked+br.Retargeted+br.Stripped+br.SoakTriaged+br.Errors > 0 {
		logger.Info("blocked issues reconciled", "items", br.Items, "unblocked", br.Unblocked, "retargeted", br.Retargeted, "help_wanted_stripped", br.Stripped, "soak_triaged", br.SoakTriaged, "errors", br.Errors)
	}
	blockedCancel()
	// hivecommons/hive#23568: a released Spek RFC (approved-direction on a
	// hive-filed RFC carrying a plan) gets its planned children filed in
	// dependency order, each with its sub-issue and blocked-by links.
	releaseCtx, releaseCancel := context.WithTimeout(ctx, issueStageSyncTimeout)
	if sr := github.ReleaseSpekRFCs(releaseCtx, ghClient, ghSweepView, logger); sr.Filed+sr.Edited+sr.Errors > 0 {
		logger.Info("spek RFCs released", "checked", sr.Checked, "filed", sr.Filed, "edited", sr.Edited, "errors", sr.Errors)
	}
	releaseCancel()
	// Closing an issue is irreversible: refuse while the snapshot is stale and
	// re-read an item whose copy is older than DecisionFreshnessBound.
	runCloseOnMergeSweep(github.WithIrreversibleGuard(ctx, ghClient.SnapshotFreshnessGuard(actionable, time.Now)), cfg, ghClient, ledger, logger)
}

// inProgressSetting resolves the pr-in-progress stage label setting from config.
// The label follows the claims label mirror: an operator who set
// governor.claims.label: false asked for no hive-managed claim labels, and
// gets none here either; otherwise the start signal is always labelled. The
// mark lasts the agent claim TTL, so both the ledger and the label agree on
// when an agent's hold lapses.
func inProgressSetting(cfg *config.Config) github.InProgressSetting {
	if cfg == nil {
		return github.InProgressSetting{}
	}
	_, agentTTL, _, _ := cfg.Governor.Claims.EffectiveTTLs()
	return github.InProgressSetting{
		Enabled: !(cfg.Governor.Claims.IsEnabled() && !cfg.Governor.Claims.LabelEnabled()),
		HiveID:  cfg.HiveID,
		TTL:     agentTTL,
	}
}

func logCloseOnMergeResults(logger *slog.Logger, msg string, results []github.CloseOnMergeResult) {
	if logger == nil || len(results) == 0 {
		return
	}
	var closed, awaiting, skipped, noop int
	for _, r := range results {
		switch r.Action {
		case github.CloseOnMergeClosed:
			closed++
		case github.CloseOnMergeAwaiting:
			awaiting++
		case github.CloseOnMergeSkipped:
			skipped++
		default:
			noop++
		}
	}
	if closed > 0 || awaiting > 0 || skipped > 0 {
		logger.Info(msg, "closed", closed, "awaiting_confirmation", awaiting, "skipped", skipped, "noop", noop)
	}
}

// getClaimLedger lazily loads the persisted claim ledger on first use (and
// keeps a usable empty ledger on a load failure), so a missing or corrupt
// /data ledger can never block the hive from booting. It is shared by the
// eval-cycle guard above and by the dashboard's IssueClaimed hook (#3768); the
// sync.Once publication makes the pointer safe to read from either goroutine,
// and the ledger itself is internally locked.
func getClaimLedger(logger *slog.Logger) *github.ClaimLedger {
	claimLedgerOnce.Do(func() {
		ledger, err := claimLedgerLoader(claimLedgerPath, logger)
		if err != nil {
			// LoadClaimLedger always returns a usable (possibly empty) ledger
			// alongside the error, so we keep it and just report the problem.
			logger.Warn("duplicate-PR guard: could not load persisted claim ledger, starting empty",
				"path", claimLedgerPath, "error", err)
		}
		claimLedger = ledger
		// A person reopening an issue after its closing PR merged voids the
		// merged claim right away (hivecommons/hive#9945 sat likely-done for
		// hours after a /reopen); the enumeration pass is the fallback when
		// webhooks are not delivered.
		github.SetIssueReopenedHook(issueReopenedHookFor(ledger, logger))
	})
	return claimLedger
}

// issueReopenedHookFor builds the webhook hook that voids a merged claim on a
// reopened issue and persists the ledger, logging `reopened issue re-queued`.
func issueReopenedHookFor(ledger *github.ClaimLedger, logger *slog.Logger) github.IssueReopenedHook {
	return func(repo string, number int, at time.Time) {
		if ledger == nil || !ledger.MarkIssueReopened(repo, number, at) {
			return
		}
		claim, _ := ledger.LookupAny(repo, number)
		if logger != nil {
			logger.Info("reopened issue re-queued: merged PR claim voided",
				"repo", repo, "issue", number, "claimed_by_pr", claim.PRNumber, "pr_repo", claim.PRRepo,
				"pr_url", claim.PRURL, "merged_at", claim.MergedAt, "reopened_at", at, "source", "webhook")
		}
		if err := ledger.Save(); err != nil && logger != nil {
			logger.Warn("reopened issue: failed to persist claim ledger", "repo", repo, "issue", number, "error", err)
		}
	}
}

// claimingPRRedStale builds the Fix #3 release predicate: given a claiming PR
// (prRepo, prNumber), report whether it is red on a required check AND the
// hive has given up repairing it (escalation.Store.AbandonedRed: stale, and
// escalated / re-engagement budget spent / red for the whole re-engagement
// window). It looks up the PR's live CI state + head SHA from this pass's
// enumeration and consults the shared staleness clock. A PR not found in the
// enumeration, one that is green/pending, one whose red head only just
// appeared, or one the reaper is still re-engaging returns false — so a
// HEALTHY or still-being-fixed claiming PR keeps suppressing its issue, and
// the issue stays 040-covered-by-pr while the PR reads 070-fixing instead of
// falling to 010 under a live PR (hivecommons/hive#16522). Returns a nil func
// when escalation is disabled, preserving the original unconditional-suppress
// behavior. GENERIC: keys only off check state + staleness.
func claimingPRRedStale(cfg *config.Config, actionable *github.ActionableResult) github.RedStaleFunc {
	if cfg.Escalation.Disabled || actionable == nil {
		return nil
	}
	fullRepo := func(repo string) string {
		if !strings.Contains(repo, "/") && cfg.Project.Org != "" {
			return cfg.Project.Org + "/" + repo
		}
		return repo
	}
	// Index this pass's PRs by bare-repo#number so a claim's PRRepo (which may
	// be bare or "owner/repo") resolves regardless of prefix.
	type prState struct {
		red     bool
		headSHA string
		repo    string
	}
	index := map[string]prState{}
	for _, pr := range actionable.PRs.Items {
		index[fmt.Sprintf("%s#%d", bareRepoName(pr.Repo), pr.Number)] = prState{
			red:     pr.HasFailingRequiredCheck(),
			headSHA: pr.HeadSHA,
			repo:    fullRepo(pr.Repo),
		}
	}
	store := getEscalationStore()
	return func(prRepo string, prNumber int) bool {
		st, ok := index[fmt.Sprintf("%s#%d", bareRepoName(prRepo), prNumber)]
		if !ok || !st.red {
			return false // not enumerated, or healthy → keep suppressing
		}
		return store.AbandonedRed(st.repo, prNumber, st.headSHA)
	}
}

func fullRepoName(repo, org string) string {
	if strings.Contains(repo, "/") || org == "" {
		return repo
	}
	return org + "/" + repo
}

// reviewAgentCapability describes one configured lane the way the review
// dispatcher sees it, so the relay judges reviewer-ness by the same rule.
// An unknown lane has only its name to go on.
func reviewAgentCapability(cfg *config.Config, agent string) review.AgentCapability {
	if cfg != nil {
		if ac, ok := cfg.Agents[agent]; ok {
			return review.CapabilityFromConfig(agent, ac)
		}
	}
	return review.AgentCapability{Name: agent}
}

// reviewAuthorBase resolves an authoring lane to its base agent over the full
// configured agent set, enabled or not. A replica name the current config no
// longer materialises (its replicas: count was reduced) still maps to the
// declared base it was derived from, so the base and its remaining replicas
// stay excluded from reviewing it.
func reviewAuthorBase(cfg *config.Config, agent string) string {
	agent = strings.TrimSpace(agent)
	if cfg == nil || agent == "" {
		return agent
	}
	if _, ok := cfg.Agents[agent]; ok {
		return cfg.BaseAgentName(agent)
	}
	if i := strings.LastIndex(agent, "-"); i > 0 {
		if n, err := strconv.Atoi(agent[i+1:]); err == nil && n >= 2 {
			if ac, ok := cfg.Agents[agent[:i]]; ok && ac.ReplicaOf == "" {
				return agent[:i]
			}
		}
	}
	return agent
}

// applyReviewPerspectivesSource re-resolves review.perspectives_source and
// reinstalls the relay settings, so the relay validates verdicts against the
// set the link now names rather than the one it booted with. With no source
// set it fetches nothing and the inline set stands.
func applyReviewPerspectivesSource(ctx context.Context, cfg *config.Config, resolver *perspsrc.Resolver, client *github.Client, logger *slog.Logger) {
	perspsrc.ApplyToConfig(ctx, cfg, resolver, logger)
	installReviewRelaySettings(client, cfg, logger)
}

// installReviewRelaySettings gives a (possibly rebuilt) GitHub client the
// review-relay knobs that live in cfg.Review: which repos may be revised in
// place, which perspectives a verdict may name, and whether comments carry a
// confidence score (hivecommons/hive#8182). One place, so an app-auth rebuild
// cannot silently drop a setting the first client had — the perspective set
// was previously installed only on the boot path.
func installReviewRelaySettings(client *github.Client, cfg *config.Config, logger *slog.Logger) {
	if client == nil || cfg == nil {
		return
	}
	client.SetReviseRepos(cfg.Review.ReviseRepos)
	installReviewVerdictSettings(client, cfg, logger)
	client.SetConfidenceScore(func() bool { return cfg.Review.ConfidenceScore })
	client.SetReviewBacklog(func() (bool, int) {
		return !cfg.Review.OutOfScopeBacklogDisabled, cfg.Review.MaxOutOfScopeBacklogIssues
	})
	client.SetReviewBacklogRouting(func() github.ReviewBacklogRouting {
		return reviewBacklogRouting(client, cfg, logger)
	})
	client.SetReviewEvidence(func(repo string) github.ReviewEvidenceSettings {
		return reviewEvidenceSettings(cfg, repo)
	})
	// hivecommons/hive#17694: stamp the sandbox runtime and benchmark task
	// kind on agent-authored bundles so the exporter need not guess.
	github.EvidenceAgentContext = func(agent string) (string, string) {
		return cfg.BenchmarkSandboxRuntime(agent), benchmarks.TaskKindFor(agent)
	}
	// hivecommons/hive#14581: issue-author credit on every merge path, read
	// live so a reload of auto_merge.credit_issue_authors applies.
	client.SetCreditIssueAuthors(func(string) bool { return cfg.AutoMerge.CreditIssueAuthorsEnabled() })
	// hivecommons/hive#18203: a squash with no branch sign-off is refused
	// only where the repo requires DCO; the per-repo override is the same
	// governor.labels.stage.dco.required the stage router reads.
	client.SetDCORequired(func(repo string) (bool, bool) { return cfg.Governor.Labels.Stage.DCO.RequiredFor(repo) })
	// hivecommons/hive#13241: an issue a person reopens after its closing PR
	// merged is a change failure on that PR's evidence record, from both the
	// issues.reopened webhook and the enumeration reopen check.
	github.SetIssueReopenRecorder(client.RecordReviewEvidenceIssueReopen)
	// #8380: issue claims are read at enumeration time only while
	// governor.claims.enabled is on; the setting is read live so the Features
	// toggle applies without a client rebuild.
	client.SetIssueClaims(func() (bool, time.Duration) {
		return cfg.Governor.Claims.Enabled, cfg.Governor.Claims.EffectiveTTL()
	})
	client.SetInProgress(func() github.InProgressSetting { return inProgressSetting(cfg) })
	// hivecommons/hive#12436: the issue stage reconciler follows the same
	// governor.labels.stage policy as the PR one, read live.
	client.SetIssueStageLabels(func() github.IssueStagePolicy {
		p := stageLabelPolicyFunc(cfg)()
		// The agent names scope the lapsed claimed-by sweep to this hive's
		// own `hive/claimed-by-<agent>` labels.
		agents := make([]string, 0, len(cfg.Agents))
		for name := range cfg.Agents {
			agents = append(agents, name)
		}
		return github.IssueStagePolicy{Enabled: p.Enabled, CoveredKeepOpen: cfg.Governor.Labels.Stage.KeepsCoveredOpen(), Dwell: p.Dwell, AgentNames: agents, ParentAutoClose: func(repo string) string { return cfg.ParentAutoCloseFor(repo) }}
	})
	client.SetReviewCadenceLimits(
		func() bool { return cfg.Review.CombinedPerspectives },
		func() int { return cfg.Review.MaxReviewsPerHead },
	)
	client.SetNotificationsQuiet(func() bool { return cfg.GitHub.Notifications.Quiet() })
	// github.notifications.shadow (hivecommons/hive#16264): would-notify
	// instrumentation only, read live; nothing is suppressed.
	client.SetNotificationsShadow(func() bool { return cfg.GitHub.Notifications.Shadow })
	// github.notifications.attention_pilot (hivecommons/hive#16358): fold
	// routine issue notes into the issue's hive:status card. Read live.
	client.SetAttentionPilot(func() bool { return cfg.GitHub.Notifications.AttentionPilot })
	// review.require_labels (PR approval allow-list): the relay's half of the
	// gate, read live so a Features-tab edit applies to the next request.
	client.SetReviewRequireLabels(func() []string { return cfg.Review.RequireLabels })
	// project.repo_policies[].review_event (hivecommons/hive#20137): post a
	// blocking verdict as REQUEST_CHANGES on the repos that opted in. Read
	// live so a config reload applies to the next request.
	client.SetReviewRequestChanges(func(repo string) bool { return cfg.RepoRequestsChanges(repo) })
}

// installReviewVerdictSettings installs what the verdict writer judges a
// verdict by: the perspectives it may name, which lanes are reviewers, and
// how a lane resolves to its base agent for the self-approval guard. The
// GitHub client and the forge relay's verdict client (forge_review_relay.go)
// share it, so the two cannot drift. The adjudication-lane func beside them
// keeps the review-request watcher quoting the adjudication marker for every
// lane but a reviewer or the adjudicator (hivecommons/hive#28781).
func installReviewVerdictSettings(client *github.Client, cfg *config.Config, logger *slog.Logger) {
	client.SetPerspectives(reviewPerspectiveSet(cfg, logger))
	client.SetReviewerAgentFunc(func(agent string) bool {
		return review.ReviewsOrAdjudicates(reviewAgentCapability(cfg, agent), review.ReviewerAgentSet(cfg.Review.ReviewerAgents))
	})
	client.SetAdjudicatorAgentFunc(func(agent string) bool {
		return reviewAgentCapability(cfg, agent).Adjudicates
	})
	client.SetAgentBaseFunc(func(agent string) string {
		return reviewAuthorBase(cfg, agent)
	})
}

// reviewBacklogRouting resolves review.severity / review.backlog and the
// backlog sink for the active work source (hivecommons/hive#11089). A
// destination whose work source cannot be built falls back to GitHub issues;
// the reason is logged so the operator can fix the work-source config.
func reviewBacklogRouting(client *github.Client, cfg *config.Config, logger *slog.Logger) github.ReviewBacklogRouting {
	ghToken := cfg.GitHub.Token
	if ghToken == "" {
		ghToken = os.Getenv("HIVE_GITHUB_TOKEN")
	}
	sink, err := worksource.NewReviewBacklogSink(cfg.Governor.WorkSource, cfg.Review.Backlog, client, ghToken, cfg.Project.Org, logger)
	if err != nil && logger != nil {
		logger.Warn("review backlog: destination unavailable, filing GitHub issues", "error", err)
	}
	return github.ReviewBacklogRouting{Severity: cfg.Review.Severity, Backlog: cfg.Review.Backlog, Sink: sink}
}

// installReviewBots installs classification.review_bots on a (possibly
// rebuilt) GitHub client (hivecommons/hive#7360). hive.yaml's block wins;
// otherwise the same key is read from hive-project.yaml
// (config.DefaultProjectYAMLPath, overridable via HIVE_PROJECT_YAML — the
// path the bash pipeline stages already honour). Nil-safe: a hive without
// GitHub credentials runs with a nil client for the life of the process.
// Also installs review.fix_human_prs (hivecommons/hive#9361), so the
// review-thread reconciler follows PRs the hive did not open whenever the
// fixer is already allowed to push to them.
func installReviewBots(client *github.Client, cfg *config.Config, logger *slog.Logger) {
	if client == nil || cfg == nil {
		return
	}
	rb, err := cfg.EffectiveReviewBots(os.Getenv("HIVE_PROJECT_YAML"))
	if err != nil && logger != nil {
		logger.Warn("classification.review_bots: project file unreadable; review-thread reconciler stays off", "error", err)
	}
	client.SetReviewBots(rb)
	client.SetFixHumanPRs(cfg.Review.FixHumanPRsEnabled())
	installStackedPRs(client, cfg)
	if logger != nil && rb.Enabled() {
		logger.Info("review-thread reconciler enabled",
			"review_bots", rb.Logins,
			"max_attempts_per_thread", rb.MaxAttempts(),
			"resolve_after_fix", rb.ResolveAfterFixEnabled(),
			"fix_human_prs", cfg.Review.FixHumanPRsEnabled())
	}
}

// installStackedPRs installs governor.stacked_prs and
// governor.ci.rerun_queue_limit (hivecommons/hive#22615) on a (possibly
// rebuilt) client. It reads the live config on every call, so a config
// reload applies without a restart.
func installStackedPRs(client *github.Client, cfg *config.Config) {
	if client == nil || cfg == nil {
		return
	}
	client.SetStackedPRsPolicy(func(repo string) config.StackedPRsPolicy {
		return cfg.Governor.StackedPRsPolicyFor(repo)
	})
	client.SetRerunQueueLimit(func() int { return cfg.Governor.CI.RerunQueueLimitEffective() })
}

// reviewThreadsRefreshInterval throttles the review-thread monitor: the eval
// tick runs about once a minute, but every hive-authored open PR costs one
// GraphQL query per pass, and bot threads move on the scale of minutes, not
// seconds. A var so tests can drive it.
var reviewThreadsRefreshInterval = 5 * time.Minute

// reviewThreadsLastRefresh is the wall-clock of the last CollectReviewThreads
// pass (zero = never). Package-level because the eval tick is a free
// function; only the eval goroutine touches it.
var reviewThreadsLastRefresh time.Time

// writeReviewThreads is the eval-tick half of the #7360 reconciler. It runs
// CollectReviewThreads over the governor's actionable PRs at most once per
// reviewThreadsRefreshInterval, stamps each PR with the agent whose relay
// request opened it (auditPRAgents — the same attribution ci-failing.json
// carries) and with the escalation sweep's needs-human verdict, and writes
// review-threads.json. The feature-off case still writes the (empty) file
// each refresh so a reader can tell "off" from "never ran".
func writeReviewThreads(ctx context.Context, client *github.Client, actionable *github.ActionableResult, org string, escalatedPRs map[string]bool, logger *slog.Logger) {
	if client == nil || actionable == nil {
		return
	}
	now := time.Now()
	if !reviewThreadsLastRefresh.IsZero() && now.Sub(reviewThreadsLastRefresh) < reviewThreadsRefreshInterval {
		return
	}
	reviewThreadsLastRefresh = now

	report := client.CollectReviewThreads(ctx, actionable.PRs.Items, now)
	if len(report.PRs) > 0 {
		prAgents := auditPRAgents(org, now.Add(-auditPRAttributionWindow), "")
		for i := range report.PRs {
			pr := &report.PRs[i]
			pr.Agent = prAgents[fmt.Sprintf("%s#%d", pr.Repo, pr.Number)]
			pr.Escalated = escalatedPRs[escalation.Key(pr.Repo, pr.Number)]
		}
	}
	if err := github.WriteReviewThreadsReport("", report); err != nil {
		logger.Warn("failed to write review-threads.json", "error", err)
		return
	}
	if report.Enabled {
		logger.Info("review-threads.json refreshed", "prs", len(report.PRs), "threads", report.TotalThreads)
	}
}

// auditPRAttributionWindow bounds how far back the audit trail is scanned to
// map open PRs to the agent that opened them. Red PRs older than this fall
// back to scanner ownership in the kick builders — acceptable: 14d exceeds any
// PR the fleet should still be iterating on.
const auditPRAttributionWindow = 14 * 24 * time.Hour

// auditPRAgents maps "org/repo#number" → agent name from the audit trail's
// agent_pr_created entries (attribution.go records one per relay-opened PR,
// reuses included). Reading the on-disk log per eval tick keeps this
// stateless; OutputActionsSince touches no receiver state, so a zero-value
// AuditLog is safe here.
func auditPRAgents(org string, since time.Time, auditPath string) map[string]string {
	return auditPRAgentsFiltered(org, since, auditPath, false)
}

// auditPRAgentsOpened is auditPRAgents without the reuse rows: a relay
// request that was answered with an existing PR (reused=true, or a
// duplicate redirect) never makes that PR the lane's. Ownership checks that
// grant a lane write access to a PR use this (#19545): otherwise a lane
// could point a request at a person's PR and then count it as its own.
func auditPRAgentsOpened(org string, since time.Time, auditPath string) map[string]string {
	return auditPRAgentsFiltered(org, since, auditPath, true)
}

func auditPRAgentsFiltered(org string, since time.Time, auditPath string, openedOnly bool) map[string]string {
	entries := (&dashboard.AuditLog{}).OutputActionsSince(since,
		map[string]bool{github.AuditActionAgentPRCreated: true}, auditPath)
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		if e.Agent == "" {
			continue
		}
		var repo, number string
		var reusedOrDuplicate bool
		for _, part := range strings.Split(e.Detail, ",") {
			if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
				switch k {
				case "repo":
					repo = v
				case "number":
					number = v
				case "reused", "duplicate_tree":
					reusedOrDuplicate = reusedOrDuplicate || strings.TrimSpace(v) == "true"
				case "duplicate_reason":
					reusedOrDuplicate = reusedOrDuplicate || strings.TrimSpace(v) != ""
				}
			}
		}
		if repo == "" || number == "" || (openedOnly && reusedOrDuplicate) {
			continue
		}
		if !strings.Contains(repo, "/") && org != "" {
			repo = org + "/" + repo
		}
		out[repo+"#"+number] = e.Agent
	}
	return out
}

// applyHumanDecisionLabels mirrors the review swarm's "a human must decide"
// holds onto the operator's existing triage label, so they can be filtered
// from the PR list instead of being found by opening threads.
//
// This is strictly additive to the marker the reviewer writes into the review
// body. Every failure path here — no label configured, label absent from the
// repo, API refusal — is logged and skipped, because a mislabelled hold is a
// smaller problem than a hold that never got reported.
func applyHumanDecisionLabels(ctx context.Context, cfg *config.Config, ghClient *github.Client, actionable *github.ActionableResult, plan review.DispatchPlan, logger *slog.Logger) {
	if cfg == nil || ghClient == nil {
		return
	}
	label := strings.TrimSpace(cfg.Review.HumanDecisionLabel)
	if label == "" || len(plan.State.Human) == 0 {
		return
	}
	// Holds persist across cycles, so re-deriving them every pass would re-ask
	// GitHub to apply a label the PR already carries. The enumeration already
	// fetched each PR's labels, so skipping the settled ones costs nothing.
	//
	// Holds carry the owner/repo form (they descend from review reports, which
	// record GitHub's full name) while PRs.Items carry whatever governor.repos
	// says — usually the bare repo under project.org. Key both through
	// fullRepoName or the skip never matches and every cycle re-labels every
	// hold (observed on a hive whose repos were configured bare).
	org := cfg.Project.Org
	labeled := map[string]bool{}
	if actionable != nil {
		for _, pr := range actionable.PRs.Items {
			for _, have := range pr.Labels {
				if strings.EqualFold(strings.TrimSpace(have), label) {
					labeled[strings.ToLower(fmt.Sprintf("%s#%d", fullRepoName(pr.Repo, org), pr.Number))] = true
				}
			}
		}
	}
	failing := map[string]struct{}{}
	defer func() { humanLabelWarn.retain(failing) }()
	for _, hold := range plan.State.Human {
		// Labels are mirrored on GitHub only: a mixed hive's forge PR keeps
		// its review marker but never labels a same-named GitHub repo
		// (hivecommons/hive#19709).
		if githubClientForRepo(cfg, ghClient, hold.Repo) == nil {
			continue
		}
		if labeled[strings.ToLower(fmt.Sprintf("%s#%d", fullRepoName(hold.Repo, org), hold.Number))] {
			continue
		}
		if err := ghClient.ApplyHumanDecisionLabel(ctx, hold.Repo, hold.Number, label); err != nil {
			// Missing optional labels are configuration notices, not runtime
			// failures: first warnings across different PRs can trigger fleet
			// reports even with per-PR deduplication (#13857).
			key := prWarnKey(hold.Repo, hold.Number)
			missing := errors.Is(err, github.ErrHumanDecisionLabelMissing)
			if missing {
				key += ":missing-label"
			}
			failing[key] = struct{}{}
			level := humanLabelWarn.level(key)
			if missing && level == slog.LevelWarn {
				level = slog.LevelInfo
			}
			logger.Log(ctx, level, "human decision label not applied; review marker still stands",
				"repo", hold.Repo, "pr", hold.Number, "label", label, "error", err)
			continue
		}
		logger.Info("human decision label applied", "repo", hold.Repo, "pr", hold.Number, "label", label, "reason", hold.Reason)
	}
}

// parseReviseCutoff reads Review.ReviseVerdictsBefore. A malformed value is
// logged and ignored rather than defaulting to "now", because a cutoff that
// silently becomes the current time would re-open every verdict in the
// artifact at once — the opposite of the narrow, deliberate correction this
// setting exists for.
// reviewPerspectiveSet resolves the hive's configured review perspectives: the
// set linked from review.perspectives_source when one has resolved, otherwise
// the inline review.perspectives (ReviewConfig.EffectivePerspectives).
//
// A bad configuration falls back to the built-in set and says so, rather than
// disabling review. Silently reviewing nothing would look identical to a healthy
// hive with an empty queue; reviewing with the defaults while logging the error
// keeps coverage up and makes the mistake findable.
func reviewPerspectiveSet(cfg *config.Config, logger *slog.Logger) review.PerspectiveSet {
	if cfg == nil {
		return review.PerspectiveSet{}
	}
	set, err := review.NewPerspectiveSet(cfg.Review.EffectivePerspectives())
	if err != nil {
		if logger != nil {
			logger.Warn("review.perspectives is invalid; reviewing with the built-in set until it is fixed",
				"error", err)
		}
		set = review.PerspectiveSet{}
	}
	// plan_match (#8317) is a separate switch from the selection so turning
	// it on never requires spelling out the whole set. Applied on the
	// fallback path too: a typo elsewhere in the selection must not silently
	// turn plan matching off.
	if cfg.Review.PlanMatch.Enabled {
		set = set.WithPlanMatch()
	}
	// final_review (#21582) is applied last, on the fallback path too: it is
	// a merge gate, and a typo elsewhere must not quietly lift it.
	if cfg.Review.FinalReview.Enabled {
		set = set.WithFinalReview()
	}
	return set
}

// planWaveFor renders the approved plan a PR's run trailers name, for the
// plan_match perspective (#8317). The Hive-Plan ref is tried first, then the
// Hive-Run key, since either may carry the epic ID or the source issue ref.
// Empty when plan_match is off, the PR has no trailer, or no store holds the
// plan -- the kick tells the reviewer which of those it is.
func planWaveFor(cfg *config.Config, stores map[string]*beads.Store, planRef, runKey string) string {
	if cfg == nil || !cfg.Review.PlanMatch.Enabled {
		return ""
	}
	for _, ref := range []string{planRef, runKey} {
		if tree, ok := planning.FindPlanTree(stores, ref); ok {
			return tree.WaveText()
		}
	}
	return ""
}

func parseReviseCutoff(raw string, logger *slog.Logger) time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}
	}
	cutoff, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		if logger != nil {
			logger.Warn("review revise_verdicts_before is not RFC3339; ignoring",
				"value", trimmed, "error", err)
		}
		return time.Time{}
	}
	return cutoff
}

// reviewPlannerGitHub is the slice of the GitHub client the review planner
// reads: a PR's changed paths for the bot-author model route
// (review.bot_author_full_review_paths) and the compare between the head
// the hive last judged and the current one for the delta re-review
// (review.delta_rereview), which also proves a hive base-sync against the
// PR's base branch.
type reviewPlannerGitHub interface {
	ReviewPRChangedFiles(ctx context.Context, repo string, number int) ([]string, bool)
	ReviewDeltaDiff(ctx context.Context, repo, baseRef, previousHead, head string) review.DeltaDiff
	// ReviewHeadsSamePatch reports whether two heads of a PR carry the same
	// patch against base, for carrying an in-flight dispatch row across a
	// rebase or merge-from-base (hivecommons/hive#15823).
	ReviewHeadsSamePatch(ctx context.Context, repo, base, h1, h2 string) bool
}

func planReviewDispatch(cfg *config.Config, actionable *github.ActionableResult, agentMgr crux.Runtime, beadStores map[string]*beads.Store, logger *slog.Logger) review.DispatchPlan {
	return planReviewDispatchWith(context.Background(), cfg, actionable, agentMgr, beadStores, nil, nil, logger)
}

// reviewBotAuthorRoute is review.bot_authors / bot_author_model /
// bot_author_full_review_paths resolved for the planner.
func reviewBotAuthorRoute(cfg *config.Config) review.BotAuthorRoute {
	backend, model := cfg.Review.BotAuthorModelRef()
	return review.BotAuthorRoute{Authors: cfg.Review.EffectiveBotAuthors(), Backend: backend, Model: model, FullReviewPaths: cfg.Review.EffectiveBotAuthorFullReviewPaths()}
}

// reviewBotRouteFilesFor fetches a PR's changed paths when the bot-author
// route may apply to it: route on, author a listed bot, no verdict at this
// head and no review in flight (one listing per head, not per cycle). nil,
// false otherwise, which the planner reads as unknown: no downgrade.
func reviewBotRouteFilesFor(ctx context.Context, cfg *config.Config, lister reviewPlannerGitHub, route review.BotAuthorRoute, artifact review.Artifact, state review.DispatchState, repo string, number int, author, headSHA, bodyDigest string) ([]string, bool) {
	if lister == nil || !route.Enabled() || !review.IsBotAuthor(author, route.Authors, cfg.EffectiveAIAuthor()) {
		return nil, false
	}
	if _, judged := artifact.AggregateForBody(repo, number, headSHA, bodyDigest); judged {
		return nil, false
	}
	if !state.PendingSince(repo, number, headSHA).IsZero() {
		return nil, false
	}
	return lister.ReviewPRChangedFiles(ctx, repo, number)
}

// reviewFixChangedFiles reads a PR's changed paths for a review fix the
// planner is about to kick (review.DispatchOptions.PRChangedFiles), so a fix
// for a PR that edits a workflow file reaches a lane whose token can push it.
// The planner passes the owner/repo name. A known answer is remembered per
// head (reviewFixFiles), so a fix kick that is planned again every cycle
// (undelivered, suppressed, or waiting on a busy fixer) reads its files once.
// nil without a GitHub client, which the planner reads as unknown files: the
// usual fixer.
func reviewFixChangedFiles(ctx context.Context, lister reviewPlannerGitHub) func(review.PullRequest) ([]string, bool) {
	if lister == nil {
		return nil
	}
	return func(pr review.PullRequest) ([]string, bool) {
		key := reviewFixFilesKey(pr)
		if files, ok := reviewFixFiles.get(key); ok {
			return files, true
		}
		files, known := lister.ReviewPRChangedFiles(ctx, pr.Repo, pr.Number)
		if known {
			reviewFixFiles.put(key, files)
		}
		return files, known
	}
}

// reviewFixerPushesWorkflows reports whether agent may push workflow files
// to repo (owner/repo): its token asks for the Workflows permission and it
// serves repo, since every enforcement point refuses a lane on a repository
// outside its repos: scope (config.AgentServesRepo).
func reviewFixerPushesWorkflows(cfg *config.Config) func(agent, repo string) bool {
	return func(agent, repo string) bool {
		return cfg.AgentPushesWorkflows(agent) && cfg.AgentServesRepo(agent, repo)
	}
}

// reviewFixFilesCap bounds reviewFixFiles: past it the memory starts over
// (each PR head is read once more).
const reviewFixFilesCap = 1024

// reviewFixFilesMemo remembers the changed paths read for a review fix, by
// repo, PR number and head SHA. Only known answers are kept, so a failed
// read is tried again next cycle. The eval cycle and an early cycle a review
// webhook triggers can plan at the same time, hence the mutex.
type reviewFixFilesMemo struct {
	mu    sync.Mutex
	files map[string][]string
}

var reviewFixFiles = &reviewFixFilesMemo{}

// reviewFixFilesKey is empty for a PR with no head SHA: nothing is kept
// for it, since a later head would match the same key.
func reviewFixFilesKey(pr review.PullRequest) string {
	head := strings.ToLower(strings.TrimSpace(pr.HeadSHA))
	if head == "" {
		return ""
	}
	return fmt.Sprintf("%s#%d:%s", strings.ToLower(strings.TrimSpace(pr.Repo)), pr.Number, head)
}

func (m *reviewFixFilesMemo) get(key string) ([]string, bool) {
	if key == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	files, ok := m.files[key]
	return files, ok
}

func (m *reviewFixFilesMemo) put(key string, files []string) {
	if key == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil || len(m.files) >= reviewFixFilesCap {
		m.files = map[string][]string{}
	}
	m.files[key] = append([]string(nil), files...)
}

func (m *reviewFixFilesMemo) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files = nil
}

// reviewDeltaDiffFor fetches the delta compare for one PR when it is a
// delta re-review candidate: delta mode on, no verdict yet at this head, no
// dispatch entry for it (a compare per cycle for a review in flight would be
// API spend for nothing), and a prior verdict at another head to diff from.
// nil otherwise, which the planner reads as "not fetched". baseRef lets the
// compare recognise the hive's own merge of the base (DeltaDiff.BaseSync).
func reviewDeltaDiffFor(ctx context.Context, cfg *config.Config, differ reviewPlannerGitHub, artifact review.Artifact, state review.DispatchState, repo string, number int, baseRef, headSHA, bodyDigest string) *review.DeltaDiff {
	if differ == nil || !cfg.Review.DeltaRereviewEnabled() || strings.TrimSpace(headSHA) == "" {
		return nil
	}
	if _, judged := artifact.AggregateForBody(repo, number, headSHA, bodyDigest); judged {
		return nil
	}
	if !state.PendingSince(repo, number, headSHA).IsZero() {
		return nil
	}
	prior, ok := artifact.PriorAggregateFor(repo, number, headSHA)
	if !ok || !review.PriorAnchorsDelta(prior) {
		// A prior that anchors no delta (a reject or an incomplete
		// verdict, one a review head left unanswered, or one in which a
		// perspective says only that a rate limit kept it from reading
		// the PR) gets a full review, which needs no compare.
		return nil
	}
	diff := differ.ReviewDeltaDiff(ctx, repo, baseRef, prior.HeadSHA, headSHA)
	return &diff
}

// carryReviewDispatchAcrossHeadMoves rewrites pending dispatch rows whose
// PR head moved to a same-patch head (review.CarryPendingAcrossHeadMoves),
// asking GitHub once per moved row head. No client means no carry.
func carryReviewDispatchAcrossHeadMoves(ctx context.Context, ghr reviewPlannerGitHub, state review.DispatchState, prs []review.PullRequest, candidates []github.PullRequest, org string, logger *slog.Logger) review.DispatchState {
	if ghr == nil || len(state.Pending) == 0 {
		return state
	}
	bases := make(map[string]string, len(candidates))
	for _, pr := range candidates {
		bases[fmt.Sprintf("%s#%d", strings.ToLower(fullRepoName(pr.Repo, org)), pr.Number)] = pr.BaseRef
	}
	state, rebinds := review.CarryPendingAcrossHeadMoves(state, prs, org, func(repo string, number int, oldHead, newHead string) bool {
		base := bases[fmt.Sprintf("%s#%d", strings.ToLower(repo), number)]
		if base == "" {
			return false
		}
		return ghr.ReviewHeadsSamePatch(ctx, repo, base, oldHead, newHead)
	})
	for _, r := range rebinds {
		logger.Info("review dispatch row carried across head move", "pr", fmt.Sprintf("%s#%d", r.Repo, r.Number), "h1", r.From, "h2", r.To, "perspective", string(r.Perspective), "agent", r.Agent, "why", "same-patch")
	}
	return state
}

// reviewRequiredChecks is the runs of the base's required checks on pr's
// head, from the CI snapshot the cycle listed (pr.CIActivity, the set the
// dashboard's bot_pr_review_rerun row reads), each with when it completed,
// and when the snapshot was taken: the older of the check-run listing and,
// when they were read, the commit statuses. A snapshot of another head, or
// none, is no runs.
func reviewRequiredChecks(pr github.PullRequest) ([]review.RequiredCheckRun, time.Time) {
	a := pr.CIActivity
	if a == nil || strings.TrimSpace(pr.HeadSHA) == "" || !strings.EqualFold(strings.TrimSpace(a.Head), strings.TrimSpace(pr.HeadSHA)) {
		return nil, time.Time{}
	}
	var runs []review.RequiredCheckRun
	for _, name := range a.Required {
		for _, check := range a.ChecksForRequired(name) {
			run := review.RequiredCheckRun{Name: name, State: check.State, Conclusion: check.Conclusion}
			if check.State == "completed" && check.Since != nil {
				run.CompletedAt = *check.Since
			}
			runs = append(runs, run)
		}
	}
	var observed time.Time
	if a.ObservedAt != nil {
		observed = *a.ObservedAt
	}
	if a.StatusesKnown && a.StatusesObservedAt != nil && (observed.IsZero() || a.StatusesObservedAt.Before(observed)) {
		observed = *a.StatusesObservedAt
	}
	return runs, observed
}

// reviewMergeReady reports a PR whose review verdict is the only thing
// between it and a merge: CI settled green, GitHub says mergeable, not a
// draft.
func reviewMergeReady(pr github.PullRequest) bool {
	return pr.CIStatus == "success" && pr.Mergeable == github.MergeableYes && !pr.Draft
}

// reviewCIFailing reports a PR head whose gating CI is definitely red, with
// the failing check names for the rework reason. It uses the same predicate
// the review queue payload uses
// (github.PullRequest.ReviewBlockingChecks), so a non-required,
// continue-on-error or "(report only)" check never sends a head to rework.
func reviewCIFailing(pr github.PullRequest) (bool, []string) {
	checks := pr.ReviewBlockingChecks()
	return len(checks) > 0, checks
}

// reviewCheckWait is whether a PR's review waits for its checks, by the same
// test and limits the reviewer lane applies
// (github.PullRequest.LiveReviewCheckWait).
func reviewCheckWait(cfg *config.Config, pr github.PullRequest) github.ReviewCheckWait {
	return pr.LiveReviewCheckWait(fullRepoName(pr.Repo, cfg.Project.Org), github.ReviewCheckLimits{Max: cfg.Review.EffectiveChecksMaxWait(), NoChecks: cfg.Review.EffectiveNoChecksWait()}, time.Now())
}

// reviewCIPending reports a PR whose review waits for its checks.
func reviewCIPending(cfg *config.Config, pr github.PullRequest) bool {
	return reviewCheckWait(cfg, pr).Waiting
}

// reviewPlanChangeRequests is the decision ledger the review planner reads;
// tests swap it.
var reviewPlanChangeRequests = func() review.HumanChangeRequestStore { return review.DefaultHumanChangeRequests() }

// reviewClankerBlocked reports whether the clanker-requested policy is still
// deciding on a PR in a close repository, so review, approval and merge-queue
// work must skip it (hivecommons/hive#23935). Boot points it at the GitHub
// client; tests swap it. The default blocks nothing, so a hive whose client is
// not wired keeps today's behaviour.
var reviewClankerBlocked = func(repo string, number int, labels []string) bool { return false }

// anyAnsweredReviewHead reports whether any open or held PR's current head
// carries a maintainer's answer.
func anyAnsweredReviewHead(cfg *config.Config, actionable *github.ActionableResult, answered func(fullRepo string, pr github.PullRequest) bool) bool {
	for _, items := range [][]github.PullRequest{actionable.PRs.Items, actionable.PRs.Held} {
		for _, pr := range items {
			if fullRepo := fullRepoName(pr.Repo, cfg.Project.Org); fullRepo != "" && pr.Number > 0 && answered(fullRepo, pr) {
				return true
			}
		}
	}
	return false
}

// planReviewDispatchWith is planReviewDispatchForCycle without the governor's
// mode-pause read: no fix candidate counts as paused by the current mode.
func planReviewDispatchWith(ctx context.Context, cfg *config.Config, actionable *github.ActionableResult, agentMgr crux.Runtime, beadStores map[string]*beads.Store, ghr reviewPlannerGitHub, fixerHeld func(repo string, number int) (holder string, held bool), logger *slog.Logger) review.DispatchPlan {
	return planReviewDispatchForCycle(ctx, cfg, actionable, agentMgr, beadStores, ghr, fixerHeld, nil, logger)
}

// planReviewDispatchForCycle plans the cycle's review and fix kicks.
// fixerHeld, when set, is the one-fixer rule's live read of who else is
// fixing a PR (a lane worker's claim or a relay's fix dispatch, dashboard
// Server.ReviewFixerHeld): the resident fixer yields to whoever it names
// rather than pushing to one branch twice (hivecommons/hive#26253). Nil
// keeps the old behaviour. fixerModePaused, when set, is the governor's read
// of the agents its current mode pauses (governor.Governor.AgentPausedByMode):
// a fix is planned for the next candidate, not for a paused one
// (hivecommons/hive#26536). Nil pauses nobody.
func planReviewDispatchForCycle(ctx context.Context, cfg *config.Config, actionable *github.ActionableResult, agentMgr crux.Runtime, beadStores map[string]*beads.Store, ghr reviewPlannerGitHub, fixerHeld func(repo string, number int) (holder string, held bool), fixerModePaused func(agent string) bool, logger *slog.Logger) review.DispatchPlan {
	if cfg == nil || actionable == nil {
		return review.DispatchPlan{}
	}
	// With review dispatch off, a maintainer's answer on a head (a
	// changes_requested review or `/hive decision <instruction>`) is still
	// handed to the author agent: the decision reply promises a new head,
	// and the PR sits at 070-fixing waiting for it (Danathar/dns-failover#155
	// waited with no fix kick on a hive without review.require_approval).
	// Only answered heads are planned; with none, nothing is loaded.
	answeredOnly := !cfg.Review.ReviewDispatchEnabled()
	changeRequests := reviewPlanChangeRequests()
	answered := func(fullRepo string, pr github.PullRequest) bool {
		return review.HumanChangeRequestFor(changeRequests, fullRepo, pr.Number, pr.HeadSHA) != nil
	}
	if answeredOnly && !anyAnsweredReviewHead(cfg, actionable, answered) {
		return review.DispatchPlan{}
	}
	botRoute := reviewBotAuthorRoute(cfg)
	state, err := review.LoadDispatchState("")
	if err != nil && !os.IsNotExist(err) {
		logger.Warn("review dispatch state unavailable; starting fresh", "error", err)
	}
	// classification.review_bots, read the same way installReviewBots reads
	// it for the thread reconciler (#7360): hive.yaml wins, hive-project.yaml
	// is the fallback. Feeds the reviewer's read step (#9360); empty/off
	// leaves ReviewBotLogins empty and the prompt section is skipped.
	reviewBots, rbErr := cfg.EffectiveReviewBots(os.Getenv("HIVE_PROJECT_YAML"))
	if rbErr != nil && logger != nil {
		logger.Warn("classification.review_bots: project file unreadable; reviewer will not see bot findings this pass", "error", rbErr)
	}
	artifact, err := review.LoadArtifact("")
	if err != nil && !os.IsNotExist(err) {
		logger.Warn("review verdict artifact unavailable for dispatch planning", "error", err)
	}
	prAgents := auditPRAgents(cfg.Project.Org, time.Now().Add(-auditPRAttributionWindow), "")
	candidates := make([]github.PullRequest, 0, len(actionable.PRs.Items)+len(actionable.PRs.Held))
	// heldPRs remembers which candidates came from the hold class, so the
	// planner never reads a held head's approval label as settled.
	heldPRs := map[string]bool{}
	seenPRs := map[string]bool{}
	labelGated := 0
	// Only skip on a readable artifact: an unread one cannot show the swarm
	// has no blocking verdict on the head.
	var approvalStandsIn automerge.MergerAuthorizer
	if err == nil || os.IsNotExist(err) {
		approvalStandsIn = trustedApprovalSatisfiesMerger(cfg)
	}
	addCandidates := func(items []github.PullRequest, held bool) {
		for _, pr := range items {
			fullRepo := fullRepoName(pr.Repo, cfg.Project.Org)
			key := github.ReviewQueueKey(fullRepo, pr.Number)
			if fullRepo == "" || pr.Number <= 0 || seenPRs[key] {
				continue
			}
			seenPRs[key] = true
			if answeredOnly && !answered(fullRepo, pr) {
				continue
			}
			// The clanker-requested close policy is still deciding on this
			// PR: spend no review work on it until it is closed or
			// released (hivecommons/hive#23935).
			if reviewClankerBlocked(fullRepo, pr.Number, pr.Labels) {
				continue
			}
			// review.trusted_approval_satisfies: a trusted merger already
			// approved this head and that approval is its review of
			// record, so no reviewer is asked about it
			// (hivecommons/hive#24888). A new push needs a new approval
			// and brings the head back here. A maintainer's recorded
			// answer on the head still reaches the planner for its fix kick.
			if _, ok := trustedApprovalStandsIn(artifact, fullRepo, pr, approvalStandsIn); ok && !answered(fullRepo, pr) && (cfg.Decisions.OneRuleMode() == config.OneRuleModeOff || !pr.HasOlderChangeRequest()) {
				continue
			}
			// review.require_labels: an unlabelled PR is never dispatched
			// to the swarm. The relay refuses it independently.
			if !cfg.Review.AdmitsPRLabels(pr.Labels) {
				labelGated++
				continue
			}
			if held {
				heldPRs[key] = true
			}
			candidates = append(candidates, pr)
		}
	}
	addCandidates(actionable.PRs.Items, false)
	addCandidates(actionable.PRs.Held, true)
	if labelGated > 0 && logger != nil {
		logger.Info("review label gate withheld PRs from review dispatch",
			"withheld", labelGated, "candidates", len(candidates),
			"require_labels", strings.Join(cfg.Review.NormalizedRequireLabels(), ","))
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		ri, rj := candidates[i].ReviewRank, candidates[j].ReviewRank
		if ri > 0 && rj > 0 && ri != rj {
			return ri < rj
		}
		return ri > 0 && rj <= 0
	})

	scopeReader := reviewScopeLinearReader(cfg, logger)
	// Repo write permission for the HUMAN DECISION NEEDED addressees
	// (hivecommons/hive#22716); nil leaves every decider unconfirmed.
	deciderPerms, _ := ghr.(reviewRepoWriterReader)
	preparationHeads := reviewPreparationHeads(ctx, cfg, candidates, reviewPreparationObserver(cfg, ghr, logger), artifact, logger)
	// Backlog items still blocked on each PR, for the reviewer to re-check
	// (hivecommons/hive#23071); one ledger read per sweep.
	blockedBacklog := github.ReviewBacklogBlockedItems()
	prs := make([]review.PullRequest, 0, len(candidates))
	for _, pr := range candidates {
		lane := classify.Classify(github.Issue{Title: pr.Title, Labels: pr.Labels}).Lane
		fullRepo := fullRepoName(pr.Repo, cfg.Project.Org)
		// A definitely red head belongs to the rework/fix lane; the planner
		// leaves it out of the review queue this cycle
		// (review.DispatchPlan.RedCISkipped).
		ciFailing, ciFailingChecks := reviewCIFailing(pr)
		checkWait := reviewCheckWait(cfg, pr)
		if checkWait.Overdue && logger != nil {
			logger.Info("review no longer waits for the checks", "repo", fullRepo, "pr", pr.Number, "head", pr.HeadSHA,
				"reason", checkWait.Reason(time.Now()), "checks_max_wait", cfg.Review.EffectiveChecksMaxWait().String())
		}
		item := review.PullRequest{
			Repo: pr.Repo,
			// A held head is never settled for merge by a label
			// (review.SettledForMerge).
			Held:   heldPRs[github.ReviewQueueKey(fullRepo, pr.Number)],
			Number: pr.Number,
			Title:  pr.Title,
			Author: pr.Author,
			Labels: append([]string(nil), pr.Labels...),
			// The reviewer lane's pass, bound to a head by the escalation
			// ledger: the `reviewer-passed` label alone is not an approval
			// for a commit (review.SettledForMerge).
			ReviewerPassedHead: reviewerPassedHead(fullRepo, pr.Number),
			HeadSHA:            pr.HeadSHA,
			UpdatedAt:          pr.UpdatedAt,
			BodyDigest:         pr.BodyDigest,
			URL:                pr.URL,
			Lane:               string(lane),
			// Attribution trailer, carried for consumers and the audit trail.
			// Not a planner input: the fix gate decides on the login author
			// alone (#8421, #13124).
			HiveAttributed: pr.HiveAttributed,
			// The authoring model from the same trailer: what review_models
			// exclusions compare against, and stamped into the verdict as
			// author_model (hivecommons/hive#13243).
			AuthorModel: pr.HiveModel,
			// The agy Orchestrator pair behind that id, when the trailer
			// recorded one (hivecommons/hive#23577): review_models family
			// exclusions compare against the pair, not the gemini prefix.
			AuthorOrchestratorPlanner:  pr.HiveOrchestratorPlanner,
			AuthorOrchestratorExecutor: pr.HiveOrchestratorExecutor,
			// Grounding anchor for the review prompt. Repo access is the
			// measured active ingredient in review quality (17%→67% hit rate,
			// 61% fewer false positives), so the reviewer is told which commit
			// to read rather than being left to infer from the diff.
			MergeBase:   pr.BaseSHA,
			AuthorAgent: prAgents[fmt.Sprintf("%s#%d", fullRepo, pr.Number)],
			// The author's base over every configured lane, enabled or not,
			// so a disabled or retired authoring replica still excludes its
			// family from reviewing it (hivecommons/hive#13552).
			AuthorBase: reviewAuthorBase(cfg, prAgents[fmt.Sprintf("%s#%d", fullRepo, pr.Number)]),
			// Run trailers (#8310) and the plan they name, for plan_match
			// (#8317). Identifiers and planner output only: the PR body
			// itself still never reaches the prompt.
			RunKey:        pr.HiveRun,
			PlanRef:       pr.HivePlan,
			PlanWave:      planWaveFor(cfg, beadStores, pr.HivePlan, pr.HiveRun),
			ScopeContract: pr.ScopeContract,
			// A maintainer's changes_requested review or `/hive decision`
			// on this head (hivecommons/hive#13041): the planner kicks the
			// fix lane with it instead of reviewing the head again.
			HumanChangeRequest: review.HumanChangeRequestFor(changeRequests, fullRepo, pr.Number, pr.HeadSHA),
			// A maintainer's bare `/hive decision approve` on this head
			// (hivecommons/hive#22430): the planner reads it as the head
			// answered-approved, so no fix is kicked and no person is held.
			HumanApproval: review.HumanApprovalFor(changeRequests, fullRepo, pr.Number, pr.HeadSHA),
			// The compare from the last judged head, for the delta
			// re-review, its trivial skip and the hive base-sync carry
			// (review.delta_rereview).
			DeltaDiff:     reviewDeltaDiffFor(ctx, cfg, ghr, artifact, state, fullRepo, pr.Number, pr.BaseRef, pr.HeadSHA, pr.BodyDigest),
			BaseDiffEmpty: pr.BaseDiffEmpty,
			// Open backlog items this PR's earlier reviews filed and parked
			// on it, re-checked at this head (hivecommons/hive#23071).
			BlockedBacklog: blockedBacklog(fullRepo, pr.Number),
			// Reviewer slots go to heads whose verdict unblocks a merge
			// first and to heads whose CI is still running last
			// (hivecommons/hive#15823).
			MergeReady: reviewMergeReady(pr),
			CIPending:  checkWait.Waiting,
			// Only a definite gating failure sets this; a pending head and
			// a head red only on an advisory check stay reviewable.
			CIFailing:       ciFailing,
			CIFailingChecks: ciFailingChecks,
			PreparationOwner: reviewMergeReady(pr) && !checkWait.Waiting &&
				pr.HeadSHA != "" && preparationHeads[github.ReviewQueueKey(fullRepo, pr.Number)] == pr.HeadSHA &&
				reviewPreparationOwesVerdict(artifact, fullRepo, pr),
		}
		// Who can make a HUMAN DECISION NEEDED call on this PR, so the
		// reviewer does not address it to an author who cannot
		// (hivecommons/hive#22567), nor to a dashboard owner who cannot
		// write to this repository (hivecommons/hive#22716).
		item.AuthorCanDecide, item.Deciders = reviewDecidersFor(ctx, cfg, deciderPerms, fullRepo, pr.Author)
		if cfg.Decisions.OneRuleMode() != config.OneRuleModeOff && pr.HasOlderChangeRequest() && !ciFailing && item.HumanChangeRequest == nil {
			item.RequestedChanges = requestedChangesForReview(ctx, ghr, pr, fullRepo, artifact, state, logger)
		}
		// The linked Linear issue's text for the scope contract, read here
		// so reviewers never need a Linear token (hivecommons/hive#14906);
		// only for a PR about to be reviewed at this head.
		if _, judged := artifact.AggregateForBody(fullRepo, pr.Number, pr.HeadSHA, pr.BodyDigest); !judged && state.PendingSince(fullRepo, pr.Number, pr.HeadSHA).IsZero() {
			reviewScopeContractFor(ctx, scopeReader, &item, logger)
		}
		// Changed paths for the bot-author model route's path exceptions
		// (review.bot_author_full_review_paths); fetched only for a listed
		// bot's PR that is about to be reviewed.
		item.ChangedFiles, item.ChangedFilesKnown = reviewBotRouteFilesFor(ctx, cfg, ghr, botRoute, artifact, state, fullRepo, pr.Number, pr.Author, pr.HeadSHA, pr.BodyDigest)
		// A supersede adoption keeps stage/074-adopted-by-hive on the
		// original, but its fixes go to the hive's copy: the fix gate must
		// not read the label as an in-place adoption of this branch.
		item.SupersedingPR, item.SupersededByHive = reviewSupersedingCopy(fullRepo, pr.Number)
		item.DuplicateHeldBy = stagelabels.Shared().DuplicateHeldBy(fullRepo, pr.Number)
		// The base's required checks on this head, for the one re-review of
		// another bot's changes_requested head after a check that was red
		// when the verdict arrived has passed.
		item.RequiredChecks, item.RequiredChecksObservedAt = reviewRequiredChecks(pr)
		// Repository rules and dependency preflight (hivecommons/hive#19069),
		// gathered once per head for a PR about to be reviewed.
		item.PreflightSection = reviewPreflightFor(ctx, cfg, ghr, artifact, state, fullRepo, pr, logger)
		prs = append(prs, item)
	}
	// PRs a review webhook just fired for go first, so the early eval cycle
	// it triggered spends its review budget on them (hivecommons/hive#11091).
	prs = prioritizeEventPRs(prs, activeReviewEvents.Load())
	// A review in flight against a head the PR has since moved off keeps
	// counting when the new head is the same patch (hivecommons/hive#15823):
	// the row follows the head instead of being pruned and re-dispatched.
	state = carryReviewDispatchAcrossHeadMoves(ctx, ghr, state, prs, candidates, cfg.Project.Org, logger)
	agents := make([]review.AgentCapability, 0, len(cfg.Agents))
	for name, ac := range cfg.EnabledAgents() {
		cap := review.CapabilityFromConfig(name, ac)
		cap.Paused = cap.Paused || (agentMgr != nil && agentMgr.IsPaused(name))
		cap.Draining = reviewerAutoscaler.Draining(name)
		agents = append(agents, cap)
	}
	reviewBotLogins := []string{}
	if reviewBots.Enabled() {
		reviewBotLogins = reviewBots.Logins
	}
	// Reports the relay recorded after this cycle's verdict refresh: the
	// planner counts them as delivered instead of asking the head again.
	recordedTargets := make([]review.PullRequest, 0, len(prs))
	for _, pr := range prs {
		recordedTargets = append(recordedTargets, review.PullRequest{Repo: fullRepoName(pr.Repo, cfg.Project.Org), Number: pr.Number})
	}
	// Read before any prompt is built, so a review asked for at or after the
	// switch's since time carries the request to re-check the hive's open
	// blocking notes (own_threads_fixed_blocking.go).
	verifyOwnBlockingNotes := fixedBlockingNotes.on(cfg)
	providerBudgetExceeded, providerHeadroomPct := reviewerAutoscaler.providerGuardInputs(laneProvider(cfg, cfg.ReviewerAutoscaleAgent()), laneModel(cfg, cfg.ReviewerAutoscaleAgent()))
	// review.spare_ci_pending (#21829) reads the same lowest provider
	// headroom as the floor: the operator's lever over spare slots on
	// CI-pending heads above it.
	withholdCIPendingSpare := !cfg.Review.SpareCIPending.AllowsSpareReview(providerHeadroomPct)
	plan := review.PlanDispatch(prs, artifact, state, review.DispatchOptions{
		RecordedReports:      review.RecordedReportsFor("", recordedTargets),
		RequireApproval:      cfg.Review.RequireApproval,
		FanOut:               cfg.Review.EffectiveFanOut(),
		AnsweredHeadsOnly:    answeredOnly,
		MaxParallelReviews:   cfg.Review.EffectiveMaxParallelReviews(),
		MaxPerspectivesPerPR: cfg.Review.MaxPerspectivesPerPR,
		// The label a merger or owner queue action applies. A head that
		// already carries it is settled for merge and is not review work
		// (review.SettledForMerge); empty falls back to the default in
		// review.MergeApprovalLabels.
		AutoMergeLabel: cfg.Governor.Labels.AutoMerge,
		// A head carrying a hold label is never settled by an approval, so
		// the configured spellings ride along with the built-in ones.
		HoldLabels: append([]string{cfg.Sentinel.LabelOrDefault()},
			cfg.Project.IssueFilter.HardSuppressLabels.EffectiveNeedsHuman()...),
		Perspectives:         reviewPerspectiveSet(cfg, logger),
		CombinedPerspectives: cfg.Review.CombinedPerspectives,
		ReviewerAgents:       cfg.Review.ReviewerAgents,
		FixerAgent:           cfg.Review.FixerAgent,
		FixerFallbackAgents:  cfg.Review.EffectiveFixerFallbackAgents(),
		FixerAvailable:       reviewFixerAvailability(cfg, agentMgr),
		// One PR, one fixer across the hive's own agents, relays and lane
		// workers (hivecommons/hive#26253): the fix kick yields to a PR a
		// lane worker or a relay is fixing right now, read live.
		FixerHeld: fixerHeld,
		// A candidate the governor pauses in its current mode is skipped and
		// the next one is tried: the governor gate in runEvalCycle never
		// kicks a paused agent (hivecommons/hive#26536).
		FixerModePaused: fixerModePaused,
		// A fix for a PR that edits .github/workflows/** goes to a candidate
		// whose token can push it and that serves the PR's repo, the repo's
		// workflows lanes last; the PR's files are read only for a fix being
		// planned.
		FixerPushesWorkflows: reviewFixerPushesWorkflows(cfg),
		PRChangedFiles:       reviewFixChangedFiles(ctx, ghr),
		WorkflowsLanes:       cfg.WorkflowsCapableLanes,
		FixerPushBlocked:     cfg.AgentPushBlocked,
		FixerLanePushCapable: func(name string) bool { return pushCapableBuilderLane(cfg, name) },
		FixerExtraLanes:      extraPushCapableFixerLanes(cfg),
		PostComments:         cfg.Review.PostComments,
		WritingGuideSection:  cfg.Project.WritingGuideSection(),
		FixHumanPRs:          cfg.Review.FixHumanPRsEnabled(),
		// Quiet notification mode never acknowledges a clean review on
		// GitHub: the one-liner is an email to everyone to say nothing
		// happened, and the verdict is already on the evidence bundle.
		AcknowledgeNoFindings: cfg.Review.AcknowledgeNoFindings && !cfg.GitHub.Notifications.Quiet(),
		ReviseRepos:           cfg.Review.ReviseRepos,
		ReviseVerdictsBefore:  parseReviseCutoff(cfg.Review.ReviseVerdictsBefore, logger),
		PendingTTL:            cfg.Review.PendingReviewTTL(),
		PendingFixTTL:         cfg.Review.PendingReviewFixTTL(),
		MaxRedispatch:         cfg.Review.EffectiveMaxRedispatch(),
		// review.fix_exhausted_reroute_attempts: the bounded extra fix
		// attempts past the re-engagement cap the reroute policy may spend
		// on a fixer agent the PR's attempts never ran on.
		ExhaustedRerouteAttempts: cfg.Review.EffectiveFixExhaustedRerouteAttempts(),
		AgentGitHubRefusal:       github.AgentGitHubRefusalFunc(),
		HeadMaxRetries:           cfg.Review.HeadMaxRetries,
		ProjectOrg:               cfg.Project.Org,
		AIAuthor:                 cfg.EffectiveAIAuthor(),
		AppLogin:                 cfg.GitHub.BotLogin(),
		Agents:                   agents,
		ReviewBotLogins:          reviewBotLogins,
		ReviewBotMinPriority:     reviewBots.MinPriority,
		BlockAt:                  cfg.Review.Severity.BlockAt,
		PerspectiveModels:        cfg.Review.EffectivePerspectiveModels(),
		BotAuthorRoute:           botRoute,
		DeltaRereview:            cfg.Review.DeltaRereviewEnabled(),
		DeltaTrivialLines:        cfg.Review.EffectiveDeltaTrivialLines(),
		DeltaMaxAge:              cfg.Review.EffectiveDeltaMaxAge(),
		// review.own_threads.resolve_fixed_blocking (#21694).
		VerifyOwnBlockingNotes: verifyOwnBlockingNotes,
		// The provider floor the autoscalers hold scale-ups at also keeps
		// spare slots off pending-CI heads (hivecommons/hive#21830).
		ProviderBudgetExceeded: providerBudgetExceeded,
		ProviderHeadroomKnown:  providerHeadroomPct >= 0,
		ProviderHeadroomPct:    providerHeadroomPct,
		WithholdCIPendingSpare: withholdCIPendingSpare,
	})
	for _, k := range plan.FixKicks {
		if k.WorkflowsRouted {
			// from is empty when no candidate in the usual order was available.
			logger.Info("review fix routed to workflows-capable fixer", "repo", k.Repo, "pr", k.Number,
				"head", k.HeadSHA, "from", k.WorkflowsRoutedFrom, "agent", k.Agent)
		} else if slices.Contains(cfg.Review.EffectiveFixerFallbackAgents(), k.Agent) {
			logger.Info("review fix routed to fallback fixer", "repo", k.Repo, "pr", k.Number,
				"primary", cfg.Review.FixerAgent, "agent", k.Agent)
		}
	}
	for _, x := range plan.FixExclusions {
		if x.Reason == review.FixDispatchExcludedHeldByWorker {
			// The resident fixer yielded to another channel (a lane worker's
			// claim or a relay's fix dispatch): worth its own line naming who
			// holds the PR, next to the routing lines above.
			logger.Info("review fix deferred: a lane worker or relay holds the PR",
				"repo", x.Repo, "pr", x.Number, "head", x.HeadSHA, "held_by", x.HeldBy)
		}
	}
	var carryPoster reviewCommentPoster
	if p, ok := ghr.(reviewCommentPoster); ok {
		carryPoster = p
	}
	recordReviewDeltaRestamps(ctx, plan, carryPoster, logger)
	pendingRecords, pendingAgents, confirmedAgents := review.PendingReviewerOccupancy(plan.State)
	if pendingRecords > 0 || plan.SettledReviews > 0 {
		logger.Info("review dispatch occupancy", "pending_records", pendingRecords,
			"pending_agents", pendingAgents, "delivery_confirmed_pending_agents", confirmedAgents,
			"settled_records", plan.SettledReviews, "planned_kicks", len(plan.ReviewKicks))
	}
	for _, k := range plan.ReviewKicks {
		if k.BotAuthorRouted {
			logger.Info("review routed bot-authored PR to bot_author_model", "repo", k.Repo, "pr", k.Number, "head", k.HeadSHA, "agent", k.Agent, "review_model", k.ReviewModel, "review_backend", k.ReviewBackend)
		}
	}
	for _, sk := range plan.SkippedReviewModels {
		logger.Info("review model fallback skipped perspective", "repo", sk.Repo, "pr", sk.Number, "head", sk.HeadSHA, "perspective", sk.Perspective, "agent", sk.Agent, "author_model", sk.AuthorModel)
	}
	expiredNow := map[string]struct{}{}
	for _, e := range plan.Expired {
		// Warn once per PR while it keeps expiring (#13687).
		key := prWarnKey(e.Repo, e.Number)
		expiredNow[key] = struct{}{}
		logger.Log(context.Background(), reviewExpiredWarn.level(key), "review pending expired", "repo", e.Repo, "pr", e.Number, "head", e.HeadSHA, "perspective", e.Perspective, "agent", e.Agent, "age", e.Age.Round(time.Second).String(), "expiries", e.Count, "cap_caused", e.CapCaused)
	}
	reviewExpiredWarn.retain(expiredNow)
	for _, h := range plan.Exhausted {
		logger.Warn("review dispatch exhausted; holding PR for a human", "repo", h.Repo, "pr", h.Number, "head", h.HeadSHA, "reason", h.Reason)
	}
	for _, r := range plan.CheckRecoveredRevisits {
		logger.Info("review revisit planned: a required check red when the verdict arrived has passed", "repo", r.Repo, "pr", r.Number, "head", r.HeadSHA, "checks", strings.Join(r.Checks, ","), "verdict_at", r.VerdictAt)
	}
	for _, e := range plan.CheckRecoveredEnded {
		if e.KickedOnly == 0 {
			logger.Info("review revisit ended: every owed perspective answered the re-review", "repo", e.Repo, "pr", e.Number, "head", e.HeadSHA, "verdict", string(e.Verdict), "answered", e.Answered, "kicked_only", e.KickedOnly)
		} else {
			logger.Info("review revisit ended: some owed perspectives answered without a dispatch stamp, or not at all", "repo", e.Repo, "pr", e.Number, "head", e.HeadSHA, "verdict", string(e.Verdict), "answered", e.Answered, "kicked_only", e.KickedOnly)
		}
	}
	for _, f := range plan.ForcedFixes {
		logger.Warn("review fix forced: changes_requested head starved by the revisit path", "repo", f.Repo, "pr", f.Number, "head", f.HeadSHA, "reason", f.Reason, "cycles", f.Cycles, "limit", review.RevisitStarvationCycles)
	}
	for _, r := range plan.ReviewErrorEscalations {
		logger.Warn("review keeps failing for a hive-side reason (credential, token or quota); operator attention needed, retrying after backoff", "repo", r.Repo, "pr", r.Number, "head", r.HeadSHA, "failures", r.Count, "perspectives", r.Perspectives, "last_failed_at", r.FailedAt, "next_backoff", review.ReviewErrorBackoff(r.Count).String())
	}
	promotedNow := map[string]struct{}{}
	for _, w := range plan.Promoted {
		key := prWarnKey(w.Repo, w.Number)
		promotedNow[key] = struct{}{}
		logger.Log(context.Background(), reviewPromotedWarn.level(key), "review dispatch promoted: head starved of a reviewer walked ahead of the queue", "repo", w.Repo, "pr", w.Number, "head", w.HeadSHA, "reason", w.Reason, "cycles", w.Cycles, "since", w.FirstAt, "limit", review.ReviewWaitStarvationCycles)
	}
	reviewPromotedWarn.retain(promotedNow)
	for _, w := range plan.SettledForMerge {
		// A settled head costs no reviewer. Logged so the saving is visible
		// next to the wait and promotion lines rather than only in the
		// reviewer count.
		logger.Debug("review dispatch settled: head already carries its merge approval, not queued", "repo", w.Repo, "pr", w.Number, "head", w.HeadSHA, "reason", w.Reason)
	}
	for _, w := range plan.Waiting {
		logger.Info("review dispatch waiting: perspectives still owed, no reviewer this cycle", "repo", w.Repo, "pr", w.Number, "head", w.HeadSHA, "reason", w.Reason)
	}
	logSpareCIPendingHeld(logger, plan.SpareCIPendingHeld, providerHeadroomPct, cfg.Review.SpareCIPending)
	logRedCISkipped(logger, plan.RedCISkipped)
	for _, k := range plan.ReviewKicks {
		logger.Info("review swarm kick planned", "repo", k.Repo, "pr", k.Number, "head", k.HeadSHA, "agent", k.Agent, "perspective", string(k.Perspective), "priority", k.Priority)
	}
	if len(plan.ReviewKicks)+len(plan.FixKicks)+len(plan.FixExclusions) > 0 {
		logger.Info("review swarm dispatch planned", "review_kicks", len(plan.ReviewKicks), "priority", reviewKickPrioritySummary(plan.ReviewKicks), "fix_kicks", len(plan.FixKicks), "fix_excluded", len(plan.FixExclusions), "fix_excluded_reasons", fixExclusionReasonSummary(plan.FixExclusions))
	}
	return plan
}

// fixExclusionReasonSummary renders the cycle's fix exclusions as
// "reason=count,..." (sorted) for the dispatch summary line, so fix_kicks: 0
// is never printed without saying why (hivecommons/hive#14665).
// reviewKickPrioritySummary counts this cycle's review kicks by the order
// reason that placed their PR (review.ReviewPriority*), e.g.
// "merge-ready=3 age=2".
func reviewKickPrioritySummary(kicks []review.DispatchKick) string {
	if len(kicks) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, k := range kicks {
		p := k.Priority
		if p == "" {
			p = review.ReviewPriorityAge
		}
		counts[p]++
	}
	order := []string{review.ReviewPriorityPreparation, review.ReviewPriorityPreparationYield, review.ReviewPriorityMergeReady, review.ReviewPriorityStarved, review.ReviewPriorityAge, review.ReviewPriorityCIPendingSpare}
	parts := make([]string, 0, len(counts))
	for _, p := range order {
		if n := counts[p]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", p, n))
			delete(counts, p)
		}
	}
	rest := make([]string, 0, len(counts))
	for p := range counts {
		rest = append(rest, p)
	}
	sort.Strings(rest)
	for _, p := range rest {
		parts = append(parts, fmt.Sprintf("%s=%d", p, counts[p]))
	}
	return strings.Join(parts, " ")
}

func fixExclusionReasonSummary(exclusions []review.FixDispatchExclusion) string {
	if len(exclusions) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, x := range exclusions {
		counts[x.Reason]++
	}
	reasons := make([]string, 0, len(counts))
	for r := range counts {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	parts := make([]string, 0, len(reasons))
	for _, r := range reasons {
		parts = append(parts, fmt.Sprintf("%s=%d", r, counts[r]))
	}
	return strings.Join(parts, ",")
}

// recordReviewDeltaRestamps writes the verdicts the planner carried forward
// onto a new head without a session (trivial delta, review.delta_rereview)
// into the verdict artifact, and logs each one. A write failure is logged,
// not fatal: the next cycle plans the same restamp again. When the restamp is
// a same-patch carry (the head moved but the PR's diff against the base did
// not), poster is used to post a note on the PR, because a verdict carried
// onto a head no reviewer read must not be silent.
func recordReviewDeltaRestamps(ctx context.Context, plan review.DispatchPlan, poster reviewCommentPoster, logger *slog.Logger) {
	if len(plan.DeltaRestamps) == 0 {
		return
	}
	for _, r := range plan.DeltaRestamps {
		note := ""
		if r.Aggregate.Delta != nil {
			note = r.Aggregate.Delta.Note
		}
		baseSync := r.Aggregate.Delta != nil && r.Aggregate.Delta.BaseSync
		samePatch := r.Aggregate.Delta != nil && r.Aggregate.Delta.SamePatch
		carried := ""
		if r.Aggregate.Delta != nil && len(r.Aggregate.Delta.CarriedPerspectives) > 0 {
			names := make([]string, 0, len(r.Aggregate.Delta.CarriedPerspectives))
			for _, p := range r.Aggregate.Delta.CarriedPerspectives {
				names = append(names, string(p))
			}
			carried = strings.Join(names, ",")
		}
		logger.Info("review delta re-stamped verdict without a session", "repo", r.Repo, "pr", r.Number, "head", r.HeadSHA, "previous_head", r.PreviousHead, "verdict", r.Aggregate.Verdict, "base_sync", baseSync, "same_patch", samePatch, "carried", carried, "note", note)
	}
	written, err := review.RecordDeltaRestamps("", plan.DeltaRestamps, time.Now().UTC())
	if err != nil {
		logger.Warn("failed to record review delta re-stamps", "error", err, "count", len(plan.DeltaRestamps))
		return
	}
	if poster == nil || written == 0 {
		return
	}
	for _, r := range plan.DeltaRestamps {
		body, ok := review.CarriedReviewNotice(r)
		if !ok {
			continue
		}
		if err := poster.CreateIssueCommentBudgeted(ctx, r.Repo, r.Number, body); err != nil {
			logger.Warn("review carry: could not post the carried-verdict note", "repo", r.Repo, "pr", r.Number, "head", r.HeadSHA, "error", err)
			continue
		}
		logger.Info("review carry: posted the carried-verdict note", "repo", r.Repo, "pr", r.Number, "head", r.HeadSHA, "previous_head", r.PreviousHead)
		// The aggregate was recorded before the note was posted (a record
		// failure must be retried, a posted note must not be duplicated), so
		// it still says no note is on the PR. Record the posting now: the
		// stage tracker claims the note only when this flag is true, and a
		// reader must never be told a note is there when posting failed. A
		// failure here only costs the tracker its sentence, not the verdict.
		posted := r
		if posted.Aggregate.Delta != nil {
			delta := *posted.Aggregate.Delta
			delta.NotePosted = true
			posted.Aggregate.Delta = &delta
		}
		if _, err := review.RecordDeltaRestamps("", []review.DeltaRestamp{posted}, time.Now().UTC()); err != nil {
			logger.Warn("review carry: could not record that the carried-verdict note was posted", "repo", r.Repo, "pr", r.Number, "head", r.HeadSHA, "error", err)
		}
	}
}

func refreshReviewVerdicts(cfg *config.Config, logger *slog.Logger) {
	refreshReviewVerdictsForPRs(cfg, nil, logger)
}

func refreshReviewVerdictsForPRs(cfg *config.Config, prs []review.PullRequest, logger *slog.Logger) {
	if cfg == nil || !shouldRefreshReviewVerdicts(cfg) {
		return
	}
	started := time.Now()
	// One read of the dispatch state feeds every reader of it below.
	state := reviewRefreshDispatchState(logger)
	opts := review.AggregateOptions{
		// Unanimity is judged against what a PR was eligible to receive. Without
		// this the cap makes approve unreachable and every PR aggregates to
		// requires_human.
		MaxPerspectivesPerPR: cfg.Review.MaxPerspectivesPerPR,
		Perspectives:         reviewPerspectiveSet(cfg, logger),
		// A combined kick asks every perspective whatever the cap says, and
		// every perspective the planner asked for on a head is owed by name
		// until it reports.
		CombinedPerspectives:       cfg.Review.CombinedPerspectives,
		Asked:                      review.AskedFromState(state),
		SelfAuthoredDecisionPolicy: cfg.Review.EffectiveSelfAuthoredDecisionPolicy(),
		// The one rule for asking a person (hivecommons/hive#27691): only the
		// security perspective's "requires a person" parks a head.
		SendBackNonSecurityPersonVerdict: cfg.Decisions.OneRuleSendBackNonSecurityVerdict(),
		// Owner rule: the hive's superseding copies auto-merge; their
		// reviewer findings go to the fixer, not to a person.
		HiveSupersedingAutoMergeOff: !cfg.AutoMerge.HiveSuperseding.AutoMergeEnabled(),
		SensitivePaths:              cfg.Security.SensitivePaths,
		ModelStamps:                 review.ModelStampsFromState(state),
		ExpectedHeads:               cfg.ExpectedReviewHeads(),
		MissingHeads:                review.MissingHeadsFromState(state),
		// The fixer's attempts on each contributor PR the hive adopted in
		// place, so the fix cycle cap hands such a PR to a person once the
		// dispatcher stops fixing it.
		FixAttemptsFor: reviewFixAttemptsFor(cfg, state, prs),
		// Under block_at P3 a low or info finding blocks, so a change
		// request made only of them is not downgraded to approve.
		BlockAt: cfg.Review.Severity.BlockAt,
	}
	var artifact review.Artifact
	var err error
	if prs == nil {
		artifact, err = review.CollectAndMerge("", "", opts, time.Now().UTC())
	} else {
		artifact, err = review.CollectAndMergeForPRs("", "", prs, opts, time.Now().UTC())
	}
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warn("failed to refresh review verdicts", "error", err)
		}
		return
	}
	logger.Info("review verdict artifact refreshed", "aggregates", len(artifact.Items),
		"elapsed", time.Since(started), "report_files_read", artifact.Collection.FilesRead,
		"new_report_receipts", artifact.Collection.NewReports, "max_new_report_lag", artifact.Collection.MaxReportLag,
		"unreadable_reports_skipped", artifact.Collection.UnreadableSkipped)
}

// reviewFixAttemptsFor is the verdict refresh's FixAttemptsFor: the fix
// attempts the dispatch state records for each PR in prs the hive adopted in
// place and did not open, counted while no fix is pending on the judged head
// (review.FixAttemptsFromState). Such a PR takes the hive's fixes, and when
// the dispatcher refuses its next fix (fix-attempts-exhausted) the cap turns
// its verdict into a requires_human a person's Approve or `/hive decision
// approve` can release.
//
// The in-place adoption is read from the shared stage store
// (adoptedInPlace, the record the stage engine's fixer-exhausted park reads),
// not the 074 label, which is gone once the PR parks at 085. The dispatch
// state keeps a PR's attempts for good, so a PR a person took back (no
// longer adopted) gets no count: its later heads go back to its author as
// before. The hive's own PRs, its superseding copies included, are left out
// by the stage engine's own test (the App's login, or this hive's identity):
// at the cap they keep the fixer-exhausted route (re-author, or 085
// fixer-exhausted), which a requires_human would pre-empt. A PR with no
// author known, or a hive with no identity configured, gets no count, as
// before.
func reviewFixAttemptsFor(cfg *config.Config, state review.DispatchState, prs []review.PullRequest) func(repo string, number int, headSHA string) int {
	id := hiveIdentity(cfg)
	if id.IsZero() {
		return nil
	}
	notHive := map[string]bool{}
	for _, pr := range prs {
		author := strings.TrimSpace(pr.Author)
		if author == "" || pr.AppAuthored || id.Matches(author) {
			continue
		}
		fullRepo := fullRepoName(pr.Repo, cfg.Project.Org)
		if !adoptedInPlace(fullRepo, pr.Number) {
			continue
		}
		notHive[github.ReviewQueueKey(fullRepo, pr.Number)] = true
	}
	if len(notHive) == 0 {
		return nil
	}
	return review.FixAttemptsFromState(state, func(repo string, number int) bool {
		return notHive[github.ReviewQueueKey(repo, number)]
	})
}

// reviewRefreshDispatchState reads the dispatch state for one verdict
// refresh. It stamps a verdict whose report omitted author_model /
// review_model with what the planner knew when it dispatched that review
// (hivecommons/hive#13243), names the review heads that ran out of retries
// while another head answered (hivecommons/hive#13542), and lists the
// perspectives asked on each head. No state is an empty state, never an
// error: the artifact is still collected, unstamped, and coverage falls back
// to the configured rule. Any other read error is logged.
func reviewRefreshDispatchState(logger *slog.Logger) review.DispatchState {
	state, err := review.LoadDispatchState("")
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warn("review dispatch state unavailable for the verdict refresh", "error", err)
		}
		return review.DispatchState{}
	}
	return state
}

func shouldRefreshReviewVerdicts(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	if cfg.Review.RequireApproval {
		return true
	}
	entries, err := os.ReadDir(review.ReportDir(""))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && strings.HasPrefix(name, review.ReviewReportFilePrefix) && strings.HasSuffix(name, review.ReviewReportFileSuffix) {
			return true
		}
	}
	return false
}

// reviewOutcomeResolveCap bounds how many vanished PRs one eval cycle asks
// GitHub about. A hive pointed at a busy org can see dozens of PRs merge
// between cycles; the rest are resolved next cycle, and an unresolved PR
// reads as still open, never as merged.
const reviewOutcomeResolveCap = 40

// prStateGetter is the slice of the GitHub client the outcome ledger needs.
type prStateGetter interface {
	GetPRState(ctx context.Context, repo string, number int) (github.PRState, error)
}

// reviewEvidenceOutcomeRecorder is the optional slice of the GitHub client
// that stamps a resolved outcome onto the PR's evidence bundle, so a PR this
// hive reviewed but did not merge stops reading as "outcome unknown".
type reviewEvidenceOutcomeRecorder interface {
	RecordReviewEvidenceOutcome(repo string, number int, st github.PRState, now time.Time)
}

// recordReviewOutcomes folds this cycle's open-PR enumeration into the
// review-outcome ledger (pkg/review/outcomes.go): every open PR is upserted,
// review evidence from the verdict artifact and the posted-review ledger is
// attached, and PRs that left the list are resolved to merged/closed with one
// GET each. It is what lets the dashboard say whether reviewed PRs merge
// faster than unreviewed ones on THIS hive, rather than counting verdicts.
func recordReviewOutcomes(ctx context.Context, cfg *config.Config, gh prStateGetter, actionable *github.ActionableResult, logger *slog.Logger) {
	if cfg == nil || actionable == nil {
		return
	}
	recordReviewOutcomesAt(ctx, cfg, gh, actionable, "", time.Now().UTC(), logger)
}

func recordReviewOutcomesAt(ctx context.Context, cfg *config.Config, gh prStateGetter, actionable *github.ActionableResult, path string, now time.Time, logger *slog.Logger) {
	ledger, err := review.LoadOutcomeLedger(path)
	if err != nil {
		logger.Warn("review outcomes: ledger unreadable, starting fresh", "error", err)
	}
	aiAuthor := cfg.EffectiveAIAuthor()
	open := make([]review.OpenPR, 0, len(actionable.PRs.Items))
	for _, pr := range actionable.PRs.Items {
		full := config.QualifyRepo(cfg.Project.Org, pr.Repo)
		open = append(open, review.OpenPR{
			Repo:          full,
			Number:        pr.Number,
			Author:        pr.Author,
			AgentAuthored: pr.HiveAttributed || pr.AppAuthored || (aiAuthor != "" && strings.EqualFold(pr.Author, aiAuthor)),
			CreatedAt:     pr.CreatedAt,
		})
	}

	// Review evidence: the verdict artifact knows the verdict; the links
	// ledger knows a review was posted even when its verdict could not bind
	// (queue-lane reviews of undispatched PRs). Earliest time wins.
	signals := map[string]review.ReviewSignal{}
	if art, err := review.LoadArtifact(""); err == nil {
		for _, it := range art.Items {
			key := it.Repo + "#" + strconv.Itoa(it.Number)
			prev, ok := signals[key]
			if !ok || (!it.RecordedAt.IsZero() && it.RecordedAt.Before(prev.At)) {
				signals[key] = review.ReviewSignal{At: it.RecordedAt, Verdict: it.Verdict}
			} else if ok && prev.Verdict == "" {
				prev.Verdict = it.Verdict
				signals[key] = prev
			}
		}
	}
	if links, err := github.LoadReviewLinks(""); err == nil {
		for key, link := range links {
			at := link.At
			if at.IsZero() {
				continue
			}
			prev, ok := signals[key]
			if !ok {
				signals[key] = review.ReviewSignal{At: at}
			} else if at.Before(prev.At) {
				prev.At = at
				signals[key] = prev
			}
		}
	}

	missing := ledger.Observe(now, open, signals)
	resolved := 0
	if gh != nil {
		for i, m := range missing {
			if i >= reviewOutcomeResolveCap {
				break
			}
			st, err := gh.GetPRState(ctx, m.Repo, m.Number)
			if err != nil {
				logger.Debug("review outcomes: could not resolve vanished PR", "repo", m.Repo, "number", m.Number, "error", err)
				continue
			}
			ledger.Resolve(m.Repo, m.Number, st.State, st.MergedAt, st.ClosedAt)
			resolved++
			if rec, ok := gh.(reviewEvidenceOutcomeRecorder); ok {
				rec.RecordReviewEvidenceOutcome(m.Repo, m.Number, st, now)
			}
		}
	}
	ledger.Snapshot(now)
	if err := ledger.Save(path, now); err != nil {
		logger.Warn("review outcomes: save failed", "error", err)
		return
	}
	if len(missing) > 0 {
		logger.Info("review outcomes recorded", "open", len(open), "left_queue", len(missing), "resolved", resolved)
	}
}

// reviewFixAuditor is the slice of the dashboard the withheld-fix audit
// needs, so the function is testable without a live server.
type reviewFixAuditor interface {
	AuditLog(user, action, detail, agent string)
}

// auditWithheldReviewFixes puts every fix the planner refused this cycle on
// the audit trail (#8421). A refusal is silent by design — the PR just does
// not get a bot commit — and silence is the one thing an operator cannot
// investigate, so each one names the PR, who opened it, and the
// review.fix_human_prs value at the time (on no longer permits the push:
// hivecommons/hive#12897). The planner records the exclusion and
// the withheld fix only on the cycle that first withholds a head (a persisted
// State.Withheld entry suppresses later cycles), so this does not repeat on
// every eval cycle.
func auditWithheldReviewFixes(plan review.DispatchPlan, auditor reviewFixAuditor, logger *slog.Logger) {
	// One WARN per changes_requested head that ends the cycle without a fix
	// kick: a PR shown as "Fixing" that nobody is fixing must be loud
	// (hivecommons/hive#14665) — once per (pr, head, reason), Debug while
	// the same exclusion persists (hivecommons/hive#15744).
	active := make(map[string]struct{}, len(plan.FixExclusions))
	defer func() { reviewFixExcludedWarn.retain(active) }()
	for _, x := range plan.FixExclusions {
		key := reviewFixExcludedWarnKey(x)
		active[key] = struct{}{}
		level := reviewFixExcludedWarn.level(key)
		if x.Reason == review.FixDispatchExcludedNotHiveAuthored || x.Reason == review.FixDispatchExcludedNotHiveAuthoredDCO || x.Reason == review.FixDispatchExcludedOtherBotAuthor || x.Reason == review.FixDispatchExcludedSupersededByHive || x.Reason == review.FixDispatchExcludedDuplicateHeld {
			// Policy skip (the hive never pushes to PRs it did not author), not a fault.
			if level == slog.LevelWarn {
				level = slog.LevelInfo
			}
		}
		if x.Reason == review.FixDispatchExcludedHeldByWorker {
			// Another channel is fixing the PR (a lane worker's claim or a
			// relay's fix dispatch), so the head is not unattended — not a
			// fault either (hivecommons/hive#26253).
			if level == slog.LevelWarn {
				level = slog.LevelInfo
			}
		}
		logger.Log(context.Background(), level, "review fix dispatch excluded",
			"repo", x.Repo, "pr", x.Number, "head_sha", x.HeadSHA, "author", x.Author, "reason", x.Reason, "attempts", x.Attempts, "held_by", x.HeldBy)
	}
	for _, w := range plan.WithheldFixes {
		if w.CarriedFrom != "" {
			// A delta re-stamp carried the verdict onto this head without a
			// session: nothing was published for it, so the line must not
			// say a review was.
			logger.Info("review fix withheld: PR not hive-authored; verdict carried from an earlier head without a review, nothing published for this head, nothing pushed",
				"repo", w.Repo, "pr", w.Number, "head_sha", w.HeadSHA, "carried_from", w.CarriedFrom, "author", w.Author, "setting", w.Setting, "setting_enabled", w.SettingEnabled)
		} else {
			logger.Info("review fix withheld: PR not hive-authored; review published, nothing pushed",
				"repo", w.Repo, "pr", w.Number, "head_sha", w.HeadSHA, "author", w.Author, "setting", w.Setting, "setting_enabled", w.SettingEnabled)
		}
		if auditor == nil {
			continue
		}
		detail := fmt.Sprintf("pr=%s#%d head=%s author=%s setting=%s=%t reason=%s", w.Repo, w.Number, w.HeadSHA, w.Author, w.Setting, w.SettingEnabled, w.Reason)
		if w.CarriedFrom != "" {
			detail += " carried_from=" + w.CarriedFrom
		}
		auditor.AuditLog("governor", "review_fix_withheld", detail, "")
	}
}

// reviewSupersedingCopy reports whether the stage store records a supersede
// adoption of repo#number (stagelabels.Record.SupersedingCopy) and the
// copy's number. No record reads as no supersession: the fix gate then
// decides exactly as before.
func reviewSupersedingCopy(fullRepo string, number int) (int, bool) {
	rec, ok := stagelabels.Shared().Get(stagelabels.Key(fullRepo, number))
	if !ok {
		return 0, false
	}
	return rec.SupersedingCopy()
}

func reviewFixExcludedWarnKey(x review.FixDispatchExclusion) string {
	return prWarnKey(x.Repo, x.Number) + "@" + strings.ToLower(strings.TrimSpace(x.HeadSHA)) + ":" + x.Reason
}

// fixDispatchStatusReader is the automerge engine's view of the review
// fixer's standing on a PR head (hivecommons/hive#15744): the persisted
// dispatch state, re-read per call so a stage pass sees the fixer's latest
// verdict. No state (fresh hive, unreadable file) reads as unknown. An
// exhausted head that holds the regression grant (review.RegressionGrantFor,
// hivecommons/hive#23643) reads as fixable, judged against the verdict
// artifact, so the PR is not parked or re-authored before the dispatcher
// kicks the granted fix; an unreadable artifact grants nothing. The reroute
// policy's read side (review.RerouteViewFromConfig) clears the exhaustion
// while an untried fixer agent could still take the bounded extra attempt,
// so the PR stays fixing until the dispatcher kicks the reroute or parks it.
func fixDispatchStatusReader(cfg *config.Config) func(repo string, number int, head string) (review.FixDispatchStatus, bool) {
	var (
		mu       sync.Mutex
		state    review.DispatchState
		modTime  time.Time
		size     int64
		loaded   bool
		artifact cachedVerdictArtifact
	)
	status := func(repo string, number int, head string) review.FixDispatchStatus {
		s := review.FixDispatchStatusFor(state, repo, number, head)
		if s.Exhausted() {
			s = s.WithRegressionGrant(state, artifact.load(), repo, number, head)
			// Resolved per call so a config reload applies without a
			// restart, like every other callback the stage options install.
			s = s.WithRerouteGrant(state, review.RerouteViewFromConfig(cfg), repo, number, head)
		}
		return s
	}
	return func(repo string, number int, head string) (review.FixDispatchStatus, bool) {
		mu.Lock()
		defer mu.Unlock()
		// A stage pass asks once per PR; re-parse only when the file moved.
		if fi, err := os.Stat(review.ReviewDispatchStatePath); err == nil && loaded && fi.ModTime().Equal(modTime) && fi.Size() == size {
			return status(repo, number, head), true
		} else if err == nil {
			modTime, size = fi.ModTime(), fi.Size()
		}
		st, err := review.LoadDispatchState("")
		if err != nil {
			loaded = false
			return review.FixDispatchStatus{}, false
		}
		state, loaded = st, true
		return status(repo, number, head), true
	}
}

// cachedVerdictArtifact is the review verdict artifact re-parsed only when
// its file moved. Not safe for concurrent use: its owner serializes calls.
type cachedVerdictArtifact struct {
	artifact review.Artifact
	modTime  time.Time
	size     int64
	loaded   bool
}

// load returns the artifact at review.ReviewVerdictsPath; an unreadable one
// is empty.
func (c *cachedVerdictArtifact) load() review.Artifact {
	fi, err := os.Stat(review.ReviewVerdictsPath)
	if err == nil && c.loaded && fi.ModTime().Equal(c.modTime) && fi.Size() == c.size {
		return c.artifact
	}
	art, lerr := review.LoadArtifact("")
	if err != nil || lerr != nil {
		c.artifact, c.loaded = review.Artifact{}, false
		return c.artifact
	}
	c.artifact, c.modTime, c.size, c.loaded = art, fi.ModTime(), fi.Size(), true
	return c.artifact
}

// reviewCommentPoster is the GitHub write postReviewAcknowledgements needs.
type reviewCommentPoster interface {
	CreateIssueCommentBudgeted(ctx context.Context, repo string, number int, body string) error
}

// postReviewAcknowledgements posts the one-line no-findings comment for each
// PR head the review-heads skip rule settled this cycle: every head approved
// every perspective with no findings, so no decision session ran to post it
// (hivecommons/hive#13542). The planner records each head once, so a failed
// post is logged rather than repeated.
func postReviewAcknowledgements(ctx context.Context, poster reviewCommentPoster, plan review.DispatchPlan, logger *slog.Logger) {
	if len(plan.Acknowledgements) == 0 || poster == nil {
		return
	}
	for _, a := range plan.Acknowledgements {
		if err := poster.CreateIssueCommentBudgeted(ctx, a.Repo, a.Number, a.Body); err != nil {
			logger.Warn("review heads: could not post the no-findings acknowledgement", "repo", a.Repo, "pr", a.Number, "head_sha", a.HeadSHA, "error", err)
			continue
		}
		logger.Info("review heads: posted the no-findings acknowledgement", "repo", a.Repo, "pr", a.Number, "head_sha", a.HeadSHA)
	}
}

func persistReviewDispatchState(plan review.DispatchPlan, delivered []review.DispatchKick, logger *slog.Logger) {
	writeReviewDispatchState(plan, func(planned []review.DispatchKick) review.DispatchState {
		return review.ConfirmDelivered(plan.State, planned, delivered)
	}, logger)
}

// persistReviewDispatchStateInProgress is the persist made while the kick pass
// is still delivering: it keeps the pending rows of planned kicks not yet
// confirmed, so a verdict from a kick still in flight binds to its dispatch
// (hivecommons/hive#15559). The end-of-pass persistReviewDispatchState drops
// the kicks that never landed.
func persistReviewDispatchStateInProgress(plan review.DispatchPlan, delivered []review.DispatchKick, logger *slog.Logger) {
	writeReviewDispatchState(plan, func([]review.DispatchKick) review.DispatchState {
		return review.ConfirmDeliveredInProgress(plan.State, delivered)
	}, logger)
}

func writeReviewDispatchState(plan review.DispatchPlan, confirm func(planned []review.DispatchKick) review.DispatchState, logger *slog.Logger) {
	planned := append(append([]review.DispatchKick(nil), plan.ReviewKicks...), plan.FixKicks...)
	if plan.State.GeneratedAt.IsZero() && len(planned) == 0 {
		return
	}
	state := confirm(planned)
	if err := review.WriteDispatchState("", state); err != nil {
		logger.Warn("failed to persist review dispatch state", "error", err)
	}
}

func atomicWrite(path string, data []byte) {
	_ = atomicfile.WriteFile(path, data, 0o644)
}

type runWaitObserver interface {
	RunWaitSnapshot() []dashboard.RunWaitSnapshot
}

var runWaitEscalationStore = getEscalationStore

func runWaitEscalationSweep(cfg *config.Config, runs runWaitObserver, logger *slog.Logger) {
	if cfg == nil || runs == nil {
		return
	}
	d := currentEscalationDispatcher()
	if d == nil {
		return
	}
	sev, ok := escalate.ParseSeverity(cfg.Runs.EffectiveWaitSeverity())
	if !ok {
		sev = escalate.SeverityDecision
	}
	// With the default floors (push and chat at page) a decision-severity
	// wait may reach no sink at all; latching the generation anyway would
	// spend its only escalation on nothing (hivecommons/hive#10088).
	if !d.Admits(sev) {
		if logger != nil {
			logger.Debug("run checkpoint wait escalation skipped: no escalation sink admits severity", "severity", sev)
		}
		return
	}
	timeout := time.Duration(cfg.Runs.EffectiveWaitTimeoutSeconds()) * time.Second
	snapshots := runs.RunWaitSnapshot()
	obs := make([]escalation.RunObservation, 0, len(snapshots))
	for _, run := range snapshots {
		obs = append(obs, escalation.RunObservation{
			Key:          run.Key,
			Title:        run.Title,
			Repo:         run.Repo,
			Stage:        run.Stage,
			Gen:          run.Gen,
			WaitingOn:    run.WaitingOn,
			WaitingSince: run.WaitingSince,
			Link:         run.Link,
		})
	}
	store := runWaitEscalationStore()
	for _, ev := range store.SweepRuns(obs, timeout, sev) {
		d.Dispatch(ev.Event)
		store.MarkRunWaitEscalated(ev.Key, ev.Gen)
		if logger != nil {
			logger.Info("run checkpoint wait escalated", "title", ev.Event.Title, "severity", ev.Event.Severity)
		}
	}
}

// issueUnparkLabelDriven adapts the repo policy to the sweep option. cfg is nil
// only in tests; nil leaves every repo on the default path.
func issueUnparkLabelDriven(cfg *config.Config) func(repo string) bool {
	return func(repo string) bool { return cfg.RepoLabelDriven(repo) }
}

func issueReleaseOnApprove(cfg *config.Config) func(repo string) bool {
	return func(repo string) bool {
		return cfg != nil && cfg.RepoReleaseOnApprove(repo)
	}
}

func issueReleaseVersionSource(cfg *config.Config) func(repo string) string {
	return func(repo string) string {
		if cfg == nil {
			return ""
		}
		return cfg.RepoReleaseVersionSource(repo)
	}
}

// repoLevelPtr is the level in force for repo as the pointer form
// QueueOnApproveAndUnholdAllowed takes; nil when the hive has no level.
func repoLevelPtr(cfg *config.Config, repo string) *int {
	if cfg == nil || cfg.ACMMLevel == nil {
		return nil
	}
	l := cfg.EffectiveACMMLevelForRepo(repo)
	return &l
}
