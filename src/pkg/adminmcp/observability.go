package adminmcp

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// Admin MCP tool-call observability (hivecommons/hive#26057).
//
// Every tools/call outcome is counted, and logged when the transport hands
// the dispatcher a logger. Before this, a failing admin tool call was
// serialized into its JSON-RPC response body and answered with HTTP 200, so
// no server-side signal existed at all: no log line, no counter, and the
// dashboard request log recorded it as an Info-level "status": 200 success.
//
// Recorded attributes are bounded by design, mirroring the callback API's
// instruments (crux/api/callback/metrics.go): the tool label is a catalogue
// name or CallToolUnknown — never a caller-invented string — and call
// arguments are never recorded, because they can carry write payloads.

const (
	// CallOutcomeSuccess and CallOutcomeError are the counter outcome labels.
	CallOutcomeSuccess = "success"
	CallOutcomeError   = "error"

	// CallToolUnknown labels a call whose requested tool is not in the
	// compiled catalogue or whose params named no tool, so a caller cannot
	// mint unbounded label values.
	CallToolUnknown = "unknown"
)

// CallCounterSample is one tool/outcome pair's count at Snapshot time.
type CallCounterSample struct {
	Tool    string
	Outcome string
	Count   int
}

// CallCounters counts admin MCP tool calls by bounded tool label and
// outcome. In-process, like the stageengine and stacked-PR counters, so the
// counts reset on restart; each transport counts into the set of the
// process it runs in, and the dashboard's /metrics writer exposes that
// process's set.
type CallCounters struct {
	mu     sync.Mutex
	counts map[string]int
}

// NewCallCounters returns an empty, independent counter set.
func NewCallCounters() *CallCounters {
	return &CallCounters{counts: map[string]int{}}
}

var defaultCallCounters = NewCallCounters()

// DefaultCallCounters is the process-wide set both transports record into
// and the dashboard's /metrics writer (pkg/dashboard/metrics_admin_mcp.go)
// exposes.
func DefaultCallCounters() *CallCounters { return defaultCallCounters }

// CallToolLabel bounds a requested tool name to a catalogue tool name or
// CallToolUnknown.
func CallToolLabel(tool string) string {
	if tool = strings.TrimSpace(tool); tool == "" || !AllowedTool(tool) {
		return CallToolUnknown
	}
	return tool
}

// Record adds one call for tool and outcome. tool must already be bounded
// (CallToolLabel); outcome is one of the CallOutcome* constants.
func (c *CallCounters) Record(tool, outcome string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	c.counts[tool+"\x00"+outcome]++
}

// Snapshot returns every tool/outcome count, sorted by tool then outcome so
// exposition output is stable across scrapes.
func (c *CallCounters) Snapshot() []CallCounterSample {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]CallCounterSample, 0, len(c.counts))
	for key, count := range c.counts {
		tool, outcome, _ := strings.Cut(key, "\x00")
		out = append(out, CallCounterSample{Tool: tool, Outcome: outcome, Count: count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tool != out[j].Tool {
			return out[i].Tool < out[j].Tool
		}
		return out[i].Outcome < out[j].Outcome
	})
	return out
}

// Observe records one tool call on this counter set and, when logger is
// non-nil, one structured log line: Warn with the JSON-RPC error code on
// failure, Info on success. failed reports the outcome; code is the
// JSON-RPC error code of a failed HTTP-transport call (0 when the call
// succeeded, and for a stdio-transport failure, which has no JSON-RPC code
// of its own). Call arguments are never recorded.
func (c *CallCounters) Observe(logger *slog.Logger, tool string, failed bool, code int, d time.Duration) {
	outcome := CallOutcomeSuccess
	if failed {
		outcome = CallOutcomeError
	}
	label := CallToolLabel(tool)
	c.Record(label, outcome)
	if logger == nil {
		return
	}
	level := slog.LevelInfo
	attrs := []slog.Attr{
		slog.String("tool", label),
		slog.String("outcome", outcome),
		slog.Float64("duration_ms", float64(d.Microseconds())/1000),
	}
	if failed {
		level = slog.LevelWarn
		if code != 0 {
			attrs = append(attrs, slog.Int("code", code))
		}
	}
	logger.LogAttrs(context.Background(), level, "admin mcp tool call", attrs...)
}

// ObserveCall records one tool call on the process-wide counter set; see
// CallCounters.Observe.
func ObserveCall(logger *slog.Logger, tool string, failed bool, code int, d time.Duration) {
	DefaultCallCounters().Observe(logger, tool, failed, code, d)
}
