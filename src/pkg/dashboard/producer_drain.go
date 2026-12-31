package dashboard

import (
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/repoweight"
)

// Drain mode for Clanker producers (hivecommons/hive#26131).
//
// producer_hold.go pauses the hive's own producing agents by rewriting their
// cadences. That reaches nothing outside the pod: a relay holding a producing
// role kept being handed work, and a one-shot producer turn (a CronJob running
// bin/producer-entrypoint.sh) kept filing issues on GitHub with its own token.
// The hive cannot stop either process, so it withholds and refuses instead:
//
//   - a relay whose role is `produces` is handed no task (producerDrainGate),
//     and its role lane offers and admits nothing (role-work, claim);
//   - GET /api/contribute/producer-allowed answers "may a producer turn start
//     now", which the entrypoint asks before every turn;
//   - the status payload marks every held producer row, hive agent or Clanker,
//     with pauseSource "drain" so the roster can say so.
//
// Every gate reads config.GovernorConfig.ProducerDrainActive, so a timed hold
// stops refusing the moment it lapses, and a restart reads the same absolute
// deadline back from hive.yaml.
const (
	// pauseSourceDrain is FrontendAgent.PauseSource and
	// FrontendClankerAgent.PauseSource for a producer Drain mode is holding.
	// It is not PausedBy, which names the person behind a manual pause.
	pauseSourceDrain = "drain"

	// taskUnavailableProducerDrain is the task_unavailable reason, the
	// role-work refusal and the producer-allowed refusal for a producer held
	// by Drain mode. Not a queue answer: there may be work, and this role is
	// not handed it until Drain mode ends.
	taskUnavailableProducerDrain = "producer_drain"

	// producerDrainUntilReleased is what the refusal says when the hold has
	// no deadline.
	producerDrainUntilReleased = "until it is turned off"

	// producerDrainExempt is producerAllowedResponse.Exemption for a role on
	// the exempt list asked about while Drain mode is on: the turn is
	// allowed, and this says why Drain mode did not hold it.
	producerDrainExempt = "drain_exempt"
)

// producerDrainInfo is the Drain mode block a held producer is shown: enough
// to say when it lifts, without the free-text reason or the identity that
// engaged it. The operator's reason stays owner-only (#23234): it reaches a
// verified owner through producerHoldStatusFor and GET /api/producers/hold,
// never the contributor-facing refusal answers here.
type producerDrainInfo struct {
	Engaged bool   `json:"engaged"`
	Until   string `json:"until,omitempty"`
}

