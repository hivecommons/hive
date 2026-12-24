package tokens

import (
	"sort"
	"sync"
	"time"
)

// Parallel-run diff: stage 3 of the accepted ccusage sourcing design
// (src/docs/design/token-metering-ccusage.md, "Phased implementation plan"
// step 3; hivecommons/hive#26111). For each backend listed in
// tokens.source.ccusage.parallel_diff the collector runs the pinned ccusage
// source next to Hive's own scanners and stores the structured delta in
// Diagnostics. It is report-only: nothing here is merged into the collector's
// aggregate, so totals and budget input are exactly what mode current reports.

// sourceDiffInterval spaces ccusage runs. The collector scans every 30s, but a
// ccusage run re-reads every transcript, so the report refreshes on a slower
// cadence; the last report stays visible in between.
const sourceDiffInterval = 5 * time.Minute

// SourceDiffSettings is the resolved tokens.source block the collector needs.
type SourceDiffSettings struct {
	// Mode is the configured tokens.source.mode, reported verbatim.
	Mode string
	// Path and Version are the bundled ccusage binary and its pinned release.
	Path    string
	Version string
	// Backends are the backends ccusage covers (tokens.source.ccusage.backends).
	Backends []string
	// ParallelDiff are the backends to run side by side.
	ParallelDiff []string
}

// SourceDiffTotals is one side's usage for a backend.
type SourceDiffTotals struct {
	Sessions    int   `json:"sessions"`
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cache_read"`
	CacheCreate int64 `json:"cache_create"`
	Total       int64 `json:"total"`
}

// SourceDiffEntry is the delta for one agent or model key.
type SourceDiffEntry struct {
	Key     string `json:"key"`
	Current int64  `json:"current"`
	CCUsage int64  `json:"ccusage"`
	// Delta is ccusage minus current.
	Delta int64 `json:"delta"`
}

// BackendSourceDiff is the parallel-run result for one backend.
type BackendSourceDiff struct {
	Backend string           `json:"backend"`
	Current SourceDiffTotals `json:"current"`
	CCUsage SourceDiffTotals `json:"ccusage"`
	// DeltaTotal is ccusage total tokens minus current total tokens.
	DeltaTotal int64             `json:"delta_total"`
	ByAgent    []SourceDiffEntry `json:"by_agent,omitempty"`
	ByModel    []SourceDiffEntry `json:"by_model,omitempty"`
	// Error is set when the ccusage source failed; the totals then carry only
	// the current side. A failed source is never partial success.
	Error string `json:"error,omitempty"`
}

// SourceDiffReport is the operator-visible parallel-run report.
type SourceDiffReport struct {
	Mode            string              `json:"mode"`
	CCUsageVersion  string              `json:"ccusage_version"`
	CoveredBackends []string            `json:"covered_backends"`
	ReportOnly      bool                `json:"report_only"`
	GeneratedAtMs   int64               `json:"generated_at_ms"`
	Backends        []BackendSourceDiff `json:"backends"`
}

// sourceDiffState holds the parallel run's configuration and last report.
type sourceDiffState struct {
	mu       sync.Mutex
	settings SourceDiffSettings
	sources  map[string]Source
	running  bool
	lastRun  time.Time
	report   *SourceDiffReport
}

// SetSourceDiff enables the report-only parallel run. A mode of current, or an
// empty parallel_diff list, leaves it off. Unknown backends or a bad binary
// path are an error, and the run stays off.
func (c *Collector) SetSourceDiff(s SourceDiffSettings) error {
	if s.Mode == "" || s.Mode == "current" || len(s.ParallelDiff) == 0 {
		c.diff.mu.Lock()
		c.diff.sources = nil
		c.diff.mu.Unlock()
		return nil
	}
	sources := make(map[string]Source, len(s.ParallelDiff))
	for _, b := range s.ParallelDiff {
		src, err := NewCCUsageSource(b, s.Path, s.Version, nil)
		if err != nil {
			return err
		}
		sources[b] = src
	}
	c.diff.mu.Lock()
	c.diff.settings = s
	c.diff.sources = sources
	c.diff.mu.Unlock()
	return nil
}

// SourceDiff returns the last parallel-run report, or nil when the run is off
// or has not completed yet. Callers must not mutate it.
func (c *Collector) SourceDiff() *SourceDiffReport {
	c.diff.mu.Lock()
	defer c.diff.mu.Unlock()
	return c.diff.report
}

