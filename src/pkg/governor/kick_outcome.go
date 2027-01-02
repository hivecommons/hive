package governor

// Kick outcomes (#7421).
//
// RecordKick fires when a kick is DISPATCHED. It is the right moment to stamp
// LastKick — the cadence must not re-kick an agent mid-turn — but it says
// nothing about what the turn produced. The agent manager classifies how each
// kicked turn ended once the CLI is back at its prompt (crux/agent/kick_outcome.go)
// and hands the verdict here. This file is what the governor DOES with it:
//
//   - a clarifying question ("What should I focus on?") is a defect: the kick
//     told the agent what to do and it asked anyway. The agent is re-kicked
//     after a short delay instead of sitting out the full cadence interval,
//     at most once per questionRekickCooldown so a model that answers every
//     kick with a question cannot turn the cadence into a token-burning loop;
//   - a policy stand-down is a legitimate refusal: recorded as blocked, with
//     its reason, for the dashboard — never re-kicked early (the cause is a
//     policy condition a re-kick would just hit again);
//   - an explicit nothing-produced report is recorded as such;
//   - "ended" means only that no no-op signature was recognised.
//
// Every verdict is also stamped onto the matching kick-history record, so the
// persisted history distinguishes a kick that produced work from one that did
// not, instead of counting both as a kick.

import "time"

// Outcome kinds. These mirror crux's KickOutcome* strings (crux/kick.go) byte for byte;
// the packages share no import edge, so the strings are the contract.
const (
	KickOutcomeQuestion  = "question"
	KickOutcomeStandDown = "stand-down"
	KickOutcomeNoOp      = "no-op"
	KickOutcomeEnded     = "ended"
	// KickOutcomePresumedEnded is governor-internal: continuous mode waited
	// past the agent's turn ceiling for a turn-end signal that never came and
	// presumed the turn over so the next kick could be re-armed.
	KickOutcomePresumedEnded = "presumed-ended"
)

// questionRekickDelay is how long after a question-ended turn the agent is
// re-kicked. Short, so the defect costs minutes rather than a cadence
// interval; non-zero, so an operator watching the pane has a moment to see
// what happened and intervene.
const questionRekickDelay = 5 * time.Minute

// questionRekickCooldown bounds the re-kick to once per window per agent. A
// second question inside the window is recorded but NOT re-kicked: the
// cadence resumes its normal interval.
const questionRekickCooldown = time.Hour

// KickOutcomeRecord is the latest classified turn ending for an agent.
type KickOutcomeRecord struct {
	Agent  string    `json:"agent"`
	Kind   string    `json:"kind"`
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at"`
	KickAt time.Time `json:"kickAt"`
	// Rekicked is set once this outcome has earned its early re-kick (or
	// inherited an earlier one inside the cooldown), so it never earns two.
	Rekicked bool `json:"rekicked,omitempty"`
}

// Blocked reports whether the outcome is a legitimate refusal the dashboard
// should show as blocked rather than as a completed kick.
func (r KickOutcomeRecord) Blocked() bool {
	return r.Kind == KickOutcomeStandDown
}

