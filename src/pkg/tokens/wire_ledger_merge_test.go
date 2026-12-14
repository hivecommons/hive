package tokens

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWireLedgerFile(t *testing.T, metricsDir string, rows []wireLedgerRow) string {
	t.Helper()
	path := WireLedgerPath(metricsDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir ledger dir: %v", err)
	}
	var b strings.Builder
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("marshal ledger row: %v", err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write ledger: %v", err)
	}
	return path
}

// assertNoDuplicateRequestIDs proves the no-double-count invariant: no
// request_id appears in more than one winning row.
func assertNoDuplicateRequestIDs(t *testing.T, agg *AggregateSummary) {
	t.Helper()
	seen := make(map[string]string)
	for _, sess := range agg.Sessions {
		for _, ev := range sess.Usage {
			if ev.RequestID == "" {
				continue
			}
			if prev, ok := seen[ev.RequestID]; ok {
				t.Fatalf("request_id %q appears in two winning rows: %q and %q", ev.RequestID, prev, sess.SessionID)
			}
			seen[ev.RequestID] = sess.SessionID
		}
	}
}

func TestReadWireLedger_MissingFileIsInactive(t *testing.T) {
	rows, active := readWireLedger(filepath.Join(t.TempDir(), "nope.jsonl"), discardLogger())
	if active {
		t.Fatal("active = true for a missing ledger")
	}
	if rows != nil {
		t.Fatalf("rows = %v, want nil", rows)
	}
}

func TestReadWireLedger_CorruptLineSkipped(t *testing.T) {
	dir := t.TempDir()
	path := WireLedgerPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	valid1 := `{"request_id":"r1","agent":"a","backend":"litellm","model":"m","input_tokens":10}`
	valid2 := `{"request_id":"r2","agent":"b","backend":"litellm","model":"m","output_tokens":20}`
	content := valid1 + "\n{this is not json\n\n" + valid2 + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	rows, active := readWireLedger(path, discardLogger())
	if !active {
		t.Fatal("active = false for an existing ledger")
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2 (corrupt line skipped)", len(rows))
	}
	if rows[0].RequestID != "r1" || rows[1].RequestID != "r2" {
		t.Fatalf("unexpected rows: %+v", rows)
	}
}

// TestWireLedger_TranscriptOnlyByteIdentical is the no-total-change guarantee:
// with no wire rows the aggregate serialises exactly as CollectFromDir produced
// it, and no provenance field appears.
func TestWireLedger_TranscriptOnlyByteIdentical(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-a.jsonl", strings.Join([]string{
		`{"role":"user","message":"scanner triage"}`,
		`{"model":"gpt-4","input_tokens":100,"output_tokens":50,"cache_read":7,"cache_creation":3}`,
	}, "\n")+"\n")
	writeFile(t, dir, "session-b.jsonl", strings.Join([]string{
		`{"role":"user","message":"review ci"}`,
		`{"model":"gpt-3.5","input_tokens":200,"output_tokens":80}`,
	}, "\n")+"\n")

	before, err := CollectFromDir(dir, DefaultAgentDetector)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}

	after, err := CollectFromDir(dir, DefaultAgentDetector)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the merge path with no rows; it must be a literal no-op.
	stripWireSinkSessions(after)
	mergeWireLedger(after, nil, discardLogger())

	got, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("transcript-only aggregate changed:\n got %s\nwant %s", got, want)
	}
	if after.MeasureSource != "" || after.MeasureSources != nil || after.Mixed || after.BillingBasis != "" || after.ByMeasureSource != nil {
		t.Fatalf("provenance leaked into a transcript-only aggregate: %+v", after)
	}
	for i, sess := range after.Sessions {
		if sess.MeasureSource != "" || sess.BillingBasis != "" || sess.PriceCatalogPin != "" {
			t.Errorf("session %d carries provenance with no wire: %+v", i, sess)
		}
	}
}

