package tokens

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// writeEmptyFile creates an empty ledger file (its directory included) so the
// collector sees an active ledger with no rows.
func writeEmptyFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o644)
}

// reconcileFixture builds one transcript aggregate and one wire ledger that
// together exercise every reason bucket, and returns them with the report.
//
// Layout:
//   - agent alpha / m-a: transcript session A1 (100 tok) reconciled with wire
//     row req-recon (100 tok); transcript session A2 (50 tok) whose window
//     covers wire row req-overlap (55 tok) with no shared id.
//   - agent beta / m-b: no transcript; wire row req-wireonly (200 tok), plus a
//     duplicate ledger line for the same request id.
//   - agent gamma / m-c: transcript only (300 tok), no wire.
//   - unattributed: one wire row with no agent (10 tok) and one transcript
//     session with no agent (20 tok).
func reconcileFixture() (*AggregateSummary, []wireLedgerRow) {
	agg := &AggregateSummary{
		Sessions: []SessionSummary{
			{
				SessionID: "A1", Agent: "alpha", Model: "m-a", Backend: "claude",
				InputTokens: 60, OutputTokens: 40, TotalTokens: 100,
				FirstActive: 1000, LastActive: 2000,
				Usage: []UsageEvent{{
					TimestampMs: 1500, Model: "m-a", Input: 60, Output: 40, RequestID: "req-recon",
				}},
			},
			{
				SessionID: "A2", Agent: "alpha", Model: "m-a", Backend: "claude",
				InputTokens: 50, TotalTokens: 50,
				FirstActive: 5000, LastActive: 6000,
			},
			{
				SessionID: "G1", Agent: "gamma", Model: "m-c", Backend: "claude",
				InputTokens: 300, TotalTokens: 300,
				FirstActive: 10, LastActive: 20,
			},
			{
				SessionID: "U1", Agent: "", Model: "m-x", Backend: "claude",
				InputTokens: 20, TotalTokens: 20,
			},
		},
	}
	agg.TotalTokens = 100 + 50 + 300 + 20

	rows := []wireLedgerRow{
		{RequestID: "req-recon", Agent: "alpha", Backend: "litellm", Model: "m-a",
			InputTokens: 70, OutputTokens: 30, StartedAt: "1970-01-01T00:00:01.500Z", EndedAt: "1970-01-01T00:00:01.600Z"},
		{RequestID: "req-overlap", Agent: "alpha", Backend: "litellm", Model: "m-a",
			InputTokens: 55, StartedAt: "1970-01-01T00:00:05.100Z", EndedAt: "1970-01-01T00:00:05.200Z"},
		{RequestID: "req-wireonly", Agent: "beta", Backend: "litellm", Model: "m-b",
			InputTokens: 200, StartedAt: "1970-01-01T00:00:09.000Z", EndedAt: "1970-01-01T00:00:09.100Z"},
		// Duplicate ledger line: same request id as above, must be dropped.
		{RequestID: "req-wireonly", Agent: "beta", Backend: "litellm", Model: "m-b",
			InputTokens: 200, StartedAt: "1970-01-01T00:00:09.000Z", EndedAt: "1970-01-01T00:00:09.100Z"},
		// Unattributed: no agent.
		{RequestID: "req-noagent", Agent: "", Backend: "litellm", Model: "m-a", InputTokens: 10},
	}
	return agg, rows
}

func findReconcileRow(t *testing.T, rows []ReconcileRow, agent, model string) ReconcileRow {
	t.Helper()
	for _, r := range rows {
		if r.Agent == agent && r.Model == model {
			return r
		}
	}
	t.Fatalf("no reconcile row for agent=%q model=%q in %+v", agent, model, rows)
	return ReconcileRow{}
}

