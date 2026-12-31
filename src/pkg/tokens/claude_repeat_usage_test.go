package tokens

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// claudeRecord is one assistant transcript record. An empty id leaves the
// message id out, as in transcripts that carry none.
func claudeRecord(id, requestID, second string, in, out, read, create int64) string {
	idField := ""
	if id != "" {
		idField = fmt.Sprintf(`"id":%q,`, id)
	}
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-29T10:00:%sZ","requestId":%q,"cwd":"/data/agents/scanner-2","message":{%s"model":"claude-sonnet-5-5","usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`,
		second, requestID, idField, in, out, read, create)
}

func parseClaudeRecords(t *testing.T, records ...string) *SessionSummary {
	t.Helper()
	s, err := parseClaudeSessionReader(strings.NewReader(strings.Join(records, "\n")+"\n"), "/p/-data-agents-scanner-2/s1.jsonl", nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Claude Code repeats a message's usage on each of its records; the message
// counts once, in the totals, the timeline and the message count (#26111).
func TestClaudeRepeatedRecordsCountOnce(t *testing.T) {
	s := parseClaudeRecords(t,
		claudeRecord("msg_1", "req_1", "01", 10, 20, 300, 40),
		claudeRecord("msg_1", "req_1", "02", 10, 20, 300, 40),
		claudeRecord("msg_1", "req_1", "03", 10, 20, 300, 40),
		claudeRecord("msg_2", "req_2", "04", 1, 2, 3, 4),
	)
	if s.InputTokens != 11 || s.OutputTokens != 22 || s.CacheRead != 303 || s.CacheCreate != 44 || s.TotalTokens != 380 {
		t.Errorf("totals = %+v", s)
	}
	if s.Messages != 2 {
		t.Errorf("Messages = %d, want 2", s.Messages)
	}
	var timeline int64
	for _, ev := range s.Usage {
		timeline += ev.Total()
	}
	if len(s.Usage) != 2 || timeline != s.TotalTokens {
		t.Errorf("timeline = %d events, %d tokens; want 2 events, %d tokens", len(s.Usage), timeline, s.TotalTokens)
	}
	if want := parseTimestampToUnixMilli("2026-12-29T10:00:04Z"); s.LastActive != want {
		t.Errorf("LastActive = %d, want %d", s.LastActive, want)
	}
}

// A later record that reports more adds only the difference, and one that
// reports less takes nothing away.
func TestClaudeRepeatedRecordKeepsLargestUsage(t *testing.T) {
	s := parseClaudeRecords(t,
		claudeRecord("msg_1", "req_1", "01", 10, 1, 0, 0),
		claudeRecord("msg_1", "req_1", "02", 10, 25, 0, 0),
		claudeRecord("msg_1", "req_1", "03", 10, 5, 0, 0),
	)
	if s.InputTokens != 10 || s.OutputTokens != 25 || s.TotalTokens != 35 || s.Messages != 1 {
		t.Errorf("summary = %+v", s)
	}
}

// Equal usage is no reason to merge two messages: only the ids are.
func TestClaudeDistinctMessagesAllCount(t *testing.T) {
	for name, records := range map[string][]string{
		"different message ids": {claudeRecord("msg_1", "", "01", 10, 5, 0, 0), claudeRecord("msg_2", "", "02", 10, 5, 0, 0)},
		"different requests":    {claudeRecord("msg_1", "req_1", "01", 10, 5, 0, 0), claudeRecord("msg_1", "req_2", "02", 10, 5, 0, 0)},
		"no message id":         {claudeRecord("", "", "01", 10, 5, 0, 0), claudeRecord("", "", "02", 10, 5, 0, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			if s := parseClaudeRecords(t, records...); s.TotalTokens != 30 || s.Messages != 2 {
				t.Errorf("TotalTokens = %d, Messages = %d; want 30 and 2", s.TotalTokens, s.Messages)
			}
		})
	}
}

// A subagent's inlined records are repeated the same way.
func TestClaudeRepeatedSidechainRecordsCountOnce(t *testing.T) {
	side := strings.Replace(claudeRecord("msg_9", "req_9", "02", 7, 3, 0, 0), `{"type"`, `{"isSidechain":true,"agentId":"a1","type"`, 1)
	s := parseClaudeRecords(t, claudeRecord("msg_1", "req_1", "01", 10, 5, 0, 0), side, side)
	if s.TotalTokens != 25 || len(s.Subagents) != 1 || s.Subagents[0].TotalTokens != 10 || s.Subagents[0].Messages != 1 {
		t.Errorf("total = %d, subagents = %+v", s.TotalTokens, s.Subagents)
	}
}

func TestAgentFromProjectDirKnownNames(t *testing.T) {
	known := []string{"scanner", "scanner-2", "ci-maintainer", "docs_writer"}
	for dir, want := range map[string]string{
		"-data-agents-scanner":          "scanner",
		"-data-agents-scanner-2":        "scanner-2",
		"-data-agents-scanner-2-hive":   "scanner-2",
		"-data-agents-scanner-20":       "scanner", // scanner-20 is not known; it is not scanner-2
		"-data-agents-ci-maintainer":    "ci-maintainer",
		"-data-agents-docs-writer-work": "docs_writer",
		"-data-agents-quality-work":     "quality",
		"-home-dev-scanner-2":           "",
	} {
		if got := agentFromProjectDir(filepath.Join("/t", dir, "s.jsonl"), known...); got != want {
			t.Errorf("%s = %q, want %q", dir, got, want)
		}
	}
}

// A transcript without a recorded cwd in a numbered agent's own tree belongs
// to that agent, not to the first part of its name.
func TestTreeAgentDetectorKeepsNumberedAgent(t *testing.T) {
	if got := treeAgentDetector("/t/-data-agents-scanner-2/s.jsonl", "scanner-2")(""); got != "scanner-2" {
		t.Errorf("agent = %q, want scanner-2", got)
	}
}

// The parallel run keeps numbered and dashed agents apart (#26111).
func TestOwnerRunKeepsAgentsApart(t *testing.T) {
	h := newOwnerRunHarness(t, "ci-maintainer", "scanner", "scanner-2")
	paths := map[string]string{
		h.shared:                "-data-agents-scanner-2",
		h.tree("ci-maintainer"): "-data-agents-ci-maintainer",
		h.tree("scanner"):       "-data-agents-scanner-work",
		h.tree("scanner-2"):     "-tmp-elsewhere", // names no agent: the tree's owner
	}
	h.answer = func(_ context.Context, tree string) ([]byte, error) {
		return []byte(strings.Replace(string(oneSessionReport(tree)), "-data-agents-scanner", paths[tree], 1)), nil
	}
	row, _ := h.diff(t)
	got := map[string]int64{}
	for _, e := range row.ByAgent {
		got[e.Key] = e.CCUsage
	}
	if want := map[string]int64{"ci-maintainer": 15, "scanner": 15, "scanner-2": 30}; !reflect.DeepEqual(got, want) {
		t.Errorf("by agent = %v, want %v (row %+v)", got, want, row)
	}
}
