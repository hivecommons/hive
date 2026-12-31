package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/spokealerts"
	"github.com/hivecommons/hive/pkg/worksource"
)

// workSourceIssuesForCycle is the non-GitHub work-source overlay (#4187,
// #4731, #4975). Only the Issues half is replaced; PRs always come from
// GitHub. Both error paths FAIL CLOSED (empty issues, PR maintenance intact)
// so the hive never dispatches against a stale list or the GitHub issues it
// was configured to ignore. The success path applies the same exempt-label
// and issue-filter gates as GitHub enumeration (#4731). wsErr is the
// worksource.FromConfig error; when non-nil, ws is not consulted.
func workSourceIssuesForCycle(
	ctx context.Context,
	ws worksource.WorkSource,
	wsErr error,
	exempt []string,
	filter config.IssueFilterConfig,
	logger *slog.Logger,
) github.IssueResult {
	if wsErr != nil {
		logger.Error("work_source config error; failing closed for issues while preserving GitHub PR maintenance", "error", wsErr)
		return github.IssueResultFromItems([]github.Issue{})
	}
	wsIssues, listErr := ws.ListIssues(ctx)
	if listErr != nil {
		logger.Error("work_source enumeration failed; failing closed for issues while preserving GitHub PR maintenance", "source", ws.SourceType(), "error", listErr)
		return github.IssueResultFromItems([]github.Issue{})
	}
	items := append(worksource.ToGitHubIssues(wsIssues), worksource.RunStagesToGitHubIssues(wsIssues)...)
	items = github.FilterExemptIssues(items, exempt)
	filtered := items[:0]
	for _, issue := range items {
		if filter.Admits(issue.Labels) {
			filtered = append(filtered, issue)
		}
	}
	return github.IssueResultFromItems(filtered)
}

// workSourceIssuesForConfiguredCycle also returns the primary work source it
// built, so the caller can read its optional worksource.DisplaySource stats
// (the dashboard's #10174 source badge and dropped-item counter) without a
// second construction. It is nil on the GitHub-primary/additive path, where
// there is no non-GitHub primary source to report on.
func workSourceIssuesForConfiguredCycle(
	ctx context.Context,
	cfg *config.Config,
	ghClient *github.Client,
	base github.IssueResult,
	logger *slog.Logger,
) (github.IssueResult, worksource.WorkSource) {
	ghToken := cfg.GitHub.Token
	if ghToken == "" {
		ghToken = os.Getenv("HIVE_GITHUB_TOKEN")
	}
	if workSourcePrimaryIsGitHub(cfg.Governor.WorkSource) {
		ws, wsErr := worksource.AppendAdditive(emptyWorkSource{sourceType: "github"}, cfg.Governor.WorkSource)
		extras := workSourceIssuesForCycle(ctx, ws, wsErr, cfg.Governor.Labels.Exempt, cfg.Project.IssueFilter, logger)
		items := append([]github.Issue{}, base.Items...)
		items = append(items, extras.Items...)
		return github.IssueResultFromItems(items), nil
	}
	ws, wsErr := worksource.FromConfig(cfg.Governor.WorkSource, ghClient, ghToken, cfg.Project.Org, logger)
	return workSourceIssuesForCycle(ctx, ws, wsErr, cfg.Governor.Labels.Exempt, cfg.Project.IssueFilter, logger), ws
}

func workSourceOverlayEnabled(cfg config.WorkSourceConfig) bool {
	return (cfg.Type != "" && cfg.Type != "github") || cfg.RunStages || cfg.Wavefront.Enabled
}

// reportWorkSourceDisplayStats pushes this cycle's worksource.DisplaySource
// reading (display_name and the dropped-item tally) onto the dashboard
// server, for the Settings → Work Source badge and counter (ADR-0020,
// "Dashboard terminology", #10174). A ws that is nil or does not implement
// DisplaySource (every built-in source today) clears the stat instead, so a
// stale external reading never survives a switch back to GitHub/Linear/Jira.
func reportWorkSourceDisplayStats(dashSrv *dashboard.Server, ws worksource.WorkSource) {
	if dashSrv == nil {
		return
	}
	stats, ok := ws.(worksource.DisplaySource)
	if !ok {
		dashSrv.ClearWorkSourceExternalStats()
		return
	}
	dashSrv.SetWorkSourceExternalStats(stats.DisplayName(), stats.DroppedItems())
}

func workSourcePrimaryIsGitHub(cfg config.WorkSourceConfig) bool {
	return cfg.Type == "" || cfg.Type == "github"
}

type emptyWorkSource struct {
	sourceType string
}

func (s emptyWorkSource) SourceType() string { return s.sourceType }
func (s emptyWorkSource) ListIssues(context.Context) ([]worksource.Issue, error) {
	return []worksource.Issue{}, nil
}

