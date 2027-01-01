package dashboard

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// Drain mode (hivecommons/hive#22459): one control that pauses every agent
// whose queue effect is "produces" in every governor mode, saving the cadence
// each agent had so Resume restores it exactly. The state lives in
// governor.producer_hold (config.ProducerHoldConfig); this file owns the
// endpoints, the engage/release transitions, the expiry reconcile and the
// "producer-hold" system alert.
//
// The toggle is idempotent and safe under concurrency: engage snapshots the
// previous cadences only on the FIRST engage, release restores them and clears
// the snapshot, and both return the current state so two clicks or two tabs
// converge on the same answer instead of fighting.

const (
	producerHoldAlertID       = "producer-hold"
	producerHoldAlertSeverity = "warning"

	producerHoldActionPause = "pause"
)

// producerHoldState is the owner-only JSON shape GET/POST /api/producers/hold
// returns. It projects governor.producer_hold.engaged,
// governor.producer_hold.until, governor.producer_hold.reason,
// governor.producer_hold.set_by, governor.producer_hold.set_at, and
// governor.producer_hold.saved.<key> (as saved_count and producers).
type producerHoldState struct {
	Engaged    bool     `json:"engaged"`
	Until      string   `json:"until,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	SavedCount int      `json:"saved_count"`
	SetBy      string   `json:"set_by,omitempty"`
	SetAt      string   `json:"set_at,omitempty"`
	Producers  []string `json:"producers,omitempty"`
	// Exempt is the list of roles Drain mode never holds
	// (governor.drain_exempt_roles, brainstorm by default).
	Exempt []string `json:"exempt,omitempty"`
}

// producerHoldStatus is the reduced Drain mode summary attached to non-owner
// status endpoints (/api/status and /api/status/summary) while Drain mode is
// engaged. Owner-only metadata (reason, set_by, set_at, producers) stays behind
// GET /api/producers/hold (requireOwnerRole) and settings_read section
// producer_hold.
//
// GET /api/status additionally carries Reason and SetBy for a verified owner
// (producerHoldStatusFor), so the owner's roster can say why producers are
// paused without a second request (hivecommons/hive#26131).
type producerHoldStatus struct {
	Engaged    bool   `json:"engaged"`
	Until      string `json:"until,omitempty"`
	SavedCount int    `json:"saved_count"`
	Reason     string `json:"reason,omitempty"`
	SetBy      string `json:"set_by,omitempty"`
}

// producerHoldRequest is the POST body. Exactly one of for_s, until or neither
// selects the duration ("until released" for neither on a new hold). When Drain
// mode is already engaged, action="hold" is an idempotent no-op unless
// extend=true is set explicitly; with extend=true, omitting both for_s and
// until preserves the existing deadline (pass for_s=0 to clear it to
// unbounded).
type producerHoldRequest struct {
	Action string `json:"action"`
	ForS   *int   `json:"for_s,omitempty"`
	Until  string `json:"until,omitempty"`
	Reason string `json:"reason,omitempty"`
	Via    string `json:"via,omitempty"`
	Extend bool   `json:"extend,omitempty"`
}

func producerHoldStateOf(gov config.GovernorConfig) producerHoldState {
	st := producerHoldState{
		Engaged:    gov.ProducerHold.Engaged,
		Reason:     gov.ProducerHold.Reason,
		SavedCount: gov.ProducerHoldSavedCount(),
		SetBy:      gov.ProducerHold.SetBy,
		Producers:  savedProducerAgents(gov.ProducerHold.Saved),
	}
	if gov.ProducerHold.Until != nil && !gov.ProducerHold.Until.IsZero() {
		st.Until = gov.ProducerHold.Until.UTC().Format(time.RFC3339)
	}
	if gov.ProducerHold.SetAt != nil && !gov.ProducerHold.SetAt.IsZero() {
		st.SetAt = gov.ProducerHold.SetAt.UTC().Format(time.RFC3339)
	}
	return st
}

func producerHoldStateFor(cfg *config.Config) producerHoldState {
	if cfg == nil {
		return producerHoldState{}
	}
	st := producerHoldStateOf(cfg.Governor)
	st.Exempt = cfg.Governor.EffectiveDrainExemptRoles()
	if !st.Engaged {
		st.Producers = producerAgents(cfg)
	}
	return st
}

func producerAgents(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, mode := range cfg.Governor.Modes {
		for agent := range mode.Cadences {
			if drainHoldsAgent(cfg, agent) {
				seen[agent] = true
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for agent := range seen {
		out = append(out, agent)
	}
	sort.Strings(out)
	return out
}

func savedProducerAgents(saved map[string]map[string]config.Cadence) []string {
	if len(saved) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, agents := range saved {
		for agent := range agents {
			seen[agent] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for agent := range seen {
		out = append(out, agent)
	}
	sort.Strings(out)
	return out
}

// liveProducerHoldState returns the reduced active Drain mode summary for
// status payloads, or nil when Drain mode is off. It reads under agentConfigMu
// so hive_status and fleet_status reflect the latest hold or release
// immediately without exposing owner-only metadata (reason, set_by, set_at,
// producers) to non-owner callers.
func (s *Server) liveProducerHoldState() *producerHoldStatus {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()
	if !s.deps.Config.Governor.ProducerHoldEngaged() {
		return nil
	}
	st := producerHoldStateOf(s.deps.Config.Governor)
	return &producerHoldStatus{
		Engaged:    st.Engaged,
		Until:      st.Until,
		SavedCount: st.SavedCount,
	}
}

func producerHoldVia(r *http.Request, bodyVia string) string {
	if strings.EqualFold(strings.TrimSpace(bodyVia), "admin-mcp") || parseStdioBuildFromUserAgent(r.Header.Get("User-Agent")) != "" {
		return "admin-mcp"
	}
	return "dashboard"
}

func sameTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func producerHoldMessage(h config.ProducerHoldConfig) string {
	var until string
	switch {
	case h.Until == nil:
		until = "until you resume"
	default:
		until = "until " + h.Until.UTC().Format("2006-01-02 15:04 MST")
	}
	msg := "Drain mode: every producing agent is paused " + until
	if strings.TrimSpace(h.Reason) != "" {
		msg += " — " + strings.TrimSpace(h.Reason)
	}
	msg += ". Resume restores their saved cadences."
	return msg
}

// handleProducerHoldGet reports the current Drain mode state.
func (s *Server) handleProducerHoldGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	s.agentConfigMu.Lock()
	st := producerHoldStateFor(s.deps.Config)
	s.agentConfigMu.Unlock()
	jsonResponse(w, st)
}

// handleProducerHold engages or releases Drain mode.
func (s *Server) handleProducerHold(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body producerHoldRequest
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	user := requestUser(r)
	via := producerHoldVia(r, body.Via)
	now := time.Now().UTC()

	switch strings.ToLower(strings.TrimSpace(body.Action)) {
	case "hold":
		forS := 0
		if body.ForS != nil {
			forS = *body.ForS
		}
		hasDeadline := body.ForS != nil || strings.TrimSpace(body.Until) != ""
		until, err := producerHoldUntil(now, forS, body.Until)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		st, err := s.producerHoldEngage(until, hasDeadline, body.Extend, sanitizeString(body.Reason), user, via)
		if err != nil {
			jsonError(w, "Drain mode not engaged: "+err.Error(), http.StatusInternalServerError)
			return
		}
		jsonResponse(w, st)
	case "release":
		st, err := s.producerHoldRelease(user, via)
		if err != nil {
			jsonError(w, "Drain mode not released: "+err.Error(), http.StatusInternalServerError)
			return
		}
		jsonResponse(w, st)
	default:
		jsonError(w, `action must be "hold" or "release"`, http.StatusBadRequest)
	}
}

// producerHoldUntil resolves the request's duration. Precedence: an explicit
// RFC3339 until, then for_s seconds, then no expiry.
func producerHoldUntil(now time.Time, forS int, until string) (*time.Time, error) {
	if strings.TrimSpace(until) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(until))
		if err != nil {
			return nil, errors.New("until must be an RFC3339 timestamp")
		}
		if !t.After(now) {
			return nil, errors.New("until must be in the future")
		}
		u := t.UTC()
		return &u, nil
	}
	if forS > 0 {
		u := now.Add(time.Duration(forS) * time.Second)
		return &u, nil
	}
	if forS < 0 {
		return nil, errors.New("for_s must not be negative")
	}
	return nil, nil // until released
}

// producerHoldEngage pauses every producing agent in every mode. A second
// engage while already engaged is an idempotent no-op that returns the current
// state and does NOT overwrite the saved originals unless extend is true. When
// extend is true on an engaged hold, only supplied fields change: an explicit
// deadline (hasDeadline) updates Until (with until==nil clearing the deadline
// when the caller explicitly passed for_s=0) while omitting both for_s and
// until preserves the existing deadline; a non-empty reason updates Reason
// while an empty reason preserves the existing one. An identical update is a
// no-op.
func (s *Server) producerHoldEngage(until *time.Time, hasDeadline, extend bool, reason, user, via string) (producerHoldState, error) {
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	gov := &s.deps.Config.Governor
	now := time.Now().UTC()
	if gov.ProducerHold.Engaged {
		if !extend {
			return producerHoldStateFor(s.deps.Config), nil
		}
		prevHold := gov.ProducerHold
		nextUntil := prevHold.Until
		if hasDeadline {
			nextUntil = until
		}
		nextReason := prevHold.Reason
		if reason != "" {
			nextReason = reason
		}
		if sameTimePtr(prevHold.Until, nextUntil) && prevHold.Reason == nextReason {
			return producerHoldStateFor(s.deps.Config), nil
		}
		gov.ProducerHold.Until = nextUntil
		gov.ProducerHold.Reason = nextReason
		gov.ProducerHold.SetBy = user
		gov.ProducerHold.SetAt = &now

		if _, err := s.saveConfigStrict(); err != nil {
			gov.ProducerHold = prevHold
			if s.logger != nil {
				s.logger.Error("failed to persist config after Drain mode update", "error", err, "via", via)
			}
			return producerHoldStateFor(s.deps.Config), err
		}

		s.AuditLog(user, "producer_hold", auditDetail(
			"engaged", "true",
			"until", producerHoldStateOf(*gov).Until,
			"extended", "true",
			"paused", fmt.Sprintf("%d", gov.ProducerHoldSavedCount()),
			"modes", fmt.Sprintf("%d", len(gov.ProducerHold.Saved)),
			"via", via,
		), "")
		s.refreshAndPersist()
		return producerHoldStateFor(s.deps.Config), nil
	}

	prevHold := gov.ProducerHold
	prevCadences := deepCopyCadences(gov)

	saved := map[string]map[string]config.Cadence{}
	paused := 0
	for modeName, mode := range gov.Modes {
		if mode.Cadences == nil {
			continue
		}
		for agent, cad := range mode.Cadences {
			// Producers only, and never an exempt role
			// (governor.drain_exempt_roles; hivecommons/hive#26131).
			if !drainHoldsAgent(s.deps.Config, agent) {
				continue
			}
			if saved[modeName] == nil {
				saved[modeName] = map[string]config.Cadence{}
			}
			saved[modeName][agent] = cad
			mode.Cadences[agent] = producerHoldActionPause
			gov.ClaimCadenceOwnership(modeName, agent)
			paused++
		}
		gov.Modes[modeName] = mode
	}

	gov.ProducerHold = config.ProducerHoldConfig{
		Engaged: true,
		Until:   until,
		Reason:  reason,
		SetBy:   user,
		SetAt:   &now,
		Saved:   saved,
	}

	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		gov.ProducerHold = prevHold
		if s.logger != nil {
			s.logger.Error("failed to persist config after Drain mode engage", "error", err, "via", via)
		}
		return producerHoldStateFor(s.deps.Config), err
	}

	s.AuditLog(user, "producer_hold", auditDetail(
		"engaged", "true",
		"until", producerHoldStateOf(*gov).Until,
		"paused", fmt.Sprintf("%d", paused),
		"modes", fmt.Sprintf("%d", len(saved)),
		"via", via,
	), "")
	// The change log the Flow panel's hourly entry draws on
	// (hivecommons/hive#28750): drain mode paused each of these producers. A
	// cadence that was already paused was not changed.
	for _, agents := range saved {
		for agent, cad := range agents {
			if cad.IsPaused() {
				continue
			}
			s.flowHistory().NoteChange(autobalance.FlowChange{What: agent, From: string(cad), To: producerHoldActionPause, By: autobalance.FlowChangeByDrain}, now)
		}
	}
	s.refreshAndPersist()
	return producerHoldStateFor(s.deps.Config), nil
}

// producerHoldRelease restores every saved cadence exactly and clears the
// snapshot. A release while not engaged is a no-op. A cadence an operator or
// the balancer changed while the hold was engaged is still restored, and the
// conflict is logged and counted in the audit line.
func (s *Server) producerHoldRelease(user, via string) (producerHoldState, error) {
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	gov := &s.deps.Config.Governor
	if !gov.ProducerHold.Engaged {
		return producerHoldStateFor(s.deps.Config), nil
	}

	prevHold := gov.ProducerHold
	prevCadences := deepCopyCadences(gov)

	restored := 0
	conflicts := 0
	var conflictDesc []string
	// released collects what the restore changed, for the change log.
	var released []autobalance.FlowChange
	for modeName, agents := range prevHold.Saved {
		mode, ok := gov.Modes[modeName]
		if !ok {
			continue
		}
		if mode.Cadences == nil {
			mode.Cadences = map[string]config.Cadence{}
		}
		for agent, savedCadence := range agents {
			cur := mode.Cadences[agent]
			if !cur.IsPaused() && cur != savedCadence {
				conflicts++
				conflictDesc = append(conflictDesc, modeName+"/"+agent+"="+string(cur))
			}
			if cur != savedCadence {
				released = append(released, autobalance.FlowChange{What: agent, From: string(cur), To: string(savedCadence), By: autobalance.FlowChangeByDrain})
			}
			mode.Cadences[agent] = savedCadence
			gov.ClaimCadenceOwnership(modeName, agent)
			restored++
		}
		gov.Modes[modeName] = mode
	}

	gov.ProducerHold = config.ProducerHoldConfig{}

	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		gov.ProducerHold = prevHold
		if s.logger != nil {
			s.logger.Error("failed to persist config after Drain mode release", "error", err, "via", via)
		}
		return producerHoldStateFor(s.deps.Config), err
	}

	sort.Strings(conflictDesc)
	if conflicts > 0 && s.logger != nil {
		s.logger.Warn("Drain mode release overrode cadences edited while paused",
			"conflicts", conflicts, "conflict_cadences", strings.Join(conflictDesc, ","))
	}
	s.AuditLog(user, "producer_release", auditDetail(
		"engaged", "false",
		"restored", fmt.Sprintf("%d", restored),
		"conflicts", fmt.Sprintf("%d", conflicts),
		"via", via,
	), "")
	// The change log (hivecommons/hive#28750): drain mode restored each of
	// these producers' cadences.
	now := time.Now().UTC()
	for _, c := range released {
		s.flowHistory().NoteChange(c, now)
	}
	s.refreshAndPersist()
	return producerHoldStateFor(s.deps.Config), nil
}

// reconcileProducerHold runs on each status assembly: it auto-releases an
// expired hold, pauses producers the hold newly holds (below), and reasserts
// or clears the Drain mode alert. It does no work when the hold is off.
func (s *Server) reconcileProducerHold() {
	if s.deps == nil || s.deps.Config == nil {
		s.ClearSystemAlert(producerHoldAlertID)
		return
	}
	now := time.Now().UTC()
	if s.deps.Config.Governor.ProducerHoldExpired(now) {
		if _, err := s.producerHoldRelease("system", "expired"); err != nil {
			s.logger.Error("failed to auto-release expired Drain mode", "error", err)
		}
	}
	gov := s.deps.Config.Governor
	if !gov.ProducerHoldEngaged() {
		s.ClearSystemAlert(producerHoldAlertID)
		return
	}
	s.pauseNewlyHeldProducers()
	s.AddSystemAlert(producerHoldAlertID, producerHoldAlertSeverity, producerHoldMessage(gov.ProducerHold))
}

// pauseNewlyHeldProducers pauses every producer Drain mode holds whose
// cadence is still running and was not saved when the hold engaged. The
// engage scan runs only on the FIRST engage, so a hold that was already
// engaged when this hive upgraded (or when an operator changed a
// queue_effect or governor.drain_exempt_roles entry) never scanned agents
// that became producers after it: their cadences kept running while every
// Drain gate refused their work, and the roster left them unmarked. Each is
// paused and its cadence saved exactly as an engage saves it, so a release
// restores it and producerHoldSavedRunning marks the row. A cadence that is
// already paused, and an agent already in Saved, are left alone: the first
// was paused before the hold and must stay unmarked, the second may have
// been resumed by hand while the hold was on. It returns the number paused.
func (s *Server) pauseNewlyHeldProducers() int {
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	gov := &s.deps.Config.Governor
	hold := gov.ProducerHold
	now := time.Now().UTC()
	if !gov.ProducerDrainActive(now) {
		return 0
	}

	prevHold := hold
	// hold.Saved is a map shared with prevHold: copy it before the first new
	// entry is added, so the rollback below restores the original by
	// assignment and the failed save leaves no half-updated snapshot behind.
	savedCopy := make(map[string]map[string]config.Cadence, len(hold.Saved))
	for modeName, agents := range hold.Saved {
		cpy := make(map[string]config.Cadence, len(agents))
		for agent, cad := range agents {
			cpy[agent] = cad
		}
		savedCopy[modeName] = cpy
	}
	hold.Saved = savedCopy
	prevCadences := deepCopyCadences(gov)

	paused := 0
	// held collects what this pass paused, for the change log.
	var held []autobalance.FlowChange
	for modeName, mode := range gov.Modes {
		if mode.Cadences == nil {
			continue
		}
		changed := false
		for agent, cad := range mode.Cadences {
			if cad.IsPaused() {
				continue
			}
			if _, saved := hold.Saved[modeName][agent]; saved {
				continue
			}
			if !drainHoldsAgent(s.deps.Config, agent) {
				continue
			}
			// savedCopy is non-nil, but a mode with nothing saved yet has no
			// inner map to write into.
			if hold.Saved[modeName] == nil {
				hold.Saved[modeName] = map[string]config.Cadence{}
			}
			hold.Saved[modeName][agent] = cad
			mode.Cadences[agent] = producerHoldActionPause
			gov.ClaimCadenceOwnership(modeName, agent)
			held = append(held, autobalance.FlowChange{What: agent, From: string(cad), To: producerHoldActionPause, By: autobalance.FlowChangeByDrain})
			paused++
			changed = true
		}
		if changed {
			gov.Modes[modeName] = mode
		}
	}
	if paused == 0 {
		return 0
	}
	gov.ProducerHold = hold

	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		gov.ProducerHold = prevHold
		if s.logger != nil {
			s.logger.Error("failed to persist newly held producer cadences", "error", err)
		}
		return 0
	}

	s.AuditLog("system", "producer_hold", auditDetail(
		"engaged", "true",
		"paused", fmt.Sprintf("%d", paused),
		"modes", fmt.Sprintf("%d", len(hold.Saved)),
		"via", "reconcile",
	), "")
	// The change log (hivecommons/hive#28750): drain mode paused these too,
	// on the reconcile that first saw them.
	for _, c := range held {
		s.flowHistory().NoteChange(c, now)
	}
	s.refreshAndPersist()
	return paused
}

// cloneCadenceOwners deep-copies the governor's cadence ownership markers so a
// failed cadence save can restore them.
func cloneCadenceOwners(owners map[string]map[string]string) map[string]map[string]string {
	if owners == nil {
		return nil
	}
	out := make(map[string]map[string]string, len(owners))
	for mode, agents := range owners {
		out[mode] = maps.Clone(agents)
	}
	return out
}

// deepCopyCadences deep-copies every mode's cadence map so a failed save can
// roll the in-memory config back.
func deepCopyCadences(gov *config.GovernorConfig) map[string]map[string]config.Cadence {
	out := make(map[string]map[string]config.Cadence, len(gov.Modes))
	for modeName, mode := range gov.Modes {
		cpy := make(map[string]config.Cadence, len(mode.Cadences))
		for agent, cad := range mode.Cadences {
			cpy[agent] = cad
		}
		out[modeName] = cpy
	}
	return out
}

func restoreCadences(gov *config.GovernorConfig, snapshot map[string]map[string]config.Cadence) {
	for modeName, cads := range snapshot {
		mode, ok := gov.Modes[modeName]
		if !ok {
			continue
		}
		mode.Cadences = cads
		gov.Modes[modeName] = mode
	}
}
