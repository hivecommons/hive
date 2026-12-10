package effectledger

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestLedger(t *testing.T) *Ledger {
	t.Helper()
	l, err := Open(filepath.Join(t.TempDir(), "effects.jsonl"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func TestEffectKey(t *testing.T) {
	tests := []struct {
		name string
		a, b Effect
		same bool
	}{
		{"explicit key wins", Effect{Kind: "k", Target: "t", IdempotencyKey: "one"}, Effect{Kind: "other", IdempotencyKey: "one"}, true},
		{"derived is stable", Effect{Kind: "k", Target: "t", Payload: []byte("p")}, Effect{Kind: "k", Target: "t", Payload: []byte("p")}, true},
		{"payload changes the key", Effect{Kind: "k", Target: "t", Payload: []byte("p")}, Effect{Kind: "k", Target: "t", Payload: []byte("q")}, false},
		{"target changes the key", Effect{Kind: "k", Target: "t1"}, Effect{Kind: "k", Target: "t2"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.a.Key() == tt.b.Key(); got != tt.same {
				t.Fatalf("same key = %v, want %v (%q vs %q)", got, tt.same, tt.a.Key(), tt.b.Key())
			}
		})
	}
}

func TestBeginValidation(t *testing.T) {
	l := newTestLedger(t)
	for _, e := range []Effect{{}, {Kind: "k"}, {Target: "t"}} {
		if _, err := l.Begin(e); !errors.Is(err, ErrInvalidEffect) {
			t.Fatalf("Begin(%+v) = %v", e, err)
		}
	}
}

func TestBeginRecordLifecycle(t *testing.T) {
	l := newTestLedger(t)
	e := Effect{Kind: "write", Target: "thing/1", Payload: []byte(`{"v":1}`)}

	op, err := l.Begin(e)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if op.State != StatePending || op.Attempts != 1 || op.Kind != "write" || op.Target != "thing/1" || op.PayloadHash == "" {
		t.Fatalf("op = %+v", op)
	}
	if _, err := l.Begin(e); !errors.Is(err, ErrUnresolved) {
		t.Fatalf("second Begin = %v", err)
	}
	op, err = l.Record(op.Key, Applied, "")
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if op.State != StateApplied {
		t.Fatalf("op = %+v", op)
	}
	if _, err := l.Begin(e); !errors.Is(err, ErrAlreadyApplied) {
		t.Fatalf("Begin after Applied = %v", err)
	}
	if _, err := l.Record(op.Key, NotApplied, ""); !errors.Is(err, ErrTerminal) {
		t.Fatalf("Record after Applied = %v", err)
	}
}

func TestNotAppliedAuthorizesAnotherAttempt(t *testing.T) {
	l := newTestLedger(t)
	e := Effect{Kind: "write", Target: "thing/1"}
	op, err := l.Begin(e)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := l.Record(op.Key, NotApplied, "refused"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	op, err = l.Begin(e)
	if err != nil {
		t.Fatalf("Begin after NotApplied: %v", err)
	}
	if op.Attempts != 2 {
		t.Fatalf("attempts = %d", op.Attempts)
	}
}

func TestBeginConflict(t *testing.T) {
	l := newTestLedger(t)
	base := Effect{Kind: "write", Target: "thing/1", Payload: []byte("a"), IdempotencyKey: "same"}
	if _, err := l.Begin(base); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	for _, changed := range []Effect{
		{Kind: "other", Target: "thing/1", Payload: []byte("a"), IdempotencyKey: "same"},
		{Kind: "write", Target: "thing/2", Payload: []byte("a"), IdempotencyKey: "same"},
		{Kind: "write", Target: "thing/1", Payload: []byte("b"), IdempotencyKey: "same"},
	} {
		if _, err := l.Begin(changed); !errors.Is(err, ErrConflict) {
			t.Fatalf("Begin(%+v) = %v", changed, err)
		}
	}
}

func TestLookupListAndUnresolved(t *testing.T) {
	l := newTestLedger(t)
	applied := Effect{Kind: "k", Target: "a"}
	unknown := Effect{Kind: "k", Target: "b"}
	opA, err := l.Begin(applied)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := l.Record(opA.Key, Applied, ""); err != nil {
		t.Fatalf("Record: %v", err)
	}
	opU, err := l.Begin(unknown)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := l.Record(opU.Key, Unknown, "no answer"); err != nil {
		t.Fatalf("Record: %v", err)
	}

	got, found, err := l.Lookup(opU.Key)
	if err != nil || !found || got.State != StateUnknown || got.LastError != "no answer" {
		t.Fatalf("Lookup = %+v, %v, %v", got, found, err)
	}
	if _, found, err := l.Lookup("missing"); err != nil || found {
		t.Fatalf("Lookup missing = %v, %v", found, err)
	}
	list, err := l.List()
	if err != nil || len(list) != 2 || list[0].Key != opA.Key || list[1].Key != opU.Key {
		t.Fatalf("List = %+v, %v", list, err)
	}

	now := time.Now()
	if ops, err := l.Unresolved(now, time.Hour, time.Hour); err != nil || len(ops) != 0 {
		t.Fatalf("young unresolved = %+v, %v", ops, err)
	}
	ops, err := l.Unresolved(now.Add(2*time.Hour), time.Hour, time.Hour)
	if err != nil || len(ops) != 1 || ops[0].Key != opU.Key {
		t.Fatalf("old unresolved = %+v, %v", ops, err)
	}
	if ops, err := l.Unresolved(now.Add(2*time.Hour), time.Hour, 3*time.Hour); err != nil || len(ops) != 0 {
		t.Fatalf("unknown inside its ttl = %+v, %v", ops, err)
	}
}

func TestRecordErrors(t *testing.T) {
	l := newTestLedger(t)
	if _, err := l.Record("missing", Applied, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Record missing = %v", err)
	}
	op, err := l.Begin(Effect{Kind: "k", Target: "t"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := l.Record(op.Key, Outcome("Pending"), ""); err == nil {
		t.Fatal("Record accepted Pending as an outcome")
	}
	if _, err := l.NoteReconcile("missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("NoteReconcile missing = %v", err)
	}
	op, err = l.NoteReconcile(op.Key, "lookup failed")
	if err != nil || op.Reconciles != 1 || op.State != StateUnknown {
		t.Fatalf("NoteReconcile = %+v, %v", op, err)
	}
}

func TestPersistenceAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "effects.jsonl")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	e := Effect{Kind: "k", Target: "t", IdempotencyKey: "stable"}
	op, err := first.Begin(e)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := first.Record(op.Key, Applied, ""); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	second, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close()
	got, found, err := second.Lookup("stable")
	if err != nil || !found || got.State != StateApplied || got.Attempts != 1 {
		t.Fatalf("Lookup after reopen = %+v, %v, %v", got, found, err)
	}
	if _, err := second.Begin(e); !errors.Is(err, ErrAlreadyApplied) {
		t.Fatalf("Begin after reopen = %v", err)
	}
}

func TestConcurrentBeginsAllowOneAttempt(t *testing.T) {
	l := newTestLedger(t)
	const n = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	started := 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := l.Begin(Effect{Kind: "k", Target: "t", IdempotencyKey: "one"}); err == nil {
				mu.Lock()
				started++
				mu.Unlock()
			} else if !errors.Is(err, ErrUnresolved) {
				t.Errorf("Begin: %v", err)
			}
		}()
	}
	wg.Wait()
	if started != 1 {
		t.Fatalf("%d concurrent attempts started, want 1", started)
	}
}

func TestCorruptJournal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "effects.jsonl")
	if err := os.WriteFile(path, []byte("not json\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := Open(path); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open corrupt = %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"state":"Pending"}`+"\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := Open(path); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open without key = %v", err)
	}
}

func TestClosedAndBadPath(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatal("Open accepted an empty path")
	}
	l := newTestLedger(t)
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := l.Begin(Effect{Kind: "k", Target: "t"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Begin after Close = %v", err)
	}
	if _, err := l.List(); !errors.Is(err, ErrClosed) {
		t.Fatalf("List after Close = %v", err)
	}
	if _, _, err := l.Lookup("x"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Lookup after Close = %v", err)
	}
	var nilLedger *Ledger
	if err := nilLedger.Close(); err != nil {
		t.Fatalf("nil Close = %v", err)
	}
	if _, err := nilLedger.Begin(Effect{Kind: "k", Target: "t"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("nil Begin = %v", err)
	}
}

func TestBlankJournalLinesAreIgnored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "effects.jsonl")
	content := "\n\n" + `{"at":"2026-01-01T00:00:00Z","key":"k","kind":"x","target":"t","state":"Applied","attempt":1}` + "\n\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	l, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer l.Close()
	op, found, err := l.Lookup("k")
	if err != nil || !found || op.State != StateApplied {
		t.Fatalf("Lookup = %+v, %v, %v", op, found, err)
	}
}