func TestWireLedger_WireOnlyAgentCounted(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-a.jsonl", strings.Join([]string{
		`{"role":"user","message":"scanner triage"}`,
		`{"model":"m1","input_tokens":100,"output_tokens":20}`,
	}, "\n")+"\n")

	agg, err := CollectFromDir(dir, DefaultAgentDetector)
	if err != nil {
		t.Fatal(err)
	}
	transcriptTokens := agg.TotalTokens

	rows := []wireLedgerRow{{
		RequestID: "w1", Agent: "bare", Backend: "litellm", Model: "m1",
		InputTokens: 70, OutputTokens: 30,
		StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:00:01Z",
		MeasureSource: "wire", BillingBasis: "unknown",
	}}
	mergeWireLedger(agg, rows, discardLogger())

	wantWire := int64(100)
	if got := agg.TotalTokens; got != transcriptTokens+wantWire {
		t.Fatalf("TotalTokens = %d, want %d", got, transcriptTokens+wantWire)
	}
	if agg.ByAgent["bare"] != wantWire {
		t.Fatalf("ByAgent[bare] = %d, want %d", agg.ByAgent["bare"], wantWire)
	}
	if agg.SessionCount != 2 {
		t.Fatalf("SessionCount = %d, want 2", agg.SessionCount)
	}

	var wireSession *SessionSummary
	for i := range agg.Sessions {
		if agg.Sessions[i].Agent == "bare" {
			wireSession = &agg.Sessions[i]
		}
	}
	if wireSession == nil {
		t.Fatal("wire-only session missing")
	}
	if wireSession.MeasureSource != string(MeasureSourceWire) {
		t.Errorf("wire session MeasureSource = %q, want wire", wireSession.MeasureSource)
	}
	if wireSession.BillingBasis != string(BillingBasisUnknown) {
		t.Errorf("wire session BillingBasis = %q, want unknown", wireSession.BillingBasis)
	}

	if agg.MeasureSource != string(MeasureSourceMixed) || !agg.Mixed {
		t.Errorf("aggregate = %q mixed=%v, want mixed", agg.MeasureSource, agg.Mixed)
	}
	if len(agg.MeasureSources) != 2 {
		t.Fatalf("MeasureSources = %v, want [transcript wire]", agg.MeasureSources)
	}
	if agg.ByMeasureSource[string(MeasureSourceTranscript)] != transcriptTokens ||
		agg.ByMeasureSource[string(MeasureSourceWire)] != wantWire {
		t.Errorf("ByMeasureSource = %v", agg.ByMeasureSource)
	}
	// m1 is used by both a transcript agent and a wire-only agent.
	if got := agg.ByModelDetail["m1"].MeasureSource; got != string(MeasureSourceMixed) {
		t.Errorf("ByModelDetail[m1].MeasureSource = %q, want mixed", got)
	}
	assertNoDuplicateRequestIDs(t, agg)
}

// TestWireLedger_CLIOnlyBackendSourcedFromWire is the #21182 source-selection
// case: a CLI backend whose local account Hive cannot read (omp, omnigent, or
// any CLI that writes no transcript Hive can scan) has its usage sourced from
// the wire ledger. The wire rows are priced through the gateway alias
// (backend normalised to "inference") and carry measure_source=wire, so the
// Cost view names the agent instead of leaving its spend uncounted.
func TestWireLedger_CLIOnlyBackendSourcedFromWire(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-a.jsonl", strings.Join([]string{
		`{"role":"user","message":"scanner triage"}`,
		`{"model":"m1","input_tokens":100,"output_tokens":20}`,
	}, "\n")+"\n")

	agg, err := CollectFromDir(dir, DefaultAgentDetector)
	if err != nil {
		t.Fatal(err)
	}
	transcriptTokens := agg.TotalTokens

	// Two requests from a CLI-only agent, recorded by the proxy.
	rows := []wireLedgerRow{
		{RequestID: "omp-1", Agent: "omp", Backend: "litellm", Provider: "litellm", Model: "m-omp",
			InputTokens: 120, OutputTokens: 30, Attempts: 1, Outcome: "ok",
			StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:00:01Z",
			MeasureSource: "wire", BillingBasis: "unknown"},
		{RequestID: "omp-2", Agent: "omp", Backend: "litellm", Provider: "litellm", Model: "m-omp",
			InputTokens: 50, Attempts: 1, Outcome: "ok",
			StartedAt: "2026-01-01T00:00:02Z", EndedAt: "2026-01-01T00:00:03Z",
			MeasureSource: "wire", BillingBasis: "unknown"},
	}
	mergeWireLedger(agg, rows, discardLogger())

	const wantWire = int64(200)
	if got := agg.TotalTokens; got != transcriptTokens+wantWire {
		t.Fatalf("TotalTokens = %d, want %d (transcript + wire)", got, transcriptTokens+wantWire)
	}
	if agg.ByAgent["omp"] != wantWire {
		t.Fatalf("ByAgent[omp] = %d, want %d", agg.ByAgent["omp"], wantWire)
	}
	var wireSession *SessionSummary
	for i := range agg.Sessions {
		if agg.Sessions[i].Agent == "omp" {
			wireSession = &agg.Sessions[i]
		}
	}
	if wireSession == nil {
		t.Fatal("wire session for the CLI-only agent missing")
	}
	// The raw gateway backend is normalised for pricing, not for attribution.
	if wireSession.Backend != BackendInference {
		t.Errorf("backend = %q, want %q (gateway-priced)", wireSession.Backend, BackendInference)
	}
	if wireSession.MeasureSource != string(MeasureSourceWire) {
		t.Errorf("MeasureSource = %q, want wire", wireSession.MeasureSource)
	}
	if got := PRAttributionFor(wireSession.MeasureSource); got != PRAttributionNone {
		t.Errorf("PRAttributionFor(%q) = %q, want none", wireSession.MeasureSource, got)
	}
	if wireSession.Messages != len(rows) {
		t.Errorf("Messages = %d, want one per wire request (%d)", wireSession.Messages, len(rows))
	}
	if got := agg.ByAgentDetail["omp"]; got == nil || got.MeasureSource != string(MeasureSourceWire) {
		t.Errorf("ByAgentDetail[omp] provenance = %+v, want wire", got)
	}
	assertNoDuplicateRequestIDs(t, agg)
}

