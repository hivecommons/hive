package tokens

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

type fakeDiffSource struct {
	name string
	agg  *AggregateSummary
	err  error
}

func (f fakeDiffSource) Name() string                     { return f.name }
func (f fakeDiffSource) Scan() (*AggregateSummary, error) { return f.agg, f.err }

func diffTestAgg(rows ...SessionSummary) *AggregateSummary {
	agg := &AggregateSummary{ByAgent: map[string]int64{}, ByModel: map[string]int64{}, ByAgentDetail: map[string]*AgentModelBucket{}, ByModelDetail: map[string]*AgentModelBucket{}}
	MergeAggregates(agg, &AggregateSummary{Sessions: rows})
	return agg
}

func TestSourceDiffReportsDeltasWithoutChangingTotals(t *testing.T) {
	c := NewCollector(t.TempDir(), nil)
	current := diffTestAgg(
		SessionSummary{SessionID: "a", Agent: "scanner", Model: "m1", InputTokens: 10, OutputTokens: 5, TotalTokens: 15, Backend: BackendClaude},
		SessionSummary{SessionID: "b", Agent: "ci", Model: "m1", InputTokens: 1, TotalTokens: 1, Backend: BackendCopilot},
	)
	before := current.TotalTokens
	c.diff.settings = SourceDiffSettings{Mode: "hybrid", Version: "20.0.20", Backends: []string{"claude", "copilot"}}
	c.diff.sources = map[string]Source{
		"claude":  fakeDiffSource{name: "claude", agg: diffTestAgg(SessionSummary{SessionID: "a", Agent: "scanner", Model: "m1", InputTokens: 12, OutputTokens: 5, TotalTokens: 17, Backend: BackendClaude})},
		"copilot": fakeDiffSource{name: "copilot", err: errors.New("boom")},
	}
	c.runSourceDiff(currentByBackend(current))

	rep := c.Diagnostics().SourceDiff
	if rep == nil || !rep.ReportOnly || rep.Mode != "hybrid" || rep.CCUsageVersion != "20.0.20" || len(rep.CoveredBackends) != 2 {
		t.Fatalf("report header = %+v", rep)
	}
	if len(rep.Backends) != 2 || rep.Backends[0].Backend != "claude" {
		t.Fatalf("backends = %+v", rep.Backends)
	}
	cl := rep.Backends[0]
	if cl.Current.Total != 15 || cl.CCUsage.Total != 17 || cl.DeltaTotal != 2 {
		t.Errorf("claude totals = %+v", cl)
	}
	if len(cl.ByAgent) != 1 || cl.ByAgent[0].Key != "scanner" || cl.ByAgent[0].Delta != 2 {
		t.Errorf("by agent = %+v", cl.ByAgent)
	}
	co := rep.Backends[1]
	if co.Error != "boom" || co.Current.Total != 1 || co.CCUsage.Total != 0 {
		t.Errorf("copilot failure = %+v", co)
	}
	if current.TotalTokens != before {
		t.Errorf("current totals changed: %d -> %d", before, current.TotalTokens)
	}
}

