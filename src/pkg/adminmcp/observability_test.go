package adminmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// recordingHandler captures slog records for assertions.
type recordingHandler struct {
	records []slog.Record
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.records = append(h.records, r)
	return nil
}
func (h *recordingHandler) WithAttrs(attrs []slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(name string) slog.Handler       { return h }

// recordAttr returns the value of a string attribute, or "" when absent.
func recordAttr(r slog.Record, key string) string {
	var value string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			value = a.Value.String()
		}
		return true
	})
	return value
}

func TestCallToolLabelBoundsToCatalogue(t *testing.T) {
	for tool, want := range map[string]string{
		ToolHiveStatus:            ToolHiveStatus,
		"  " + ToolAuditLog + " ": ToolAuditLog,
		"":                        CallToolUnknown,
		"   ":                     CallToolUnknown,
		"not-a-catalogue-tool":    CallToolUnknown,
	} {
		if got := CallToolLabel(tool); got != want {
			t.Errorf("CallToolLabel(%q) = %q, want %q", tool, got, want)
		}
	}
}

func TestCallCountersRecordAndSnapshotSorted(t *testing.T) {
	c := NewCallCounters()
	c.Record(ToolHiveStatus, CallOutcomeSuccess)
	c.Record(ToolHiveStatus, CallOutcomeSuccess)
	c.Record(ToolHiveStatus, CallOutcomeError)
	c.Record(ToolAuditLog, CallOutcomeSuccess)
	samples := c.Snapshot()
	want := []CallCounterSample{
		{Tool: ToolAuditLog, Outcome: CallOutcomeSuccess, Count: 1},
		{Tool: ToolHiveStatus, Outcome: CallOutcomeError, Count: 1},
		{Tool: ToolHiveStatus, Outcome: CallOutcomeSuccess, Count: 2},
	}
	if len(samples) != len(want) {
		t.Fatalf("samples = %#v, want %#v", samples, want)
	}
	for i := range want {
		if samples[i] != want[i] {
			t.Errorf("samples[%d] = %#v, want %#v", i, samples[i], want[i])
		}
	}
}

func TestObserveCountsAndLogsOutcome(t *testing.T) {
	rec := &recordingHandler{}
	logger := slog.New(rec)
	c := NewCallCounters()

	c.Observe(logger, ToolHiveStatus, true, -32000, 1500*time.Microsecond)
	samples := c.Snapshot()
	if len(samples) != 1 || samples[0].Tool != ToolHiveStatus || samples[0].Outcome != CallOutcomeError || samples[0].Count != 1 {
		t.Fatalf("failure samples = %#v", samples)
	}
	if len(rec.records) != 1 {
		t.Fatalf("records = %d, want 1", len(rec.records))
	}
	failure := rec.records[0]
	if failure.Level != slog.LevelWarn {
		t.Errorf("failure level = %v, want Warn", failure.Level)
	}
	if got := recordAttr(failure, "tool"); got != ToolHiveStatus {
		t.Errorf("failure tool = %q", got)
	}
	if got := recordAttr(failure, "outcome"); got != CallOutcomeError {
		t.Errorf("failure outcome = %q", got)
	}
	if got := recordAttr(failure, "code"); got != "-32000" {
		t.Errorf("failure code = %q, want -32000", got)
	}

	c.Observe(logger, ToolHiveStatus, false, 0, time.Millisecond)
	samples = c.Snapshot()
	if len(samples) != 2 {
		t.Fatalf("samples = %#v", samples)
	}
	success := rec.records[1]
	if success.Level != slog.LevelInfo {
		t.Errorf("success level = %v, want Info", success.Level)
	}
	if got := recordAttr(success, "outcome"); got != CallOutcomeSuccess {
		t.Errorf("success outcome = %q", got)
	}
	if got := recordAttr(success, "code"); got != "" {
		t.Errorf("success code = %q, want absent", got)
	}
}

func TestObserveBoundsCallerInventedToolAndNilLoggerSafe(t *testing.T) {
	c := NewCallCounters()
	c.Observe(nil, "caller-invented-tool", true, 0, 0)
	samples := c.Snapshot()
	if len(samples) != 1 || samples[0].Tool != CallToolUnknown || samples[0].Outcome != CallOutcomeError {
		t.Fatalf("samples = %#v, want one unknown/error", samples)
	}
}

func TestObserveCallRecordsOnProcessWideCounters(t *testing.T) {
	ObserveCall(nil, ToolVersionRead, true, -32000, 0)
	found := false
	for _, s := range DefaultCallCounters().Snapshot() {
		if s.Tool == ToolVersionRead && s.Outcome == CallOutcomeError {
			found = true
		}
	}
	if !found {
		t.Fatal("ObserveCall left no error sample on DefaultCallCounters")
	}
}

