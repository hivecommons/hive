// Command litellmprices reads a LiteLLM /model/info JSON catalog and emits
// a pinned price fixture for hive's token pricing table.
//
// Usage (from src/):
//
//	go run ./internal/tools/litellmprices --catalog <liteLLM-model-info.json> --commit <short-commit> --output pkg/tokens/testdata/litellm-pricing-<short-commit>.json
//
// The catalog is the raw response from a LiteLLM proxy's /model/info endpoint.
// The commit is the short git commit hash of the LiteLLM repository (or the
// commit of the catalog snapshot) that produced this catalog. It is recorded
// in the fixture header so prices can be traced to a specific catalog version.

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	// defaultTimeout bounds the catalog download if fetching from a URL.
	defaultTimeout = 30 * time.Second
	// dateLayout is the date format for the fixture.
	dateLayout = "2006-01-02"
	// usdPerTokenToPerMillion converts per-token prices to per-1M.
	usdPerTokenToPerMillion = 1_000_000.0
)

// LiteLLMCatalog is the structure of the /model/info response.
type LiteLLMCatalog struct {
	Data []struct {
		ModelName string `json:"model_name"`
		ModelInfo struct {
			Input      *float64 `json:"input_cost_per_token"`
			Output     *float64 `json:"output_cost_per_token"`
			CacheRead  *float64 `json:"cache_read_input_token_cost"`
			CacheWrite *float64 `json:"cache_creation_input_token_cost"`
		} `json:"model_info"`
	} `json:"data"`
}

// Fixture is the output price fixture with provenance metadata.
type Fixture struct {
	// GeneratedAt is when this fixture was generated.
	GeneratedAt string `json:"generated_at"`
	// CatalogCommit is the short git commit hash of the LiteLLM catalog source.
	CatalogCommit string `json:"catalog_commit"`
	// CatalogSource describes where the catalog came from (URL or file path).
	CatalogSource string `json:"catalog_source"`
	// Prices maps normalized model IDs to their per-1M-token prices.
	Prices map[string]ModelPrice `json:"prices"`
}

