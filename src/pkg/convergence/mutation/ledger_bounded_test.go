package mutation

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// These tests pin hivecommons/hive#26208: a ledger call must cost the same on
// a hive with a long history as on a new one. Before, every call re-read the
// whole file and Released entries were kept forever, so every external write
// of the process queued behind the ledger mutex.

const boundedTTL = 10 * time.Minute

func openBounded(t *testing.T) (*Ledger, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claims.json")
	l, err := OpenLedgerScoped(path, 1, TargetWriterScope)
	if err != nil {
		t.Fatalf("OpenLedgerScoped: %v", err)
	}
	return l, path
}

func boundedClaim(n int) Claim {
	return TaskClaim("acme/widgets", fmt.Sprintf("acme/widgets#status-create/%d", n))
}

// cycle runs the calls one external write makes: Acquire, two epoch checks,
// Release.
func cycle(t *testing.T, l *Ledger, c Claim, now time.Time) Entry {
	t.Helper()
	e, err := l.Acquire(c, "hive", boundedTTL, now)
	if err != nil {
		t.Fatalf("Acquire %s: %v", c.Key(), err)
	}
	for i := 0; i < 2; i++ {
		if err := l.ValidateEpoch(c.Key(), e.Epoch, now); err != nil {
			t.Fatalf("ValidateEpoch %s: %v", c.Key(), err)
		}
	}
	if _, err := l.Release(c.Key(), e.Epoch, now); err != nil {
		t.Fatalf("Release %s: %v", c.Key(), err)
	}
	return e
}

func readPersisted(t *testing.T, path string) persistedLedger {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading ledger: %v", err)
	}
	var p persistedLedger
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatalf("parsing ledger: %v", err)
	}
	return p
}

// A ledger that is the only writer of its file never re-reads it: memory
// already is the file.
func TestLedgerBounded_UnchangedFileIsNotReread(t *testing.T) {
	l, _ := openBounded(t)
	now := time.Now()
	for n := 1; n <= 40; n++ {
		cycle(t, l, boundedClaim(n), now)
	}
	if _, ok := l.Get(boundedClaim(1).Key()); !ok {
		t.Fatal("a just-released entry must still be readable")
	}
	if got := l.Stats().Reloads; got != 0 {
		t.Fatalf("a sole writer re-read its own file %d times, want 0", got)
	}
}

// Another handle on the same file is another process as far as the ledger is
// concerned: its write must be seen by the very next call, or two owners could
// hold one claim.
func TestLedgerBounded_AnotherWritersChangeIsSeen(t *testing.T) {
	a, path := openBounded(t)
	now := time.Now()
	cycle(t, a, boundedClaim(1), now)

	b, err := OpenLedgerScoped(path, 1, TargetWriterScope)
	if err != nil {
		t.Fatalf("second handle: %v", err)
	}
	held, err := b.Acquire(boundedClaim(2), "other", boundedTTL, now)
	if err != nil {
		t.Fatalf("second handle Acquire: %v", err)
	}

	if _, err := a.Acquire(boundedClaim(2), "hive", boundedTTL, now); !errors.Is(err, ErrClaimHeld) {
		t.Fatalf("the first handle must see the other writer's hold, got %v", err)
	}
	if got := a.Stats().Reloads; got != 1 {
		t.Fatalf("reloads = %d, want exactly 1 for the one foreign write", got)
	}
	if err := a.ValidateEpoch(boundedClaim(2).Key(), held.Epoch, now); err != nil {
		t.Fatalf("the foreign hold must validate through the first handle: %v", err)
	}
	if got := a.Stats().Reloads; got != 1 {
		t.Fatalf("an unchanged file was re-read again: reloads = %d", got)
	}
}

// A file rewritten in place (same inode) by something that does not rename is
// still noticed, through its size or modification time.
func TestLedgerBounded_InPlaceRewriteIsSeen(t *testing.T) {
	l, path := openBounded(t)
	now := time.Now()
	cycle(t, l, boundedClaim(1), now)
	p := readPersisted(t, path)
	p.Entries = append(p.Entries, Entry{Claim: boundedClaim(9), Holder: "other", Epoch: 4, State: StateActiveMutation,
		AcquiredAt: now, ExpiresAt: now.Add(boundedTTL)})
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, ledgerFileMode); err != nil {
		t.Fatal(err)
	}
	if err := l.ValidateEpoch(boundedClaim(9).Key(), 4, now); err != nil {
		t.Fatalf("an in-place rewrite must be re-read: %v", err)
	}
}

