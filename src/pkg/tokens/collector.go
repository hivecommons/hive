package tokens

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type SessionEntry struct {
	Type          string `json:"type"`
	Model         string `json:"model,omitempty"`
	CacheCreation int64  `json:"cache_creation,omitempty"`
	CacheRead     int64  `json:"cache_read,omitempty"`
	InputTokens   int64  `json:"input_tokens,omitempty"`
	OutputTokens  int64  `json:"output_tokens,omitempty"`
	Message       string `json:"message,omitempty"`
	Role          string `json:"role,omitempty"`
	// Timestamp is the per-entry event time as an ISO 8601 / RFC 3339 string
	// (the same wire format the Claude and Copilot session files use). It is
	// optional; entries without one simply don't contribute to the session's
	// FirstActive/LastActive bracket.
	Timestamp string `json:"timestamp,omitempty"`
	// Agent, when set, pins the session to a specific agent instead of
	// relying on keyword detection from the first user message. Inference
	// (bare-mode) agents set this so the translator-written usage records
	// attribute cleanly. Normal Claude/Copilot session files omit it.
	Agent string `json:"agent,omitempty"`
	// Backend pins collector-generated session files (for example MITM
	// Copilot live capture) to their producing backend.
	Backend string `json:"backend,omitempty"`
	// Coalesced carries UsageEvent coalescing metadata when the inference sink
	// rewrites a bounded per-request timeline.
	Coalesced int `json:"coalesced,omitempty"`
	// RequestID is the upstream/request identity when the source format carries
	// one. Transcript session files usually do not, so it is normally empty; a
	// wire ledger row can join to a transcript event when it is present
	// (ADR-0027 section 2).
	RequestID string `json:"request_id,omitempty"`
}

// UsageEvent is one timestamped slice of token usage inside a session — the
// per-assistant-message grain that the Claude session files record and that
// every scanner previously summed away. Retaining it is what makes intra-session
// analysis possible: burn-rate curves over the life of a run, and (see
// pkg/dashboard/repo_cost.go) attributing a session's cost to the repos an agent
// actually touched while it was spending.
//
// TimestampMs is unix-milliseconds. An event whose source line carried no
// parseable timestamp is still emitted with TimestampMs 0 so its tokens are
// never lost; consumers that need ordering must treat 0 as "unknown time" and
// refuse to place it in an interval rather than sorting it to the front.
type UsageEvent struct {
	TimestampMs int64  `json:"ts_ms"`
	Model       string `json:"model,omitempty"`
	// Coalesced counts how many raw per-message events this entry represents.
	// It is 1 for an untouched event and >1 for a bucket produced by
	// coalescing (see maxUsageEventsPerSession). It is never 0 for a real event.
	Coalesced   int   `json:"coalesced,omitempty"`
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cache_read"`
	CacheCreate int64 `json:"cache_create"`
	// RequestID is the request identity when the source carries one. It is
	// empty for ordinary CLI transcripts, which is why the wire/transcript join
	// in ADR-0027 is best effort.
	RequestID string `json:"request_id,omitempty"`
	// MeasureSource names who measured this event (wire/transcript/reconciled).
	// Empty for pre-P2 inputs and omitted from JSON, so a transcript-only scan
	// serialises exactly as before.
	MeasureSource string `json:"measure_source,omitempty"`
}

// Total is the sum of the four token counts, matching how SessionSummary
// computes TotalTokens.
func (u UsageEvent) Total() int64 {
	return u.Input + u.Output + u.CacheRead + u.CacheCreate
}

