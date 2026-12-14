package dashboard

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/proxy"
)

// TestTunnelEgressRowsVerifyWithChain writes the same row the production sink
// writes (the proxy's record detail through AuditLog) and proves the existing
// hash-chain verifier accepts it. The proxy test package cannot import
// auditchain itself without breaching the Crux outbound ratchet, so the chain
// half of the contract is pinned here, on the writer side.
func TestTunnelEgressRowsVerifyWithChain(t *testing.T) {
	rec := proxy.TunnelEgressRecord{
		Agent:      "coder",
		Kind:       proxy.TunnelEgressKindConnect,
		Host:       "example.com",
		Port:       443,
		ResolvedIP: "93.184.216.34",
		BytesUp:    10,
		BytesDown:  20,
		Start:      time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
		End:        time.Date(2026, 12, 2, 10, 0, 1, 0, time.UTC),
		Outcome:    proxy.TunnelEgressOutcomeAllowed,
	}

	path := filepath.Join(t.TempDir(), "audit.jsonl")
	a := chainedTestLog(t, path)
	a.LogRecordAt(rec.Start.UTC().Format(time.RFC3339), "system",
		proxy.AuditActionProxyTunnelEgress, rec.Detail(), rec.Agent, "", 0)

	rows := readAuditRows(t, path)
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	if rows[0].Action != proxy.AuditActionProxyTunnelEgress || rows[0].Agent != "coder" {
		t.Fatalf("unexpected row: %+v", rows[0])
	}
	if rows[0].RowHash == "" {
		t.Fatal("egress row was not chained")
	}

	report, err := VerifyAuditLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK() || report.Chained != 1 {
		t.Fatalf("chain did not verify the egress row: %+v", report)
	}
}
