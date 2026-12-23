package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// captureSlogDefault swaps in a JSON logger on stderr-shaped output and
// restores the previous default when the test ends.
func captureSlogDefault(t *testing.T, buf *bytes.Buffer) {
	t.Helper()
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
}

func logRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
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

// The stdio binary had no request logging (#26057): a tool call that failed
// left no trace. logToolCall records every answered call — Warn with the
// scrubbed reason when the result is an error, Info otherwise — and never
// the arguments.
func TestLogToolCallRecordsOutcomes(t *testing.T) {
	var buf bytes.Buffer
	captureSlogDefault(t, &buf)

	logToolCall("hive_status", &mcp.CallToolResult{IsError: false}, nil, 5*time.Millisecond)
	logToolCall("hive_status", &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: `{"error":"Hive API returned HTTP 503"}`}}}, nil, 5*time.Millisecond)
	logToolCall("write_confirm", nil, errFake("connection refused"), 5*time.Millisecond)

	records := logRecords(t, &buf)
	if len(records) != 3 {
		t.Fatalf("records = %d, want 3: %#v", len(records), records)
	}
	if records[0]["level"] != "INFO" || records[0]["tool"] != "hive_status" {
		t.Fatalf("success record = %#v", records[0])
	}
	if _, has := records[0]["error"]; has {
		t.Fatalf("success record carries an error: %#v", records[0])
	}
	if records[1]["level"] != "WARN" || records[1]["error"] != `{"error":"Hive API returned HTTP 503"}` {
		t.Fatalf("IsError result record = %#v", records[1])
	}
	if records[2]["level"] != "WARN" || records[2]["error"] != "connection refused" {
		t.Fatalf("Go error record = %#v", records[2])
	}
	for _, rec := range records {
		if _, has := rec["duration_ms"]; !has {
			t.Fatalf("record carries no duration: %#v", rec)
		}
	}
	if records[0]["duration_ms"] != float64(5) {
		t.Fatalf("duration_ms = %v, want 5", records[0]["duration_ms"])
	}
}

// A failure reason longer than the log bound is clipped, not parked whole;
// a reason exactly at the bound passes whole.
func TestLogToolCallClipsLongReasons(t *testing.T) {
	var buf bytes.Buffer
	captureSlogDefault(t, &buf)

	logToolCall("hive_status", nil, errFake(strings.Repeat("x", logTextMax)), time.Millisecond)
	records := logRecords(t, &buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	reason, _ := records[0]["error"].(string)
	if len(reason) != logTextMax {
		t.Fatalf("reason at the bound was clipped: length = %d, want %d", len(reason), logTextMax)
	}

	buf.Reset()
	logToolCall("hive_status", nil, errFake(strings.Repeat("x", 4096)), time.Millisecond)
	records = logRecords(t, &buf)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	reason, _ = records[0]["error"].(string)
	if len(reason) != logTextMax+len("...") {
		t.Fatalf("reason length = %d, want %d", len(reason), logTextMax+len("..."))
	}
}

type errFake string

func (e errFake) Error() string { return string(e) }
