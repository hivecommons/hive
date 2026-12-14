package tokens

import (
	"sort"
	"strings"
)

// Subagent attribution in the usage timeline (hivecommons/hive#21084).
//
// Claude Code marks a subagent's own transcript records with isSidechain and
// carries three identity fields the scanner can use without guessing:
//
//   - agentId: the subagent's id, also encoded in its `agent-<id>.jsonl` name;
//   - sessionId: the PARENT session's id (the parent transcript records the
//     same value as its own id, so it is not the subagent's source of truth);
//   - attributionAgent: the subagent type/label (for example "general-purpose"
//     or "Explore"), present on its assistant usage records.
//
// Usage reaches the transcript in two shapes and both are attributed here:
//
//  1. A subagent transcript scanned as its own session (the file lives under a
//     `subagents/` directory). It is already counted once as a session today;
//     this file only adds `Subagent` identity to that session and a
//     `Subagents` row on the parent session it names.
//  2. Subagent records inlined in the parent transcript with isSidechain set.
//     Their tokens are ALREADY summed into the parent's totals today; this
//     file only retains the per-subagent split alongside the unchanged total.
//
// Everything here is additive. No token moves between sessions, no total is
// recomputed, and a transcript without subagent records produces no new JSON
// keys (the fields are omitempty).

// SubagentAttribution identifies a session that is itself a subagent
// transcript. It is set only when the transcript carries a reliable identity
// signal (an agentId, an `agent-<id>.jsonl` filename, or a parent sessionId);
// an older or unknown transcript stays nil and unattributed.
type SubagentAttribution struct {
	// AgentID is the subagent id from the transcript's agentId field (or its
	// `agent-<id>.jsonl` filename).
	AgentID string `json:"agent_id,omitempty"`
	// Label is the subagent type from attributionAgent (for example
	// "general-purpose"). It is empty when the transcript does not carry one.
	Label string `json:"label,omitempty"`
	// ParentSessionID is the sessionId recorded on the subagent's records, which
	// Claude Code sets to the spawning session's id. It is empty for transcripts
	// that do not record it, and the subagent then stays unlinked (but still
	// identified by AgentID).
	ParentSessionID string `json:"parent_session_id,omitempty"`
}