type SessionSummary struct {
	SessionID    string `json:"session_id"`
	Agent        string `json:"agent"`
	Model        string `json:"model"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CacheRead    int64  `json:"cache_read"`
	CacheCreate  int64  `json:"cache_create"`
	TotalTokens  int64  `json:"total_tokens"`
	Messages     int    `json:"messages"`
	// MeasureSource names who measured this session (wire/transcript/
	// reconciled). Empty on the pre-P2 path and omitted from JSON, which keeps a
	// transcript-only aggregate byte-identical.
	MeasureSource string `json:"measure_source,omitempty"`
	// BillingBasis is what the money means (cash/avoided/unknown). P2 never
	// claims better than unknown; it is omitted unless the session came from
	// the wire.
	BillingBasis string `json:"billing_basis,omitempty"`
	// PriceCatalogPin is the catalog commit/table date the row was priced
	// against (#21082), when the source recorded one.
	PriceCatalogPin string `json:"price_catalog_pin,omitempty"`
	// FirstActive / LastActive bracket the session in time: the earliest and
	// latest event timestamps seen while parsing, as unix-milliseconds stamps
	// (0 when the scanner could not determine them).
	FirstActive int64 `json:"first_active,omitempty"`
	LastActive  int64 `json:"last_active,omitempty"`

	// Backend names the tool that produced this session ("claude", "copilot",
	// "bob", "inference", ""). Consumers use it to tell which sessions carry a
	// usable Usage timeline; "" means an older/flat-format session of unknown
	// provenance and must be treated as NOT time-resolved.
	Backend string `json:"backend,omitempty"`

	// Usage is the time-ordered per-message/per-request usage timeline,
	// populated only by scanners/sinks that can observe the grain (Claude
	// sessions and MITM-captured Copilot completions). It is ADDITIVE: the
	// summed fields above remain the
	// authoritative session totals and are unchanged by its presence. When
	// non-empty its token sums equal the summed fields exactly, so a consumer
	// may use either but must never add both.
	//
	// Bounded by maxUsageEventsPerSession via coalescing, never truncation:
	// tokens are preserved even when individual message boundaries are not.
	Usage []UsageEvent `json:"usage,omitempty"`

	// UsageCoalesced is how many raw per-message events were folded into
	// coarser buckets to keep Usage within maxUsageEventsPerSession. 0 means
	// the timeline is at full per-message fidelity. It is reported rather than
	// hidden because a silently-degraded timeline would make an interval join
	// look more precise than it is.
	UsageCoalesced int `json:"usage_coalesced,omitempty"`

	// Subagent is set when this session IS a subagent transcript, naming the
	// subagent and the session that spawned it. Nil for a normal session and
	// for a transcript whose format carries no reliable subagent identity.
	// Additive only: this session's token fields are unchanged.
	Subagent *SubagentAttribution `json:"subagent,omitempty"`

	// Subagents holds one token and cost row per subagent whose usage belongs
	// to this session: linked subagent transcripts plus subagent records
	// inlined in this transcript. It is ADDITIVE attribution, never a second
	// total — the tokens are already in this session's summed fields or in the
	// linked subagent session's fields. A consumer must never add these rows to
	// TotalTokens. Empty for a session with no attributable subagents, so such
	// a session serialises exactly as it did before this field existed.
	Subagents []SubagentUsage `json:"subagents,omitempty"`
}

// stripUsageTimelines returns a shallow copy of agg whose sessions carry no
// Usage timeline, for persistence only.
//
// The timeline is a LIVE-ONLY structure. It is rebuilt from the source session
// JSONL on every scan, so persisting it buys nothing on restart — but it would
// cost a great deal: up to maxUsageEventsPerSession events per Claude session
// at ~60-90 bytes of JSON each, re-marshalled and rewritten to
// /data/token-summary.json every scanInterval. On a hive with many sessions
// that turns a modest snapshot into a multi-megabyte write every 30 seconds,
// for data that is discarded and recomputed at the next scan anyway.
//
// UsageCoalesced is likewise dropped: it describes a timeline that is not
// present, and keeping it would imply a fidelity claim about nothing.
//
// The summed token fields are untouched, so a restored snapshot is exactly as
// complete as it was before the timeline existed. A restored session therefore
// has Backend set but Usage empty, which the repo-cost join treats as
// not-time-resolved and reports under backend_unsupported rather than
// silently dropping or misattributing its tokens unless its source can
// rebuild the timeline again (as live Copilot capture does).
func stripUsageTimelines(agg *AggregateSummary) *AggregateSummary {
	if agg == nil {
		return nil
	}
	out := *agg
	out.Sessions = make([]SessionSummary, len(agg.Sessions))
	copy(out.Sessions, agg.Sessions)
	for i := range out.Sessions {
		out.Sessions[i].Usage = nil
		out.Sessions[i].UsageCoalesced = 0
	}
	return &out
}

// UsageTotal sums the retained usage timeline. It exists so tests and consumers
// can assert the timeline reconciles against TotalTokens without duplicating the
// summation. Returns 0 for a session with no timeline.
func (s *SessionSummary) UsageTotal() int64 {
	var t int64
	for _, u := range s.Usage {
		t += u.Total()
	}
	return t
}

// AgentModelBucket holds per-agent or per-model token breakdown.
type AgentModelBucket struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cache_read"`
	CacheCreate int64 `json:"cache_create"`
	Messages    int   `json:"messages"`
	Sessions    int   `json:"sessions"`
	// MeasureSource names who measured the rows in this bucket. It is empty on
	// the pre-P2 path (omitted from JSON) and "mixed" when the bucket spans
	// more than one source.
	MeasureSource string `json:"measure_source,omitempty"`
}