func TestBuildWireReconcileReport_AllBuckets(t *testing.T) {
	agg, rows := reconcileFixture()
	report := buildWireReconcileReport(agg, rows)

	wantBuckets := map[ReconcileBucket]int{
		ReconcileBucketWireOnlyNoTranscript:        1,
		ReconcileBucketTranscriptOnlyNoWire:        1,
		ReconcileBucketReconciledRequestID:         1,
		ReconcileBucketWindowOverlapTranscriptWins: 1,
		ReconcileBucketDuplicateRequestIDDropped:   1,
		ReconcileBucketUnattributed:                2,
	}
	for b, want := range wantBuckets {
		if got := report.Buckets[b]; got != want {
			t.Errorf("bucket %s = %d, want %d", b, got, want)
		}
	}
	if report.LedgerRows != 5 {
		t.Errorf("ledger_rows = %d, want 5", report.LedgerRows)
	}
	if report.WireRequests != 3 {
		t.Errorf("wire_requests = %d, want 3", report.WireRequests)
	}
	if report.TranscriptSessions != 3 {
		t.Errorf("transcript_sessions = %d, want 3", report.TranscriptSessions)
	}
	if report.Unattributed.WireRows != 1 || report.Unattributed.TranscriptSessions != 1 {
		t.Errorf("unattributed = %+v, want 1 wire row and 1 transcript session", report.Unattributed)
	}

	// --- per agent ---
	alpha := findReconcileRow(t, report.ByAgent, "alpha", "")
	if alpha.WireTokens == nil || *alpha.WireTokens != 155 {
		t.Errorf("alpha wire tokens = %v, want 155", alpha.WireTokens)
	}
	if alpha.TranscriptTokens == nil || *alpha.TranscriptTokens != 150 {
		t.Errorf("alpha transcript tokens = %v, want 150", alpha.TranscriptTokens)
	}
	if alpha.DeltaTokens == nil || *alpha.DeltaTokens != 5 {
		t.Errorf("alpha delta = %v, want 5", alpha.DeltaTokens)
	}
	// One reconciled winner (req-recon) and one transcript winner (req-overlap);
	// session A2 is window-covered by that wire row, so it adds no separate
	// winner, and neither does the reconciled session A1.
	if alpha.Winners[string(MeasureSourceReconciled)] != 1 || alpha.Winners[string(MeasureSourceTranscript)] != 1 || alpha.Winners[string(MeasureSourceWire)] != 0 {
		t.Errorf("alpha winners = %v", alpha.Winners)
	}
	if alpha.Buckets[ReconcileBucketReconciledRequestID] != 1 || alpha.Buckets[ReconcileBucketWindowOverlapTranscriptWins] != 1 {
		t.Errorf("alpha buckets = %v", alpha.Buckets)
	}

	beta := findReconcileRow(t, report.ByAgent, "beta", "")
	if beta.WireTokens == nil || *beta.WireTokens != 200 {
		t.Errorf("beta wire tokens = %v, want 200 (duplicate must not add)", beta.WireTokens)
	}
	if beta.TranscriptTokens != nil {
		t.Errorf("beta transcript tokens = %v, want nil (never a zero for an absent measurement)", *beta.TranscriptTokens)
	}
	if beta.DeltaTokens != nil {
		t.Errorf("beta delta = %v, want nil when one side is absent", *beta.DeltaTokens)
	}
	if beta.Winners[string(MeasureSourceWire)] != 1 {
		t.Errorf("beta winners = %v, want wire=1", beta.Winners)
	}
	if beta.Buckets[ReconcileBucketDuplicateRequestIDDropped] != 1 {
		t.Errorf("beta buckets = %v, want one dropped duplicate", beta.Buckets)
	}

	gamma := findReconcileRow(t, report.ByAgent, "gamma", "")
	if gamma.WireTokens != nil {
		t.Errorf("gamma wire tokens = %v, want nil (no wire observation)", *gamma.WireTokens)
	}
	if gamma.TranscriptTokens == nil || *gamma.TranscriptTokens != 300 {
		t.Errorf("gamma transcript tokens = %v, want 300", gamma.TranscriptTokens)
	}
	if gamma.Buckets[ReconcileBucketTranscriptOnlyNoWire] != 1 {
		t.Errorf("gamma buckets = %v, want transcript_only_no_wire=1", gamma.Buckets)
	}

	// --- per model: m-a sums alpha's two wire rows and two sessions ---
	ma := findReconcileRow(t, report.ByModel, "", "m-a")
	if ma.WireTokens == nil || *ma.WireTokens != 155 || ma.TranscriptTokens == nil || *ma.TranscriptTokens != 150 {
		t.Errorf("m-a = wire %v transcript %v, want 155/150", ma.WireTokens, ma.TranscriptTokens)
	}
	mb := findReconcileRow(t, report.ByModel, "", "m-b")
	if mb.WireTokens == nil || *mb.WireTokens != 200 || mb.TranscriptTokens != nil {
		t.Errorf("m-b = wire %v transcript %v, want 200/nil", mb.WireTokens, mb.TranscriptTokens)
	}
	mc := findReconcileRow(t, report.ByModel, "", "m-c")
	if mc.TranscriptTokens == nil || *mc.TranscriptTokens != 300 || mc.WireTokens != nil {
		t.Errorf("m-c = wire %v transcript %v, want nil/300", mc.WireTokens, mc.TranscriptTokens)
	}

	// --- billing basis caveat: list price is not spend, unknown stays unknown ---
	if report.BillingBasis != string(BillingBasisUnknown) {
		t.Errorf("billing_basis = %q, want unknown", report.BillingBasis)
	}
	if report.CostBasis != reconcileCostBasis {
		t.Errorf("cost_basis = %q, want %q", report.CostBasis, reconcileCostBasis)
	}
	if report.Caveat == "" {
		t.Error("caveat is empty; the report must say list price is not spend")
	}
	if report.Enabled != true {
		t.Error("enabled = false on a built report")
	}
}