// A private tree added after configuration is read as its owner; one that
// cannot be read invalidates the whole Claude comparison, even if ccusage
// could return sessions from the shared tree.
func TestSourceDiffPrivateClaudeTree(t *testing.T) {
	c := hotSwitchCollector(t)
	home := c.sourceDiffHome()
	private := filepath.Join(home, "agents", "scanner", ".claude", "projects")
	previous := claudeTreeOwnerSpec
	t.Cleanup(func() { claudeTreeOwnerSpec = previous })
	claudeTreeOwnerSpec = func(dir string) (string, bool, error) {
		if dir == private {
			return fakeOwnerSpec, true, nil
		}
		return "", false, nil
	}
	settings := hotSwitchOn
	settings.ParallelDiff = []string{sourceClaude, sourceCopilot}
	settings.Backends = settings.ParallelDiff
	if err := c.SetSourceDiff(settings); err != nil {
		t.Fatal(err)
	}
	claude := &fakeCCUsage{version: settings.Version, report: readCCUsageFixture(t, "claude-session-20.0.20.json")}
	copilot := &fakeCCUsage{version: settings.Version, report: readCCUsageFixture(t, "unified-session-20.0.20.json")}
	c.diff.sources[sourceClaude].(*ccusageSource).run = claude.run
	c.diff.sources[sourceCopilot].(*ccusageSource).run = copilot.run
	current := currentByBackend(diffTestAgg(
		SessionSummary{SessionID: "a", Agent: "scanner", Model: "m", TotalTokens: 100, Backend: BackendClaude},
		SessionSummary{SessionID: "b", Agent: "ci", Model: "m", TotalTokens: 3500, Backend: BackendCopilot},
	))
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	c.runSourceDiff(current)
	rows := c.Diagnostics().SourceDiff.Backends
	if last := claude.calls[len(claude.calls)-1]; rows[0].Error != "" || last[0] != suExecBinary || last[1] != fakeOwnerSpec {
		t.Fatalf("private Claude tree not read as its owner: %+v, calls %v", rows[0], claude.calls)
	}
	if rows[1].Error != "" || rows[1].CCUsage.Total != 3500 || !strings.Contains(rows[1].Note, "OTEL") {
		t.Fatalf("Copilot comparison: %+v", rows[1])
	}

	claude.calls = nil
	claudeTreeOwnerSpec = func(string) (string, bool, error) { return "", false, os.ErrPermission }
	c.runSourceDiff(current)
	if row := c.SourceDiff().Backends[0]; !strings.Contains(row.Error, os.ErrPermission.Error()) || len(claude.calls) != 0 {
		t.Fatalf("failed access check: %+v, calls %v", row, claude.calls)
	}

	// Recover without changing the settings or restarting the collector.
	claudeTreeOwnerSpec = func(string) (string, bool, error) { return "", false, nil }
	c.runSourceDiff(current)
	if row := c.SourceDiff().Backends[0]; row.Error != "" || row.CCUsage.Sessions == 0 {
		t.Fatalf("Claude comparison did not recover: %+v", row)
	}
}

func TestSourceDiffEmptyReportWithUsage(t *testing.T) {
	for _, backend := range []string{sourceClaude, sourceCopilot} {
		t.Run(backend, func(t *testing.T) {
			c := hotSwitchCollector(t)
			fake := &fakeCCUsage{version: hotSwitchOn.Version, report: []byte(`{"sessions":[]}`)}
			c.diff.sources = map[string]Source{backend: newTestCCUsageSource(t, backend, fake)}
			current := currentByBackend(diffTestAgg(
				SessionSummary{SessionID: "a", Agent: "scanner", Model: "m", TotalTokens: 42, Backend: backend},
			))
			c.runSourceDiff(current)
			row := c.SourceDiff().Backends[0]
			if !strings.Contains(row.Error, "no sessions") || row.Current.Total != 42 {
				t.Fatalf("empty report against recorded usage: %+v", row)
			}
			if backend == sourceCopilot && !strings.Contains(row.Error, "OTEL") {
				t.Fatalf("missing explanation of Copilot inputs: %s", row.Error)
			}
			data, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if len(fields) != 3 || fields["backend"] == nil || fields["current"] == nil || fields["error"] == nil {
				t.Fatalf("failed comparison JSON = %s", data)
			}

			c.runSourceDiff(nil)
			row = c.SourceDiff().Backends[0]
			data, err = json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			if row.Error != "" || !strings.Contains(string(data), `"delta_total":0`) {
				t.Fatalf("idle backend must report a measured zero: %s", data)
			}
		})
	}
}