type AggregateSummary struct {
	TotalTokens      int64                        `json:"total_tokens"`
	TotalInput       int64                        `json:"total_input"`
	TotalOutput      int64                        `json:"total_output"`
	TotalCacheRead   int64                        `json:"total_cache_read"`
	TotalCacheCreate int64                        `json:"total_cache_create"`
	TotalMessages    int                          `json:"total_messages"`
	ByAgent          map[string]int64             `json:"by_agent"`
	ByModel          map[string]int64             `json:"by_model"`
	ByAgentDetail    map[string]*AgentModelBucket `json:"by_agent_detail"`
	ByModelDetail    map[string]*AgentModelBucket `json:"by_model_detail"`
	Sessions         []SessionSummary             `json:"sessions"`
	SessionCount     int                          `json:"session_count"`
	// MeasureSource names the winning source of the total: wire, transcript,
	// reconciled, or mixed when the total spans more than one source. All P2
	// provenance fields are empty on the pre-P2 (transcript-only or ledger-off)
	// path and omitted from JSON, so existing totals are byte-identical.
	MeasureSource string `json:"measure_source,omitempty"`
	// MeasureSources is the set of sources a mixed total spans, ascending.
	MeasureSources []string `json:"measure_sources,omitempty"`
	// Mixed marks a total that sums rows measured by more than one source, so
	// the dashboard can show a mixed chip instead of a single-source claim.
	Mixed bool `json:"measure_mixed,omitempty"`
	// ByMeasureSource is the per-source token split behind a mixed total.
	ByMeasureSource map[string]int64 `json:"by_measure_source,omitempty"`
	// BillingBasis is unknown in P2: the proxy cannot observe whether a
	// request was metered or subscription-covered.
	BillingBasis string `json:"billing_basis,omitempty"`
	// BobRecordedCoins is the Bobcoins bobshell 2.x recorded per agent
	// (bob_store.go). bobshell 2.x stores no input/output tokens, so these are
	// part of no token total; add them to any coin estimate made from tokens.
	BobRecordedCoins map[string]float64 `json:"bob_recorded_coins,omitempty"`
}

// Diagnostics is the collector's non-secret explanation channel for consumers
// that need to distinguish "zero tokens because nothing used a model" from
// "zero tokens because metering itself is unhealthy".
type Diagnostics struct {
	LastScanError        string `json:"last_scan_error,omitempty"`
	LastClaudeScanError  string `json:"last_claude_scan_error,omitempty"`
	LastCopilotScanError string `json:"last_copilot_scan_error,omitempty"`
	LastBobScanError     string `json:"last_bob_scan_error,omitempty"`
	LastGeminiScanError  string `json:"last_gemini_scan_error,omitempty"`
	LastCodexScanError   string `json:"last_codex_scan_error,omitempty"`
	LastSandboxScanError string `json:"last_sandbox_scan_error,omitempty"`
	LiveCaptureEnabled   bool   `json:"live_capture_enabled,omitempty"`
	// SourceDiff is the last report-only ccusage parallel run (#26111 stage 3);
	// nil unless tokens.source runs it. It changes no total.
	SourceDiff *SourceDiffReport `json:"source_diff,omitempty"`
}

const (
	defaultScanInterval = 30 * time.Second
)

// defaultPersistPath is the PVC location of the token summary snapshot.
// It is a var (not a const) only so tests can point it at a temp path;
// production always uses the fixed /data/token-summary.json location.
var defaultPersistPath = "/data/token-summary.json"

type Collector struct {
	sessionsDir               string
	claudeSessionsDir         string
	copilotSessionsDir        string
	bobSessionsDir            string
	geminiSessionsDir         string
	clineHomesRoot            string
	codexHomesRoot            string
	sandboxRunHistoryPath     string
	copilotLiveCaptureSinceMs int64
	// wireLedgerPath, when non-empty, is the ADR-0027 P2 wire ledger to read.
	// Production sets it only when tokens.wire_ledger.enabled is on; empty
	// leaves the cumulative sink scan byte-identical.
	wireLedgerPath string
	persistPath    string
	detector       func(string) string
	logger         *slog.Logger
	mu             sync.RWMutex
	latest         *AggregateSummary
	// wireReport is the last scan's ADR-0027 P4 reconciliation report (read-only,
	// diagnostic). nil unless the wire ledger was active for that scan.
	wireReport   *WireReconcileReport
	errorStreaks map[string]int
	// claudeTreeErrs is the last error logged per Claude session tree, so a
	// persistent failure (an unreadable per-UID tree, #19307) is logged once
	// when it starts and once when it clears, not on every 30s scan.
	claudeTreeErrs map[string]string
	// claudeScanStarved is set while the host cannot start the su-exec helper
	// (isProcessStartFailure). Only the scan goroutine uses it.
	claudeScanStarved bool
	// codexScanErr is the last codex rollout scan error logged, and
	// codexSinceMs the cached codex metering start (codex_scanner.go). Both
	// are used only by the scan goroutine.
	codexScanErr     string
	codexSinceMs     int64
	bobLedger        *bobCoinLedger    // bob_store.go; scan goroutine only
	bobStoreErrs     map[string]string // last error logged per bob store
	diagnostics      Diagnostics
	scanInterval     time.Duration
	prevSessionCount int
	prevTotalTokens  int64
	prevByAgent      map[string]int64
	// launchLog, when attached, records which issue/PR/head SHA each delivered
	// kick was launched for (see launch.go). Attribution only — never a gate.
	launchLog *LaunchLog

	// geminiCache keeps parsed Gemini recordings between scans, keyed on
	// (path, size, mtime); only the scan goroutine uses it.
	geminiCache *geminiScanCache

	// loadOnce guards the one-time restore of the persisted snapshot. The
	// load is deferred until first read (see Summary) instead of happening in
	// NewCollector so callers may redirect defaultPersistPath or call
	// SetPersistPath after construction — otherwise the constructor eagerly
	// reads the live /data/token-summary.json on a hive host and tests see
	// production data instead of a clean initial state (#4585).
	loadOnce sync.Once

	// diff is the report-only ccusage parallel run (source_diff.go).
	diff sourceDiffState
}