// TestWireLedger_CLIOnlyBackendTranscriptCoversNoDoubleCount is the #21182
// no-double-count case for the same backend class: when a transcript session
// for the agent already covers the wire requests, the transcript wins and the
// wire rows add nothing, exactly as for any other agent (P2 precedence).
func TestWireLedger_CLIOnlyBackendTranscriptCoversNoDoubleCount(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-omp.jsonl", strings.Join([]string{
		`{"role":"user","message":"omp triage"}`,
		`{"model":"m-omp","input_tokens":100,"output_tokens":0}`,
	}, "\n")+"\n")

	// The session carries no timestamps, so its window covers every request from
	// the agent: the conservative transcript-wins fallback.
	agg, err := CollectFromDir(dir, func(string) string { return "omp" })
	if err != nil {
		t.Fatal(err)
	}
	before := agg.TotalTokens

	rows := []wireLedgerRow{{
		RequestID: "omp-1", Agent: "omp", Backend: "litellm", Model: "m-omp",
		InputTokens: 1000, OutputTokens: 500,
		StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:00:01Z",
	}}
	mergeWireLedger(agg, rows, discardLogger())

	if agg.TotalTokens != before {
		t.Fatalf("TotalTokens = %d, want %d (one observation, not summed)", agg.TotalTokens, before)
	}
	if agg.SessionCount != 1 {
		t.Fatalf("SessionCount = %d, want 1", agg.SessionCount)
	}
	if agg.ByAgentDetail["omp"] == nil || agg.ByAgentDetail["omp"].MeasureSource != string(MeasureSourceTranscript) {
		t.Errorf("ByAgentDetail[omp] provenance = %+v, want transcript", agg.ByAgentDetail["omp"])
	}
	if agg.ByMeasureSource[string(MeasureSourceWire)] != 0 {
		t.Errorf("wire tokens leaked into ByMeasureSource: %v", agg.ByMeasureSource)
	}
	assertNoDuplicateRequestIDs(t, agg)
}

func TestWireLedger_SameSessionBothWaysCountedOnce(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-a.jsonl", strings.Join([]string{
		`{"role":"user","message":"scanner triage"}`,
		`{"model":"m1","input_tokens":100,"output_tokens":0}`,
	}, "\n")+"\n")
	agg, err := CollectFromDir(dir, DefaultAgentDetector)
	if err != nil {
		t.Fatal(err)
	}
	before := agg.TotalTokens

	// Same agent, no shared request id: the transcript covers the session.
	rows := []wireLedgerRow{{
		RequestID: "w1", Agent: "scanner", Backend: "inference", Model: "m1",
		InputTokens: 1000, OutputTokens: 500,
		StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:00:01Z",
	}}
	mergeWireLedger(agg, rows, discardLogger())

	if agg.TotalTokens != before {
		t.Fatalf("TotalTokens = %d, want %d (one observation)", agg.TotalTokens, before)
	}
	if agg.SessionCount != 1 {
		t.Fatalf("SessionCount = %d, want 1", agg.SessionCount)
	}
	if agg.MeasureSource != string(MeasureSourceTranscript) || agg.Mixed {
		t.Errorf("aggregate = %q mixed=%v, want transcript, not mixed", agg.MeasureSource, agg.Mixed)
	}
	if len(agg.MeasureSources) != 1 || agg.MeasureSources[0] != string(MeasureSourceTranscript) {
		t.Errorf("MeasureSources = %v, want [transcript]", agg.MeasureSources)
	}
	if agg.ByMeasureSource[string(MeasureSourceWire)] != 0 {
		t.Errorf("wire tokens leaked into ByMeasureSource: %v", agg.ByMeasureSource)
	}
}