// RecordKickOutcome records how an agent's kicked turn ended. kickAt is the
// manager's delivery time for that kick; at is when the turn was seen to end.
func (g *Governor) RecordKickOutcome(agentName, kind, reason string, kickAt, at time.Time) {
	if agentName == "" || kind == "" {
		return
	}
	g.mu.Lock()

	prevRec, hadPrevRec := g.kickOutcomes[agentName]
	rec := KickOutcomeRecord{Agent: agentName, Kind: kind, Reason: reason, At: at, KickAt: kickAt}
	if prev, ok := g.kickOutcomes[agentName]; ok && kind == KickOutcomeQuestion &&
		prev.Kind == KickOutcomeQuestion && prev.Rekicked && at.Sub(prev.At) < questionRekickCooldown {
		// The re-kick already happened and the agent asked again: one early
		// retry per window, then back to the cadence.
		rec.Rekicked = true
	}
	g.kickOutcomes[agentName] = rec
	g.scheduleContinuousLocked(agentName, at)

	// Stamp the most recent kick-history record for this agent so the history
	// stops counting a fruitless kick as a kick.
	for i := len(g.kickHistory) - 1; i >= 0; i-- {
		if g.kickHistory[i].Agent != agentName || g.kickHistory[i].Timestamp.After(at) {
			continue
		}

		g.kickHistory[i].Outcome = kind
		g.kickHistory[i].OutcomeReason = reason
		break
	}

	// #22337: compare this outcome with the agent's recent ones. A repeated
	// report of the same turn end is not a second kick and must not count
	// twice. An escalation is reported after the lock is released, because
	// the observer parks an item over the network.
	alreadyReported := hadPrevRec && prevRec.Kind == kind && prevRec.KickAt.Equal(kickAt)
	escalation, escalated := NoProgressEscalation{}, false
	if !alreadyReported {
		escalation, escalated = g.observeNoProgressLocked(agentName, kind, kickAt, at)
	}
	observer := g.noProgressObserver
	g.mu.Unlock()

	if escalated {
		if g.logger != nil {
			g.logger.Warn("kick no-progress ledger: the same kick outcome repeated; parking the agent's item",
				"agent", agentName, "outcome", kind, "count", escalation.Count,
				"prompt_hash", shortHash(escalation.PromptHash), "head", shortHead(escalation.HeadSHA),
				"refs", escalation.Refs)
		}
		if observer != nil {
			observer(escalation)
		}
	}

	if g.logger == nil {
		return
	}
	attrs := []any{"agent", agentName, "outcome", kind, "reason", reason, "rekick_eligible", kind == KickOutcomeQuestion && !rec.Rekicked}
	switch kind {
	case KickOutcomeQuestion:
		g.logger.Warn("kick produced no work: the agent ended its turn asking the operator what to do", attrs...)
	case KickOutcomeStandDown:
		g.logger.Warn("kick produced no work: the agent stood down on policy (recorded as blocked)", attrs...)
	case KickOutcomeNoOp:
		g.logger.Warn("kick produced no work: the agent reported nothing opened", attrs...)
	default:
		g.logger.Debug("kick turn ended", attrs...)
	}
}

// presumeStaleTurnEndedLocked closes the continuous-mode liveness hole where
// a missed turn-end signal left the agent idle forever: the kick zeroes
// NextKick, the only re-arm path is RecordKickOutcome, and every other
// recovery (kick-failure backoff, busy-no-activity restart) is keyed off kick
// ATTEMPTS, which never happen while NextKick is unset. When the most recent
// kick on cadenceKey has had no outcome for at least the agent's continuous
// turn ceiling, a synthetic presumed-ended outcome is recorded so the normal
// idle check passes. It returns true when it did so. Re-arming only schedules
// a kick attempt; delivery still refuses to type into a Working pane, so a
// genuinely long turn is never interrupted. Caller holds g.mu.
func (g *Governor) presumeStaleTurnEndedLocked(agentName, cadenceKey string, now time.Time) bool {
	ac, ok := g.agents[agentName]
	if !ok {
		return false
	}
	ceiling := ac.EffectiveContinuousTurnCeiling()
	if ceiling <= 0 {
		return false
	}
	lastKick := g.state.LastKick[cadenceKey]
	if lastKick.IsZero() || now.Sub(lastKick) < ceiling {
		return false
	}
	if rec, ok := g.kickOutcomes[agentName]; ok && !rec.At.Before(lastKick) {
		return false
	}
	g.kickOutcomes[agentName] = KickOutcomeRecord{
		Agent:  agentName,
		Kind:   KickOutcomePresumedEnded,
		Reason: "no turn-end signal within continuous_turn_ceiling " + ceiling.String(),
		At:     now,
		KickAt: lastKick,
	}
	if g.state.Continuous == nil {
		g.state.Continuous = make(map[string]ContinuousState)
	}
	st := g.state.Continuous[agentName]
	st.PresumedTurnEnds++
	g.state.Continuous[agentName] = st
	if g.logger != nil {
		g.logger.Warn("continuous turn never reported an end; presuming it over and re-arming",
			"agent", agentName, "cadence_key", cadenceKey,
			"kick_at", lastKick.UTC().Format(time.RFC3339),
			"since_kick", now.Sub(lastKick).Round(time.Second).String(),
			"ceiling", ceiling.String())
	}
	return true
}

