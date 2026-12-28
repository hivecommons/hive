package tokens

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

	want := "CLAUDE_CONFIG_DIR=" + shared + "," + late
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
