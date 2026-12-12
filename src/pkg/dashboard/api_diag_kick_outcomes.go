package dashboard

import (
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/logread"
	"github.com/hivecommons/hive/pkg/adminmcp"
)

// Kick outcome diagnostic read (hivecommons/hive#23122).
//
// GET /api/diag/kick-outcomes wraps GET /api/kick-outcomes as the caller, so
// the wrapped endpoint's role rule decides who sees detail: any authenticated
// role gets the one-line summary, owner and read-write get trigger, times,
// PR/branch/sha, refusal code and the quoted stand-down/refusal text. It adds
// the two selections the endpoint has no parameter for: every configured
// agent in one agent role (role), and an outcome-kind and time filter
// (outcome, since), plus a count per outcome kind for the selection. The
// wrapped endpoint is unchanged, and no raw terminal text is read.

const diagKickOutcomesRead = "kick_outcomes"

// kickOutcomeFilter narrows a selection by derived outcome kind and by the
// time the outcome happened (the View's at).
type kickOutcomeFilter struct {
	kind  string
	since time.Time
}

func (f kickOutcomeFilter) active() bool { return f.kind != "" || !f.since.IsZero() }

func (f kickOutcomeFilter) keep(entry any) bool {
	m, ok := entry.(map[string]any)
	if !ok {
		return false
	}
	if f.kind != "" {
		kind, _ := m["kind"].(string)
		if kind != f.kind {
			return false
		}
	}
	if f.since.IsZero() {
		return true
	}
	at, ok := m["at"].(string)
	if !ok {
		return false
	}
	t, err := time.Parse(time.RFC3339, at)
	return err == nil && !t.Before(f.since)
}

func filterKickOutcomes(entries []any, f kickOutcomeFilter) []any {
	out := make([]any, 0, len(entries))
	for _, entry := range entries {
		if f.keep(entry) {
			out = append(out, entry)
		}
	}
	return out
}

// kickOutcomeCounts counts the selection by outcome kind. Every kind the
// record derives is present, zero included, so a share is readable without
// paging; an unknown kind is counted under its own name.
func kickOutcomeCounts(entries []any) map[string]int {
	counts := make(map[string]int, len(adminmcp.KickOutcomeKinds))
	for _, kind := range adminmcp.KickOutcomeKinds {
		counts[kind] = 0
	}
	for _, entry := range entries {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if kind, _ := m["kind"].(string); kind != "" {
			counts[kind]++
		}
	}
	return counts
}

// kickOutcomeResult is the common envelope of every kick-outcome diagnostic
// read, matching the other JSON diagnostic reads.
func kickOutcomeResult(bytesTotal int) map[string]any {
	return map[string]any{
		"type": diagKickOutcomesRead, "read": diagKickOutcomesRead,
		"untrusted_content": diagUntrustedMarker,
		"bytes_total":       bytesTotal, "truncated": false, "trimmed": []diagTrim{},
		"result_byte_cap": adminmcp.DiagResultByteCap,
	}
}

func (s *Server) handleDiagKickOutcomes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	agent := strings.TrimSpace(q.Get("agent"))
	role := strings.TrimSpace(q.Get("role"))
	if agent != "" && role != "" {
		jsonError(w, "use either agent or role, not both", http.StatusBadRequest)
		return
	}
	kind := strings.TrimSpace(q.Get("outcome"))
	if kind != "" && !adminmcp.ValidKickOutcomeKind(kind) {
		jsonError(w, "outcome must be one of "+strings.Join(adminmcp.KickOutcomeKinds, ", "), http.StatusBadRequest)
		return
	}
	sinceRaw := strings.TrimSpace(q.Get("since"))
	since, err := adminmcp.ParseKickOutcomesSince(sinceRaw, time.Now())
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	filter := kickOutcomeFilter{kind: kind, since: since}
	secrets := s.diagSecrets()
	redactions := map[string]int{}
	switch {
	case role != "":
		s.serveDiagKickOutcomesRole(w, r, role, sinceRaw, filter, secrets, redactions)
	case agent != "":
		s.serveDiagKickOutcomesAgent(w, r, agent, sinceRaw, filter, secrets, redactions)
	default:
		s.serveDiagKickOutcomesLatest(w, r, sinceRaw, filter, secrets, redactions)
	}
}