// mergeResumeKicks appends crash-restarted agents to the due list ONLY through
// the governor's gate (#2573, #2627): unconditional resume kicks let a
// crash-looping CLI burn tokens on every eval cycle, past any cadence or
// budget. allow is Governor.AllowResumeKickReason. An agent already due keeps
// its single slot; order is governor-due first, then admitted restarts.
//
// The second result lists the restarted agents the gate REFUSED, each with the
// gate's reason (#9612). Only an interval-throttled agent is expected to work
// and waits on its next scheduled slot, which an operator watching the pane
// cannot distinguish from a healthy idle agent, so the caller surfaces those
// as a dashboard alert (spokealerts.ResumeKickHeld). A budget refusal is
// already covered by the fleet-wide budget-exhausted banner, and a paused,
// unscheduled, on-demand or non-interval agent is idle by configuration; those
// are logged here and get no per-agent banner.
func mergeResumeKicks(agentsDue, restartedAgents []string, allow func(string) (bool, governor.ResumeRefusal), logger *slog.Logger) ([]string, []spokealerts.ResumeKickHeldAgent) {
	if len(restartedAgents) == 0 {
		return agentsDue, nil
	}
	dueSet := make(map[string]bool, len(agentsDue))
	for _, a := range agentsDue {
		name, _ := config.SplitCadenceTargetKey(a)
		dueSet[name] = true
	}
	var held []spokealerts.ResumeKickHeldAgent
	for _, a := range restartedAgents {
		if dueSet[a] {
			continue
		}
		if ok, reason := allow(a); !ok {
			switch reason {
			case governor.ResumeRefusalIntervalThrottle:
				logger.Warn("restarted agent NOT resume-kicked (cadence/budget gate); it idles until its next scheduled slot", "agent", a, "reason", string(reason))
			case governor.ResumeRefusalBudgetExhausted:
				logger.Warn("restarted agent NOT resume-kicked (cadence/budget gate); budget exhausted, kicks suspended", "agent", a, "reason", string(reason))
			case governor.ResumeRefusalContributorCovering:
				logger.Info("restarted agent NOT resume-kicked; a contributor relay is covering its role (contributor_first)", "agent", a, "reason", string(reason))
			default:
				logger.Info("restarted agent NOT resume-kicked (cadence/budget gate); idle by configuration", "agent", a, "reason", string(reason))
			}
			held = append(held, spokealerts.ResumeKickHeldAgent{Agent: a, Reason: reason})
			continue
		}
		agentsDue = append(agentsDue, a)
		logger.Info("adding restarted agent to kick list", "agent", a)
	}
	return agentsDue, held
}

// resumeKickStatusSource is the subset of crux.Runtime the resume-kick-held
// reconcile reads.
type resumeKickStatusSource interface {
	GetStatusFast(name string) (*crux.Process, error)
	AllStatuses() map[string]*crux.Process
}

// resumeKickHeldFacts wires the resume-kick-held reconcile (#9612) to the
// agent manager and the governor gate. Statuses come from GetStatusFast; when
// that errs (agent unknown OR manager busy) one AllStatuses snapshot, taken
// lazily at most once per call, settles whether the agent is still in the
// roster, so a busy manager never reads as a roster removal.
func resumeKickHeldFacts(status resumeKickStatusSource, gate func(string) (governor.ResumeRefusal, time.Duration)) spokealerts.ResumeKickHeldFacts {
	var roster map[string]*crux.Process
	lookup := func(name string) (*crux.Process, bool) {
		if st, err := status.GetStatusFast(name); err == nil && st != nil {
			return st, true
		}
		if roster == nil {
			roster = status.AllStatuses()
			if roster == nil {
				roster = map[string]*crux.Process{}
			}
		}
		st, ok := roster[name]
		return st, ok && st != nil
	}
	return spokealerts.ResumeKickHeldFacts{
		LastKick: func(name string) (time.Time, bool) {
			st, ok := lookup(name)
			if !ok || st.LastKick == nil {
				return time.Time{}, false
			}
			return *st.LastKick, true
		},
		Inactive: func(name string) bool {
			st, ok := lookup(name)
			if !ok {
				return true // no longer in the roster
			}
			return st.Paused || st.State == crux.StatePaused || !st.Config.Enabled
		},
		WorkedSince: func(name string, since time.Time) bool {
			st, ok := lookup(name)
			if !ok {
				return false
			}
			return st.KicksUndeliverable > 0 || st.LastTranscriptActivity.After(since)
		},
		Gate: gate,
	}
}

// kickSkipReason returns a non-empty reason when the governor must never kick
// name on cadence, or "" when it is kickable. Single source of truth for the
// gate so the filter and the audit log cannot drift apart.
func kickSkipReason(
	name string,
	agents map[string]config.AgentConfig,
	onDemandSet map[string]bool,
	isPaused func(string) bool,
	pauseTrigger func(string) string,
) string {
	name, _ = config.SplitCadenceTargetKey(name)
	if ac, ok := agents[name]; ok && ac.OnDemand {
		return "on-demand"
	}
	if onDemandSet[name] {
		return "on-demand-in-pack"
	}
	if isPaused(name) {
		var trigger string
		if pauseTrigger != nil {
			trigger = pauseTrigger(name)
		}
		return pausedSkipReason(trigger)
	}
	return ""
}

