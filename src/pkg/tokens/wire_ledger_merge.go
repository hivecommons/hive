package tokens

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
)

// This file is ADR-0027 phase P2 (hivecommons/hive#21094): the token collector
// reads the proxy's append-only wire usage ledger and merges it with the
// transcript-derived aggregate. It is additive and opt-in: with the ledger
// disabled, or absent, or holding no rows, every existing total, per-agent and
// per-model bucket serialises exactly as before.
//
// Precedence follows ADR-0027 section 2. Two observations of one request are
// never summed:
//
//   - If a wire row and a transcript row share a request id, the transcript row
//     is kept and marked reconciled; the wire row adds nothing.
//   - Otherwise, if a transcript session for the agent covers the request's time
//     window, the transcript wins and the wire row adds nothing (the deliberate
//     coarse fallback: a wire-only helper call inside a covered window is not
//     added).
//   - Otherwise the wire row is the only observation of that request and is
//     added.
//
// Wire rows carry no session id, so the fallback uses the session's time
// window, which is coarser than per request but preserves the Copilot
// live-capture deferral (a live session covered by wire and a pre-capture
// session covered by a transcript stay disjoint and are each counted once). The
// shared-id join is best effort: transcript rows carry a request id only when
// their source format provides one.

// MeasureSource names who measured a usage row. It is a sibling of PriceSource,
// never a replacement: measurement and price are independent questions.
type MeasureSource string

const (
	// MeasureSourceWire: the proxy observed the request on the wire.
	MeasureSourceWire MeasureSource = "wire"
	// MeasureSourceTranscript: a CLI session file recorded the usage.
	MeasureSourceTranscript MeasureSource = "transcript"
	// MeasureSourceReconciled: a wire row and a transcript row described the
	// same request (a shared request id); the row is counted once.
	MeasureSourceReconciled MeasureSource = "reconciled"
	// MeasureSourceMixed is a total-level marker: the total spans more than one
	// source. It never appears on an individual request row.
	MeasureSourceMixed MeasureSource = "mixed"
)

// BillingBasis says what a token count's money means. P2 does not learn the
// authentication method and keeps the basis unknown rather than guessing.
type BillingBasis string

const (
	// BillingBasisUnknown: the authentication method is not observable.
	BillingBasisUnknown BillingBasis = "unknown"
)

// PRAttribution states whether a row's usage can be placed against pull
// requests (ADR-0027 phase P3, hivecommons/hive#21095). It follows from the
// measure source: only a transcript carries the per-message timing the repo
// and work-item joins need, so wire-only usage is agent-level and is never
// attributed to a PR.
type PRAttribution string

const (
	// PRAttributionNone: wire-only usage. It counts in the agent's total but
	// has no PR attribution and lands in the repo-cost wire_only bucket.
	PRAttributionNone PRAttribution = "none"
	// PRAttributionInferred: transcript (or reconciled) usage, eligible for
	// the timing-inferred repo and work-item joins.
	PRAttributionInferred PRAttribution = "inferred"
)

// PRAttributionFor maps a row's measure source onto its PR-attribution state.
// An empty or total-level source returns "" so the field stays omitted on the
// pre-P2 path (ledger off), keeping that payload byte-identical.
func PRAttributionFor(source string) PRAttribution {
	switch MeasureSource(source) {
	case MeasureSourceWire:
		return PRAttributionNone
	case MeasureSourceTranscript, MeasureSourceReconciled:
		return PRAttributionInferred
	}
	return ""
}

const (
	wireLedgerDirName  = "wire-usage"
	wireLedgerFileName = "ledger.jsonl"
)

// WireLedgerPath returns the ledger file the proxy writes under metricsDir.
// The collector only reads it when the operator enables the knob.
func WireLedgerPath(metricsDir string) string {
	return filepath.Join(metricsDir, wireLedgerDirName, wireLedgerFileName)
}

// wireLedgerRow mirrors proxy.WireUsageEvent. pkg/tokens cannot import
// crux/proxy, so the shape is duplicated here and kept in sync by the field-for-
// field test in wire_ledger_merge_test.go.
type wireLedgerRow struct {
	RequestID           string `json:"request_id"`
	Agent               string `json:"agent"`
	Backend             string `json:"backend"`
	Provider            string `json:"provider,omitempty"`
	Model               string `json:"model"`
	InputTokens         int64  `json:"input_tokens"`
	OutputTokens        int64  `json:"output_tokens"`
	CacheReadTokens     int64  `json:"cache_read_tokens"`
	CacheCreationTokens int64  `json:"cache_creation_tokens"`
	StartedAt           string `json:"started_at"`
	EndedAt             string `json:"ended_at"`
	Outcome             string `json:"outcome"`
	Attempts            int    `json:"attempts"`
	MeasureSource       string `json:"measure_source"`
	BillingBasis        string `json:"billing_basis"`
	PriceCatalogPin     string `json:"price_catalog_pin,omitempty"`
	ProviderRequestID   string `json:"provider_request_id,omitempty"`
}

