package adminmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// observedLog captures the records observeCall writes through a Handler's
// Logger, one map per JSON line.
func observedLog(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log record is not JSON: %s", line)
		}
		out = append(out, rec)
	}
	return out
}

// serveObserved runs one JSON-RPC request through a Handler wired to a
// capturing logger and the supplied counter set.
func serveObserved(t *testing.T, h *Handler, buf *bytes.Buffer, counters *CallCounters, body string) *httptest.ResponseRecorder {
	t.Helper()
	h.Logger = slog.New(slog.NewJSONHandler(buf, nil))
	h.Counters = counters
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, EndpointPath, strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	return rec
}

// The admin MCP endpoint answers JSON-RPC errors with HTTP 200, so a failing
// tools/call was indistinguishable from a working one in every server-side
// signal (#26057). observeCall closes that gap: a failing tools/call is
// logged at Warn with the tool name, the RPC error code and the scrubbed
// error, a succeeding one at Info, and both are counted per tool and outcome.
func TestObserveCallLogsAndCountsToolCallOutcomes(t *testing.T) {
	var buf bytes.Buffer
	counters := NewCallCounters()

	// A failing read: Warn with tool, code and error, counted as an error.
	h := NewHandler(errorProvider{err: fmt.Errorf("hive API returned HTTP 503")})
	serveObserved(t, h, &buf, counters,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hive_status","arguments":{}}}`)
	records := observedLog(t, &buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1: %#v", len(records), records)
	}
	if records[0]["level"] != "WARN" || records[0]["tool"] != "hive_status" || records[0]["code"] != float64(-32000) {
		t.Fatalf("failure record = %#v", records[0])
	}
	if got := counterFor(counters, "hive_status", OutcomeError); got != 1 {
		t.Fatalf("hive_status/error counter = %d, want 1", got)
	}

	// A succeeding read: Info, no code, counted as a success.
	buf.Reset()
	h = NewHandler(&staticProvider{})
	serveObserved(t, h, &buf, counters,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"agents_list","arguments":{}}}`)
	records = observedLog(t, &buf)
	if len(records) != 1 || records[0]["level"] != "INFO" || records[0]["tool"] != "agents_list" {
		t.Fatalf("success record = %#v", records)
	}
	if _, has := records[0]["code"]; has {
		t.Fatalf("success record carries a code: %#v", records[0])
	}
	if got := counterFor(counters, "agents_list", OutcomeSuccess); got != 1 {
		t.Fatalf("agents_list/success counter = %d, want 1", got)
	}

	// A tool name outside the catalogue keeps its name in the log but is
	// counted under the bounded "unknown" label, as an invalid request.
	buf.Reset()
	serveObserved(t, h, &buf, counters,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"lets_bring_the_entire_fleet_down","arguments":{}}}`)
	records = observedLog(t, &buf)
	if len(records) != 1 || records[0]["level"] != "WARN" || records[0]["code"] != float64(-32602) {
		t.Fatalf("unknown tool record = %#v", records)
	}
	if got := counterFor(counters, "unknown", OutcomeInvalidRequest); got != 1 {
		t.Fatalf("unknown/invalid_request counter = %d, want 1", got)
	}

	// A refusal reads apart from a failure: counted as forbidden.
	buf.Reset()
	h = NewHandler(errorProvider{err: fmt.Errorf("%w: not for this caller", ErrForbidden)})
	serveObserved(t, h, &buf, counters,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hive_status","arguments":{}}}`)
	if got := counterFor(counters, "hive_status", OutcomeForbidden); got != 1 {
		t.Fatalf("hive_status/forbidden counter = %d, want 1", got)
	}

	// ping and tools/list are the dashboard request log's business: no
	// record of their own, and never counted.
	buf.Reset()
	h = NewHandler(&staticProvider{})
	serveObserved(t, h, &buf, counters, `{"jsonrpc":"2.0","id":5,"method":"ping"}`)
	serveObserved(t, h, &buf, counters, `{"jsonrpc":"2.0","id":6,"method":"tools/list"}`)
	if records := observedLog(t, &buf); len(records) != 0 {
		t.Fatalf("ping/tools/list records = %#v, want none", records)
	}

	// An unknown method failed, so it is logged (Warn) even though only
	// tools/call is counted.
	buf.Reset()
	serveObserved(t, h, &buf, counters, `{"jsonrpc":"2.0","id":7,"method":"resources/list"}`)
	records = observedLog(t, &buf)
	if len(records) != 1 || records[0]["level"] != "WARN" || records[0]["code"] != float64(-32601) {
		t.Fatalf("unknown method record = %#v", records)
	}

	// The tool call's arguments never reach the log.
	buf.Reset()
	serveObserved(t, h, &buf, counters,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"hive_status","arguments":{"secret":"hunter2"}}}`)
	for _, rec := range observedLog(t, &buf) {
		if b, err := json.Marshal(rec); err == nil && strings.Contains(string(b), "hunter2") {
			t.Fatalf("log recorded tool arguments: %s", b)
		}
	}
}

func TestObserveRepoAutoMergePreviewNoChange(t *testing.T) {
	var buf bytes.Buffer
	counters := NewCallCounters()
	p := newRepoAutoMergeProvider()
	h := repoAutoMergeHandler(p)
	const request = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{"operation":"repository.auto_merge","args":{"repo":"org/a","enabled":true}}}}`
	const message = "nothing would change: auto-merge is already on for org/a"

	rec := serveObserved(t, h, &buf, counters, request)
	var resp rpcResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode RPC response: %v", err)
	}
	if resp.Result != nil || resp.Error == nil || resp.Error.Code != -32000 || resp.Error.Message != message {
		t.Fatalf("unexpected no-change response: %s", rec.Body.String())
	}
	pending, err := h.PendingStore.List(context.Background())
	if err != nil || len(pending) != 0 || len(p.requests) != 0 {
		t.Fatalf("no-change preview: pending = %v, writes = %v, error = %v", pending, p.requests, err)
	}

	records := observedLog(t, &buf)
	if len(records) != 1 || records[0]["level"] != "INFO" || records[0]["tool"] != ToolWritePreview || records[0]["error"] != message {
		t.Fatalf("no-change log = %#v", records)
	}
	if got := counters.Snapshot(); len(got) != 1 || got[0] != (CallCounterSample{Tool: ToolWritePreview, Outcome: OutcomeNoChange, Count: 1}) {
		t.Fatalf("no-change counters = %#v", got)
	}

	// A real read failure for the same preview still warns and counts as an error.
	buf.Reset()
	p.readErr = fmt.Errorf("hive API returned HTTP 503")
	serveObserved(t, h, &buf, counters, request)
	records = observedLog(t, &buf)
	if len(records) != 1 || records[0]["level"] != "WARN" || records[0]["tool"] != ToolWritePreview {
		t.Fatalf("failed preview log = %#v", records)
	}
	if got := counterFor(counters, ToolWritePreview, OutcomeError); got != 1 {
		t.Fatalf("write_preview/error counter = %d, want 1", got)
	}
}

