package integration

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeJournal(t *testing.T, path string, events func(write func(Event))) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	events(func(e Event) {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	})
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func coverageAt(id string, through time.Time) Event {
	c := Coverage{Repo: "o/r", Base: "v5", From: through.Add(-time.Hour), Through: through, Complete: true, Source: "github-actions"}
	return Event{Version: SchemaVersion, ID: id, At: through, Coverage: &c}
}

// Regression for #24590: a journal at the index bound refused every new
// observation forever, because nothing ever removed superseded records.
func TestFullJournalCompactsAndAcceptsObservations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	now := epoch.Add(48 * time.Hour)
	intent := testIntent(1)
	writeJournal(t, path, func(write func(Event)) {
		write(Event{Version: SchemaVersion, ID: "intent/o/r#1/1", At: intent.ObservedAt, Intent: &intent})
		r := Reservation{Key: intent.Key, Claim: "agent", ClaimGeneration: 7, IntentGeneration: 1, ExpiresAt: now.Add(time.Hour)}
		write(Event{Version: SchemaVersion, ID: "reserve/o/r#1", At: intent.ObservedAt, Reservation: &r})
		// Every coverage observation supersedes the previous one.
		for n := 2; n < maxJournalRecords; n++ {
			write(coverageAt(fmt.Sprintf("coverage/%d", n), now.Add(time.Duration(n-maxJournalRecords)*time.Second)))
		}
	})
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	status := s.JournalStatus()
	if status.CompactionError != "" || status.LastCompaction == nil || status.LastCompaction.ArchivedRecords != maxJournalRecords {
		t.Fatalf("full journal not compacted on open: %+v", status)
	}
	if status.Records > journalDedupeRecords+1 || status.Warning != "" {
		t.Fatalf("compaction left the journal near its bound: %+v", status)
	}
	archived, err := os.ReadFile(filepath.Join(filepath.Dir(path), status.LastCompaction.Archive))
	if err != nil {
		t.Fatal("audit history not archived:", err)
	}
	// The archive is the replaced journal file: every record it held, then
	// the one record that marks it retired.
	if lines := bytes.Count(archived, []byte("\n")); lines != maxJournalRecords+1 {
		t.Fatalf("archive holds %d lines, want the %d records and the retirement record", lines, maxJournalRecords)
	}
	if last := archived[bytes.LastIndexByte(archived[:len(archived)-1], '\n')+1:]; !bytes.Contains(last, []byte(`"retired":{"successor":"checkpoint/`)) {
		t.Fatalf("the archived file must end in its retirement record, ends in %s", last)
	}
	if err := s.Append(coverageAt("coverage/new", now.Add(time.Minute))); err != nil {
		t.Fatal("observation refused after compaction:", err)
	}
	offset := s.offset
	redelivered := coverageAt(fmt.Sprintf("coverage/%d", maxJournalRecords-1), now.Add(-time.Second))
	if !s.HasEvent(redelivered.ID) {
		t.Fatal("recent event identity lost by compaction")
	}
	if err := s.Append(redelivered); err != nil || s.offset != offset {
		t.Fatalf("redelivered event recorded twice: err=%v offset %d -> %d", err, offset, s.offset)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal("compacted journal did not replay:", err)
	}
	snapshot := reopened.Snapshot(now)
	if _, found := reopened.Intent(intent.Key); !found || len(snapshot.Reservations) != 1 {
		t.Fatalf("compaction lost live state: %+v", snapshot)
	}
	if len(snapshot.Coverage) != 1 || !snapshot.Coverage[0].Through.Equal(now.Add(time.Minute)) {
		t.Fatalf("observation after compaction did not survive reopen: %+v", snapshot.Coverage)
	}
	if !reopened.HasEvent("coverage/new") || !reopened.HasEvent(redelivered.ID) {
		t.Fatal("duplicate protection not replayed")
	}
}

// A writer that compacts replaces the journal file; another writer on the
// same path must replay the new file instead of reading past its end or
// refusing it as truncated.
func TestCompactionByAnotherWriterIsReplayed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, first, testIntent(1))
	for n := range 20 {
		if err := second.Append(coverageAt(fmt.Sprintf("coverage/%d", n), epoch.Add(time.Duration(n)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	unlock, err := first.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	first.mu.Lock()
	err = first.compactLocked()
	first.mu.Unlock()
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Append(coverageAt("coverage/after", epoch.Add(time.Hour))); err != nil {
		t.Fatal("writer refused the compacted journal:", err)
	}
	if _, found := second.Intent("o/r#1"); !found {
		t.Fatal("writer did not replay the compacted journal")
	}
	putIntent(t, first, testIntent(2))
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := reopened.Snapshot(epoch)
	if len(snapshot.Intents) != 2 || len(snapshot.Coverage) != 1 || !snapshot.Coverage[0].Through.Equal(epoch.Add(time.Hour)) {
		t.Fatalf("writes around a compaction lost: %+v", snapshot)
	}
	if reopened.Append(Event{Version: SchemaVersion, ID: "forged", At: epoch, Checkpoint: &JournalCheckpoint{}}) == nil {
		t.Fatal("checkpoint accepted from a caller")
	}
}
