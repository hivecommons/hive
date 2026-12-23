package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

// copyV6Journal copies testdata/v6-journal into a fresh directory and returns
// the journal's path there. The fixture was written by the v6 code as it was
// before this change (TestWriteV6Fixture in a v6 checkout): three intents, a
// compaction (checkpoint with no generation, and its archive), two more
// intents with no position, an empty lock file with no holder record, and a
// lock file an operator moved aside by hand, which is the shape of the files
// on the hive this was found on.
func copyV6Journal(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	entries, err := os.ReadDir(filepath.Join("testdata", "v6-journal"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join("testdata", "v6-journal", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "integration-orchestration.jsonl")
}

// Upgrade: a journal and lock written by v6 load under this code with every
// record, with nothing reported, and without being rewritten just for having
// been opened; the journal then takes positioned records, compacts under a
// lock generation, and survives a lock takeover.
func TestJournalWrittenByV6LoadsAndKeepsWorking(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := copyV6Journal(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(before, []byte(`"pos"`)) {
		t.Fatal("fixture premise: the v6 journal carries no positions")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("a v6 journal must load: %v", err)
	}
	wantIntents(t, "v6 journal", s, 1, 2, 3, 4, 5)
	status := s.JournalStatus()
	if status.Warning != "" || status.SupersededRecords != 0 || status.SupersededHead || status.TornTailBytes != 0 || status.LastCompaction == nil {
		t.Fatalf("a v6 journal must load clean, with its compaction known: %+v", status)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("opening a v6 journal must not rewrite it")
	}
	if headGeneration(path) != 0 {
		t.Fatal("fixture premise: the v6 checkpoint has no generation")
	}

	// It keeps working: a new record carries a position, and both kinds
	// replay together.
	if err := s.EnsureIntent(testIntent(6)); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.HasPrefix(after, before) || !bytes.Contains(after[len(before):], []byte(`"pos":{"base":"checkpoint/`)) {
		t.Fatalf("the new record must be appended after the v6 records with its position: %s", after[len(before):])
	}
	lock, err := os.Open(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if owner := filelock.ReadOwner(lock); owner.Generation != 1 || owner.TakenOver {
		t.Fatalf("the v6 lock file must get the first generation: %+v", owner)
	}
	wantIntents(t, "replay of v6 records and a new one", replayFromDisk(t, path), 1, 2, 3, 4, 5, 6)

	// A compaction puts the journal under the lock generation.
	s.mu.Lock()
	unlock, err := s.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	compactErr := s.compactLocked()
	unlock()
	s.mu.Unlock()
	if compactErr != nil || headGeneration(path) != 1 {
		t.Fatalf("compaction of an upgraded journal: %v, head generation %d", compactErr, headGeneration(path))
	}
	// And a takeover: stop this writer mid-append, let another take over.
	var b *Store
	stopAt(t, s, "append", func() {
		b = takeOver(t, path)
		if err := b.EnsureIntent(testIntent(7)); err != nil {
			t.Fatal(err)
		}
	})
	if err := s.EnsureIntent(testIntent(8)); err == nil {
		t.Fatal("the overtaken write must be reported as not recorded")
	}
	fresh := replayFromDisk(t, path)
	wantIntents(t, "replay after a takeover on an upgraded journal", fresh, 1, 2, 3, 4, 5, 6, 7)
	if canonical(t, b) != canonical(t, fresh) {
		t.Fatal("the writer that took over differs from the replay")
	}
	// The file the operator moved aside is not touched.
	if _, err := os.Stat(path + ".lock.stale-20261222T123600Z"); err != nil {
		t.Fatalf("a lock file moved aside by hand must be left alone: %v", err)
	}
}

// Rollback: v6 reads a journal written by this code (checked by running the
// v6 package against one; see the pull request), ignores the fields it does
// not know, and writes the way it always did: records with no position and,
// when it compacts, a checkpoint with no generation, leaving this code's live
// link behind. Rolled forward again, this code must take the path as the
// journal and not mistake it for a replaced writer's file.
func TestJournalSurvivesARollbackToV6AndBack(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, s, testIntent(1))
	// Put the journal under a generation with a live link, as after a
	// takeover.
	lock, err := os.OpenFile(path+".lock", os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := filelock.WriteOwner(lock, filelock.Owner{Generation: 3, TakenOver: true}); err != nil {
		t.Fatal(err)
	}
	_ = lock.Close()
	putIntent(t, s, testIntent(2))
	if headGeneration(path) != 3 {
		t.Fatal("test premise: the journal is under generation 3")
	}
	if _, err := os.Stat(s.liveLinkPath(3)); err != nil {
		t.Fatal("test premise: the journal has its live link")
	}

	// What v6 appends: a record with no position.
	appendAsV6 := func(n int) {
		t.Helper()
		intent := testIntent(n)
		raw, err := json.Marshal(Event{Version: SchemaVersion, ID: "intent/" + intent.Key + "/1", At: intent.ObservedAt, Intent: &intent})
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
	appendAsV6(3)
	rolledForward := replayFromDisk(t, path)
	wantIntents(t, "after v6 appended", rolledForward, 1, 2, 3)
	if status := rolledForward.JournalStatus(); status.SupersededRecords != 0 || status.SupersededHead {
		t.Fatalf("v6 records must not be taken for a replaced writer's: %+v", status)
	}

	// What a v6 compaction leaves: a checkpoint with no generation in a new
	// file at the journal path, and this code's live link still naming the
	// old file.
	v6 := replayFromDisk(t, path)
	checkpoint := v6.checkpoint(epoch.Add(time.Hour))
	checkpoint.Archive = "ledger.jsonl.v6.archive"
	raw, err := json.Marshal(Event{Version: SchemaVersion, ID: "checkpoint/" + checkpoint.Archive, At: epoch.Add(time.Hour), Checkpoint: &checkpoint})
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.Generation != 0 || strings.Contains(string(raw), `"pos"`) {
		t.Fatal("test premise: a v6 checkpoint has no generation and no position")
	}
	if err := os.WriteFile(path+".v6tmp", append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".v6tmp", path); err != nil {
		t.Fatal(err)
	}
	appendAsV6(4)

	again := replayFromDisk(t, path)
	wantIntents(t, "after a v6 compaction and append", again, 1, 2, 3, 4)
	if status := again.JournalStatus(); status.SupersededRecords != 0 || status.SupersededHead || status.Warning != "" {
		t.Fatalf("a journal compacted by v6 is the journal, not a replaced writer's file: %+v", status)
	}
	if err := again.EnsureIntent(testIntent(5)); err != nil {
		t.Fatal(err)
	}
	wantIntents(t, "after rolling forward and writing", replayFromDisk(t, path), 1, 2, 3, 4, 5)
}