func (r wireLedgerRow) totalTokens() int64 {
	return r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheCreationTokens
}

// readWireLedger loads the ledger. active is false when the file is absent (the
// expected state while the knob is off) or unreadable; a corrupt line is skipped
// and logged at debug, never fatal. The caller leaves the sink path untouched
// whenever active is false.
func readWireLedger(path string, logger *slog.Logger) (rows []wireLedgerRow, active bool) {
	if path == "" {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && logger != nil {
			logger.Warn("wire usage ledger unreadable; keeping cumulative sink totals", "path", path, "error", err)
		}
		return nil, false
	}
	defer func() { _ = f.Close() }() // read-only fd; nothing to lose on close error

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var row wireLedgerRow
		if err := json.Unmarshal(line, &row); err != nil {
			if logger != nil {
				logger.Debug("skipping unparseable wire ledger line", "path", path, "error", err)
			}
			continue
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		if logger != nil {
			logger.Warn("wire usage ledger read failed; keeping cumulative sink totals", "path", path, "error", err)
		}
		return nil, false
	}
	return rows, true
}

// transcriptWindow is one session's active time bracket. hasWindow is false
// when the scanner could not determine timestamps; such a session is treated as
// covering any request from its agent, which is the conservative choice that
// preserves the pre-P2 transcript total.
type transcriptWindow struct {
	first, last int64
	hasWindow   bool
}

func newTranscriptWindow(sess SessionSummary) transcriptWindow {
	first, last := sess.FirstActive, sess.LastActive
	has := first > 0 || last > 0
	if first == 0 {
		first = last
	}
	if last == 0 {
		last = first
	}
	return transcriptWindow{first: first, last: last, hasWindow: has}
}

func (w transcriptWindow) covers(start, end int64) bool {
	if !w.hasWindow {
		return true
	}
	if start == 0 {
		start = end
	}
	if end == 0 {
		end = start
	}
	if start == 0 && end == 0 {
		return true
	}
	return start <= w.last && end >= w.first
}

// transcriptCovers reports whether any transcript session for the agent covers
// the wire row's request window.
func transcriptCovers(windows []transcriptWindow, row wireLedgerRow) bool {
	start := parseTimestampToUnixMilli(row.StartedAt)
	end := parseTimestampToUnixMilli(row.EndedAt)
	for _, w := range windows {
		if w.covers(start, end) {
			return true
		}
	}
	return false
}

// wireRef locates a transcript UsageEvent that carries a request id.
type wireRef struct {
	session int
	event   int
}

// matchWireRequest returns the transcript event a wire row reconciles with.
// Either the ledger's own id or the upstream's id may be the shared one.
func matchWireRequest(row wireLedgerRow, index map[string]wireRef) (wireRef, bool) {
	for _, id := range []string{row.RequestID, row.ProviderRequestID} {
		if id == "" {
			continue
		}
		if ref, ok := index[id]; ok {
			return ref, true
		}
	}
	return wireRef{}, false
}

// wireGroup accumulates the wire rows that are the only observation of one
// (agent, backend, model) session. One group becomes one synthetic session.
type wireGroup struct {
	agent, backend, model  string
	rows                   []wireLedgerRow
	input, output          int64
	cacheRead, cacheCreate int64
	first, last            int64
	pin                    string
}

func (g *wireGroup) add(row wireLedgerRow) {
	g.rows = append(g.rows, row)
	g.input += row.InputTokens
	g.output += row.OutputTokens
	g.cacheRead += row.CacheReadTokens
	g.cacheCreate += row.CacheCreationTokens
	if ts := parseTimestampToUnixMilli(row.StartedAt); ts > 0 {
		if g.first == 0 || ts < g.first {
			g.first = ts
		}
	}
	if ts := parseTimestampToUnixMilli(row.EndedAt); ts > 0 {
		if ts > g.last {
			g.last = ts
		}
	}
	if g.pin == "" && row.PriceCatalogPin != "" {
		g.pin = row.PriceCatalogPin
	}
}

