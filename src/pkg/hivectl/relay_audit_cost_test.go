package hivectl

import "testing"

func TestApplyAuditCost(t *testing.T) {
	executor := map[string]AuditUsage{"executor": {InputTokens: 1_000_000, OutputTokens: 1000}}
	tests := []struct {
		name       string
		rec        RelayAuditRecord
		wantStatus string
		wantReason string
	}{
		{"priced", RelayAuditRecord{Model: "claude-opus-4-6", Usage: executor}, CostStatusPriced, ""},
		{"no usage", RelayAuditRecord{Model: "claude-opus-4-6"}, CostStatusUnknown, CostReasonNoUsage},
		{"empty counts", RelayAuditRecord{Model: "claude-opus-4-6", Usage: map[string]AuditUsage{"executor": {}}}, CostStatusUnknown, CostReasonNoUsage},
		{"no model", RelayAuditRecord{Usage: executor}, CostStatusUnknown, CostReasonNoModel},
		{"advisor tokens", RelayAuditRecord{Model: "claude-opus-4-6", Usage: map[string]AuditUsage{
			"executor": {InputTokens: 10}, "advisor": {InputTokens: 5}}}, CostStatusUnknown, CostReasonMultiRoleUsage},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.rec
			rec.applyAuditCost()
			if rec.CostStatus != tc.wantStatus || rec.CostReason != tc.wantReason {
				t.Fatalf("status=%q reason=%q, want %q %q", rec.CostStatus, rec.CostReason, tc.wantStatus, tc.wantReason)
			}
			if (rec.CostUSD != nil) != (tc.wantStatus == CostStatusPriced) {
				t.Fatalf("cost_usd = %v for status %q", rec.CostUSD, rec.CostStatus)
			}
			if rec.CostUSD != nil && *rec.CostUSD <= 0 {
				t.Fatalf("cost_usd = %v, want a positive price", *rec.CostUSD)
			}
		})
	}
}
