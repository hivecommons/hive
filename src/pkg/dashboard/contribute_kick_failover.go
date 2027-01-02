package dashboard

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	standbypkg "github.com/hivecommons/hive/pkg/standby"
)

// Kick failover (hivecommons/hive#29406): the work behind a withheld or
// undeliverable kick is offered to standby clankers of the lane's role.
//
// #29295's failover and #29386's parity route a lane's ITEM-shaped work — the
// admission queue's rows — to standby clankers. A lane whose work is
// KICK-shaped (a rendered turn with a work list, like the scanner's cadence
// kick over the actionable band) has no queue rows to hand: when its kick is
// withheld by provider-error backoff, key-level provider-budget suppression
// or the per-agent provider quota hold, or its delivery to a down native
// agent fails, the work died with the kick while clankers of the role
// sat connected and idle (the 2027-01-01 scanner stall: 8 restarts in 24h,
// "provider quota exhausted: withholding agent kicks" withheld:["scanner"],
// and "no dispatchable standby item in lane \"scanner\"" every cycle while 30
// scanner-role clankers idled).
//
// This is the smallest closing of that gap. The kick's own issue refs ARE the
// work list, and the admission queue already carries those issues as
// contributor-workable rows, so the offer matches the refs against the queue
// and dispatches the first honestly dispatchable one through the SAME tail
// DispatchStandby uses (dispatchStandbyItem): mode ceiling, repo visibility,
// item tiers, qualification, floors, caps, suspension, one-issue-one-worker
// and hold-gated completion. One item per offer, like the standby
// auto-dispatch's own pacing — the next cycle offers the next one. A lane
// that did not opt in keeps today's behavior, the kick dying with the
// withhold.

// errKickFailoverNotConfigured is the quiet refusal: a lane without the
// switch keeps today's behavior, exactly as AutoDispatchStandby silently
// skips a lane whose standby block did not opt in. Matched with errors.Is at
// the logging boundary so a hive that never opted in sees no per-cycle noise.
var errKickFailoverNotConfigured = errors.New("kick failover is not configured for this lane")

// OfferWithheldKickWork is the governor cycle's entry point: the work behind
// one withheld or undeliverable kick, offered to standby clankers of the
// lane's role. agent is the kick's target (the lane's own name), refs its
// issue refs, and reason names why the kick itself did not reach the native
// agent — it rides along to the logs so an operator can tell a quota
// withhold from a delivery failure. A lane without the switch is silent;
// every other refusal is logged so "no work behind the kick" is
// distinguishable from "no clanker of the role" from a dispatch that
// happened.
func (s *Server) OfferWithheldKickWork(agent string, refs []string, reason string) {
	if s == nil || s.contributeHub == nil {
		return
	}
	if s.deps != nil && kickFailoverUsesDirectRoleWork(s.deps.Config, agent) {
		// Reviewer, CI-maintainer and adjudicator work is PR-shaped and already
		// has a direct role-work lane. It is not an issue admission-queue row;
		// releaseWithheldNativeWork made the withheld native item available to
		// that lane before this offer (hivecommons/hive#29504). A cadence lane
		// holds no pending row and no adjudication hold, so nothing was
		// released there: its due turns are simply served by the lane, and
		// the log says "routed" rather than claim a release that did not
		// happen.
		if s.logger != nil {
			kind := resolveClankerLane(s.deps.Config, strings.ToLower(strings.TrimSpace(agent))).Kind
			msg := "[contribute-ws] withheld native kick released to clanker role-work lane"
			if kind == clankerLaneCadence {
				msg = "[contribute-ws] withheld native kick routed to clanker cadence lane"
			}
			s.logger.Info(msg, "lane", strings.TrimSpace(agent), "lane_kind", string(kind), "cause", reason)
		}
		return
	}
	_, err := s.contributeHub.OfferWithheldKick(agent, refs, reason)
	if err == nil {
		return
	}
	if errors.Is(err, errKickFailoverNotConfigured) {
		return
	}
	if s.logger != nil {
		s.logger.Info("[contribute-ws] kick failover skipped",
			"lane", strings.TrimSpace(agent), "reason", err.Error(), "cause", reason)
	}
}

