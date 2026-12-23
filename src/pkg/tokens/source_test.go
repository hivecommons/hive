package tokens

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Stage 1 of the ccusage sourcing workstream (#26111): the Source seam wraps
// every scanner the collector reads without changing any total. Each test
// below scans a fixture through the seam and asserts the adapter wires the
// scanner's inputs — tree ownership, scan options, metering cutoffs, session
// namespacing — exactly as the collector did before the seam.

func TestSource_Names(t *testing.T) {
	sources := []Source{
		sessionsSource{dir: "x", detector: nil},
		clineUsageSource{dir: "x", detector: nil},
		codexSource{homesRoot: "x"},
		claudeTreeSource{tree: SessionTree{Dir: "x"}},
		copilotTreeSource{tree: SessionTree{Dir: "x"}},
		bobTreeSource{tree: SessionTree{Dir: "x"}},
		geminiTreeSource{tree: SessionTree{Dir: "x"}},
		sandboxSource{path: "x"},
	}
	want := []string{
		sourceSessions, sourceCline, sourceCodex, sourceClaude,
		sourceCopilot, sourceBob, sourceGemini, sourceSandbox,
	}
	for i, src := range sources {
		if got := src.Name(); got != want[i] {
			t.Errorf("source %d Name() = %q, want %q", i, got, want[i])
		}
	}
	if got := (wireLedgerSource{}).Name(); got != sourceWire {
		t.Errorf("wireLedgerSource.Name() = %q, want %q", got, sourceWire)
	}
}

func TestSessionsSource_ScanDelegatesToCollectFromDir(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "session-a.jsonl", strings.Join([]string{
		`{"role":"user","message":"scanner triage all open bugs"}`,
		`{"model":"gpt-4","input_tokens":100,"output_tokens":50}`,
	}, "\n")+"\n")

	src := sessionsSource{dir: dir, detector: DefaultAgentDetector}
	agg, err := src.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if agg.SessionCount != 1 || agg.TotalTokens != 150 {
		t.Errorf("agg = %d sessions, %d tokens; want 1, 150", agg.SessionCount, agg.TotalTokens)
	}
	if agg.ByAgent["scanner"] != 150 {
		t.Errorf("ByAgent[scanner] = %d, want 150", agg.ByAgent["scanner"])
	}
}

func TestClineUsageSource_ScanNamespacesSessionIDs(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "turn-1.jsonl", strings.Join([]string{
		`{"role":"user","message":"scanner triage all open bugs"}`,
		`{"model":"gpt-4","input_tokens":40,"output_tokens":10}`,
	}, "\n")+"\n")

	src := clineUsageSource{dir: dir, detector: DefaultAgentDetector}
	agg, err := src.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if agg.SessionCount != 1 || agg.TotalTokens != 50 {
		t.Fatalf("agg = %d sessions, %d tokens; want 1, 50", agg.SessionCount, agg.TotalTokens)
	}
	if id := agg.Sessions[0].SessionID; !strings.HasPrefix(id, "cline-") || !strings.HasSuffix(id, "-turn-1") {
		t.Errorf("SessionID = %q, want cline-<path hash>-turn-1", id)
	}
}

func TestClaudeTreeSource_ScanDelegatesWithTreeOwner(t *testing.T) {
	dir := t.TempDir()
	// Claude Code stores transcripts under a project-hash subdirectory.
	project := filepath.Join(dir, "-home-x-projects")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, project, "session-abc.jsonl", strings.Join([]string{
		`{"type":"human","timestamp":"2025-01-01T00:00:00Z","message":{"text":"scanner triage all open bugs"}}`,
		`{"type":"assistant","timestamp":"2025-01-01T00:01:00Z","message":{"model":"claude-sonnet-4-20250514","usage":{"input_tokens":200,"output_tokens":100}}}`,
	}, "\n")+"\n")

	src := claudeTreeSource{tree: SessionTree{Dir: dir, Agent: "quality"}}
	agg, err := src.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if agg.SessionCount != 1 || agg.TotalTokens != 300 {
		t.Fatalf("agg = %d sessions, %d tokens; want 1, 300", agg.SessionCount, agg.TotalTokens)
	}
	if agg.ByAgent["quality"] != 300 {
		t.Errorf("ByAgent[quality] = %d, want 300 (tree owner must reach the scanner)", agg.ByAgent["quality"])
	}
}

