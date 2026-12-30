package dashboard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/crux/metricscache"
)

// TestMetricsCacheContractRoundTrip pins the agent metrics cache wire
// contract across the module boundary (hivecommons/hive#28450): the map the
// dashboard's collector builds and serializes must read back through the
// Crux agent runtime's parser, so a writer-side rename of the path, a key or
// the default target fails here instead of silently silencing the
// "[COVERAGE] Current: N% | Target: M%." kick preamble on every agent.
func TestMetricsCacheContractRoundTrip(t *testing.T) {
	// The writer writes the shared contract path, not a private spelling of
	// it (saveToDisk's metricsCacheFile).
	if metricsCacheFile != metricscache.Path {
		t.Fatalf("metricsCacheFile = %q, want the shared metricscache.Path %q", metricsCacheFile, metricscache.Path)
	}

	path := filepath.Join(t.TempDir(), filepath.Base(metricscache.Path))

	// The exact map shape collect() builds and saveToDisk serializes.
	metrics := map[string]any{
		metricscache.CIMaintainerKey: ciMaintainerCoverageMetrics(85, true, 93),
	}
	data, err := json.Marshal(metrics)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := metricscache.ReadCoveragePreamble(path), "[COVERAGE] Current: 85% | Target: 93%."; got != want {
		t.Fatalf("ReadCoveragePreamble = %q, want %q", got, want)
	}

	// An unknown reading keeps the coverage key at 0 for backwards
	// compatibility; the preamble still reads it.
	metrics = map[string]any{
		metricscache.CIMaintainerKey: ciMaintainerCoverageMetrics(0, false, 93),
	}
	if data, err = json.Marshal(metrics); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := metricscache.ReadCoveragePreamble(path), "[COVERAGE] Current: 0% | Target: 93%."; got != want {
		t.Fatalf("ReadCoveragePreamble (unknown coverage) = %q, want %q", got, want)
	}

	// A cache entry without a target falls back to the shared default.
	legacy := map[string]any{
		metricscache.CIMaintainerKey: map[string]any{metricscache.CoverageKey: 42},
	}
	if data, err = json.Marshal(legacy); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("[COVERAGE] Current: 42%% | Target: %d%%.", metricscache.DefaultCoverageTarget)
	if got := metricscache.ReadCoveragePreamble(path); got != want {
		t.Fatalf("ReadCoveragePreamble (default target) = %q, want %q", got, want)
	}
}
