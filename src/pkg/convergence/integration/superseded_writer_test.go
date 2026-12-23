package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/filelock"
)

// These tests produce the case a lock takeover cannot rule out: writer A
// confirms its lock file is still the current one, is stopped, is judged gone
// and replaced, writer B takes the new lock and writes, and then A resumes
// and performs the write it had already decided on. The stop is a hook at
// exactly that point, so the interleaving is the same on every run. Each test
// then replays the journal from disk the way a starting hive does and
// compares it with what the surviving writer B holds in memory.

// frozenWriter builds a journal with one intent and the writer A that will be
// stopped.
func frozenWriter(t *testing.T) (a *Store, path string) {
	t.Helper()
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path = filepath.Join(t.TempDir(), "ledger.jsonl")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, a, testIntent(1))
	return a, path
}

// stopAt runs during once, the first time writer a reaches the named point.
func stopAt(t *testing.T, a *Store, point string, during func()) {
	t.Helper()
	done := false
	journalWriteHook = func(s *Store, op string) {
		if s == a && op == point && !done {
			done = true
			during()
		}
	}
	t.Cleanup(func() { journalWriteHook = nil })
}

// takeOver is writer B arriving while A holds the lock and is stopped: it
// waits out the lock, judges it stale through the production path
// (filelock.TakeOverStale), replaces it, and opens the journal.
func takeOver(t *testing.T, path string) *Store {
	t.Helper()
	lockStaleNanos.Store(int64(time.Nanosecond))
	b, err := Open(path)
	lockStaleNanos.Store(int64(time.Hour))
	if err != nil {
		t.Fatalf("writer B could not take the journal over: %v", err)
	}
	if status := b.JournalStatus(); status.LockGeneration != 2 {
		t.Fatalf("writer B must hold the next lock generation, got %+v", status)
	}
	return b
}

// canonical is a store's folded state in a form two stores can be compared
// by: the snapshot with every list sorted.
func canonical(t *testing.T, s *Store) string {
	t.Helper()
	snapshot := s.Snapshot(epoch)
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var lists map[string]json.RawMessage
	if err := json.Unmarshal(raw, &lists); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(lists))
	for key := range lists {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out strings.Builder
	for _, key := range keys {
		var items []json.RawMessage
		if json.Unmarshal(lists[key], &items) != nil {
			out.WriteString(key + "=" + string(lists[key]) + "\n")
			continue
		}
		rows := make([]string, 0, len(items))
		for _, item := range items {
			rows = append(rows, string(item))
		}
		sort.Strings(rows)
		out.WriteString(key + "=" + strings.Join(rows, ",") + "\n")
	}
	return out.String()
}

func intentKeys(s *Store) []string {
	keys := []string{}
	for _, intent := range s.Intents() {
		keys = append(keys, intent.Key)
	}
	sort.Strings(keys)
	return keys
}

// replayFromDisk opens the journal as a starting hive does.
func replayFromDisk(t *testing.T, path string) *Store {
	t.Helper()
	fresh, err := Open(path)
	if err != nil {
		t.Fatalf("replay from disk failed: %v", err)
	}
	return fresh
}

func wantIntents(t *testing.T, what string, s *Store, want ...int) {
	t.Helper()
	keys := []string{}
	for _, n := range want {
		keys = append(keys, testIntent(n).Key)
	}
	sort.Strings(keys)
	if got := intentKeys(s); strings.Join(got, " ") != strings.Join(keys, " ") {
		t.Fatalf("%s folded %v, want %v", what, got, keys)
	}
}

// archiveOf returns the file the journal was before writer B rewrote it: the
// one writer A still has open.
func archiveOf(t *testing.T, path string) string {
	t.Helper()
	matches, _ := filepath.Glob(path + ".*.archive")
	if len(matches) != 1 {
		t.Fatalf("want exactly one archived journal, got %v", matches)
	}
	return matches[0]
}

// A appends a complete record after B's records. The record lands in the file
// that was the journal, not in the journal; A is told its write was not
// recorded; replay folds B's records and not A's; B's memory equals the
// replay; and A, on its next call, drops what it had folded and converges.
func TestSupersededWriterAppendCannotReachTheNewJournal(t *testing.T) {
	a, path := frozenWriter(t)
	var b *Store
	stopAt(t, a, "append", func() {
		b = takeOver(t, path)
		for _, n := range []int{2, 3} {
			if err := b.EnsureIntent(testIntent(n)); err != nil {
				t.Fatalf("writer B append: %v", err)
			}
		}
	})
	err := a.EnsureIntent(testIntent(4))
	if !errors.Is(err, errWriterLockReplaced) {
		t.Fatalf("writer A's overtaken append = %v, want it reported as not recorded", err)
	}
	if _, folded := a.Intent(testIntent(4).Key); folded {
		t.Fatal("writer A must not fold a record it was told is not recorded")
	}

	journal, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(journal, []byte(testIntent(4).Key)) {
		t.Fatal("writer A's record reached the journal writer B is using")
	}
	archived, readErr := os.ReadFile(archiveOf(t, path))
	if readErr != nil || !bytes.Contains(archived, []byte(testIntent(4).Key)) {
		t.Fatalf("writer A's record must sit in the archived journal for audit: %v", readErr)
	}

	fresh := replayFromDisk(t, path)
	wantIntents(t, "replay from disk", fresh, 1, 2, 3)
	if status := fresh.JournalStatus(); status.SupersededRecords != 0 || status.SupersededHead || status.Warning != "" {
		t.Fatalf("the journal itself is clean, replay must report nothing: %+v", status)
	}
	if canonical(t, b) != canonical(t, fresh) {
		t.Fatalf("writer B's memory differs from the replay:\n%s\n--\n%s", canonical(t, b), canonical(t, fresh))
	}

	// A's next call: the lock generation changed, so it replays from the
	// start, and its write is now an ordinary one.
	if err := a.EnsureIntent(testIntent(4)); err != nil {
		t.Fatalf("writer A's write after it converged: %v", err)
	}
	if err := b.EnsureIntent(testIntent(5)); err != nil {
		t.Fatalf("writer B's write after A's: %v", err)
	}
	fresh = replayFromDisk(t, path)
	wantIntents(t, "replay from disk", fresh, 1, 2, 3, 4, 5)
	wantIntents(t, "writer B", b, 1, 2, 3, 4, 5)
	if err := a.EnsureIntent(testIntent(5)); err != nil {
		t.Fatal(err)
	}
	if canonical(t, a) != canonical(t, fresh) || canonical(t, b) != canonical(t, fresh) {
		t.Fatal("both writers must converge on what the replay produces")
	}
}

