package dashboard

import (
	"errors"
	"fmt"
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

// producerHoldState is the JSON shape GET/POST /api/producers/hold returns.
type producerHoldState struct {
	Engaged    bool   `json:"engaged"`
	Until      string `json:"until,omitempty"`
	Reason     string `json:"reason,omitempty"`
	SavedCount int    `json:"saved_count"`
}

// producerHoldRequest is the POST body. exactly one of for_s, until or neither
// selects the duration ("until released" for neither).
type producerHoldRequest struct {
	Action string `json:"action"`
	ForS   int    `json:"for_s"`
	Until  string `json:"until"`
	Reason string `json:"reason"`
}

func producerHoldStateOf(gov config.GovernorConfig) producerHoldState {
	st := producerHoldState{
		Engaged:    gov.ProducerHold.Engaged,
		Reason:     gov.ProducerHold.Reason,
		SavedCount: gov.ProducerHoldSavedCount(),
	}
	if gov.ProducerHold.Until != nil {
		st.Until = gov.ProducerHold.Until.UTC().Format(time.RFC3339)
	}
	return st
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
	jsonResponse(w, producerHoldStateOf(s.deps.Config.Governor))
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
	now := time.Now().UTC()

	switch strings.ToLower(strings.TrimSpace(body.Action)) {
	case "hold":
		until, err := producerHoldUntil(now, body.ForS, body.Until)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		st, err := s.producerHoldEngage(until, sanitizeString(body.Reason), user, "dashboard")
		if err != nil {
			jsonError(w, "Drain mode not engaged: "+err.Error(), http.StatusInternalServerError)
			return
		}
		jsonResponse(w, st)
	case "release":
		st, err := s.producerHoldRelease(user, "dashboard")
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
// engage while already engaged is a no-op that returns the current state and
// does NOT overwrite the saved originals.
func (s *Server) producerHoldEngage(until *time.Time, reason, user, via string) (producerHoldState, error) {
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	gov := &s.deps.Config.Governor
	if gov.ProducerHold.Engaged {
		return producerHoldStateOf(*gov), nil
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
			if agentQueueEffect(s.deps.Config, agent) != autobalance.Produces {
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
		Saved:   saved,
	}

	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		gov.ProducerHold = prevHold
		s.logger.Error("failed to persist config after Drain mode engage", "error", err)
		return producerHoldStateOf(*gov), err
	}

	s.AuditLog(user, "producer_hold", auditDetail(
		"engaged", "true",
		"until", producerHoldStateOf(*gov).Until,
		"paused", fmt.Sprintf("%d", paused),
		"modes", fmt.Sprintf("%d", len(saved)),
		"via", via,
	), "")
	s.refreshAndPersist()
	return producerHoldStateOf(*gov), nil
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
		return producerHoldStateOf(*gov), nil
	}

	prevHold := gov.ProducerHold
	prevCadences := deepCopyCadences(gov)

	restored := 0
	conflicts := 0
	var conflictDesc []string
	for modeName, agents := range prevHold.Saved {
		mode, ok := gov.Modes[modeName]
		if !ok {
			continue
		}
		if mode.Cadences == nil {
			mode.Cadences = map[string]config.Cadence{}
		}
		for agent, savedCadence := range agents {
			if cur := mode.Cadences[agent]; !cur.IsPaused() && cur != savedCadence {
				conflicts++
				conflictDesc = append(conflictDesc, modeName+"/"+agent+"="+string(cur))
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
		s.logger.Error("failed to persist config after Drain mode release", "error", err, "via", via)
		return producerHoldStateOf(*gov), err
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
	s.refreshAndPersist()
	return producerHoldStateOf(*gov), nil
}

// reconcileProducerHold runs on each status assembly: it auto-releases an
// expired hold and reasserts or clears the Drain mode alert. It does no work
// when the hold is off.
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
	s.AddSystemAlert(producerHoldAlertID, producerHoldAlertSeverity, producerHoldMessage(gov.ProducerHold))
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
