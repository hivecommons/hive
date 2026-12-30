// Package metricscache owns the agent metrics cache contract
// (hivecommons/hive#28450): the file the hive dashboard writes and the Crux
// agent runtime reads back on every kick.
//
// The dashboard's MetricsCollector (root module, pkg/dashboard
// metrics_collector.go) serializes its in-memory metrics map to Path with
// encoding/json; the agent manager embeds the coverage preamble line below
// into agent kicks so a quality agent starts every session knowing where
// coverage stands. The two sides live in different Go modules (the Crux
// module cannot import the root module), so the wire schema — the path, the
// top-level key, the field names and the default target — is declared once
// here, where both can import it, instead of being hand-copied on each side.
// A root-module round-trip test (pkg/dashboard metrics_cache_contract_test.go)
// serializes the dashboard's map and reads it back through ReadCoveragePreamble,
// so a writer-side rename fails CI instead of silently silencing the preamble.
package metricscache

import (
	"encoding/json"
	"fmt"
	"os"
)

const (
	// Path is where the dashboard persists the agent metrics cache: under
	// /data/metrics on the spoke's persistent volume, beside the MTTR and
	// PR/issue-count caches. A var on the reader side so tests can point it
	// at a temp file.
	Path = "/data/metrics/agent-metrics-cache.json"
	// CIMaintainerKey is the map entry the ci-maintainer card's coverage
	// metrics live under.
	CIMaintainerKey = "ci-maintainer"
	// CoverageKey is the measured coverage percentage (0 when unknown, for
	// backwards compatibility with the card's rendering).
	CoverageKey = "coverage"
	// CoverageTargetKey is the target the coverage loop drives toward.
	CoverageTargetKey = "coverageTarget"
	// DefaultCoverageTarget is the pct-bar target when
	// governor.coverage_target is unset.
	DefaultCoverageTarget = 91
)

// ReadCoveragePreamble reads the cache at path and returns the kick
// preamble line ("[COVERAGE] Current: N% | Target: M%.."), or "" when the
// cache is missing, malformed, or carries no usable coverage reading. The
// target falls back to DefaultCoverageTarget when the entry omits it.
func ReadCoveragePreamble(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var metrics map[string]map[string]json.Number
	if err := json.Unmarshal(data, &metrics); err != nil {
		return ""
	}
	ci, ok := metrics[CIMaintainerKey]
	if !ok {
		return ""
	}
	cov, err := ci[CoverageKey].Int64()
	if err != nil {
		return ""
	}
	target, err := ci[CoverageTargetKey].Int64()
	if err != nil {
		target = DefaultCoverageTarget
	}
	return fmt.Sprintf("[COVERAGE] Current: %d%% | Target: %d%%.", cov, target)
}