// pausedSkipReason names who paused an agent in the eval-cycle log. A pause
// from the thrash breaker, login detector, rotation, etc. used to be reported
// as "operator-paused" (#12015), sending operators looking for a human who
// never touched the agent.
func pausedSkipReason(trigger string) string {
	switch trigger = strings.TrimSpace(trigger); trigger {
	case "", "dashboard-api":
		return "operator-paused"
	default:
		return "paused by " + trigger
	}
}

// partitionKickableAgents splits the due list into the agents that will
// actually be kicked and the ones being skipped, each annotated with why.
// The skipped half exists purely so the eval-cycle log can report it: a
// paused agent was previously reported in "agents_due" every cycle and then
// dropped with no log line at all, which reads as a governor that is kicking
// agents that are in fact idle.
func partitionKickableAgents(
	agentsDue []string,
	agents map[string]config.AgentConfig,
	onDemandSet map[string]bool,
	isPaused func(string) bool,
	pauseTrigger func(string) string,
) (kickable []string, skipped []string) {
	for _, name := range agentsDue {
		if reason := kickSkipReason(name, agents, onDemandSet, isPaused, pauseTrigger); reason != "" {
			skipped = append(skipped, name+" ("+reason+")")
			continue
		}
		kickable = append(kickable, name)
	}
	return kickable, skipped
}

// filterKickableAgents drops agents the governor must never kick on cadence:
// on-demand agents flagged in config OR in any ACMM pack level (#808, #815 —
// the pack scan is level-independent because the level may not be settled
// when the loop first runs), and operator-paused agents, which must consume
// nothing (#2573) — filtering here keeps them out of BuildKickMessages and the
// audit log instead of producing a spurious SendKick error every cycle.
// A nil result for "nothing due" is the historical contract.
func filterKickableAgents(
	agentsDue []string,
	agents map[string]config.AgentConfig,
	onDemandSet map[string]bool,
	isPaused func(string) bool,
) []string {
	kickable, _ := partitionKickableAgents(agentsDue, agents, onDemandSet, isPaused, nil)
	return kickable
}

// providerBudgetKickGate is the outcome of gateKickMessagesForProviderBudget.
type providerBudgetKickGate struct {
	Kept     []scheduler.KickMessage // kicks that go out this cycle
	Withheld []string                // agents whose kicks were dropped, in message order
	// ReleaseProbe: exactly one kick was let through to probe the provider
	// window; the caller must re-arm suppression (providerBudgetProbe.markReleased).
	ReleaseProbe bool
}

// gateKickMessagesForProviderBudget applies the PROVIDER SPEND REBUFF (#4294)
// to the fully assembled kick list (governor-due + CEL union + review swarm).
// Fresh latch (suppress): drop EVERY kick — the limit is on the key, no agent
// can succeed. Stale latch (latched, !suppress): release exactly ONE probe;
// its inference call is the only thing that can clear or re-freshen the
// latch. Not latched: pass through. An empty list never releases a probe, so
// the probe stamp cannot advance without a real kick going out.
func gateKickMessagesForProviderBudget(messages []scheduler.KickMessage, suppress, latched bool) providerBudgetKickGate {
	if suppress && len(messages) > 0 {
		withheld := make([]string, 0, len(messages))
		for _, msg := range messages {
			withheld = append(withheld, msg.Agent)
		}
		return providerBudgetKickGate{Kept: nil, Withheld: withheld}
	}
	if latched && len(messages) > 0 {
		gate := providerBudgetKickGate{Kept: messages, ReleaseProbe: true}
		if len(messages) > 1 {
			dropped := make([]string, 0, len(messages)-1)
			for _, msg := range messages[1:] {
				dropped = append(dropped, msg.Agent)
			}
			gate.Withheld = dropped
			gate.Kept = messages[:1]
		}
		return gate
	}
	return providerBudgetKickGate{Kept: messages}
}

func pendingKickAgentsFromMessages(messages []scheduler.KickMessage) []string {
	seen := make(map[string]bool, len(messages))
	agents := make([]string, 0, len(messages))
	for _, msg := range messages {
		if msg.Agent == "" || seen[msg.Agent] {
			continue
		}
		seen[msg.Agent] = true
		agents = append(agents, msg.Agent)
	}
	return agents
}

// doubleSLAMinutes is the age past which an issue is a "2x SLA breach".
const doubleSLAMinutes = 60

// maxSLANotificationsPerCycle caps pages per eval cycle (915bb96a: ten overdue
// issues on a 5-minute eval was 120 pages an hour). Per CYCLE, not deduped —
// the same issues page again next cycle until someone acts.
const maxSLANotificationsPerCycle = 3

