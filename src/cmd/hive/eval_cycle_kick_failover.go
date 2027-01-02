package main

import (
	"log/slog"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// Kick failover wiring (hivecommons/hive#29406, hivecommons/hive#29504): the
// governor cycle's own withhold and failure points hand a dead kick's work to
// the dashboard, which offers it to standby clankers of the lane's role
// (dashboard/contribute_kick_failover.go). The triggers are every provider
// gate that drops a kick before dispatch, plus a delivery failure:
//
//   - the agent's provider-error backoff,
//   - the key-level provider spending-limit suppression (except its one probe),
//   - the per-agent provider quota hold (except its probes), and
//   - dispatch itself failing to reach the native agent.
//
// A delivered kick routes nothing: the offers are selected only from
// withheld messages and wired only into the failure effect, so a healthy
// native agent keeps its lane — parity, not preference.

// The failover causes use the same words as the governor's own withhold log
// lines, so an operator grepping one finds the other.
const (
	kickFailoverReasonProviderBackoff = "provider inference error: withholding agent kick during backoff"
	kickFailoverReasonProviderBudget  = "provider spending limit: withholding agent kicks"
	kickFailoverReasonQuota           = "provider quota exhausted: withholding agent kicks"
)

// gateProviderBudgetKickFailover applies the existing key-level suppression
// and returns exactly the messages its withheld tail must offer. In
// particular, the one native probe stays in Kept and is never failed over.
func gateProviderBudgetKickFailover(messages []scheduler.KickMessage, suppress, latched bool) (providerBudgetKickGate, []scheduler.KickMessage) {
	gate := gateKickMessagesForProviderBudget(messages, suppress, latched)
	return gate, kickFailoverQuotaOffers(messages, gate.Kept, gate.Withheld)
}

// kickFailoverQuotaOffers selects the kick messages the per-agent quota hold
// dropped this cycle: exactly the work a failing native agent must not
// withhold from clankers of its role. msgs are the pre-gate messages, kept
// are the messages the gate will deliver, and withheld names the agents whose
// messages were dropped (an agent appears once per dropped message). For a
// probing held agent, skip that agent's first kept message before selecting
// its withheld tail; an agent name alone cannot distinguish its probe from
// the later messages the hold dropped.
func kickFailoverQuotaOffers(msgs, kept []scheduler.KickMessage, withheld []string) []scheduler.KickMessage {
	if len(withheld) == 0 || len(msgs) == 0 {
		return nil
	}
	held := make(map[string]bool, len(withheld))
	for _, agent := range withheld {
		held[agent] = true
	}
	keptByAgent := make(map[string]int, len(kept))
	for _, msg := range kept {
		keptByAgent[msg.Agent]++
	}
	var out []scheduler.KickMessage
	for _, msg := range msgs {
		if !held[msg.Agent] {
			continue
		}
		if keptByAgent[msg.Agent] > 0 {
			keptByAgent[msg.Agent]--
			continue
		}
		out = append(out, msg)
	}
	return out
}

// releaseWithheldNativeWork publishes the dispatch-state release for review
// and CI-fix kicks before the native dispatch pass, and releases adjudication
// holds for lanes that opted into kick failover. Their direct role-work lanes
// can then take exactly the work the provider gates stopped; review rows for
// native kicks still awaiting delivery remain pending and unconfirmed.
func releaseWithheldNativeWork(cfg *config.Config, plan review.DispatchPlan, msgs []scheduler.KickMessage, byMessage map[string]review.DispatchKick, logger *slog.Logger) review.DispatchPlan {
	if len(msgs) == 0 {
		return plan
	}
	withheld := make([]review.DispatchKick, 0, len(msgs))
	for _, msg := range msgs {
		if kick, ok := byMessage[reviewKickKey(msg)]; ok {
			withheld = append(withheld, kick)
		}
		if cfg == nil {
			continue
		}
		agent := cfg.Agents[cfg.BaseAgentName(msg.Agent)]
		if agent.Standby != nil && agent.Standby.IsStandbyEnabled() && agent.Standby.StandbyKickFailover() {
			scheduler.ReleaseReviewerLaneKick(msg)
		}
	}
	if len(withheld) == 0 {
		return plan
	}
	plan.State = review.ReleaseUndelivered(plan.State, withheld)
	writeReviewDispatchState(plan, func([]review.DispatchKick) review.DispatchState {
		return plan.State
	}, logger)
	return plan
}

// offerKickFailoverWork hands one batch of dead kicks' work to the
// dashboard's kick-failover offer. dashSrv may be nil (an embedded hive with
// no dashboard); the hub's own gates decide the rest, including the
// per-lane switch, and its logs name every refusal that is not a lane
// simply not having opted in.
func offerKickFailoverWork(dashSrv *dashboard.Server, msgs []scheduler.KickMessage, reason string) {
	if dashSrv == nil || len(msgs) == 0 {
		return
	}
	for _, msg := range msgs {
		dashSrv.OfferWithheldKickWork(msg.Agent, msg.IssueRefs, reason)
	}
}

// releaseAndOfferWithheldKicks is the governor cycle's single failover tail
// for every provider gate: releaseWithheldNativeWork first, so the direct
// role-work lanes can take exactly the work the gates stopped, then one
// offerKickFailoverWork per gate with the log phrase naming its cause, so an
// operator grepping a withhold line finds the failover. Called after the
// status publish, so the admission queue the offers match the kick's refs
// against is this cycle's enumeration — the same freshness the standby
// auto-dispatch just served. A lane without the switch is silent; the hub's
// own log names every other refusal. A released provider-budget probe is in
// none of the batches: it still belongs to the native lane.
func releaseAndOfferWithheldKicks(cfg *config.Config, plan review.DispatchPlan, dashSrv *dashboard.Server, byMessage map[string]review.DispatchKick, logger *slog.Logger, backoff, budget, quota []scheduler.KickMessage) review.DispatchPlan {
	withheld := make([]scheduler.KickMessage, 0, len(backoff)+len(budget)+len(quota))
	withheld = append(withheld, backoff...)
	withheld = append(withheld, budget...)
	withheld = append(withheld, quota...)
	plan = releaseWithheldNativeWork(cfg, plan, withheld, byMessage, logger)
	offerKickFailoverWork(dashSrv, backoff, kickFailoverReasonProviderBackoff)
	offerKickFailoverWork(dashSrv, budget, kickFailoverReasonProviderBudget)
	offerKickFailoverWork(dashSrv, quota, kickFailoverReasonQuota)
	return plan
}
