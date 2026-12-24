package integration

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/filelock"
)

// ownerWriteFailuresOf reads owner_write_failures from the journal status the
// way an operator sees it: the JSON under "journal" on the inspector.
func ownerWriteFailuresOf(t *testing.T, s *Store) int {
	t.Helper()
	raw, err := json.Marshal(s.JournalStatus())
	if err != nil {
		t.Fatal(err)
	}
	var status map[string]any
	if err := json.Unmarshal(raw, &status); err != nil {
		t.Fatal(err)
	}
	n, _ := status["owner_write_failures"].(float64)
	return int(n)
}

// A writer that takes the journal lock but cannot write its holder record
// into the lock file still holds the lock and still writes. The failure must
// not be silent: it is counted in the journal status and logged once for each
// acquisition.
func TestWriterLockCountsAndLogsAHolderRecordItCouldNotWrite(t *testing.T) {
	filelock.ResetForTest()
	t.Cleanup(filelock.ResetForTest)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	// Give the store a lock file it can lock but not write: a lock can be
	// taken on a read-only file, a write to one fails.
	lockPath := path + ".lock"
	plain := defaultJournalFS()
	journalFS.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if name == lockPath {
			return plain.openFile(name, os.O_CREATE|os.O_RDONLY, perm)
		}
		return plain.openFile(name, flag, perm)
	}
	t.Cleanup(func() { journalFS = plain })

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	const logged = "holder record could not be written"

	first, second, third := testIntent(1), testIntent(2), testIntent(3)
	putIntent(t, s, first)
	if _, found := s.Intent(first.Key); !found {
		t.Fatal("a write must still be recorded when only the holder record could not be written")
	}
	if got := ownerWriteFailuresOf(t, s); got != 1 {
		t.Fatalf("journal status owner_write_failures = %d after one lock acquisition whose holder record could not be written, want 1", got)
	}
	putIntent(t, s, second)
	if got := ownerWriteFailuresOf(t, s); got != 2 {
		t.Fatalf("journal status owner_write_failures = %d after two such acquisitions, want 2: the count must not be cleared when the store replays the journal", got)
	}
	if n := strings.Count(logs.String(), logged); n != 2 || !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("log has %d lines with %q, want 2 at level WARN, one for each acquisition:\n%s", n, logged, logs.String())
	}

	// With a lock file it can write again, nothing more is counted or logged,
	// the record is in the lock file, and every write is still there.
	journalFS = plain
	putIntent(t, s, third)
	if got := ownerWriteFailuresOf(t, s); got != 2 {
		t.Fatalf("journal status owner_write_failures = %d after an acquisition that wrote its record, want it to stay at 2", got)
	}
	if n := strings.Count(logs.String(), logged); n != 2 {
		t.Fatalf("log has %d lines with %q after an acquisition that wrote its record, want it to stay at 2:\n%s", n, logged, logs.String())
	}
	lock, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if owner := filelock.ReadOwner(lock); owner.PID != os.Getpid() || owner.Generation == 0 {
		t.Fatalf("holder record after a successful write = %+v, want this process and a generation", owner)
	}
	for _, intent := range []Intent{first, second, third} {
		if _, found := s.Intent(intent.Key); !found {
			t.Fatalf("intent %s is missing after the three writes", intent.Key)
		}
	}
}