// The reason a failing tools/call is logged already went through toolErr's
// scrubber for the caller; the log must not undo it.
func TestObserveCallLogsScrubbedError(t *testing.T) {
	githubToken := "gh" + "s_" + strings.Repeat("e", 24)
	privateKey := strings.Join([]string{"-----BEGIN PRIVATE KEY-----", strings.Repeat("A", 64), "-----END PRIVATE KEY-----"}, "\n")
	var buf bytes.Buffer
	counters := NewCallCounters()
	h := NewHandler(errorProvider{err: fmt.Errorf("read failed for %s %s", githubToken, privateKey)})
	serveObserved(t, h, &buf, counters,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hive_status","arguments":{}}}`)
	for _, forbidden := range []string{githubToken, privateKey} {
		if strings.Contains(buf.String(), forbidden) {
			t.Fatalf("log retained %q: %s", forbidden, buf.String())
		}
	}
}

// The counter labels stay bounded whatever the caller sends: only
// allowlisted tool names become labels, everything else is "unknown".
func TestCallCountersBoundToolLabel(t *testing.T) {
	c := NewCallCounters()
	for _, name := range []string{"hive_status", "not-a-tool", strings.Repeat("x", 4096), ""} {
		c.Record(name, OutcomeSuccess)
	}
	samples := c.Snapshot()
	if len(samples) != 2 {
		t.Fatalf("samples = %#v, want hive_status and unknown only", samples)
	}
	for _, s := range samples {
		switch s.Tool {
		case "hive_status":
			if s.Count != 1 {
				t.Fatalf("hive_status count = %d, want 1", s.Count)
			}
		case "unknown":
			if s.Count != 3 {
				t.Fatalf("unknown count = %d, want 3", s.Count)
			}
		default:
			t.Fatalf("tool label = %q, want an allowlisted name or unknown", s.Tool)
		}
	}
}

// A caller-supplied tool name longer than the log bound is clipped, not
// parked whole in the log; a name exactly at the bound passes whole.
func TestLogToolClipsLongNames(t *testing.T) {
	if got := logTool(strings.Repeat("x", logToolMax)); len(got) != logToolMax {
		t.Fatalf("name at the bound was clipped: length = %d, want %d", len(got), logToolMax)
	}
	name := strings.Repeat("x", 4096)
	if got := logTool(name); len(got) != logToolMax+len("...") {
		t.Fatalf("clipped name length = %d, want %d", len(got), logToolMax+len("..."))
	}
	if !strings.HasSuffix(logTool(name), "...") {
		t.Fatalf("clipped name does not mark the clip: %q", logTool(name))
	}
}

func counterFor(c *CallCounters, tool, outcome string) int {
	for _, s := range c.Snapshot() {
		if s.Tool == tool && s.Outcome == outcome {
			return s.Count
		}
	}
	return 0
}