func NewCollector(sessionsDir string, logger *slog.Logger) *Collector {
	// A nil logger must not become a latent panic: loadSnapshot logs on the
	// first successful restore, which only happens on hosts where the snapshot
	// file exists — exactly the environments where a crash hurts most (#4664).
	if logger == nil {
		logger = slog.Default()
	}
	c := &Collector{
		sessionsDir:  sessionsDir,
		persistPath:  defaultPersistPath,
		detector:     DefaultAgentDetector,
		logger:       logger,
		scanInterval: defaultScanInterval,
		prevByAgent:  make(map[string]int64),
	}
	return c
}

// SetPersistPath overrides the default path for the token summary snapshot.
// Safe to call after construction and before first use: the persisted
// snapshot is loaded lazily on first Summary/scan, so the override wins even
// when set later than NewCollector (#4585).
func (c *Collector) SetPersistPath(path string) {
	c.persistPath = path
}

func (c *Collector) SetClaudeSessionsDir(dir string) {
	c.claudeSessionsDir = dir
}

func (c *Collector) SetCopilotSessionsDir(dir string) {
	c.copilotSessionsDir = dir
}

// SetSandboxRunHistoryPath points the collector at the sandbox run history
// (crux/agent sandbox-runs/runs.jsonl) so usage reported by podman and Job
// sandbox kicks is attributed to their agents like any other session.
func (c *Collector) SetSandboxRunHistoryPath(path string) {
	c.sandboxRunHistoryPath = path
}

// SetWireLedgerPath tells the collector to source wire usage from the
// append-only ledger at path instead of the cumulative inference/copilot sink
// files (ADR-0027 phase P2, #21094). An empty path (the default) disables the
// read and leaves the sink scan unchanged. The caller sets a path only when
// tokens.wire_ledger.enabled is on; the file must also exist for the read to
// become active, so enabling the knob before any traffic changes no total.
func (c *Collector) SetWireLedgerPath(path string) {
	c.mu.Lock()
	c.wireLedgerPath = path
	c.mu.Unlock()
}

// wireLedger returns the configured ledger path ("" when disabled).
func (c *Collector) wireLedger() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.wireLedgerPath
}

func (c *Collector) SetBobSessionsDir(dir string) {
	c.bobSessionsDir = dir
}

// SetGeminiSessionsDir points the collector at the shared Gemini CLI home
// (typically /data/home/.gemini). Its tmp/*/chats recordings, and those under
// every per-agent <home>/agents/<name>/.gemini beside it, are scanned for
// per-message token usage.
func (c *Collector) SetGeminiSessionsDir(dir string) {
	c.geminiSessionsDir = dir
	if c.geminiCache == nil {
		c.geminiCache = newGeminiScanCache()
	}
}

// SetCopilotLiveCapture tells the collector that the MITM proxy began recording
// Copilot token usage live (per completion) into the inference sink at
// sinceUnixMs. The copilot session-file scanner then defers token accrual to the
// sink ONLY for sessions that were still active at/after that moment (i.e. ones
// the proxy could actually have sniffed). Sessions that ended BEFORE live
// capture started were never seen by the sink, so the scanner must still count
// their session.shutdown ModelMetrics — otherwise all historical Copilot spend
// vanishes (the $18k→$394 regression). A sinceUnixMs of 0 disables the deferral
// entirely (always count shutdown tokens).
//
// Mutex-guarded so it can be called after Start (the scan goroutine reads it
// under the same lock).
func (c *Collector) SetCopilotLiveCapture(sinceUnixMs int64) {
	c.mu.Lock()
	c.copilotLiveCaptureSinceMs = sinceUnixMs
	c.diagnostics.LiveCaptureEnabled = sinceUnixMs > 0
	c.mu.Unlock()
}

// copilotLiveCaptureSince reads the live-capture start timestamp (ms), 0 if off.
func (c *Collector) copilotLiveCaptureSince() int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.copilotLiveCaptureSinceMs
}

func (c *Collector) Start(stop <-chan struct{}) {
	c.scan()
	ticker := time.NewTicker(c.scanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			c.scan()
		}
	}
}

