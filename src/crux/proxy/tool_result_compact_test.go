package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// anthropicBodyWithToolResult builds a one-turn Anthropic request whose single
// user message carries one tool_result block with the given content.
func anthropicBodyWithToolResult(t *testing.T, content string) []byte {
	t.Helper()
	body := map[string]any{
		"model":      "claude-opus-4-6",
		"max_tokens": 1024,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "tool_result", "tool_use_id": "toolu_1", "content": content},
				},
			},
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return raw
}

// translatedToolContent returns the role:"tool" message content of a
// translated OpenAI request. It fails when there is not exactly one.
func translatedToolContent(t *testing.T, req openaiRequest) string {
	t.Helper()
	var found []string
	for _, m := range req.Messages {
		if m.Role == "tool" {
			found = append(found, m.Content)
		}
	}
	if len(found) != 1 {
		t.Fatalf("tool messages = %d, want 1", len(found))
	}
	return found[0]
}

// newTestCompactor builds a compactor the way a request handler does, rooted at
// root/<agent>.
func newTestCompactor(t *testing.T, p *GitHubProxy, route *InferenceRoute, agent string) *toolResultCompactor {
	t.Helper()
	c := p.newToolResultCompactor(route, agent)
	if c == nil {
		t.Fatal("compactor is nil")
	}
	return c
}

// TestToolResultCompactionOversized asserts an oversized tool_result is cut to
// the cap with a visible elision marker and the spill path, keeping head and
// tail.
func TestToolResultCompactionOversized(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "scanner")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	p := &GitHubProxy{logger: discardLogger(), toolResultWorkspaceRoot: root}
	route := &InferenceRoute{Model: "qwen", ToolResultMaxBytes: 4096}
	c := newTestCompactor(t, p, route, "scanner")

	original := strings.Repeat("HEAD-LINE-0123456789\n", 2000) + "TAIL-ERROR-LINE"
	if len(original) <= route.ToolResultMaxBytes {
		t.Fatalf("test input too small: %d bytes", len(original))
	}

	out, _, err := translateInferenceRequestCompacting(anthropicBodyWithToolResult(t, original), route, "scanner", c)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	var req openaiRequest
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("unmarshal outbound: %v", err)
	}
	content := translatedToolContent(t, req)

	if !strings.Contains(content, "bytes elided") {
		t.Fatalf("compacted content has no elision marker: %q", truncateForLog(content))
	}
	if !strings.Contains(content, toolResultSpillDirRel) {
		t.Errorf("compacted content has no spill path: %q", truncateForLog(content))
	}
	if got := serializedLen(content); got > route.ToolResultMaxBytes {
		t.Errorf("serialized compacted content = %d bytes, want <= %d", got, route.ToolResultMaxBytes)
	}
	if !strings.HasPrefix(content, "HEAD-LINE-0123456789") {
		t.Error("compacted content lost the head of the tool result")
	}
	if !strings.HasSuffix(content, "]") || !strings.Contains(content, "TAIL-ERROR-LINE") {
		t.Errorf("compacted content lost the tail of the tool result: %q", truncateForLog(content))
	}
}

// TestToolResultCompactionSmallUnchanged asserts a tool result under the cap is
// forwarded byte-for-byte.
func TestToolResultCompactionSmallUnchanged(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scanner"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := &GitHubProxy{logger: discardLogger(), toolResultWorkspaceRoot: root}
	route := &InferenceRoute{Model: "qwen", ToolResultMaxBytes: 4096}
	c := newTestCompactor(t, p, route, "scanner")

	original := "72°F and sunny\nwith a trailing newline\n"
	out, _, err := translateInferenceRequestCompacting(anthropicBodyWithToolResult(t, original), route, "scanner", c)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	var req openaiRequest
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("unmarshal outbound: %v", err)
	}
	if got := translatedToolContent(t, req); got != original {
		t.Errorf("small tool result changed:\n got %q\nwant %q", got, original)
	}
	if entries, err := os.ReadDir(filepath.Join(root, "scanner", toolResultSpillDirRel)); err == nil && len(entries) > 0 {
		t.Errorf("small tool result was spilled: %d file(s)", len(entries))
	}
}

