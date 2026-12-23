package tokens

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
)

// Source is the seam between the token collector and the code that reads raw
// usage for one backend. It is stage 1 of the accepted ccusage sourcing design
// (src/docs/design/token-metering-ccusage.md, "Phased implementation plan";
// workstream #26111): every scanner the collector reads today is wrapped
// behind this interface with no behavior change, so a later stage can add a
// ccusage-backed implementation of the same interface behind a disabled flag,
// parallel-run it against these sources, and cut over backend by backend
// without touching the collector's scan path again.
//
// Contract for implementations (design doc, "Security and supply-chain
// considerations" and "Open questions"):
//
//   - Scan returns normalized usage as an *AggregateSummary ready for
//     MergeAggregates: per-session entries carrying agent, model and backend,
//     so Hive's attribution (path-to-agent mapping, session de-dupe, per-agent
//     and per-model aggregation) survives parser replacement.
//   - A non-nil error means the source as a whole failed. A source scanning
//     several trees reports per-tree failures through the collector
//     diagnostics instead of failing the whole scan.
//   - Implementations must be safe for repeated Scan calls from the
//     collector's single scan goroutine (the wrapped scanners already are).
//   - A ccusage implementation must map its project paths through the Hive
//     detector (AgentFromTmuxEnv / HiveAgentDetector) so per-agent and
//     per-repo accounting survive the parser swap.
//
// The ADR-0027 wire ledger is deliberately not a Source: its rows defer to
// transcript observations of the same request, so its contribution cannot be
// separated into an independent aggregate. It is wrapped as the seam's
// precedence-merging variant instead (wireLedgerSource below), which the
// ccusage cutover never replaces — ccusage replaces per-backend transcript
// scanners, not the proxy's wire observations.
type Source interface {
	// Name is the backend label used in diagnostics and, from the ccusage
	// workstream, in source-mode configuration (tokens.source.mode).
	Name() string
	// Scan returns the source's usage for one scan cycle.
	Scan() (*AggregateSummary, error)
}

// Source names: the backend labels the collector configures today. They are
// the labels diagnostics report and (from the ccusage workstream) the values
// tokens.source.mode and its backend lists are matched against.
const (
	sourceSessions = "sessions"
	sourceCline    = "cline"
	sourceCodex    = "codex"
	sourceClaude   = "claude"
	sourceCopilot  = "copilot"
	sourceBob      = "bob"
	sourceGemini   = "gemini"
	sourceSandbox  = "sandbox"
	sourceWire     = "wire"
)

// sessionsSource reads the flat JSONL session entries of the collector's base
// sessions directory (the cumulative inference/copilot sink).
type sessionsSource struct {
	dir      string
	detector func(string) string
}

func (s sessionsSource) Name() string { return sourceSessions }

func (s sessionsSource) Scan() (*AggregateSummary, error) {
	return CollectFromDir(s.dir, s.detector)
}

// clineUsageSource reads one Cline home's usage directory. Turn directory
// names are local to a home, so session IDs are namespaced with the path
// before the shared collector deduplicates sessions.
type clineUsageSource struct {
	dir      string
	detector func(string) string
}

func (s clineUsageSource) Name() string { return sourceCline }

func (s clineUsageSource) Scan() (*AggregateSummary, error) {
	recorded, err := CollectFromDir(s.dir, s.detector)
	if err != nil {
		return nil, err
	}
	for i := range recorded.Sessions {
		recorded.Sessions[i].SessionID = fmt.Sprintf("cline-%x-%s", sha256.Sum256([]byte(s.dir)), recorded.Sessions[i].SessionID)
	}
	return recorded, nil
}

// codexSource reads per-agent Codex rollout usage under one homes root. Only
// usage at or after the hive's codex metering start is counted; the collector
// computes and persists that marker (see codexMeteringSince).
type codexSource struct {
	homesRoot string
	sinceMs   int64
}

func (s codexSource) Name() string { return sourceCodex }

func (s codexSource) Scan() (*AggregateSummary, error) {
	return ScanCodexRollouts(s.homesRoot, s.sinceMs)
}

// claudeTreeSource scans one Claude session tree: the shared .claude/projects
// directory or one per-agent tree beside it (hivecommons/hive#17031).
type claudeTreeSource struct {
	tree SessionTree
}

func (s claudeTreeSource) Name() string { return sourceClaude }

func (s claudeTreeSource) Scan() (*AggregateSummary, error) {
	return ScanClaudeSessionTree(s.tree.Dir, s.tree.Agent)
}

// copilotTreeSource scans one Copilot session tree, honoring the live-capture
// deferral options the collector derives each scan.
type copilotTreeSource struct {
	tree SessionTree
	opts CopilotScanOptions
}

func (s copilotTreeSource) Name() string { return sourceCopilot }

func (s copilotTreeSource) Scan() (*AggregateSummary, error) {
	return ScanCopilotSessionTree(s.tree.Dir, s.opts)
}

// bobTreeSource scans one bobshell state tree.
type bobTreeSource struct {
	tree   SessionTree
	logger *slog.Logger
}

func (s bobTreeSource) Name() string { return sourceBob }

func (s bobTreeSource) Scan() (*AggregateSummary, error) {
	return ScanBobSessionTree(s.tree.Dir, s.tree.Agent, s.logger)
}

// geminiTreeSource scans one Gemini CLI home's chat recordings, reusing the
// parsed-recording cache the collector keeps between scans.
type geminiTreeSource struct {
	tree   SessionTree
	logger *slog.Logger
	cache  *geminiScanCache
}

func (s geminiTreeSource) Name() string { return sourceGemini }

func (s geminiTreeSource) Scan() (*AggregateSummary, error) {
	return scanGeminiSessionTree(s.tree.Dir, s.tree.Agent, s.logger, s.cache)
}

// sandboxSource reads the sandbox run history (crux/agent sandbox-runs) so
// usage reported by podman and Job sandbox kicks is attributed like any other
// session.
type sandboxSource struct {
	path string
}

func (s sandboxSource) Name() string { return sourceSandbox }

func (s sandboxSource) Scan() (*AggregateSummary, error) {
	return ScanSandboxRuns(s.path)
}

// wireLedgerSource is the seam's variant for the one current source whose
// contribution cannot be an independent aggregate: the ADR-0027 wire ledger
// (hivecommons/hive#21094). Wire rows defer to transcript observations of the
// same request, so the ledger is merged against the complete transcript side
// by the collector, after every transcript tree is in agg. It implements the
// seam's identity (Name) but merges through MergeInto rather than Scan; the
// ccusage source does not need this variant.
type wireLedgerSource struct {
	rows   []wireLedgerRow
	logger *slog.Logger
}

func (s wireLedgerSource) Name() string { return sourceWire }

// MergeInto folds the ledger's rows into agg under the ADR-0027 precedence
// rule; see mergeWireLedger.
func (s wireLedgerSource) MergeInto(agg *AggregateSummary) {
	mergeWireLedger(agg, s.rows, s.logger)
}

// mergeSourceUsage merges one Scan result into agg under the collector's
// standing rule: a source that measured nothing (a nil aggregate or zero
// sessions) adds nothing, and a failed source was already reported through
// diagnostics by the caller.
func mergeSourceUsage(agg, src *AggregateSummary) {
	if src != nil && src.SessionCount > 0 {
		MergeAggregates(agg, src)
	}
}
