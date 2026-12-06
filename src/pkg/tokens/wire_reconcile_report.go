package tokens

import (
	"sort"
	"strings"
)

// This file is ADR-0027 phase P4 (hivecommons/hive#21096): a read-only
// reconciliation report of what the wire observed versus what transcripts
// recorded, per agent and per model, with the reason each observation took the
// source it did.
//
// It is diagnostic only. It reads the same transcript aggregate and the same
// wire ledger rows the P2 merge reads, applies the identical precedence rule
// (shared request id, then transcript window coverage, then wire), and reports
// the result. It mutates neither the aggregate nor the ledger rows, changes no
// total, and gates nothing. The P2 merge remains the only code that decides a
// total.
//
// Buckets describe why a single observation took the source it did. One row or
// session produces exactly one bucket; the buckets therefore partition the
// observations the report saw.
//
//   - wire_only_no_transcript: the wire saw the request, no transcript session
//     covers it, and no transcript row shares its request id. The wire row is
//     the only observation.
//   - transcript_only_no_wire: a transcript session exists but the wire saw no
//     request that covers or reconciles with it (transcript-only, or a bypass
//     of the proxy).
//   - reconciled_request_id: a wire row and a transcript row share a request id
//     and describe one request.
//   - window_overlap_transcript_wins: the wire saw the request and a transcript
//     session for the agent covers its time window, but the rows share no
//     request id; the transcript wins under the P2 rule.
//   - duplicate_request_id_dropped: a second ledger line for a request id that
//     was already counted; the P2 merge drops it so a copied or rewritten
//     ledger cannot double count.
//   - unattributed: a ledger row or transcript session that cannot be assigned
//     to an agent or model. It is reported as a gap, never as zero.
//
// A measurement that one side did not make is reported as absent (a null field
// in JSON), never as a zero: "the wire saw nothing" and "the wire saw zero
// tokens" are different statements and the report keeps them apart.

// ReconcileBucket names why one observation took the source it did.
type ReconcileBucket string

const (
	// ReconcileBucketWireOnlyNoTranscript: wire saw usage, no transcript
	// session covers the request.
	ReconcileBucketWireOnlyNoTranscript ReconcileBucket = "wire_only_no_transcript"
	// ReconcileBucketTranscriptOnlyNoWire: a transcript session the wire did
	// not observe (transcript-only, or a suspected proxy bypass).
	ReconcileBucketTranscriptOnlyNoWire ReconcileBucket = "transcript_only_no_wire"
	// ReconcileBucketReconciledRequestID: both sources described the request
	// under one shared request id.
	ReconcileBucketReconciledRequestID ReconcileBucket = "reconciled_request_id"
	// ReconcileBucketWindowOverlapTranscriptWins: both sides saw the agent, no
	// shared request id, and the transcript session window covers the request,
	// so the transcript wins.
	ReconcileBucketWindowOverlapTranscriptWins ReconcileBucket = "window_overlap_transcript_wins"
	// ReconcileBucketDuplicateRequestIDDropped: a repeated ledger line for a
	// request id already counted, dropped by the P2 dedupe.
	ReconcileBucketDuplicateRequestIDDropped ReconcileBucket = "duplicate_request_id_dropped"
	// ReconcileBucketUnattributed: neither side can attribute the row to an
	// agent or model. Reported as a gap, never as zero.
	ReconcileBucketUnattributed ReconcileBucket = "unattributed"
)

// allReconcileBuckets is the fixed bucket set the report always emits, so a
// reader sees an explicit zero rather than a missing key.
var allReconcileBuckets = []ReconcileBucket{
	ReconcileBucketWireOnlyNoTranscript,
	ReconcileBucketTranscriptOnlyNoWire,
	ReconcileBucketReconciledRequestID,
	ReconcileBucketWindowOverlapTranscriptWins,
	ReconcileBucketDuplicateRequestIDDropped,
	ReconcileBucketUnattributed,
}

// Winning measure sources a row can carry. These match the P2 MeasureSource
// values so a report row and an aggregate row name the same thing.
var allReconcileWinners = []string{
	string(MeasureSourceWire),
	string(MeasureSourceTranscript),
	string(MeasureSourceReconciled),
}

