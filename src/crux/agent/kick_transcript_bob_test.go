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
	"os/exec"
	"path/filepath"
	"strconv"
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
		// warns is the fallback warnings expected; a missing store means a
		// bobshell 1.x agent, which has no reader and falls back silently.
		warns int
	}{
		{"no store", func(*testing.T, *AgentProcess, string) {}, 0},
		{"query fails", func(t *testing.T, _ *AgentProcess, home string) {
			writeTestBobStore(t, home)
			stubBobTranscriptQuery(t, func(context.Context, string, string, int64) ([]byte, error) {
				return nil, errors.New("node not found")
			})
		}, 1},
		{"no rows", func(t *testing.T, _ *AgentProcess, home string) {
			writeTestBobStore(t, home)
			stubBobTranscriptQuery(t, func(context.Context, string, string, int64) ([]byte, error) { return nil, nil })
		}, 1},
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
		}, 1},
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
		}, 1},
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
			if n := strings.Count(logs.String(), "transcript unavailable"); n != tc.warns {
				t.Errorf("fallback warnings = %d, want %d:\n%s", n, tc.warns, logs.String())
			}
		})
	}
}

func TestRenderBobTranscript_DeclaredCallThatNeverRan(t *testing.T) {
	in := bobTestRow(t, "assistant", time.Second, map[string]any{
		"role":      "assistant",
		"content":   "Running the tests.",
		"toolCalls": []any{map[string]any{"id": "call_9", "name": "execute_command", "arguments": map[string]any{}}},
	})
	got, err := renderBobTranscript(strings.NewReader(in), time.Time{})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, want := range []string{"tool call: execute_command (call_9)\n", "tool result: execute_command (call_9) not run\nno result recorded\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered transcript missing %q:\n%s", want, got)
		}
	}
}

// bobTestSchema is the tasks/messages subset of bobshell 2.0.5's task store
// (dist/bob.js), the columns bobTranscriptQueryScript reads.
const bobTestSchema = `
CREATE TABLE tasks (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, parent_id TEXT REFERENCES tasks(id), directory TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE messages (id TEXT PRIMARY KEY, task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, role TEXT NOT NULL, data TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX idx_messages_task ON messages(task_id, created_at);
`

// bobTestStoreScript builds a WAL task store: argv carries the db path and
// the schema SQL, stdin a JSON {tasks, messages} (rows can exceed what one
// argument may hold).
const bobTestStoreScript = `
const {DatabaseSync} = require('node:sqlite');
const [dbPath, schema] = process.argv.slice(-2);
const {tasks, messages} = JSON.parse(require('node:fs').readFileSync(0, 'utf8'));
const db = new DatabaseSync(dbPath);
db.exec('PRAGMA journal_mode = WAL');
db.exec(schema);
const ti = db.prepare('INSERT INTO tasks (id, project_id, parent_id, directory, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)');
for (const t of tasks) ti.run(t.id, 'file:' + t.dir, t.parent ?? null, '', t.at, t.at);
const mi = db.prepare('INSERT INTO messages (id, task_id, role, data, created_at) VALUES (?, ?, ?, ?, ?)');
for (const m of messages) mi.run(m.id, m.task, m.role, m.data, m.at);
db.close();
`

type bobTestTask struct {
	ID     string `json:"id"`
	Parent string `json:"parent,omitempty"`
	Dir    string `json:"dir"`
	At     int64  `json:"at"`
}

type bobTestMessage struct {
	ID   string `json:"id"`
	Task string `json:"task"`
	Role string `json:"role"`
	Data string `json:"data"`
	At   int64  `json:"at"`
}

// buildRealBobStore writes a task store with node:sqlite, skipping the test
// when node or node:sqlite is unavailable.
func buildRealBobStore(t *testing.T, tasks []bobTestTask, messages []bobTestMessage) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	if out, err := exec.Command(node, "--no-warnings", "-e", "require('node:sqlite')").CombinedOutput(); err != nil {
		t.Skipf("node:sqlite unavailable: %v: %s", err, out)
	}
	rows, err := json.Marshal(map[string]any{"tasks": tasks, "messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "bob.db")
	cmd := exec.Command(node, "--no-warnings", "-e", bobTestStoreScript, dbPath, bobTestSchema)
	cmd.Stdin = bytes.NewReader(rows)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building bob store: %v: %s", err, out)
	}
	return dbPath
}

