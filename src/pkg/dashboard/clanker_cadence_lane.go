package dashboard

import (
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The cadence lane (hivecommons/hive#26319 step 5): "turn due" as a lane
// item, so a producer role with no item-shaped work uses the same loop,
// presence and scaling as every other role.
//
// Before this, a lane-less producer (strategist, redteam) was run only by a
// scheduled one-shot turn (bin/producer-entrypoint.sh): no lane, no claim,
// no presence row, and a scaling signal (a schedule plus an issues-per-run
// cap) no other role shared. The issue's target contract asks for one claim
// protocol "including a cadence lane that offers one 'turn due' item for
// producer roles", one presence call "from every worker, including scheduled
// turns", and one scaling signal that is "zero for a role whose cadence is
// not due or that Drain mode holds".
//
// The lane expresses the governor's own decision (role_cadence.go), so
// nothing here re-derives due-ness. One addition is the lane's own minimum
// spacing (cadenceLaneMinTurnInterval): a role the governor paces with
// nothing (no cadence set, an on-demand agent, a continuous cadence, a class
// off clanker_cadence_classes) would otherwise be offered a new turn on
// every poll, so the lane holds the next turn until the minimum has elapsed
// since the last turn's start.
//
//   - GET /api/contribute/role-work?role=<role> answers lane "cadence" with
//     exactly ONE item while a turn may start (offerable_total 1, the number
//     a queue-depth autoscaler scales on) and ZERO items while the cadence
//     — or, for an unpaced role, the lane's minimum — holds it, with the
//     cadence block saying when the next turn is due. Drain mode is decided
//     before the lane switch like every other lane and answers refusal
//     producer_drain with zero offerable items.
//   - POST /api/contribute/role-work/claim on the turn item IS the start of
//     the turn: the claim is refused with the cadence's own reason while the
//     role is not due (and with the lane's while its minimum holds an
//     unpaced role), and a successful claim starts the role's turn record
//     (transport "lane"), which restarts the cadence clock exactly as an
//     allowed producer-allowed answer does. The claim answer carries the
//     turn_id.
//   - POST /api/contribute/role-work/release ends the turn: the outcome
//     becomes the turn's status and the optional issues_filed /
//     issues_verified counts the worker sends are recorded on it.
//   - GET /api/contribute/producer-allowed refuses while a live claim holds
//     the turn item, so the scheduled one-shot entry point and a lane worker
//     of the same role cannot both run the same due turn.
//
// The turn item is one per role, addressed by a reserved repo spelling that
// is not a valid GitHub repository name, so it can never collide with a real
// repository's claims, settlements or fix exclusivity.

const (
	// clankerLaneSourceTurnDue is the lane source of the cadence lane's one
	// item: the role's due turn. It is the lane kind's own word, the same
	// rule the CI and adjudication lanes follow, so the claim record
	// (takeLaneClaim stamps a claim with its lane kind) and the listing row
	// carry one spelling.
	clankerLaneSourceTurnDue = string(clankerLaneCadence)
	// clankerCadenceTurnRepo is the repo spelling of the cadence lane's turn
	// item. A colon is not a valid character in a GitHub repository name, so
	// no managed repository can ever canonicalize to it and no real item can
	// share a claim key with it.
	clankerCadenceTurnRepo = "cadence:turn"
	// clankerCadenceTurnNumber is the number of the cadence lane's turn item.
	clankerCadenceTurnNumber = 1
	// producerAllowedRefusalTurnClaimed is the producer-allowed refusal while
	// a lane worker holds the role's due turn: the turn is that claim, so
	// the one-shot entry point must not also run it.
	producerAllowedRefusalTurnClaimed = "turn_claimed"
	// cadenceLaneSource is the lane table's Source sentence for the cadence
	// lane.
	cadenceLaneSource = "the role's due turns: one turn item while the governor's cadence for the role allows a turn to start"
	// cadenceLaneMinTurnInterval is the least spacing the cadence lane puts
	// between the STARTS of two turns of a role the governor's cadence does
	// not pace itself: no mode sets a cadence for the role, its hive agent
	// is on demand, its class is off governor.clanker_cadence_classes, or
	// the cadence is continuous. Each of those answers "due" on every ask,
	// so without this floor the lane would offer the turn again on the very
	// next poll (POLL_SEC, a minute by default) the moment a turn is
	// released, and a lane worker would run turns back to back, each allowed
	// to file HIVE_PRODUCER_MAX_ISSUES issues — before the lane, these roles
	// were paced by their CronJob schedule. A governor cadence that does
	// pace the role (interval, times or cron) always wins: the floor applies
	// only when the governor sets no such cadence, so it never holds a turn
	// the operator's own cadence has made due.
	cadenceLaneMinTurnInterval = time.Hour
	// refusalCadenceLaneMinInterval is the cadence lane's refusal while its
	// own minimum spacing holds the role's next turn: the governor's
	// decision paces the role with nothing, so the lane paces it instead.
	refusalCadenceLaneMinInterval = "cadence_lane_min_interval"
)

// clankerCadenceTurnIs reports whether repo/number address the cadence lane's
// turn item.
func clankerCadenceTurnIs(repo string, number int) bool {
	return number == clankerCadenceTurnNumber && normalizeClankerLaneRepo(repo) == clankerCadenceTurnRepo
}

// cadenceLaneTurnDue reports whether the governor's own decision allows a
// turn of the role to start right now (a role the governor does not hold to
// a cadence is always due, exactly as its producer-allowed answer is).
func cadenceLaneTurnDue(cadence roleCadenceInfo) bool {
	return !cadence.Enforced || cadence.Due
}

// cadenceLaneUnpaced reports whether the governor's decision paces the role
// with nothing: the role's class is off governor.clanker_cadence_classes
// (Enforced false), the hive agent is on demand, no mode names a cadence for
// the role, or the cadence is continuous. Each of those stays due on every
// ask, so the cadence lane paces such a role with its own minimum
// (cadenceLaneMinTurnInterval); a cadence the governor does run (interval,
// times or cron) already paces the role, and the lane never adds the floor
// on top of it.
func cadenceLaneUnpaced(cadence roleCadenceInfo) bool {
	if !cadence.Enforced {
		return true
	}
	if cadence.Source == roleCadenceSourceOnDemand || cadence.Source == config.RoleCadenceSourceUnset {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(cadence.Cadence), config.CadenceModeContinuous)
}

// cadenceLaneRoleCadence is the governor's decision the cadence lane follows.
// For a producer it is the shared one (roleCadenceFor), so taking `produces`
// off governor.clanker_cadence_classes still turns its cadence off here. A role
// of another class (dedupe resolves) is held to its own cadence even though its
// class is not listed by default: drainers are left unpaced because their work
// is bounded by a queue, and on this lane the unit of work is the turn, which
// only a cadence bounds. Without this, dedupe's daily repository-wide turn
// would run at the lane's one-hour minimum.
func (s *Server) cadenceLaneRoleCadence(role string, now time.Time) roleCadenceInfo {
	cfg := s.laneConfig()
	role = normalizeAgentRole(role)
	if cfg == nil || cfg.AgentQueueEffect(role) == config.QueueEffectProduces {
		return s.roleCadenceFor(role, now)
	}
	last, _ := s.roleTurns().get(role)
	return roleCadenceDecisionEnforced(cfg, role, s.roleCadenceMode(), last, now, true)
}

// statusRoleCadence is the decision the status payload shows for role: the one
// its cadence lane follows when it has that lane, the lane's own minimum
// included (cadenceLaneDecision), the shared one otherwise. A
// dedupe row therefore reads as waiting or paused while the lane holds it,
// instead of "not enforced". The row describes the lane worker: a scheduled
// dedupe job (producer-allowed) is still held only when its class is listed.
func (s *Server) statusRoleCadence(role string, now time.Time) roleCadenceInfo {
	if resolveClankerLane(s.laneConfig(), role).Kind == clankerLaneCadence {
		_, info := s.cadenceLaneDecision(role, now)
		return info
	}
	return s.roleCadenceFor(role, now)
}

// cadenceLaneDecision is the governor's decision for role with the lane's
// own minimum spacing applied: due exactly when a turn may start through the
// lane, with the decision returned as the listing should carry it — the
// governor's own refusal and next-due time while the cadence holds the role,
// the lane's while its minimum does. The minimum is measured from the last
// turn's start, whichever entry point took the turn (they share the turn
// ledger), and applies only when the governor paces the role with no cadence
// of its own (cadenceLaneUnpaced). Without it, an unpaced role's lane worker
// would start a new turn one POLL_SEC after releasing the previous one.
func (s *Server) cadenceLaneDecision(role string, now time.Time) (bool, roleCadenceInfo) {
	cadence := s.cadenceLaneRoleCadence(role, now)
	if !cadenceLaneTurnDue(cadence) {
		return false, cadence
	}
	if !cadenceLaneUnpaced(cadence) {
		return true, cadence
	}
	last, _ := s.roleTurns().get(role)
	if last.StartedAt.IsZero() {
		return true, cadence
	}
	dueAt := last.StartedAt.Add(cadenceLaneMinTurnInterval)
	if !now.Before(dueAt) {
		return true, cadence
	}
	// A dashboard kick makes the next turn due at once here too
	// (hivecommons/hive#28317): the lane's minimum is a pacing default for
	// a role no governor cadence paces, and the operator asked for a turn
	// now. The turn a lane claim starts spends the credit.
	if last.kickCreditLive(now) {
		return true, cadence.kickWaived(last.KickCreditAt)
	}
	held := cadence
	held.Due = false
	held.Refusal = refusalCadenceLaneMinInterval
	held.NextAllowedAt = dueAt.UTC().Format(time.RFC3339)
	held.Reason = "no governor cadence paces " + cadence.Role + " in " + cadence.Mode +
		" mode, so the cadence lane paces its turns at least " + cadenceLaneMinTurnInterval.String() +
		" apart; its last turn started " + last.StartedAt.UTC().Format(time.RFC3339) + ", so the next is due " + held.NextAllowedAt
	return false, held
}

// cadenceLaneOfferable is how many items the cadence lane offers for role at
// now: one while a turn is due, zero while the cadence — or, for a role the
// governor paces with nothing, the lane's own minimum — holds it. It is the
// number the listing reports and the one the unregistered-runner warning
// reads (clankerRoleLaneDemand), so both surfaces scale on the same signal.
func (s *Server) cadenceLaneOfferable(role string, now time.Time) int {
	if s == nil {
		return 0
	}
	if due, _ := s.cadenceLaneDecision(role, now); !due {
		return 0
	}
	return 1
}

// cadenceLaneItems builds the cadence lane's page: the one turn item while a
// turn is due, nothing while the cadence holds the role with no live claim on
// it, with the decision carried either way so a caller reads why an empty lane
// is empty. A live claim IS the turn (its claim started the turn record, which
// restarted the cadence clock), so while one holds the item it stays listed
// with its holder named — the same way every lane lists a claimed row — and a
// renewal reading the lane does not see its own turn as gone.
func (s *Server) cadenceLaneItems(role string, now time.Time) (items []clankerRoleWorkItem, cadence roleCadenceInfo) {
	due, cadence := s.cadenceLaneDecision(role, now)
	_, held := s.clankerLaneClaims().liveClaim(role, clankerCadenceTurnRepo, clankerCadenceTurnNumber)
	if !due && !held {
		return nil, cadence
	}
	item := clankerRoleWorkItem{
		Source:   clankerLaneSourceTurnDue,
		Role:     role,
		Repo:     clankerCadenceTurnRepo,
		Number:   clankerCadenceTurnNumber,
		Title:    "turn due: " + cadenceTurnTitle(cadence),
		ClaimKey: clankerLaneClaimKey(role, clankerCadenceTurnRepo, clankerCadenceTurnNumber),
	}
	if claim, ok := s.clankerLaneClaims().claimRecords(role)[item.ClaimKey]; ok {
		item.ClaimedBy = claim.Holder
		item.ClaimedSince = laneClaimWireTime(claim.ClaimedAt)
		item.ClaimExpiresAt = laneClaimWireTime(claim.ExpiresAt)
	}
	return []clankerRoleWorkItem{item}, cadence
}

// cadenceTurnTitle is the one-line cadence the turn item's title carries.
// A role with no cadence of its own is paced by the lane's minimum, so the
// title says that instead of promising a turn on every ask.
func cadenceTurnTitle(cadence roleCadenceInfo) string {
	if cadence.Cadence != "" {
		return cadence.Cadence + " in " + cadence.Mode + " mode"
	}
	return "no governor cadence set, the lane paces turns at least " + cadenceLaneMinTurnInterval.String() + " apart"
}

// claimInCadenceLane is the cadence lane's membership check, the one
// claimInLane serves for it. The turn item is in the lane while a turn is
// due; while a live claim holds it the item stays in the lane for its holder
// (a renewal must not read its own turn as gone, and a second worker's claim
// is answered held by the store, by name), which is also what keeps the
// gone-item sweep (clanker_lane_claims_gone.go) from releasing a running
// turn's claim: the enumeration positively lacks the reserved repo spelling,
// so this check is the only thing that can say the item is still there.
func (s *Server) claimInCadenceLane(role, repo string, number int) (canonicalRepo string, inLane, known bool) {
	if !clankerCadenceTurnIs(repo, number) {
		return clankerCadenceTurnRepo, false, true
	}
	if _, live := s.clankerLaneClaims().liveClaim(role, clankerCadenceTurnRepo, clankerCadenceTurnNumber); live {
		return clankerCadenceTurnRepo, true, true
	}
	if due, _ := s.cadenceLaneDecision(role, time.Now().UTC()); !due {
		return clankerCadenceTurnRepo, false, true
	}
	return clankerCadenceTurnRepo, true, true
}

// noteCadenceTurnStarted records the turn a cadence-lane claim just started.
// It is the claim's equivalent of an allowed producer-allowed answer: the
// role's cadence clock restarts here, so a turn is spent exactly once
// whichever entry point took it.
func (s *Server) noteCadenceTurnStarted(role, login string, now time.Time) roleTurnRecord {
	return s.roleTurns().start(role, roleTurnTransportLane, login, now)
}

// finishCadenceTurnOnRelease closes the role's turn when its claim is
// released: the release's outcome becomes the turn's status and the worker's
// issue counts are recorded on it. Only a turn this lane started is closed,
// so a late release cannot close a one-shot turn that replaced it; a turn
// whose worker never reported (a crashed one-shot run) is closed here rather
// than left running forever. A release that did not free the claim changes
// nothing.
func (s *Server) finishCadenceTurnOnRelease(role, outcome string, filed, verified int, now time.Time) {
	rec, ok := s.roleTurns().get(role)
	if !ok || rec.Transport != roleTurnTransportLane || !rec.FinishedAt.IsZero() {
		return
	}
	status := strings.TrimSpace(outcome)
	if status == "" {
		status = clankerLaneOutcomeCompleted
	}
	s.roleTurns().reportFinished(role, rec.TurnID, status, clampRoleTurnIssues(filed), clampRoleTurnIssues(verified), now)
}

// cadenceTurnClaimHeld reports the live claim on the role's turn item, if
// any, for the producer-allowed serialization.
func (s *Server) cadenceTurnClaimHeld(role string) (clankerLaneClaim, bool) {
	return s.clankerLaneClaims().liveClaim(role, clankerCadenceTurnRepo, clankerCadenceTurnNumber)
}

// refuseProducerAllowedTurnClaimed answers producer-allowed for a role whose
// due turn a lane worker holds. Like the other producer-allowed refusals it
// is a 200 status read, never a 403 an ingress error page could swallow.
func refuseProducerAllowedTurnClaimed(resp *producerAllowedResponse, claim clankerLaneClaim) {
	resp.Refusal = producerAllowedRefusalTurnClaimed
	resp.Reason = "a lane worker already holds this role's due turn (" + claim.Holder +
		" until " + claim.ExpiresAt.UTC().Format(time.RFC3339) + "); the turn is that claim, so this entry point skips it and asks again on its next tick"
}

// serveCadenceLane writes the cadence lane's page into resp. It is called
// from the lane switch in handleClankerRoleWork after Drain mode was decided
// (Drain wins: the branch before the switch already answered).
func (s *Server) serveCadenceLane(w http.ResponseWriter, resp *clankerRoleWorkResponse) {
	items, cadence := s.cadenceLaneItems(resp.Role, resp.GeneratedAt)
	resp.Cadence = &cadence
	if len(items) == 0 {
		// The cadence holds the role: a 200 with zero offerable items is
		// what a queue-depth autoscaler should scale on, and the refusal
		// carries the cadence's own code and sentence so a worker log says
		// when the next turn is due.
		resp.Refusal = cadence.Refusal
		resp.Reason = cadence.Reason
		resp.Items = []clankerRoleWorkItem{}
		resp.Withheld = []clankerRoleWorkWithheld{}
		jsonResponse(w, resp)
		return
	}
	resp.Items = items
	resp.Withheld = []clankerRoleWorkWithheld{}
	// The offerable count is the demand signal (cadenceLaneOfferable, the
	// number clankerRoleLaneDemand reads): one while a turn may start, zero
	// while the cadence holds the role. A held row is listed for its holder
	// but is not work a second worker can take, so a live claim on an
	// otherwise-held lane does not make the lane offerable.
	resp.OfferableTotal = s.cadenceLaneOfferable(resp.Role, resp.GeneratedAt)
	resp.LaneTotal = 1
	resp.Total = 1
	resp.ActionableTotal = 1
	jsonResponse(w, resp)
}
