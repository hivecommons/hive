package dashboard

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// The deterministic auto-balancer (hivecommons/hive#22459). The rules and the
// noise controls live in pkg/autobalance; this file wires them to dashboard
// state: it builds an autobalance.Input from the status payload and the
// governor config, surfaces at most one suggestion as the "flow-balance"
// system alert, and applies a suggestion only when a person clicks Apply.
//
// Last-suggestion memory is in-process only. A restart forgets the last
// fingerprint and interval, so the balancer may speak once on the next
// assembly; that is harmless (the suggestion is advisory and Apply is manual)
// and avoids a config write on every evaluation.

const flowBalanceAlertID = "flow-balance"

// flowBalanceState is the balancer's in-memory memory of what it last said.
type flowBalanceState struct {
	mu      sync.Mutex
	lastAt  time.Time
	lastFP  string
	current *autobalance.Suggestion
}

func (st *flowBalanceState) gates() (time.Time, string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.lastAt, st.lastFP
}

func (st *flowBalanceState) remember(s *autobalance.Suggestion) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if s != nil {
		st.current = s
		st.lastAt = s.At
		st.lastFP = s.Fingerprint
	}
}

func (st *flowBalanceState) currentSuggestion() *autobalance.Suggestion {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.current
}

// settle drops an outstanding suggestion the state no longer warrants and
// remembers the quiet state's fingerprint, so a return to the old state is a
// change the balancer may speak about again. The interval clock is kept: it
// spaces suggestions, and clearing one is not a suggestion.
func (st *flowBalanceState) settle(fp string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.current = nil
	st.lastFP = fp
}

// clearCurrent drops the outstanding suggestion after it was applied.
func (st *flowBalanceState) clearCurrent(at time.Time, fp string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.current = nil
	st.lastAt = at
	st.lastFP = fp
}

func flowBalanceMessage(s *autobalance.Suggestion) string {
	if s == nil {
		return ""
	}
	// The balancer writes the short, user-facing sentence. It states the same
	// queue quantity the rules tested and names only lanes safe to pause.
	if s.Summary != "" {
		return s.Summary
	}
	var b strings.Builder
	b.WriteString("Flow balance suggests cadence changes")
	if len(s.Reasons) > 0 {
		b.WriteString(" (" + strings.Join(s.Reasons, "; ") + ")")
	}
	b.WriteString(": ")
	parts := make([]string, 0, len(s.Changes))
	for _, c := range s.Changes {
		if c.To == "pause" {
			parts = append(parts, "pause "+c.Agent+" in "+c.Mode)
		} else {
			parts = append(parts, "set "+c.Agent+" to "+c.To+" in "+c.Mode)
		}
	}
	b.WriteString(strings.Join(parts, ", "))
	b.WriteString(".")
	return b.String()
}

// reconcileFlowBalance evaluates the balancer for this snapshot and reasserts
// or clears the flow-balance alert. It is pure over already-collected state and
// never writes config.
func (s *Server) reconcileFlowBalance(status *StatusPayload) {
	if s.deps == nil || s.deps.Config == nil {
		s.ClearSystemAlert(flowBalanceAlertID)
		return
	}
	gov := s.deps.Config.Governor
	if !gov.FlowBalanceEnabled() {
		s.ClearSystemAlert(flowBalanceAlertID)
		return
	}

	in := s.flowBalanceInput(status)
	in.LastSuggestedAt, in.LastFingerprint = s.flowBalance.gates()
	res := autobalance.EvaluateResult(in)
	switch res.Outcome {
	case autobalance.OutcomeSuggested:
		s.flowBalance.remember(res.Suggestion)
	case autobalance.OutcomeNothing:
		// The noise controls passed and the state warrants nothing, so an
		// outstanding suggestion is stale: without this the alert kept
		// stating old counts until a new suggestion replaced it
		// (hivecommons/hive#23478). The fingerprint and interval silences
		// still keep the current suggestion.
		s.flowBalance.settle(res.Fingerprint)
	}

	if cur := s.flowBalance.currentSuggestion(); cur != nil {
		s.AddSystemAlert(flowBalanceAlertID, "warning", flowBalanceMessage(cur))
		// A suggestion with no cadence changes (for example "drain lanes are
		// the bottleneck") is advisory prose only: no Apply button and no id. Clear
		// any id left by an earlier change suggestion.
		if len(cur.Changes) > 0 {
			s.SetSystemAlertFlowBalanceID(flowBalanceAlertID, cur.ID)
		} else {
			s.SetSystemAlertFlowBalanceID(flowBalanceAlertID, "")
		}
		return
	}
	s.ClearSystemAlert(flowBalanceAlertID)
}