// wireSessionBackend maps a ledger backend onto the SessionSummary backend the
// existing pricing and deferral paths expect. Inference routes name the
// concrete gateway (litellm, vllm, llm-d); the sink always used
// BackendInference, and pricing treats that value as gateway-priced. Preserving
// it keeps a wire-only agent priced exactly as the sink priced it.
func wireSessionBackend(backend string) string {
	if backend == BackendCopilot {
		return BackendCopilot
	}
	return BackendInference
}

func (g *wireGroup) totalTokens() int64 {
	return g.input + g.output + g.cacheRead + g.cacheCreate
}

// session renders the group as a SessionSummary so it flows through every
// existing aggregate, bucket and pricing path without a parallel counter.
func (g *wireGroup) session() SessionSummary {
	var timeline usageTimeline
	for _, row := range g.rows {
		timeline.add(UsageEvent{
			TimestampMs:   parseTimestampToUnixMilli(row.StartedAt),
			Model:         g.model,
			RequestID:     row.RequestID,
			MeasureSource: string(MeasureSourceWire),
			Input:         row.InputTokens,
			Output:        row.OutputTokens,
			CacheRead:     row.CacheReadTokens,
			CacheCreate:   row.CacheCreationTokens,
		})
	}
	usage, coalesced := timeline.finish()
	return SessionSummary{
		SessionID:       "wire:" + g.agent + ":" + g.backend + ":" + g.model,
		Agent:           g.agent,
		Model:           g.model,
		Backend:         g.backend,
		InputTokens:     g.input,
		OutputTokens:    g.output,
		CacheRead:       g.cacheRead,
		CacheCreate:     g.cacheCreate,
		TotalTokens:     g.totalTokens(),
		Messages:        len(g.rows),
		FirstActive:     g.first,
		LastActive:      g.last,
		Usage:           usage,
		UsageCoalesced:  coalesced,
		MeasureSource:   string(MeasureSourceWire),
		BillingBasis:    string(BillingBasisUnknown),
		PriceCatalogPin: g.pin,
	}
}