// producerAllowedResponse is GET /api/contribute/producer-allowed.
type producerAllowedResponse struct {
	Role    string `json:"role"`
	Allowed bool   `json:"allowed"`
	// Refusal is the machine-readable code for allowed=false:
	// "producer_drain", "governor_cadence", "governor_paused",
	// "governor_cadence_invalid", "turn_claimed" (a lane worker holds the
	// role's due turn, hivecommons/hive#26319), "agent_role_not_permitted"
	// or "identity_unknown".
	Refusal string `json:"refusal,omitempty"`
	// Exemption is "drain_exempt" when Drain mode is on and the turn is
	// allowed because the role is on governor.drain_exempt_roles.
	Exemption string `json:"exemption,omitempty"`
	// Reason is the sentence for the refusal, or for the exemption.
	Reason         string `json:"reason,omitempty"`
	GitHubUsername string `json:"github_username,omitempty"`
	// QueueEffect is the role's class on this hive (produces, resolves,
	// gates or unknown), the class Drain mode acts on.
	QueueEffect string `json:"queue_effect,omitempty"`
	// ProducerMaxIssues is the hive's cap on how many issues one turn of
	// this role may file (producer_max_issues, under governor, with its
	// per-role override; hivecommons/hive#28748). The worker uses the LOWER of it
	// and its own HIVE_PRODUCER_MAX_ISSUES, so whoever runs the machine
	// keeps the final say. Absent (or 0) means the hive states no number
	// and the worker's own stays the only cap — also exactly what a hive
	// older than the field answers, so an old worker and an old hive each
	// keep behaving as before.
	ProducerMaxIssues int `json:"producer_max_issues,omitempty"`
	// RepoWeighting says where this turn works, drawn from the repositories
	// the worker named in `repos` (hivecommons/hive#28991). Present only on an
	// allowed turn of a producing role while the weights apply; absent, the
	// worker rotates over its own list.
	RepoWeighting *repoweight.Turn `json:"repo_weighting,omitempty"`
	// Drain is present whenever Drain mode is engaged, allowed or not.
	Drain *producerDrainInfo `json:"drain,omitempty"`
	// Mode is the governor mode the answer was decided in
	// (hivecommons/hive#26195).
	Mode string `json:"mode,omitempty"`
	// Cadence is the governor's cadence decision for the role: its effective
	// cadence in Mode, its last turn and when the next is due. Present on
	// every answer that passed the identity and grant gate.
	Cadence *roleCadenceInfo `json:"cadence,omitempty"`
	// NextAllowedAt repeats Cadence.NextAllowedAt for a governor_cadence
	// refusal, so a caller reads one flat field.
	NextAllowedAt string `json:"next_allowed_at,omitempty"`
	// TurnID names the turn an allowed answer started. The worker quotes it
	// on POST /api/contribute/role-turn. Empty for a refusal and for a peek.
	TurnID string `json:"turn_id,omitempty"`
	// Peek echoes peek=true: the answer was computed and nothing was
	// recorded, so an allowed peek does not start a turn.
	Peek bool `json:"peek,omitempty"`
}