// selectSLABreachNotifications returns the first maxSLANotificationsPerCycle
// issues older than doubleSLAMinutes, in enumeration order; capped reports
// that a further qualifying issue was skipped.
func selectSLABreachNotifications(items []github.Issue) (selected []github.Issue, capped bool) {
	for _, issue := range items {
		if issue.AgeMinutes > doubleSLAMinutes {
			if len(selected) >= maxSLANotificationsPerCycle {
				return selected, true
			}
			selected = append(selected, issue)
		}
	}
	return selected, false
}

// advisoryPostFailure classifies a failed App-authenticated digest post. The
// ORDER is the invariant: (1) a 403 "Resource not accessible by integration"
// is write-forbidden — App installed, write refused, attribute honestly via
// classifyGitHubAppWriteForbidden (#2353); (2) any rate-limit text is skipped
// and never touches the banner — a rate-limited 403 is not "App not
// installed" (#1699); (3) everything else (401, 404, 5xx, network) goes to
// classifyGitHubAppFailure, the same verdict as boot and Re-check (106a95fc,
// #2301).
type advisoryPostFailure int

const (
	advisoryPostWriteForbidden advisoryPostFailure = iota
	advisoryPostRateLimited
	advisoryPostRepoArchived
	advisoryPostAuthProbe
)

// githubWriteForbiddenText is GitHub's body when an installation token holds
// the permission but the repo is not in the installation's selected repos.
const githubWriteForbiddenText = "Resource not accessible by integration"

// githubRepoArchivedText is GitHub's 403 body for writes to an archived repo,
// a permanent condition that retrying cannot fix.
const githubRepoArchivedText = "Repository was archived"

func classifyAdvisoryPostError(err error) advisoryPostFailure {
	if err == nil {
		return advisoryPostAuthProbe
	}
	text := err.Error()
	if strings.Contains(text, "403") && strings.Contains(text, githubWriteForbiddenText) {
		return advisoryPostWriteForbidden
	}
	if strings.Contains(text, "403") && strings.Contains(text, githubRepoArchivedText) {
		return advisoryPostRepoArchived
	}
	// A transport pacing refusal — the rate-limit caution window shedding the
	// call (ErrPacingShed), the critical reserve refusing it
	// (ErrAPIBudgetReserve matches ErrPacingShed) or the discretionary-read
	// budget standing down (ErrAPIBudgetCritical) — is the same verdict as a
	// GitHub rate limit: the hive is short of budget, not broken (#26304).
	// Neither the text of a reserve refusal nor a shed carries "rate limit",
	// so without this check both fell through to the auth probe, which fired
	// extra classification round-trips while the budget was already spent.
	if isGitHubRateLimitText(err) ||
		errors.Is(err, github.ErrPacingShed) ||
		errors.Is(err, github.ErrAPIBudgetReserve) ||
		errors.Is(err, github.ErrAPIBudgetCritical) {
		return advisoryPostRateLimited
	}
	return advisoryPostAuthProbe
}

// providerBudgetAlert is what the eval cycle should do about the provider
// spend latch this cycle (#4294). Extracted from runEvalCycle so the wording
// and the dedup decisions are testable without a dashboard server, an agent
// manager or the package-level latch (#7232).
//
// The operator only ever learns about a clipped provider through this banner,
// so the exact text is load-bearing: it has to say whether kicks are suspended
// or probing, and it has to distinguish "one refused call" from "refused all
// day" — which is the field failure #4294 was filed for.
type providerBudgetAlert struct {
	// Message is the banner to raise; empty means raise nothing.
	Message string
	// Clear means remove any existing banner.
	Clear bool
	// Cause replaces the caller's providerBudgetCause when non-empty. The
	// latched banner text is reused downstream as the cause string.
	Cause string
}

// decideProviderBudgetAlert chooses the provider-spend banner for this cycle.
//
// quotaReason is a func, not a string, on purpose: the original code only
// consulted the agent manager on the NOT-latched branch, and collecting agent
// statuses every cycle while the provider is clipped would be work the old
// code never did. Passing a thunk keeps that laziness exactly.
//
// quotaProbeInterval is how often an agent held for exhausted provider quota
// is probed (#18112); the quota banner names it so the operator knows the
// hive is holding those kicks and when it will retry them.
func decideProviderBudgetAlert(latched, suppress bool, cause string, since time.Time, rebuffs int, quotaProbeInterval time.Duration, quotaReason func() string) providerBudgetAlert {
	if latched {
		state := "agent kicks suspended"
		if !suppress {
			state = "probing with a single agent kick to test whether the provider window has reset"
		}
		msg := fmt.Sprintf("provider spending limit reached — %s: %s", state, cause)
		if rebuffs > 1 {
			msg = fmt.Sprintf("provider spending limit reached (%d refused calls since %s) — %s: %s",
				rebuffs, since.Format(time.RFC1123), state, cause)
		}
		return providerBudgetAlert{Message: msg, Cause: msg}
	}
	if reason := quotaReason(); reason != "" {
		return providerBudgetAlert{Message: fmt.Sprintf("provider quota exhausted — %s; their kicks are held and retried every %s",
			reason, compactDuration(quotaProbeInterval))}
	}
	return providerBudgetAlert{Clear: true}
}