func TestSetSourceDiffOffForModeCurrent(t *testing.T) {
	c := NewCollector(t.TempDir(), nil)
	if err := c.SetSourceDiff(SourceDiffSettings{Mode: "current", ParallelDiff: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	c.maybeRunSourceDiff(diffTestAgg())
	if c.SourceDiff() != nil || c.diff.running {
		t.Error("mode current must not run the parallel run")
	}
	if err := c.SetSourceDiff(SourceDiffSettings{Mode: "hybrid", Path: "relative", Version: "1", ParallelDiff: []string{"claude"}}); err == nil {
		t.Error("relative binary path must be refused")
	}
}

// TestSetSourceDiffPointsCCUsageAtScannerTrees proves the ccusage side of the
// diff reads the same session trees Hive's scanners read: the shared home plus
// every per-agent home (#17031), through the per-backend env ccusage
// understands, and never the hive server process's HOME.
func TestSetSourceDiffPointsCCUsageAtScannerTrees(t *testing.T) {
	home := t.TempDir()
	mustDir := func(parts ...string) string {
		dir := filepath.Join(append([]string{home}, parts...)...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	sharedClaude := mustDir(".claude", "projects")
	mustDir("agents", "guide", ".claude", "projects")
	mustDir("agents", "scanner", ".claude", "projects")
	mustDir(".copilot", "session-state")
	mustDir("agents", "scanner", ".copilot", "session-state")
	mustDir(".gemini")
	mustDir("agents", "scanner", ".gemini")
	mustDir(".codex-guide")
	mustDir(".codex-scanner")

	c := NewCollector(t.TempDir(), nil)
	c.SetClaudeSessionsDir(sharedClaude)
	c.SetCopilotSessionsDir(filepath.Join(home, ".copilot", "session-state"))
	c.SetGeminiSessionsDir(filepath.Join(home, ".gemini"))
	c.SetCodexHomesRoot(home)

	err := c.SetSourceDiff(SourceDiffSettings{
		Mode:         "hybrid",
		Path:         "/usr/local/bin/ccusage",
		Version:      "20.0.20",
		ParallelDiff: []string{"claude", "copilot", "gemini", "codex"},
	})
	if err != nil {
		t.Fatal(err)
	}
	envOf := func(backend string) []string {
		src, ok := c.diff.sources[backend].(*ccusageSource)
		if !ok {
			t.Fatalf("backend %q has no ccusage source: %T", backend, c.diff.sources[backend])
		}
		return src.env
	}
	has := func(env []string, kv string) bool {
		for _, e := range env {
			if e == kv {
				return true
			}
		}
		return false
	}
	for _, backend := range []string{"claude", "copilot", "gemini", "codex"} {
		if !has(envOf(backend), "HOME="+home) {
			t.Errorf("%s: env %v lacks HOME=%s", backend, envOf(backend), home)
		}
		if !has(envOf(backend), "NO_COLOR=1") {
			t.Errorf("%s: env %v lacks NO_COLOR=1", backend, envOf(backend))
		}
	}
	wantClaude := "CLAUDE_CONFIG_DIR=" + strings.Join([]string{
		sharedClaude,
		filepath.Join(home, "agents", "guide", ".claude", "projects"),
		filepath.Join(home, "agents", "scanner", ".claude", "projects"),
	}, ",")
	if !has(envOf("claude"), wantClaude) {
		t.Errorf("claude env = %v, want entry %q", envOf("claude"), wantClaude)
	}
	wantCodex := "CODEX_HOME=" + strings.Join([]string{
		filepath.Join(home, ".codex-guide"),
		filepath.Join(home, ".codex-scanner"),
	}, ",")
	if !has(envOf("codex"), wantCodex) {
		t.Errorf("codex env = %v, want entry %q", envOf("codex"), wantCodex)
	}
	wantGemini := "GEMINI_DATA_DIR=" + strings.Join([]string{
		filepath.Join(home, ".gemini", "tmp"),
		filepath.Join(home, "agents", "scanner", ".gemini", "tmp"),
	}, ",")
	if !has(envOf("gemini"), wantGemini) {
		t.Errorf("gemini env = %v, want entry %q", envOf("gemini"), wantGemini)
	}
	// copilot: no env can point ccusage at the session-state trees (it reads
	// Copilot's OTEL exports instead), so it runs against the shared HOME
	// only — the documented best-effort case.
	for _, e := range envOf("copilot") {
		if strings.Contains(e, "CLAUDE_CONFIG_DIR") || strings.Contains(e, "CODEX_HOME") || strings.Contains(e, "GEMINI_DATA_DIR") {
			t.Errorf("copilot env unexpectedly carries %q", e)
		}
	}
}

// TestSetSourceDiffRefusesUnalignableClaudeLayout proves a claude sessions dir
// ccusage cannot express (not a <home>/.claude/projects shape) is refused
// rather than silently diffed against disjoint trees.
func TestSetSourceDiffRefusesUnalignableClaudeLayout(t *testing.T) {
	c := NewCollector(t.TempDir(), nil)
	c.SetClaudeSessionsDir(filepath.Join(t.TempDir(), "sessions"))
	err := c.SetSourceDiff(SourceDiffSettings{
		Mode:         "hybrid",
		Path:         "/usr/local/bin/ccusage",
		Version:      "20.0.20",
		ParallelDiff: []string{"claude"},
	})
	if err == nil || !strings.Contains(err.Error(), "CLAUDE_CONFIG_DIR") {
		t.Fatalf("want a CLAUDE_CONFIG_DIR layout error, got %v", err)
	}
	c.maybeRunSourceDiff(diffTestAgg())
	if c.SourceDiff() != nil || c.diff.running {
		t.Error("an unalignable backend must leave the parallel run off")
	}
}

func TestDiffEntriesOrdersByAbsoluteDelta(t *testing.T) {
	got := diffEntries(map[string]int64{"a": 10, "b": 5, "same": 3}, map[string]int64{"a": 11, "b": 0, "c": 7, "same": 3})
	if len(got) != 3 || got[0].Key != "c" || got[1].Key != "b" || got[2].Key != "a" {
		t.Fatalf("entries = %+v", got)
	}
}

// TestSourceDiffRebuildsEnvAtEachRun proves the ccusage env is re-derived at
// every parallel run rather than frozen at SetSourceDiff: a per-agent home
// created after boot (crux provisions one at every agent launch) is in the
// CLAUDE_CONFIG_DIR the next ccusage run gets, so its usage is not reported as
// a current-only delta.
func TestSourceDiffRebuildsEnvAtEachRun(t *testing.T) {
	home := t.TempDir()
	shared := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	c := NewCollector(t.TempDir(), nil)
	c.SetClaudeSessionsDir(shared)
	if err := c.SetSourceDiff(SourceDiffSettings{
		Mode:           "hybrid",
		Path:           "/usr/local/bin/ccusage",
		Version:        "20.0.20",
		ParallelDiff:   []string{"claude"},
		Timeout:        4 * time.Minute,
		MaxOutputBytes: 32 << 20,
	}); err != nil {
		t.Fatal(err)
	}
	src, ok := c.diff.sources["claude"].(*ccusageSource)
	if !ok {
		t.Fatalf("claude source = %T", c.diff.sources["claude"])
	}
	var gotEnv []string
	src.run = func(_ context.Context, _ string, args, env []string, _ int) ([]byte, error) {
		if len(args) == 1 && args[0] == "--version" {
			return []byte("20.0.20\n"), nil
		}
		gotEnv = append([]string(nil), env...)
		return nil, errors.New("stop after capturing env")
	}
	if src.timeout != 4*time.Minute || src.limit != 32<<20 {
		t.Fatalf("configured limits not applied: %s / %d", src.timeout, src.limit)
	}

	late := filepath.Join(home, "agents", "late", ".claude", "projects")
	if err := os.MkdirAll(late, 0o755); err != nil {
		t.Fatal(err)
	}
	c.runSourceDiff(map[string]*AggregateSummary{})

	// One run per tree, each pointed at that tree alone; the last is the new one.
	want := "CLAUDE_CONFIG_DIR=" + late
	found := false
	for _, e := range gotEnv {
		if e == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("env at run = %v, want entry %q", gotEnv, want)
	}
	// The run also gets the interpreter search path (#26111): without it the
	// bundled launcher cannot start and every backend reports a source failure.
	wantPath := "PATH=/usr/local/bin:" + ccusageSystemPath
	foundPath := false
	for _, e := range gotEnv {
		if e == wantPath {
			foundPath = true
		}
	}
	if !foundPath {
		t.Fatalf("env at run = %v, want entry %q", gotEnv, wantPath)
	}
	if rep := c.SourceDiff(); rep == nil || c.diff.running {
		t.Fatalf("run must store a report and clear running, got %+v running=%v", rep, c.diff.running)
	}
}

// sourceDiffIdleTimeout bounds the wait for a background parallel run.
const sourceDiffIdleTimeout = 10 * time.Second

// waitSourceDiffIdle waits for a background parallel run to finish.
func waitSourceDiffIdle(t *testing.T, c *Collector) {
	t.Helper()
	testutil.Eventually(t, sourceDiffIdleTimeout, func() bool {
		c.diff.mu.Lock()
		defer c.diff.mu.Unlock()
		return !c.diff.running
	}, "the parallel run did not finish")
}

// hotSwitchCollector is a collector whose claude tree ccusage can follow.
func hotSwitchCollector(t *testing.T) *Collector {
	t.Helper()
	shared := filepath.Join(t.TempDir(), ".claude", "projects")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	c := NewCollector(t.TempDir(), nil)
	c.SetClaudeSessionsDir(shared)
	return c
}

var hotSwitchOn = SourceDiffSettings{
	Mode:         "hybrid",
	Path:         "/usr/local/bin/ccusage",
	Version:      "20.0.20",
	Backends:     []string{"claude"},
	ParallelDiff: []string{"claude"},
}

// TestSetSourceDiffAppliesWithoutRestart is the hot-apply contract the
// settings endpoint relies on (#26111): after the settings switch the run on,
// the next scan cycle starts a run without waiting out the interval; after
// they switch it off, the report is gone and no cycle runs it; switching it
// on again runs at once.
func TestSetSourceDiffAppliesWithoutRestart(t *testing.T) {
	c := hotSwitchCollector(t)
	agg := diffTestAgg(SessionSummary{SessionID: "a", Agent: "scanner", Model: "m1", InputTokens: 10, TotalTokens: 10, Backend: BackendClaude})

	c.maybeRunSourceDiff(agg)
	if c.SourceDiffEnabled() || c.SourceDiff() != nil {
		t.Fatal("the parallel run must start off")
	}

	scans := 0
	fake := func() {
		c.diff.mu.Lock()
		defer c.diff.mu.Unlock()
		c.diff.sources = map[string]Source{"claude": countingDiffSource{name: "claude", scans: &scans}}
	}

	if err := c.SetSourceDiff(hotSwitchOn); err != nil {
		t.Fatal(err)
	}
	if !c.SourceDiffEnabled() {
		t.Fatal("SetSourceDiff must switch the run on")
	}
	fake()
	c.maybeRunSourceDiff(agg)
	waitSourceDiffIdle(t, c)
	rep := c.SourceDiff()
	if rep == nil || rep.Mode != "hybrid" || len(rep.Backends) != 1 || scans != 1 {
		t.Fatalf("the cycle after switching on must run once: report=%+v scans=%d", rep, scans)
	}
	// Inside the interval the next cycle does not run again.
	c.maybeRunSourceDiff(agg)
	waitSourceDiffIdle(t, c)
	if scans != 1 {
		t.Fatalf("a cycle inside the interval ran again: scans=%d", scans)
	}

	if err := c.SetSourceDiff(SourceDiffSettings{Mode: "current"}); err != nil {
		t.Fatal(err)
	}
	if c.SourceDiffEnabled() || c.SourceDiff() != nil {
		t.Fatal("switching back to current must stop the run and drop its report")
	}
	c.maybeRunSourceDiff(agg)
	waitSourceDiffIdle(t, c)
	if scans != 1 || c.SourceDiff() != nil {
		t.Fatalf("a cycle after switching off ran the parallel run: scans=%d", scans)
	}

	// On again: the interval of the earlier run does not delay the first one.
	if err := c.SetSourceDiff(hotSwitchOn); err != nil {
		t.Fatal(err)
	}
	fake()
	c.maybeRunSourceDiff(agg)
	waitSourceDiffIdle(t, c)
	if scans != 2 || c.SourceDiff() == nil {
		t.Fatalf("switching on again must run on the next cycle: scans=%d", scans)
	}
}

// TestSetSourceDiffDropsReportOfRunInFlight: a run that started under settings
// that were then switched off must not publish its report afterwards.
func TestSetSourceDiffDropsReportOfRunInFlight(t *testing.T) {
	c := hotSwitchCollector(t)
	if err := c.SetSourceDiff(hotSwitchOn); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	c.diff.mu.Lock()
	c.diff.sources = map[string]Source{"claude": blockingDiffSource{name: "claude", started: started, release: release}}
	c.diff.mu.Unlock()

	c.maybeRunSourceDiff(diffTestAgg())
	<-started
	if err := c.SetSourceDiff(SourceDiffSettings{Mode: "current"}); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitSourceDiffIdle(t, c)
	if c.SourceDiff() != nil {
		t.Fatal("a run switched off while in flight published its report")
	}
}

// A refused change leaves the run exactly as it was.
func TestSetSourceDiffRefusedChangeKeepsCurrentRun(t *testing.T) {
	c := hotSwitchCollector(t)
	if err := c.SetSourceDiff(hotSwitchOn); err != nil {
		t.Fatal(err)
	}
	bad := hotSwitchOn
	bad.Path = "relative/ccusage"
	if err := c.SetSourceDiff(bad); err == nil {
		t.Fatal("a relative binary path must be refused")
	}
	c.diff.mu.Lock()
	path := c.diff.settings.Path
	c.diff.mu.Unlock()
	if !c.SourceDiffEnabled() || path != hotSwitchOn.Path {
		t.Fatalf("a refused change altered the run: enabled=%v path=%q", c.SourceDiffEnabled(), path)
	}
}

type countingDiffSource struct {
	name  string
	scans *int
}

func (f countingDiffSource) Name() string { return f.name }
func (f countingDiffSource) Scan() (*AggregateSummary, error) {
	*f.scans++
	return diffTestAgg(), nil
}

type blockingDiffSource struct {
	name    string
	started chan struct{}
	release chan struct{}
}

func (f blockingDiffSource) Name() string { return f.name }
func (f blockingDiffSource) Scan() (*AggregateSummary, error) {
	close(f.started)
	<-f.release
	return diffTestAgg(), nil
}