func (c *Collector) scan() {
	// Restore the persisted snapshot once, BEFORE the first scan overwrites
	// c.latest, preserving the original constructor-time load order (#4585).
	c.mu.Lock()
	c.loadOnce.Do(c.loadSnapshot)
	c.mu.Unlock()

	agg, err := sessionsSource{dir: c.sessionsDir, detector: c.detector}.Scan()
	if err != nil {
		c.logger.Warn("token scan failed", "error", err)
		c.mu.Lock()
		c.diagnostics.LastScanError = err.Error()
		c.mu.Unlock()
		return
	}
	diag := Diagnostics{LiveCaptureEnabled: c.copilotLiveCaptureSince() > 0}
	treeSessions := map[string]int{}
	c.mergeClineUsage(agg)
	c.mergeCodexUsage(agg, &diag)

	// ADR-0027 phase P2 (#21094): when the wire ledger is enabled AND the file
	// exists, it is the wire source. Drop the cumulative inference/copilot sink
	// sessions first so the same requests are not counted twice; the default
	// path (knob off, or no ledger yet) leaves the sink scan untouched.
	wireRows, wireActive := readWireLedger(c.wireLedger(), c.logger)
	if wireActive {
		stripWireSinkSessions(agg)
	}

	if c.claudeSessionsDir != "" {
		// Shared tree plus every per-agent ~/.claude/projects: since
		// hivecommons/hive#17031 each agent's transcripts live under its own
		// HOME, so the shared path alone would miss every new session.
		starved := false
		for _, tree := range ClaudeSessionTrees(c.claudeSessionsDir) {
			claudeAgg, err := claudeTreeSource{tree: tree}.Scan()
			starved = c.noteClaudeTreeErr(tree.Dir, err) || starved
			if err != nil {
				diag.LastClaudeScanError = err.Error()
			} else {
				treeSessions[tree.Dir] = claudeAgg.SessionCount
				mergeSourceUsage(agg, claudeAgg)
			}
		}
		c.claudeScanStarved = starved
	}

	if c.copilotSessionsDir != "" {
		// The live sink's copilot-live-* files were just scanned into agg, so
		// the deferral predicate knows exactly which (agent, model) pairs the
		// proxy really captured; every other model keeps its shutdown totals.
		captured := copilotLiveCapturedFromAggregate(agg)
		if wireActive {
			// The sink sessions were just removed, so derive the same predicate
			// from the ledger. Skipping this would count a session observed from
			// its start from BOTH the ledger and its shutdown totals (the
			// $18k -> $394 regression).
			captured = wireLiveCapturedFromRows(wireRows)
		}
		since := c.copilotLiveCaptureSince()
		for _, tree := range CopilotSessionTrees(c.copilotSessionsDir) {
			copilotAgg, err := copilotTreeSource{tree: tree, opts: CopilotScanOptions{
				LiveCaptureSinceMs: since,
				LiveCaptured:       captured,
				DefaultAgent:       tree.Agent,
			}}.Scan()
			if err != nil {
				c.logger.Warn("copilot session scan failed", "dir", tree.Dir, "error", err)
				diag.LastCopilotScanError = err.Error()
			} else {
				mergeSourceUsage(agg, copilotAgg)
			}
		}
	}

	if c.bobSessionsDir != "" {
		// Per-agent consecutive model-call failure streaks (#5577/#5338),
		// derived from the same recordings this scan walks. Always stored
		// non-nil after a scan, so AgentErrorStreaks can distinguish
		// "measured, none failing" (empty) from "never scanned" (nil).
		streaks := make(map[string]int)
		now := time.Now()
		for _, tree := range BobSessionTrees(c.bobSessionsDir) {
			bobAgg, err := bobTreeSource{tree: tree, logger: c.logger}.Scan()
			if err != nil {
				c.logger.Warn("bob session scan failed", "dir", tree.Dir, "error", err)
				diag.LastBobScanError = err.Error()
			} else {
				mergeSourceUsage(agg, bobAgg)
			}
			for agent, n := range BobAgentErrorStreaksForTree(tree.Dir, tree.Agent, now) {
				if n > streaks[agent] {
					streaks[agent] = n
				}
			}
		}
		c.mu.Lock()
		c.errorStreaks = streaks
		c.mu.Unlock()
		agg.BobRecordedCoins = c.scanBobStores(&diag)
	}

	if c.geminiSessionsDir != "" {
		c.geminiCache.begin()
		for _, tree := range GeminiSessionTrees(c.geminiSessionsDir) {
			geminiAgg, err := geminiTreeSource{tree: tree, logger: c.logger, cache: c.geminiCache}.Scan()
			if err != nil {
				c.logger.Warn("gemini session scan failed", "dir", tree.Dir, "error", err)
				diag.LastGeminiScanError = err.Error()
			} else {
				treeSessions[filepath.Join(tree.Dir, "tmp")] = geminiAgg.SessionCount
				mergeSourceUsage(agg, geminiAgg)
			}
		}
		// Forget files no tree listed this scan (deleted, aged out, moved).
		c.geminiCache.prune()
	}

	if c.sandboxRunHistoryPath != "" {
		sandboxAgg, err := sandboxSource{path: c.sandboxRunHistoryPath}.Scan()
		if err != nil {
			c.logger.Warn("sandbox run history scan failed", "error", err)
			diag.LastSandboxScanError = err.Error()
		} else {
			mergeSourceUsage(agg, sandboxAgg)
		}
	}

	// Merge the wire ledger last: every transcript tree is in agg, so the
	// per-agent precedence rule sees the complete transcript side.
	if wireActive {
		// ADR-0027 phase P4 (#21096): snapshot the transcript side and build the
		// read-only reconciliation report BEFORE the merge mutates agg. The
		// report changes no total and gates nothing; it is diagnostic only.
		report := buildWireReconcileReport(agg, wireRows)
		c.mu.Lock()
		c.wireReport = report
		c.mu.Unlock()
		wireLedgerSource{rows: wireRows, logger: c.logger}.MergeInto(agg)
	} else {
		c.mu.Lock()
		c.wireReport = nil
		c.mu.Unlock()
	}

	// Link subagent sessions merged from different trees (a parent in the
	// shared tree and its subagent in a per-agent tree). Rows already linked
	// inside one tree are kept, never duplicated.
	linkSubagentSessions(agg)

	sessionDelta := agg.SessionCount - c.prevSessionCount
	tokenDelta := agg.TotalTokens - c.prevTotalTokens

	if sessionDelta != 0 || tokenDelta != 0 {
		attrs := []any{
			"sessions", agg.SessionCount,
			"session_delta", sessionDelta,
			"total_tokens", agg.TotalTokens,
			"token_delta", tokenDelta,
		}

		// Log per-agent token deltas for any agent whose count changed
		for agent, tokens := range agg.ByAgent {
			prev := c.prevByAgent[agent]
			if tokens != prev {
				attrs = append(attrs, "delta_"+agent, tokens-prev)
			}
		}

		c.logger.Info("token summary updated", attrs...)

		c.prevSessionCount = agg.SessionCount
		c.prevTotalTokens = agg.TotalTokens
		c.prevByAgent = make(map[string]int64, len(agg.ByAgent))
		for k, v := range agg.ByAgent {
			c.prevByAgent[k] = v
		}
	}

	c.mu.Lock()
	c.latest = agg
	c.diagnostics = diag
	c.mu.Unlock()

	c.saveSnapshot(agg)
	c.recordTreeSessions(treeSessions, agg)
	c.maybeRunSourceDiff(agg)
}