// kickDispatchDeps carries the effects the kick-dispatch loop performs, so the
// loop's DECISIONS can be exercised without a tmux session, a governor, a
// dashboard, or a live tracing exporter.
//
// The header comment above says effects stay at the call site. Dispatch is the
// one place that could not follow that rule: its decisions are not separable
// from its effects, because each decision is defined BY an effect it must or
// must not perform -- "withhold this kick" means SendKick is not called,
// "release the probe" means the stamp is written exactly once. A pure function
// returning a plan would not have pinned the thing that actually matters here,
// which is the ordering and the skip paths.
//
// Every field is required; dispatchAgentKicks does not nil-check them, because
// a silently-skipped effect is precisely the failure this seam exists to
// prevent. The production wiring in runEvalCycle supplies all of them.
type kickDispatchDeps struct {
	// backoffRemaining reports a per-agent provider-error backoff.
	backoffRemaining func(agent string) (time.Duration, string, string, bool)
	// kickID mints one id per attempted kick, stamped on both halves of the
	// kick so they can be joined (hivecommons/hive#28931): the governor's
	// agent.kick span, the runtime's agent.send_kick span, the audit log line
	// and the dashboard audit record. Nil mints nothing; tests that assert
	// effects rather than telemetry leave it unset and every id arrives "".
	kickID func() string
	// sendKick delivers the kick. A non-nil error means nothing was sent.
	// kickID is the id minted for this attempt; the sender threads it into
	// the delivery context so the runtime's agent.send_kick span carries it.
	sendKick func(agent, message, kickID string) error
	// startStoppedAgent starts an agent that is stopped but selected for a
	// governor kick. A non-nil error means the kick cannot be delivered.
	startStoppedAgent func(agent string) error
	// startKickSpan opens the agent.kick tracing span and returns its closer;
	// the closer takes the SendKick error (nil on success) so a failed kick is
	// recorded on the span before it ends. kickID is stamped on the span as
	// hive.kick.id, the join key with the delivery leg.
	startKickSpan func(agent, kickID string) func(err error)
	// onReviewDelivered records a delivered review kick and persists the
	// dispatch state. Split from onDelivered because the original code runs it
	// BEFORE the span closes and before the probe stamp, and this extraction
	// preserves effect ORDER exactly rather than merely preserving the set of
	// effects.
	onReviewDelivered func(msg scheduler.KickMessage)
	// onDelivered runs last, for the effects that must NOT happen when a kick
	// was withheld or failed: governor repo accounting, audit log, lifecycle
	// timeline, token snapshot. deliveredAt is when the lane finished typing
	// the kick, not when this callback runs: effects are applied in message
	// order, so a fast agent's callback can run minutes after its kick while
	// an earlier agent's lane waits out a prompt timeout. The governor needs
	// the real delivery time to tell whether the kicked turn has already
	// ended (hivecommons/hive continuous re-kick lost after a slow lane).
	// kickID is the attempt's id, for the dashboard audit record.
	onDelivered func(msg scheduler.KickMessage, kickID string, deliveredAt time.Time)
	// onFailed runs when a kick was selected but could not be delivered. The
	// continuous-mode scheduler uses this to exponential-backoff instead of
	// returning the same due agent on every eval while the CLI is stalled.
	onFailed func(msg scheduler.KickMessage, err error)
	// onDeferred optionally records kicks that wait for a busy agent's lane.
	// It runs in message order, like the delivered and failed effects.
	onDeferred func(msg scheduler.KickMessage)
	// markProbeReleased stamps the provider-budget probe. Called at most once
	// per dispatch, and only after a kick actually goes out.
	markProbeReleased func(at time.Time)
	// now supplies the probe stamp's timestamp.
	now func() time.Time
}

// kickDeliveryOutcome is what one delivery lane reports back for one message:
// which step failed (start or send), if any.
type kickDeliveryOutcome struct {
	deferred bool
	startErr error
	sendErr  error
	// deliveredAt is the lane's clock reading right after a successful send.
	deliveredAt time.Time
}