// SubagentUsage is one subagent's token and cost row. Rows are attached to the
// parent session in SessionSummary.Subagents and are purely additive: they
// describe usage that is already part of the session/aggregate totals, and a
// consumer MUST NOT add them on top of those totals.
//
// A row comes from one of two sources, recorded in SessionID:
//   - a separate subagent transcript scanned as its own session: SessionID is
//     that session's id and the token counts are that session's totals;
//   - subagent records inlined in a parent transcript: SessionID is the parent
//     session id and the token counts are the sidechain subset of it.
type SubagentUsage struct {
	AgentID string `json:"agent_id,omitempty"`
	Label   string `json:"label,omitempty"`
	// SessionID names the session whose transcript carried the usage.
	SessionID string `json:"session_id,omitempty"`
	// ParentSessionID names the spawning session.
	ParentSessionID string `json:"parent_session_id,omitempty"`
	// Model is the model that spent the most tokens in this row (ties break by
	// name), the same convention used for a session's Model.
	Model        string `json:"model,omitempty"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CacheRead    int64  `json:"cache_read"`
	CacheCreate  int64  `json:"cache_create"`
	TotalTokens  int64  `json:"total_tokens"`
	Messages     int    `json:"messages"`
	FirstActive  int64  `json:"first_active,omitempty"`
	LastActive   int64  `json:"last_active,omitempty"`
	// EstimatedUSD prices the row at its Model, the same per-session convention
	// EstimateFromSummary uses. It is an estimate, not an invoice.
	EstimatedUSD float64 `json:"estimated_usd"`
	// Priced is true when EstimatedUSD came from an exact gateway or table
	// price; false means a tier estimate (or, with PriceSource "unknown", that
	// the tokens are not in EstimatedUSD at all).
	Priced      bool        `json:"priced"`
	PriceSource PriceSource `json:"price_source,omitempty"`
}

// subagentAccum accumulates one subagent's usage while one transcript is
// scanned. perModel keeps enough to label the row with its dominant model
// without retaining a second timeline.
type subagentAccum struct {
	agentID     string
	label       string
	input       int64
	output      int64
	cacheRead   int64
	cacheCreate int64
	messages    int
	first       int64
	last        int64
	perModel    map[string]int64
}

func newSubagentAccum(agentID, label string) *subagentAccum {
	return &subagentAccum{agentID: agentID, label: label, perModel: map[string]int64{}}
}

// add folds one sidechain usage event into the subagent's row.
func (a *subagentAccum) add(ev UsageEvent) {
	if ev.Total() == 0 {
		return
	}
	a.input += ev.Input
	a.output += ev.Output
	a.cacheRead += ev.CacheRead
	a.cacheCreate += ev.CacheCreate
	a.messages++
	if a.perModel != nil && ev.Model != "" {
		a.perModel[ev.Model] += ev.Total()
	}
	if ev.TimestampMs > 0 {
		if a.first == 0 || ev.TimestampMs < a.first {
			a.first = ev.TimestampMs
		}
		if ev.TimestampMs > a.last {
			a.last = ev.TimestampMs
		}
	}
}

// row renders the accumulator as a SubagentUsage row for sessionID/parentID.
func (a *subagentAccum) row(sessionID, parentID string) SubagentUsage {
	model := dominantCodexModel(a.perModel)
	in, out, cr, cc := a.input, a.output, a.cacheRead, a.cacheCreate
	usd, src := EstimateCostWithSource(model, false, in, out, cr, cc)
	return SubagentUsage{
		AgentID:         a.agentID,
		Label:           a.label,
		SessionID:       sessionID,
		ParentSessionID: parentID,
		Model:           model,
		InputTokens:     in,
		OutputTokens:    out,
		CacheRead:       cr,
		CacheCreate:     cc,
		TotalTokens:     in + out + cr + cc,
		Messages:        a.messages,
		FirstActive:     a.first,
		LastActive:      a.last,
		EstimatedUSD:    usd,
		Priced:          src.Exact(),
		PriceSource:     src,
	}
}

// subagentRowFromSession renders a subagent transcript's own session as a row
// for its parent.
func subagentRowFromSession(s *SessionSummary) SubagentUsage {
	usd, src := EstimateCostWithSource(s.Model, s.Backend == BackendInference, s.InputTokens, s.OutputTokens, s.CacheRead, s.CacheCreate)
	return SubagentUsage{
		AgentID:         s.Subagent.AgentID,
		Label:           s.Subagent.Label,
		SessionID:       s.SessionID,
		ParentSessionID: s.Subagent.ParentSessionID,
		Model:           s.Model,
		InputTokens:     s.InputTokens,
		OutputTokens:    s.OutputTokens,
		CacheRead:       s.CacheRead,
		CacheCreate:     s.CacheCreate,
		TotalTokens:     s.TotalTokens,
		Messages:        s.Messages,
		FirstActive:     s.FirstActive,
		LastActive:      s.LastActive,
		EstimatedUSD:    usd,
		Priced:          src.Exact(),
		PriceSource:     src,
	}
}

// sortSubagentRows orders rows deterministically by agent id then session id.
func sortSubagentRows(rows []SubagentUsage) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].AgentID != rows[j].AgentID {
			return rows[i].AgentID < rows[j].AgentID
		}
		return rows[i].SessionID < rows[j].SessionID
	})
}

// linkSubagentSessions attaches each identified subagent session as a row on
// the parent session it names, when both were scanned in this aggregate. The
// link is best-effort and additive: a subagent whose parent is not present
// (another tree, an aged-out file, or no recorded parent) keeps its own
// Subagent identity and simply does not appear as a parent row.
func linkSubagentSessions(agg *AggregateSummary) {
	if agg == nil {
		return
	}
	index := make(map[string]int, len(agg.Sessions))
	for i := range agg.Sessions {
		index[agg.Sessions[i].SessionID] = i
	}
	for i := range agg.Sessions {
		s := &agg.Sessions[i]
		if s.Subagent == nil || s.Subagent.ParentSessionID == "" {
			continue
		}
		pi, ok := index[s.Subagent.ParentSessionID]
		if !ok || pi == i {
			continue
		}
		parent := &agg.Sessions[pi]
		if parentHasAgentRow(parent, s.Subagent.AgentID) {
			// The same subagent's usage was already recorded from inlined
			// sidechain records; keep one row rather than double-listing it.
			continue
		}
		parent.Subagents = append(parent.Subagents, subagentRowFromSession(s))
	}
	for i := range agg.Sessions {
		if len(agg.Sessions[i].Subagents) > 1 {
			sortSubagentRows(agg.Sessions[i].Subagents)
		}
	}
}

// subagentsDirName is the directory Claude Code writes a subagent's own
// transcript into. The scanner's globs already read this layout; a file under
// it is a subagent transcript, not a spawning session.
const subagentsDirName = "subagents"

// attachSubagentAttribution records the identity of a subagent transcript and
// the per-subagent rows for sidechain usage inlined in transcript. All inputs
// are what the parser observed while summing the file; nothing here changes a
// token count.
func attachSubagentAttribution(summary *SessionSummary, isSubagentFile bool, ownAgentID, ownLabel, parentSessionID string, hasMainUsage bool, subagents map[string]*subagentAccum) {
	// A transcript is a subagent's own session when it lives under a subagents/
	// directory, or when all of its usage is sidechain and it names a parent
	// other than itself. A spawning transcript that merely CONTAINS sidechain
	// records has main usage, so it is never mistaken for one.
	isSubagentSession := isSubagentFile
	if !isSubagentSession && !hasMainUsage && len(subagents) == 1 && parentSessionID != "" {
		isSubagentSession = true
	}
	if isSubagentSession {
		id := ownAgentID
		if id == "" && isSubagentFile {
			id = agentIDFromTranscriptName(summary.SessionID)
		}
		if id != "" || ownLabel != "" || parentSessionID != "" {
			summary.Subagent = &SubagentAttribution{
				AgentID:         id,
				Label:           ownLabel,
				ParentSessionID: parentSessionID,
			}
		}
	}
	if len(subagents) == 0 {
		return
	}
	rows := make([]SubagentUsage, 0, len(subagents))
	for id, a := range subagents {
		if summary.Subagent != nil && id == summary.Subagent.AgentID {
			// This transcript's own usage, not a child's.
			continue
		}
		rows = append(rows, a.row(summary.SessionID, summary.SessionID))
	}
	if len(rows) == 0 {
		return
	}
	sortSubagentRows(rows)
	summary.Subagents = rows
}

// agentIDFromTranscriptName recovers a subagent id from Claude Code's
// `agent-<id>.jsonl` transcript name. Unknown names return "" rather than a
// guess.
func agentIDFromTranscriptName(name string) string {
	const prefix = "agent-"
	if !strings.HasPrefix(name, prefix) {
		return ""
	}
	return strings.TrimPrefix(name, prefix)
}

// parentHasAgentRow reports whether parent already carries a row for agentID.
func parentHasAgentRow(parent *SessionSummary, agentID string) bool {
	if agentID == "" {
		return false
	}
	for _, r := range parent.Subagents {
		if r.AgentID == agentID {
			return true
		}
	}
	return false
}