// noteClaudeTreeErr logs a Claude session tree's scan error when it differs
// from the last one logged for that tree, and logs recovery once. It reports
// whether err is the host refusing to start the helper: that is one host
// condition, so a stretch of it is one WARN (INFO after that) and not one per
// tree, which self-reported as unclassified_error_repeated
// (hivecommons/hive#27850). Only the scan goroutine calls it.
func (c *Collector) noteClaudeTreeErr(dir string, err error) bool {
	if isProcessStartFailure(err) {
		const msg = "claude session scan: host cannot start a process"
		if !c.claudeScanStarved {
			c.claudeScanStarved = true
			c.logger.Warn(msg, "dir", dir, "error", err)
		} else {
			c.logger.Info(msg, "dir", dir, "error", err)
		}
		return true
	}
	if c.claudeTreeErrs == nil {
		c.claudeTreeErrs = make(map[string]string)
	}
	prev, had := c.claudeTreeErrs[dir]
	if err == nil {
		if had {
			delete(c.claudeTreeErrs, dir)
			c.logger.Info("claude session scan recovered", "dir", dir)
		}
		return false
	}
	if msg := err.Error(); !had || msg != prev {
		c.claudeTreeErrs[dir] = msg
		c.logger.Warn("claude session scan failed", "dir", dir, "error", err)
	}
	return false
}

func (c *Collector) Diagnostics() Diagnostics {
	c.mu.RLock()
	d := c.diagnostics
	c.mu.RUnlock()
	d.SourceDiff = c.SourceDiff()
	return d
}

func (c *Collector) Summary() *AggregateSummary {
	// Restore the persisted snapshot once, on first read, under the write
	// lock so a concurrent reader never observes the load mid-write.
	c.mu.Lock()
	c.loadOnce.Do(c.loadSnapshot)
	c.mu.Unlock()

	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.latest
}

// WireReconcileReport returns the last scan's ADR-0027 phase P4 reconciliation
// report, or nil when the wire ledger was not active (the knob is off, or no
// ledger file exists yet). The report is read-only and diagnostic: it never
// changes a total and gates nothing. Callers must not mutate the returned value.
func (c *Collector) WireReconcileReport() *WireReconcileReport {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.wireReport
}

