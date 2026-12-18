// Package effectledger records external writes before and after they happen,
// so a caller that crashes, retries or loses an answer can tell what actually
// took place instead of guessing.
//
// The journal is an append-only JSON-lines file. Every attempt writes a
// Pending entry before the external call; the result is written as Applied,
// NotApplied or Unknown afterwards. Replaying the file reconstructs one
// operation per idempotency key. Writes are serialized with an in-process
// mutex and an advisory file lock, and each entry is synced before the call
// proceeds, so a concurrent writer observes the intent that was already
// acknowledged.
//
// The package is domain-neutral: Kind, Target and Payload are opaque values
// chosen by the caller.
package effectledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// State is the durable state of one operation.
type State string

// Operation states. The set is closed.
const (
	StatePending    State = "Pending"
	StateApplied    State = "Applied"
	StateNotApplied State = "NotApplied"
	StateUnknown    State = "Unknown"
)

// Outcome is a reconciliation result. It matches the terminal journal states.
type Outcome string

// Outcomes. The set is closed.
const (
	Applied    Outcome = "Applied"
	NotApplied Outcome = "NotApplied"
	Unknown    Outcome = "Unknown"
)

// StateOf maps an outcome to its journal state.
func StateOf(o Outcome) State { return State(o) }

// OutcomeOf maps a terminal state to its outcome.
func OutcomeOf(s State) Outcome { return Outcome(s) }

// Sentinel errors.
var (
	// ErrInvalidEffect is an effect without a kind or target.
	ErrInvalidEffect = errors.New("effectledger: effect requires a kind and a target")
	// ErrConflict is the same idempotency key used for a different effect.
	ErrConflict = errors.New("effectledger: idempotency key was reused for a different effect")
	// ErrAlreadyApplied is an effect whose operation is already Applied.
	ErrAlreadyApplied = errors.New("effectledger: effect is already applied")
	// ErrUnresolved is an operation that is Pending or Unknown. It must be
	// reconciled before another attempt is authorized.
	ErrUnresolved = errors.New("effectledger: effect has an unresolved attempt")
	// ErrNotFound is a key with no journal entry.
	ErrNotFound = errors.New("effectledger: no operation for key")
	// ErrTerminal refuses a transition away from Applied.
	ErrTerminal = errors.New("effectledger: applied operation cannot change")
	// ErrCorrupt is a journal line that is not a valid entry.
	ErrCorrupt = errors.New("effectledger: journal is not valid JSON lines")
	// ErrClosed is an operation on a closed ledger.
	ErrClosed = errors.New("effectledger: ledger is closed")
)

// Effect is one external write. Payload is opaque, and IdempotencyKey, when
// set, is the caller's stable identity for the logical operation. When it is
// empty, the key is derived from Kind, Target and Payload.
type Effect struct {
	Kind           string
	Target         string
	Payload        []byte
	IdempotencyKey string
}

// Key returns the operation identity for e.
func (e Effect) Key() string {
	if e.IdempotencyKey != "" {
		return e.IdempotencyKey
	}
	h := sha256.New()
	h.Write([]byte("effectledger.v1\x00"))
	h.Write([]byte(e.Kind))
	h.Write([]byte{0})
	h.Write([]byte(e.Target))
	h.Write([]byte{0})
	h.Write(e.Payload)
	return "derived:" + hex.EncodeToString(h.Sum(nil))
}

// Validate reports whether e can be journaled.
func (e Effect) Validate() error {
	if strings.TrimSpace(e.Kind) == "" || strings.TrimSpace(e.Target) == "" {
		return ErrInvalidEffect
	}
	return nil
}

func (e Effect) payloadHash() string {
	sum := sha256.Sum256(e.Payload)
	return hex.EncodeToString(sum[:])
}

