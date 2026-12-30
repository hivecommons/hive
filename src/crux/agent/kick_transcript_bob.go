package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// IBM Bob kick log transcript (hivecommons/hive#25647).
//
// bobshell 2.x (the version both images pin) keeps no transcript file: every
// task and message is a row in a SQLite store at ~/.bob/db/bob.db, written in
// WAL mode (verified against bobshell 2.0.5 dist/bob.js):
//
//	tasks(id, project_id, parent_id, updated_at, …)
//	messages(id, task_id, role, data, created_at)
//
// data is the CLI's own message JSON; created_at is epoch milliseconds. The
// Go module carries no SQLite driver, so the rows are read with node:sqlite —
// the same engine Bob itself runs on (bob is a Node program, so node is on
// PATH wherever bob is), opened read-only, under a timeout and an output cap.
// The rows come back as JSONL and renderBobTranscript turns them into the
// same plain text the Copilot and Claude readers produce. bobshell 1.x
// (Gemini-lineage chat recordings) has no reader: it falls back to the
// scrollback like any other backend without one.

const (
	// bobDBRelPath is the task store under the agent's HOME.
	bobDBRelPath = ".bob/db/bob.db"
	// bobTranscriptQueryTimeout bounds the node:sqlite read. It runs on the
	// archive path, which already shells out to tmux under the manager lock.
	bobTranscriptQueryTimeout = 10 * time.Second
)

// bobTranscriptMaxOutput bounds the rows read back from node; a variable so a
// test can reach the cap without a 64 MiB store.
var bobTranscriptMaxOutput = 64 << 20

// bobTranscriptQueryScript prints the messages of the newest top-level task
// recorded for the working directory (any directory when it is empty), from
// sinceMs on, one JSON row per line. bobshell records the directory as
// project_id "file:<dir>" and leaves the directory column empty
// (hivecommons/hive#27984). The directory argument is one or more
// newline-separated spellings of the same directory (as given and with
// symlinks resolved), because bobshell records the path its process saw.
// Arguments: db path, directories, sinceMs.
const bobTranscriptQueryScript = `
const {DatabaseSync} = require('node:sqlite');
const [dbPath, dir, sinceArg] = process.argv.slice(-3);
const since = Number(sinceArg) || 0;
const db = new DatabaseSync(dbPath, {readOnly: true});
try {
  const dirs = dir.split('\n').filter(Boolean);
  const where = dirs.length ? ' AND project_id IN (' + dirs.map(() => '?').join(',') + ')' : '';
  const task = db.prepare('SELECT id FROM tasks WHERE parent_id IS NULL' + where + ' ORDER BY updated_at DESC, id DESC LIMIT 1').get(...dirs.map(d => 'file:' + d));
  if (!task) { process.stderr.write('no bob task for this directory\n'); process.exit(3); }
  const rows = db.prepare('SELECT role, data, created_at FROM messages WHERE task_id = ? AND created_at >= ? ORDER BY created_at ASC, rowid ASC').all(task.id, since);
  const out = [];
  for (const r of rows) out.push(JSON.stringify({task_id: task.id, role: r.role, data: r.data, created_at: Number(r.created_at)}));
  process.stdout.write(out.length ? out.join('\n') + '\n' : '');
} finally { db.close(); }
`

