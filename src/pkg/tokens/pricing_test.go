package tokens

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
)

const floatEps = 1e-9

func approxEqual(a, b float64) bool { return math.Abs(a-b) < floatEps }

func TestEstimateCostUSD_KnownModel(t *testing.T) {
	// claude-opus-4-8: $5/MTok in, $25/MTok out, $0.50 cache read, $6.25 cache write.
	// 1,000,000 input + 1,000,000 output = $5 + $25 = $30.
	usd, priced := EstimateCostUSD("claude-opus-4-8", 1_000_000, 1_000_000, 0, 0)
	if !priced {
		t.Fatalf("expected claude-opus-4-8 to be priced")
	}
	if !approxEqual(usd, 30.0) {
		t.Fatalf("expected $30.00, got $%.6f", usd)
	}

	// Add cache: 1M cache read ($0.50) + 1M cache write ($6.25) = +$6.75 -> $36.75.
	usd, _ = EstimateCostUSD("claude-opus-4-8", 1_000_000, 1_000_000, 1_000_000, 1_000_000)
	if !approxEqual(usd, 36.75) {
		t.Fatalf("expected $36.75 with cache, got $%.6f", usd)
	}
}

func TestEstimateCostUSD_UnknownModel(t *testing.T) {
	// Unknown models are now tier-estimated, never $0: exact=false but usd>0.
	usd, exact := EstimateCostUSD("some-unknown-model-9000", 1_000_000, 1_000_000, 0, 0)
	if exact {
		t.Fatalf("expected unknown model to be a tier estimate (exact=false)")
	}
	if usd <= 0 {
		t.Fatalf("expected a non-zero tier estimate for an unknown model, got $%.6f", usd)
	}
}

// TestFallbackTierOrdering guards the "smaller/older cheaper, bigger/newer
// pricier" heuristic: a mini/flash model must estimate cheaper than an
// opus/flagship one for identical token counts.
func TestFallbackTierOrdering(t *testing.T) {
	cheap, _ := EstimateCostUSD("mystery-flash-mini", 1_000_000, 1_000_000, 0, 0)
	big, _ := EstimateCostUSD("mystery-opus-max", 1_000_000, 1_000_000, 0, 0)
	mid, _ := EstimateCostUSD("mystery-model-x", 1_000_000, 1_000_000, 0, 0)
	if !(cheap < mid && mid < big) {
		t.Fatalf("tier ordering broken: cheap=%.4f mid=%.4f big=%.4f (want cheap<mid<big)", cheap, mid, big)
	}
	if cheap <= 0 {
		t.Fatalf("cheap tier must still be non-zero, got %.6f", cheap)
	}
}

// TestFallbackPriceTiers pins the tier FallbackPrice picks for ids absent from
// the exact table. "mini" must match as an id segment, not a substring, or every
// unlisted Gemini Pro/Ultra id lands in the cheap tier ("gemini" contains "mini").
func TestFallbackPriceTiers(t *testing.T) {
	cases := []struct {
		model string
		want  ModelPrice
	}{
		{"gpt-5-mini", tierCheap},
		{"o4-mini", tierCheap},
		{"openai/gpt-4o-mini", tierCheap},
		{"mystery-flash-mini", tierCheap},
		{"gemini-9-flash", tierCheap},
		{"gemini-9-flash-lite", tierCheap},
		{"gemini-3-5-pro", tierBig},
		{"gemini-4-pro", tierBig},
		{"google/gemini-4.5-pro", tierBig},
		{"gemini-3-ultra", tierBig},
		{"mystery-opus-max", tierBig},
		{"mystery-model-x", tierMid},
	}
	for _, tc := range cases {
		got, exact := FallbackPrice(tc.model)
		if exact {
			t.Errorf("FallbackPrice(%q) reported exact, want a tier estimate", tc.model)
		}
		if got != tc.want {
			t.Errorf("FallbackPrice(%q) = %+v, want %+v", tc.model, got, tc.want)
		}
	}
}