// AgentErrorStreaks returns the per-agent consecutive model-call failure
// streaks computed on the last scan (see BobAgentErrorStreaks). nil until a
// scan of a configured bob sessions dir has completed — callers (the
// heartbeat) forward that nil as "not measured", never as "no failures".
// The returned map is a copy.
func (c *Collector) AgentErrorStreaks() map[string]int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.errorStreaks == nil {
		return nil
	}
	out := make(map[string]int, len(c.errorStreaks))
	for k, v := range c.errorStreaks {
		out[k] = v
	}
	return out
}

// copilotLiveCapturedFromAggregate derives the live-capture predicate for the
// Copilot session scanner from the metrics-dir scan: an (agent, model) pair is
// "captured" when the MITM proxy's sink wrote a BackendCopilot session for that
// agent carrying usage for that model. Returns a predicate that is false for
// everything when agg holds no live Copilot sessions.
func copilotLiveCapturedFromAggregate(agg *AggregateSummary) func(agent, model string) bool {
	seen := map[string]map[string]bool{}
	if agg != nil {
		for _, sess := range agg.Sessions {
			if sess.Backend != BackendCopilot {
				continue
			}
			models := seen[sess.Agent]
			if models == nil {
				models = map[string]bool{}
				seen[sess.Agent] = models
			}
			if sess.Model != "" {
				models[sess.Model] = true
			}
			for _, u := range sess.Usage {
				if u.Model != "" {
					models[u.Model] = true
				}
			}
		}
	}
	return func(agent, model string) bool {
		return seen[agent][model]
	}
}

func CollectFromDir(sessionsDir string, agentDetector func(firstMsg string) string) (*AggregateSummary, error) {
	pattern := filepath.Join(sessionsDir, "*.jsonl")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("globbing session files: %w", err)
	}

	agg := &AggregateSummary{
		ByAgent:       make(map[string]int64),
		ByModel:       make(map[string]int64),
		ByAgentDetail: make(map[string]*AgentModelBucket),
		ByModelDetail: make(map[string]*AgentModelBucket),
	}

	for _, file := range files {
		summary, err := parseSessionFile(file, agentDetector)
		if err != nil {
			continue
		}
		if summary.TotalTokens == 0 {
			continue
		}

		agg.Sessions = append(agg.Sessions, *summary)
		agg.TotalTokens += summary.TotalTokens
		agg.TotalInput += summary.InputTokens
		agg.TotalOutput += summary.OutputTokens
		agg.TotalCacheRead += summary.CacheRead
		agg.TotalCacheCreate += summary.CacheCreate
		agg.TotalMessages += summary.Messages
		agg.ByAgent[summary.Agent] += summary.TotalTokens
		agg.ByModel[summary.Model] += summary.TotalTokens

		// Per-agent detail
		ab, ok := agg.ByAgentDetail[summary.Agent]
		if !ok {
			ab = &AgentModelBucket{}
			agg.ByAgentDetail[summary.Agent] = ab
		}
		ab.Input += summary.InputTokens
		ab.Output += summary.OutputTokens
		ab.CacheRead += summary.CacheRead
		ab.CacheCreate += summary.CacheCreate
		ab.Messages += summary.Messages
		ab.Sessions++

		// Per-model detail
		mb, ok := agg.ByModelDetail[summary.Model]
		if !ok {
			mb = &AgentModelBucket{}
			agg.ByModelDetail[summary.Model] = mb
		}
		mb.Input += summary.InputTokens
		mb.Output += summary.OutputTokens
		mb.CacheRead += summary.CacheRead
		mb.CacheCreate += summary.CacheCreate
		mb.Messages += summary.Messages
		mb.Sessions++
	}

	agg.SessionCount = len(agg.Sessions)
	return agg, nil
}