// bobTranscriptQuery runs the store query; a variable so tests can stand in
// for node.
var bobTranscriptQuery = func(ctx context.Context, dbPath, dir string, sinceMs int64) ([]byte, error) {
	node, err := exec.LookPath("node")
	if err != nil {
		return nil, fmt.Errorf("node not found for the bob task store: %w", err)
	}
	cmd := exec.CommandContext(ctx, node, "--no-warnings", "-e", bobTranscriptQueryScript, dbPath, dir, strconv.FormatInt(sinceMs, 10))
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuffer{buf: &stderr, max: 4 << 10}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	out, rerr := io.ReadAll(io.LimitReader(stdout, int64(bobTranscriptMaxOutput)+1))
	if rerr == nil && len(out) > bobTranscriptMaxOutput {
		// Nothing reads the rest of the pipe: stop node now rather than
		// leave it blocked on a full pipe until the timeout kills it.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("bob task store rows exceed %d bytes", bobTranscriptMaxOutput)
	}
	werr := cmd.Wait()
	if rerr != nil {
		return nil, rerr
	}
	if werr != nil {
		return nil, fmt.Errorf("reading bob task store: %w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// limitedBuffer keeps the first max bytes written and discards the rest.
type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		if len(p) > room {
			l.buf.Write(p[:room])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

// loadBobTranscriptRows reads the agent's current Bob task as JSONL rows for
// renderBobTranscript.
func loadBobTranscriptRows(t kickTranscriptTarget) (io.Reader, error) {
	home := AgentHome(t.agentName, t.uid, t.backend)
	if home == "" {
		return nil, errors.New("no bob home")
	}
	dbPath := filepath.Join(home, bobDBRelPath)
	// The store sits in the agent's HOME: never follow a link planted there,
	// for the database or its WAL/shared-memory companions.
	info, err := os.Lstat(dbPath)
	if err != nil {
		// bobshell 1.x keeps no task store: for it there is no reader, so
		// auto mode falls back silently, as for any readerless backend.
		return nil, fmt.Errorf("%w %q: no bob task store at %s", errNoKickTranscriptReader, "bob", dbPath)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("bob task store %s is not a regular file", dbPath)
	}
	lastActive := info.ModTime()
	for _, suffix := range []string{"-wal", "-shm"} {
		side, serr := os.Lstat(dbPath + suffix)
		if serr != nil {
			continue
		}
		if !side.Mode().IsRegular() {
			return nil, fmt.Errorf("bob task store %s%s is not a regular file", dbPath, suffix)
		}
		if side.ModTime().After(lastActive) {
			lastActive = side.ModTime()
		}
	}
	if !t.since.IsZero() && lastActive.Before(t.since) {
		return nil, fmt.Errorf("bob task store %s predates the kick", dbPath)
	}
	var sinceMs int64
	if !t.since.IsZero() {
		sinceMs = t.since.UnixMilli()
	}
	ctx, cancel := context.WithTimeout(context.Background(), bobTranscriptQueryTimeout)
	defer cancel()
	out, err := bobTranscriptQuery(ctx, dbPath, bobProjectDirs(t.workDir), sinceMs)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(out), nil
}

// bobProjectDirs lists the spellings bobshell may have recorded for dir: the
// path as hive knows it and, when it differs, the path with symlinks resolved
// (the agent's CLI sees the resolved cwd). Empty dir stays empty (any task).
func bobProjectDirs(dir string) string {
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(dir)
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		return dir + "\n" + real
	}
	return dir
}

// bobTranscriptRow is one messages row as bobTranscriptQueryScript prints it.
type bobTranscriptRow struct {
	Role      string `json:"role"`
	Data      string `json:"data"`
	CreatedAt int64  `json:"created_at"`
}

// bobMessage is the subset of a Bob message's data JSON the kick log renders.
// Fields whose shape varies across CLI releases stay raw.
type bobMessage struct {
	Content   json.RawMessage `json:"content"`
	Details   json.RawMessage `json:"details"`
	ToolCalls []struct {
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"toolCalls"`
	ToolUsage *struct {
		Signature struct {
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			IsError   bool            `json:"isError"`
		} `json:"signature"`
	} `json:"toolUsage"`
	Meta struct {
		Timestamp  int64  `json:"timestamp"`
		OutputPath string `json:"outputPath"`
	} `json:"_meta"`
}

// bobMillis converts an epoch-milliseconds stamp; zero stays zero.
func bobMillis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// bobContentText renders a message's content: a string, or a list of
// {type,text} parts, or the JSON of anything else.
func bobContentText(raw json.RawMessage) string {
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil && len(parts) > 0 {
		var texts []string
		for _, p := range parts {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}
	return transcriptText(raw)
}

// emptyToolArgs reports arguments that carry nothing: Bob records a tool call
// on the assistant message with {} and fills the arguments in once the call
// runs, so the tool message's signature is the authoritative copy.
func emptyToolArgs(raw json.RawMessage) bool {
	s := compactTranscriptJSON(raw)
	return s == "" || s == "{}"
}

// renderBobTranscript renders bobTranscriptQueryScript's rows as plain text:
// user and assistant turns, every tool call with its full arguments and every
// tool result with the output Bob recorded (and where Bob spilled an output
// too large to keep inline). A call the assistant declared but that never ran
// is listed at the end, marked not run. The system prompt is not rendered.
func renderBobTranscript(r io.Reader, since time.Time) (string, error) {
	var w transcriptWriter
	rendered := map[string]bool{}
	// declared holds calls the assistant announced with empty arguments,
	// awaiting the tool message that carries them; any left at the end never
	// ran (the session stopped first) and are rendered as declared.
	type declaredCall struct {
		ts       time.Time
		id, name string
		args     json.RawMessage
	}
	var declared []declaredCall
	call := func(ts time.Time, id, name string, args json.RawMessage) {
		if id != "" {
			if rendered[id] {
				return
			}
			rendered[id] = true
		}
		w.toolCall(ts, name, id, args)
	}
	err := forEachTranscriptLine(r, func(line []byte) error {
		var row bobTranscriptRow
		if err := json.Unmarshal(line, &row); err != nil {
			return err
		}
		var msg bobMessage
		if err := json.Unmarshal([]byte(row.Data), &msg); err != nil {
			return fmt.Errorf("message data: %w", err)
		}
		ts := bobMillis(row.CreatedAt)
		if ts.IsZero() {
			ts = bobMillis(msg.Meta.Timestamp)
		}
		if beforeKick(ts, since) {
			return nil
		}
		switch row.Role {
		case "user":
			w.entry(ts, "user:", bobContentText(msg.Content))
		case "assistant":
			if text := bobContentText(msg.Content); strings.TrimSpace(text) != "" {
				w.entry(ts, "assistant:", text)
			}
			for _, tc := range msg.ToolCalls {
				if emptyToolArgs(tc.Arguments) {
					declared = append(declared, declaredCall{ts, tc.ID, tc.Name, tc.Arguments})
					continue
				}
				call(ts, tc.ID, tc.Name, tc.Arguments)
			}
		case "tool":
			var id, name string
			status := "ok"
			if u := msg.ToolUsage; u != nil {
				id, name = u.Signature.ID, u.Signature.Name
				call(ts, id, name, u.Signature.Arguments)
				if u.Signature.IsError {
					status = "failed"
				}
			}
			var spilled string
			if msg.Meta.OutputPath != "" {
				spilled = "full output: " + msg.Meta.OutputPath
			}
			w.entry(ts, "tool result: "+name+" ("+id+") "+status, bobContentText(msg.Content), spilled)
		case "shell-command":
			w.entry(ts, "shell command:", bobContentText(msg.Content), compactTranscriptJSON(msg.Details))
		case "error":
			w.entry(ts, "error:", bobContentText(msg.Content))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	for _, d := range declared {
		if d.id == "" || !rendered[d.id] {
			call(d.ts, d.id, d.name, d.args)
			w.entry(d.ts, "tool result: "+d.name+" ("+d.id+") not run", "no result recorded")
		}
	}
	return w.String(), nil
}