func TestCopilotTreeSource_ScanDelegatesWithOptions(t *testing.T) {
	dir := t.TempDir()
	sessionDir := filepath.Join(dir, "sess-1")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	events := `{"type":"session.start","data":{"sessionId":"sess-1","selectedModel":"gpt-4","context":{"cwd":"/data/agents/ci"}}}
{"type":"session.shutdown","data":{"currentModel":"gpt-4","modelMetrics":{"gpt-4":{"usage":{"inputTokens":100,"outputTokens":40}}}}}
`
	if err := os.WriteFile(filepath.Join(sessionDir, "events.jsonl"), []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}

	// A live-capture predicate that captured nothing keeps the shutdown totals.
	src := copilotTreeSource{
		tree: SessionTree{Dir: dir, Agent: "ci"},
		opts: CopilotScanOptions{LiveCaptured: func(agent, model string) bool { return false }},
	}
	agg, err := src.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if agg.SessionCount != 1 || agg.TotalTokens != 140 {
		t.Fatalf("agg = %d sessions, %d tokens; want 1, 140", agg.SessionCount, agg.TotalTokens)
	}
}

func TestBobTreeSource_ScanDelegatesWithTreeOwner(t *testing.T) {
	bobDir := t.TempDir()
	chatDir := filepath.Join(bobDir, "tmp", "test-uuid", "chats")
	if err := os.MkdirAll(chatDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessJSON := `{"sessionId":"s1","messages":[{"type":"user","content":"hi"},{"type":"bob-shell","content":"hello","model":"premium","tokens":{"input":50,"output":30,"cached":40,"thoughts":0}}]}`
	if err := os.WriteFile(filepath.Join(chatDir, "s.json"), []byte(sessJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	src := bobTreeSource{tree: SessionTree{Dir: bobDir, Agent: "bob"}, logger: testLogger()}
	agg, err := src.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if agg.SessionCount != 1 || agg.TotalTokens != 80 {
		t.Fatalf("agg = %d sessions, %d tokens; want 1, 80", agg.SessionCount, agg.TotalTokens)
	}
	if agg.ByAgent["bob"] != 80 {
		t.Errorf("ByAgent[bob] = %d, want 80", agg.ByAgent["bob"])
	}
}

func TestGeminiTreeSource_ScanDelegates(t *testing.T) {
	home := t.TempDir()
	writeGeminiFixture(t, filepath.Join(home, "tmp", "repo", "chats"), "session-a.jsonl")

	src := geminiTreeSource{tree: SessionTree{Dir: home}, logger: testLogger(), cache: newGeminiScanCache()}
	agg, err := src.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	// The fixture's two models total 26900 + 12150 tokens (gemini_scanner_test.go).
	if agg.SessionCount != 2 || agg.TotalTokens != 39050 {
		t.Fatalf("agg = %d sessions, %d tokens; want 2 (one per model), 39050", agg.SessionCount, agg.TotalTokens)
	}
}

func TestCodexSource_ScanHonorsMeteringSince(t *testing.T) {
	homesRoot := t.TempDir()
	writeCodexRolloutFile(t, homesRoot, "scanner", "2026/11/20", "rollout-1.jsonl",
		codexTurnContextLine("2026-11-20T10:00:00Z", "gpt-5"),
		codexTokenCountLine("2026-11-20T10:01:00Z", &codexTokenUsage{Input: 100, Output: 50, Total: 150}, nil),
	)

	// sinceMs after the rollout's usage drops it; before keeps it.
	after := int64(1796000000000) // 2026-11-30, after the fixture's usage
	agg, err := codexSource{homesRoot: homesRoot, sinceMs: after}.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if agg.SessionCount != 0 || agg.TotalTokens != 0 {
		t.Errorf("usage before sinceMs counted: %d sessions, %d tokens", agg.SessionCount, agg.TotalTokens)
	}

	before := int64(1760000000000) // 2025-10-09, before the fixture
	agg, err = codexSource{homesRoot: homesRoot, sinceMs: before}.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if agg.TotalTokens != 150 {
		t.Errorf("TotalTokens = %d, want 150", agg.TotalTokens)
	}
}

func TestSandboxSource_ScanDelegates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs.jsonl")
	if err := os.WriteFile(path, []byte(sandboxRunsFixture), 0o644); err != nil {
		t.Fatal(err)
	}

	agg, err := sandboxSource{path: path}.Scan()
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if agg.SessionCount != 2 || agg.TotalTokens != 436 {
		t.Fatalf("agg = %d sessions, %d tokens; want 2, 436", agg.SessionCount, agg.TotalTokens)
	}
}

func TestWireLedgerSource_MergeIntoFoldsRows(t *testing.T) {
	agg := &AggregateSummary{
		ByAgent:       make(map[string]int64),
		ByModel:       make(map[string]int64),
		ByAgentDetail: make(map[string]*AgentModelBucket),
		ByModelDetail: make(map[string]*AgentModelBucket),
	}
	src := wireLedgerSource{
		rows: []wireLedgerRow{
			{Agent: "scanner", Backend: "copilot", Model: "gpt-4o", InputTokens: 100, OutputTokens: 50},
			{Agent: "scanner", Backend: "copilot", Model: "gpt-4o", InputTokens: 10, OutputTokens: 5},
		},
		logger: testLogger(),
	}
	src.MergeInto(agg)
	if agg.SessionCount != 1 || agg.TotalTokens != 165 {
		t.Fatalf("agg = %d sessions, %d tokens; want 1, 165", agg.SessionCount, agg.TotalTokens)
	}
	if len(agg.Sessions) != 1 || agg.Sessions[0].SessionID != "wire:scanner:copilot:gpt-4o" {
		t.Fatalf("sessions = %+v, want one wire:scanner:copilot:gpt-4o session", agg.Sessions)
	}
	if agg.Sessions[0].MeasureSource != string(MeasureSourceWire) {
		t.Errorf("MeasureSource = %q, want %q", agg.Sessions[0].MeasureSource, MeasureSourceWire)
	}
}

func TestMergeSourceUsage(t *testing.T) {
	agg := &AggregateSummary{
		ByAgent:       make(map[string]int64),
		ByModel:       make(map[string]int64),
		ByAgentDetail: make(map[string]*AgentModelBucket),
		ByModelDetail: make(map[string]*AgentModelBucket),
	}

	mergeSourceUsage(agg, nil)                                // nil adds nothing
	mergeSourceUsage(agg, &AggregateSummary{SessionCount: 0}) // zero-session adds nothing
	if agg.SessionCount != 0 || agg.TotalTokens != 0 {
		t.Fatalf("empty merges changed agg: %+v", agg)
	}

	// MergeAggregates folds per-session entries, so the source summary must
	// carry the session itself, not just pre-computed totals.
	sess := SessionSummary{SessionID: "s1", Agent: "scanner", Model: "gpt-4", TotalTokens: 90}
	src := &AggregateSummary{
		SessionCount: 1,
		TotalTokens:  90,
		Sessions:     []SessionSummary{sess},
		ByAgent:      map[string]int64{"scanner": 90},
		ByModel:      map[string]int64{"gpt-4": 90},
	}
	mergeSourceUsage(agg, src)
	if agg.SessionCount != 1 || agg.TotalTokens != 90 || agg.ByAgent["scanner"] != 90 {
		t.Fatalf("merge = %d sessions, %d tokens, ByAgent=%v; want 1, 90, scanner:90", agg.SessionCount, agg.TotalTokens, agg.ByAgent)
	}
}
