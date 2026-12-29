package tokens

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// bobshell 2.x writes no chat recordings and stores no input/output tokens.
// Each task is a row in ~/.bob/db/bob.db whose costs JSON carries the task's
// running total in Bobcoins (hivecommons/hive#27968). A parent's total already
// includes its subagents', so only top-level tasks are counted. The Go module
// has no SQLite driver, so the rows are read with node:sqlite, as the kick log
// reader does (crux/agent/kick_transcript_bob.go).

const (
	bobStoreRelPath      = "db/bob.db"
	bobStoreQueryTimeout = 10 * time.Second
	bobCoinLedgerFile    = "bob-coin-ledger.json"
)

// bobStoreScript prints the top-level tasks with a recorded cost that were
// created at or after sinceMs and updated at or after cutoffMs, as one JSON
// array. The store sits in the agent's HOME, so a symlink planted at any of
// its paths is refused. Arguments: db path, sinceMs, cutoffMs.
const bobStoreScript = `
const fs = require('node:fs');
const path = require('node:path');
const [dbPath, since, cutoff] = process.argv.slice(-3);
for (const p of [path.dirname(dbPath), dbPath, dbPath + '-wal', dbPath + '-shm']) {
  let st;
  try { st = fs.lstatSync(p); } catch (e) { if (e.code === 'ENOENT') continue; throw e; }
  if (st.isSymbolicLink()) { process.stderr.write(p + ' is a symlink\n'); process.exit(4); }
}
if (!fs.existsSync(dbPath)) process.exit(0);
const {DatabaseSync} = require('node:sqlite');
const db = new DatabaseSync(dbPath, {readOnly: true});
try {
  db.exec('PRAGMA busy_timeout = 2000');
  const rows = db.prepare("SELECT substr(id, 1, 128) AS id, substr(project_id, 1, 4096) AS workspace, CAST(json_extract(costs, '$.cost') AS REAL) AS coins, updated_at AS updated_ms FROM tasks WHERE parent_id IS NULL AND created_at >= ? AND updated_at >= ? AND CASE WHEN json_valid(costs) THEN json_extract(costs, '$.cost') END > 0 ORDER BY updated_at DESC LIMIT 10000").all(Number(since), Number(cutoff));
  process.stdout.write(JSON.stringify(rows));
} finally { db.close(); }
`

type bobStoreTask struct {
	ID        string  `json:"id"`
	Workspace string  `json:"workspace"`
	Coins     float64 `json:"coins"`
	UpdatedMs int64   `json:"updated_ms"`
}

// TotalBobRecordedCoins sums BobRecordedCoins across agents.
func (a *AggregateSummary) TotalBobRecordedCoins() float64 {
	var total float64
	for _, coins := range a.BobRecordedCoins {
		total += coins
	}
	return total
}