// A's write is not a clean append: on a volume whose append is not atomic
// across clients it can land in the middle of a record, or on top of one, at
// the offset A believed was the end. Whatever A's open file receives, it is
// the file that was the journal: the new journal is untouched and replays.
func TestSupersededWriterTornWritesStayInTheOldFile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, old string, believedEnd int64)
	}{
		{"mid-record", func(t *testing.T, old string, believedEnd int64) {
			writeAt(t, old, believedEnd/2, []byte(`{"version":1,"id":"torn`))
		}},
		{"same offset as the end it believed", func(t *testing.T, old string, believedEnd int64) {
			writeAt(t, old, believedEnd, []byte("{\"torn\":\n\x00\x00garbage"))
		}},
		{"over the first record", func(t *testing.T, old string, _ int64) {
			writeAt(t, old, 0, []byte("not a record at all\n"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, path := frozenWriter(t)
			var b *Store
			believedEnd := a.offset
			stopAt(t, a, "append", func() {
				b = takeOver(t, path)
				for _, n := range []int{2, 3} {
					if err := b.EnsureIntent(testIntent(n)); err != nil {
						t.Fatalf("writer B append: %v", err)
					}
				}
				// What A's client writes into the file A has open.
				tc.damage(t, archiveOf(t, path), believedEnd)
			})
			if err := a.EnsureIntent(testIntent(4)); !errors.Is(err, errWriterLockReplaced) {
				t.Fatalf("writer A's overtaken append = %v, want it reported as not recorded", err)
			}
			fresh := replayFromDisk(t, path)
			wantIntents(t, "replay from disk", fresh, 1, 2, 3)
			if canonical(t, b) != canonical(t, fresh) {
				t.Fatal("writer B's memory differs from the replay")
			}
			if err := b.EnsureIntent(testIntent(5)); err != nil {
				t.Fatalf("writer B must keep writing: %v", err)
			}
			if err := a.EnsureIntent(testIntent(6)); err != nil {
				t.Fatalf("writer A must converge and write: %v", err)
			}
			wantIntents(t, "replay from disk", replayFromDisk(t, path), 1, 2, 3, 5, 6)
		})
	}
}

func writeAt(t *testing.T, path string, offset int64, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(b, offset); err != nil {
		t.Fatal(err)
	}
}

// A is stopped at the start of a compaction. When it resumes, the journal
// path no longer holds the file it folded, and it gives up without touching
// anything: no stale checkpoint, B's records intact.
func TestSupersededWriterCompactionIsRefusedWhenTheJournalChanged(t *testing.T) {
	a, path := frozenWriter(t)
	var b *Store
	stopAt(t, a, "compact", func() {
		b = takeOver(t, path)
		for _, n := range []int{2, 3} {
			if err := b.EnsureIntent(testIntent(n)); err != nil {
				t.Fatalf("writer B append: %v", err)
			}
		}
	})
	before := func() []byte {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	a.mu.Lock()
	unlock, err := a.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	compactErr := a.compactLocked()
	unlock()
	a.mu.Unlock()
	if !errors.Is(compactErr, errJournalReplaced) {
		t.Fatalf("writer A's overtaken compaction = %v, want errJournalReplaced", compactErr)
	}
	journal := before()
	if !bytes.Contains(journal, []byte(testIntent(3).Key)) {
		t.Fatal("writer B's records must still be in the journal")
	}
	if left := compactTemps(t, path); len(left) != 0 {
		t.Fatalf("a refused compaction must not leave its temp file: %v", left)
	}
	fresh := replayFromDisk(t, path)
	wantIntents(t, "replay from disk", fresh, 1, 2, 3)
	if canonical(t, b) != canonical(t, fresh) {
		t.Fatal("writer B's memory differs from the replay")
	}
}

// A is stopped at the last possible point of a compaction: every check has
// passed and only the rename over the journal path is left. That rename
// cannot be made conditional, so it lands, and the journal path then holds
// A's stale checkpoint without B's records. The journal B wrote is still on
// disk under its generation's live link: replay folds that, reports the
// path as superseded, and the next writer of the current generation rewrites
// the path. Nothing B recorded is lost.
func TestSupersededWriterCompactionRenameIsOutlivedByTheLiveLink(t *testing.T) {
	a, path := frozenWriter(t)
	var b *Store
	stopAt(t, a, "compact-rename", func() {
		b = takeOver(t, path)
		for _, n := range []int{2, 3} {
			if err := b.EnsureIntent(testIntent(n)); err != nil {
				t.Fatalf("writer B append: %v", err)
			}
		}
	})
	a.mu.Lock()
	unlock, err := a.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	compactErr := a.compactLocked()
	unlock()
	a.mu.Unlock()
	if !errors.Is(compactErr, errWriterLockReplaced) {
		t.Fatalf("writer A's overtaken compaction = %v, want errWriterLockReplaced after its rename", compactErr)
	}
	journal, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(journal, []byte(testIntent(2).Key)) {
		t.Fatal("test premise: the stale checkpoint must have replaced the journal path")
	}

	// Replay from disk: B's journal is found under its live link.
	fresh := replayFromDisk(t, path)
	wantIntents(t, "replay from disk", fresh, 1, 2, 3)
	status := fresh.JournalStatus()
	// replayFromDisk opened under the current generation, so it has already
	// rewritten the path; what it saw is in its counters.
	if status.SupersededRecords == 0 {
		t.Fatalf("replay must report the stale checkpoint it skipped: %+v", status)
	}
	if status.SupersededHead {
		t.Fatalf("a writer of the current generation must rewrite the journal path: %+v", status)
	}
	if canonical(t, b) != canonical(t, fresh) {
		t.Fatalf("writer B's memory differs from the replay:\n%s\n--\n%s", canonical(t, b), canonical(t, fresh))
	}
	repaired, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Contains(repaired, []byte(testIntent(3).Key)) {
		t.Fatalf("the rewritten journal path must hold writer B's records again: %v", readErr)
	}

	// B, which was running all along, sees the path changed, replays, and
	// writes; a second replay is clean and equal.
	if err := b.EnsureIntent(testIntent(5)); err != nil {
		t.Fatalf("writer B after the stale rename: %v", err)
	}
	again := replayFromDisk(t, path)
	wantIntents(t, "second replay", again, 1, 2, 3, 5)
	if status := again.JournalStatus(); status.SupersededRecords != 0 || status.SupersededHead || status.Warning != "" {
		t.Fatalf("after the rewrite the journal is clean: %+v", status)
	}
	if canonical(t, b) != canonical(t, again) {
		t.Fatal("writer B's memory differs from the second replay")
	}
	// A converges too.
	if err := a.EnsureIntent(testIntent(6)); err != nil {
		t.Fatalf("writer A after it converged: %v", err)
	}
	wantIntents(t, "writer A", a, 1, 2, 3, 5, 6)
}

// The replay that finds the journal path superseded, read without the lock
// being held by a current writer first: the state comes from the live link,
// the path's content is counted and skipped, and an append is refused until
// the path is rewritten.
func TestReplayPrefersTheLiveLinkOverASupersededJournalPath(t *testing.T) {
	a, path := frozenWriter(t)
	var b *Store
	stopAt(t, a, "compact-rename", func() {
		b = takeOver(t, path)
		if err := b.EnsureIntent(testIntent(2)); err != nil {
			t.Fatal(err)
		}
	})
	a.mu.Lock()
	unlock, err := a.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	_ = a.compactLocked()
	unlock()
	a.mu.Unlock()

	// A bare replay, as catchUp does it, before any rewrite.
	probe := &Store{path: path}
	probe.reset()
	if err := probe.catchUp(); err != nil {
		t.Fatalf("replay of a superseded path: %v", err)
	}
	wantIntents(t, "replay", probe, 1, 2)
	status := probe.JournalStatus()
	if !status.SupersededHead || status.SupersededRecords != 1 || !strings.Contains(status.Warning, "live link") {
		t.Fatalf("replay must report the superseded path: %+v", status)
	}
	second := testIntent(9)
	if err := probe.appendLocked(Event{Version: SchemaVersion, ID: "intent/9", At: second.ObservedAt, Intent: &second}); err == nil ||
		!strings.Contains(err.Error(), "has not been rewritten") {
		t.Fatalf("append onto a superseded path = %v, want a refusal", err)
	}
	// Records a replaced writer goes on to append to that path are skipped.
	stray, _ := json.Marshal(Event{Version: SchemaVersion, ID: "intent/stray", At: second.ObservedAt, Intent: &second})
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(stray, '\n')); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := probe.catchUp(); err != nil {
		t.Fatal(err)
	}
	wantIntents(t, "replay after a stray append", probe, 1, 2)
	if got := probe.JournalStatus().SupersededRecords; got != 2 {
		t.Fatalf("superseded records = %d, want 2", got)
	}
	// A live link whose head generation is not above the path's is not
	// preferred, and a name that carries no generation is ignored.
	if err := os.Remove(probe.liveLinkPath(2)); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(probe.liveLinkPath(1), current[:bytes.IndexByte(current, '\n')+1], 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+liveLinkInfix+"x", nil, 0600); err != nil {
		t.Fatal(err)
	}
	plain := &Store{path: path}
	plain.reset()
	if err := plain.catchUp(); err != nil {
		t.Fatal(err)
	}
	if plain.supersededHead {
		t.Fatal("a live link with a head generation not above the path's must not replace it")
	}
	_ = b
}

// If, against the reasoning above, a replaced writer's complete record does
// reach the journal the new writer uses, its position gives it away: it was
// written for a different journal file or a different offset. Replay counts
// and skips it, in the running writer and from disk alike, and a record with
// no position (written before positions existed) is still folded.
func TestReplaySkipsARecordWrittenForAnotherPosition(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, b, testIntent(1))
	appendRaw := func(e Event) {
		t.Helper()
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	event := func(n int, pos *RecordPosition) Event {
		intent := testIntent(n)
		return Event{Version: SchemaVersion, ID: "intent/" + intent.Key, At: intent.ObservedAt, Intent: &intent, Pos: pos}
	}
	size := func() int64 {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	appendRaw(event(2, &RecordPosition{Base: "", Offset: 0}))                  // stale offset
	appendRaw(event(3, &RecordPosition{Base: "checkpoint/x", Offset: size()})) // another journal file
	appendRaw(event(4, nil))                                                   // no position: legacy
	appendRaw(event(5, &RecordPosition{Base: "", Offset: size()}))             // where it sits

	if err := b.EnsureIntent(testIntent(6)); err != nil {
		t.Fatalf("the running writer must replay past the misplaced records: %v", err)
	}
	wantIntents(t, "running writer", b, 1, 4, 5, 6)
	if status := b.JournalStatus(); status.SupersededRecords != 2 || !strings.Contains(status.Warning, "not folded") {
		t.Fatalf("running writer status = %+v, want 2 superseded records reported", status)
	}
	fresh := replayFromDisk(t, path)
	wantIntents(t, "replay from disk", fresh, 1, 4, 5, 6)
	if fresh.JournalStatus().SupersededRecords != 2 {
		t.Fatalf("replay status = %+v", fresh.JournalStatus())
	}
	if canonical(t, b) != canonical(t, fresh) {
		t.Fatal("the running writer's memory differs from the replay")
	}
	// A misplaced record that contradicts a folded one must not fail the
	// replay either: it is skipped before it is validated.
	conflict := testIntent(1)
	conflict.Plan = "another-plan"
	appendRaw(Event{Version: SchemaVersion, ID: "intent/" + conflict.Key + "/1", At: conflict.ObservedAt, Intent: &conflict,
		Pos: &RecordPosition{Base: "", Offset: 0}})
	wantIntents(t, "replay with a contradicting misplaced record", replayFromDisk(t, path), 1, 4, 5, 6)
}

// The position is not part of an event's identity: the same event appended
// again after a replay is recognized, not refused as a reused identity, and
// what replay hands to the state carries no position.
func TestRecordPositionIsNotPartOfTheEvent(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	change := Event{Version: SchemaVersion, ID: "member/d1", At: epoch, Reason: "push", MemberChange: &MemberChange{Repo: "o/r", PR: 1, Head: strings.Repeat("a", 40)}}
	if err := s.Append(change); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !bytes.Contains(raw, []byte(`"pos":{"base":"","offset":0}`)) {
		t.Fatalf("an appended record must carry its position: %s", raw)
	}
	fresh := replayFromDisk(t, path)
	if err := fresh.Append(change); err != nil {
		t.Fatalf("re-appending a recorded event after replay = %v, want it recognized", err)
	}
	for _, stored := range fresh.memberChanges {
		if stored.Pos != nil {
			t.Fatal("a replayed event must be applied without its position")
		}
	}
	if eventDigest(change) != eventDigest(Event{Version: change.Version, ID: change.ID, At: change.At, Reason: change.Reason, MemberChange: change.MemberChange, Pos: &RecordPosition{Offset: 7}}) {
		t.Fatal("the digest must not depend on the position")
	}
}

// A torn write that does reach the journal itself is not guessed at: replay
// refuses the journal, as it refuses any damaged journal. This is the stated
// limit, and it takes a replaced writer whose open file is the new journal,
// which the write order above rules out.
func TestReplayStillRefusesADamagedJournal(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, s, testIntent(1))
	putIntent(t, s, testIntent(2))
	writeAt(t, path, 40, []byte("\x00torn\x00"))
	if _, err := Open(path); err == nil {
		t.Fatal("a journal with a torn record must be refused, not folded")
	}
	if err := s.EnsureIntent(testIntent(1)); err != nil {
		t.Fatalf("a recorded intent is still answered from memory: %v", err)
	}
}

// The first holder after a takeover may die before it rewrites the journal.
// The mark stays in the lock file, and the next holder does the rewrite.
func TestTakeoverRewriteIsDoneByWhoeverHoldsTheLockNext(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, s, testIntent(1))
	lock, err := os.OpenFile(path+".lock", os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := filelock.WriteOwner(lock, filelock.Owner{Generation: 5, TakenOver: true}); err != nil {
		t.Fatal(err)
	}
	next := replayFromDisk(t, path)
	if owner := filelock.ReadOwner(lock); owner.Generation != 5 || owner.TakenOver {
		t.Fatalf("lock record after the rewrite = %+v, want generation 5 with the mark cleared", owner)
	}
	if headGeneration(path) != 5 || next.JournalStatus().LastCompaction == nil {
		t.Fatalf("the journal must have been rewritten under generation 5: head=%d", headGeneration(path))
	}
	wantIntents(t, "next holder", next, 1)
	// The store that held generation 1 notices the change and replays.
	if err := s.EnsureIntent(testIntent(2)); err != nil {
		t.Fatal(err)
	}
	if s.lockGen != 5 {
		t.Fatalf("the earlier holder must adopt the new generation, has %d", s.lockGen)
	}
	// A lock file put back from an older copy starts above the journal's
	// generation and is treated as a change of hands.
	if err := filelock.WriteOwner(lock, filelock.Owner{Generation: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureIntent(testIntent(3)); err != nil {
		t.Fatal(err)
	}
	if owner := filelock.ReadOwner(lock); owner.Generation != 6 || headGeneration(path) != 6 {
		t.Fatalf("an older lock generation must be raised above the journal's: lock=%+v head=%d", owner, headGeneration(path))
	}
	// A removed lock file gets the generation after the journal's, and the
	// journal is rewritten under it: a journal that has a head generation
	// always has the lock's before anything is appended.
	if err := os.Remove(path + ".lock"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureIntent(testIntent(4)); err != nil {
		t.Fatal(err)
	}
	if s.lockGen != 7 || headGeneration(path) != 7 {
		t.Fatalf("a new lock file must take generation 7 and the journal follow: lock=%d head=%d", s.lockGen, headGeneration(path))
	}
	wantIntents(t, "after all of it", replayFromDisk(t, path), 1, 2, 3, 4)
}

func TestSetLockTimingKeepsDefaultsAndEnforcesTheMinimum(t *testing.T) {
	shortWriterLock(t, config.DefaultIntegrationLockWait, config.DefaultIntegrationLockStaleAfter)
	SetLockTiming(0, -time.Second)
	if writerLockWait() != config.DefaultIntegrationLockWait || writerLockStaleAfter() != config.DefaultIntegrationLockStaleAfter {
		t.Fatalf("values that are not positive must keep the settings: %s %s", writerLockWait(), writerLockStaleAfter())
	}
	SetLockTiming(5*time.Second, 10*time.Minute)
	if writerLockWait() != 5*time.Second || writerLockStaleAfter() != 10*time.Minute {
		t.Fatalf("configured values not applied: %s %s", writerLockWait(), writerLockStaleAfter())
	}
	SetLockTiming(time.Second, time.Second)
	if writerLockWait() != time.Second || writerLockStaleAfter() != config.MinIntegrationLockStaleAfter {
		t.Fatalf("a stale threshold below the minimum must be raised to it: %s", writerLockStaleAfter())
	}
	SetLockTiming(time.Second, config.MinIntegrationLockStaleAfter)
	if writerLockStaleAfter() != config.MinIntegrationLockStaleAfter {
		t.Fatalf("the minimum itself must be accepted: %s", writerLockStaleAfter())
	}
}

// The defaults a process starts with are the configuration's defaults.
func TestLockTimingStartsAtTheConfiguredDefaults(t *testing.T) {
	if writerLockWait() != config.DefaultIntegrationLockWait || writerLockStaleAfter() != config.DefaultIntegrationLockStaleAfter {
		t.Fatalf("lock timing = %s %s, want the configuration defaults", writerLockWait(), writerLockStaleAfter())
	}
}

// A rewrite after a takeover that cannot be completed fails the call and
// leaves the mark in the lock file, so nothing is appended to a journal the
// replaced writer may still have open, and the next call tries again.
func TestTakeoverRewriteFailureRefusesTheWriteAndIsRetried(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, s, testIntent(1))
	lock, err := os.OpenFile(path+".lock", os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := filelock.WriteOwner(lock, filelock.Owner{Generation: 3, TakenOver: true}); err != nil {
		t.Fatal(err)
	}
	size := func() int64 {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}

	// The checkpoint cannot be written.
	before := size()
	restore := installFaults(&faultPlan{op: "write", n: 1, calls: map[string]int{}})
	err = s.EnsureIntent(testIntent(2))
	restore()
	if err == nil || !strings.Contains(err.Error(), "could not be rewritten after its lock changed hands") {
		t.Fatalf("write with a failing rewrite = %v, want the rewrite failure", err)
	}
	if owner := filelock.ReadOwner(lock); !owner.TakenOver || size() != before {
		t.Fatalf("a failed rewrite must keep the mark and append nothing: %+v size %d -> %d", owner, before, size())
	}
	if left := compactTemps(t, path); len(left) != 0 {
		t.Fatalf("a failed rewrite must not leave its temp file: %v", left)
	}

	// The live link cannot be made.
	if err := os.MkdirAll(filepath.Join(s.liveLinkPath(3), "blocker"), 0700); err != nil {
		t.Fatal(err)
	}
	err = s.EnsureIntent(testIntent(2))
	if err == nil || !strings.Contains(err.Error(), "linking integration journal checkpoint") {
		t.Fatalf("write with a failing live link = %v, want the link failure", err)
	}
	if left := compactTemps(t, path); len(left) != 0 {
		t.Fatalf("a failed rewrite must not leave its temp file: %v", left)
	}
	if err := os.RemoveAll(s.liveLinkPath(3)); err != nil {
		t.Fatal(err)
	}

	// The final rename fails: the live link made for it must not stay.
	restore = installFaults(&faultPlan{op: "rename", n: 2, calls: map[string]int{}})
	err = s.EnsureIntent(testIntent(2))
	restore()
	if !errors.Is(err, errInjected) {
		t.Fatalf("write with a failing final rename = %v, want the rename failure", err)
	}
	if _, statErr := os.Stat(s.liveLinkPath(3)); !os.IsNotExist(statErr) {
		t.Fatal("a checkpoint that did not become the journal must not keep its live link")
	}

	if err := s.EnsureIntent(testIntent(2)); err != nil {
		t.Fatalf("write once the rewrite can be done: %v", err)
	}
	if owner := filelock.ReadOwner(lock); owner.TakenOver || owner.Generation != 3 || headGeneration(path) != 3 {
		t.Fatalf("after the rewrite: lock=%+v head=%d", owner, headGeneration(path))
	}
	wantIntents(t, "replay from disk", replayFromDisk(t, path), 1, 2)
}

// A journal file that changes between the replay made under the lock and the
// write is not written to.
func TestAppendRefusesAJournalReplacedSinceItsReplay(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	s, path := journalWithIntent(t)
	s.mu.Lock()
	unlock, err := s.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	second := testIntent(2)
	appendErr := s.appendLocked(Event{Version: SchemaVersion, ID: "intent/2", At: second.ObservedAt, Intent: &second})
	compactErr := s.compactLocked()
	unlock()
	s.mu.Unlock()
	if !errors.Is(appendErr, errJournalReplaced) || !errors.Is(compactErr, errJournalReplaced) {
		t.Fatalf("append = %v, compaction = %v, want errJournalReplaced for both", appendErr, compactErr)
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("the file now at the journal path must be untouched: %v", err)
	}
	if _, folded := s.Intent(second.Key); folded {
		t.Fatal("a refused append must not change the folded state")
	}
}

// compactTemps lists the temporary checkpoint files beside the journal.
func compactTemps(t *testing.T, path string) []string {
	t.Helper()
	matches, err := filepath.Glob(path + compactTempInfix + "*")
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// A compaction's temporary file is its own, so two writers never share one,
// and one left by a compaction that never finished is deleted by a later
// compaction once it is old enough.
func TestCompactionTempFilesAreUniqueAndAbandonedOnesAreRemoved(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	s, path := journalWithIntent(t)
	recent := path + compactTempInfix + "1-1"
	abandoned := path + compactTempInfix + "2-2"
	directory := path + compactTempInfix + "3-3"
	for _, name := range []string{recent, abandoned} {
		if err := os.WriteFile(name, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * compactTempMaxAge)
	for _, name := range []string{abandoned, directory} {
		if err := os.Chtimes(name, old, old); err != nil {
			t.Fatal(err)
		}
	}
	var used string
	journalWriteHook = func(_ *Store, op string) {
		if op == "compact-rename" {
			for _, name := range compactTemps(t, path) {
				if name != recent && name != directory {
					used = name
				}
			}
		}
	}
	t.Cleanup(func() { journalWriteHook = nil })
	s.mu.Lock()
	unlock, err := s.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	compactErr := s.compactLocked()
	unlock()
	s.mu.Unlock()
	if compactErr != nil {
		t.Fatal(compactErr)
	}
	if !strings.HasPrefix(used, path+compactTempInfix) || used == abandoned {
		t.Fatalf("the compaction must use a temp file of its own, used %q", used)
	}
	left := compactTemps(t, path)
	sort.Strings(left)
	if strings.Join(left, " ") != recent+" "+directory {
		t.Fatalf("temp files after a compaction = %v, want only the recent one and the directory kept", left)
	}
}

// The store keeps the journal file it has folded open. A file is recognized
// by its inode number, and a filesystem reuses the number of a deleted file,
// so without the open descriptor a journal replaced twice could come back
// under the remembered number and be read from an offset that belongs to
// another file. (Found on Linux by the interleaving test; the filesystem on
// macOS does not reuse numbers.) When the file cannot be pinned, the next
// lock replays from the start.
func TestStoreKeepsItsFoldedJournalFileOpen(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	s, path := journalWithIntent(t)
	pinned := func() os.FileInfo {
		t.Helper()
		if s.journalPin == nil {
			t.Fatal("the folded journal must be held open")
		}
		info, err := s.journalPin.Stat()
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	current := func() os.FileInfo {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	if !os.SameFile(pinned(), current()) || !os.SameFile(pinned(), s.journal) {
		t.Fatal("the open descriptor must be the journal at the path")
	}
	first := s.journalPin
	if err := s.EnsureIntent(testIntent(2)); err != nil {
		t.Fatal(err)
	}
	if s.journalPin != first {
		t.Fatal("an append to the same file must keep the same descriptor")
	}
	// A compaction installs a new file: the pin follows it and the old
	// descriptor is closed.
	s.mu.Lock()
	unlock, err := s.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	compactErr := s.compactLocked()
	unlock()
	s.mu.Unlock()
	if compactErr != nil {
		t.Fatal(compactErr)
	}
	if !os.SameFile(pinned(), current()) || s.journalPin == first {
		t.Fatal("after a compaction the pin must be the new journal file")
	}
	if _, err := first.Stat(); err == nil {
		t.Fatal("the descriptor of the replaced journal must be closed")
	}
	// Another writer replaces the journal; this store notices and replays.
	other := replayFromDisk(t, path)
	other.mu.Lock()
	unlock, err = other.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.compactLocked(); err != nil {
		t.Fatal(err)
	}
	unlock()
	other.mu.Unlock()
	if err := s.EnsureIntent(testIntent(3)); err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(pinned(), current()) {
		t.Fatal("after another writer's compaction the pin must follow the journal")
	}
	wantIntents(t, "store", s, 1, 2, 3)
	// A pin that cannot be vouched for makes the next lock replay.
	s.mu.Lock()
	s.unpinJournal()
	s.journalUnpinned = true
	s.offset = 7 // an offset that belongs to nothing
	s.mu.Unlock()
	if err := s.EnsureIntent(testIntent(4)); err != nil {
		t.Fatalf("a store whose pin was lost must replay and carry on: %v", err)
	}
	wantIntents(t, "store after a lost pin", s, 1, 2, 3, 4)
	if s.journalUnpinned || !os.SameFile(pinned(), current()) {
		t.Fatal("the replay must pin the journal again")
	}
	// reset drops the pin.
	s.mu.Lock()
	held := s.journalPin
	s.reset()
	dropped := s.journalPin == nil && s.journal == nil
	s.mu.Unlock()
	if _, err := held.Stat(); !dropped || err == nil {
		t.Fatal("reset must close and forget the pinned journal")
	}
}

// staleNames makes this process resolve the journal path to another file for
// the next n opens, the way a network volume's client keeps resolving a name
// to the file it last saw there after another machine renamed a new one over
// it. It counts how often the directory was looked up again.
func staleNames(t *testing.T, path, staleTarget string, n int) (refreshes *int) {
	t.Helper()
	real := defaultJournalFS()
	remaining, count := n, 0
	journalFS.open = func(name string) (*os.File, error) {
		if name == path && remaining > 0 {
			remaining--
			return real.open(staleTarget)
		}
		return real.open(name)
	}
	journalFS.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if name == path && remaining > 0 {
			remaining--
			return real.openFile(staleTarget, flag, perm)
		}
		return real.openFile(name, flag, perm)
	}
	journalFS.refreshDir = func(dir string) { count++; real.refreshDir(dir) }
	t.Cleanup(func() { journalFS = real })
	return &count
}

// On a network volume another machine may keep seeing the old journal file at
// the journal path for a while after a compaction (22 seconds, measured on
// NFSv3). The old file stays alive as the archive, so nothing fails by
// itself: before this was handled, six writers on three machines lost 1392
// of 2998 acknowledged records to it, appended to files that were no longer
// the journal. A compaction now ends the file it replaces with a retirement
// record. A writer that finds one looks the directory up again and reads the
// path anew; if it still gets the replaced file it refuses to write.
func TestWriterRefusesAJournalFileThatWasRetired(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	other, path := journalWithIntent(t)
	stale := replayFromDisk(t, path) // a second machine, caught up
	// The first machine appends and compacts.
	if err := other.EnsureIntent(testIntent(2)); err != nil {
		t.Fatal(err)
	}
	compact := func() {
		t.Helper()
		other.mu.Lock()
		unlock, err := other.writerLock()
		if err != nil {
			other.mu.Unlock()
			t.Fatal(err)
		}
		compactErr := other.compactLocked()
		unlock()
		other.mu.Unlock()
		if compactErr != nil {
			t.Fatal(compactErr)
		}
	}
	compact()
	archive := archiveOf(t, path)
	archived, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	lastLine := archived[bytes.LastIndexByte(archived[:len(archived)-1], '\n')+1:]
	if !bytes.Contains(lastLine, []byte(`"retired":{"successor":"checkpoint/`)) {
		t.Fatalf("the replaced journal file must end in a retirement record, ends in %s", lastLine)
	}
	if err := other.EnsureIntent(testIntent(3)); err != nil {
		t.Fatal(err)
	}

	// The second machine keeps resolving the path to the replaced file for a
	// few lookups, then sees the new one: its write waits that out and lands
	// in the journal.
	refreshes := staleNames(t, path, archive, 3)
	if err := stale.EnsureIntent(testIntent(4)); err != nil {
		t.Fatalf("a writer whose view catches up must write: %v", err)
	}
	if *refreshes < 2 {
		t.Fatalf("the directory must be looked up again before each attempt, was %d times", *refreshes)
	}
	wantIntents(t, "the writer that was behind", stale, 1, 2, 3, 4)
	if after, _ := os.ReadFile(archive); !bytes.Equal(after, archived) {
		t.Fatal("nothing may be appended to a retired file")
	}
	journalFS = defaultJournalFS()
	wantIntents(t, "replay from disk", replayFromDisk(t, path), 1, 2, 3, 4)

	// A view that never catches up: the write is refused, the retired file
	// is untouched, and reads still answer.
	behind := replayFromDisk(t, path)
	compact()
	archives, _ := filepath.Glob(path + ".*.archive")
	second := ""
	for _, candidate := range archives {
		if candidate != archive {
			second = candidate
		}
	}
	if second == "" {
		t.Fatalf("want a second archive, have %v", archives)
	}
	retiredBytes, _ := os.ReadFile(second)
	staleNames(t, path, second, 1000)
	started := time.Now()
	err = behind.EnsureIntent(testIntent(5))
	if !errors.Is(err, errJournalViewStale) {
		t.Fatalf("a write through a view that stays behind = %v, want errJournalViewStale", err)
	}
	if waited := time.Since(started); waited < journalViewRetries*journalViewRetryPause {
		t.Fatalf("the writer must look again %d times before giving up, gave up after %s", journalViewRetries, waited)
	}
	if now, _ := os.ReadFile(second); !bytes.Equal(now, retiredBytes) {
		t.Fatal("a refused write must leave the retired file untouched")
	}
	if _, found := behind.Intent(testIntent(1).Key); !found {
		t.Fatal("reads must still answer from what was folded")
	}
	// A record someone did append after the retirement record is not folded.
	journalFS = defaultJournalFS()
	extra := testIntent(6)
	raw, _ := json.Marshal(Event{Version: SchemaVersion, ID: "intent/extra", At: extra.ObservedAt, Intent: &extra})
	f, err := os.OpenFile(second, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	probe := &Store{path: second}
	probe.reset()
	if err := probe.catchUpOnce(); err != nil {
		t.Fatal(err)
	}
	if _, folded := probe.Intent(extra.Key); folded || !probe.retired || probe.supersededRecords != 1 {
		t.Fatalf("a record after the retirement record must be counted and skipped: retired=%v skipped=%d", probe.retired, probe.supersededRecords)
	}
	if err := probe.appendLocked(Event{Version: SchemaVersion, ID: "intent/7", At: extra.ObservedAt, Intent: &extra}); !errors.Is(err, errJournalViewStale) {
		t.Fatalf("append on a retired file = %v, want errJournalViewStale", err)
	}
	// Once the view catches up the same store writes.
	if err := behind.EnsureIntent(testIntent(5)); err != nil {
		t.Fatalf("the writer must recover when its view catches up: %v", err)
	}
	wantIntents(t, "replay from disk", replayFromDisk(t, path), 1, 2, 3, 4, 5)
}

// A compaction that dies after its rename and before the retirement record
// leaves the replaced file unmarked. On one machine that costs nothing: the
// path resolves to the new file, the dead writer's lock is free, and the
// next writer carries on from the checkpoint.
func TestCompactionKilledBeforeTheRetirementRecordLeavesAWorkingJournal(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	s, path := journalWithIntent(t)
	putIntent(t, s, testIntent(2))
	died := errors.New("died here")
	journalWriteHook = func(_ *Store, op string) {
		if op == "compact-retire" {
			panic(died)
		}
	}
	t.Cleanup(func() { journalWriteHook = nil })
	func() {
		defer func() {
			if r := recover(); r != died {
				t.Fatalf("the compaction must reach the point before the retirement record, got %v", r)
			}
			// What the dead process leaves: its lock is released.
			filelock.Unlock(s.heldLock)
			_ = s.heldLock.Close()
			s.mu.Unlock()
		}()
		s.mu.Lock()
		if _, err := s.writerLock(); err != nil {
			t.Fatal(err)
		}
		_ = s.compactLocked()
	}()
	journalWriteHook = nil
	archived, err := os.ReadFile(archiveOf(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(archived, []byte(`"retired"`)) {
		t.Fatal("test premise: the replaced file was not marked retired")
	}
	fresh := replayFromDisk(t, path)
	wantIntents(t, "replay after the crash", fresh, 1, 2)
	if err := fresh.EnsureIntent(testIntent(3)); err != nil {
		t.Fatalf("the journal must accept a write after the crash: %v", err)
	}
	wantIntents(t, "replay", replayFromDisk(t, path), 1, 2, 3)
}

// A writer that was told there is no journal, when another machine had just
// created one, must not append blind: the record would be stamped for offset
// zero, land after the other machine's records, be acknowledged, and then be
// skipped by every replay. The append checks that the file is exactly as
// long as what was replayed and refuses otherwise.
func TestAppendRefusesAJournalLongerThanWhatWasReplayed(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	late, err := Open(path) // sees no journal yet
	if err != nil {
		t.Fatal(err)
	}
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.EnsureIntent(testIntent(1)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// This machine is still told the journal does not exist, once.
	real := defaultJournalFS()
	misses := 1
	journalFS.open = func(name string) (*os.File, error) {
		if name == path && misses > 0 {
			misses--
			return nil, os.ErrNotExist
		}
		return real.open(name)
	}
	t.Cleanup(func() { journalFS = real })
	err = late.EnsureIntent(testIntent(2))
	if !errors.Is(err, errJournalViewStale) {
		t.Fatalf("append to a journal longer than what was replayed = %v, want errJournalViewStale", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Fatal("a refused append must not touch the journal")
	}
	if _, folded := late.Intent(testIntent(2).Key); folded {
		t.Fatal("a refused append must not change the folded state")
	}
	// The next call replays and writes.
	if err := late.EnsureIntent(testIntent(2)); err != nil {
		t.Fatalf("the writer must recover on its next call: %v", err)
	}
	fresh := replayFromDisk(t, path)
	wantIntents(t, "replay from disk", fresh, 1, 2)
	if fresh.JournalStatus().SupersededRecords != 0 {
		t.Fatal("no record may have been written for a position it does not sit at")
	}
}