func TestEstimateCostUSD_FractionalTokens(t *testing.T) {
	// Half a million input tokens cost half the per-MTok input rate. Read the
	// rate from the table so the automated price refresh cannot break this.
	want := modelPrices["gpt-5-4"].InputPerMTok / 2
	usd, priced := EstimateCostUSD("gpt-5.4", 500_000, 0, 0, 0)
	if !priced {
		t.Fatalf("expected gpt-5.4 to be priced")
	}
	if !approxEqual(usd, want) {
		t.Fatalf("expected $%.6f, got $%.6f", want, usd)
	}
}

func TestEstimateCostUSD_UsesPerMillionTokenPrices(t *testing.T) {
	// 1,000,000 input tokens cost exactly the per-MTok input rate; treating the
	// table as per-1K would return 1000× that and per-token would explode.
	want := modelPrices["claude-sonnet-5"].InputPerMTok
	usd, priced := EstimateCostUSD("claude-sonnet-5", 1_000_000, 0, 0, 0)
	if !priced {
		t.Fatalf("expected claude-sonnet-5 to be priced")
	}
	if !approxEqual(usd, want) {
		t.Fatalf("1M input tokens at $%.2f/MTok = $%.2f, got $%.6f", want, want, usd)
	}
}

func TestNormalizeModelID(t *testing.T) {
	cases := map[string]string{
		"claude-opus-4-8":                   "claude-opus-4-8",
		"claude-opus-4.6":                   "claude-opus-4-6",
		"anthropic/claude-opus-4.8":         "claude-opus-4-8",
		"gpt-5.4":                           "gpt-5-4",
		"openai/gpt-5.4":                    "gpt-5-4",
		"deepseek/deepseek-chat:free":       "deepseek-chat",
		"  Claude-Opus-4-8  ":               "claude-opus-4-8",
		"meta-llama/Llama-3.3-70B-Instruct": "llama-3-3-70b-instruct",
		"aws/claude-sonnet-4-6":             "claude-sonnet-4-6",
		"bedrock/us.anthropic.claude-sonnet-4-6-20250514-v1:0": "claude-sonnet-4-6",
		"hosted_vllm/llama3.3-70B-Instruct":                    "llama-3-3-70b-instruct",
	}
	for in, want := range cases {
		if got := normalizeModelID(in); got != want {
			t.Errorf("normalizeModelID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLiteLLMRoutedModelsUseExactPrice(t *testing.T) {
	variants := []string{
		"claude-sonnet-4-6",
		"aws/claude-sonnet-4-6",
		"bedrock/us.anthropic.claude-sonnet-4-6-20250514-v1:0",
	}
	var want float64
	for i, v := range variants {
		usd, priced := EstimateCostUSD(v, 1_000_000, 1_000_000, 0, 0)
		if !priced {
			t.Fatalf("LiteLLM-routed variant %q should resolve to an exact list price", v)
		}
		if i == 0 {
			want = usd
		} else if !approxEqual(usd, want) {
			t.Fatalf("variant %q priced $%.6f, want $%.6f", v, usd, want)
		}
	}

	llamaUSD, priced := EstimateCostUSD("hosted_vllm/llama3.3-70B-Instruct", 1_000_000, 1_000_000, 0, 0)
	if !priced {
		t.Fatalf("LiteLLM llama alias should resolve to exact price")
	}
	llama := modelPrices["llama-3-3-70b-instruct"]
	if want := llama.InputPerMTok + llama.OutputPerMTok; !approxEqual(llamaUSD, want) {
		t.Fatalf("llama alias cost = $%.6f, want $%.2f", llamaUSD, want)
	}
}

func TestNormalizeVariantsResolveToSamePrice(t *testing.T) {
	// All three spellings must resolve to the same opus-4-8 price.
	variants := []string{"claude-opus-4-8", "claude-opus-4.8", "anthropic/claude-opus-4.8"}
	var want float64
	for i, v := range variants {
		usd, priced := EstimateCostUSD(v, 1_000_000, 0, 0, 0)
		if !priced {
			t.Fatalf("variant %q should be priced", v)
		}
		if i == 0 {
			want = usd
		} else if !approxEqual(usd, want) {
			t.Fatalf("variant %q priced $%.6f, want $%.6f", v, usd, want)
		}
	}
}

func TestEstimateFromSummary(t *testing.T) {
	agg := &AggregateSummary{
		ByModelDetail: map[string]*AgentModelBucket{
			"claude-opus-4-8": {Input: 1_000_000, Output: 1_000_000},
			"mystery-model":   {Input: 1_000_000, Output: 1_000_000},
		},
		ByAgentDetail: map[string]*AgentModelBucket{
			"scanner": {Input: 1_000_000, Output: 0},
		},
		Sessions: []SessionSummary{
			{Agent: "scanner", Model: "claude-opus-4-8", InputTokens: 1_000_000, TotalTokens: 1_000_000},
		},
	}

	est := EstimateFromSummary(agg)

	// Both models contribute now: opus-4-8 1M+1M = $30 (exact) plus
	// mystery-model 1M+1M at the mid tier ($1.25 in + $10 out = $11.25).
	if !approxEqual(est.TotalUSD, 41.25) {
		t.Fatalf("expected total $41.25 (exact + tier estimate), got $%.6f", est.TotalUSD)
	}

	if mc := est.ByModel["claude-opus-4-8"]; !mc.Priced || !approxEqual(mc.USD, 30.0) {
		t.Fatalf("claude-opus-4-8 model cost wrong: %+v", mc)
	}
	// mystery-model: tier-estimated (Priced=false) but non-zero and included.
	if mc := est.ByModel["mystery-model"]; mc.Priced || !approxEqual(mc.USD, 11.25) {
		t.Fatalf("mystery-model should be tier-estimated ~$11.25, got %+v", mc)
	}

	// UnpricedModels now means "tier-estimated" (still surfaced so the UI can
	// mark it ~approximate), not "excluded".
	foundUnpriced := false
	for _, m := range est.UnpricedModels {
		if m == "mystery-model" {
			foundUnpriced = true
		}
	}
	if !foundUnpriced {
		t.Fatalf("expected mystery-model in UnpricedModels (tier-estimated list), got %v", est.UnpricedModels)
	}

	// Per-agent: scanner used opus-4-8 (1M input) -> $5.
	if ac := est.ByAgent["scanner"]; !ac.Priced || !approxEqual(ac.USD, 5.0) {
		t.Fatalf("scanner agent cost wrong: %+v", ac)
	}

	if est.PriceTableDate != PriceTableDate() {
		t.Fatalf("price table date mismatch: %q vs %q", est.PriceTableDate, PriceTableDate())
	}
}

// TestEstimateFromSummary_ByAgentAdditiveAcrossModels guards
// hivecommons/hive#10025: an agent whose sessions span more than one model
// must be priced per-session at each session's own model, so sum(by_agent)
// stays additive with total_usd instead of pricing the whole agent bucket at
// one "dominant" model (which previously inflated the figure).
func TestEstimateFromSummary_ByAgentAdditiveAcrossModels(t *testing.T) {
	agg := &AggregateSummary{
		ByModelDetail: map[string]*AgentModelBucket{
			"claude-opus-4-8":  {Input: 1_000_000, Output: 0},
			"claude-haiku-4-5": {Input: 1_000_000, Output: 0},
		},
		ByAgentDetail: map[string]*AgentModelBucket{
			"scanner": {Input: 2_000_000, Output: 0},
		},
		Sessions: []SessionSummary{
			{Agent: "scanner", Model: "claude-opus-4-8", InputTokens: 1_000_000, TotalTokens: 1_000_000},
			{Agent: "scanner", Model: "claude-haiku-4-5", InputTokens: 1_000_000, TotalTokens: 1_000_000},
		},
	}

	est := EstimateFromSummary(agg)

	if !approxEqual(est.ByAgent["scanner"].USD, est.TotalUSD) {
		t.Fatalf("by_agent[scanner].usd (%.6f) must equal total_usd (%.6f) — single agent, so its cost is the whole total",
			est.ByAgent["scanner"].USD, est.TotalUSD)
	}

	var sumByModel float64
	for _, mc := range est.ByModel {
		sumByModel += mc.USD
	}
	if !approxEqual(est.ByAgent["scanner"].USD, sumByModel) {
		t.Fatalf("by_agent[scanner].usd (%.6f) must equal sum(by_model) (%.6f)",
			est.ByAgent["scanner"].USD, sumByModel)
	}
}

func TestEstimateFromSummary_Nil(t *testing.T) {
	est := EstimateFromSummary(nil)
	if est.TotalUSD != 0 {
		t.Fatalf("nil summary should yield $0, got %v", est.TotalUSD)
	}
	if est.ByModel == nil || est.ByAgent == nil {
		t.Fatalf("nil summary should still return initialized maps")
	}
}

// TestGPT53CodexPriced guards the auto-mode routing target so it stops being
// excluded from the estimated total.
func TestGPT53CodexPriced(t *testing.T) {
	for _, id := range []string{"gpt-5.3-codex", "gpt-5-3-codex", "openai/gpt-5.3-codex"} {
		if _, priced := EstimateCostUSD(id, 1_000_000, 0, 0, 0); !priced {
			t.Errorf("%q should be priced (auto-mode routes here)", id)
		}
	}
}

func TestIssue9804DropdownModelsPriced(t *testing.T) {
	cases := []struct {
		name   string
		models []string
	}{
		{"claude 5.x", []string{"claude-opus-5-5", "claude-opus-5", "claude-sonnet-5-5", "claude-fable-5", "claude-fable-5.1"}},
		{"codex gpt-6", []string{"gpt-6-astra", "gpt-6-sol", "gpt-6-luna"}},
		{"gemini 3 previews", []string{"gemini-3-pro-preview", "gemini-3-flash-preview"}},
		{"gemini 3.x fallback (#19520)", []string{"gemini-3.1-pro-preview", "gemini-3.8-flash", "gemini-3.5-flash"}},
		{"copilot fallback", []string{"gpt-4.1", "gpt-4o", "o3", "o4-mini", "gemini-2.5-pro"}},
		{"agy and omp selectors", []string{"gemini-3.7-flash-high", "gemini-3.6-flash-low", "gemini-3.1-pro-high", "claude-opus-4-6-thinking", "gpt-oss-120b-medium", "anthropic/claude-sonnet-5-5"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, model := range tc.models {
				if _, priced := LookupPrice(model); !priced {
					t.Errorf("%q should have an exact price entry", model)
				}
			}
		})
	}
}

// TestEstimateFromSummary_ModelDedup verifies dotted/dashed spellings of the
// same model collapse into one cost row (they must stay distinct for CLI
// launch, but not for cost).
func TestEstimateFromSummary_ModelDedup(t *testing.T) {
	agg := &AggregateSummary{
		ByModelDetail: map[string]*AgentModelBucket{
			"claude-opus-4.7": {Input: 1_000_000, Output: 0}, // Copilot spelling
			"claude-opus-4-7": {Input: 0, Output: 1_000_000}, // Claude CLI spelling
		},
		Sessions: []SessionSummary{},
	}
	est := EstimateFromSummary(agg)
	// Exactly one merged row for the two spellings.
	if n := len(est.ByModel); n != 1 {
		t.Fatalf("expected 1 merged model row, got %d: %v", n, est.ByModel)
	}
	var mc ModelCost
	for _, v := range est.ByModel {
		mc = v
	}
	// Tokens summed across both spellings.
	if mc.Input != 1_000_000 || mc.Output != 1_000_000 {
		t.Errorf("merged tokens wrong: in=%d out=%d, want 1M/1M", mc.Input, mc.Output)
	}
	// opus 1M in + 1M out = $5 + $25 = $30.
	if !approxEqual(mc.USD, 30.0) {
		t.Errorf("merged cost = $%.4f, want $30 (opus 1M in + 1M out)", mc.USD)
	}
}

// TestEstimateFromSummary_DropsRoutingAliases verifies "auto"/"default" are
// excluded from the cost table (they're selection modes, not models).
func TestEstimateFromSummary_DropsRoutingAliases(t *testing.T) {
	agg := &AggregateSummary{
		ByModelDetail: map[string]*AgentModelBucket{
			"auto":            {Input: 0, Output: 0},
			"default":         {Input: 0, Output: 0},
			"claude-opus-4-8": {Input: 1_000_000, Output: 0},
		},
	}
	est := EstimateFromSummary(agg)
	if _, ok := est.ByModel["auto"]; ok {
		t.Error("'auto' must not appear as a cost row")
	}
	if _, ok := est.ByModel["default"]; ok {
		t.Error("'default' must not appear as a cost row")
	}
	if _, ok := est.ByModel["claude-opus-4-8"]; !ok {
		t.Error("real model dropped")
	}
	if len(est.ByModel) != 1 {
		t.Errorf("expected only the real model, got %d rows: %v", len(est.ByModel), est.ByModel)
	}
	for _, m := range est.UnpricedModels {
		if m == "auto" || m == "default" {
			t.Errorf("routing alias %q leaked into UnpricedModels", m)
		}
	}
}

func TestFable51PricedAtFable5ListRate(t *testing.T) {
	p, priced := LookupPrice("claude-fable-5.1")
	if !priced {
		t.Fatal("claude-fable-5.1 must have an exact price, not a tier fallback")
	}
	// Same input/output tier as Fable 5 (#13488). Cache rates are compared
	// separately by the price-table refresh against the published source and
	// may legitimately differ between the two releases.
	want, _ := LookupPrice("claude-fable-5")
	if p.InputPerMTok != want.InputPerMTok || p.OutputPerMTok != want.OutputPerMTok {
		t.Errorf("claude-fable-5.1 = %+v, want fable-5 input/output rates %+v", p, want)
	}
}

// TestIssue18753FableAndHaiku55PricedExactly: Fable 5.2 and Haiku 5.5 have
// rows at Anthropic's published rates (Haiku 5.5 at its up-to-100K-token base
// rate), every spelling a spend record or Copilot can carry resolves to the
// same row, and a spend sample is priced exactly instead of by the tier guess.
func TestIssue18753FableAndHaiku55PricedExactly(t *testing.T) {
	cases := []struct {
		canonical string
		spellings []string
		want      ModelPrice
		// 1M input + 1M output + 1M cache read + 1M cache write.
		wantUSD float64
	}{
		{
			canonical: "claude-fable-5-2",
			spellings: []string{"claude-fable-5.2", "anthropic/claude-fable-5.2", "Claude-Fable-5-2"},
			want:      ModelPrice{InputPerMTok: 8.00, OutputPerMTok: 40.00, CacheReadPerMTok: 0.20, CacheWritePerMTok: 10.00},
			wantUSD:   8.00 + 40.00 + 0.20 + 10.00,
		},
		{
			canonical: "claude-haiku-5-5",
			spellings: []string{"claude-haiku-5.5", "anthropic/claude-haiku-5.5"},
			want:      ModelPrice{InputPerMTok: 0.10, OutputPerMTok: 0.50, CacheReadPerMTok: 0.01, CacheWritePerMTok: 0.125},
			wantUSD:   0.10 + 0.50 + 0.01 + 0.125,
		},
	}
	for _, tc := range cases {
		t.Run(tc.canonical, func(t *testing.T) {
			got, priced := LookupPrice(tc.canonical)
			if !priced {
				t.Fatalf("%s has no price row; it would fall back to the tier guess", tc.canonical)
			}
			if got != tc.want {
				t.Errorf("%s = %+v, want %+v", tc.canonical, got, tc.want)
			}
			for _, s := range tc.spellings {
				p, ok := LookupPrice(s)
				if !ok || p != got {
					t.Errorf("%q = %+v (priced=%v), want the %s row %+v", s, p, ok, tc.canonical, got)
				}
			}
			usd, exact := EstimateCostUSD(tc.canonical, 1_000_000, 1_000_000, 1_000_000, 1_000_000)
			if !exact {
				t.Errorf("%s spend was tier-estimated, want an exact list price", tc.canonical)
			}
			if math.Abs(usd-tc.wantUSD) > 1e-6 {
				t.Errorf("%s 1M of each token kind = $%.6f, want $%.6f", tc.canonical, usd, tc.wantUSD)
			}
		})
	}
}

// litellmFixture is the structure of the pinned LiteLLM price fixture.
type litellmFixture struct {
	GeneratedAt   string                      `json:"generated_at"`
	CatalogCommit string                      `json:"catalog_commit"`
	CatalogSource string                      `json:"catalog_source"`
	Prices        map[string]fixtureModelPrice `json:"prices"`
}

type fixtureModelPrice struct {
	InputPerMTok      float64 `json:"input_per_mtok"`
	OutputPerMTok     float64 `json:"output_per_mtok"`
	CacheReadPerMTok  float64 `json:"cache_read_per_mtok"`
	CacheWritePerMTok float64 `json:"cache_write_per_mtok"`
}

// TestLiteLLMPriceFixtureDrift guards against silent drift between the
// hand-maintained modelPrices table and the pinned LiteLLM catalog fixture.
// The fixture captures the LiteLLM /model/info catalog at a specific commit
// (e8b4f2a1 from BerriAI/liteLLM). If this test fails, the table has drifted
// from the pinned catalog. To update: regenerate the fixture with
// `go run ./internal/tools/litellmprices` against a new catalog commit, then
// update the fixture file and the LITELLM_CATALOG_COMMIT constant below.
func TestLiteLLMPriceFixtureDrift(t *testing.T) {
	const fixturePath = "testdata/litellm-pricing-e8b4f2a1.json"
	const expectedCommit = "e8b4f2a1"

	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	var fixture litellmFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}

	if fixture.CatalogCommit != expectedCommit {
		t.Fatalf("fixture catalog_commit = %q, want %q", fixture.CatalogCommit, expectedCommit)
	}

	const eps = 1e-9
	var mismatches []string
	for model, fp := range fixture.Prices {
		tablePrice, ok := modelPrices[model]
		if !ok {
			mismatches = append(mismatches, fmt.Sprintf("%s: missing from modelPrices table", model))
			continue
		}
		if math.Abs(tablePrice.InputPerMTok-fp.InputPerMTok) > eps ||
			math.Abs(tablePrice.OutputPerMTok-fp.OutputPerMTok) > eps ||
			math.Abs(tablePrice.CacheReadPerMTok-fp.CacheReadPerMTok) > eps ||
			math.Abs(tablePrice.CacheWritePerMTok-fp.CacheWritePerMTok) > eps {
			mismatches = append(mismatches, fmt.Sprintf("%s: table=%+v fixture=%+v", model, tablePrice, fp))
		}
	}

	if len(mismatches) > 0 {
		t.Fatalf("LiteLLM price fixture drift detected (catalog commit %s):\n%s\n\nTo resolve: either update the hand-maintained table to match the fixture, or regenerate the fixture from a new LiteLLM catalog commit using `go run ./internal/tools/litellmprices --catalog <catalog.json> --commit <short-commit> --output pkg/tokens/testdata/litellm-pricing-<short-commit>.json` and update LITELLM_CATALOG_COMMIT in gateway_pricing.go.",
			expectedCommit, strings.Join(mismatches, "\n"))
	}
}