// TestToolResultSpillMatchesOriginal asserts the spilled file holds the exact
// original bytes, at mode 0600, under the content-addressed name.
func TestToolResultSpillMatchesOriginal(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "scanner")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	p := &GitHubProxy{logger: discardLogger(), toolResultWorkspaceRoot: root}
	route := &InferenceRoute{Model: "qwen", ToolResultMaxBytes: 2048}
	c := newTestCompactor(t, p, route, "scanner")

	original := strings.Repeat("the quick brown fox jumps over the lazy dog\n", 500)
	if _, _, err := translateInferenceRequestCompacting(anthropicBodyWithToolResult(t, original), route, "scanner", c); err != nil {
		t.Fatalf("translate: %v", err)
	}

	sum := sha256.Sum256([]byte(original))
	path, ok := toolResultSpillPath(ws, hex.EncodeToString(sum[:]))
	if !ok {
		t.Fatal("spill path refused")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read spill: %v", err)
	}
	if !bytes.Equal(got, []byte(original)) {
		t.Errorf("spilled bytes differ from the original (%d vs %d bytes)", len(got), len(original))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat spill: %v", err)
	}
	if perm := info.Mode().Perm(); perm != toolResultSpillFileMode {
		t.Errorf("spill mode = %#o, want %#o", perm, toolResultSpillFileMode)
	}
	if dirInfo, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Errorf("stat spill dir: %v", err)
	} else if perm := dirInfo.Mode().Perm(); perm != toolResultSpillDirMode {
		t.Errorf("spill dir mode = %#o, want %#o", perm, toolResultSpillDirMode)
	}
}

// TestToolResultSpillRefusesEscapingSymlinks asserts a symlink planted in the
// agent-controlled workspace — either .hive/tool-results itself or the
// content-addressed spill file, whose name the agent can predict from its
// own request body — cannot redirect the spill outside the workspace: the
// outside target stays untouched (content and mode) and compaction still
// returns a truncated body with no spill path (#23748).
func TestToolResultSpillRefusesEscapingSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs privilege on Windows")
	}
	original := strings.Repeat("log line the agent wants written outside\n", 500)
	sum := sha256.Sum256([]byte(original))
	spillName := hex.EncodeToString(sum[:]) + ".txt"
	const sentinel = "outside the workspace\n"

	setup := func(t *testing.T) (c *toolResultCompactor, ws, outside string) {
		t.Helper()
		root := t.TempDir()
		ws = filepath.Join(root, "scanner")
		if err := os.MkdirAll(ws, 0o755); err != nil {
			t.Fatal(err)
		}
		outside = t.TempDir()
		p := &GitHubProxy{logger: discardLogger(), toolResultWorkspaceRoot: root}
		route := &InferenceRoute{Model: "qwen", ToolResultMaxBytes: 2048}
		return newTestCompactor(t, p, route, "scanner"), ws, outside
	}
	assertUntouched := func(t *testing.T, victim string) {
		t.Helper()
		got, err := os.ReadFile(victim)
		if err != nil {
			t.Fatalf("read outside victim: %v", err)
		}
		if string(got) != sentinel {
			t.Errorf("outside file rewritten: got %q, want sentinel %q", got, sentinel)
		}
		info, err := os.Stat(victim)
		if err != nil {
			t.Fatalf("stat outside victim: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o644 {
			t.Errorf("outside file mode = %#o, want untouched 0644", perm)
		}
	}
	assertTruncatedOnly := func(t *testing.T, c *toolResultCompactor) {
		t.Helper()
		out := c.compact(original)
		if !strings.Contains(out, "bytes elided") {
			t.Fatal("no elision marker in compacted output")
		}
		if strings.Contains(out, "[Full tool result saved to") {
			t.Fatalf("compacted content names a spill path outside the workspace: %q", out)
		}
		if got := serializedLen(out); got > 2048 {
			t.Errorf("serialized content = %d, want <= 2048", got)
		}
	}

	t.Run("spill dir is a symlink out of the workspace", func(t *testing.T) {
		c, ws, outside := setup(t)
		victim := filepath.Join(outside, "victim.txt")
		if err := os.WriteFile(victim, []byte(sentinel), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(ws, ".hive"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(ws, ".hive", "tool-results")); err != nil {
			t.Fatal(err)
		}

		assertTruncatedOnly(t, c)

		assertUntouched(t, victim)
		if _, err := os.Stat(filepath.Join(outside, spillName)); !os.IsNotExist(err) {
			t.Errorf("spill file created outside the workspace (stat err = %v)", err)
		}
	})

	t.Run("spill file is a symlink out of the workspace", func(t *testing.T) {
		c, ws, outside := setup(t)
		victim := filepath.Join(outside, "victim.txt")
		if err := os.WriteFile(victim, []byte(sentinel), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(ws, toolResultSpillDirRel)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(dir, spillName)); err != nil {
			t.Fatal(err)
		}

		assertTruncatedOnly(t, c)

		assertUntouched(t, victim)
	})
}

// TestToolResultSpillPathRefusesTraversal asserts workspace resolution refuses
// parent-directory segments, relative roots and multi-element agent names.
func TestToolResultSpillPathRefusesTraversal(t *testing.T) {
	cases := []struct {
		name      string
		workspace string
		agent     string
	}{
		{"dot-dot in workspace", "/data/agents/x/../etc", "scanner"},
		{"relative workspace", "data/agents/x", "scanner"},
		{"dot-dot agent", "/data/agents", ".."},
		{"nested agent name", "/data/agents", "x/../../etc"},
		{"empty agent", "/data/agents", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := agentWorkspacePath(tc.workspace, tc.agent); ok {
				t.Fatalf("agentWorkspacePath(%q, %q) accepted a traversal", tc.workspace, tc.agent)
			}
		})
	}
	if _, ok := toolResultSpillPath("/data/agents/x/../y", "deadbeef"); ok {
		t.Fatal("toolResultSpillPath accepted a dot-dot workspace")
	}
	if _, ok := toolResultSpillPath("/data/agents/x", "../escape"); ok {
		t.Fatal("toolResultSpillPath accepted a dot-dot file name")
	}
}

