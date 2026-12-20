package agent

// Tests for the IBM Bob kick log transcript (#25647): the renderer against
// rows shaped like bobshell 2.x's task store, and the archive path with the
// node:sqlite query stood in for, including the fallbacks to scrollback.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var bobTestStart = time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)

// bobTestRow renders one messages row as bobTranscriptQueryScript prints it.
func bobTestRow(t *testing.T, role string, at time.Duration, data map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(map[string]any{
		"task_id":    "task-1",
		"role":       role,
		"data":       string(raw),
		"created_at": bobTestStart.Add(at).UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + "\n"
}

func bobTestRows(t *testing.T) string {
	t.Helper()
	return bobTestRow(t, "system", 0, map[string]any{"role": "system", "content": "SYSTEM PROMPT"}) +
		bobTestRow(t, "user", time.Second, map[string]any{"role": "user", "content": "fix issue 42"}) +
		bobTestRow(t, "assistant", 2*time.Second, map[string]any{
			"role":      "assistant",
			"content":   "Checking the tree.",
			"toolCalls": []any{map[string]any{"id": "call_1", "name": "execute_command", "arguments": map[string]any{}}},
		}) +
		bobTestRow(t, "tool", 3*time.Second, map[string]any{
			"role":    "tool",
			"content": "On branch main\nnothing to commit\nExit code: 0",
			"toolUsage": map[string]any{"signature": map[string]any{
				"id": "call_1", "name": "execute_command", "arguments": map[string]any{"command": "git status"},
			}},
			"_meta": map[string]any{"outputPath": "/data/home/.bob/tmp/call_1.txt"},
		}) +
		bobTestRow(t, "tool", 4*time.Second, map[string]any{
			"role":    "tool",
			"content": "ENOENT: no such file",
			"toolUsage": map[string]any{"signature": map[string]any{
				"id": "call_2", "name": "read_file", "arguments": map[string]any{"path": "missing.go"}, "isError": true,
			}},
		}) +
		bobTestRow(t, "assistant", 5*time.Second, map[string]any{
			"role":    "assistant",
			"content": []any{map[string]any{"type": "text", "text": "Done."}},
		})
}

func TestRenderBobTranscript(t *testing.T) {
	got, err := renderBobTranscript(strings.NewReader(bobTestRows(t)), time.Time{})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, want := range []string{
		"[2026-12-20T15:00:01Z] user:\nfix issue 42\n",
		"assistant:\nChecking the tree.\n",
		"tool call: execute_command (call_1)\n$ git status\nargs: {\"command\":\"git status\"}\n",
		"tool result: execute_command (call_1) ok\nOn branch main\nnothing to commit\nExit code: 0\nfull output: /data/home/.bob/tmp/call_1.txt\n",
		"tool call: read_file (call_2)\n",
		"tool result: read_file (call_2) failed\nENOENT: no such file\n",
		"assistant:\nDone.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered transcript missing %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "tool call: execute_command (call_1)"); n != 1 {
		t.Errorf("call_1 rendered %d times, want 1:\n%s", n, got)
	}
	if strings.Contains(got, "SYSTEM PROMPT") {
		t.Errorf("system prompt rendered:\n%s", got)
	}
}

func TestRenderBobTranscript_SkipsEntriesBeforeKick(t *testing.T) {
	got, err := renderBobTranscript(strings.NewReader(bobTestRows(t)), bobTestStart.Add(2500*time.Millisecond))
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(got, "fix issue 42") || strings.Contains(got, "Checking the tree.") {
		t.Errorf("entries before the kick were rendered:\n%s", got)
	}
	if !strings.Contains(got, "$ git status") || !strings.Contains(got, "Done.") {
		t.Errorf("entries after the kick are missing:\n%s", got)
	}
}

func TestRenderBobTranscript_CorruptMessageDataIsAnError(t *testing.T) {
	in := `{"role":"user","data":"not json","created_at":1}` + "\n" + `{"role":"user","data":"{}","created_at":2}` + "\n"
	if _, err := renderBobTranscript(strings.NewReader(in), time.Time{}); err == nil {
		t.Error("corrupt message data rendered without error")
	}
}

// stubBobTranscriptQuery replaces the node:sqlite query for one test.
func stubBobTranscriptQuery(t *testing.T, fn func(ctx context.Context, dbPath, dir string, sinceMs int64) ([]byte, error)) {
	t.Helper()
	prev := bobTranscriptQuery
	bobTranscriptQuery = fn
	t.Cleanup(func() { bobTranscriptQuery = prev })
}

func writeTestBobStore(t *testing.T, home string) string {
	t.Helper()
	path := filepath.Join(home, bobDBRelPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("SQLite format 3\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestArchiveKickLog_BobTranscriptSource(t *testing.T) {
	m, agent, dir, home := transcriptTestManager(t, "bob", kickLogSourceTranscript)
	store := writeTestBobStore(t, home)
	rows := bobTestRows(t)
	var gotDB string
	stubBobTranscriptQuery(t, func(_ context.Context, dbPath, _ string, _ int64) ([]byte, error) {
		gotDB = dbPath
		return []byte(rows), nil
	})
	if !m.archiveKickLogLocked(agent, "kick") {
		t.Fatal("archive not written")
	}
	if gotDB != store {
		t.Errorf("queried store %q, want %q", gotDB, store)
	}
	body := newestArchiveBody(t, m, dir)
	for _, want := range []string{"source: transcript\n", "$ git status\n", "fix issue 42", "Done."} {
		if !strings.Contains(body, want) {
			t.Errorf("archive missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "SCROLLBACK") {
		t.Errorf("transcript archive carries scrollback content:\n%s", body)
	}
}

func TestArchiveKickLog_BobAutoFallsBackToScrollback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, agent *AgentProcess, home string)
	}{
		{"no store", func(*testing.T, *AgentProcess, string) {}},
		{"query fails", func(t *testing.T, _ *AgentProcess, home string) {
			writeTestBobStore(t, home)
			stubBobTranscriptQuery(t, func(context.Context, string, string, int64) ([]byte, error) {
				return nil, errors.New("node not found")
			})
		}},
		{"no rows", func(t *testing.T, _ *AgentProcess, home string) {
			writeTestBobStore(t, home)
			stubBobTranscriptQuery(t, func(context.Context, string, string, int64) ([]byte, error) { return nil, nil })
		}},
		{"store predates kick", func(t *testing.T, agent *AgentProcess, home string) {
			path := writeTestBobStore(t, home)
			old := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			kick := time.Now().Add(-time.Hour)
			agent.LastKick = &kick
			stubBobTranscriptQuery(t, func(context.Context, string, string, int64) ([]byte, error) {
				t.Error("queried a store older than the kick")
				return nil, nil
			})
		}},
		{"symlinked store", func(t *testing.T, _ *AgentProcess, home string) {
			target := filepath.Join(t.TempDir(), "elsewhere.db")
			if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(home, bobDBRelPath)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			stubBobTranscriptQuery(t, func(context.Context, string, string, int64) ([]byte, error) {
				t.Error("queried a symlinked store")
				return nil, nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, agent, dir, home := transcriptTestManager(t, "bob", kickLogSourceAuto)
			var logs bytes.Buffer
			m.logger = slog.New(slog.NewTextHandler(&logs, nil))
			tc.setup(t, agent, home)
			if !m.archiveKickLogLocked(agent, "kick") {
				t.Fatal("archive not written")
			}
			body := newestArchiveBody(t, m, dir)
			if !strings.Contains(body, "source: scrollback\n") || !strings.HasSuffix(body, transcriptTestScrollback) {
				t.Errorf("fallback archive is not the scrollback:\n%s", body)
			}
			if n := strings.Count(logs.String(), "transcript unavailable"); n != 1 {
				t.Errorf("fallback warnings = %d, want 1:\n%s", n, logs.String())
			}
		})
	}
}
