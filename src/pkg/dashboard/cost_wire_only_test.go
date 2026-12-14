package dashboard

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/tokens"
)

// wireOnlyCostSummary is a P2-shaped aggregate: "scanner" has a transcript,
// "bare" was measured only on the wire. withWire=false drops the wire agent and
// every provenance field, which is the transcript-only (ledger off) shape.
func wireOnlyCostSummary(withWire bool) tokens.AggregateSummary {
	const model = "claude-sonnet-4-5"
	scanner := tokens.SessionSummary{
		SessionID: "s1", Agent: "scanner", Model: model, Backend: tokens.BackendClaude,
		InputTokens: 1_000_000, OutputTokens: 100_000, TotalTokens: 1_100_000, FirstActive: 100, LastActive: 200,
	}
	agg := tokens.AggregateSummary{
		ByModelDetail: map[string]*tokens.AgentModelBucket{model: {Input: 1_000_000, Output: 100_000, Sessions: 1}},
		ByAgentDetail: map[string]*tokens.AgentModelBucket{"scanner": {Input: 1_000_000, Output: 100_000, Sessions: 1}},
		ByAgent:       map[string]int64{"scanner": 1_100_000},
		ByModel:       map[string]int64{model: 1_100_000},
		Sessions:      []tokens.SessionSummary{scanner},
		SessionCount:  1,
		TotalTokens:   1_100_000,
	}
	if !withWire {
		return agg
	}
	wire := tokens.SessionSummary{
		SessionID: "wire:bare:copilot:" + model, Agent: "bare", Model: model, Backend: tokens.BackendCopilot,
		InputTokens: 400_000, OutputTokens: 40_000, TotalTokens: 440_000, FirstActive: 300, LastActive: 400,
		MeasureSource: string(tokens.MeasureSourceWire), BillingBasis: string(tokens.BillingBasisUnknown),
	}
	agg.Sessions = append(agg.Sessions, wire)
	agg.SessionCount = 2
	agg.TotalTokens += wire.TotalTokens
	agg.ByAgent["bare"] = wire.TotalTokens
	agg.ByModel[model] += wire.TotalTokens
	agg.ByAgentDetail["scanner"].MeasureSource = string(tokens.MeasureSourceTranscript)
	agg.ByAgentDetail["bare"] = &tokens.AgentModelBucket{Input: 400_000, Output: 40_000, Sessions: 1, MeasureSource: string(tokens.MeasureSourceWire)}
	agg.ByModelDetail[model] = &tokens.AgentModelBucket{Input: 1_400_000, Output: 140_000, Sessions: 2, MeasureSource: string(tokens.MeasureSourceMixed)}
	agg.MeasureSource = string(tokens.MeasureSourceMixed)
	agg.Mixed = true
	return agg
}

func costAgentRow(t *testing.T, est costEstimated, name string) costModelEntry {
	t.Helper()
	for _, r := range est.ByAgent {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("agent %q not in by_agent: %+v", name, est.ByAgent)
	return costModelEntry{}
}

// TestEstimatedCostWireOnlyAgent: /api/cost reports a wire-only agent at agent
// level (measure_source wire, pr_attribution none) inside the total, and leaves
// the transcript agent's row and the transcript-only payload unchanged (#21095).
func TestEstimatedCostWireOnlyAgent(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Tokens: tokenCollectorWithSummary(t, wireOnlyCostSummary(true))}
	est := s.estimatedCost()

	bare := costAgentRow(t, est, "bare")
	if bare.MeasureSource != "wire" || bare.PRAttribution != "none" {
		t.Fatalf("wire-only row = measure_source %q, pr_attribution %q; want wire/none", bare.MeasureSource, bare.PRAttribution)
	}
	if bare.USD <= 0 {
		t.Fatalf("wire-only agent USD = %v, want counted", bare.USD)
	}
	scanner := costAgentRow(t, est, "scanner")
	if scanner.MeasureSource != "transcript" || scanner.PRAttribution != "inferred" {
		t.Fatalf("transcript row = %q/%q, want transcript/inferred", scanner.MeasureSource, scanner.PRAttribution)
	}
	if math.Abs(est.TotalUSD-(bare.USD+scanner.USD)) > 1e-9 {
		t.Fatalf("total_usd = %v, want both agents %v", est.TotalUSD, bare.USD+scanner.USD)
	}
	var sawWireSession bool
	for _, sn := range est.BySession {
		if sn.Agent == "bare" {
			sawWireSession = true
			if sn.PRAttribution != "none" || sn.MeasureSource != "wire" {
				t.Fatalf("wire-only session = %+v, want measure_source wire, pr_attribution none", sn)
			}
		}
	}
	if !sawWireSession {
		t.Fatal("wire-only session missing from by_session")
	}

	// Transcript-only (ledger off): same scanner figure, no provenance keys.
	plain := newTestServer()
	plain.deps = &Dependencies{Tokens: tokenCollectorWithSummary(t, wireOnlyCostSummary(false))}
	base := plain.estimatedCost()
	if got := costAgentRow(t, base, "scanner"); got.USD != scanner.USD {
		t.Fatalf("transcript agent USD changed: %v with a wire agent, %v without", scanner.USD, got.USD)
	}
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"measure_source"`, `"pr_attribution"`} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("transcript-only payload carries %s: %s", key, raw)
		}
	}
}
