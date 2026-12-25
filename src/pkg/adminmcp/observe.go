package adminmcp

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// Admin MCP call observability (hivecommons/hive#26057). Every tools/call
// the HTTP endpoint answers leaves a record — Info for success or an
// expected no-change response, Warn for other RPC errors — with the tool
// name, RPC error code and duration. The dashboard's /metrics writer
// exposes the handler's CallCounters as hive_admin_mcp_tool_calls_total.
// A JSON-RPC error answers HTTP 200, so without this record the dashboard
// request log cannot tell a failing admin tool call from a working one.
//
// Arguments are never logged and never become labels: they can carry write
// payloads. Labels stay bounded by construction — the tool label is one of
// the allowlisted tool names (AllowedTool) or "unknown", and the outcome
// label is a fixed enum — so a caller cannot grow the series.

// Outcome classes for the admin MCP call counters.
const (
	OutcomeSuccess        = "success"
	OutcomeInvalidRequest = "invalid_request"
	OutcomeForbidden      = "forbidden"
	OutcomeNoChange       = "no_change"
	OutcomeError          = "error"
)

// unknownToolLabel is the counter label for a tools/call whose name is not
// an allowlisted tool; the caller-supplied name itself never becomes a label.
const unknownToolLabel = "unknown"

// logToolMax bounds the tool name in a log record: it is caller-supplied and
// need not be an allowlisted one, so a hostile request must not park a
// body-sized string in the log.
const logToolMax = 128

// logTool is the tool name as recorded in a log record.
func logTool(tool string) string {
	if len(tool) <= logToolMax {
		return tool
	}
	return tool[:logToolMax] + "..."
}

// outcomeClass maps an RPC error code onto the fixed outcome enum. The
// caller-fault codes (malformed JSON-RPC, unknown method, bad tool params)
// read apart from refusals and from server-side failures.
func outcomeClass(code int) string {
	switch code {
	case -32700, -32600, -32601, -32602:
		return OutcomeInvalidRequest
	case -32003:
		return OutcomeForbidden
	default:
		return OutcomeError
	}
}

// outcomeOf is the outcome class of one answered request.
func outcomeOf(rpcErr *rpcError) string {
	if rpcErr == nil {
		return OutcomeSuccess
	}
	if rpcErr.noChange {
		return OutcomeNoChange
	}
	return outcomeClass(rpcErr.Code)
}

// CallCounterSample is one tool/outcome counter reading.
type CallCounterSample struct {
	Tool    string
	Outcome string
	Count   int
}

// CallCounters counts answered admin MCP tools/call requests per tool and
// outcome class. It resets on restart, like the stageengine counters.
type CallCounters struct {
	mu     sync.Mutex
	counts map[[2]string]int
}

// NewCallCounters returns an empty counter set.
func NewCallCounters() *CallCounters {
	return &CallCounters{counts: map[[2]string]int{}}
}

var defaultCallCounters = NewCallCounters()

// DefaultCallCounters is the process-wide counter set the HTTP admin MCP
// endpoint records on and the dashboard /metrics writer reads.
func DefaultCallCounters() *CallCounters { return defaultCallCounters }

// toolCounterLabel bounds the tool label to the allowlisted tool names.
func toolCounterLabel(tool string) string {
	if tool != "" && AllowedTool(tool) {
		return tool
	}
	return unknownToolLabel
}

// Record counts one answered tools/call. The tool label is bounded by
// toolCounterLabel; the outcome by outcomeOf.
func (c *CallCounters) Record(tool, outcome string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[[2]string]int{}
	}
	c.counts[[2]string{toolCounterLabel(tool), outcome}]++
}

// Snapshot returns every tool/outcome counter, sorted by tool then outcome.
func (c *CallCounters) Snapshot() []CallCounterSample {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]CallCounterSample, 0, len(c.counts))
	for k, n := range c.counts {
		out = append(out, CallCounterSample{Tool: k[0], Outcome: k[1], Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tool != out[j].Tool {
			return out[i].Tool < out[j].Tool
		}
		return out[i].Outcome < out[j].Outcome
	})
	return out
}

// observeCall records one answered admin MCP request. Every tools/call
// leaves a log record and is counted per tool and outcome class. Other
// methods are logged only on failure. The error text is what toolErr
// already scrubbed for the caller.
func (h *Handler) observeCall(method, tool string, rpcErr *rpcError, d time.Duration) {
	if method != "tools/call" && rpcErr == nil {
		return
	}
	outcome := outcomeOf(rpcErr)
	level, msg := slog.LevelInfo, "admin mcp call"
	attrs := []slog.Attr{slog.String("method", method)}
	if tool != "" {
		attrs = append(attrs, slog.String("tool", logTool(tool)))
	}
	if rpcErr != nil {
		if outcome == OutcomeNoChange {
			msg = "admin mcp call had nothing to change"
		} else {
			level, msg = slog.LevelWarn, "admin mcp call failed"
		}
		attrs = append(attrs, slog.Int("code", rpcErr.Code), slog.String("error", rpcErr.Message))
	}
	attrs = append(attrs, slog.Float64("duration_ms", float64(d.Microseconds())/1000))
	if h.Logger != nil {
		h.Logger.LogAttrs(context.Background(), level, msg, attrs...)
	}
	if method == "tools/call" {
		h.Counters.Record(tool, outcome)
	}
}