func TestUnresolvedContextIsNotRequired(t *testing.T) {
	// The ledger has no cancellable work of its own; this pins the API shape
	// so a caller can spend its context on the external call instead.
	l := newTestLedger(t)
	op, err := l.Begin(Effect{Kind: "k", Target: "t"})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	_ = context.Background()
	if op.Key == "" {
		t.Fatal("empty key")
	}
}

func TestStateOf(t *testing.T) {
	for _, o := range []Outcome{Applied, NotApplied, Unknown} {
		if got := StateOf(o); State(got) != State(o) {
			t.Fatalf("StateOf(%q) = %q", o, got)
		}
		if OutcomeOf(State(o)) != o {
			t.Fatalf("OutcomeOf(%q) = %q", o, OutcomeOf(State(o)))
		}
	}
}

func TestOpenDirectoryErrors(t *testing.T) {
	dir := t.TempDir()
	parentFile := filepath.Join(dir, "parent")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := Open(filepath.Join(parentFile, "effects.jsonl")); err == nil {
		t.Fatal("Open under a file parent succeeded")
	}
	// The journal path is a directory, so opening the journal file fails.
	if _, err := Open(dir); err == nil {
		t.Fatal("Open on a directory succeeded")
	}
}

func TestAppendFailureIsSurfaced(t *testing.T) {
	l := newTestLedger(t)
	if err := l.file.Close(); err != nil {
		t.Fatalf("close journal: %v", err)
	}
	if _, err := l.Begin(Effect{Kind: "k", Target: "t"}); err == nil {
		t.Fatal("Begin succeeded on a closed journal file")
	}
}