// serveDiagKickOutcomesLatest answers the no-filter selection: every agent's
// latest kick as the endpoint's one-line summary.
func (s *Server) serveDiagKickOutcomesLatest(w http.ResponseWriter, r *http.Request, sinceRaw string, filter kickOutcomeFilter, secrets *logread.SecretScrubber, redactions map[string]int) {
	rec := s.diagInner(r, "/api/kick-outcomes", nil)
	if rec.Code != http.StatusOK {
		diagRefuse(w, diagKickOutcomesRead, rec.Code)
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		jsonError(w, diagKickOutcomesRead+": the dashboard endpoint answered with unreadable JSON", http.StatusBadGateway)
		return
	}
	payload = scrubDiagJSON(payload, secrets, redactions).(map[string]any)
	agents, _ := payload["agents"].(map[string]any)
	selected := make(map[string]any, len(agents))
	entries := make([]any, 0, len(agents))
	for name, entry := range agents {
		if filter.keep(entry) {
			selected[name] = entry
			entries = append(entries, entry)
		}
	}
	res := kickOutcomeResult(rec.Body.Len())
	for k, v := range kickOutcomeFilterFields(filter, sinceRaw) {
		res[k] = v
	}
	res["detail"] = payload["detail"]
	res["agents"] = selected
	res["counts"] = kickOutcomeCounts(entries)
	res["total"] = len(entries)
	res["redactions"] = logread.RedactionList(redactions)
	if diagExcess(res) > 0 {
		fitKickOutcomeLatest(res)
	}
	diagWriteJSON(w, res)
}

// serveDiagKickOutcomesAgent answers one agent's last kicks (or a read-only
// caller's latest one-line summary) through the same endpoint.
func (s *Server) serveDiagKickOutcomesAgent(w http.ResponseWriter, r *http.Request, agent, sinceRaw string, filter kickOutcomeFilter, secrets *logread.SecretScrubber, redactions map[string]int) {
	rec := s.diagInner(r, "/api/kick-outcomes", url.Values{"agent": {agent}})
	if rec.Code != http.StatusOK {
		diagRefuse(w, diagKickOutcomesRead, rec.Code)
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		jsonError(w, diagKickOutcomesRead+": the dashboard endpoint answered with unreadable JSON", http.StatusBadGateway)
		return
	}
	payload = scrubDiagJSON(payload, secrets, redactions).(map[string]any)
	res := kickOutcomeResult(rec.Body.Len())
	for k, v := range kickOutcomeFilterFields(filter, sinceRaw) {
		res[k] = v
	}
	res["detail"] = payload["detail"]
	res["agent"] = payload["agent"]
	entries := []any{}
	if detail, _ := payload["detail"].(bool); detail {
		kicks, _ := payload["kicks"].([]any)
		entries = filterKickOutcomes(kicks, filter)
		res["kicks"] = entries
	} else if latest, ok := payload["latest"]; ok && filter.keep(latest) {
		entries = append(entries, latest)
		res["latest"] = latest
	}
	res["counts"] = kickOutcomeCounts(entries)
	res["total"] = len(entries)
	res["redactions"] = logread.RedactionList(redactions)
	diagWriteJSON(w, res)
}

// serveDiagKickOutcomesRole answers every configured agent in one agent
// role. Each agent is read through the same endpoint as the caller, so the
// role rule still applies; read-only callers get each agent's latest summary.
func (s *Server) serveDiagKickOutcomesRole(w http.ResponseWriter, r *http.Request, role, sinceRaw string, filter kickOutcomeFilter, secrets *logread.SecretScrubber, redactions map[string]int) {
	names := s.kickOutcomeRoleAgents(role)
	agents := make([]any, 0, len(names))
	entries := []any{}
	bytesTotal := 0
	for _, name := range names {
		rec := s.diagInner(r, "/api/kick-outcomes", url.Values{"agent": {name}})
		if rec.Code != http.StatusOK {
			diagRefuse(w, diagKickOutcomesRead, rec.Code)
			return
		}
		bytesTotal += rec.Body.Len()
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			jsonError(w, diagKickOutcomesRead+": the dashboard endpoint answered with unreadable JSON", http.StatusBadGateway)
			return
		}
		payload = scrubDiagJSON(payload, secrets, redactions).(map[string]any)
		detail, _ := payload["detail"].(bool)
		item := map[string]any{"agent": name, "role": role, "detail": detail}
		agentEntries := []any{}
		if detail {
			kicks, _ := payload["kicks"].([]any)
			agentEntries = filterKickOutcomes(kicks, filter)
			item["kicks"] = agentEntries
		} else if latest, ok := payload["latest"]; ok && filter.keep(latest) {
			agentEntries = append(agentEntries, latest)
			item["latest"] = latest
		}
		// With a filter, an agent with nothing selected is noise; without
		// one, the whole role is listed so a fleet-wide pattern is visible.
		if filter.active() && len(agentEntries) == 0 {
			continue
		}
		agents = append(agents, item)
		entries = append(entries, agentEntries...)
	}
	res := kickOutcomeResult(bytesTotal)
	for k, v := range kickOutcomeFilterFields(filter, sinceRaw) {
		res[k] = v
	}
	res["role"] = role
	res["agents"] = agents
	res["agent_count"] = len(agents)
	res["redactions"] = logread.RedactionList(redactions)
	setKickOutcomeSelection(res, agents)
	before, beforeAgents := len(entries), len(agents)
	if diagExcess(res) > 0 {
		fitRoleKickOutcomes(res)
		var trims []diagTrim
		if kept := res["total"].(int); kept < before {
			trims = append(trims, diagTrim{Field: "agents[].kicks", Unit: "entries", Total: before, Kept: kept})
		}
		if kept := res["agent_count"].(int); kept < beforeAgents {
			trims = append(trims, diagTrim{Field: "agents", Unit: "entries", Total: beforeAgents, Kept: kept})
		}
		if len(trims) > 0 {
			res["trimmed"] = trims
			res["truncated"] = true
		}
	}
	diagWriteJSON(w, res)
}