func (g *Governor) scheduleContinuousLocked(agentName string, endedAt time.Time) {
	ac, ok := g.agents[agentName]
	if !ok || !g.agentContinuousInCurrentModeLocked(agentName) {
		return
	}
	if endedAt.IsZero() {
		endedAt = g.now()
	}
	cadenceKey, _, blocker := g.continuousBlockerLocked(agentName)
	if blocker != "" {
		if g.state.Continuous == nil {
			g.state.Continuous = make(map[string]ContinuousState)
		}
		st := g.state.Continuous[agentName]
		st.NextKick = time.Time{}
		st.Blocked = continuousBlockerStatus(blocker)
		g.state.Continuous[agentName] = st
		if g.logger != nil {
			g.logger.Info("continuous re-kick not scheduled", "agent", agentName, "reason", blocker)
		}
		return
	}
	if g.state.Continuous == nil {
		g.state.Continuous = make(map[string]ContinuousState)
	}
	cooldown := ac.EffectiveContinuousCooldown()
	st := g.state.Continuous[agentName]
	st.NextKick = endedAt.Add(cooldown)
	st.LastKickEnd = endedAt
	st.BackoffUntil = time.Time{}
	st.Backoff = 0
	st.Failures = 0
	st.LastError = ""
	st.Blocked = ""
	g.state.Continuous[agentName] = st
	if g.logger != nil {
		g.logger.Info("continuous re-kick scheduled", "agent", agentName, "cadence_key", cadenceKey, "cooldown", cooldown.String(), "next_kick", st.NextKick.UTC().Format(time.RFC3339))
	}
}

// RecordKickFailure backs off a continuous-mode agent whose scheduled kick
// could not be delivered (for example, the CLI did not reach its input prompt).
// Cadence-mode agents are intentionally unaffected.
func (g *Governor) RecordKickFailure(agentName string, err error, at time.Time) {
	if agentName == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	ac, ok := g.agents[agentName]
	if !ok || !g.agentContinuousInCurrentModeLocked(agentName) {
		return
	}
	if at.IsZero() {
		at = g.now()
	}
	if g.state.Continuous == nil {
		g.state.Continuous = make(map[string]ContinuousState)
	}
	st := g.state.Continuous[agentName]
	nextBackoff := ac.EffectiveContinuousCooldown()
	if st.Backoff > 0 {
		nextBackoff = st.Backoff * 2
	}
	if nextBackoff > continuousBackoffCap {
		nextBackoff = continuousBackoffCap
	}
	st.Failures++
	st.Backoff = nextBackoff
	st.BackoffUntil = at.Add(nextBackoff)
	st.NextKick = st.BackoffUntil
	if err != nil {
		st.LastError = err.Error()
	}
	st.Blocked = ""
	g.state.Continuous[agentName] = st
	if g.logger != nil {
		g.logger.Warn("continuous re-kick backed off after failed kick", "agent", agentName, "failures", st.Failures, "backoff", nextBackoff.String(), "next_kick", st.NextKick.UTC().Format(time.RFC3339), "error", st.LastError)
	}
}

// questionRekickDueLocked reports whether the agent's last kick ended on a
// clarifying question that has not yet been retried, and the retry delay has
// elapsed. It marks the outcome as re-kicked when it answers true, so the
// caller's selection of the agent IS the one retry. Callers must hold g.mu.
func (g *Governor) questionRekickDueLocked(agentName string, lastKick, now time.Time) bool {
	// #22337: a key the no-progress ledger parked is not retried early
	// (or at all) until its prompt or head changes.
	if g.noProgress != nil {
		if pending, ok := g.pendingKickKeys[agentName]; ok && g.noProgress.Parked(agentName, pending.key) {
			return false
		}
	}
	rec, ok := g.kickOutcomes[agentName]
	if !ok || rec.Kind != KickOutcomeQuestion || rec.Rekicked {
		return false
	}
	// The outcome must belong to the kick the cadence is waiting on: observed
	// after it was dispatched. An older verdict describes an older turn.
	if !lastKick.IsZero() && !rec.At.After(lastKick) {
		return false
	}
	if now.Sub(rec.At) < questionRekickDelay {
		return false
	}
	rec.Rekicked = true
	g.kickOutcomes[agentName] = rec
	if g.logger != nil {
		g.logger.Info("re-kicking agent early: its last kick ended on a clarifying question (#7421)",
			"agent", agentName, "reason", rec.Reason, "since_question", now.Sub(rec.At).Round(time.Second).String())
	}
	return true
}

