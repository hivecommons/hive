package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// recordingLog captures slog records for assertions.
type recordingLog struct {
	records []slog.Record
}

func (h *recordingLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordingLog) Handle(_ context.Context, r slog.Record) error {
	h.records = append(h.records, r)
	return nil
}
func (h *recordingLog) WithAttrs(attrs []slog.Attr) slog.Handler { return h }
func (h *recordingLog) WithGroup(name string) slog.Handler      { return h }

func (h *recordingLog) attr(r slog.Record, key string) string {
	var value string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			value = a.Value.String()
		}
		return true
	})
	return value
}

// swapCallLog replaces the package's stderr call log for one test and
// restores it afterwards.
func swapCallLog(t *testing.T, rec *recordingLog) {
	t.Helper()
	old := callLog
	callLog = slog.New(rec)
	t.Cleanup(func() { callLog = old })
}

// Every stdio tool call leaves a signal (#26057): a failing call logs Warn
// with the tool label and counts an error outcome; a successful call logs
// Info and counts a success. Before this the failure reached only the wire,
// as a scrubbed error text inside an error result.
func TestStdioHandlerObservesCallOutcomes(t *testing.T) {
	var fail bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()
	r := &roster{hives: []hiveConfig{{Name: "active", Address: server.URL, Token: "token"}}, active: 0, timeout: time.Second}
	provider := readProvider{roster: r}
	rec := &recordingLog{}
	swapCallLog(t, rec)

	res, err := provider.handler(adminmcp.ToolHiveStatus)(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: []byte(`{}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.records) != 1 || rec.records[0].Level != slog.LevelInfo {
		t.Fatalf("success records = %#v, want one Info", rec.records)
	}
	if got := rec.attr(rec.records[0], "tool"); got != adminmcp.ToolHiveStatus {
		t.Errorf("success tool = %q", got)
	}
	if got := rec.attr(rec.records[0], "outcome"); got != adminmcp.CallOutcomeSuccess {
		t.Errorf("success outcome = %q", got)
	}
	if res.IsError {
		t.Fatal("successful call answered an error result")
	}

	fail = true
	res, err = provider.handler(adminmcp.ToolHiveStatus)(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: []byte(`{}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("failing call answered a success result")
	}
	if len(rec.records) != 2 || rec.records[1].Level != slog.LevelWarn {
		t.Fatalf("failure records = %#v, want a second Warn", rec.records)
	}
	if got := rec.attr(rec.records[1], "outcome"); got != adminmcp.CallOutcomeError {
		t.Errorf("failure outcome = %q", got)
	}
	// Arguments are never recorded: they can carry write payloads.
	for _, record := range rec.records {
		if strings.Contains(rec.attr(record, "arguments"), "{") {
			t.Error("log record carries call arguments")
		}
	}
	success, failed := 0, 0
	for _, s := range adminmcp.DefaultCallCounters().Snapshot() {
		if s.Tool == adminmcp.ToolHiveStatus && s.Outcome == adminmcp.CallOutcomeSuccess {
			success = s.Count
		}
		if s.Tool == adminmcp.ToolHiveStatus && s.Outcome == adminmcp.CallOutcomeError {
			failed = s.Count
		}
	}
	if success < 1 || failed < 1 {
		t.Fatalf("counters success=%d error=%d, want at least one of each", success, failed)
	}
}
