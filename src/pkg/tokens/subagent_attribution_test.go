package tokens

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// writeSubagentTree writes a session body at <root>/<project>/<name> and, when
// subBody is non-empty, a subagent transcript at
// <root>/<project>/subagents/<subName>. Both layouts are the ones
// ScanClaudeSessionTree already scans.
func writeSubagentTree(t *testing.T, root, parentName, parentBody, subName, subBody string) {
	t.Helper()
	project := filepath.Join(root, "proj")
	if err := os.MkdirAll(filepath.Join(project, subagentsDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, parentName), []byte(parentBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if subBody == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(project, subagentsDirName, subName), []byte(subBody), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sessionByID(t *testing.T, agg *AggregateSummary, id string) *SessionSummary {
	t.Helper()
	for i := range agg.Sessions {
		if agg.Sessions[i].SessionID == id {
			return &agg.Sessions[i]
		}
	}
	t.Fatalf("session %q not found in %d sessions", id, len(agg.Sessions))
	return nil
}

// TestSubagentTranscriptIsAttributedToItsParent covers a subagent transcript
// scanned as its own session: the session keeps its own (unchanged) totals, is
// identified as a subagent, and appears as a token and cost row on the parent.
func TestSubagentTranscriptIsAttributedToItsParent(t *testing.T) {
	root := t.TempDir()
	parentBody := `{"type":"human","timestamp":"2026-08-01T10:00:00Z","message":{"text":"scan"}}
{"type":"assistant","timestamp":"2026-08-01T10:01:00Z","message":{"model":"claude-sonnet-5","usage":{"input_tokens":100,"output_tokens":50}}}
{"type":"assistant","timestamp":"2026-08-01T10:02:00Z","message":{"model":"claude-sonnet-5","usage":{"input_tokens":200,"output_tokens":25}}}
`
	subBody := `{"type":"user","timestamp":"2026-08-01T10:03:00Z","isSidechain":true,"agentId":"abc","sessionId":"parent","message":{"role":"user","content":"explore"}}
{"type":"assistant","timestamp":"2026-08-01T10:04:00Z","isSidechain":true,"agentId":"abc","sessionId":"parent","attributionAgent":"Explore","message":{"model":"claude-sonnet-5","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":20}}}
`
	writeSubagentTree(t, root, "parent.jsonl", parentBody, "agent-abc.jsonl", subBody)

	agg, err := ScanClaudeSessionsWithPathDetection(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	// Scanning is unchanged: two files, two sessions, tokens summed as before.
	if agg.SessionCount != 2 {
		t.Fatalf("SessionCount = %d, want 2", agg.SessionCount)
	}
	if want := int64(375 + 35); agg.TotalTokens != want {
		t.Fatalf("TotalTokens = %d, want %d (unchanged scan totals)", agg.TotalTokens, want)
	}

	sub := sessionByID(t, agg, "agent-abc")
	if sub.Subagent == nil {
		t.Fatal("subagent session has no Subagent identity")
	}
	if sub.Subagent.AgentID != "abc" || sub.Subagent.Label != "Explore" || sub.Subagent.ParentSessionID != "parent" {
		t.Fatalf("Subagent = %+v, want abc/Explore/parent", *sub.Subagent)
	}
	// The subagent's own summed fields are untouched.
	if sub.TotalTokens != 35 || sub.UsageTotal() != 35 {
		t.Fatalf("subagent totals changed: TotalTokens=%d UsageTotal=%d", sub.TotalTokens, sub.UsageTotal())
	}

	parent := sessionByID(t, agg, "parent")
	if parent.Subagent != nil {
		t.Fatalf("parent session misidentified as a subagent: %+v", *parent.Subagent)
	}
	// The parent's main total is unchanged by attribution.
	if parent.TotalTokens != 375 {
		t.Fatalf("parent TotalTokens = %d, want 375", parent.TotalTokens)
	}
	if parent.UsageTotal() != 375 {
		t.Fatalf("parent UsageTotal = %d, want 375", parent.UsageTotal())
	}
	if len(parent.Subagents) != 1 {
		t.Fatalf("parent Subagents = %d rows, want 1", len(parent.Subagents))
	}
	row := parent.Subagents[0]
	if row.AgentID != "abc" || row.Label != "Explore" || row.SessionID != "agent-abc" || row.ParentSessionID != "parent" {
		t.Fatalf("row identity = %+v", row)
	}
	if row.InputTokens != 10 || row.OutputTokens != 5 || row.CacheRead != 20 || row.TotalTokens != 35 {
		t.Fatalf("row tokens = %+v, want 10/5/20/35", row)
	}
	if row.EstimatedUSD <= 0 || !row.Priced {
		t.Fatalf("row cost = %v priced=%v, want a positive exact-table estimate", row.EstimatedUSD, row.Priced)
	}
}

// TestInlinedSidechainUsageKeepsMainTotal covers subagent records inlined in
// the parent transcript: today's parser already sums them into the parent, and
// the new rows must split them out without changing that total.
func TestInlinedSidechainUsageKeepsMainTotal(t *testing.T) {
	root := t.TempDir()
	body := `{"type":"assistant","timestamp":"2026-08-01T10:00:00Z","message":{"model":"claude-sonnet-5","usage":{"input_tokens":100,"output_tokens":50}}}
{"type":"assistant","timestamp":"2026-08-01T10:01:00Z","isSidechain":true,"agentId":"x1","attributionAgent":"general-purpose","message":{"model":"claude-sonnet-5","usage":{"input_tokens":30,"output_tokens":10}}}
{"type":"assistant","timestamp":"2026-08-01T10:02:00Z","isSidechain":true,"agentId":"x1","attributionAgent":"general-purpose","message":{"model":"claude-sonnet-5","usage":{"input_tokens":20,"output_tokens":5}}}
`
	writeSubagentTree(t, root, "main.jsonl", body, "", "")

	agg, err := ScanClaudeSessionsWithPathDetection(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	sum := sessionByID(t, agg, "main")
	if sum.TotalTokens != 215 || sum.UsageTotal() != 215 {
		t.Fatalf("main total changed: TotalTokens=%d UsageTotal=%d, want 215", sum.TotalTokens, sum.UsageTotal())
	}
	if sum.Subagent != nil {
		t.Fatalf("spawning transcript misidentified as a subagent: %+v", *sum.Subagent)
	}
	if len(sum.Subagents) != 1 {
		t.Fatalf("Subagents = %d rows, want 1", len(sum.Subagents))
	}
	row := sum.Subagents[0]
	if row.AgentID != "x1" || row.Label != "general-purpose" || row.TotalTokens != 65 || row.TotalTokens > sum.TotalTokens {
		t.Fatalf("row = %+v, want x1/general-purpose/65", row)
	}
	if row.Messages != 2 {
		t.Fatalf("row Messages = %d, want 2", row.Messages)
	}
}

// TestSessionWithoutSubagentsIsUnchanged pins the additive contract: a
// transcript with no subagent records serialises exactly as before, with no
// new keys and the same totals.
func TestSessionWithoutSubagentsIsUnchanged(t *testing.T) {
	root := t.TempDir()
	body := `{"type":"human","timestamp":"2026-08-01T10:00:00Z","message":{"text":"go"}}
{"type":"assistant","timestamp":"2026-08-01T10:01:00Z","message":{"model":"claude-sonnet-5","usage":{"input_tokens":100,"output_tokens":50}}}
`
	writeSubagentTree(t, root, "plain.jsonl", body, "", "")

	agg, err := ScanClaudeSessionsWithPathDetection(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	sum := sessionByID(t, agg, "plain")
	if sum.Subagent != nil || len(sum.Subagents) != 0 {
		t.Fatalf("unexpected attribution: Subagent=%v Subagents=%v", sum.Subagent, sum.Subagents)
	}
	if sum.TotalTokens != 150 || sum.UsageTotal() != 150 {
		t.Fatalf("totals changed: %d/%d", sum.TotalTokens, sum.UsageTotal())
	}
	out, err := json.Marshal(sum)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytes.Contains(out, []byte("subagent")) {
		t.Fatalf("subagent keys leaked into a session without subagents: %s", out)
	}
}

// TestUnknownSubagentFormatStaysUnattributed pins that a transcript carrying
// no reliable identity signal degrades to today's behavior instead of
// guessing: the tokens are still counted, nothing is attributed.
func TestUnknownSubagentFormatStaysUnattributed(t *testing.T) {
	root := t.TempDir()
	// An old-style subagent file: isSidechain is set but no agentId, no
	// sessionId and no attributionAgent, and the name is not agent-<id>.
	subBody := `{"type":"assistant","timestamp":"2026-08-01T10:00:00Z","isSidechain":true,"message":{"model":"haiku","usage":{"input_tokens":50,"output_tokens":20}}}`
	writeSubagentTree(t, root, "other.jsonl", "", "sub1.jsonl", subBody)

	agg, err := ScanClaudeSessionsWithPathDetection(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if agg.SessionCount != 1 || agg.TotalTokens != 70 {
		t.Fatalf("scan totals changed: sessions=%d tokens=%d", agg.SessionCount, agg.TotalTokens)
	}
	sum := sessionByID(t, agg, "sub1")
	if sum.Subagent != nil || len(sum.Subagents) != 0 {
		t.Fatalf("unknown format was attributed: Subagent=%v Subagents=%v", sum.Subagent, sum.Subagents)
	}
}

// TestSubagentWithoutParentKeepsIdentity covers a subagent transcript whose
// parent was not scanned (another tree, or aged out): it keeps its own
// identity but adds no parent row.
func TestSubagentWithoutParentKeepsIdentity(t *testing.T) {
	root := t.TempDir()
	subBody := `{"type":"assistant","timestamp":"2026-08-01T10:00:00Z","isSidechain":true,"agentId":"zz","sessionId":"absent-parent","attributionAgent":"claude","message":{"model":"haiku","usage":{"input_tokens":7,"output_tokens":3}}}`
	writeSubagentTree(t, root, "unrelated.jsonl", "", "agent-zz.jsonl", subBody)

	agg, err := ScanClaudeSessionsWithPathDetection(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	sum := sessionByID(t, agg, "agent-zz")
	if sum.Subagent == nil || sum.Subagent.ParentSessionID != "absent-parent" || sum.Subagent.Label != "claude" {
		t.Fatalf("Subagent = %+v", sum.Subagent)
	}
	if len(sum.Subagents) != 0 {
		t.Fatalf("absent parent got rows: %+v", sum.Subagents)
	}
}
