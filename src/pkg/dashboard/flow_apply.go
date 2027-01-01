package dashboard

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// The Flow panel's Apply with one click, its change log and undo
// (hivecommons/hive#28692, plan step 2). The rules that pick what to change
// are pkg/autobalance's; this file is the owner's click on them. The alert's
// older Apply path (hivecommons/hive#22459) shares the route: an id names
// either adviser, and both record what they moved in the change log
// (pkg/autobalance/flow_changes.go) so it can be undone.

// registerFlowBalanceRoutes serves the balancer's routes: the outstanding
// suggestion or advice, and the owner's Apply and Undo on them.
func (s *Server) registerFlowBalanceRoutes() {
	s.mux.HandleFunc("GET /api/flow-balance", s.handleFlowBalanceGet)
	s.mux.HandleFunc("POST /api/flow-balance/apply", s.handleFlowBalanceApply)
	s.mux.HandleFunc("POST /api/flow-balance/undo", s.handleFlowBalanceUndo)
}

// rememberAdvice keeps the Flow panel's advice for Apply, and forgets one
// with nothing to apply: an id the hive no longer remembers is stale.
func (st *flowBalanceState) rememberAdvice(a *autobalance.FlowAdvice) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.advice = a
}

// adviceByID is the remembered advice with that id, or nil.
func (st *flowBalanceState) adviceByID(id string) *autobalance.FlowAdvice {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.advice != nil && st.advice.ID == id {
		return st.advice
	}
	return nil
}

// handleFlowBalanceApply applies one suggestion or one Flow panel advice,
// whichever the id names. A stale id is refused with 409 and the current
// suggestion so the caller can re-render instead of applying an out-of-date
// plan. Every applied change is recorded in the panel's change log with who,
// what, from, to and why, so it can be undone (plan step 2).
func (s *Server) handleFlowBalanceApply(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		jsonError(w, "id is required", http.StatusBadRequest)
		return
	}

	// The change log loads with the flow history; undo and the record the
	// response carries read it.
	s.flowHistory()
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	// The id names either the alert's suggestion or the Flow panel's advice.
	var changes []autobalance.Change
	why, source := "", ""
	cur := s.flowBalance.currentSuggestion()
	if cur != nil && cur.ID == id {
		changes, why, source = cur.Changes, flowBalanceMessage(cur), cur.ID
	} else if advice := s.flowBalance.adviceByID(id); advice != nil {
		changes, why, source = advice.Changes, advice.Line, advice.ID
	} else if cur == nil {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{"ok": false, "error": "no current suggestion", "none": true})
		return
	} else {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"error":      "suggestion is stale",
			"suggestion": cur,
		})
		return
	}
	if len(changes) == 0 {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"error":      "suggestion has no cadence changes",
			"suggestion": cur,
		})
		return
	}

	gov := &s.deps.Config.Governor
	prevCadences := deepCopyCadences(gov)
	applied := writeCadenceChanges(gov, changes)

	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		s.logger.Error("failed to persist config after flow-balance apply", "error", err)
		jsonError(w, "flow-balance changes not applied: "+err.Error(), http.StatusInternalServerError)
		return
	}

	now := time.Now().UTC()
	// The hourly record (hivecommons/hive#28750): the hive moved these, the
	// owner applied its plan. A change that moved nothing records nothing.
	for _, c := range applied {
		if c.From != c.To {
			s.flowHistory().NoteChange(autobalance.FlowChange{What: c.Agent, From: c.From, To: c.To, By: autobalance.FlowChangeByHive}, now)
		}
	}
	if cur != nil {
		s.flowBalance.clearCurrent(now, cur.Fingerprint)
	} else {
		// The advice was applied; forget it, so a second click before the
		// next board build cannot move the same producers again.
		s.flowBalance.rememberAdvice(nil)
	}
	s.ClearSystemAlert(flowBalanceAlertID)
	entry := autobalance.FlowChangeEntry{
		ID: source + "." + fmt.Sprintf("%d", now.Unix()), At: now, Who: requestUser(r), Why: why, Changes: applied,
	}
	s.flow.changes.Record(entry)
	s.auditFromRequest(r, "flow_balance_apply", auditDetail(
		"suggestion", source,
		"changes", fmt.Sprintf("%d", len(applied)),
		"actors", cadenceActors(applied),
	), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"ok": true, "applied": len(applied), "change": entry})
}

