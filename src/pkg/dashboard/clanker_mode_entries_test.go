package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func newTestClankerModeEntries(t *testing.T) (string, *clankerModeEntries) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clanker-mode-entries.json")
	return path, newClankerModeEntries(path)
}

// TestClankerModeEntries_Reconcile pins the entry rules: a repository
// enters close or report when its effective action changes to that value,
// whichever setting changed it, and re-entering restarts the boundary.
func TestClankerModeEntries_Reconcile(t *testing.T) {
	_, m := newTestClankerModeEntries(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	m.Reconcile(map[string]config.ClankerAction{"org/a": config.ClankerActionClose}, now)
	at, ok := m.EnteredAt("org/a", config.ClankerActionClose)
	if !ok || !at.Equal(now) {
		t.Fatalf("close entry = %v ok=%v, want the reconcile time", at, ok)
	}
	if _, ok := m.EnteredAt("org/a", config.ClankerActionReport); ok {
		t.Fatal("no report entry must exist yet")
	}

	// The same action on a later reconcile keeps the original boundary.
	later := now.Add(time.Hour)
	m.Reconcile(map[string]config.ClankerAction{"org/a": config.ClankerActionClose}, later)
	at, _ = m.EnteredAt("org/a", config.ClankerActionClose)
	if !at.Equal(now) {
		t.Fatalf("an unchanged action must keep its entry time, got %v", at)
	}

	// Moving away and back re-records.
	m.Reconcile(map[string]config.ClankerAction{"org/a": config.ClankerActionPark}, later)
	if _, ok := m.EnteredAt("org/a", config.ClankerActionClose); ok {
		t.Fatal("a repo that left close has no close entry")
	}
	m.Reconcile(map[string]config.ClankerAction{"org/a": config.ClankerActionClose}, later.Add(time.Minute))
	at, _ = m.EnteredAt("org/a", config.ClankerActionClose)
	if !at.Equal(later.Add(time.Minute)) {
		t.Fatalf("re-entry must restart the boundary, got %v", at)
	}

	// Park and off record nothing.
	m.Reconcile(map[string]config.ClankerAction{"org/b": config.ClankerActionPark, "org/c": config.ClankerActionOff}, later)
	if _, ok := m.EnteredAt("org/b", config.ClankerActionPark); ok {
		t.Fatal("park has no entry")
	}
}

// TestClankerModeEntries_Persistence: entry times survive a reload and the
// per-PR sets prune.
func TestClankerModeEntries_Persistence(t *testing.T) {
	path, m := newTestClankerModeEntries(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	m.Reconcile(map[string]config.ClankerAction{"org/a": config.ClankerActionReport}, now)
	m.MarkSeenApproved("org/a", 7, now)
	m.MarkReportedWouldClose("org/a", 9, now)

	reloaded := newClankerModeEntries(path)
	if at, ok := reloaded.EnteredAt("org/a", config.ClankerActionReport); !ok || !at.Equal(now) {
		t.Fatalf("report entry did not survive the reload: %v ok=%v", at, ok)
	}
	if !reloaded.SeenApproved("org/a", 7) {
		t.Fatal("seen-approved did not survive the reload")
	}
	if !reloaded.ReportedWouldClose("org/a", 9) {
		t.Fatal("reported-would-close did not survive the reload")
	}
	reloaded.PrunePR("org/a", 7)
	if reloaded.SeenApproved("org/a", 7) {
		t.Fatal("prune must drop the closed PR's records")
	}
	if !reloaded.SeenApproved("org/a", 9) && reloaded.ReportedWouldClose("org/a", 9) == false {
		t.Fatal("prune must leave other PRs alone")
	}
}

// TestClankerModeEntries_FileShape pins the persisted shape: hive state,
// never configuration.
func TestClankerModeEntries_FileShape(t *testing.T) {
	path, m := newTestClankerModeEntries(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	m.Reconcile(map[string]config.ClankerAction{"org/a": config.ClankerActionClose}, now)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("state file is not JSON: %v", err)
	}
	if _, ok := raw["entries"]; !ok {
		t.Fatalf("state file shape = %s", data)
	}
}

// TestClankerLedger_HasPR covers the durable relay-provenance lookup.
func TestClankerLedger_HasPR(t *testing.T) {
	l := newClankerLedger("", time.Now())
	if l.HasPR("org/a", 1) {
		t.Fatal("an empty ledger knows no PRs")
	}
	l.NoteGrab("alice", "org/a", 5, time.Now())
	if !l.LinkPR("alice", "org/a", 5, "https://example.test/org/a/pull/7", time.Now(), time.Now()) {
		t.Fatal("first link must create the record")
	}
	if !l.HasPR("org/a", 7) {
		t.Fatal("the linked PR must be found")
	}
	if l.HasPR("org/a", 5) {
		t.Fatal("the issue number is not the PR number")
	}
	if l.HasPR("org/b", 7) {
		t.Fatal("another repository's PR must not match")
	}
}