// flowBalanceInput builds the balancer's view of the hive from the status
// payload and governor config.
func (s *Server) flowBalanceInput(status *StatusPayload) autobalance.Input {
	gov := s.deps.Config.Governor

	// The governor's thresholds apply to the ACTIONABLE queue
	// (Governor.Issues + Governor.PRs), so that is the depth flow balance
	// tests and the number every alert states. OpenItems.Total is broader
	// (held, blocked and outside items included) and would not compare like
	// with like.
	depth := status.Governor.Issues + status.Governor.PRs
	if depth == 0 {
		depth = status.OpenItems.Buckets.Actionable.Issues + status.OpenItems.Buckets.Actionable.PRs
	}
	if depth == 0 {
		depth = status.OpenItems.Total
	}
	// The decision count uses the same units on both sides: your-turn items
	// (issues + PRs) over all open items (issues + PRs). Pairing an
	// issues-and-PRs numerator with an issues-only denominator is what
	// produced impossible shares above 100 percent.
	openItems := status.OpenItems.Issues + status.OpenItems.PRs
	if openItems == 0 {
		openItems = status.OpenItems.Total
	}
	// The assembled status payload does not carry YourTurn: it is set only on
	// the per-response copy in statusWithOverviewBands. Compute it the same
	// way here, on a copy of the rows because computeCriticalPath writes
	// CriticalPath and YourTurn onto the rows it is given. Without this the
	// decision bottleneck could never fire (hivecommons/hive#23478).
	yt := status.YourTurn
	if yt == nil && len(status.Repos) > 0 {
		yt = computeCriticalPath(append([]FrontendRepo(nil), status.Repos...))
	}
	needsHuman := 0
	if yt != nil {
		needsHuman = yt.Issues + yt.PRs
	}
	// Drain work is counted in the same bucket family as BlockedPRs. The
	// governor's PR count is every open, non-held PR, including the ones
	// waiting on a person, so it overstated drain work and named the drain
	// lanes as the bottleneck while PRs waited on a decision. It is only a
	// fallback for a snapshot without bucket counts.
	actionablePRs := status.OpenItems.Buckets.Actionable.PRs
	if actionablePRs == 0 {
		actionablePRs = status.Governor.PRs
	}

	cadences := governorCadenceMap(gov)
	return autobalance.Input{
		Depth:          depth,
		OpenItems:      openItems,
		NeedsHuman:     needsHuman,
		ActionablePRs:  actionablePRs,
		BlockedPRs:     status.OpenItems.Buckets.Blocked.PRs,
		SurgeThreshold: effectiveModeThreshold(s.deps.Config, "surge", status.Governor.Thresholds.Surge),
		BusyThreshold:  effectiveModeThreshold(s.deps.Config, "busy", status.Governor.Thresholds.Busy),
		QuietThreshold: effectiveModeThreshold(s.deps.Config, "quiet", status.Governor.Thresholds.Quiet),
		SurgeMode:      "surge",
		BusyMode:       "busy",
		Cadences:       cadences,
		Effects:        queueEffectsFor(s.deps.Config, cadences),
		Now:            time.Now().UTC(),
		Interval:       gov.FlowBalanceInterval(),
	}
}