// writeCadenceChanges writes the changes into the governor's cadences and
// returns the ones it wrote, each stamped with what the write replaced so undo
// puts that back (hivecommons/hive#28750): the plan's own From is what it saw
// when the plan was built, not what the apply moved. The owner's Apply and
// Auto share this write (flow_apply.go, flow_auto.go) so the two cannot drift.
func writeCadenceChanges(gov *config.GovernorConfig, changes []autobalance.Change) []autobalance.Change {
	applied := []autobalance.Change{}
	for _, c := range changes {
		mode, ok := gov.Modes[c.Mode]
		if !ok {
			continue
		}
		if mode.Cadences == nil {
			mode.Cadences = map[string]config.Cadence{}
		}
		c.From = string(mode.Cadences[c.Agent])
		mode.Cadences[c.Agent] = config.Cadence(c.To)
		gov.ClaimCadenceOwnership(c.Mode, c.Agent)
		gov.Modes[c.Mode] = mode
		applied = append(applied, c)
	}
	return applied
}

// handleFlowBalanceUndo puts back what one applied change moved. It is
// refused with 409 when somebody changed a value since, or the entry was
// already undone: undoing onto a value somebody else set would quietly
// discard their change.
func (s *Server) handleFlowBalanceUndo(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		jsonError(w, "id is required", http.StatusBadRequest)
		return
	}

	s.flowHistory()
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	entry, ok := s.flow.changes.Entry(id)
	if !ok {
		jsonError(w, "no such change", http.StatusNotFound)
		return
	}
	if entry.Undone {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{"ok": false, "error": "this change was already undone"})
		return
	}
	gov := &s.deps.Config.Governor
	reviewers := &s.deps.Config.Review.Reviewers.Autoscale
	for _, c := range entry.Changes {
		if c.Mode == autobalance.FlowReviewersMode {
			// Reviewer capacity Auto moved (flow_auto_reviewers.go).
			if why := flowUndoReviewersRefused(*reviewers, c); why != "" {
				jsonStatusResponse(w, http.StatusConflict, map[string]any{"ok": false, "error": why})
				return
			}
			continue
		}
		mode, ok := gov.Modes[c.Mode]
		if !ok {
			jsonStatusResponse(w, http.StatusConflict, map[string]any{"ok": false, "error": undoRefused(c, "")})
			return
		}
		if got := mode.Cadences[c.Agent]; got != config.Cadence(c.To) {
			jsonStatusResponse(w, http.StatusConflict, map[string]any{"ok": false, "error": undoRefused(c, string(got))})
			return
		}
	}

	prevCadences := deepCopyCadences(gov)
	prevAdded := reviewers.FlowAdded
	undone := 0
	for _, c := range entry.Changes {
		if c.Mode == autobalance.FlowReviewersMode {
			flowUndoReviewers(reviewers, c)
			undone++
			continue
		}
		mode := gov.Modes[c.Mode]
		mode.Cadences[c.Agent] = config.Cadence(c.From)
		gov.ClaimCadenceOwnership(c.Mode, c.Agent)
		gov.Modes[c.Mode] = mode
		undone++
	}
	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		reviewers.FlowAdded = prevAdded
		s.logger.Error("failed to persist config after flow-balance undo", "error", err)
		jsonError(w, "flow-balance undo not applied: "+err.Error(), http.StatusInternalServerError)
		return
	}

	now := time.Now().UTC()
	// The hourly record (hivecommons/hive#28750): an undo is a change too,
	// the owner's, putting each value back where the plan found it.
	for _, c := range entry.Changes {
		if c.To == c.From {
			continue
		}
		what := c.Agent
		if c.Mode == autobalance.FlowReviewersMode {
			what = flowReviewersWhat
		}
		s.flowHistory().NoteChange(autobalance.FlowChange{What: what, From: c.To, To: c.From, By: autobalance.FlowChangeByOwner}, now)
	}
	s.flow.changes.MarkUndone(id, requestUser(r), now)
	s.auditFromRequest(r, "flow_balance_undo", auditDetail(
		"change", entry.ID,
		"changes", fmt.Sprintf("%d", undone),
		"actors", cadenceActors(entry.Changes),
	), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"ok": true, "undone": undone})
}

// undoRefused says why an undo did not happen: the value somebody would get
// back is not the one the change left behind. current is "" when the mode no
// longer has the entry at all. The panel frames these words with "Not
// undone: ", so they do not say it themselves.
func undoRefused(c autobalance.Change, current string) string {
	if current == "" {
		return fmt.Sprintf("%s no longer has a cadence for %s, so somebody changed it since", c.Mode, c.Agent)
	}
	return fmt.Sprintf("%s runs %s in %s now, not %s, so somebody changed it since", c.Agent, current, c.Mode, c.To)
}

// cadenceActors names the agents a set of changes touches, for the audit line.
func cadenceActors(changes []autobalance.Change) string {
	names := make([]string, 0, len(changes))
	for _, c := range changes {
		names = append(names, c.Agent)
	}
	return strings.Join(names, ",")
}