func parseSessionFile(path string, agentDetector func(string) string) (*SessionSummary, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only fd; nothing to lose on close error

	sessionID := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	summary := &SessionSummary{
		SessionID: sessionID,
		Agent:     "unknown",
	}

	scanner := bufio.NewScanner(f)
	const maxScanBufSize = 10 * 1024 * 1024
	scanner.Buffer(make([]byte, 0, maxScanBufSize), maxScanBufSize)

	firstUserMsg := ""
	explicitAgent := ""
	explicitBackend := ""
	var timeline usageTimeline
	// FirstActive/LastActive are the min/max parseable entry timestamps, not
	// the first/last line seen: flat-format files are append-mostly but not
	// guaranteed ordered (atomic rewrites and merged records can interleave),
	// so line position is not a reliable recency signal. Unparseable or absent
	// timestamps contribute nothing, leaving 0 when no entry carries one.
	var firstTimestamp, lastTimestamp int64
	for scanner.Scan() {
		var entry SessionEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			continue
		}

		if ts := parseTimestampToUnixMilli(entry.Timestamp); ts > 0 {
			if ts > lastTimestamp {
				lastTimestamp = ts
			}
			if firstTimestamp == 0 || ts < firstTimestamp {
				firstTimestamp = ts
			}
		}

		if entry.Agent != "" && explicitAgent == "" {
			explicitAgent = entry.Agent
		}
		if entry.Backend != "" && explicitBackend == "" {
			explicitBackend = entry.Backend
		}

		if entry.Role == "user" && firstUserMsg == "" {
			firstUserMsg = entry.Message
		}

		if entry.Model != "" && summary.Model == "" {
			summary.Model = entry.Model
		}

		summary.InputTokens += entry.InputTokens
		summary.OutputTokens += entry.OutputTokens
		summary.CacheRead += entry.CacheRead
		summary.CacheCreate += entry.CacheCreation
		if entry.InputTokens > 0 || entry.OutputTokens > 0 || entry.CacheRead > 0 || entry.CacheCreation > 0 {
			timeline.add(UsageEvent{
				TimestampMs: parseTimestampToUnixMilli(entry.Timestamp),
				Model:       entry.Model,
				Coalesced:   entry.Coalesced,
				RequestID:   entry.RequestID,
				Input:       entry.InputTokens,
				Output:      entry.OutputTokens,
				CacheRead:   entry.CacheRead,
				CacheCreate: entry.CacheCreation,
			})
		}

		if entry.Role == "user" || entry.Role == "assistant" {
			summary.Messages++
		}
	}

	summary.TotalTokens = summary.InputTokens + summary.OutputTokens + summary.CacheRead + summary.CacheCreate
	summary.FirstActive = firstTimestamp
	summary.LastActive = lastTimestamp
	summary.Usage, summary.UsageCoalesced = timeline.finish()
	if explicitBackend != "" {
		summary.Backend = explicitBackend
	} else {
		base := filepath.Base(path)
		switch {
		case strings.HasPrefix(base, inferenceSessionFilePrefix):
			summary.Backend = BackendInference
		case strings.HasPrefix(base, copilotLiveSessionFilePrefix):
			summary.Backend = BackendCopilot
		}
	}

	if explicitAgent != "" {
		summary.Agent = explicitAgent
	} else if agentDetector != nil && firstUserMsg != "" {
		summary.Agent = agentDetector(firstUserMsg)
	}

	return summary, nil
}

func (c *Collector) loadSnapshot() {
	if c.persistPath == "" {
		return
	}
	data, err := os.ReadFile(c.persistPath)
	if err != nil {
		return
	}
	var agg AggregateSummary
	if err := json.Unmarshal(data, &agg); err != nil {
		c.logger.Warn("failed to parse token snapshot", "path", c.persistPath, "error", err)
		return
	}
	if agg.ByAgent == nil {
		agg.ByAgent = make(map[string]int64)
	}
	if agg.ByModel == nil {
		agg.ByModel = make(map[string]int64)
	}
	if agg.ByAgentDetail == nil {
		agg.ByAgentDetail = make(map[string]*AgentModelBucket)
	}
	if agg.ByModelDetail == nil {
		agg.ByModelDetail = make(map[string]*AgentModelBucket)
	}
	c.latest = &agg
	c.logger.Info("loaded token snapshot", "path", c.persistPath, "sessions", agg.SessionCount, "total_tokens", agg.TotalTokens)
}

func (c *Collector) saveSnapshot(agg *AggregateSummary) {
	if c.persistPath == "" || agg == nil {
		return
	}
	data, err := json.Marshal(stripUsageTimelines(agg))
	if err != nil {
		c.logger.Warn("failed to marshal token snapshot", "error", err)
		return
	}
	tmpPath := c.persistPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		c.logger.Warn("failed to write token snapshot", "path", tmpPath, "error", err)
		return
	}
	if err := os.Rename(tmpPath, c.persistPath); err != nil {
		c.logger.Warn("failed to rename token snapshot", "error", err)
	}
}

var detectMu sync.RWMutex
var configuredDetectKeywords map[string][]string

// SetDetectKeywords sets the agent detection keyword map from config.
func SetDetectKeywords(keywords map[string][]string) {
	detectMu.Lock()
	defer detectMu.Unlock()
	configuredDetectKeywords = keywords
}

var defaultDetectKeywords = map[string][]string{
	"scanner":       {"scanner", "triage", "issue", "bug"},
	"ci-maintainer": {"ci-maintainer", "review", "ci", "coverage", "ga4"},
	"architect":     {"architect", "rfc", "refactor"},
	"outreach":      {"outreach", "adopters", "community"},
	"supervisor":    {"supervisor", "sweep", "monitor"},
	"sec-check":     {"security", "sec-check", "vulnerability"},
}

func DefaultAgentDetector(firstMsg string) string {
	lower := strings.ToLower(firstMsg)

	detectMu.RLock()
	agents := configuredDetectKeywords
	detectMu.RUnlock()
	if len(agents) == 0 {
		agents = defaultDetectKeywords
	}

	for agent, keywords := range agents {
		for _, kw := range keywords {
			if strings.Contains(lower, kw) {
				return agent
			}
		}
	}
	return "unknown"
}