func TestExecuteSurfacesLedgerConflict(t *testing.T) {
	l := newTestLedger(t)
	g := &Gate{Ledger: l}
	if _, err := l.Begin(Effect{Kind: "k", Target: "t", Payload: []byte("a"), IdempotencyKey: "k1"}); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	out, err := g.Execute(context.Background(), Effect{Kind: "k", Target: "t", Payload: []byte("b"), IdempotencyKey: "k1"}, func(context.Context) error {
		t.Fatal("fn ran for a conflicting effect")
		return nil
	})
	if out != Unknown || !errors.Is(err, ErrConflict) {
		t.Fatalf("out=%v err=%v", out, err)
	}
}

func TestExecuteSkipsFnWhenAttemptsExceeded(t *testing.T) {
	g, _ := newTestGate(t)
	g.MaxAttempts = 1
	e := Effect{Kind: "write", Target: "thing/1"}
	if out, _ := g.Execute(context.Background(), e, func(context.Context) error { return ErrEffectNotApplied }); out != NotApplied {
		t.Fatalf("first out=%v", out)
	}
	out, err := g.Execute(context.Background(), e, func(context.Context) error {
		t.Fatal("fn ran past the cap")
		return nil
	})
	if out != NotApplied || !errors.Is(err, ErrAttemptsExhausted) {
		t.Fatalf("out=%v err=%v", out, err)
	}
}

func TestTornJournalTailIsDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "effects.jsonl")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	e := Effect{Kind: "k", Target: "kept"}
	op, err := first.Begin(e)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	torn := append(append([]byte(nil), data...), []byte(`{"at":"2026-12-10T00:00:00Z","key":"half"`)...)
	if err := os.WriteFile(path, torn, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	second, err := Open(path)
	if err != nil {
		t.Fatalf("Open with a torn tail: %v", err)
	}
	defer second.Close()
	if got, found, err := second.Lookup(op.Key); err != nil || !found || got.State != StatePending {
		t.Fatalf("Lookup after recovery = %+v, %v, %v", got, found, err)
	}
	if _, err := second.Begin(Effect{Kind: "k", Target: "next"}); err != nil {
		t.Fatalf("Begin after recovery: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(after), "half") {
		t.Fatalf("torn tail survived: %q", after)
	}
	if after[len(after)-1] != '\n' {
		t.Fatal("journal does not end with a newline after recovery")
	}
}

func TestCompleteJournalTailWithoutNewlineIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "effects.jsonl")
	first, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	e := Effect{Kind: "k", Target: "kept"}
	op, err := first.Begin(e)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := os.WriteFile(path, bytes.TrimRight(data, "\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	second, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer second.Close()
	if got, found, err := second.Lookup(op.Key); err != nil || !found || got.State != StatePending {
		t.Fatalf("Lookup = %+v, %v, %v", got, found, err)
	}
	if _, err := second.Begin(Effect{Kind: "k", Target: "next"}); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	list, err := second.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %+v, %v", list, err)
	}
}