// Released entries past retention leave the file, and the key's next epoch is
// still strictly higher than any it carried: the stale owner stays fenced.
func TestLedgerBounded_PrunedKeyKeepsItsEpochHistory(t *testing.T) {
	l, path := openBounded(t)
	old := time.Now().Add(-3 * time.Hour)
	hot := boundedClaim(7)
	var last Entry
	for i := 0; i < 3; i++ {
		last = cycle(t, l, hot, old)
	}
	if last.Epoch != 3 {
		t.Fatalf("epoch after three holds = %d, want 3", last.Epoch)
	}

	now := time.Now()
	cycle(t, l, boundedClaim(8), now)
	if _, ok := l.Get(hot.Key()); ok {
		t.Fatal("a Released entry three hours past its window must be pruned")
	}
	if got := readPersisted(t, path); got.EpochFloor != 3 || len(got.Entries) != 1 {
		t.Fatalf("persisted floor = %d with %d entries, want floor 3 and only the live key", got.EpochFloor, len(got.Entries))
	}
	if err := l.ValidateEpoch(hot.Key(), last.Epoch, now); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("the pruned key's old epoch must stay fenced, got %v", err)
	}

	// The floor is durable: a fresh handle (a restart) hands out a higher
	// epoch for the pruned key, never 1 again.
	reopened, err := OpenLedgerScoped(path, 1, TargetWriterScope)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	again, err := reopened.Acquire(hot, "hive", boundedTTL, now)
	if err != nil {
		t.Fatalf("reacquire pruned key: %v", err)
	}
	if again.Epoch <= last.Epoch {
		t.Fatalf("reacquired epoch %d is not above the pruned epoch %d", again.Epoch, last.Epoch)
	}
	if err := reopened.ValidateEpoch(hot.Key(), last.Epoch, now); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("the stale owner's epoch must not validate after reacquisition, got %v", err)
	}
}

// Retention is measured on Released entries only: a hold whose window lapsed
// (reconciled to Waiting) and a live hold still fence or own, however old.
func TestLedgerBounded_ActiveAndWaitingAreNeverPruned(t *testing.T) {
	l, _ := openBounded(t)
	old := time.Now().Add(-3 * time.Hour)
	lapsed, live := boundedClaim(1), boundedClaim(2)
	if _, err := l.Acquire(lapsed, "hive", boundedTTL, old); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := l.Acquire(live, "hive", 24*time.Hour, old); err != nil {
		t.Fatal(err)
	}
	cycle(t, l, boundedClaim(3), now)

	if e, ok := l.Get(lapsed.Key()); !ok || e.State != StateWaiting {
		t.Fatalf("a lapsed hold must be kept as Waiting, got %+v present=%t", e, ok)
	}
	if e, ok := l.Get(live.Key()); !ok || e.State != StateActiveMutation {
		t.Fatalf("a live hold must be kept, got %+v present=%t", e, ok)
	}
	if got := l.Stats().Pruned; got != 0 {
		t.Fatalf("pruned %d entries, want 0", got)
	}
}

// The entry cap evicts the oldest Released entries first and raises the floor
// to what they carried, inside the retention window too.
func TestLedgerBounded_EntryCapEvictsOldestReleased(t *testing.T) {
	l, path := openBounded(t)
	l.maxEntries = 3
	base := time.Now().Add(-30 * time.Minute)
	cycle(t, l, boundedClaim(1), base)
	cycle(t, l, boundedClaim(1), base)
	for n := 2; n <= 6; n++ {
		cycle(t, l, boundedClaim(n), base.Add(time.Duration(n)*time.Minute))
	}
	got := readPersisted(t, path)
	if len(got.Entries) != 3 {
		t.Fatalf("entries = %d, want the cap of 3", len(got.Entries))
	}
	for _, e := range got.Entries {
		if e.Claim.Key() == boundedClaim(1).Key() || e.Claim.Key() == boundedClaim(2).Key() {
			t.Fatalf("the oldest released entry %s survived the cap", e.Claim.Key())
		}
	}
	if got.EpochFloor != 2 {
		t.Fatalf("floor = %d, want 2 (the evicted key reached epoch 2)", got.EpochFloor)
	}
	e, err := l.Acquire(boundedClaim(1), "hive", boundedTTL, time.Now())
	if err != nil || e.Epoch != 3 {
		t.Fatalf("evicted key reacquired at epoch %d (%v), want 3", e.Epoch, err)
	}
}