// maybeRunSourceDiff starts a parallel run in the background when one is
// configured, none is running and the interval has passed. current is the
// final aggregate of this scan; only its per-backend totals are read, up front,
// so the goroutine never touches collector state.
func (c *Collector) maybeRunSourceDiff(current *AggregateSummary) {
	c.diff.mu.Lock()
	if len(c.diff.sources) == 0 || c.diff.running || time.Since(c.diff.lastRun) < sourceDiffInterval {
		c.diff.mu.Unlock()
		return
	}
	c.diff.running = true
	c.diff.mu.Unlock()
	snapshot := currentByBackend(current)
	go c.runSourceDiff(snapshot)
}

// runSourceDiff runs every configured ccusage source and stores the report.
func (c *Collector) runSourceDiff(current map[string]*AggregateSummary) {
	c.diff.mu.Lock()
	settings := c.diff.settings
	sources := c.diff.sources
	c.diff.mu.Unlock()

	rep := &SourceDiffReport{
		Mode:            settings.Mode,
		CCUsageVersion:  settings.Version,
		CoveredBackends: append([]string(nil), settings.Backends...),
		ReportOnly:      true,
	}
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		cur := current[name]
		if cur == nil {
			cur = &AggregateSummary{}
		}
		bd := BackendSourceDiff{Backend: name, Current: diffTotals(cur)}
		cc, err := sources[name].Scan()
		if err != nil {
			bd.Error = err.Error()
			c.logger.Warn("ccusage parallel-run failed", "backend", name, "error", err)
		} else {
			if cc == nil {
				cc = &AggregateSummary{}
			}
			bd.CCUsage = diffTotals(cc)
			bd.DeltaTotal = bd.CCUsage.Total - bd.Current.Total
			bd.ByAgent = diffEntries(cur.ByAgent, cc.ByAgent)
			bd.ByModel = diffEntries(cur.ByModel, cc.ByModel)
		}
		rep.Backends = append(rep.Backends, bd)
	}
	rep.GeneratedAtMs = time.Now().UnixMilli()

	c.diff.mu.Lock()
	c.diff.report = rep
	c.diff.lastRun = time.Now()
	c.diff.running = false
	c.diff.mu.Unlock()
}

// currentByBackend splits the collector's aggregate into one aggregate per
// backend, from the sessions each scanner labeled.
func currentByBackend(agg *AggregateSummary) map[string]*AggregateSummary {
	out := map[string]*AggregateSummary{}
	if agg == nil {
		return out
	}
	for _, sess := range agg.Sessions {
		if sess.Backend == "" {
			continue
		}
		b := out[sess.Backend]
		if b == nil {
			b = &AggregateSummary{ByAgent: map[string]int64{}, ByModel: map[string]int64{}}
			out[sess.Backend] = b
		}
		b.SessionCount++
		b.TotalInput += sess.InputTokens
		b.TotalOutput += sess.OutputTokens
		b.TotalCacheRead += sess.CacheRead
		b.TotalCacheCreate += sess.CacheCreate
		b.TotalTokens += sess.TotalTokens
		b.ByAgent[sess.Agent] += sess.TotalTokens
		b.ByModel[sess.Model] += sess.TotalTokens
	}
	return out
}

func diffTotals(a *AggregateSummary) SourceDiffTotals {
	return SourceDiffTotals{
		Sessions:    a.SessionCount,
		Input:       a.TotalInput,
		Output:      a.TotalOutput,
		CacheRead:   a.TotalCacheRead,
		CacheCreate: a.TotalCacheCreate,
		Total:       a.TotalTokens,
	}
}

// diffEntries lists the keys whose totals differ, largest absolute delta first.
func diffEntries(current, ccusage map[string]int64) []SourceDiffEntry {
	keys := map[string]bool{}
	for k := range current {
		keys[k] = true
	}
	for k := range ccusage {
		keys[k] = true
	}
	var out []SourceDiffEntry
	for k := range keys {
		e := SourceDiffEntry{Key: k, Current: current[k], CCUsage: ccusage[k]}
		e.Delta = e.CCUsage - e.Current
		if e.Delta != 0 {
			out = append(out, e)
		}
	}
	abs := func(v int64) int64 {
		if v < 0 {
			return -v
		}
		return v
	}
	sort.Slice(out, func(i, j int) bool {
		if ai, aj := abs(out[i].Delta), abs(out[j].Delta); ai != aj {
			return ai > aj
		}
		return out[i].Key < out[j].Key
	})
	return out
}