func TestWireLedger_RequestIDJoinReconciles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-a.jsonl", strings.Join([]string{
		`{"role":"user","message":"scanner triage"}`,
		`{"model":"m1","input_tokens":100,"request_id":"req-shared"}`,
	}, "\n")+"\n")
	agg, err := CollectFromDir(dir, DefaultAgentDetector)
	if err != nil {
		t.Fatal(err)
	}
	before := agg.TotalTokens

	rows := []wireLedgerRow{
		{RequestID: "w1", ProviderRequestID: "req-shared", Agent: "scanner", Backend: "inference", Model: "m1",
			InputTokens: 100, OutputTokens: 0, StartedAt: "2026-01-01T00:00:00Z"},
		{RequestID: "w2", Agent: "scanner", Backend: "inference", Model: "m1",
			InputTokens: 500, OutputTokens: 0, StartedAt: "2026-01-01T00:00:00Z"},
	}
	mergeWireLedger(agg, rows, discardLogger())

	if agg.TotalTokens != before {
		t.Fatalf("TotalTokens = %d, want %d (reconciled, not summed)", agg.TotalTokens, before)
	}
	if len(agg.Sessions) != 1 || len(agg.Sessions[0].Usage) != 1 {
		t.Fatalf("expected one transcript row, got %+v", agg.Sessions)
	}
	if got := agg.Sessions[0].Usage[0].MeasureSource; got != string(MeasureSourceReconciled) {
		t.Errorf("Usage[0].MeasureSource = %q, want reconciled", got)
	}
	if got := agg.Sessions[0].MeasureSource; got != string(MeasureSourceReconciled) {
		t.Errorf("session MeasureSource = %q, want reconciled", got)
	}
	assertNoDuplicateRequestIDs(t, agg)
}

func TestWireLedger_DuplicateRequestIDCountedOnce(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-a.jsonl", strings.Join([]string{
		`{"role":"user","message":"scanner triage"}`,
		`{"model":"m1","input_tokens":10}`,
	}, "\n")+"\n")
	agg, err := CollectFromDir(dir, DefaultAgentDetector)
	if err != nil {
		t.Fatal(err)
	}
	before := agg.TotalTokens

	rows := []wireLedgerRow{
		{RequestID: "dup", Agent: "bare", Backend: "litellm", Model: "m1", InputTokens: 100, StartedAt: "2026-01-01T00:00:00Z"},
		{RequestID: "dup", Agent: "bare", Backend: "litellm", Model: "m1", InputTokens: 100, StartedAt: "2026-01-01T00:00:00Z"},
	}
	mergeWireLedger(agg, rows, discardLogger())

	if got := agg.TotalTokens; got != before+100 {
		t.Fatalf("TotalTokens = %d, want %d (duplicate ledger line counted once)", got, before+100)
	}
	assertNoDuplicateRequestIDs(t, agg)
}