// dispatchAgentKicks sends this cycle's kick messages, applying the two skip
// rules and the single-probe rule.
//
// It returns the agents whose kicks were actually delivered, in message order,
// which is what lets a caller (and a test) distinguish "withheld" from "failed"
// from "sent" without reaching into the effects.
//
// Delivery is CONCURRENT ACROSS AGENTS and SERIAL WITHIN an agent. SendKick
// blocks until the agent's CLI shows its input prompt, up to
// inputPromptTimeout (120s) per kick, and a busy agent routinely takes most of
// that. Delivering strictly in sequence made the governor tick's wall time the
// SUM of those waits: measured live on hive's hive, 8-9 due kicks took 10-13
// minutes between "governor eval complete" and the first sweep, so a 120s
// eval interval produced one cycle every ~20 minutes and a webhook wake was
// no faster than the cadence. Kicks to different agents are independent
// (separate tmux panes; SendKick is already called concurrently by the
// dashboard and the request watchers), so each agent gets its own delivery
// lane and the tick waits only for the SLOWEST agent, not for all of them.
// Messages to the same agent keep their priority: a fix kick ordered ahead of
// the governor kick goes first. Once a kick lands or finds a live turn, the
// remaining messages in that lane are deferred until a later cycle.
//
// Only the slow legs — startStoppedAgent and sendKick — run on the lanes. The
// backoff check, the span, and every delivered/failed effect run on the
// calling goroutine, in message order, so the effect ORDER per message is
// unchanged and callers' effect closures need no locking.
//
// The rules, all of which are load-bearing and individually guarded:
//
//   - An agent inside a provider-error backoff is skipped entirely. No span is
//     opened for it, because a withheld kick is not an attempted kick.
//   - A kick whose send FAILS performs none of the delivered-effects. Recording
//     an audit entry or a timeline kick for a kick that never landed would make
//     the dashboard assert something that did not happen.
//   - The probe stamp is written at most ONCE, after the first kick that
//     actually goes out. Stamping on a withheld or failed kick would re-arm
//     suppression without having learned anything about the provider, which is
//     the entire point of releasing a probe.
func dispatchAgentKicks(msgs []scheduler.KickMessage, releaseProbe bool, deps kickDispatchDeps, logger *slog.Logger) []string {
	var delivered []string
	now := deps.now
	if now == nil {
		now = time.Now
	}
	// Decide, open spans and log in message order BEFORE any lane starts, so a
	// withheld agent never has a lane and the audit log reads in plan order.
	attempted := make([]bool, len(msgs))
	endSpans := make([]func(error), len(msgs))
	kickIDs := make([]string, len(msgs))
	for i, msg := range msgs {
		if remaining, class, line, ok := deps.backoffRemaining(msg.Agent); ok {
			logger.Warn("provider inference error: withholding agent kick during backoff",
				"agent", msg.Agent,
				"class", class,
				"retry_in", remaining.Round(time.Second),
				"error", line)
			continue
		}
		attempted[i] = true
		if deps.kickID != nil {
			kickIDs[i] = deps.kickID()
		}
		endSpans[i] = deps.startKickSpan(msg.Agent, kickIDs[i])
		// The kick id makes this line greppable against the agent.kick and
		// agent.send_kick spans for the same kick (hivecommons/hive#28931).
		auditAttrs := []any{"agent", msg.Agent, "trigger", "governor-eval"}
		if kickIDs[i] != "" {
			auditAttrs = append(auditAttrs, "kick_id", kickIDs[i])
		}
		logger.Info("audit: governor kicking agent", auditAttrs...)
	}

	// One lane per agent, each delivering that agent's messages in order and
	// closing the per-message result channel as it goes.
	results := make([]chan kickDeliveryOutcome, len(msgs))
	lanes := map[string][]int{}
	var laneOrder []string
	for i, msg := range msgs {
		if !attempted[i] {
			continue
		}
		results[i] = make(chan kickDeliveryOutcome, 1)
		if _, seen := lanes[msg.Agent]; !seen {
			laneOrder = append(laneOrder, msg.Agent)
		}
		lanes[msg.Agent] = append(lanes[msg.Agent], i)
	}
	for _, agentName := range laneOrder {
		go func(indexes []int) {
			deferLane := false
			for _, i := range indexes {
				msg := msgs[i]
				var out kickDeliveryOutcome
				if deferLane {
					results[i] <- kickDeliveryOutcome{deferred: true}
					continue
				}
				if out.startErr = deps.startStoppedAgent(msg.Agent); out.startErr == nil {
					if out.sendErr = deps.sendKick(msg.Agent, msg.Message, kickIDs[i]); out.sendErr == nil {
						out.deliveredAt = now()
					}
				}
				// Success or a busy bounce leaves this lane occupied.
				deferLane = out.startErr == nil && (out.sendErr == nil || errors.Is(out.sendErr, crux.ErrAgentBusy))
				results[i] <- out
			}
		}(lanes[agentName])
	}

	// Apply effects in message order. Waiting on message i's result never
	// blocks a later lane: every lane runs independently of this loop.
	for i, msg := range msgs {
		if !attempted[i] {
			continue
		}
		out := <-results[i]
		endSpan := endSpans[i]
		if out.deferred || errors.Is(out.sendErr, crux.ErrAgentBusy) {
			endSpan(nil)
			logger.Info("agent busy: deferring kick", "agent", msg.Agent)
			if deps.onDeferred != nil {
				deps.onDeferred(msg)
			}
			continue
		}
		if errors.Is(out.sendErr, errFixKickYielded) {
			// Logged with the holder where it was refused. Not a failure:
			// no backoff for the agent, no delivered effects.
			endSpan(nil)
			continue
		}
		if out.startErr != nil {
			endSpan(out.startErr)
			logger.Warn("failed to start stopped agent before kick", "agent", msg.Agent, "error", out.startErr)
			if deps.onFailed != nil {
				deps.onFailed(msg, out.startErr)
			}
			continue
		}
		if out.sendErr != nil {
			endSpan(out.sendErr)
			// Shared-pool contention is expected backpressure: the kick is
			// retried next cycle. Log below WARN so slogfeed does not file
			// a repeated runtime defect for a healthy busy pool (#18544).
			level := slog.LevelWarn
			if isSharedPoolBusyErr(out.sendErr) {
				level = slog.LevelInfo
			}
			logger.Log(context.Background(), level, "failed to send kick", "agent", msg.Agent, "error", out.sendErr)
			if deps.onFailed != nil {
				deps.onFailed(msg, out.sendErr)
			}
			continue
		}
		deps.onReviewDelivered(msg)
		endSpan(nil)
		if releaseProbe {
			deps.markProbeReleased(deps.now())
			releaseProbe = false
		}
		deps.onDelivered(msg, kickIDs[i], out.deliveredAt)
		delivered = append(delivered, msg.Agent)
	}
	return delivered
}