// A long history costs one read: the first transition shrinks the file to the
// live entries and later writes never re-read it.
func TestLedgerBounded_LongHistoryIsShedOnFirstWrite(t *testing.T) {
	const history = 20000
	path := filepath.Join(t.TempDir(), "claims.json")
	old := time.Now().Add(-48 * time.Hour)
	p := persistedLedger{Version: ledgerFormatVersion}
	for n := 1; n <= history; n++ {
		p.Entries = append(p.Entries, Entry{Claim: boundedClaim(n), Holder: "hive", Epoch: uint64(1 + n%5), State: StateReleased,
			AcquiredAt: old, ExpiresAt: old.Add(boundedTTL)})
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, ledgerFileMode); err != nil {
		t.Fatal(err)
	}
	before := int64(len(data))

	l, err := OpenLedgerScoped(path, 1, TargetWriterScope)
	if err != nil {
		t.Fatalf("OpenLedgerScoped: %v", err)
	}
	now := time.Now()
	for n := 1; n <= 250; n++ {
		cycle(t, l, boundedClaim(history+n), now)
	}
	st := l.Stats()
	if st.Entries != 250 || st.Pruned != history {
		t.Fatalf("entries = %d pruned = %d, want 250 live and all %d old ones pruned", st.Entries, st.Pruned, history)
	}
	if st.EpochFloor != 5 {
		t.Fatalf("floor = %d, want 5 (the highest pruned epoch)", st.EpochFloor)
	}
	if st.Reloads != 0 {
		t.Fatalf("reloads = %d, want 0", st.Reloads)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() >= before/10 {
		t.Fatalf("ledger file is %d bytes after pruning, was %d", fi.Size(), before)
	}
}

// A persist that fails must leave the pruned entries and the floor exactly as
// they were: memory may never forget what the disk still holds.
func TestLedgerBounded_FailedPersistUndoesThePrune(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "claims.json")
	l, err := OpenLedgerScoped(path, 1, TargetWriterScope)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	stale := boundedClaim(1)
	cycle(t, l, stale, old)

	restore := breakPersistence(t, dir)
	if _, err := l.Acquire(boundedClaim(2), "hive", boundedTTL, time.Now()); err == nil {
		t.Fatal("Acquire must fail when the durable write fails")
	}
	restore()
	if st := l.Stats(); st.EpochFloor != 0 || st.Pruned != 0 {
		t.Fatalf("a failed persist left floor %d and %d pruned, want 0 and 0", st.EpochFloor, st.Pruned)
	}
	if e, ok := l.Get(stale.Key()); !ok || e.Epoch != 1 {
		t.Fatalf("the entry the failed persist pruned must be back, got %+v present=%t", e, ok)
	}
}

// Stats reports a caller queued on the ledger without joining the queue.
func TestLedgerBounded_StatsCountsWaitersWithoutBlocking(t *testing.T) {
	l, _ := openBounded(t)
	now := time.Now()
	cycle(t, l, boundedClaim(1), now)
	if st := l.Stats(); st.Entries != 1 || st.Waiters != 0 || st.Slow {
		t.Fatalf("idle stats = %+v", st)
	}

	l.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Get(boundedClaim(1).Key())
	}()
	deadline := time.Now().Add(5 * time.Second)
	for l.Stats().Waiters != 1 {
		if time.Now().After(deadline) {
			l.mu.Unlock()
			t.Fatal("the queued call never showed as a waiter")
		}
		time.Sleep(time.Millisecond)
	}
	if got := l.Stats().Entries; got != -1 {
		l.mu.Unlock()
		t.Fatalf("entries while the ledger is held = %d, want -1 (unknown, not blocked)", got)
	}
	l.mu.Unlock()
	<-done
	if got := l.Stats().Waiters; got != 0 {
		t.Fatalf("waiters after the call returned = %d", got)
	}
	var nilLedger *Ledger
	if got := nilLedger.Stats(); got != (LedgerStats{}) {
		t.Fatalf("nil ledger stats = %+v", got)
	}
}

// A call that takes ledgerSlowCall or longer marks the ledger slow, which is
// what the health surface reads.
func TestLedgerBounded_SlowCallIsReported(t *testing.T) {
	l, _ := openBounded(t)
	l.lastCall.Store(ledgerSlowCall.Milliseconds())
	if !l.Stats().Slow {
		t.Fatal("a call at the slow threshold must report slow")
	}
	l.lastCall.Store(ledgerSlowCall.Milliseconds() - 1)
	if l.Stats().Slow {
		t.Fatal("a call under the slow threshold must not report slow")
	}
}
