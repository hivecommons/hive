package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hivecommons/hive/pkg/tokens"
)

// snapshotPath is the fixture pkg/tokens' TestGeneratePriceTableSnapshot
// compares modelPrices against: testdata/price-table-snapshot.json beside the
// pricing.go at pricing.
func snapshotPath(pricing string) string {
	return filepath.Join(filepath.Dir(pricing), "testdata", "price-table-snapshot.json")
}

// renderSnapshot returns exactly what that test's UPDATE_SNAPSHOT=1 path
// writes for the table in src: json.MarshalIndent(modelPrices, "", "  ").
// Each literal converts to the nearest float64, as the compiler does.
func renderSnapshot(src []byte) ([]byte, error) {
	t, err := parseTable(src)
	if err != nil {
		return nil, err
	}
	prices := make(map[string]tokens.ModelPrice, len(t.Entries))
	for _, e := range t.Entries {
		f := func(name string) float64 {
			v, _ := e.Fields[name].Value.Float64()
			return v
		}
		prices[e.Key] = tokens.ModelPrice{
			InputPerMTok:      f(fieldInput),
			OutputPerMTok:     f(fieldOutput),
			CacheReadPerMTok:  f(fieldCacheRead),
			CacheWritePerMTok: f(fieldCacheWrite),
		}
	}
	return json.MarshalIndent(prices, "", "  ")
}

// writePricing writes the rewritten table to pricing and regenerates its
// snapshot from the same source, so a refresh never leaves the two out of
// step. It returns the snapshot path.
func writePricing(pricing string, out []byte) (string, error) {
	snap, err := renderSnapshot(out)
	if err != nil {
		return "", fmt.Errorf("render snapshot: %w", err)
	}
	// #nosec G703 -- pricing is the -pricing flag of this local maintainer tool, not remote input.
	if err := os.WriteFile(pricing, out, 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", pricing, err)
	}
	path := snapshotPath(pricing)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G703 -- path is testdata/price-table-snapshot.json beside the maintainer-supplied -pricing flag
		return "", fmt.Errorf("write snapshot: %w", err)
	}
	// #nosec G703 -- path is derived from the maintainer-supplied -pricing flag (its testdata snapshot).
	if err := os.WriteFile(path, snap, 0o644); err != nil {
		return "", fmt.Errorf("write snapshot: %w", err)
	}
	return path, nil
}