// mergeWireLedger folds wire rows into agg under the ADR-0027 precedence rule.
// It is a no-op for an empty ledger, so a hive with only transcripts keeps every
// pre-change field byte-identical.
func mergeWireLedger(agg *AggregateSummary, rows []wireLedgerRow, logger *slog.Logger) {
	if agg == nil || len(rows) == 0 {
		return
	}

	// Transcript request ids make the best-effort shared-id join possible.
	index := make(map[string]wireRef)
	for si := range agg.Sessions {
		for ei := range agg.Sessions[si].Usage {
			if id := agg.Sessions[si].Usage[ei].RequestID; id != "" {
				if _, exists := index[id]; !exists {
					index[id] = wireRef{session: si, event: ei}
				}
			}
		}
	}
	// Transcript coverage is a time window per session, not a per-agent flag:
	// the ADR gives the transcript the win when it covers the request window.
	// A per-agent flag would drop a live Copilot row for an agent that also has
	// a pre-capture shutdown session and undercount it.
	windows := make(map[string][]transcriptWindow)
	for i := range agg.Sessions {
		sess := agg.Sessions[i]
		if sess.TotalTokens <= 0 {
			continue
		}
		windows[sess.Agent] = append(windows[sess.Agent], newTranscriptWindow(sess))
	}

	groups := make(map[string]*wireGroup)
	var order []string
	lostToTranscript := make(map[string]bool)
	reconciledAgents := make(map[string]bool)
	// A request id is counted at most once even if the ledger holds a duplicate
	// line (a copied or rewritten file). The P1 emitter already guarantees one
	// row per request; this is the collector-side invariant.
	seenRequestIDs := make(map[string]bool)

	for _, row := range rows {
		if row.Agent == "" || row.totalTokens() <= 0 {
			continue
		}
		if row.RequestID != "" {
			if seenRequestIDs[row.RequestID] {
				continue
			}
			seenRequestIDs[row.RequestID] = true
		}
		if ref, ok := matchWireRequest(row, index); ok {
			// Same request seen both ways: the transcript already counted its
			// tokens. Mark it reconciled and add nothing (never sum).
			agg.Sessions[ref.session].Usage[ref.event].MeasureSource = string(MeasureSourceReconciled)
			agg.Sessions[ref.session].MeasureSource = string(MeasureSourceReconciled)
			reconciledAgents[row.Agent] = true
			continue
		}
		if transcriptCovers(windows[row.Agent], row) {
			// A transcript session covers this request, so it wins; the wire
			// observation is a coverage delta, not a total.
			lostToTranscript[row.Agent] = true
			continue
		}
		backend := wireSessionBackend(row.Backend)
		key := row.Agent + "\x00" + backend + "\x00" + row.Model
		g := groups[key]
		if g == nil {
			g = &wireGroup{agent: row.Agent, backend: backend, model: row.Model}
			groups[key] = g
			order = append(order, key)
		}
		g.add(row)
	}
	if logger != nil && (len(lostToTranscript) > 0 || len(reconciledAgents) > 0) {
		logger.Debug("wire usage merged",
			"wire_sessions", len(groups),
			"transcript_wins", len(lostToTranscript),
			"reconciled_agents", len(reconciledAgents))
	}

	// Deterministic insertion order: map iteration must not make the JSON
	// payload (or a test's byte comparison) depend on Go's map seed.
	sort.Strings(order)

	transcriptTokens := agg.TotalTokens
	transcriptByModel := make(map[string]int64, len(agg.ByModel))
	for model, tokens := range agg.ByModel {
		transcriptByModel[model] = tokens
	}

	var wireTokens int64
	wireByModel := make(map[string]int64)
	wireAgents := make(map[string]bool)
	for _, key := range order {
		g := groups[key]
		sess := g.session()
		agg.Sessions = append(agg.Sessions, sess)
		agg.TotalTokens += sess.TotalTokens
		agg.TotalInput += sess.InputTokens
		agg.TotalOutput += sess.OutputTokens
		agg.TotalCacheRead += sess.CacheRead
		agg.TotalCacheCreate += sess.CacheCreate
		agg.TotalMessages += sess.Messages
		agg.ByAgent[sess.Agent] += sess.TotalTokens
		agg.ByModel[sess.Model] += sess.TotalTokens

		ab := agg.ByAgentDetail[sess.Agent]
		if ab == nil {
			ab = &AgentModelBucket{}
			agg.ByAgentDetail[sess.Agent] = ab
		}
		addSessionToBucket(ab, sess)

		mb := agg.ByModelDetail[sess.Model]
		if mb == nil {
			mb = &AgentModelBucket{}
			agg.ByModelDetail[sess.Model] = mb
		}
		addSessionToBucket(mb, sess)

		wireTokens += sess.TotalTokens
		wireByModel[sess.Model] += sess.TotalTokens
		wireAgents[sess.Agent] = true
	}
	agg.SessionCount = len(agg.Sessions)

	// Provenance. Transcript-only input (the common case) leaves all of these
	// empty and therefore byte-identical; a wire-aware run labels every row and
	// the total, and marks a total that spans both sources as mixed.
	if len(lostToTranscript) > 0 || len(reconciledAgents) > 0 {
		for i := range agg.Sessions {
			s := &agg.Sessions[i]
			if s.MeasureSource != "" {
				continue
			}
			if lostToTranscript[s.Agent] || reconciledAgents[s.Agent] {
				s.MeasureSource = string(MeasureSourceTranscript)
			}
		}
	}

	agg.MeasureSources = nil
	if transcriptTokens > 0 {
		agg.MeasureSources = append(agg.MeasureSources, string(MeasureSourceTranscript))
	}
	if wireTokens > 0 {
		agg.MeasureSources = append(agg.MeasureSources, string(MeasureSourceWire))
	}
	switch {
	case transcriptTokens > 0 && wireTokens > 0:
		agg.MeasureSource = string(MeasureSourceMixed)
		agg.Mixed = true
	case wireTokens > 0:
		agg.MeasureSource = string(MeasureSourceWire)
	case transcriptTokens > 0:
		agg.MeasureSource = string(MeasureSourceTranscript)
	}
	agg.BillingBasis = string(BillingBasisUnknown)
	agg.ByMeasureSource = make(map[string]int64, 2)
	if transcriptTokens > 0 {
		agg.ByMeasureSource[string(MeasureSourceTranscript)] = transcriptTokens
	}
	if wireTokens > 0 {
		agg.ByMeasureSource[string(MeasureSourceWire)] = wireTokens
	}

	// Per-row bucket provenance. A per-agent bucket cannot be mixed: an agent
	// with a transcript never takes wire rows. A per-model bucket can be, when
	// one model is used by both a transcript agent and a wire-only agent.
	for agent, b := range agg.ByAgentDetail {
		if b == nil {
			continue
		}
		if wireAgents[agent] {
			b.MeasureSource = string(MeasureSourceWire)
		} else {
			b.MeasureSource = string(MeasureSourceTranscript)
		}
	}
	for model, b := range agg.ByModelDetail {
		if b == nil {
			continue
		}
		wt, tt := wireByModel[model], transcriptByModel[model]
		switch {
		case wt > 0 && tt > 0:
			b.MeasureSource = string(MeasureSourceMixed)
		case wt > 0:
			b.MeasureSource = string(MeasureSourceWire)
		default:
			b.MeasureSource = string(MeasureSourceTranscript)
		}
	}
}