// TestBuildWireReconcileReport_CarriesBackend is the #21182 acceptance case:
// the report attributes a wire-only CLI backend's usage to agent, backend and
// model, and marks a row whose two sources named different backends as mixed.
func TestBuildWireReconcileReport_CarriesBackend(t *testing.T) {
	agg, rows := reconcileFixture()
	report := buildWireReconcileReport(agg, rows)

	// beta has wire usage only: the backend comes from the wire row.
	beta := findReconcileRow(t, report.ByAgent, "beta", "")
	if beta.Backend != "litellm" {
		t.Errorf("beta backend = %q, want litellm (the wire route)", beta.Backend)
	}
	if beta.Buckets[ReconcileBucketWireOnlyNoTranscript] != 1 {
		t.Errorf("beta buckets = %v, want wire_only_no_transcript=1", beta.Buckets)
	}

	// gamma has a transcript only: the backend comes from the session.
	gamma := findReconcileRow(t, report.ByAgent, "gamma", "")
	if gamma.Backend != "claude" {
		t.Errorf("gamma backend = %q, want claude", gamma.Backend)
	}

	// alpha was observed on the wire (litellm) and from a transcript (claude),
	// so the row states both rather than choosing one.
	alpha := findReconcileRow(t, report.ByAgent, "alpha", "")
	if alpha.Backend != reconcileBackendMixed {
		t.Errorf("alpha backend = %q, want %q", alpha.Backend, reconcileBackendMixed)
	}

	// Per-model rows carry the same attribution.
	mb := findReconcileRow(t, report.ByModel, "", "m-b")
	if mb.Backend != "litellm" {
		t.Errorf("m-b backend = %q, want litellm", mb.Backend)
	}
}

// TestBuildWireReconcileReport_SameSideBackendConflictIsMixed covers two wire
// observations of one agent/model that took different gateway routes.
func TestBuildWireReconcileReport_SameSideBackendConflictIsMixed(t *testing.T) {
	agg := &AggregateSummary{}
	rows := []wireLedgerRow{
		{RequestID: "r1", Agent: "omp", Backend: "litellm", Model: "m", InputTokens: 10,
			StartedAt: "2026-01-01T00:00:00Z"},
		{RequestID: "r2", Agent: "omp", Backend: "vllm", Model: "m", InputTokens: 10,
			StartedAt: "2026-01-01T00:00:01Z"},
	}
	report := buildWireReconcileReport(agg, rows)
	row := findReconcileRow(t, report.ByAgent, "omp", "")
	if row.Backend != reconcileBackendMixed {
		t.Errorf("backend = %q, want %q", row.Backend, reconcileBackendMixed)
	}
}

// TestBuildWireReconcileReport_AbsentSideIsNullInJSON proves the missing
// measurement is serialized as null, never as 0.
func TestBuildWireReconcileReport_AbsentSideIsNullInJSON(t *testing.T) {
	agg, rows := reconcileFixture()
	report := buildWireReconcileReport(agg, rows)
	b, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		ByAgent []map[string]json.RawMessage `json:"by_agent"`
	}
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, row := range decoded.ByAgent {
		var agent string
		if raw, ok := row["agent"]; ok {
			_ = json.Unmarshal(raw, &agent)
		}
		if agent != "beta" {
			continue
		}
		if string(row["transcript_tokens"]) != "null" {
			t.Errorf("beta transcript_tokens = %s, want null", row["transcript_tokens"])
		}
		if string(row["delta_tokens"]) != "null" {
			t.Errorf("beta delta_tokens = %s, want null", row["delta_tokens"])
		}
		return
	}
	t.Fatal("beta row missing from by_agent")
}

