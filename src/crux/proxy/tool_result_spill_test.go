package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// toolResultRequest is an Anthropic request whose last user message carries
// one tool_result with content.
func toolResultRequest(t *testing.T, content string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"model":      "claude-opus-4-6",
		"max_tokens": 64,
		"messages": []any{
			map[string]any{"role": "user", "content": "run it"},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": map[string]any{"command": "make test"}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": content},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// translatedToolContent translates body for route and returns the content
// of the role:"tool" message.
func translatedToolContent(t *testing.T, body []byte, route *InferenceRoute) string {
	t.Helper()
	out, _, err := translateInferenceRequest(body, route, "scanner")
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	var req openaiRequest
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("unmarshal translated body: %v", err)
	}
	for _, m := range req.Messages {
		if m.Role == "tool" {
			return m.Content
		}
	}
	t.Fatalf("no tool message in %s", out)
	return ""
}

var spillPathRe = regexp.MustCompile(`saved at (\S+\.txt);`)

func captureToolResultLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := toolResultLogger
	toolResultLogger = func() *slog.Logger { return slog.New(slog.NewTextHandler(&buf, nil)) }
	t.Cleanup(func() { toolResultLogger = prev })
	return &buf
}

func TestToolResult_OversizedCompactsWithMarkerAndPath(t *testing.T) {
	workspace := t.TempDir()
	original := "HEAD-START\n" + strings.Repeat("line of test output <&>\n", 4000) + "TAIL-END"
	route := &InferenceRoute{Backend: "litellm", Model: "m", ToolResultMaxBytes: 4096, Workspace: workspace}

	got := translatedToolContent(t, toolResultRequest(t, original), route)

	if n := serializedLen(got); n > 4096 {
		t.Fatalf("compacted result serializes to %d bytes, want at most 4096", n)
	}
	if !strings.HasPrefix(got, "HEAD-START") || !strings.Contains(got, "TAIL-END") {
		t.Fatalf("compacted result lost its head or tail: %q", got)
	}
	if !regexp.MustCompile(`… \d+ bytes elided …`).MatchString(got) {
		t.Fatalf("compacted result has no elision marker: %q", got)
	}
	m := spillPathRe.FindStringSubmatch(got)
	if m == nil {
		t.Fatalf("compacted result names no spill file: %q", got)
	}
	if dir := filepath.Dir(m[1]); dir != filepath.Join(workspace, ".hive", "tool-results") {
		t.Fatalf("spill file %s is not under the workspace's .hive/tool-results", m[1])
	}

	// The spilled file holds exactly the original bytes, owner-only.
	data, err := os.ReadFile(m[1])
	if err != nil {
		t.Fatalf("read spill file: %v", err)
	}
	if !bytes.Equal(data, []byte(original)) {
		t.Fatalf("spill file has %d bytes, want the original %d bytes", len(data), len(original))
	}
	info, err := os.Stat(m[1])
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("spill file mode = %o, want 600", perm)
	}
}

func TestToolResult_SmallResultUnchanged(t *testing.T) {
	workspace := t.TempDir()
	original := "ok <3 & done"
	route := &InferenceRoute{Backend: "litellm", Model: "m", Workspace: workspace}

	if got := translatedToolContent(t, toolResultRequest(t, original), route); got != original {
		t.Fatalf("small tool result = %q, want it unchanged", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".hive")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("small tool result was spilled: stat .hive = %v", err)
	}
}

func TestToolResult_DefaultCapAndDisabled(t *testing.T) {
	original := strings.Repeat("x", DefaultToolResultMaxBytes+100)

	got := translatedToolContent(t, toolResultRequest(t, original), &InferenceRoute{Model: "m", Workspace: t.TempDir()})
	if n := serializedLen(got); n > DefaultToolResultMaxBytes {
		t.Fatalf("default cap: result serializes to %d bytes, want at most %d", n, DefaultToolResultMaxBytes)
	}

	got = translatedToolContent(t, toolResultRequest(t, original), &InferenceRoute{Model: "m", ToolResultMaxBytes: -1})
	if got != original {
		t.Fatalf("negative tool_result_max_bytes must forward the result verbatim")
	}
}

