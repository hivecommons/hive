package tokens

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestGeneratePriceTableSnapshot generates a snapshot of the current modelPrices table.
// Run with: go test -run TestGeneratePriceTableSnapshot -update ./src/pkg/tokens
func TestGeneratePriceTableSnapshot(t *testing.T) {
	update := os.Getenv("UPDATE_SNAPSHOT") == "1"
	snapshotPath := filepath.Join("testdata", "price-table-snapshot.json")

	data, err := json.MarshalIndent(modelPrices, "", "  ")
	if err != nil {
		t.Fatalf("marshal modelPrices: %v", err)
	}

	if update {
		if err := os.WriteFile(snapshotPath, data, 0o644); err != nil {
			t.Fatalf("write snapshot: %v", err)
		}
		t.Logf("Updated snapshot at %s", snapshotPath)
		return
	}

	expected, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatalf("read snapshot: %v (run with UPDATE_SNAPSHOT=1 to create)", err)
	}

	// Compare ignoring whitespace differences
	var gotMap, expectedMap map[string]ModelPrice
	if err := json.Unmarshal(data, &gotMap); err != nil {
		t.Fatalf("unmarshal got: %v", err)
	}
	if err := json.Unmarshal(expected, &expectedMap); err != nil {
		t.Fatalf("unmarshal expected: %v", err)
	}

	if len(gotMap) != len(expectedMap) {
		t.Errorf("model count mismatch: got %d, expected %d", len(gotMap), len(expectedMap))
	}

	for k, v := range expectedMap {
		if gv, ok := gotMap[k]; !ok {
			t.Errorf("missing model in current table: %s", k)
		} else if gv != v {
			t.Errorf("price mismatch for %s: got %+v, expected %+v", k, gv, v)
		}
	}
	for k := range gotMap {
		if _, ok := expectedMap[k]; !ok {
			t.Errorf("extra model in current table: %s", k)
		}
	}
}