const (
	// reconcileCostBasis is the only cost basis this report states. The wire and
	// transcript rows do not learn whether a request was metered or covered by a
	// subscription, so every figure is a list-price estimate and never spends.
	reconcileCostBasis = "list_price_estimate"

	// reconcileCaveat travels with the payload so the dashboard labels the
	// report honestly even if it renders only part of it.
	reconcileCaveat = "Diagnostic only. Token counts and list-price estimates are not spend: " +
		"billing_basis stays unknown, a model with no price has no cost (never zero), " +
		"and an absent measurement is reported as absent, not as zero."

	// reconcileBackendMixed labels a row whose observations named more than one
	// backend (for example a transcript session on claude and a wire row on the
	// litellm gateway for the same agent and model). It is a marker, not a
	// backend name; the P2 merge still prices each observation on its own side.
	reconcileBackendMixed = "mixed"
)

// noteReconcileBackend folds one observation's backend into a row's running
// value. An empty observation contributes nothing; a conflict becomes
// reconcileBackendMixed and stays mixed. The value is kept raw rather than
// normalised so the report shows the route actually recorded (a wire row's
// gateway, a transcript's backend) instead of the pricing alias.
func noteReconcileBackend(current, next string) string {
	next = strings.TrimSpace(next)
	if next == "" {
		return current
	}
	if current == "" {
		return next
	}
	if current == next {
		return current
	}
	return reconcileBackendMixed
}