// TestToolResultCompactionUnknownWorkspaceTruncatesAndLogsOnce asserts an
// unresolvable workspace still compacts (no spill) and warns exactly one time
// for that agent, even across requests.
func TestToolResultCompactionUnknownWorkspaceTruncatesAndLogsOnce(t *testing.T) {
	var buf bytes.Buffer
	p := &GitHubProxy{
		logger:                  slog.New(slog.NewTextHandler(&buf, nil)),
		toolResultWorkspaceRoot: t.TempDir(), // no <agent> subdirectory exists
	}
	route := &InferenceRoute{Model: "qwen", ToolResultMaxBytes: 2048}
	original := strings.Repeat("log line that is not interesting\n", 500)

	for i := 0; i < 2; i++ {
		c := p.newToolResultCompactor(route, "ghost")
		out := c.compact(original)
		if !strings.Contains(out, "bytes elided") {
			t.Fatalf("request %d: no elision marker", i)
		}
		if strings.Contains(out, "[Full tool result saved to") {
			t.Fatalf("request %d: compacted content names a spill path with no workspace", i)
		}
		if got := serializedLen(out); got > route.ToolResultMaxBytes {
			t.Errorf("request %d: serialized content = %d, want <= %d", i, got, route.ToolResultMaxBytes)
		}
	}

	const wantMsg = "agent workspace unknown, truncating without spill"
	if got := strings.Count(buf.String(), wantMsg); got != 1 {
		t.Errorf("workspace-missing warnings = %d, want 1; log:\n%s", got, buf.String())
	}
}