// The embedded node:sqlite script runs against a store with bobshell's
// schema: it picks the newest top-level task for the directory, ignores
// subtasks, other directories and messages before since, and keeps order.
func TestBobTranscriptQuery_RealStore(t *testing.T) {
	ms := bobTestStart.UnixMilli()
	data := func(text string) string { return `{"role":"user","content":"` + text + `"}` }
	db := buildRealBobStore(t, []bobTestTask{
		{ID: "old", Dir: "/data/agents/bob", At: ms - 1000},
		{ID: "cur", Dir: "/data/agents/bob", At: ms + 5000},
		{ID: "sub", Parent: "cur", Dir: "/data/agents/bob", At: ms + 9000},
		{ID: "other", Dir: "/data/agents/else", At: ms + 9000},
	}, []bobTestMessage{
		{ID: "m0", Task: "cur", Role: "user", Data: data("before kick"), At: ms - 500},
		{ID: "m2", Task: "cur", Role: "assistant", Data: data("second"), At: ms + 2000},
		{ID: "m1", Task: "cur", Role: "user", Data: data("first"), At: ms + 1000},
		{ID: "m3", Task: "sub", Role: "user", Data: data("subtask"), At: ms + 3000},
		{ID: "m4", Task: "other", Role: "user", Data: data("other dir"), At: ms + 3000},
		{ID: "m5", Task: "old", Role: "user", Data: data("old task"), At: ms + 3000},
	})
	ctx, cancel := context.WithTimeout(context.Background(), bobTranscriptQueryTimeout)
	defer cancel()
	out, err := bobTranscriptQuery(ctx, db, "/data/agents/bob", ms)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		var row struct {
			TaskID string `json:"task_id"`
			Role   string `json:"role"`
			Data   string `json:"data"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("row %q: %v", line, err)
		}
		if row.TaskID != "cur" {
			t.Errorf("row from task %q, want cur: %s", row.TaskID, line)
		}
		got = append(got, row.Role+":"+row.Data)
	}
	want := []string{"user:" + data("first"), "assistant:" + data("second")}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("rows = %q, want %q", got, want)
	}
	text, err := renderBobTranscript(bytes.NewReader(out), bobTestStart)
	if err != nil || !strings.Contains(text, "first") || !strings.Contains(text, "second") {
		t.Errorf("render = %q, %v", text, err)
	}

	if _, err := bobTranscriptQuery(ctx, db, "/data/agents/nobody", 0); err == nil || !strings.Contains(err.Error(), "no bob task for this directory") {
		t.Errorf("unknown directory: err = %v, want no bob task", err)
	}
}

// Rows over the output cap fail at once with the cap error, rather than
// leaving node blocked on a full pipe until the query timeout kills it.
func TestBobTranscriptQuery_OverCapFailsFast(t *testing.T) {
	ms := bobTestStart.UnixMilli()
	big := `{"role":"user","content":"` + strings.Repeat("x", 64<<10) + `"}`
	var msgs []bobTestMessage
	for i := 0; i < 64; i++ {
		msgs = append(msgs, bobTestMessage{ID: "m" + strconv.Itoa(i), Task: "cur", Role: "user", Data: big, At: ms + int64(i)})
	}
	db := buildRealBobStore(t, []bobTestTask{{ID: "cur", Dir: "/w", At: ms}}, msgs)
	prev := bobTranscriptMaxOutput
	bobTranscriptMaxOutput = 128 << 10
	t.Cleanup(func() { bobTranscriptMaxOutput = prev })
	ctx, cancel := context.WithTimeout(context.Background(), bobTranscriptQueryTimeout)
	defer cancel()
	start := time.Now()
	_, err := bobTranscriptQuery(ctx, db, "/w", 0)
	if err == nil || !strings.Contains(err.Error(), "exceed") {
		t.Fatalf("err = %v, want the over-cap error", err)
	}
	if ctx.Err() != nil || time.Since(start) > bobTranscriptQueryTimeout/2 {
		t.Errorf("over-cap read took %s (ctx %v): node was left blocked", time.Since(start), ctx.Err())
	}
}

// bobshell records the cwd its process saw, which is the symlink-resolved
// path; hive knows the agent directory by the path it was configured with.
// The query must find the task under either spelling (#28773).
func TestBobTranscriptQuery_MatchesResolvedDirectory(t *testing.T) {
	ms := bobTestStart.UnixMilli()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "agents")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	dirs := bobProjectDirs(link)
	if !strings.Contains(dirs, "\n"+real) {
		t.Fatalf("bobProjectDirs(%q) = %q, want the resolved %q too", link, dirs, real)
	}
	if got := bobProjectDirs(""); got != "" {
		t.Errorf("bobProjectDirs(\"\") = %q, want empty", got)
	}
	if got := bobProjectDirs(real); got != filepath.Clean(real) {
		t.Errorf("bobProjectDirs(real) = %q, want no extra spelling", got)
	}
	db := buildRealBobStore(t, []bobTestTask{{ID: "cur", Dir: real, At: ms + 1}},
		[]bobTestMessage{{ID: "m1", Task: "cur", Role: "user", Data: `{"role":"user","content":"hi"}`, At: ms + 2}})
	ctx, cancel := context.WithTimeout(context.Background(), bobTranscriptQueryTimeout)
	defer cancel()
	out, err := bobTranscriptQuery(ctx, db, dirs, ms)
	if err != nil || !strings.Contains(string(out), "hi") {
		t.Fatalf("query by symlinked dir: %q, %v", out, err)
	}
}