// TestBuildWireReconcileReport_DoesNotMutate proves the report is read-only:
// neither the transcript aggregate nor the ledger rows change.
func TestBuildWireReconcileReport_DoesNotMutate(t *testing.T) {
	agg, rows := reconcileFixture()
	aggBefore, err := json.Marshal(agg)
	if err != nil {
		t.Fatal(err)
	}
	rowsBefore, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}

	_ = buildWireReconcileReport(agg, rows)

	aggAfter, err := json.Marshal(agg)
	if err != nil {
		t.Fatal(err)
	}
	rowsAfter, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if string(aggBefore) != string(aggAfter) {
		t.Error("buildWireReconcileReport mutated the aggregate")
	}
	if string(rowsBefore) != string(rowsAfter) {
		t.Error("buildWireReconcileReport mutated the ledger rows")
	}
	for _, sess := range agg.Sessions {
		if sess.MeasureSource != "" {
			t.Errorf("session %s measure_source = %q; the report must not apply the merge", sess.SessionID, sess.MeasureSource)
		}
	}
}

// TestBuildWireReconcileReport_EmptyRendersZeros proves both sides empty is a
// valid report with explicit zero buckets, not an error or a nil.
func TestBuildWireReconcileReport_EmptyRendersZeros(t *testing.T) {
	report := buildWireReconcileReport(&AggregateSummary{}, nil)
	if report == nil {
		t.Fatal("report is nil for empty input")
	}
	if report.LedgerRows != 0 || report.WireRequests != 0 || report.TranscriptSessions != 0 {
		t.Errorf("counts = %d/%d/%d, want all 0", report.LedgerRows, report.WireRequests, report.TranscriptSessions)
	}
	for _, b := range allReconcileBuckets {
		if got, ok := report.Buckets[b]; !ok || got != 0 {
			t.Errorf("bucket %s = %d (present=%v), want an explicit 0", b, got, ok)
		}
	}
	if report.ByAgent == nil || report.ByModel == nil {
		t.Error("by_agent/by_model must be empty slices, not nil")
	}
	if len(report.ByAgent) != 0 || len(report.ByModel) != 0 {
		t.Errorf("rows = %d/%d, want 0/0", len(report.ByAgent), len(report.ByModel))
	}
}

// TestBuildWireReconcileReport_NilAggregate proves a nil aggregate (no scan
// yet) renders zeros instead of panicking.
func TestBuildWireReconcileReport_NilAggregate(t *testing.T) {
	report := buildWireReconcileReport(nil, []wireLedgerRow{{
		RequestID: "r1", Agent: "beta", Backend: "litellm", Model: "m-b", InputTokens: 10,
	}})
	if report == nil {
		t.Fatal("report is nil")
	}
	if report.WireRequests != 1 {
		t.Errorf("wire_requests = %d, want 1", report.WireRequests)
	}
	beta := findReconcileRow(t, report.ByAgent, "beta", "")
	if beta.TranscriptTokens != nil {
		t.Error("transcript tokens should be absent with a nil aggregate")
	}
}

// TestCollectorWireReconcileReport_OffByDefault proves the feature gate: with
// the knob off (no ledger path) the report does not exist and the transcript
// total is unchanged.
func TestCollectorWireReconcileReport_OffByDefault(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-a.jsonl", `{"model":"gpt-4","input_tokens":100,"output_tokens":50}`+"\n")

	c := NewCollector(dir, discardLogger())
	c.SetPersistPath(filepath.Join(t.TempDir(), "snapshot.json"))
	c.scan()

	if got := c.WireReconcileReport(); got != nil {
		t.Fatalf("report exists with the knob off: %+v", got)
	}
	summary := c.Summary()
	if summary == nil || summary.TotalTokens != 150 {
		t.Fatalf("transcript total = %v, want 150 unchanged", summary)
	}
}

// TestCollectorWireReconcileReport_EmptyLedger proves an enabled knob with an
// empty ledger and no transcripts renders zeros, without error.
func TestCollectorWireReconcileReport_EmptyLedger(t *testing.T) {
	dir := t.TempDir()
	path := WireLedgerPath(dir)
	if err := writeEmptyFile(path); err != nil {
		t.Fatal(err)
	}

	c := NewCollector(dir, discardLogger())
	c.SetPersistPath(filepath.Join(t.TempDir(), "snapshot.json"))
	c.SetWireLedgerPath(path)
	c.scan()

	report := c.WireReconcileReport()
	if report == nil {
		t.Fatal("report is nil with an active empty ledger")
	}
	if report.LedgerRows != 0 || report.WireRequests != 0 || report.TranscriptSessions != 0 {
		t.Errorf("counts = %d/%d/%d, want zeros", report.LedgerRows, report.WireRequests, report.TranscriptSessions)
	}
	for _, b := range allReconcileBuckets {
		if report.Buckets[b] != 0 {
			t.Errorf("bucket %s = %d, want 0", b, report.Buckets[b])
		}
	}
	if summary := c.Summary(); summary == nil || summary.TotalTokens != 0 {
		t.Errorf("total = %v, want 0", summary)
	}
}