// bobStoreOwnerSpec reports whether tree's store must be read as its owner.
// That is so whenever another agent UID owns it, even if hive could open it:
// opening a WAL store can create its -shm file, which bob could then not write.
func bobStoreOwnerSpec(tree, dbDir string) (string, bool, error) {
	spec, asOwner, err := claudeTreeOwnerSpec(tree)
	if err != nil || asOwner {
		return spec, asOwner, err
	}
	info, err := os.Lstat(dbDir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 || int(st.Uid) == os.Geteuid() {
		return "", false, nil
	}
	spec, err = ownerSpecForDir(dbDir, info)
	return spec, err == nil, err
}

// readBobStore returns tree's costed tasks. A missing store (bobshell 1.x, or
// no task yet) is empty, not an error.
func readBobStore(tree SessionTree, sinceMs, cutoffMs int64) ([]bobStoreTask, error) {
	dbPath := filepath.Join(tree.Dir, filepath.FromSlash(bobStoreRelPath))
	spec, asOwner, err := bobStoreOwnerSpec(tree.Dir, filepath.Dir(dbPath))
	if err != nil {
		return nil, err
	}
	argv := []string{"node", "--no-warnings", "-e", bobStoreScript, dbPath,
		strconv.FormatInt(sinceMs, 10), strconv.FormatInt(cutoffMs, 10)}

	var out []byte
	if asOwner {
		out, err = ownerRun(spec, bobStoreQueryTimeout, argv...)
	} else {
		if _, serr := os.Lstat(dbPath); errors.Is(serr, fs.ErrNotExist) {
			return nil, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), bobStoreQueryTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err = cmd.Output()
		if err != nil {
			msg := strings.TrimSpace(stderr.String())
			if len(msg) > ownerStderrLimit {
				msg = msg[:ownerStderrLimit]
			}
			err = fmt.Errorf("%w: %s", err, msg)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read bob task store %s: %w", dbPath, err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	var tasks []bobStoreTask
	if err := json.Unmarshal(out, &tasks); err != nil {
		return nil, fmt.Errorf("parse bob task store %s: %w", dbPath, err)
	}
	return tasks, nil
}

// bobStoreAgent attributes a task to the agent whose HOME holds the store. In
// the shared tree it is the workdir's name; workspace is "file:<path>".
func bobStoreAgent(treeAgent, workspace string) string {
	if treeAgent != "" {
		return treeAgent
	}
	dir, _, _ := strings.Cut(strings.TrimPrefix(workspace, "file:"), "?")
	if name := path.Base(dir); name != "." && name != "/" {
		return name
	}
	return bobUnknownAgent
}

// bobCoinLedger is every costed Bob task seen within maxBobSessionAge. It
// keeps a task's coins when a read fails or the task is deleted, so the total
// never dips and then counts the same coins again as new budget spend.
type bobCoinLedger struct {
	// SinceMs is when this hive first looked for bob stores. Older tasks are
	// not counted: adding weeks of history at once would read as spend in the
	// open budget window (see codexMeteringSince).
	SinceMs int64                    `json:"since_ms"`
	Tasks   map[string]bobLedgerTask `json:"tasks"`
}

type bobLedgerTask struct {
	Agent     string  `json:"agent"`
	Coins     float64 `json:"coins"`
	UpdatedMs int64   `json:"updated_ms"`
}

// scanBobStores returns the Bobcoins bobshell 2.x recorded per agent, or nil
// when none are recorded. Only the scan goroutine calls this.
func (c *Collector) scanBobStores(diag *Diagnostics) map[string]float64 {
	if c.bobLedger == nil {
		c.bobLedger = c.loadBobCoinLedger()
	}
	ledger := c.bobLedger
	cutoff := time.Now().Add(-maxBobSessionAge).UnixMilli()
	changed := false
	errs := make(map[string]string)
	for _, tree := range BobSessionTrees(c.bobSessionsDir) {
		tasks, err := readBobStore(tree, ledger.SinceMs, cutoff)
		if err != nil {
			diag.LastBobScanError = err.Error()
			if err.Error() != c.bobStoreErrs[tree.Dir] {
				c.logger.Warn("bob task store scan failed", "dir", tree.Dir, "error", err)
			}
			errs[tree.Dir] = err.Error()
			continue
		}
		for _, task := range tasks {
			prev := ledger.Tasks[task.ID]
			next := bobLedgerTask{
				Agent:     bobStoreAgent(tree.Agent, task.Workspace),
				Coins:     max(task.Coins, prev.Coins),
				UpdatedMs: task.UpdatedMs,
			}
			if next != prev {
				ledger.Tasks[task.ID] = next
				changed = true
			}
		}
	}
	c.bobStoreErrs = errs

	byAgent := make(map[string]float64)
	for id, task := range ledger.Tasks {
		if task.UpdatedMs < cutoff {
			delete(ledger.Tasks, id)
			changed = true
			continue
		}
		byAgent[task.Agent] += task.Coins
	}
	if changed {
		c.saveBobCoinLedger(ledger)
	}
	if len(byAgent) == 0 {
		return nil
	}
	return byAgent
}

func (c *Collector) bobCoinLedgerPath() string {
	if c.persistPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(c.persistPath), bobCoinLedgerFile)
}

func (c *Collector) loadBobCoinLedger() *bobCoinLedger {
	if p := c.bobCoinLedgerPath(); p != "" {
		if data, err := os.ReadFile(p); err == nil {
			var ledger bobCoinLedger
			if json.Unmarshal(data, &ledger) == nil && ledger.SinceMs > 0 {
				if ledger.Tasks == nil {
					ledger.Tasks = make(map[string]bobLedgerTask)
				}
				return &ledger
			}
		}
	}
	ledger := &bobCoinLedger{SinceMs: time.Now().UnixMilli(), Tasks: make(map[string]bobLedgerTask)}
	c.saveBobCoinLedger(ledger)
	return ledger
}

func (c *Collector) saveBobCoinLedger(ledger *bobCoinLedger) {
	p := c.bobCoinLedgerPath()
	if p == "" {
		return
	}
	data, err := json.Marshal(ledger)
	if err == nil {
		err = os.WriteFile(p+".tmp", data, 0o644)
	}
	if err == nil {
		err = os.Rename(p+".tmp", p)
	}
	if err != nil {
		c.logger.Warn("could not record bob coin ledger; recorded coins may be lost on restart", "path", p, "error", err)
	}
}