func TestToolResult_MissingWorkspaceTruncatesAndLogsOnce(t *testing.T) {
	logs := captureToolResultLog(t)
	workspace := filepath.Join(t.TempDir(), "gone")
	route := &InferenceRoute{Backend: "vllm", Model: "m", ToolResultMaxBytes: 2048, Workspace: workspace}
	original := strings.Repeat("y", 10000)

	for i := 0; i < 3; i++ {
		got := translatedToolContent(t, toolResultRequest(t, original), route)
		if n := serializedLen(got); n > 2048 {
			t.Fatalf("truncate-only result serializes to %d bytes, want at most 2048", n)
		}
		if !strings.Contains(got, "bytes elided") || !strings.Contains(got, "was not saved") {
			t.Fatalf("truncate-only result lacks the marker or the not-saved note: %q", got)
		}
		if spillPathRe.MatchString(got) {
			t.Fatalf("truncate-only result names a spill file: %q", got)
		}
	}
	if n := strings.Count(logs.String(), "inference tool result not spilled"); n != 1 {
		t.Fatalf("missing workspace logged %d times, want once:\n%s", n, logs)
	}
	if _, err := os.Stat(workspace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing workspace was created: %v", err)
	}
}

func TestToolResult_NoWorkspaceTruncatesOnly(t *testing.T) {
	captureToolResultLog(t)
	got := translatedToolContent(t, toolResultRequest(t, strings.Repeat("z", 5000)), &InferenceRoute{Model: "m", ToolResultMaxBytes: 1024})
	if serializedLen(got) > 1024 || !strings.Contains(got, "was not saved") {
		t.Fatalf("no-workspace result = %q, want a truncated result under 1024 bytes", got)
	}
}

func TestToolResultWorkspace_RefusesTraversal(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../etc", "a/../../b", "a/b", `a\b`} {
		if ws, err := ToolResultWorkspace("/data/agents", name); err == nil {
			t.Errorf("ToolResultWorkspace(%q) = %q, want a refusal", name, ws)
		}
	}
	for _, root := range []string{"data/agents", "/data/../etc", "/data/agents/"} {
		if ws, err := ToolResultWorkspace(root, "scanner"); err == nil {
			t.Errorf("ToolResultWorkspace(root %q) = %q, want a refusal", root, ws)
		}
	}
	if ws, err := ToolResultWorkspace("/data/agents", "scanner"); err != nil || ws != "/data/agents/scanner" {
		t.Fatalf("ToolResultWorkspace(scanner) = %q, %v; want /data/agents/scanner", ws, err)
	}

	// A route workspace that is not a clean absolute path is refused at
	// spill time too, and nothing is written.
	for _, ws := range []string{"relative/ws", t.TempDir() + "/../escape"} {
		if p, err := spillToolResult(ws, []byte("data")); err == nil {
			t.Errorf("spillToolResult(%q) = %q, want a refusal", ws, p)
		}
	}
}

func TestToolResultSpill_RefusesSymlinkOutOfWorkspace(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workspace, ".hive")); err != nil {
		t.Fatal(err)
	}
	if p, err := spillToolResult(workspace, []byte("secret")); err == nil {
		t.Fatalf("spill through a symlink out of the workspace succeeded: %s", p)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("spill wrote outside the workspace: %v", entries)
	}
}

func TestCompactToolResult_MultibyteStaysValidAndBounded(t *testing.T) {
	original := strings.Repeat("é漢🙂\"\\\n", 3000)
	got := compactToolResult(original, 2048, "/w/.hive/tool-results/x.txt")
	if n := serializedLen(got); n > 2048 {
		t.Fatalf("result serializes to %d bytes, want at most 2048", n)
	}
	if !strings.Contains(got, "bytes elided") || !strings.Contains(got, "/w/.hive/tool-results/x.txt") {
		t.Fatalf("result lacks the marker or the path: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("compaction split a rune")
	}
}