// KickFailoverLaneEnabled is the ONE derivation of kick-failover lane
// eligibility: whether the lane behind agent — a kick's target — opted in
// through standby.enabled plus standby.kick_failover. The governor's release
// path (cmd/hive/eval_cycle_kick_failover.go) and this package's offer
// routing both resolve it through here, so the layer that releases native
// work and the layer that classifies where it goes cannot disagree about the
// same kick. The name is canonicalized once, the way the dashboard names
// lanes and the way replicas collapse to their base agent: trimmed and
// lower-cased, then mapped through BaseAgentName so a materialized replica
// (reviewer-2) reads the standby block of the agent it inherits from.
func KickFailoverLaneEnabled(cfg *config.Config, agent string) bool {
	if cfg == nil {
		return false
	}
	lane := cfg.BaseAgentName(strings.ToLower(strings.TrimSpace(agent)))
	agentCfg, ok := cfg.Agents[lane]
	if !ok || agentCfg.Standby == nil || !agentCfg.Standby.IsStandbyEnabled() || !agentCfg.Standby.StandbyKickFailover() {
		return false
	}
	return true
}

// kickFailoverUsesDirectRoleWork reports a kick-failover-enabled lane whose
// work is served by the role-work protocol rather than issue admission rows.
// Those workers claim and deliver through their existing reviewer, CI,
// adjudication or cadence lane; sending them through dispatchStandbyItem would
// both select the wrong work and package a PR as though it were an issue.
func kickFailoverUsesDirectRoleWork(cfg *config.Config, agent string) bool {
	if !KickFailoverLaneEnabled(cfg, agent) {
		return false
	}
	switch resolveClankerLane(cfg, strings.ToLower(strings.TrimSpace(agent))).Kind {
	case clankerLaneReviewQueue, clankerLaneCIQueue, clankerLaneAdjudication, clankerLaneCadence:
		return true
	default:
		return false
	}
}

// OfferWithheldKick offers one withheld or undeliverable governor kick's work
// to a qualified standby contributor of the lane's role. Unlike
// DispatchStandby it needs no paused or degraded lane: the trigger is the
// kick's own death (withheld by a provider gate, or failed delivery to a down
// native agent), which the governor cycle observed and passes in. Every
// guard a paused lane's queue row passes still applies, because the dispatch
// tail is the same one.
func (h *ContributeWSHub) OfferWithheldKick(lane string, refs []string, reason string) (*WSMessage, error) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return nil, fmt.Errorf("kick failover unavailable")
	}
	cfg := h.server.deps.Config
	lane = strings.ToLower(strings.TrimSpace(lane))
	if lane == "" {
		return nil, fmt.Errorf("kick failover requires a lane")
	}
	agentCfg, ok := cfg.Agents[lane]
	if !ok {
		return nil, fmt.Errorf("%s", standbypkg.ReasonLaneUnknown)
	}
	if agentCfg.Standby == nil || !agentCfg.Standby.IsStandbyEnabled() {
		return nil, fmt.Errorf("%s", standbypkg.ReasonStandbyDisabled)
	}
	if !agentCfg.Standby.StandbyKickFailover() {
		return nil, errKickFailoverNotConfigured
	}
	item, err := h.kickFailoverItem(lane, refs)
	if err != nil {
		return nil, err
	}
	msg, err := h.dispatchStandbyItem(cfg, lane, item)
	if err != nil {
		return nil, err
	}
	if h.logger != nil {
		h.logger.Info("[contribute-ws] kick failover: withheld kick work offered to standby clanker",
			"lane", lane, "task", msg.TaskID, "repo", item.Repo, "number", item.Number, "cause", reason)
	}
	return msg, nil
}

// kickFailoverItem resolves the first admission-queue row behind the kick's
// refs. The queue is the ONE admission ladder's own output, so an issue
// another worker holds, an operator-held row, or a candidate the ladder
// withheld is never offered — the same honesty a paused lane's standby
// dispatch gets. The row must also belong to lane, because a kick may list
// refs spanning several lanes. refs are the scheduler's worksource identity
// keys ("owner/repo#42"), the same spelling ReadyQueueItem.identityKey
// returns.
func (h *ContributeWSHub) kickFailoverItem(lane string, refs []string) (ReadyQueueItem, error) {
	wanted := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref != "" {
			wanted[ref] = true
		}
	}
	if len(wanted) == 0 {
		return ReadyQueueItem{}, fmt.Errorf("kick carried no issue refs")
	}
	snap := h.admissionQueueSnapshot(readyQueueDefaultLimit, withheldNone)
	for _, it := range snap.queue {
		if it.Held {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(it.Lane), lane) {
			continue
		}
		if wanted[it.identityKey()] {
			return it, nil
		}
	}
	return ReadyQueueItem{}, fmt.Errorf("no dispatchable standby item behind the withheld kick")
}