// addSessionToBucket adds one session's counts to an AgentModelBucket. Session
// provenance is sticky: a bucket fed by more than one measure source becomes
// mixed, so a total is never presented as single-source when it is not.
func addSessionToBucket(b *AgentModelBucket, sess SessionSummary) {
	b.Input += sess.InputTokens
	b.Output += sess.OutputTokens
	b.CacheRead += sess.CacheRead
	b.CacheCreate += sess.CacheCreate
	b.Messages += sess.Messages
	b.Sessions++
	if sess.MeasureSource == "" {
		return
	}
	switch {
	case b.MeasureSource == "":
		b.MeasureSource = sess.MeasureSource
	case b.MeasureSource != sess.MeasureSource:
		b.MeasureSource = string(MeasureSourceMixed)
	}
}

// stripWireSinkSessions removes the cumulative inference/copilot sink sessions
// from the metrics-dir aggregate when the ledger is active, then recomputes
// every total. Without this the ledger and the sink would describe the same
// requests and double count. The caller only invokes it when the ledger file
// exists, so the sink read is untouched on the default path.
func stripWireSinkSessions(agg *AggregateSummary) {
	if agg == nil {
		return
	}
	kept := make([]SessionSummary, 0, len(agg.Sessions))
	for _, sess := range agg.Sessions {
		if sess.Backend == BackendInference || sess.Backend == BackendCopilot {
			continue
		}
		kept = append(kept, sess)
	}
	if len(kept) == len(agg.Sessions) {
		return
	}
	agg.Sessions = kept
	recomputeAggregate(agg)
}

// recomputeAggregate rebuilds every derived total and bucket from Sessions.
func recomputeAggregate(agg *AggregateSummary) {
	agg.TotalTokens = 0
	agg.TotalInput = 0
	agg.TotalOutput = 0
	agg.TotalCacheRead = 0
	agg.TotalCacheCreate = 0
	agg.TotalMessages = 0
	agg.ByAgent = make(map[string]int64)
	agg.ByModel = make(map[string]int64)
	agg.ByAgentDetail = make(map[string]*AgentModelBucket)
	agg.ByModelDetail = make(map[string]*AgentModelBucket)
	for _, sess := range agg.Sessions {
		agg.TotalTokens += sess.TotalTokens
		agg.TotalInput += sess.InputTokens
		agg.TotalOutput += sess.OutputTokens
		agg.TotalCacheRead += sess.CacheRead
		agg.TotalCacheCreate += sess.CacheCreate
		agg.TotalMessages += sess.Messages
		agg.ByAgent[sess.Agent] += sess.TotalTokens
		agg.ByModel[sess.Model] += sess.TotalTokens
		ab := agg.ByAgentDetail[sess.Agent]
		if ab == nil {
			ab = &AgentModelBucket{}
			agg.ByAgentDetail[sess.Agent] = ab
		}
		addSessionToBucket(ab, sess)
		mb := agg.ByModelDetail[sess.Model]
		if mb == nil {
			mb = &AgentModelBucket{}
			agg.ByModelDetail[sess.Model] = mb
		}
		addSessionToBucket(mb, sess)
	}
	agg.SessionCount = len(agg.Sessions)
}

// wireLiveCapturedFromRows is the ledger-backed replacement for
// copilotLiveCapturedFromAggregate: it derives the same (agent, model) live-
// capture predicate from Copilot wire rows, so the Copilot scanner still defers
// its session.shutdown totals exactly as before. If it were skipped, a session
// observed from its start would be counted from the ledger AND its shutdown
// totals would be recounted (the $18k to $394 regression).
func wireLiveCapturedFromRows(rows []wireLedgerRow) func(agent, model string) bool {
	seen := make(map[string]map[string]bool)
	for _, row := range rows {
		if row.Backend != BackendCopilot {
			continue
		}
		models := seen[row.Agent]
		if models == nil {
			models = make(map[string]bool)
			seen[row.Agent] = models
		}
		if row.Model != "" {
			models[row.Model] = true
		}
	}
	return func(agent, model string) bool {
		return seen[agent][model]
	}
}
