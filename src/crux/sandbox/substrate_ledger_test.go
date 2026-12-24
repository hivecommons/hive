package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hivecommons/hive/crux/sandbox/substrateapi"
)

func writeLedger(t *testing.T, path string, entries []substrateLedgerEntry) {
	t.Helper()
	data, _ := json.Marshal(entries)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readLedger(t *testing.T, path string) []substrateLedgerEntry {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []substrateLedgerEntry
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// forgetLedger simulates a new process: the registry is per-process.
func forgetLedger(path string) {
	substrateLedgersMu.Lock()
	delete(substrateLedgers, path)
	substrateLedgersMu.Unlock()
}

func TestSubstrateReclaimsActorsFromEarlierProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "actors.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeLedger(t, path, []substrateLedgerEntry{{Atespace: "old", Name: "hive-kick-a"}, {Atespace: "hive", Name: "hive-kick-b"}})
	t.Cleanup(func() { forgetLedger(path) })

	fake := &fakeSubstrate{}
	l := newTestSubstrate(fake)
	l.Options.LedgerFile = path
	if _, err := l.Run(t.Context(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hive-kick-a", "hive-kick-b"} {
		if !slices.Contains(fake.deleted, want) || !slices.Contains(fake.deletedTemplates, want) {
			t.Fatalf("%s not reclaimed: actors %v templates %v", want, fake.deleted, fake.deletedTemplates)
		}
	}
	if got := readLedger(t, path); len(got) != 0 {
		t.Fatalf("ledger = %v, want empty after reclaim and the kick's own delete", got)
	}

	// A second kick in the same process reclaims nothing again.
	n := len(fake.deleted)
	if _, err := l.Run(t.Context(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
	if len(fake.deleted) != n+1 {
		t.Fatalf("deleted %v: second kick should delete only its own actor", fake.deleted)
	}
}

func TestSubstrateLedgerKeepsRetainedSuspendedActor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "actors.json")
	t.Cleanup(func() { forgetLedger(path) })
	fake := &fakeSubstrate{}
	l := newTestSubstrate(fake)
	l.Options.LedgerFile = path
	l.Options.SnapshotOnIdle = true
	if _, err := l.Run(t.Context(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
	got := readLedger(t, path)
	if len(got) != 1 || got[0].Atespace != "hive" {
		t.Fatalf("ledger = %v, want the suspended actor kept", got)
	}
	// A restarted process reclaims it.
	forgetLedger(path)
	fake2 := &fakeSubstrate{}
	l2 := newTestSubstrate(fake2)
	l2.Options.LedgerFile = path
	if _, err := l2.Run(t.Context(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(fake2.deleted, got[0].Name) {
		t.Fatalf("restart deleted %v, want %s", fake2.deleted, got[0].Name)
	}
}

func TestSubstrateReclaimKeepsEntryWhenDeleteFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "actors.json")
	writeLedger(t, path, []substrateLedgerEntry{{Atespace: "hive", Name: "hive-kick-stuck"}})
	t.Cleanup(func() { forgetLedger(path) })
	fake := &fakeSubstrate{deleteErr: os.ErrPermission}
	l := newTestSubstrate(fake)
	l.Options.LedgerFile = path
	if _, err := l.Run(t.Context(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range readLedger(t, path) {
		found = found || e.Name == "hive-kick-stuck"
	}
	if !found {
		t.Fatal("entry for an actor that failed to delete must stay for the next start")
	}
}

func TestSubstrateLedgerDisabledAndCorruptFile(t *testing.T) {
	if substrateLedgerFor("", nil) != nil {
		t.Fatal("empty path must disable the ledger")
	}
	var nilLedger *substrateLedger
	nilLedger.add(&substrateapi.ObjectRef{Name: "x"}, nil) // must not panic

	path := filepath.Join(t.TempDir(), "actors.json")
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetLedger(path) })
	fake := &fakeSubstrate{}
	l := newTestSubstrate(fake)
	l.Options.LedgerFile = path
	if _, err := l.Run(t.Context(), substrateTestSpec()); err != nil {
		t.Fatalf("corrupt ledger must not fail the kick: %v", err)
	}
}

func TestSubstrateLedgerEdgeCases(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	ref := &substrateapi.ObjectRef{Atespace: "hive", Name: "hive-kick-x"}

	// A ledger path that is a directory cannot be read: treated as empty.
	dir := t.TempDir()
	t.Cleanup(func() { forgetLedger(dir) })
	if l := substrateLedgerFor(dir, log); len(l.leftover) != 0 {
		t.Fatalf("unreadable ledger leftover = %v, want empty", l.leftover)
	}

	// add is idempotent and remove of an unknown ref writes nothing.
	path := filepath.Join(t.TempDir(), "actors.json")
	t.Cleanup(func() { forgetLedger(path) })
	l := substrateLedgerFor(path, log)
	if substrateLedgerFor(path, log) != l {
		t.Fatal("second lookup must return the same ledger")
	}
	l.add(ref, log)
	l.add(ref, log)
	if got := readLedger(t, path); len(got) != 1 {
		t.Fatalf("ledger = %v, want one entry after a duplicate add", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	l.remove(&substrateapi.ObjectRef{Atespace: "hive", Name: "unknown"}, log)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("removing an unknown ref rewrote the ledger: %v", err)
	}
	var nilLedger *substrateLedger
	nilLedger.remove(ref, log) // must not panic
	nilLedger.reclaim(t.Context(), nil, log)

	// Write failures are logged, not fatal: parent is a file (MkdirAll
	// fails) or the temp path is a directory (WriteFile fails).
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(file, "actors.json")
	t.Cleanup(func() { forgetLedger(bad) })
	lb := substrateLedgerFor(bad, log)
	lb.add(ref, log)
	lb.remove(ref, log)
	if len(lb.entries) != 0 {
		t.Fatalf("entries = %v, want empty after remove", lb.entries)
	}
	tmpDir := filepath.Join(t.TempDir(), "actors.json")
	if err := os.MkdirAll(tmpDir+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetLedger(tmpDir) })
	substrateLedgerFor(tmpDir, log).add(ref, log)

	// A cancelled context stops reclamation and keeps the entries.
	cpath := filepath.Join(t.TempDir(), "actors.json")
	writeLedger(t, cpath, []substrateLedgerEntry{{Atespace: "hive", Name: "a"}, {Atespace: "hive", Name: "b"}})
	t.Cleanup(func() { forgetLedger(cpath) })
	lc := substrateLedgerFor(cpath, log)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	lc.reclaim(ctx, &fakeSubstrate{}, log)
	if got := readLedger(t, cpath); len(got) != 2 {
		t.Fatalf("ledger = %v, want both entries kept after a cancelled reclaim", got)
	}
}

// A terminal cleanup whose template delete fails keeps the ledger entry: the
// actor is gone, but the template would be orphaned if the entry went with it.
func TestSubstrateLedgerKeepsEntryWhenTemplateDeleteFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "actors.json")
	t.Cleanup(func() { forgetLedger(path) })
	fake := &fakeSubstrate{deleteTemplateErr: errors.New("template stuck")}
	l := newTestSubstrate(fake)
	l.Options.LedgerFile = path
	if _, err := l.Run(t.Context(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
	if got := readLedger(t, path); len(got) != 1 || got[0].Atespace != "hive" {
		t.Fatalf("ledger = %v, want the entry kept while its template delete fails", got)
	}

	// The next start reclaims it — actor NotFound, template retried — and
	// drops the entry.
	forgetLedger(path)
	fake2 := &fakeSubstrate{}
	l2 := newTestSubstrate(fake2)
	l2.Options.LedgerFile = path
	if _, err := l2.Run(t.Context(), substrateTestSpec()); err != nil {
		t.Fatal(err)
	}
	if got := readLedger(t, path); len(got) != 0 {
		t.Fatalf("ledger = %v, want empty after the restart reclaimed the entry", got)
	}
}