// setKickOutcomeSelection counts the kicks a role read kept, after any
// trimming, so counts and total always describe what the result carries.
func setKickOutcomeSelection(res map[string]any, agents []any) {
	entries := []any{}
	for _, a := range agents {
		m, _ := a.(map[string]any)
		kicks, _ := m["kicks"].([]any)
		entries = append(entries, kicks...)
		if latest, ok := m["latest"]; ok {
			entries = append(entries, latest)
		}
	}
	res["counts"] = kickOutcomeCounts(entries)
	res["total"] = len(entries)
}

// kickOutcomeRoleAgents is every configured agent whose effective agent role
// (the configured role, or the agent name when unset) is role, sorted by name.
func (s *Server) kickOutcomeRoleAgents(role string) []string {
	if s.deps == nil || s.deps.Config == nil {
		return nil
	}
	var names []string
	for name, cfg := range s.deps.Config.Agents {
		agentRole := strings.TrimSpace(cfg.Role)
		if agentRole == "" {
			agentRole = name
		}
		if strings.EqualFold(agentRole, role) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func kickOutcomeFilterFields(filter kickOutcomeFilter, sinceRaw string) map[string]any {
	fields := map[string]any{}
	if filter.kind != "" {
		fields["outcome"] = filter.kind
	}
	if !filter.since.IsZero() {
		fields["since"] = sinceRaw
	}
	return fields
}

// fitKickOutcomeLatest bounds the no-filter selection under the result cap:
// the oldest agent's one-line summary is dropped first. Every entry is a
// single short summary, so this only fires on an unusually large fleet.
func fitKickOutcomeLatest(res map[string]any) {
	agents, _ := res["agents"].(map[string]any)
	names := make([]string, 0, len(agents))
	for name := range agents {
		names = append(names, name)
	}
	total := len(names)
	// Oldest outcome first, then name so the same result is cut the same
	// way on every call.
	sort.Slice(names, func(i, j int) bool {
		return kickOutcomeAt(agents[names[i]]) < kickOutcomeAt(agents[names[j]]) ||
			(kickOutcomeAt(agents[names[i]]) == kickOutcomeAt(agents[names[j]]) && names[i] < names[j])
	})
	for _, name := range names {
		if diagExcess(res) <= 0 {
			break
		}
		delete(agents, name)
		entries := make([]any, 0, len(agents))
		for _, entry := range agents {
			entries = append(entries, entry)
		}
		res["counts"] = kickOutcomeCounts(entries)
		res["total"] = len(agents)
		res["trimmed"] = []diagTrim{{Field: "agents", Unit: "entries", Total: total, Kept: len(agents)}}
		res["truncated"] = true
	}
}

// kickOutcomeAt is the RFC3339 time an entry's outcome happened, or "" when
// the entry has none: such an entry sorts first and is dropped first.
func kickOutcomeAt(entry any) string {
	m, _ := entry.(map[string]any)
	at, _ := m["at"].(string)
	return at
}

// fitRoleKickOutcomes bounds a role read under the result cap. The oldest
// kick is dropped from the agent holding the most kicks first, keeping every
// agent's latest kick longest; if that is not enough (a read-only role read
// carries one latest summary per agent), the last agents are dropped.
func fitRoleKickOutcomes(res map[string]any) {
	agents, _ := res["agents"].([]any)
	for round := 0; round < diagMaxFitRounds && diagExcess(res) > 0; round++ {
		best, bestLen := -1, 0
		for i, entry := range agents {
			m, _ := entry.(map[string]any)
			kicks, _ := m["kicks"].([]any)
			if len(kicks) > bestLen {
				best, bestLen = i, len(kicks)
			}
		}
		if best < 0 {
			break
		}
		m, _ := agents[best].(map[string]any)
		kicks, _ := m["kicks"].([]any)
		m["kicks"] = kicks[:len(kicks)-1]
		setKickOutcomeSelection(res, agents)
	}
	for len(agents) > 0 && diagExcess(res) > 0 {
		agents = agents[:len(agents)-1]
		res["agents"] = agents
		res["agent_count"] = len(agents)
		setKickOutcomeSelection(res, agents)
	}
}