func stoppedAgentStartErrorIsBenign(err error) bool {
	if err == nil {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "already running") ||
		strings.Contains(msg, "launch already in progress") ||
		isSharedPoolBusyErr(err)
}

// isSharedPoolBusyErr reports the shared CLI session pool refusing a slot.
// crux/agent does not export its busy sentinel, so match the message.
func isSharedPoolBusyErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "shared session pool is busy")
}

// advisoryIngestDeps are the side effects of recording an ioscan canary leak
// found in a newly ingested advisory finding. Decisions (whether a finding is
// scanned, whether a leak blocks it) live in gateAdvisoryFindings; the effects
// stay at the call site in runEvalCycle, same split as kickDispatchDeps.
type advisoryIngestDeps struct {
	// scanCanary runs the canary scan over one finding's report text. nil when
	// ioscan or its canaries are disabled: nothing is scanned, nothing blocked.
	scanCanary func(agent, reportText, source string) (ioscan.CanaryLeak, bool)
	// failClosed is cfg.Ioscan.FailClosed(): a leaking finding is withheld from
	// persistence instead of merely being recorded.
	failClosed bool
	// auditLog records the leak in the dashboard audit trail.
	auditLog func(actor, action, detail, agent string)
	// recordLeakBead persists the critical canary-leak bead for the agent.
	recordLeakBead func(leak ioscan.CanaryLeak)
}

// gateAdvisoryFindings is runEvalCycle's ioscan canary gate over one cycle's
// newly read advisory findings, extracted verbatim behind a seam (#7232).
//
// The rules, each previously unreachable without a live dashboard and bead
// stores:
//
//   - With canaries disabled (scanCanary == nil) every finding passes through
//     unscanned; the gate never blocks on configuration alone.
//   - A leak is ALWAYS recorded — audit entry plus critical bead — whether or
//     not it blocks. Fail-open still leaves evidence.
//   - Only failClosed turns a leak into a withheld finding. The scan text is
//     the finding's title, detail, file, type and severity joined by newlines,
//     so a canary smuggled into any of those fields is caught.
func gateAdvisoryFindings(findings []advisory.Finding, deps advisoryIngestDeps, logger *slog.Logger) []advisory.Finding {
	safeFindings := make([]advisory.Finding, 0, len(findings))
	for _, f := range findings {
		logger.Info("advisory finding ingested",
			"agent", f.Agent,
			"severity", f.Severity,
			"type", f.Type,
			"title", f.Title,
			"file", f.File,
			"line", f.Line,
		)
		blockFinding := false
		if deps.scanCanary != nil {
			reportText := strings.Join([]string{f.Title, f.Detail, f.File, f.Type, f.Severity}, "\n")
			if leak, ok := deps.scanCanary(f.Agent, reportText, "advisory-finding"); ok {
				detail := fmt.Sprintf("rule=%s, agent=%s, source=%s", ioscan.CanaryLeakRule, leak.Agent, leak.Source)
				deps.auditLog(leak.Agent, "ioscan_canary_leak", detail, leak.Agent)
				deps.recordLeakBead(leak)
				blockFinding = deps.failClosed
			}
		}
		if blockFinding {
			logger.Warn("ioscan fail-closed blocked advisory finding with canary leak", "agent", f.Agent)
			continue
		}
		safeFindings = append(safeFindings, f)
	}
	return safeFindings
}

// advisoryEnsureDeps injects the two process-pinned effects of the pinned
// advisory issue retry: the GitHub call that resolves the issue number, and
// the environment stamp that publishes it to everything reading
// HIVE_ADVISORY_ISSUE.
//
// Same shape as kickDispatchDeps and advisoryIngestDeps above: the decision
// stays here and testable, the effects are supplied by the caller. Both fields
// are required; a zero-value deps is a programming error, not a no-op, so
// ensurePinnedAdvisoryIssue does not silently skip on nil.
type advisoryEnsureDeps struct {
	// ensure resolves (creating if necessary) the pinned advisory issue for a
	// repo. A non-nil error means the number could not be resolved this cycle.
	ensure func(ctx context.Context, repo string) (int, error)
	// setenv publishes the resolved number as HIVE_ADVISORY_ISSUE.
	setenv func(key, value string) error
}

