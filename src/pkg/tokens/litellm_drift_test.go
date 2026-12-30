package tokens

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// litellmCatalogEntry represents a model entry in the LiteLLM catalog.
type litellmCatalogEntry struct {
	InputCostPerToken           float64 `json:"input_cost_per_token"`
	OutputCostPerToken          float64 `json:"output_cost_per_token"`
	CacheReadInputTokenCost     float64 `json:"cache_read_input_token_cost"`
	CacheCreationInputTokenCost float64 `json:"cache_creation_input_token_cost"`
	LiteLLMProvider             string  `json:"litellm_provider"`
	Source                      string  `json:"source"`
}

// TestLiteLLMPriceDriftReport compares hive's price table to the pinned LiteLLM catalog
// and reports differences. This test does NOT fail the build — it prints a drift report
// so maintainers can see where hive's hand-maintained rates differ from upstream.
// Run with: go test -run TestLiteLLMPriceDriftReport -v ./src/pkg/tokens
func TestLiteLLMPriceDriftReport(t *testing.T) {
	// Pinned LiteLLM catalog commit from pricing.go constant.
	// Fetched from: https://raw.githubusercontent.com/BerriAI/litellm/<SHA>/model_prices_and_context_window.json
	// Verified with: gh api repos/BerriAI/litellm/commits/<SHA>
	pinnedCommit := LiteLLMCatalogCommit
	shortCommit := LiteLLMCatalogCommitShort()

	catalogPath := filepath.Join("testdata", "litellm-catalog-"+shortCommit+".json")
	data, err := os.ReadFile(catalogPath)
	if err != nil {
		t.Fatalf("read catalog: %v", err)
	}

	var catalog map[string]litellmCatalogEntry
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatalf("unmarshal catalog: %v", err)
	}

	// Map hive normalized model IDs to likely LiteLLM catalog keys.
	// This is a best-effort mapping; not all hive models exist in the catalog.
	modelMap := map[string]string{
		// Anthropic (clean names exist in catalog)
		"claude-opus-5-5":   "claude-opus-5-5",
		"claude-opus-5":     "claude-opus-5",
		"claude-opus-4-8":   "claude-opus-4-8",
		"claude-opus-4-7":   "claude-opus-4-7",
		"claude-opus-4-6":   "claude-opus-4-6",
		"claude-opus-4-5":   "claude-opus-4-5",
		"claude-opus-4-1":   "claude-opus-4-1",
		"claude-fable-5":    "claude-fable-5",
		"claude-fable-5-1":  "claude-fable-5-1",
		"claude-fable-5-2":  "claude-fable-5-2",
		"claude-sonnet-5-5": "claude-sonnet-5-5",
		"claude-sonnet-5":   "claude-sonnet-5",
		"claude-sonnet-4-6": "claude-sonnet-4-6",
		"claude-sonnet-4-5": "claude-sonnet-4-5",
		"claude-haiku-4-5":  "claude-haiku-4-5",
		"claude-haiku-5-5":  "claude-haiku-5-5",

		// OpenAI
		"gpt-5-6":                  "gpt-5.6",
		"gpt-5-5":                  "gpt-5.5",
		"gpt-5-4":                  "gpt-5.4",
		"gpt-5-3":                  "gpt-5.3",
		"gpt-5-2":                  "gpt-5.2",
		"gpt-5-4-mini":             "gpt-5.4-mini",
		"gpt-5-mini":               "gpt-5-mini",
		"gpt-5-6-sol":              "gpt-5.6-sol",
		"gpt-5-6-terra":            "gpt-5.6-terra",
		"gpt-5-6-luna":             "gpt-5.6-luna",
		"gpt-5-3-codex-spark":      "gpt-5.3-codex-spark",
		"gpt-5-3-codex":            "gpt-5.3-codex",
		"gpt-6-astra":              "gpt-6-astra",
		"gpt-6-sol":                "gpt-6-sol",
		"gpt-6-luna":               "gpt-6-luna",
		"gpt-4-1":                  "gpt-4.1",
		"gpt-4o":                   "gpt-4o",
		"o3":                       "o3",
		"o4-mini":                  "o4-mini",
		"gpt-daybreak-blue-latest": "gpt-daybreak-blue-latest",
		"gpt-daybreak-red-latest":  "gpt-daybreak-red-latest",

		// DeepSeek
		"deepseek-chat":     "deepseek/deepseek-chat",
		"deepseek-v3":       "deepseek/deepseek-v3",
		"deepseek-reasoner": "deepseek/deepseek-r1",
		"deepseek-r1":       "deepseek/deepseek-r1",

		// Meta Llama
		"llama-3-3-70b":               "meta.llama3-3-70b-instruct-v1:0",
		"llama-3-3-70b-instruct":      "meta.llama3-3-70b-instruct-v1:0",
		"meta-llama-3-3-70b-instruct": "meta.llama3-3-70b-instruct-v1:0",

		// Google Gemini
		"gemini-flash-3-5":        "gemini-2.5-flash",
		"gemini-2-5-flash":        "gemini-2.5-flash",
		"gemini-2-0-flash":        "gemini-2.0-flash",
		"gemini-2-5-pro":          "gemini-2.5-pro",
		"gemini-3-pro-preview":    "gemini-3.1-pro-preview",
		"gemini-3-flash-preview":  "gemini-3-flash-preview",
		"gemini-3-7-flash":        "gemini-3.7-flash",
		"gemini-3-7-flash-high":   "gemini-3.7-flash",
		"gemini-3-7-flash-medium": "gemini-3.7-flash",
		"gemini-3-7-flash-low":    "gemini-3.7-flash",
		"gemini-3-6-flash":        "gemini-3.6-flash",
		"gemini-3-6-flash-high":   "gemini-3.6-flash",
		"gemini-3-6-flash-medium": "gemini-3.6-flash",
		"gemini-3-6-flash-low":    "gemini-3.6-flash",
		"gemini-3-5-flash":        "gemini-3.5-flash",
		"gemini-3-1-pro-preview":  "gemini-3.1-pro-preview",
		"gemini-3-1-pro-high":     "gemini-3.1-pro-preview",
		"gemini-3-1-pro-low":      "gemini-3.1-pro-preview",
		"gemini-3-8-flash":        "gemini-3.8-flash",

		// Other
		"grok-4-5":       "xai/grok-4.5",
		"kimi-k3":        "moonshot/kimi-k3",
		"kimi-k2-7-code": "moonshot/kimi-k2.7-code",
	}

	type driftEntry struct {
		HiveModel         string
		CatalogKey        string
		HiveIn            float64
		CatalogIn         float64
		HiveOut           float64
		CatalogOut        float64
		HiveCacheRead     float64
		CatalogCacheRead  float64
		HiveCacheWrite    float64
		CatalogCacheWrite float64
		InDiff            float64
		OutDiff           float64
		CacheReadDiff     float64
		CacheWriteDiff    float64
	}

	var drifts []driftEntry
	var matched, unmatched int

	for hiveModel, catalogKey := range modelMap {
		hivePrice, ok := modelPrices[hiveModel]
		if !ok {
			continue // model not in hive table (shouldn't happen)
		}
		catEntry, ok := catalog[catalogKey]
		if !ok {
			unmatched++
			continue
		}
		matched++

		// Convert catalog per-token to per-MTok
		catalogIn := catEntry.InputCostPerToken * 1_000_000
		catalogOut := catEntry.OutputCostPerToken * 1_000_000
		catalogCacheRead := catEntry.CacheReadInputTokenCost * 1_000_000
		catalogCacheWrite := catEntry.CacheCreationInputTokenCost * 1_000_000

		// Only report if there's a meaningful difference (> $0.001/MTok)
		const eps = 0.001
		inDiff := math.Abs(hivePrice.InputPerMTok - catalogIn)
		outDiff := math.Abs(hivePrice.OutputPerMTok - catalogOut)
		cacheReadDiff := math.Abs(hivePrice.CacheReadPerMTok - catalogCacheRead)
		cacheWriteDiff := math.Abs(hivePrice.CacheWritePerMTok - catalogCacheWrite)

		if inDiff > eps || outDiff > eps || cacheReadDiff > eps || cacheWriteDiff > eps {
			drifts = append(drifts, driftEntry{
				HiveModel:         hiveModel,
				CatalogKey:        catalogKey,
				HiveIn:            hivePrice.InputPerMTok,
				CatalogIn:         catalogIn,
				HiveOut:           hivePrice.OutputPerMTok,
				CatalogOut:        catalogOut,
				HiveCacheRead:     hivePrice.CacheReadPerMTok,
				CatalogCacheRead:  catalogCacheRead,
				HiveCacheWrite:    hivePrice.CacheWritePerMTok,
				CatalogCacheWrite: catalogCacheWrite,
				InDiff:            hivePrice.InputPerMTok - catalogIn,
				OutDiff:           hivePrice.OutputPerMTok - catalogOut,
				CacheReadDiff:     hivePrice.CacheReadPerMTok - catalogCacheRead,
				CacheWriteDiff:    hivePrice.CacheWritePerMTok - catalogCacheWrite,
			})
		}
	}

	// Print report
	t.Logf("=== LiteLLM Price Drift Report (pinned commit %s) ===", pinnedCommit)
	t.Logf("Models mapped: %d, matched in catalog: %d, not in catalog: %d", len(modelMap), matched, unmatched)
	t.Logf("Models with drift (>$0.001/MTok): %d", len(drifts))
	t.Logf("")

	if len(drifts) == 0 {
		t.Logf("No drift detected — hive prices match the pinned LiteLLM catalog.")
		return
	}

	t.Logf("%-30s %10s %10s %10s %10s %10s %10s %10s %10s %10s",
		"MODEL", "HIVE_IN", "CAT_IN", "Δ_IN", "HIVE_OUT", "CAT_OUT", "Δ_OUT", "HIVE_CR", "CAT_CR", "Δ_CR")
	for _, d := range drifts {
		t.Logf("%-30s %10.4f %10.4f %+10.4f %10.4f %10.4f %+10.4f %10.4f %10.4f %+10.4f",
			d.HiveModel,
			d.HiveIn, d.CatalogIn, d.InDiff,
			d.HiveOut, d.CatalogOut, d.OutDiff,
			d.HiveCacheRead, d.CatalogCacheRead, d.CacheReadDiff)
	}

	t.Logf("")
	t.Logf("NOTE: This test reports drift but does not fail. Rates legitimately differ")
	t.Logf("because hive uses list prices from vendor pages, while LiteLLM catalog may")
	t.Logf("reflect specific provider routings (Bedrock, Vertex, etc.) or different")
	t.Logf("tiers. Update the pinned catalog by running scripts/bump-litellm-catalog.sh")
	t.Logf("when you want to refresh the comparison baseline.")
}