// TestToolResultCompactionSpillFailureTruncatesAndLogsOnce asserts a workspace
// the spill cannot write to still compacts (no spill path) and warns one time
// for that agent, with the cause, rather than on every oversized result
// (hivecommons/hive#22885).
func TestToolResultCompactionSpillFailureTruncatesAndLogsOnce(t *testing.T) {
	var buf bytes.Buffer
	root := t.TempDir()
	ws := filepath.Join(root, "strategist")
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	// A regular file where the spill directory must go makes MkdirAll fail
	// regardless of the uid the test runs as.
	if err := os.WriteFile(filepath.Join(ws, ".hive"), []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	p := &GitHubProxy{
		logger:                  slog.New(slog.NewTextHandler(&buf, nil)),
		toolResultWorkspaceRoot: root,
	}
	route := &InferenceRoute{Model: "qwen", ToolResultMaxBytes: 2048}

	for i := 0; i < 3; i++ {
		c := p.newToolResultCompactor(route, "strategist")
		out := c.compact(strings.Repeat(fmt.Sprintf("request %d log line\n", i), 500))
		if !strings.Contains(out, "bytes elided") {
			t.Fatalf("request %d: no elision marker", i)
		}
		if strings.Contains(out, "[Full tool result saved to") {
			t.Fatalf("request %d: compacted content names a spill path that was never written", i)
		}
		if got := serializedLen(out); got > route.ToolResultMaxBytes {
			t.Errorf("request %d: serialized content = %d, want <= %d", i, got, route.ToolResultMaxBytes)
		}
	}

	log := buf.String()
	const wantMsg = "tool result spill failed; truncating only"
	if got := strings.Count(log, wantMsg); got != 1 {
		t.Errorf("spill-failed warnings = %d, want 1; log:\n%s", got, log)
	}
	if !strings.Contains(log, "create spill dir") {
		t.Errorf("spill-failed warning does not name the cause; log:\n%s", log)
	}
}

// TestToolResultCompactionSkippedForNonProxyBuiltRequest asserts a request that
// does not go through the proxy's compactor (for example a CLI's own turn) is
// forwarded verbatim.
func TestToolResultCompactionSkippedForNonProxyBuiltRequest(t *testing.T) {
	route := &InferenceRoute{Model: "qwen", ToolResultMaxBytes: 1024}
	original := strings.Repeat("x", 64*1024)

	out, _, err := translateInferenceRequest(anthropicBodyWithToolResult(t, original), route, "scanner")
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	var req openaiRequest
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatalf("unmarshal outbound: %v", err)
	}
	if got := translatedToolContent(t, req); got != original {
		t.Errorf("non-proxy-built request was modified: %d bytes, want %d", len(got), len(original))
	}
}

// TestToolResultDefaultsAgree pins the config and proxy defaults together.
func TestToolResultDefaultsAgree(t *testing.T) {
	if config.DefaultInferenceToolResultMaxBytes != DefaultToolResultMaxBytes {
		t.Fatalf("config default %d != proxy default %d",
			config.DefaultInferenceToolResultMaxBytes, DefaultToolResultMaxBytes)
	}
}

// TestToolResultCapFromResilienceConfig asserts the hive-wide
// governor.inference_resilience knob reaches the compactor when the route has
// no override, and that the route override wins.
func TestToolResultCapFromResilienceConfig(t *testing.T) {
	previous := currentInferenceResilience()
	t.Cleanup(func() { SetInferenceResilience(previous) })
	SetInferenceResilience(config.InferenceResilience{ToolResultMaxBytes: 8192})

	p := &GitHubProxy{logger: discardLogger()}
	if got := p.newToolResultCompactor(&InferenceRoute{Model: "qwen"}, "a").maxBytes; got != 8192 {
		t.Errorf("hive-wide cap = %d, want 8192", got)
	}
	if got := p.newToolResultCompactor(&InferenceRoute{Model: "qwen", ToolResultMaxBytes: 2048}, "a").maxBytes; got != 2048 {
		t.Errorf("route cap = %d, want 2048", got)
	}
	if got := p.newToolResultCompactor(&InferenceRoute{Model: "qwen"}, "a").maxBytes; got <= 0 {
		t.Error("default cap must be positive")
	}
}

func truncateForLog(s string) string {
	if len(s) <= 200 {
		return s
	}
	return fmt.Sprintf("%s…(%d bytes)", s[:200], len(s))
}