// Op is the reconstructed state of one operation.
type Op struct {
	Key          string    `json:"key"`
	Kind         string    `json:"kind"`
	Target       string    `json:"target"`
	Payload      []byte    `json:"payload,omitempty"`
	PayloadHash  string    `json:"payload_hash"`
	State        State     `json:"state"`
	Attempts     int       `json:"attempts"`
	Reconciles   int       `json:"reconciles"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	LastError    string    `json:"last_error,omitempty"`
	TerminalNote string    `json:"terminal_note,omitempty"`
}

// entry is one line of the journal.
type entry struct {
	At          time.Time `json:"at"`
	Key         string    `json:"key"`
	Kind        string    `json:"kind,omitempty"`
	Target      string    `json:"target,omitempty"`
	Payload     string    `json:"payload_hash,omitempty"`
	PayloadData []byte    `json:"payload,omitempty"`
	State       State     `json:"state"`
	Attempt     int       `json:"attempt,omitempty"`
	Reconciles  int       `json:"reconciles,omitempty"`
	Error       string    `json:"error,omitempty"`
	Note        string    `json:"note,omitempty"`
}

// Ledger is an append-only effect journal. A Ledger is safe for concurrent use
// by goroutines and by other processes sharing the same file.
type Ledger struct {
	path string
	mu   sync.Mutex
	file *os.File
	lock *os.File
	ops  map[string]*Op
}

const (
	dirMode  = 0o700
	fileMode = 0o600
)

// Open opens (creating if needed) the journal at path.
func Open(path string) (*Ledger, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("effectledger: journal path is required")
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, dirMode); err != nil {
			return nil, fmt.Errorf("effectledger: create journal directory: %w", err)
		}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, fileMode)
	if err != nil {
		return nil, fmt.Errorf("effectledger: open journal: %w", err)
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, fileMode)
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("effectledger: open journal lock: %w", err)
	}
	l := &Ledger{path: path, file: file, lock: lock, ops: map[string]*Op{}}
	// Reload under the same lock every other read takes, so recovering a torn
	// tail cannot race a writer in another process.
	if err := l.withLock(func() error { return nil }); err != nil {
		file.Close()
		lock.Close()
		return nil, err
	}
	return l, nil
}

// Close releases the journal descriptors.
func (l *Ledger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return ErrClosed
	}
	err := l.file.Close()
	if l.lock != nil {
		if lerr := l.lock.Close(); lerr != nil {
			err = errors.Join(err, lerr)
		}
	}
	l.file = nil
	l.lock = nil
	return err
}

// withLock takes the process mutex and the cross-process lock, reloads the
// journal so entries written by another process are visible, then runs fn.
func (l *Ledger) withLock(fn func() error) error {
	if l == nil || l.file == nil || l.lock == nil {
		return ErrClosed
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := syscall.Flock(int(l.lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("effectledger: lock journal: %w", err)
	}
	defer func() { _ = syscall.Flock(int(l.lock.Fd()), syscall.LOCK_UN) }()
	if err := l.reload(); err != nil {
		return err
	}
	return fn()
}

func (l *Ledger) reload() error {
	data, err := os.ReadFile(l.path)
	if err != nil {
		return fmt.Errorf("effectledger: read journal: %w", err)
	}
	data, err = l.recoverTornTail(data)
	if err != nil {
		return err
	}
	ops := map[string]*Op{}
	for lineNo, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var e entry
		if err := json.Unmarshal(line, &e); err != nil {
			return fmt.Errorf("%w: line %d: %v", ErrCorrupt, lineNo+1, err)
		}
		if e.Key == "" {
			return fmt.Errorf("%w: line %d: key is missing", ErrCorrupt, lineNo+1)
		}
		applyEntry(ops, e)
	}
	l.ops = ops
	return nil
}

// recoverTornTail makes a crash in the middle of one append harmless. A
// journal whose last byte is not a newline holds either a torn write (drop it,
// since it was never acknowledged) or a complete entry whose newline was lost
// (keep it and restore the separator). A bad line anywhere else is real
// corruption and is reported.
func (l *Ledger) recoverTornTail(data []byte) ([]byte, error) {
	if len(data) == 0 || data[len(data)-1] == '\n' {
		return data, nil
	}
	cut := bytes.LastIndexByte(data, '\n') + 1
	var e entry
	if err := json.Unmarshal(bytes.TrimSpace(data[cut:]), &e); err != nil || e.Key == "" {
		if err := os.Truncate(l.path, int64(cut)); err != nil {
			return nil, fmt.Errorf("effectledger: recover torn journal tail: %w", err)
		}
		return data[:cut], nil
	}
	if _, err := l.file.Write([]byte("\n")); err != nil {
		return nil, fmt.Errorf("effectledger: restore journal separator: %w", err)
	}
	if err := l.file.Sync(); err != nil {
		return nil, fmt.Errorf("effectledger: sync recovered journal: %w", err)
	}
	return data, nil
}

func applyEntry(ops map[string]*Op, e entry) {
	op := ops[e.Key]
	if op == nil {
		op = &Op{Key: e.Key, CreatedAt: e.At}
		ops[e.Key] = op
	}
	if e.Kind != "" {
		op.Kind = e.Kind
	}
	if e.Target != "" {
		op.Target = e.Target
	}
	if e.Payload != "" {
		op.PayloadHash = e.Payload
	}
	if len(e.PayloadData) > 0 {
		op.Payload = append([]byte(nil), e.PayloadData...)
	}
	op.State = e.State
	op.UpdatedAt = e.At
	if e.Attempt > op.Attempts {
		op.Attempts = e.Attempt
	}
	if e.Reconciles > op.Reconciles {
		op.Reconciles = e.Reconciles
	}
	if e.Error != "" {
		op.LastError = e.Error
	}
	if e.Note != "" {
		op.TerminalNote = e.Note
	}
}

func (l *Ledger) append(e entry) error {
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("effectledger: encode entry: %w", err)
	}
	line = append(line, '\n')
	if _, err := l.file.Write(line); err != nil {
		return fmt.Errorf("effectledger: append journal: %w", err)
	}
	if err := l.file.Sync(); err != nil {
		return fmt.Errorf("effectledger: sync journal: %w", err)
	}
	applyEntry(l.ops, e)
	return nil
}

// Begin records a new attempt for e and returns the operation. It refuses a
// key whose operation is already Applied, and reports ErrUnresolved while an
// earlier attempt is Pending or Unknown. An operation last recorded
// NotApplied may begin a new attempt.
func (l *Ledger) Begin(e Effect) (Op, error) {
	if err := e.Validate(); err != nil {
		return Op{}, err
	}
	key := e.Key()
	payload := e.payloadHash()
	var out Op
	err := l.withLock(func() error {
		existing := l.ops[key]
		if existing != nil {
			if existing.Kind != e.Kind || existing.Target != e.Target || (existing.PayloadHash != "" && existing.PayloadHash != payload) {
				return ErrConflict
			}
			switch existing.State {
			case StateApplied:
				out = *existing
				return ErrAlreadyApplied
			case StatePending, StateUnknown:
				out = *existing
				return ErrUnresolved
			}
		}
		attempt := 1
		if existing != nil {
			attempt = existing.Attempts + 1
		}
		record := entry{Key: key, Kind: e.Kind, Target: e.Target, Payload: payload, State: StatePending, Attempt: attempt}
		if attempt == 1 {
			record.PayloadData = e.Payload
		}
		if err := l.append(record); err != nil {
			return err
		}
		out = *l.ops[key]
		return nil
	})
	return out, err
}

// Record writes a terminal outcome for key. Applied is terminal: a later
// record that would leave the Applied state is refused with ErrTerminal.
func (l *Ledger) Record(key string, outcome Outcome, errMsg string) (Op, error) {
	switch State(outcome) {
	case StateApplied, StateNotApplied, StateUnknown:
	default:
		return Op{}, fmt.Errorf("effectledger: outcome %q is not Applied, NotApplied or Unknown", outcome)
	}
	return l.record(key, State(outcome), errMsg, false)
}

// NoteReconcile increments the reconciliation count for key and keeps or
// records it as Unknown. It is how the gate bounds repeated attempts to learn
// the truth about an ambiguous operation.
func (l *Ledger) NoteReconcile(key, errMsg string) (Op, error) {
	return l.record(key, StateUnknown, errMsg, true)
}

func (l *Ledger) record(key string, state State, errMsg string, reconcile bool) (Op, error) {
	var out Op
	err := l.withLock(func() error {
		existing := l.ops[key]
		if existing == nil {
			return ErrNotFound
		}
		if existing.State == StateApplied && state != StateApplied {
			out = *existing
			return ErrTerminal
		}
		e := entry{Key: key, State: state, Attempt: existing.Attempts, Reconciles: existing.Reconciles, Error: errMsg}
		if reconcile {
			e.Reconciles++
		}
		if err := l.append(e); err != nil {
			return err
		}
		out = *l.ops[key]
		return nil
	})
	return out, err
}

// Lookup returns the operation for key.
func (l *Ledger) Lookup(key string) (Op, bool, error) {
	var out Op
	var found bool
	err := l.withLock(func() error {
		if existing := l.ops[key]; existing != nil {
			out, found = *existing, true
		}
		return nil
	})
	return out, found, err
}

// List returns every operation, ordered by key.
func (l *Ledger) List() ([]Op, error) {
	var out []Op
	err := l.withLock(func() error {
		keys := make([]string, 0, len(l.ops))
		for k := range l.ops {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out = make([]Op, 0, len(keys))
		for _, k := range keys {
			out = append(out, *l.ops[k])
		}
		return nil
	})
	return out, err
}

// Unresolved returns operations whose last update is at least its state's TTL
// old: Pending older than pendingTTL, Unknown older than unknownTTL. The
// result is ordered by key.
func (l *Ledger) Unresolved(now time.Time, pendingTTL, unknownTTL time.Duration) ([]Op, error) {
	var out []Op
	err := l.withLock(func() error {
		keys := make([]string, 0, len(l.ops))
		for k, op := range l.ops {
			ttl := time.Duration(0)
			switch op.State {
			case StatePending:
				ttl = pendingTTL
			case StateUnknown:
				ttl = unknownTTL
			default:
				continue
			}
			if now.Sub(op.UpdatedAt) >= ttl {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		out = make([]Op, 0, len(keys))
		for _, k := range keys {
			out = append(out, *l.ops[k])
		}
		return nil
	})
	return out, err
}