// effectiveModeThreshold returns the threshold the governor ladders on for a
// mode: the repo-count-scaled effective value, computed the same way
// /api/governor reports it (hivecommons/hive#22673). The status payload value
// is only a fallback for a mode the config cannot resolve.
func effectiveModeThreshold(cfg *config.Config, mode string, fallback int) int {
	repoCount := cfg.Project.RepoCount()
	if cfg.Governor.CadenceScopeMode() == config.CadenceScopePerRepo {
		repoCount = 1
	}
	if n := cfg.Governor.EffectiveThreshold(mode, repoCount); n > 0 {
		return n
	}
	return fallback
}

// queueEffectsFor resolves the queue effect of every agent in cads the way
// /api/status reports it, so a configured queue_effect (hivecommons/hive#22460)
// moves an agent between the balancer's classes.
func queueEffectsFor(cfg *config.Config, cads map[string]map[string]string) map[string]autobalance.Effect {
	out := make(map[string]autobalance.Effect, len(cads))
	for agent := range cads {
		out[agent] = agentQueueEffect(cfg, agent)
	}
	return out
}

// governorCadenceMap flattens the governor's per-mode cadences into the
// agent -> mode -> cadence shape the balancer reads.
func governorCadenceMap(gov config.GovernorConfig) map[string]map[string]string {
	out := map[string]map[string]string{}
	for modeName, mode := range gov.Modes {
		for agent, cad := range mode.Cadences {
			if out[agent] == nil {
				out[agent] = map[string]string{}
			}
			out[agent][modeName] = string(cad)
		}
	}
	return out
}

// handleFlowBalanceGet returns the outstanding suggestion, or {"none":true}.
func (s *Server) handleFlowBalanceGet(w http.ResponseWriter, r *http.Request) {
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	cur := s.flowBalance.currentSuggestion()
	if cur == nil {
		jsonResponse(w, map[string]bool{"none": true})
		return
	}
	jsonResponse(w, cur)
}

// handleFlowBalanceApply applies one suggestion. A stale id is refused with 409
// and the current suggestion so the caller can re-render instead of applying an
// out-of-date plan.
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

	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	cur := s.flowBalance.currentSuggestion()
	if cur == nil {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{"ok": false, "error": "no current suggestion", "none": true})
		return
	}
	if cur.ID != id {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"error":      "suggestion is stale",
			"suggestion": cur,
		})
		return
	}
	if len(cur.Changes) == 0 {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"error":      "suggestion has no cadence changes",
			"suggestion": cur,
		})
		return
	}

	gov := &s.deps.Config.Governor
	prevCadences := deepCopyCadences(gov)
	applied := 0
	for _, c := range cur.Changes {
		mode, ok := gov.Modes[c.Mode]
		if !ok {
			continue
		}
		if mode.Cadences == nil {
			mode.Cadences = map[string]config.Cadence{}
		}
		mode.Cadences[c.Agent] = config.Cadence(c.To)
		gov.ClaimCadenceOwnership(c.Mode, c.Agent)
		gov.Modes[c.Mode] = mode
		applied++
	}

	if _, err := s.saveConfigStrict(); err != nil {
		restoreCadences(gov, prevCadences)
		s.logger.Error("failed to persist config after flow-balance apply", "error", err)
		jsonError(w, "flow-balance changes not applied: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.flowBalance.clearCurrent(time.Now().UTC(), cur.Fingerprint)
	s.ClearSystemAlert(flowBalanceAlertID)
	s.auditFromRequest(r, "flow_balance_apply", auditDetail(
		"suggestion", cur.ID,
		"changes", fmt.Sprintf("%d", applied),
		"actors", suggestionActors(cur),
	), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"ok": true, "applied": applied})
}

// suggestionActors names the agents a suggestion touches, for the audit line.
func suggestionActors(s *autobalance.Suggestion) string {
	names := make([]string, 0, len(s.Changes))
	for _, c := range s.Changes {
		names = append(names, c.Agent)
	}
	return strings.Join(names, ",")
}