// A failing tools/call through the HTTP handler keeps its wire answer —
// HTTP 200 with the JSON-RPC error in the body — but now leaves a Warn log
// line and a counter behind (#26057); without the observability change both
// were absent and the request log recorded the call as an Info-level 200.
func TestHandlerToolCallFailureIsLoggedAndCounted(t *testing.T) {
	rec := &recordingHandler{}
	h := NewHandler(errorProvider{err: fmt.Errorf("read failed")}, WithLogger(slog.New(rec)))
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hive_status","arguments":{"secret":"arg-leak"}}}`
	httpReq := httptest.NewRequest(http.MethodPost, EndpointPath, strings.NewReader(body))
	httpRec := httptest.NewRecorder()
	h.ServeHTTP(httpRec, httpReq)

	// Wire behaviour is unchanged: the RPC error still rides HTTP 200.
	if httpRec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", httpRec.Code)
	}
	var resp struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(httpRec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil || resp.Error.Code != -32000 {
		t.Fatalf("rpc error = %#v, want code -32000", resp.Error)
	}

	if len(rec.records) != 1 {
		t.Fatalf("records = %d, want 1", len(rec.records))
	}
	r := rec.records[0]
	if r.Level != slog.LevelWarn {
		t.Errorf("level = %v, want Warn", r.Level)
	}
	if got := recordAttr(r, "tool"); got != ToolHiveStatus {
		t.Errorf("tool = %q, want %q", got, ToolHiveStatus)
	}
	if got := recordAttr(r, "code"); got != "-32000" {
		t.Errorf("code = %q, want -32000", got)
	}
	// Arguments are never recorded: they can carry write payloads.
	if attrDump(rec.records, "arg-leak") {
		t.Fatal("log record carries the call arguments")
	}

	found := false
	for _, s := range DefaultCallCounters().Snapshot() {
		if s.Tool == ToolHiveStatus && s.Outcome == CallOutcomeError {
			found = true
		}
	}
	if !found {
		t.Fatal("failing call left no error counter sample")
	}
}

// attrDump reports whether any attribute value in any record contains want.
func attrDump(records []slog.Record, want string) bool {
	for _, r := range records {
		found := false
		r.Attrs(func(a slog.Attr) bool {
			if strings.Contains(a.Value.String(), want) {
				found = true
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func TestHandlerToolCallSuccessLogsInfo(t *testing.T) {
	rec := &recordingHandler{}
	h := NewHandler(&staticProvider{}, WithLogger(slog.New(rec)))
	httpReq := httptest.NewRequest(http.MethodPost, EndpointPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hive_status","arguments":{}}}`))
	httpRec := httptest.NewRecorder()
	h.ServeHTTP(httpRec, httpReq)
	if httpRec.Code != http.StatusOK {
		t.Fatalf("status = %d", httpRec.Code)
	}
	if len(rec.records) != 1 {
		t.Fatalf("records = %d, want 1", len(rec.records))
	}
	r := rec.records[0]
	if r.Level != slog.LevelInfo {
		t.Errorf("level = %v, want Info", r.Level)
	}
	if got := recordAttr(r, "tool"); got != ToolHiveStatus {
		t.Errorf("tool = %q", got)
	}
}

// A tools/call whose params name no tool, or an unknown tool, is counted
// under the bounded "unknown" label rather than a caller-invented one.
func TestHandlerToolCallUnknownToolCountedAsUnknown(t *testing.T) {
	h := NewHandler(nil)
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"caller-invented-name","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`,
	} {
		httpReq := httptest.NewRequest(http.MethodPost, EndpointPath, strings.NewReader(body))
		httpRec := httptest.NewRecorder()
		h.ServeHTTP(httpRec, httpReq)
		if httpRec.Code != http.StatusOK {
			t.Fatalf("status = %d", httpRec.Code)
		}
	}
	unknown, invented := 0, 0
	for _, s := range DefaultCallCounters().Snapshot() {
		if s.Tool == "caller-invented-name" {
			invented += s.Count
		}
		if s.Tool == CallToolUnknown && s.Outcome == CallOutcomeError {
			unknown += s.Count
		}
	}
	if invented != 0 {
		t.Fatalf("caller-invented tool label recorded %d times", invented)
	}
	if unknown < 2 {
		t.Fatalf("unknown/error samples = %d, want >= 2", unknown)
	}
}