// producerAllowedPeek reports whether the caller asked only to look
// (peek=true or peek=1): the answer is the same, and no turn is started.
func producerAllowedPeek(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("peek"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// activeProducerDrain returns the hold while Drain mode is holding producers
// at now. It reads the config without a lock, as selection does.
func activeProducerDrain(cfg *config.Config, now time.Time) (config.ProducerHoldConfig, bool) {
	if cfg == nil || !cfg.Governor.ProducerDrainActive(now) {
		return config.ProducerHoldConfig{}, false
	}
	return cfg.Governor.ProducerHold, true
}

// drainHoldsAgent is the ONE rule for "Drain mode holds this agent or role":
// its queue effect is `produces` and it is not on the exempt list
// (governor.drain_exempt_roles, brainstorm by default). The cadence hold, the
// relay gate, the lane and the status marks read it. The issue relay
// (cmd/hive bindProducerDrainIssueAuthz) reads config.Config.DrainHoldsAgent
// instead, which applies the same rule from the config package; this one also
// falls back to autobalance.EffectOf for an agent the config gives no queue
// effect. Keep the two in step. An exemption is explicit and wins over the
// class, including a queue_effect override.
//
// With the built-in table that is strategist, outreach, architect, quality,
// sec-check, redteam, telemetry, guide and operations. architect is held like
// any other producer: an architect relay takes no work during Drain mode,
// fix-PR rework included, which the contributor's drainer relays still take.
func drainHoldsAgent(cfg *config.Config, name string) bool {
	if cfg.DrainExempt(name) {
		return false
	}
	return agentQueueEffect(cfg, name) == autobalance.Produces
}

// producerDrainHoldsRole reports whether Drain mode is holding role at now:
// the hold is active and drainHoldsAgent. A `resolves` or `gates` role is
// never held: draining is what they are for.
func producerDrainHoldsRole(cfg *config.Config, role string, now time.Time) (config.ProducerHoldConfig, bool) {
	hold, active := activeProducerDrain(cfg, now)
	if !active || role == "" || !drainHoldsAgent(cfg, role) {
		return config.ProducerHoldConfig{}, false
	}
	return hold, true
}

// producerDrainInfoOf projects a hold for a held producer.
func producerDrainInfoOf(hold config.ProducerHoldConfig) *producerDrainInfo {
	info := &producerDrainInfo{Engaged: true}
	if hold.Until != nil && !hold.Until.IsZero() {
		info.Until = hold.Until.UTC().Format(time.RFC3339)
	}
	return info
}

// producerDrainUntilText is the "until ..." half of a refusal sentence.
func producerDrainUntilText(hold config.ProducerHoldConfig) string {
	if hold.Until == nil || hold.Until.IsZero() {
		return producerDrainUntilReleased
	}
	return "until " + hold.Until.UTC().Format(time.RFC3339)
}

// producerDrainMessage is the one sentence every refusal carries, so a relay
// log, a producer log and a lane listing all say the same thing. It names the
// deadline but never the operator's free-text reason: these answers reach
// contributors, and the reason is owner-only (#23234).
func producerDrainMessage(subject string, hold config.ProducerHoldConfig) string {
	return "Drain mode is on " + producerDrainUntilText(hold) + ": " + subject +
		" is paused so the backlog can empty. It resumes by itself when Drain mode ends."
}

// producerDrainConfig is the hub's live config, or nil.
func (h *ContributeWSHub) producerDrainConfig() *config.Config {
	if h == nil || h.server == nil || h.server.deps == nil {
		return nil
	}
	return h.server.deps.Config
}

// producerDrainHoldsConnection reports whether Drain mode is holding c's role.
func (h *ContributeWSHub) producerDrainHoldsConnection(c *ContributorConnection, now time.Time) (string, config.ProducerHoldConfig, bool) {
	if c == nil {
		return "", config.ProducerHoldConfig{}, false
	}
	role := normalizeAgentRole(c.role)
	hold, held := producerDrainHoldsRole(h.producerDrainConfig(), role, now)
	return role, hold, held
}

// producerDrainGate is the task_unavailable answer for a relay whose role
// Drain mode is holding, or nil when c may be handed work. It sits beside
// modelPendingGate on the issue and rework selection paths (selectTask,
// selectFixOnlyTask) and dispatchFixesHeld skips a held relay, so a held
// producer is handed no issue and no rework, asked for or pushed. A task the
// relay already holds is not revoked: Drain mode stops new work, it does not
// abandon work in flight.
func (h *ContributeWSHub) producerDrainGate(c *ContributorConnection) *WSMessage {
	role, hold, held := h.producerDrainHoldsConnection(c, time.Now().UTC())
	if !held {
		return nil
	}
	msg := h.taskUnavailable(taskUnavailableProducerDrain)
	msg.Message = producerDrainMessage("producer role "+role, hold)
	return msg
}

// stampProducerDrain marks one hive agent row as held by Drain mode. It is
// held when the hold saved a running cadence for it in the mode the hive is in
// (any mode when none is known): that cadence is what Drain mode replaced with
// a pause. An agent the operator paused by hand, an on-demand agent, a
// disabled one, or one whose cadence was already paused before the hold is
// not marked, so the roster can tell the two kinds of pause apart and a manual
// pause is never presented as something Drain mode will lift.
func stampProducerDrain(a *FrontendAgent, cfg *config.Config, currentMode string, now time.Time) {
	if a == nil {
		return
	}
	a.PauseSource, a.PauseUntil = "", ""
	hold, active := activeProducerDrain(cfg, now)
	if !active || a.Paused || a.OnDemand || !a.Enabled || a.Effect != string(autobalance.Produces) || cfg.DrainExempt(a.Name) {
		return
	}
	if !producerHoldSavedRunning(hold, currentMode, a.Name) {
		return
	}
	a.PauseSource = pauseSourceDrain
	if hold.Until != nil && !hold.Until.IsZero() {
		a.PauseUntil = hold.Until.UTC().Format(time.RFC3339)
	}
}

// producerHoldSavedRunning reports whether the hold saved a cadence that was
// not already a pause for agent in mode. With no mode it answers for any mode.
func producerHoldSavedRunning(hold config.ProducerHoldConfig, mode, agent string) bool {
	if mode != "" {
		if cad, ok := hold.Saved[mode][agent]; ok {
			return !cad.IsPaused()
		}
		return false
	}
	for _, agents := range hold.Saved {
		if cad, ok := agents[agent]; ok && !cad.IsPaused() {
			return true
		}
	}
	return false
}

// stampClankerProducerDrain marks the Clanker rows whose role Drain mode is
// holding. rows is the freshly built serve-time slice, so it is stamped in
// place.
func stampClankerProducerDrain(rows []FrontendClankerAgent, cfg *config.Config, now time.Time) {
	if _, active := activeProducerDrain(cfg, now); !active {
		return
	}
	for i := range rows {
		hold, held := producerDrainHoldsRole(cfg, normalizeAgentRole(rows[i].Role), now)
		if !held {
			continue
		}
		rows[i].PauseSource = pauseSourceDrain
		if hold.Until != nil && !hold.Until.IsZero() {
			rows[i].PauseUntil = hold.Until.UTC().Format(time.RFC3339)
		}
	}
}

// producerHoldStatusFor is the governor.producer_hold block of GET /api/status
// for this caller. Everyone sees that Drain mode is on and until when; the
// reason and the identity that engaged it stay owner-only, as they are on
// GET /api/producers/hold (#23234).
func (s *Server) producerHoldStatusFor(r *http.Request) *producerHoldStatus {
	st := s.liveProducerHoldState()
	if st == nil || r == nil || !requestIsOwner(r) {
		return st
	}
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()
	hold := s.deps.Config.Governor.ProducerHold
	st.Reason = strings.TrimSpace(hold.Reason)
	st.SetBy = hold.SetBy
	return st
}

// handleContributeProducerAllowed serves
// GET /api/contribute/producer-allowed?role=<role>: the question a one-shot
// scheduled turn asks before it starts. The answer comes from the role's
// class, never from which script or job launched the turn: a turn of a
// `produces` role that is not exempt is refused while Drain mode is on, and a
// turn of a role that resolves or gates work (dedupe, adjudicator, scanner)
// or of an exempt role is allowed. That is the same rule every other Drain
// path applies (drainHoldsAgent), so a role is held everywhere or nowhere. A producer turn
// files on GitHub with the contributor's own token, so no hive route sees the
// write; this answer is the control point, and the entrypoint must not start
// a turn unless allowed is true.
//
// Like role-trust it is a status read: 200 with allowed=false and a reason,
// never a 403 a hosted ingress error page could swallow. It re-applies the
// same identity and grant gate, so it says nothing about Drain mode to a
// caller the hive would not let run the role.
func (s *Server) handleContributeProducerAllowed(w http.ResponseWriter, r *http.Request) {
	rawRole := normalizeAgentRole(r.URL.Query().Get("role"))
	role := rawRole
	if role != "" {
		role = s.sanitizeClankerRole(rawRole)
	}
	resp := producerAllowedResponse{Role: role}
	username := s.resolveVerifiedContributorIdentity(r)
	if username == "" {
		resp.Refusal = "identity_unknown"
		resp.Reason = "caller identity unknown: sign in or present a GitHub token; refusing"
		jsonResponse(w, resp)
		return
	}
	resp.GitHubUsername = username
	if role == "" || role != rawRole {
		resp.Refusal = taskUnavailableRoleNotPermitted
		resp.Reason = "unknown agent role: refusing"
		jsonResponse(w, resp)
		return
	}
	if allowed, reason, _ := s.localClankerGate(username, role); !allowed {
		resp.Refusal = taskUnavailableRoleNotPermitted
		resp.Reason = reason
		jsonResponse(w, resp)
		return
	}
	cfg := s.laneConfig()
	now := time.Now().UTC()
	resp.QueueEffect = string(agentQueueEffect(cfg, role))
	// hivecommons/hive#28748: the hive's per-turn issue cap for the role,
	// on every answer past the identity and grant gate (allowed, refused
	// and peek alike), so a worker that asks every tick reads it whenever
	// the hive answers at all. A nil config (no lane view) states nothing.
	if cfg != nil {
		resp.ProducerMaxIssues, _ = cfg.Governor.ProducerMaxIssuesFor(role)
	}
	if hold, active := activeProducerDrain(cfg, now); active {
		resp.Drain = producerDrainInfoOf(hold)
	}
	// hivecommons/hive#26195: the governor's cadence for the role in the
	// current mode, decided from the role's last recorded turn. It is
	// reported on every answer; Drain mode is decided first and wins.
	resp.Peek = producerAllowedPeek(r)
	cadence := s.roleCadenceFor(role, now)
	resp.Mode, resp.Cadence = cadence.Mode, &cadence
	if hold, held := producerDrainHoldsRole(cfg, role, now); held {
		resp.Refusal = taskUnavailableProducerDrain
		resp.Reason = producerDrainMessage("the "+role+" producer turn", hold)
		s.noteProducerAsk(resp, username, now)
		jsonResponse(w, resp)
		return
	}
	// hivecommons/hive#26319 step 5: a role whose lane is the cadence lane
	// may also be run by a lane worker, and the due turn is that worker's
	// claim. Refuse here while the claim is live, so the scheduled entry
	// point and a lane worker of the same role cannot both run one due turn;
	// the release frees the claim and the next tick may ask again. This sits
	// after the Drain refusal (Drain mode is decided first) and before the
	// cadence refusal, because the claim itself restarted the cadence clock:
	// a live claim always reads as "not due" before it reads as "claimed".
	if resolveClankerLane(cfg, role).Kind == clankerLaneCadence {
		if claim, held := s.cadenceTurnClaimHeld(role); held {
			refuseProducerAllowedTurnClaimed(&resp, claim)
			s.noteProducerAsk(resp, username, now)
			jsonResponse(w, resp)
			return
		}
	}
	if cadence.Enforced && !cadence.Due {
		resp.Refusal, resp.Reason, resp.NextAllowedAt = cadence.Refusal, cadence.Reason, cadence.NextAllowedAt
		s.noteProducerAsk(resp, username, now)
		jsonResponse(w, resp)
		return
	}
	resp.Allowed = true
	if cfg != nil && cfg.Governor.ProducerRepoWeighting.Enabled && resp.QueueEffect == string(autobalance.Produces) {
		resp.RepoWeighting = s.producerRepoWeights(now).TurnFor(
			producerTurnRepos(r.URL.Query().Get("repos")), role+"|"+now.Format(time.RFC3339Nano), producerTurnPasses,
			cfg.Governor.ProducerRepoWeighting.FullListRole(role))
	}
	// An allowed answer IS the start of the turn: the role's cadence clock
	// restarts here, as the governor's does when it kicks an agent. That is
	// what paces an entry point that never reports its turns, and what stops
	// two schedulers asking in the same minute from both running.
	if !resp.Peek {
		s.noteProducerAsk(resp, username, now)
		turn := s.roleTurns().start(role, roleTurnTransportOneShot, username, now)
		resp.TurnID = turn.TurnID
		cadence.LastTurn = roleTurnViewOf(turn)
	}
	if hold, active := activeProducerDrain(cfg, now); active && cfg.DrainExempt(role) {
		resp.Exemption = producerDrainExempt
		resp.Reason = "Drain mode is on " + producerDrainUntilText(hold) + ", but role " + role +
			" is exempt from it (governor.drain_exempt_roles), so its turn may run."
	}
	jsonResponse(w, resp)
}

// noteProducerAsk records that the role asked and what it was told, unless
// the caller only peeked.
func (s *Server) noteProducerAsk(resp producerAllowedResponse, username string, now time.Time) {
	if resp.Peek {
		return
	}
	s.roleTurns().noteAsk(resp.Role, username, resp.Refusal, now)
}
