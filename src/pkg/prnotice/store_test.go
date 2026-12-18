package prnotice

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMissingStoreLoadsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	st := OpenStore(path, testLogger())
	if got := len(st.Users()); got != 0 {
		t.Fatalf("users = %d; want 0", got)
	}
	if got := len(st.Pendings()); got != 0 {
		t.Fatalf("pending = %d; want 0", got)
	}
	if got := len(st.LedgerEntries(StateSent)); got != 0 {
		t.Fatalf("ledger = %d; want 0", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("opening a missing store created the file: %v", err)
	}
}

func TestCorruptStoreLoadsEmptyAndIsReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"users":{`), 0o600); err != nil {
		t.Fatalf("seed corrupt file: %v", err)
	}
	st := OpenStore(path, testLogger())
	if got := len(st.Users()); got != 0 {
		t.Fatalf("users = %d; want 0", got)
	}
	if got := len(st.Pendings()); got != 0 {
		t.Fatalf("pending = %d; want 0", got)
	}

	// The corrupt file was replaced by a valid empty document.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read replaced store: %v", err)
	}
	var doc NoticeStore
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("replaced store is not valid JSON: %v\n%s", err, data)
	}
	if doc.Version != StoreVersion {
		t.Fatalf("replaced store version = %d; want %d", doc.Version, StoreVersion)
	}

	// And the store still works.
	if err := st.Watch("ops", "acme/hive#1"); err != nil {
		t.Fatalf("Watch after corrupt load: %v", err)
	}
	reopened := OpenStore(path, testLogger())
	if !reopened.IsWatching("ops", "acme/hive#1") {
		t.Fatal("watch did not survive a reload of the replaced store")
	}
}

func TestStoreFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	st := OpenStore(path, testLogger())
	if err := st.Watch("ops", "acme/hive#1"); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != storeFileMode {
		t.Fatalf("store mode = %o; want %o", got, storeFileMode)
	}
}

func TestWatchesPersistAndToggle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	st := OpenStore(path, testLogger())
	if err := st.Watch("ops", "ACME/Hive#1"); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if err := st.Watch("ops", "acme/hive#1"); err != nil {
		t.Fatalf("second Watch: %v", err)
	}
	if got := st.Watches("ops"); len(got) != 1 || got[0] != "acme/hive#1" {
		t.Fatalf("watches = %v; want one canonical key", got)
	}
	if !OpenStore(path, testLogger()).IsWatching("ops", "acme/hive#1") {
		t.Fatal("watch was not persisted")
	}
	if err := st.Unwatch("ops", "acme/hive#1"); err != nil {
		t.Fatalf("Unwatch: %v", err)
	}
	if st.IsWatching("ops", "acme/hive#1") {
		t.Fatal("unwatch did not take effect")
	}
}

func TestSetPrefsKeepsWatches(t *testing.T) {
	st := OpenStore("", testLogger())
	if err := st.Watch("ops", "acme/hive#1"); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if err := st.SetPrefs(userPrefs("ops", nil, map[string]EventPref{EventMerged: ntfyPref()})); err != nil {
		t.Fatalf("SetPrefs: %v", err)
	}
	if !st.IsWatching("ops", "acme/hive#1") {
		t.Fatal("saving event preferences dropped the operator's watches")
	}
}

func TestPruneDropsOldTerminalPRs(t *testing.T) {
	st := OpenStore("", testLogger())
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	old := now.Add(-31 * 24 * time.Hour)
	recent := now.Add(-2 * time.Hour)

	// PR 1 merged 31 days ago; PR 2 merged two hours ago.
	if err := st.MarkTerminal(TerminalRecord{Repo: "acme/hive", Number: 1, Transition: string(TransitionMerged), At: old}); err != nil {
		t.Fatalf("MarkTerminal old: %v", err)
	}
	if err := st.MarkTerminal(TerminalRecord{Repo: "acme/hive", Number: 2, Transition: string(TransitionMerged), At: recent}); err != nil {
		t.Fatalf("MarkTerminal recent: %v", err)
	}
	for _, number := range []int{1, 2} {
		occ := Occurrence(string(TransitionMerged), "acme/hive", number, "", recent)
		if err := st.PutLedger(LedgerKey(occ, ChannelRef{Kind: ChannelNtfy}), LedgerEntry{
			State: StateSent, Occurrence: occ, Channel: ChannelNtfy,
			Repo: "acme/hive", Number: number, At: recent,
		}); err != nil {
			t.Fatalf("PutLedger #%d: %v", number, err)
		}
		if err := st.PutPending(PendingItem{
			Occurrence: "pending-" + PRKey("acme/hive", number),
			Repo:       "acme/hive", Number: number, DueAt: now,
		}); err != nil {
			t.Fatalf("PutPending #%d: %v", number, err)
		}
	}

	dropped := st.Prune(now)
	if dropped == 0 {
		t.Fatal("Prune dropped nothing")
	}
	if _, ok := st.Terminal(PRKey("acme/hive", 1)); ok {
		t.Fatal("the 31-day-old terminal record survived")
	}
	if _, ok := st.Terminal(PRKey("acme/hive", 2)); !ok {
		t.Fatal("the recent terminal record was pruned")
	}
	sent := st.LedgerEntries(StateSent)
	if len(sent) != 1 || sent[0].Number != 2 {
		t.Fatalf("ledger after prune = %+v; want only PR 2", sent)
	}
	pending := st.Pendings()
	if len(pending) != 1 || pending[0].Number != 2 {
		t.Fatalf("pending after prune = %+v; want only PR 2", pending)
	}
}

func TestPruneKeepsOpenPRsWithinRetention(t *testing.T) {
	st := OpenStore("", testLogger())
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	occ := Occurrence(string(TransitionStageChanged), "acme/hive", 5, "071-needs-author", now)
	if err := st.PutLedger(LedgerKey(occ, ChannelRef{Kind: ChannelNtfy}), LedgerEntry{
		State: StateSent, Occurrence: occ, Channel: ChannelNtfy, Repo: "acme/hive", Number: 5, At: now,
	}); err != nil {
		t.Fatalf("PutLedger: %v", err)
	}
	if dropped := st.Prune(now.Add(5 * 24 * time.Hour)); dropped != 0 {
		t.Fatalf("Prune dropped %d rows for an open, recent PR; want 0", dropped)
	}
}

func TestOccurrenceIdentity(t *testing.T) {
	entered := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	merged := Occurrence(string(TransitionMerged), "Acme/Hive", 7, "", entered)
	if merged != "acme/hive#7|pr_merged" {
		t.Fatalf("merge occurrence = %q", merged)
	}
	closed := Occurrence(string(TransitionClosed), "Acme/Hive", 7, "", entered)
	if closed == merged {
		t.Fatal("merge and close occurrences collide")
	}
	a := Occurrence(string(TransitionStageChanged), "acme/hive", 7, "071-needs-author", entered)
	b := Occurrence(string(TransitionStageChanged), "acme/hive", 7, "071-needs-author", entered.Add(time.Minute))
	if a == b {
		t.Fatal("two stage visits with different entered_at collide")
	}
	if a == Occurrence(string(TransitionStageChanged), "acme/hive", 7, "085-needs-decision", entered) {
		t.Fatal("two stages at the same instant collide")
	}

	key := LedgerKey(a, ChannelRef{Kind: ChannelSlack, Name: "eng"})
	occ, channel := LedgerKeyParts(key)
	if occ != a || channel != "slack:eng" {
		t.Fatalf("LedgerKeyParts(%q) = (%q, %q)", key, occ, channel)
	}
	if got := ChannelRefFromKey(channel); got.Kind != ChannelSlack || got.Name != "eng" {
		t.Fatalf("ChannelRefFromKey = %+v", got)
	}
}

func TestPromotedInFlightIsPersisted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-notices.json")
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	st := OpenStore(path, testLogger())
	occ := Occurrence(string(TransitionMerged), "acme/hive", 8, "", now)
	key := LedgerKey(occ, ChannelRef{Kind: ChannelNtfy})
	if err := st.PutLedger(key, LedgerEntry{State: StateInFlight, Occurrence: occ, Channel: ChannelNtfy, Repo: "acme/hive", Number: 8, At: now}); err != nil {
		t.Fatalf("PutLedger: %v", err)
	}
	promoted := st.PromotedInFlight()
	if len(promoted) != 1 || promoted[0].State != StateUnknown {
		t.Fatalf("promoted = %+v; want one unknown entry", promoted)
	}
	if promoted := OpenStore(path, testLogger()).PromotedInFlight(); len(promoted) != 0 {
		t.Fatalf("the promotion was not persisted: %+v", promoted)
	}
	entry, ok := OpenStore(path, testLogger()).Ledger(key)
	if !ok || entry.State != StateUnknown {
		t.Fatalf("ledger after reload = %+v, ok=%v; want unknown", entry, ok)
	}
}