// ModelPrice mirrors tokens.ModelPrice for the fixture.
type ModelPrice struct {
	InputPerMTok      float64 `json:"input_per_mtok"`
	OutputPerMTok     float64 `json:"output_per_mtok"`
	CacheReadPerMTok  float64 `json:"cache_read_per_mtok"`
	CacheWritePerMTok float64 `json:"cache_write_per_mtok"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	var (
		catalogPath string
		commit      string
		outputPath  string
	)
	fs := flag.NewFlagSet("litellmprices", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&catalogPath, "catalog", "", "Path or URL to LiteLLM /model/info JSON catalog (required)")
	fs.StringVar(&commit, "commit", "", "Short git commit hash of the catalog source (required)")
	fs.StringVar(&outputPath, "output", "", "Output fixture file path (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if catalogPath == "" || commit == "" || outputPath == "" {
		fmt.Fprintln(stderr, "litellmprices: --catalog, --commit, and --output are required")
		fs.PrintDefaults()
		return 2
	}
	if len(commit) > 12 {
		fmt.Fprintf(stderr, "litellmprices: commit hash %q seems too long (expected short hash, <=12 chars)\n", commit)
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	catalog, err := fetchCatalog(ctx, catalogPath)
	if err != nil {
		fmt.Fprintf(stderr, "litellmprices: failed to fetch catalog: %v\n", err)
		return 1
	}

	fixture := convertCatalog(catalog, commit, catalogPath)

	data, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "litellmprices: failed to marshal fixture: %v\n", err)
		return 1
	}

	if err := os.WriteFile(outputPath, data, 0o644); err != nil {
		fmt.Fprintf(stderr, "litellmprices: failed to write fixture: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "litellmprices: wrote fixture with %d model prices to %s (catalog commit %s)\n",
		len(fixture.Prices), outputPath, commit)
	return 0
}

// fetchCatalog reads the catalog from a local file or HTTP(S) URL.
func fetchCatalog(ctx context.Context, path string) (LiteLLMCatalog, error) {
	var data []byte
	var err error
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if err != nil {
			return LiteLLMCatalog{}, fmt.Errorf("build request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "hive-litellmprices (+https://github.com/hivecommons/hive)")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return LiteLLMCatalog{}, fmt.Errorf("request failed: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return LiteLLMCatalog{}, fmt.Errorf("unexpected status %s", resp.Status)
		}
		data, err = io.ReadAll(resp.Body)
		if err != nil {
			return LiteLLMCatalog{}, fmt.Errorf("read body: %w", err)
		}
	} else {
		data, err = os.ReadFile(path)
		if err != nil {
			return LiteLLMCatalog{}, fmt.Errorf("read file: %w", err)
		}
	}

	var catalog LiteLLMCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return LiteLLMCatalog{}, fmt.Errorf("parse JSON: %w", err)
	}
	return catalog, nil
}

// convertCatalog converts the LiteLLM catalog to a hive price fixture.
func convertCatalog(catalog LiteLLMCatalog, commit, source string) Fixture {
	prices := make(map[string]ModelPrice)
	for _, d := range catalog.Data {
		name := strings.TrimSpace(d.ModelName)
		if name == "" || d.ModelInfo.Input == nil || d.ModelInfo.Output == nil {
			continue
		}
		// Normalize the model ID the same way hive does for price lookups.
		normalized := normalizeModelID(name)
		if normalized == "" {
			continue
		}
		p := ModelPrice{
			InputPerMTok:      *d.ModelInfo.Input * usdPerTokenToPerMillion,
			OutputPerMTok:     *d.ModelInfo.Output * usdPerTokenToPerMillion,
			CacheReadPerMTok:  *d.ModelInfo.Input * usdPerTokenToPerMillion,
			CacheWritePerMTok: *d.ModelInfo.Input * usdPerTokenToPerMillion,
		}
		if d.ModelInfo.CacheRead != nil {
			p.CacheReadPerMTok = *d.ModelInfo.CacheRead * usdPerTokenToPerMillion
		}
		if d.ModelInfo.CacheWrite != nil {
			p.CacheWritePerMTok = *d.ModelInfo.CacheWrite * usdPerTokenToPerMillion
		}
		prices[normalized] = p
	}

	return Fixture{
		GeneratedAt:   time.Now().UTC().Format(dateLayout),
		CatalogCommit: commit,
		CatalogSource: source,
		Prices:        prices,
	}
}

// normalizeModelID mirrors tokens.normalizeModelID so the fixture keys match
// the price table lookup keys exactly. Keep in sync with pkg/tokens/pricing.go.
func normalizeModelID(model string) string {
	id := strings.TrimSpace(strings.ToLower(model))
	if id == "" {
		return ""
	}
	// Strip provider prefix ("anthropic/claude-opus-4.8" -> "claude-opus-4.8").
	if idx := strings.LastIndex(id, "/"); idx >= 0 {
		id = id[idx+1:]
	}
	// Drop variant tag ("...:free").
	if idx := strings.Index(id, ":"); idx >= 0 {
		id = id[:idx]
	}
	// Unify separators.
	id = strings.ReplaceAll(id, ".", "-")
	id = strings.ReplaceAll(id, "_", "-")
	id = strings.ReplaceAll(id, " ", "-")
	// Collapse repeated dashes and trim edges.
	for strings.Contains(id, "--") {
		id = strings.ReplaceAll(id, "--", "-")
	}
	id = strings.Trim(id, "-")

	// Slice to first real model family marker (same as tokens.normalizeModelID).
	for _, marker := range []string{"claude-", "gpt-", "deepseek-", "llama-", "llama3-", "gemini-"} {
		if idx := strings.Index(id, marker); idx > 0 {
			id = id[idx:]
			break
		}
	}
	if strings.HasPrefix(id, "llama3-") {
		id = "llama-3-" + strings.TrimPrefix(id, "llama3-")
	}
	// Note: we do NOT strip the claude version suffix here because the
	// LiteLLM catalog uses the base model name without dated suffixes.
	// The fixture keys are the normalized base names.
	return strings.Trim(id, "-")
}