// ReconcileRow is the per-agent or per-model reconciliation entry. WireTokens,
// TranscriptTokens and their costs are pointers so an unobserved side is null in
// JSON instead of a misleading zero. DeltaTokens / DeltaCostUSD are present only
// when both sides were observed.
type ReconcileRow struct {
	Agent string `json:"agent,omitempty"`
	// Backend is the route the observations recorded: a wire row's proxy
	// backend (for a CLI-only agent, the gateway it was routed through, e.g.
	// litellm) or a transcript session's backend. reconcileBackendMixed means
	// the two sides, or two observations on one side, named different
	// backends. Omitted when no observation carried one.
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`

	WireTokens       *int64 `json:"wire_tokens"`
	TranscriptTokens *int64 `json:"transcript_tokens"`
	DeltaTokens      *int64 `json:"delta_tokens"`

	// Costs are list-price estimates, not spend. Null when the model has no
	// price, and null for a side the report did not observe.
	WireCostUSD       *float64 `json:"wire_cost_usd"`
	TranscriptCostUSD *float64 `json:"transcript_cost_usd"`
	DeltaCostUSD      *float64 `json:"delta_cost_usd"`

	WireRequests       int `json:"wire_requests"`
	TranscriptSessions int `json:"transcript_sessions"`

	// Winners counts, per measure source, the observations the P2 rule would
	// take from that source for this row.
	Winners map[string]int `json:"winners"`
	// Buckets counts, per reason bucket, the observations this row contains.
	Buckets map[ReconcileBucket]int `json:"buckets"`
}

// ReconcileUnattributed counts observations the report could not assign to an
// agent or model. They are a stated coverage gap, never a zero.
type ReconcileUnattributed struct {
	WireRows           int    `json:"wire_rows"`
	TranscriptSessions int    `json:"transcript_sessions"`
	Note               string `json:"note"`
}

// WireReconcileReport is the full read-only payload.
type WireReconcileReport struct {
	// Enabled is always true when the report exists; the endpoint 404s when the
	// wire ledger knob is off, so this is the report saying it was built.
	Enabled bool `json:"enabled"`
	// BillingBasis is unknown: P4 cannot observe a metered versus subscription
	// request any more than P2 could.
	BillingBasis string `json:"billing_basis"`
	// CostBasis is list_price_estimate for every cost field in this report.
	CostBasis string `json:"cost_basis"`
	Caveat    string `json:"caveat"`

	ByAgent []ReconcileRow `json:"by_agent"`
	ByModel []ReconcileRow `json:"by_model"`

	// Buckets is the whole-report bucket total across every observation.
	Buckets map[ReconcileBucket]int `json:"buckets"`

	Unattributed ReconcileUnattributed `json:"unattributed"`

	// LedgerRows is how many ledger lines were read (before dedupe).
	LedgerRows int `json:"ledger_rows"`
	// WireRequests is how many usable, deduped wire rows were classified.
	WireRequests int `json:"wire_requests"`
	// TranscriptSessions is how many transcript sessions were classified.
	TranscriptSessions int `json:"transcript_sessions"`
	// UnknownPriceModels lists models present in the report whose price is
	// unknown, so their tokens are absent from every cost figure rather than $0.
	UnknownPriceModels []string `json:"unknown_price_models"`
}

// reconcilePair accumulates both measurements for one (agent, model) pair.
type reconcilePair struct {
	agent, model string
	backend      string

	wireInput, wireOutput, wireCacheRead, wireCacheCreate int64
	wireRequests                                          int
	wireGateway                                           bool

	transcriptInput, transcriptOutput, transcriptCacheRead, transcriptCacheCreate int64
	transcriptSessions                                                            int
	transcriptGateway                                                             bool

	winners map[string]int
	buckets map[ReconcileBucket]int
}

func newReconcilePair(agent, model string) *reconcilePair {
	return &reconcilePair{
		agent:   agent,
		model:   model,
		winners: newWinnerCounts(),
		buckets: newBucketCounts(),
	}
}

func newBucketCounts() map[ReconcileBucket]int {
	m := make(map[ReconcileBucket]int, len(allReconcileBuckets))
	for _, b := range allReconcileBuckets {
		m[b] = 0
	}
	return m
}

func newWinnerCounts() map[string]int {
	m := make(map[string]int, len(allReconcileWinners))
	for _, w := range allReconcileWinners {
		m[w] = 0
	}
	return m
}

func (p *reconcilePair) wireTokens() int64 {
	return p.wireInput + p.wireOutput + p.wireCacheRead + p.wireCacheCreate
}

func (p *reconcilePair) transcriptTokens() int64 {
	return p.transcriptInput + p.transcriptOutput + p.transcriptCacheRead + p.transcriptCacheCreate
}

func (p *reconcilePair) addWire(row wireLedgerRow) {
	p.backend = noteReconcileBackend(p.backend, row.Backend)
	p.wireInput += row.InputTokens
	p.wireOutput += row.OutputTokens
	p.wireCacheRead += row.CacheReadTokens
	p.wireCacheCreate += row.CacheCreationTokens
	p.wireRequests++
	if wireSessionBackend(row.Backend) == BackendInference {
		p.wireGateway = true
	}
}

func (p *reconcilePair) addTranscript(sess SessionSummary) {
	p.backend = noteReconcileBackend(p.backend, sess.Backend)
	p.transcriptInput += sess.InputTokens
	p.transcriptOutput += sess.OutputTokens
	p.transcriptCacheRead += sess.CacheRead
	p.transcriptCacheCreate += sess.CacheCreate
	p.transcriptSessions++
	if sess.Backend == BackendInference {
		p.transcriptGateway = true
	}
}

func (p *reconcilePair) bucket(b ReconcileBucket) { p.buckets[b]++ }
func (p *reconcilePair) win(source MeasureSource) { p.winners[string(source)]++ }

// buildWireReconcileReport classifies the transcript aggregate and the wire
// ledger rows with the P2 precedence rule and returns the report. It is pure:
// it reads agg and rows and writes neither. agg must be the transcript-side
// aggregate (the P2 merge has NOT been applied), which is exactly what the
// collector holds just before mergeWireLedger runs.
func buildWireReconcileReport(agg *AggregateSummary, rows []wireLedgerRow) *WireReconcileReport {
	report := &WireReconcileReport{
		Enabled:            true,
		BillingBasis:       string(BillingBasisUnknown),
		CostBasis:          reconcileCostBasis,
		Caveat:             reconcileCaveat,
		ByAgent:            []ReconcileRow{},
		ByModel:            []ReconcileRow{},
		Buckets:            newBucketCounts(),
		LedgerRows:         len(rows),
		UnknownPriceModels: []string{},
		Unattributed: ReconcileUnattributed{
			Note: "neither source attributes these rows to an agent or model; counted as a coverage gap, never as zero",
		},
	}

	pairs := make(map[string]*reconcilePair)
	pairFor := func(agent, model string) *reconcilePair {
		key := agent + "\x00" + model
		p := pairs[key]
		if p == nil {
			p = newReconcilePair(agent, model)
			pairs[key] = p
		}
		return p
	}

	// A nil or empty aggregate is a legitimate state (both sides empty): the
	// report still renders explicit zeros. nil maps must not panic below.
	if agg == nil {
		agg = &AggregateSummary{}
	}

	// The same transcript request-id index and per-agent time windows the P2
	// merge builds. They are rebuilt here rather than shared so this file cannot
	// change the merge.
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
	windows := make(map[string][]transcriptWindow)
	for i := range agg.Sessions {
		sess := agg.Sessions[i]
		if sess.TotalTokens <= 0 {
			continue
		}
		windows[sess.Agent] = append(windows[sess.Agent], newTranscriptWindow(sess))
	}

	// Deduped wire request ids: the set the transcript side can reconcile with,
	// and the duplicate guard, both matching mergeWireLedger.
	wireRequestIDs := make(map[string]bool)
	seenRequestIDs := make(map[string]bool)

	for _, row := range rows {
		if row.Agent == "" || row.totalTokens() <= 0 {
			// Cannot be attributed to an agent/model: a stated gap, never zero.
			report.Unattributed.WireRows++
			report.Buckets[ReconcileBucketUnattributed]++
			continue
		}
		if row.RequestID != "" {
			if seenRequestIDs[row.RequestID] {
				// A duplicate ledger line. It contributes no observation and no
				// tokens; it is only a reason count against the pair it names.
				p := pairFor(row.Agent, row.Model)
				p.bucket(ReconcileBucketDuplicateRequestIDDropped)
				report.Buckets[ReconcileBucketDuplicateRequestIDDropped]++
				continue
			}
			seenRequestIDs[row.RequestID] = true
			wireRequestIDs[row.RequestID] = true
		}
		if row.ProviderRequestID != "" {
			wireRequestIDs[row.ProviderRequestID] = true
		}

		p := pairFor(row.Agent, row.Model)
		p.addWire(row)
		report.WireRequests++

		switch {
		case matchWireRequestOK(row, index):
			p.bucket(ReconcileBucketReconciledRequestID)
			p.win(MeasureSourceReconciled)
			report.Buckets[ReconcileBucketReconciledRequestID]++
		case transcriptCovers(windows[row.Agent], row):
			p.bucket(ReconcileBucketWindowOverlapTranscriptWins)
			p.win(MeasureSourceTranscript)
			report.Buckets[ReconcileBucketWindowOverlapTranscriptWins]++
		default:
			p.bucket(ReconcileBucketWireOnlyNoTranscript)
			p.win(MeasureSourceWire)
			report.Buckets[ReconcileBucketWireOnlyNoTranscript]++
		}
	}

	// Transcript side. A session is classified once, not per event: the wire has
	// no session id, so reconciliation is the only per-event join and the rest is
	// per session, matching the P2 rule.
	for si := range agg.Sessions {
		sess := agg.Sessions[si]
		if sess.TotalTokens <= 0 {
			continue
		}
		if sess.Agent == "" {
			report.Unattributed.TranscriptSessions++
			report.Buckets[ReconcileBucketUnattributed]++
			continue
		}
		p := pairFor(sess.Agent, sess.Model)
		p.addTranscript(sess)
		report.TranscriptSessions++

		switch {
		case sessionReconciled(sess, wireRequestIDs):
			// The wire row that matched this session already counted the
			// reconciled bucket and the reconciled winner.
		case sessionWindowOverlapped(sess, rows, index):
			// The wire rows this session covers already counted the
			// window-overlap bucket and the transcript winner.
		default:
			p.bucket(ReconcileBucketTranscriptOnlyNoWire)
			p.win(MeasureSourceTranscript)
			report.Buckets[ReconcileBucketTranscriptOnlyNoWire]++
		}
	}

	byAgent, byModel, unknown := projectReconcilePairs(pairs)
	report.ByAgent = byAgent
	report.ByModel = byModel
	report.UnknownPriceModels = unknown
	return report
}

// matchWireRequestOK is the boolean form of the P2 join so the switch above
// reads cleanly; the merge itself still calls matchWireRequest.
func matchWireRequestOK(row wireLedgerRow, index map[string]wireRef) bool {
	_, ok := matchWireRequest(row, index)
	return ok
}

// sessionReconciled reports whether any usage event in sess carries a request id
// the wire also observed.
func sessionReconciled(sess SessionSummary, wireRequestIDs map[string]bool) bool {
	for _, ev := range sess.Usage {
		if ev.RequestID != "" && wireRequestIDs[ev.RequestID] {
			return true
		}
	}
	return false
}

// sessionWindowOverlapped reports whether any usable wire row for the session's
// agent is covered by this session's window (and shares no reconciled id, which
// sessionReconciled has already ruled out for the session).
func sessionWindowOverlapped(sess SessionSummary, rows []wireLedgerRow, index map[string]wireRef) bool {
	window := newTranscriptWindow(sess)
	seen := make(map[string]bool)
	for _, row := range rows {
		if row.Agent != sess.Agent || row.totalTokens() <= 0 {
			continue
		}
		if matchWireRequestOK(row, index) {
			// Reconciled wire rows are counted under reconciled_request_id, not
			// here; they do not make this session a window-overlap entry.
			continue
		}
		if row.RequestID != "" {
			if seen[row.RequestID] {
				continue
			}
			seen[row.RequestID] = true
		}
		start := parseTimestampToUnixMilli(row.StartedAt)
		end := parseTimestampToUnixMilli(row.EndedAt)
		if window.covers(start, end) {
			return true
		}
	}
	return false
}

// projectReconcilePairs renders the accumulated pairs into deterministic
// per-agent and per-model rows and returns the models whose price is unknown.
func projectReconcilePairs(pairs map[string]*reconcilePair) (byAgent, byModel []ReconcileRow, unknownPriceModels []string) {
	byAgent = []ReconcileRow{}
	byModel = []ReconcileRow{}
	unknownPriceModels = []string{}
	unknown := make(map[string]bool)

	// Per-model rows: one model's splits summed across every pair, then priced
	// once (a model has one price regardless of agent).
	modelAgg := make(map[string]*reconcilePair)
	modelOrder := []string{}
	for _, p := range pairs {
		m := modelAgg[p.model]
		if m == nil {
			m = newReconcilePair("", p.model)
			modelAgg[p.model] = m
			modelOrder = append(modelOrder, p.model)
		}
		mergeReconcilePair(m, p)
	}
	sort.Strings(modelOrder)
	for _, model := range modelOrder {
		m := modelAgg[model]
		row := renderReconcileRow(m)
		if row.TranscriptTokens != nil || row.WireTokens != nil {
			if row.WireCostUSD == nil && row.WireTokens != nil {
				unknown[model] = true
			}
			if row.TranscriptCostUSD == nil && row.TranscriptTokens != nil {
				unknown[model] = true
			}
		}
		byModel = append(byModel, row)
	}

	// Per-agent rows: sum each agent's pairs. Cost is summed per pair so an
	// agent spanning models is priced per model, not at one model's rate.
	agentPairs := make(map[string][]*reconcilePair)
	agentOrder := []string{}
	for _, p := range pairs {
		if _, ok := agentPairs[p.agent]; !ok {
			agentOrder = append(agentOrder, p.agent)
		}
		agentPairs[p.agent] = append(agentPairs[p.agent], p)
	}
	sort.Strings(agentOrder)
	for _, agent := range agentOrder {
		rows := agentPairs[agent]
		combined := newReconcilePair(agent, "")
		var wireCost, transcriptCost float64
		var wireCostSeen, transcriptCostSeen bool
		wireCostComplete, transcriptCostComplete := true, true
		for _, p := range rows {
			mergeReconcilePair(combined, p)
			wc, wUnknown := pairCost(p, true)
			tc, tUnknown := pairCost(p, false)
			if p.wireRequests > 0 {
				if wUnknown {
					wireCostComplete = false
				} else {
					wireCost += wc
					wireCostSeen = true
				}
			}
			if p.transcriptSessions > 0 {
				if tUnknown {
					transcriptCostComplete = false
				} else {
					transcriptCost += tc
					transcriptCostSeen = true
				}
			}
		}
		row := renderReconcileRow(combined)
		row.Model = ""
		row.WireCostUSD = nil
		if wireCostSeen && wireCostComplete {
			v := wireCost
			row.WireCostUSD = &v
		}
		row.TranscriptCostUSD = nil
		if transcriptCostSeen && transcriptCostComplete {
			v := transcriptCost
			row.TranscriptCostUSD = &v
		}
		row.DeltaCostUSD = nil
		if row.WireCostUSD != nil && row.TranscriptCostUSD != nil {
			v := *row.WireCostUSD - *row.TranscriptCostUSD
			row.DeltaCostUSD = &v
		}
		byAgent = append(byAgent, row)
	}

	for m := range unknown {
		unknownPriceModels = append(unknownPriceModels, m)
	}
	sort.Strings(unknownPriceModels)
	return byAgent, byModel, unknownPriceModels
}

// mergeReconcilePair adds src's accumulators into dst.
func mergeReconcilePair(dst, src *reconcilePair) {
	dst.backend = noteReconcileBackend(dst.backend, src.backend)
	dst.wireInput += src.wireInput
	dst.wireOutput += src.wireOutput
	dst.wireCacheRead += src.wireCacheRead
	dst.wireCacheCreate += src.wireCacheCreate
	dst.wireRequests += src.wireRequests
	dst.wireGateway = dst.wireGateway || src.wireGateway

	dst.transcriptInput += src.transcriptInput
	dst.transcriptOutput += src.transcriptOutput
	dst.transcriptCacheRead += src.transcriptCacheRead
	dst.transcriptCacheCreate += src.transcriptCacheCreate
	dst.transcriptSessions += src.transcriptSessions
	dst.transcriptGateway = dst.transcriptGateway || src.transcriptGateway

	for k, v := range src.buckets {
		dst.buckets[k] += v
	}
	for k, v := range src.winners {
		dst.winners[k] += v
	}
}

// renderReconcileRow turns a pair into a row with nullable sides and delta.
func renderReconcileRow(p *reconcilePair) ReconcileRow {
	row := ReconcileRow{
		Agent:              p.agent,
		Backend:            p.backend,
		Model:              p.model,
		WireRequests:       p.wireRequests,
		TranscriptSessions: p.transcriptSessions,
		Winners:            cloneCounts(p.winners),
		Buckets:            cloneBucketCounts(p.buckets),
	}
	if p.wireRequests > 0 {
		v := p.wireTokens()
		row.WireTokens = &v
		if usd, unknown := pairCost(p, true); !unknown {
			row.WireCostUSD = &usd
		}
	}
	if p.transcriptSessions > 0 {
		v := p.transcriptTokens()
		row.TranscriptTokens = &v
		if usd, unknown := pairCost(p, false); !unknown {
			row.TranscriptCostUSD = &usd
		}
	}
	if row.WireTokens != nil && row.TranscriptTokens != nil {
		d := *row.WireTokens - *row.TranscriptTokens
		row.DeltaTokens = &d
	}
	if row.WireCostUSD != nil && row.TranscriptCostUSD != nil {
		d := *row.WireCostUSD - *row.TranscriptCostUSD
		row.DeltaCostUSD = &d
	}
	return row
}

// pairCost prices one side of a pair at list price. unknown is true when the
// model has no price; the caller then reports no cost rather than $0.
func pairCost(p *reconcilePair, wire bool) (usd float64, unknown bool) {
	if wire {
		if p.wireRequests == 0 {
			return 0, true
		}
		usd, src := EstimateCostWithSource(p.model, p.wireGateway,
			p.wireInput, p.wireOutput, p.wireCacheRead, p.wireCacheCreate)
		return usd, src == PriceSourceUnknown
	}
	if p.transcriptSessions == 0 {
		return 0, true
	}
	usd, src := EstimateCostWithSource(p.model, p.transcriptGateway,
		p.transcriptInput, p.transcriptOutput, p.transcriptCacheRead, p.transcriptCacheCreate)
	return usd, src == PriceSourceUnknown
}

func cloneCounts(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneBucketCounts(in map[ReconcileBucket]int) map[ReconcileBucket]int {
	out := make(map[ReconcileBucket]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
