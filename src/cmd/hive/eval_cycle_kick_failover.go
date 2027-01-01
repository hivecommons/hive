package main

import (
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// Kick failover wiring (hivecommons/hive#29406): the governor cycle's own
// withhold and failure points hand a dead kick's work to the dashboard, which
// offers it to standby clankers of the lane's role
// (dashboard/contribute_kick_failover.go). The two triggers are the two ways
// a kick dies today:
//
//   - the per-agent provider quota hold drops it before dispatch (the
//     "provider quota exhausted: withholding agent kicks" log), and
//   - dispatch itself fails to deliver it (the native agent is down —
//     crash-looping, needs-login, stopped — or the send errored), reported
//     through kickDispatchDeps' onFailed.
//
// A delivered kick routes nothing: the offers are selected only from
// withheld messages and wired only into the failure effect, so a healthy
// native agent keeps its lane — parity, not preference.

// kickFailoverReasonQuota is the cause the quota-withhold offers carry: the
// same words the governor's own withhold log line uses, so an operator
// grepping one finds the other.
const kickFailoverReasonQuota = "provider quota exhausted: withholding agent kicks"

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
