package tokens

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// bobStoreFixtureScript writes the columns of bobshell 2.0.5's tasks table
// that the reader uses. Arguments: db path, rows as JSON.
const bobStoreFixtureScript = `
const {DatabaseSync} = require('node:sqlite');
const [dbPath, rows] = process.argv.slice(-2);
const db = new DatabaseSync(dbPath);
db.exec('PRAGMA journal_mode = wal');
db.exec('CREATE TABLE tasks (id TEXT PRIMARY KEY, project_id TEXT, parent_id TEXT, costs TEXT, created_at INTEGER, updated_at INTEGER)');
const ins = db.prepare('INSERT INTO tasks VALUES (?, ?, ?, ?, ?, ?)');
for (const r of JSON.parse(rows)) ins.run(r.id, 'file:/data/workdirs/scanner', r.parent ?? null, r.costs, r.at, r.at);
db.close();
`

type bobStoreRow struct {
	ID     string  `json:"id"`
	Parent *string `json:"parent,omitempty"`
	Costs  string  `json:"costs"`
	At     int64   `json:"at"`
}

// The reader runs against a real WAL store: a subagent's cost (already in its
// parent's total) and a task older than metering are not counted, and the
// total survives the task disappearing and a restart, so it cannot dip and
// then be charged to the budget a second time.
func TestScanBobStores_RecordedCoins(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	if out, err := exec.Command(node, "--no-warnings", "-e", "require('node:sqlite')").CombinedOutput(); err != nil {
		t.Skipf("node:sqlite unavailable: %v: %s", err, out)
	}

	shared := filepath.Join(t.TempDir(), ".bob")
	dbPath := filepath.Join(shared, filepath.FromSlash(bobStoreRelPath))
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	now := time.Now().UnixMilli()
	since := now - time.Hour.Milliseconds()
	ledger := fmt.Sprintf(`{"since_ms":%d}`, since)
	if err := os.WriteFile(filepath.Join(state, bobCoinLedgerFile), []byte(ledger), 0o644); err != nil {
		t.Fatal(err)
	}

	parent := "parent"
	rows, err := json.Marshal([]bobStoreRow{
		{ID: parent, Costs: `{"cost":1.5}`, At: now},
		{ID: "sub", Parent: &parent, Costs: `{"cost":0.5}`, At: now},
		{ID: "old", Costs: `{"cost":9}`, At: since - 1},
		{ID: "free", Costs: `{"cost":0}`, At: now},
		{ID: "junk", Costs: `not json`, At: now},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "--no-warnings", "-e", bobStoreFixtureScript, dbPath, string(rows)).CombinedOutput(); err != nil {
		t.Fatalf("building bob store: %v: %s", err, out)
	}

	scan := func() map[string]float64 {
		c := NewCollector(t.TempDir(), testLogger())
		c.SetPersistPath(filepath.Join(state, "token-summary.json"))
		c.SetBobSessionsDir(shared)
		diag := &Diagnostics{}
		got := c.scanBobStores(diag)
		if diag.LastBobScanError != "" {
			t.Fatalf("scan error: %s", diag.LastBobScanError)
		}
		return got
	}
	want := map[string]float64{"scanner": 1.5}
	if got := scan(); !maps.Equal(got, want) {
		t.Fatalf("recorded coins = %v, want %v", got, want)
	}
	if err := os.RemoveAll(filepath.Dir(dbPath)); err != nil {
		t.Fatal(err)
	}
	if got := scan(); !maps.Equal(got, want) {
		t.Fatalf("recorded coins after the store is gone = %v, want %v", got, want)
	}
}
