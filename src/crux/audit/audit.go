// Package audit keeps an append-only, tamper-evident record of actions.
//
// Every record carries its position (Seq), the hash of the record before it
// (PrevHash) and its own hash (Hash). The hash is SHA-256 over the RFC 8785
// (JCS) canonical form of the record with Hash removed. Editing a record
// breaks its hash; removing, inserting or reordering records breaks the next
// record's PrevHash and Seq. Verify checks the whole chain offline.
//
// The zero value of a Record is not valid: Actor, Subject and Action are
// caller-defined strings, and Detail is an opaque JSON value. The package
// puts no meaning on any of them.
package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Chain member names. They are part of the on-disk contract.
const (
	fieldSeq      = "seq"
	fieldAt       = "at"
	fieldActor    = "actor"
	fieldSubject  = "subject"
	fieldAction   = "action"
	fieldDetail   = "detail"
	fieldPrevHash = "prev_hash"
	fieldHash     = "hash"
)

// ErrEmpty reports that a sink holds no records yet.
var ErrEmpty = errors.New("audit: chain is empty")

// ErrInvalidRecord reports a record that cannot be chained.
var ErrInvalidRecord = errors.New("audit: record is invalid")

// Record is one entry in a chain.
type Record struct {
	Seq      uint64          `json:"seq"`
	At       time.Time       `json:"at"`
	Actor    string          `json:"actor"`
	Subject  string          `json:"subject"`
	Action   string          `json:"action"`
	Detail   json.RawMessage `json:"detail,omitempty"`
	PrevHash string          `json:"prev_hash,omitempty"`
	Hash     string          `json:"hash,omitempty"`
}

func (r Record) validate() error {
	if r.Action == "" {
		return fmt.Errorf("%w: action is required", ErrInvalidRecord)
	}
	if len(bytes.TrimSpace(r.Detail)) > 0 && !json.Valid(r.Detail) {
		return fmt.Errorf("%w: detail is not JSON", ErrInvalidRecord)
	}
	return nil
}

// HashRecord returns the hash a record must carry: lowercase hex SHA-256 over
// the canonical JSON of the record with the hash member removed. Seq,
// PrevHash, At and Detail are all covered.
func HashRecord(r Record) (string, error) {
	if err := r.validate(); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		return "", fmt.Errorf("audit: encode record: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return "", fmt.Errorf("audit: decode record: %w", err)
	}
	return hashObject(obj)
}

// Sink stores chained records. Head returns the newest record so the chain can
// continue from it; it returns ErrEmpty when no record exists.
type Sink interface {
	Append(ctx context.Context, rec Record) error
	Head(ctx context.Context) (Record, error)
}

// Chain appends records to a sink, assigning Seq, At, PrevHash and Hash.
// A Chain is safe for concurrent use by goroutines.
type Chain struct {
	mu   chan struct{}
	sink Sink
}

// Open returns a Chain backed by a JSON-lines file at path.
func Open(path string) (*Chain, error) {
	return NewChain(NewFileSink(path))
}

// NewChain returns a Chain backed by sink.
func NewChain(sink Sink) (*Chain, error) {
	if sink == nil {
		return nil, errors.New("audit: sink is required")
	}
	c := &Chain{sink: sink, mu: make(chan struct{}, 1)}
	c.mu <- struct{}{}
	return c, nil
}

// Append chains rec onto the sink and returns the stored form.
func (c *Chain) Append(ctx context.Context, rec Record) (Record, error) {
	if c == nil || c.sink == nil {
		return Record{}, errors.New("audit: nil chain")
	}
	<-c.mu
	defer func() { c.mu <- struct{}{} }()

	if err := rec.validate(); err != nil {
		return Record{}, err
	}
	head, err := c.sink.Head(ctx)
	switch {
	case errors.Is(err, ErrEmpty):
		rec.Seq = 1
		rec.PrevHash = ""
	case err != nil:
		return Record{}, err
	default:
		rec.Seq = head.Seq + 1
		rec.PrevHash = head.Hash
	}
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	} else {
		rec.At = rec.At.UTC()
	}
	hash, err := HashRecord(rec)
	if err != nil {
		return Record{}, err
	}
	rec.Hash = hash
	if err := c.sink.Append(ctx, rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// Head returns the newest record in the chain.
func (c *Chain) Head(ctx context.Context) (Record, error) {
	if c == nil || c.sink == nil {
		return Record{}, errors.New("audit: nil chain")
	}
	return c.sink.Head(ctx)
}

// FileSink appends records to a JSON-lines file. Each record is one line,
// written with a single append and synced before Append returns.
type FileSink struct {
	path string
	mu   chan struct{}
	// hashField is the member the hash is stored under; "" means fieldHash.
	hashField string
}

// NewFileSink returns a sink for path. The file and its parent directory are
// created on first use.
func NewFileSink(path string) *FileSink {
	s := &FileSink{path: path, mu: make(chan struct{}, 1)}
	s.mu <- struct{}{}
	return s
}

func (s *FileSink) lock()   { <-s.mu }
func (s *FileSink) unlock() { s.mu <- struct{}{} }

// Append writes rec as one JSON line and syncs it.
func (s *FileSink) Append(_ context.Context, rec Record) error {
	if s == nil || s.path == "" {
		return errors.New("audit: file sink has no path")
	}
	line, err := encodeRecord(rec, s.hashField)
	if err != nil {
		return fmt.Errorf("audit: encode record: %w", err)
	}
	line = append(line, '\n')
	s.lock()
	defer s.unlock()
	if err := ensureParent(s.path); err != nil {
		return err
	}
	f, err := openAppend(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("audit: append record: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("audit: sync record: %w", err)
	}
	return nil
}

// Head returns the newest record in the file, or ErrEmpty when there is none.
func (s *FileSink) Head(_ context.Context) (Record, error) {
	if s == nil || s.path == "" {
		return Record{}, errors.New("audit: file sink has no path")
	}
	s.lock()
	defer s.unlock()
	if s.hashField != "" && s.hashField != fieldHash {
		return headRecord(s.path, s.hashField)
	}
	recs, err := readRecords(s.path)
	if err != nil {
		return Record{}, err
	}
	if len(recs) == 0 {
		return Record{}, ErrEmpty
	}
	return recs[len(recs)-1], nil
}