// KickOutcomes returns the latest classified turn ending per agent.
func (g *Governor) KickOutcomes() map[string]KickOutcomeRecord {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make(map[string]KickOutcomeRecord, len(g.kickOutcomes))
	for k, v := range g.kickOutcomes {
		out[k] = v
	}
	return out
}

// KickTurnEnded reports whether the agent's turn from the kick delivered at
// deliveredAt is over. The delivery and the record stamp the same turn twice
// — the runtime stamps KickAt inside the send, the dispatch stamps
// deliveredAt just after it returns — so the match is the one the claims
// ledger uses for the same pair of stamps (pkg/claims kickTurn): the
// delivery belongs to the turn whose [kick, end] window contains it. A
// delivery the agent's latest record does not contain — no record at all, an
// earlier turn's, or a later turn not yet classified — may still be live,
// and the answer is false: the conservative side for anything that withholds
// work on the turn's say-so.
func (g *Governor) KickTurnEnded(agentName string, deliveredAt time.Time) bool {
	if agentName == "" || deliveredAt.IsZero() {
		return false
	}
	g.mu.RLock()
	rec, ok := g.kickOutcomes[agentName]
	g.mu.RUnlock()
	return ok && !deliveredAt.Before(rec.KickAt) && !deliveredAt.After(rec.At)
}

// seedKickOutcomesFromHistoryLocked rebuilds the per-agent latest outcome
// from restored kick history, so the dashboard still shows "blocked:
// stand-down" for a turn that ended just before a pod roll. The restored
// record carries the DISPATCH time as At (the observation time is not
// persisted), which is deliberately conservative: questionRekickDueLocked
// requires At to be after the kick, so a restored question never earns an
// early re-kick — the cadence decides. Callers must hold g.mu.
func (g *Governor) seedKickOutcomesFromHistoryLocked() {
	for _, rec := range g.kickHistory {
		if rec.Outcome == "" {
			continue
		}
		g.kickOutcomes[rec.Agent] = KickOutcomeRecord{
			Agent: rec.Agent, Kind: rec.Outcome, Reason: rec.OutcomeReason,
			At: rec.Timestamp, KickAt: rec.Timestamp, Rekicked: true,
		}
	}
}

// NextContinuousKickAt returns the earliest pending continuous re-kick across
// agents that are continuous in the current mode, and the agent it belongs to.
// A zero time means nothing is scheduled. The run loop arms a wake timer on
// it so a continuous agent is re-kicked when its cooldown elapses instead of
// at the next cadence eval tick — on a spoke with eval_interval_webhook_s=900
// the reviewer otherwise sat idle at its prompt for 7–15 minutes after every
// "kick turn ended", which an operator read as "continuous mode is broken".
// Backed-off agents are included: their NextKick already equals BackoffUntil.
func (g *Governor) NextContinuousKickAt() (time.Time, string) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var earliest time.Time
	var who string
	for name, st := range g.state.Continuous {
		if st.NextKick.IsZero() || st.Blocked != "" {
			continue
		}
		if _, ok := g.agents[name]; !ok || !g.agentContinuousInCurrentModeLocked(name) {
			continue
		}
		if earliest.IsZero() || st.NextKick.Before(earliest) {
			earliest, who = st.NextKick, name
		}
	}
	return earliest, who
}

// SeedContinuousNextKickForTest overrides a continuous agent's NextKick so a
// test can make its re-kick due without a sleeping clock.
func (g *Governor) SeedContinuousNextKickForTest(agentName string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state.Continuous == nil {
		g.state.Continuous = make(map[string]ContinuousState)
	}
	st := g.state.Continuous[agentName]
	st.NextKick = at
	g.state.Continuous[agentName] = st
}