// ensurePinnedAdvisoryIssue re-resolves the pinned advisory issue while it is
// still unresolved, and reports the failure that blocked it (#4167, #7232).
//
// Why this retries at all: the startup ensure can fail for reasons that
// deliberately do NOT raise the App banner — a rate limit, a 5xx, a search-API
// blip. The original gate keyed the retry on that banner, so a hive that hit
// one of those kept an empty advisoryIssues map for the rest of the process
// lifetime: every later digest found no issue to post to, and the pinned
// comment froze at whatever it last said. Retrying here is cheap (one search
// per eval cycle while unresolved, nothing once resolved) and is the
// difference between a transient boot error and a permanently wedged digest.
//
// The returned error is this cycle's ensure failure, kept so the post-path
// error recorded later can name the CAUSE (e.g. Issues disabled on a fork,
// #4329) rather than only the symptom. A nil return means either that the
// issue is resolved or that there was nothing to do — callers must not treat
// nil as proof a retry happened.
//
// advisoryIssues is mutated in place on success, matching the caller's
// existing contract: the map is the cycle's live view of resolved issues and
// later stages in the same cycle read it.
func ensurePinnedAdvisoryIssue(
	ctx context.Context,
	advisoryIssues map[string]int,
	repo string,
	deps advisoryEnsureDeps,
	logger *slog.Logger,
) error {
	// No primary repo, or no GitHub to ask. The caller expresses "no client" by
	// passing a nil ensure, which keeps the nil-client check at the one place
	// that knows what a client is.
	if repo == "" || deps.ensure == nil {
		return nil
	}
	if !advisoryIssueUnresolved(advisoryIssues, repo) {
		return nil
	}

	num, err := deps.ensure(ctx, repo)
	if err != nil {
		if logger != nil {
			logger.Warn("advisory issue still unresolved — digest cannot be posted this cycle",
				"repo", repo, "error", err)
		}
		return err
	}

	advisoryIssues[repo] = num
	if deps.setenv != nil {
		// Setenv cannot fail on Unix for a valid key/value, but the error is
		// injected rather than discarded so a test can prove the stamp is
		// attempted and a future non-Unix path is not silently lossy.
		_ = deps.setenv("HIVE_ADVISORY_ISSUE", strconv.Itoa(num))
	}
	if logger != nil {
		logger.Info("advisory issue resolved on retry", "repo", repo, "number", num)
	}
	return nil
}

// startupLaunchNames returns the persistent agents in the order the boot
// stagger should launch them. Queue-draining, write-capable agents go first so
// a SURGE hive can start work before advisory/operator-paused panes consume
// stagger slots; paused agents are still visited so their restored state is
// surfaced, just last.
func startupLaunchNames(enabled map[string]config.AgentConfig, onDemandSet map[string]bool) []string {
	names := make([]string, 0, len(enabled))
	for name, ac := range enabled {
		if ac.OnDemand || onDemandSet[name] {
			continue
		}
		names = append(names, name)
	}
	priority := map[string]int{
		"scanner":       0,
		"ci-maintainer": 1,
		"quality":       2,
		"sec-check":     3,
	}
	sort.Slice(names, func(i, j int) bool {
		ai, aj := enabled[names[i]], enabled[names[j]]
		if ai.Paused != aj.Paused {
			return !ai.Paused
		}
		pi, okI := priority[names[i]]
		if !okI {
			pi = len(priority)
		}
		pj, okJ := priority[names[j]]
		if !okJ {
			pj = len(priority)
		}
		if pi != pj {
			return pi < pj
		}
		return names[i] < names[j]
	})
	return names
}

// isKickBackpressureErr reports expected transient capacity or active-turn
// backpressure (crux.ErrAgentBusy or a busy shared CLI session pool) where
// retrying on a later pass is normal and must stay below WARN so slogfeed
// does not self-report routine deferrals as runtime defects.
func isKickBackpressureErr(err error) bool {
	return errors.Is(err, crux.ErrAgentBusy) || isSharedPoolBusyErr(err)
}

// logSweepKickUndeliverable logs a failed sweep kick at INFO when the cause is
// expected active-turn or shared-pool backpressure, and WARN otherwise so only
// genuine delivery failures feed slogfeed.
func logSweepKickUndeliverable(ctx context.Context, logger *slog.Logger, msg, repo string, number int, agent string, err error) {
	if logger == nil {
		return
	}
	level := slog.LevelWarn
	if isKickBackpressureErr(err) {
		level = slog.LevelInfo
	}
	logger.Log(ctx, level, msg, "repo", repo, "pr", number, "agent", agent, "error", err)
}
