package dashboard

import (
	"encoding/json"
	"log/slog"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/consolediag"
)

func consoleTestStore(t *testing.T) *consolediag.Store {
	t.Helper()
	store, err := consolediag.Open(t.TempDir(), consolediag.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func consoleTestHub(t *testing.T, store *consolediag.Store) *ContributeWSHub {
	t.Helper()
	hub := NewContributeWSHub(slog.Default(), nil)
	t.Cleanup(hub.Close)
	hub.consoleStoreHook = func() *consolediag.Store { return store }
	return hub
}

func consoleTestConn(login, connID string, declared bool) *ContributorConnection {
	c := &ContributorConnection{
		connID:  connID,
		profile: &ContributorProfile{GitHubUsername: login, ContributorID: "c-" + login, TrustTier: "contributor"},
	}
	if declared {
		c.capabilities = &ContributorCapabilities{RelayCapabilities: []string{capConsoleDiagnosticsV1}}
	}
	return c
}

func consoleEntries(relayStart, task string, gen int, from, n int) []consolediag.Entry {
	out := make([]consolediag.Entry, 0, n)
	for i := 0; i < n; i++ {
		seq := uint64(from + i)
		out = append(out, consolediag.Entry{
			RelayStart: relayStart, Task: task, Generation: gen,
			Origin: consolediag.OriginRelay, Stream: consolediag.StreamStdout,
			Seq: seq, Time: time.Date(2026, 12, 9, 12, 0, int(seq), 0, time.UTC),
			Text: "line " + string(rune('a'+int(seq%26))),
		})
	}
	return out
}

// consoleLines reads every stored record for login in ingest order.
func consoleLines(t *testing.T, store *consolediag.Store, login string) []consolediag.Line {
	t.Helper()
	res := store.Read(consolediag.Query{Contributor: login, Lines: consolediag.MaxLines})
	lines := append([]consolediag.Line(nil), res.Lines...)
	sort.Slice(lines, func(i, j int) bool { return lines[i].ID < lines[j].ID })
	return lines
}

func TestConsoleDiagCapabilityAdvertised(t *testing.T) {
	if !slices.Contains(serverCapabilities(), capConsoleDiagnosticsV1) {
		t.Fatalf("serverCapabilities() = %v, want %q", serverCapabilities(), capConsoleDiagnosticsV1)
	}
}

// A disconnect in the middle of a batch: the relay replays the unacked batch
// (same seqs) on its new connection, together with newer lines. The store
// keeps every line once, in order, with no sequence gap.
func TestConsoleDiagReplayAfterReconnectIsOrderedAndDeduplicated(t *testing.T) {
	store := consoleTestStore(t)
	hub := consoleTestHub(t, store)
	first := consoleTestConn("alice", "conn-1", true)

	ack := hub.ingestConsoleBatch(first, WSMessage{Type: "console_diag", Seq: 7, RelayStart: "rs-1", ConsoleEntries: consoleEntries("rs-1", "", 0, 1, 3)})
	if ack.Type != "console_diag_ack" || ack.Seq != 7 || ack.Retry || ack.Through != 3 {
		t.Fatalf("first ack = %+v, want console_diag_ack seq 7 through 3", ack)
	}

	// The ack for 4..6 was lost with the socket: the relay replays 4..6 and
	// then sends 7..8 on the new connection.
	_ = hub.ingestConsoleBatch(first, WSMessage{Type: "console_diag", Seq: 8, RelayStart: "rs-1", ConsoleEntries: consoleEntries("rs-1", "", 0, 4, 3)})
	second := consoleTestConn("alice", "conn-2", true)
	ack = hub.ingestConsoleBatch(second, WSMessage{Type: "console_diag", Seq: 1, RelayStart: "rs-1", ConsoleEntries: consoleEntries("rs-1", "", 0, 4, 5)})
	if ack.Through != 8 || ack.Retry {
		t.Fatalf("replay ack = %+v, want through 8", ack)
	}

	lines := consoleLines(t, store, "alice")
	var seqs []uint64
	for _, l := range lines {
		if l.Kind != consolediag.KindLine {
			t.Fatalf("unexpected gap after a clean replay: %+v", l)
		}
		seqs = append(seqs, l.Seq)
	}
	if want := []uint64{1, 2, 3, 4, 5, 6, 7, 8}; !slices.Equal(seqs, want) {
		t.Fatalf("stored seqs = %v, want %v", seqs, want)
	}
	if lines[6].Session != "conn-2" || lines[0].Session != "conn-1" {
		t.Fatalf("sessions = %q / %q, want the connection each line arrived on", lines[0].Session, lines[6].Session)
	}
}

// The relay's own gap markers (lines it dropped on overflow, lines it cut)
// are stored as gaps, and a hole in the sequence is reported too.
func TestConsoleDiagGapMarkersAreKept(t *testing.T) {
	store := consoleTestStore(t)
	hub := consoleTestHub(t, store)
	c := consoleTestConn("alice", "conn-1", true)

	entries := consoleEntries("rs-1", "", 0, 1, 1)
	entries = append(entries, consolediag.Entry{RelayStart: "rs-1", Origin: consolediag.OriginRelay, Stream: consolediag.StreamStdout, Seq: 2, Gap: consolediag.GapDropped, Count: 40})
	entries = append(entries, consoleEntries("rs-1", "", 0, 3, 1)...)
	entries = append(entries, consolediag.Entry{RelayStart: "rs-1", Origin: consolediag.OriginRelay, Stream: consolediag.StreamStdout, Seq: 4, Gap: consolediag.GapTruncated, Count: 1})
	entries = append(entries, consoleEntries("rs-1", "", 0, 9, 1)...) // 5..8 never arrived
	hub.ingestConsoleBatch(c, WSMessage{Type: "console_diag", Seq: 1, RelayStart: "rs-1", ConsoleEntries: entries})

	var reasons []string
	for _, l := range consoleLines(t, store, "alice") {
		if l.Kind == consolediag.KindGap {
			reasons = append(reasons, l.GapReason)
		}
	}
	if want := []string{consolediag.GapDropped, consolediag.GapTruncated, consolediag.GapSequence}; !slices.Equal(reasons, want) {
		t.Fatalf("gap reasons = %v, want %v", reasons, want)
	}
}

// Identity is the connection's, and a task association is kept only for a
// task this hub assigned to this contributor: a submitted task id of another
// contributor, or one never assigned, is dropped (the line stays, taskless),
// and a generation the task was never assigned with is dropped.
func TestConsoleDiagTaskAssociationBoundToConnection(t *testing.T) {
	store := consoleTestStore(t)
	hub := consoleTestHub(t, store)
	alice := consoleTestConn("alice", "conn-a", true)
	bob := consoleTestConn("bob", "conn-b", true)
	hub.noteConsoleTask(alice, "task-A", 11)
	hub.noteConsoleTask(bob, "task-B", 12)

	var entries []consolediag.Entry
	entries = append(entries, consoleEntries("rs-1", "task-A", 11, 1, 1)...) // owned, right generation
	entries = append(entries, consoleEntries("rs-1", "task-A", 99, 2, 1)...) // owned, wrong generation
	entries = append(entries, consoleEntries("rs-1", "task-B", 12, 3, 1)...) // bob's task
	entries = append(entries, consoleEntries("rs-1", "task-X", 1, 4, 1)...)  // never assigned
	hub.ingestConsoleBatch(alice, WSMessage{Type: "console_diag", Seq: 1, RelayStart: "rs-1", ConsoleEntries: entries})

	lines := consoleLines(t, store, "alice")
	if len(lines) != 4 {
		t.Fatalf("stored %d records, want 4: %+v", len(lines), lines)
	}
	type tg struct {
		task string
		gen  int
	}
	var got []tg
	for _, l := range lines {
		if l.Contributor != "alice" {
			t.Fatalf("line bound to %q, want the connection's contributor alice", l.Contributor)
		}
		got = append(got, tg{l.Task, l.Generation})
	}
	want := []tg{{"task-A", 11}, {"task-A", 0}, {"", 0}, {"", 0}}
	if !slices.Equal(got, want) {
		t.Fatalf("task associations = %+v, want %+v", got, want)
	}
	if n := len(consoleLines(t, store, "bob")); n != 0 {
		t.Fatalf("bob has %d lines; alice's batch must never be filed under bob", n)
	}
}

// The relay start named by the frame wins over one named by an entry, so a
// batch cannot relabel lines as another relay process's.
func TestConsoleDiagFrameRelayStartWins(t *testing.T) {
	store := consoleTestStore(t)
	hub := consoleTestHub(t, store)
	c := consoleTestConn("alice", "conn-1", true)
	hub.ingestConsoleBatch(c, WSMessage{Type: "console_diag", Seq: 1, RelayStart: "rs-new", ConsoleEntries: consoleEntries("rs-old", "", 0, 1, 2)})
	for _, l := range consoleLines(t, store, "alice") {
		if l.RelayStart != "rs-new" {
			t.Fatalf("relay start = %q, want the frame's rs-new", l.RelayStart)
		}
	}
}

func TestConsoleDiagNoStoreAsksForRetry(t *testing.T) {
	hub := NewContributeWSHub(slog.Default(), nil)
	t.Cleanup(hub.Close)
	ack := hub.ingestConsoleBatch(consoleTestConn("alice", "conn-1", true), WSMessage{Type: "console_diag", Seq: 3, ConsoleEntries: consoleEntries("rs", "", 0, 1, 1)})
	if !ack.Retry || ack.Seq != 3 || ack.Through != 0 {
		t.Fatalf("ack without a store = %+v, want retry for seq 3", ack)
	}
}

// An older relay (no capability) is recorded as an unsupported client, so a
// read for it reports that instead of an ordinary empty stream; a current
// relay's own sharing state is recorded as it states it.
func TestConsoleDiagSharingStates(t *testing.T) {
	store := consoleTestStore(t)
	hub := consoleTestHub(t, store)

	old := consoleTestConn("olduser", "conn-o", false)
	if consoleDeclared(old) {
		t.Fatal("a relay without the capability must not count as declared")
	}
	hub.setConsoleSharing(old, consolediag.SharingUnsupported)
	if res := store.Read(consolediag.Query{Contributor: "olduser"}); res.Status != consolediag.StatusUnsupportedClient {
		t.Fatalf("old relay status = %q, want %q", res.Status, consolediag.StatusUnsupportedClient)
	}

	cur := consoleTestConn("newuser", "conn-n", true)
	hub.setConsoleSharing(cur, consoleSharingState("disabled"))
	if res := store.Read(consolediag.Query{Contributor: "newuser"}); res.Status != consolediag.StatusSharingDisabled {
		t.Fatalf("sharing off status = %q, want %q", res.Status, consolediag.StatusSharingDisabled)
	}
	if got := consoleSharingState(" Enabled "); got != consolediag.SharingEnabled {
		t.Fatalf("consoleSharingState(Enabled) = %q", got)
	}
	if got := consoleSharingState("bogus"); got != consolediag.SharingDisabled {
		t.Fatalf("an unknown state must read as disabled, got %q", got)
	}
}

// The frames round-trip through WSMessage with the field names the relay
// uses (bin/lib/contributor-console-transport.js).
func TestConsoleDiagWireFormat(t *testing.T) {
	raw := `{"type":"console_diag","seq":4,"relay_start":"rs-1","entries":[{"relay_start":"rs-1","origin":"relay","stream":"stderr","seq":9,"time":"2026-12-09T12:00:00.000Z","text":"hello","task":"t1","generation":3},{"relay_start":"rs-1","origin":"launcher","stream":"stdout","seq":10,"time":"2026-12-09T12:00:01.000Z","gap":"dropped","count":5}]}`
	var msg WSMessage
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.RelayStart != "rs-1" || len(msg.ConsoleEntries) != 2 {
		t.Fatalf("decoded %+v", msg)
	}
	e := msg.ConsoleEntries[0]
	if e.Seq != 9 || e.Stream != "stderr" || e.Task != "t1" || e.Generation != 3 || e.Text != "hello" || e.Time.IsZero() {
		t.Fatalf("entry 0 = %+v", e)
	}
	if g := msg.ConsoleEntries[1]; g.Gap != consolediag.GapDropped || g.Count != 5 || g.Origin != consolediag.OriginLauncher {
		t.Fatalf("entry 1 = %+v", g)
	}
	out, err := json.Marshal(WSMessage{Type: "console_diag_ack", Seq: 4, Through: 10})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"type":"console_diag_ack","seq":4,"through":10}` {
		t.Fatalf("ack = %s", out)
	}
}

func TestConsoleTaskLedgerBounds(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	l := consoleTaskLedger{nowFn: func() time.Time { return now }}
	l.note("alice", "old", 1)
	now = now.Add(consoleTaskLedgerTTL + time.Minute)
	if task, _ := l.owns("alice", "old", 1); task {
		t.Fatal("a task older than the ledger TTL must no longer be owned")
	}
	for i := 0; i < consoleTaskLedgerPerID+10; i++ {
		now = now.Add(time.Second)
		l.note("alice", "t"+string(rune('a'+i%26))+string(rune('a'+i/26)), uint64(i+1))
	}
	if n := len(l.byID["alice"]); n > consoleTaskLedgerPerID {
		t.Fatalf("ledger holds %d tasks for one identity, want at most %d", n, consoleTaskLedgerPerID)
	}
	if task, _ := l.owns("bob", "ta", 1); task {
		t.Fatal("bob owns nothing")
	}
}