// TestWireLedger_CopilotDeferralPreserved is the $18k -> $394 regression guard:
// a session observed from its start is counted once from the wire, a session
// that predates capture is counted once from its transcript, and the agent's
// two sessions are never summed twice.
func TestWireLedger_CopilotDeferralPreserved(t *testing.T) {
	dir := t.TempDir()
	writeCopilotShutdownSession(t, dir, "session-old", "10:00:00", 1000, 500)
	writeCopilotShutdownSession(t, dir, "session-live", "11:00:00", 1000, 500)

	since := mustParseMillisCopilot(t, "2026-08-10T10:30:00Z")
	rows := []wireLedgerRow{{
		RequestID: "w-live", Agent: "quality", Backend: BackendCopilot, Model: "gpt-4",
		InputTokens: 1000, OutputTokens: 500,
		StartedAt: "2026-08-10T11:00:00Z", EndedAt: "2026-08-10T11:00:05Z",
	}}
	captured := wireLiveCapturedFromRows(rows)
	if !captured("quality", "gpt-4") {
		t.Fatal("ledger-backed live-capture predicate does not see the Copilot row")
	}

	agg, err := ScanCopilotSessionTree(dir, CopilotScanOptions{
		LiveCaptureSinceMs: since,
		LiveCaptured:       captured,
		DefaultAgent:       "quality",
	})
	if err != nil {
		t.Fatal(err)
	}
	// The live session was observed from its start, so its shutdown tokens are
	// deferred; only the pre-capture session's transcript tokens remain.
	if agg.TotalTokens != 1500 {
		t.Fatalf("after deferral TotalTokens = %d, want 1500 (pre-capture only)", agg.TotalTokens)
	}

	mergeWireLedger(agg, rows, discardLogger())

	// One pre-capture transcript observation + one live wire observation.
	if agg.TotalTokens != 3000 {
		t.Fatalf("merged TotalTokens = %d, want 3000 (each session once)", agg.TotalTokens)
	}
	assertNoDuplicateRequestIDs(t, agg)
}

func writeCopilotShutdownSession(t *testing.T, root, name, clock string, input, output int64) {
	t.Helper()
	sessDir := filepath.Join(root, name)
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	events := []copilotEvent{
		{Type: "session.start", Data: mustMarshal(t, copilotSessionStart{
			SessionID: name, SelectedModel: "gpt-4", Context: copilotContext{Cwd: "/data/agents/quality"},
		})},
		{Type: "user.message", Timestamp: "2026-08-10T" + clock + "Z", Data: mustMarshal(t, copilotUserMessage{Content: "work"})},
		{Type: "session.shutdown", Data: mustMarshal(t, copilotShutdown{
			ModelMetrics: map[string]copilotModelMetric{
				"gpt-4": {Usage: copilotUsage{InputTokens: input, OutputTokens: output}},
			},
		})},
	}
	writeEventsFileAt(t, sessDir, events)
}

// TestWireLedger_EnableDisableTotals drives the collector's scan with the read
// disabled and then enabled: the sink total is used unchanged without the
// ledger, and the ledger replaces the sink once it exists.
func TestWireLedger_EnableDisableTotals(t *testing.T) {
	dir := t.TempDir()
	// A cumulative inference sink session (agent "bare", 100 tokens).
	writeFile(t, dir, "inference-bare.jsonl", strings.Join([]string{
		`{"role":"user","agent":"bare","backend":"inference","model":"m1"}`,
		`{"role":"assistant","agent":"bare","backend":"inference","model":"m1","input_tokens":100}`,
	}, "\n")+"\n")

	// Without a ledger path the collector keeps the sink read: 100 tokens.
	off := NewCollector(dir, discardLogger())
	off.SetPersistPath("")
	off.scan()
	offSummary := off.Summary()
	if offSummary == nil {
		t.Fatal("ledger off produced no summary")
	}
	if offSummary.TotalTokens != 100 {
		t.Fatalf("ledger off TotalTokens = %d, want 100", offSummary.TotalTokens)
	}

	// With the ledger present the sink session is replaced by wire rows.
	rows := []wireLedgerRow{{
		RequestID: "w1", Agent: "bare", Backend: "litellm", Model: "m1",
		InputTokens: 100, StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:00:01Z",
	}}
	writeWireLedgerFile(t, dir, rows)

	on := NewCollector(dir, discardLogger())
	on.SetPersistPath("")
	on.SetWireLedgerPath(WireLedgerPath(dir))
	on.scan()
	summary := on.Summary()
	if summary == nil {
		t.Fatal("ledger on produced no summary")
	}
	if summary.TotalTokens != 100 {
		t.Fatalf("ledger on TotalTokens = %d, want 100 (sink replaced, not doubled)", summary.TotalTokens)
	}
	if summary.SessionCount != 1 {
		t.Fatalf("ledger on SessionCount = %d, want 1", summary.SessionCount)
	}
	if got := summary.Sessions[0].MeasureSource; got != string(MeasureSourceWire) {
		t.Errorf("ledger on session MeasureSource = %q, want wire", got)
	}
	assertNoDuplicateRequestIDs(t, summary)
}
