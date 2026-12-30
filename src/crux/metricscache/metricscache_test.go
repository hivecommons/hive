package metricscache

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestReadCoveragePreamble covers every outcome of the reader the agent
// runtime embeds in its kicks: the dashboard's writer side is pinned to the
// same schema constants by pkg/dashboard's round-trip test
// (hivecommons/hive#28450).
func TestReadCoveragePreamble(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	if got := ReadCoveragePreamble(filepath.Join(dir, "absent.json")); got != "" {
		t.Fatalf("missing file: ReadCoveragePreamble = %q, want %q", got, "")
	}
	if got := ReadCoveragePreamble(write("malformed.json", "{not json")); got != "" {
		t.Fatalf("malformed JSON: ReadCoveragePreamble = %q, want %q", got, "")
	}
	if got := ReadCoveragePreamble(write("no-entry.json", `{"quality":{}}`)); got != "" {
		t.Fatalf("no ci-maintainer entry: ReadCoveragePreamble = %q, want %q", got, "")
	}
	if got := ReadCoveragePreamble(write("no-coverage.json", `{"ci-maintainer":{"coverageTarget":91}}`)); got != "" {
		t.Fatalf("no coverage reading: ReadCoveragePreamble = %q, want %q", got, "")
	}

	got := ReadCoveragePreamble(write("happy.json", `{"ci-maintainer":{"coverage":85,"coverageTarget":93}}`))
	if want := "[COVERAGE] Current: 85% | Target: 93%."; got != want {
		t.Fatalf("ReadCoveragePreamble = %q, want %q", got, want)
	}

	// A cache entry without a target falls back to the shared default.
	got = ReadCoveragePreamble(write("legacy.json", `{"ci-maintainer":{"coverage":42}}`))
	want := fmt.Sprintf("[COVERAGE] Current: 42%% | Target: %d%%.", DefaultCoverageTarget)
	if got != want {
		t.Fatalf("ReadCoveragePreamble (default target) = %q, want %q", got, want)
	}
}

// TestSchemaValues pins the wire schema the dashboard's collector writes
// with: the path, the top-level key, the field names and the default target
// must stay exactly what both sides of the module boundary share.
func TestSchemaValues(t *testing.T) {
	if got, want := Path, "/data/metrics/agent-metrics-cache.json"; got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
	if got, want := CIMaintainerKey, "ci-maintainer"; got != want {
		t.Fatalf("CIMaintainerKey = %q, want %q", got, want)
	}
	if got, want := CoverageKey, "coverage"; got != want {
		t.Fatalf("CoverageKey = %q, want %q", got, want)
	}
	if got, want := CoverageTargetKey, "coverageTarget"; got != want {
		t.Fatalf("CoverageTargetKey = %q, want %q", got, want)
	}
	if DefaultCoverageTarget != 91 {
		t.Fatalf("DefaultCoverageTarget = %d, want 91", DefaultCoverageTarget)
	}
}
