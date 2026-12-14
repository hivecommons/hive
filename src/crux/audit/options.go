package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

// Option adjusts how a chain is read and verified. The defaults are this
// package's own contract: the hash member is named "hash" and a chain starts
// at seq 1 with no prev_hash. Options exist so a chain written to another
// contract built on the same hash (SHA-256 over the RFC 8785 form of the row
// with its hash member removed) can be verified and extended without
// rewriting it; hivecommons/hive#22904.
type Option func(*options)

type options struct {
	hashField string
	anchored  bool
}

func newOptions(opts []Option) options {
	o := options{hashField: fieldHash}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// WithHashField names the member that carries a row's hash, for example
// "row_hash". An empty name keeps the default, "hash". The named member is
// the one removed before hashing, so every other member of the row, including
// ones Record does not know about, stays covered.
func WithHashField(name string) Option {
	return func(o *options) {
		if name != "" {
			o.hashField = name
		}
	}
}

// WithAnchoredStart accepts a chain whose oldest row is not its genesis row:
// a first row with seq greater than 1 that carries a prev_hash, as left by
// rotating or pruning the oldest rows. The prev_hash of that row is taken on
// trust and reported as Report.Anchor. A first row without a prev_hash must
// still have seq 1.
func WithAnchoredStart() Option {
	return func(o *options) { o.anchored = true }
}

// VerifyWith is Verify with options.
func VerifyWith(path string, opts ...Option) (Report, error) {
	f, err := os.Open(path)
	if err != nil {
		return Report{}, fmt.Errorf("audit: open journal: %w", err)
	}
	defer f.Close()
	return VerifyReaderWith(path, f, opts...)
}

// VerifyReaderWith is VerifyReader with options.
func VerifyReaderWith(name string, r io.Reader, opts ...Option) (Report, error) {
	return verifyReader(name, r, newOptions(opts))
}

// NewFileSinkWith returns a sink for path that reads and writes the hash
// under the member WithHashField names. Head decodes only seq, prev_hash and
// the hash member, so rows may carry any other members. Records it appends
// carry the Record members plus the hash under that name.
func NewFileSinkWith(path string, opts ...Option) *FileSink {
	s := NewFileSink(path)
	s.hashField = newOptions(opts).hashField
	return s
}

// encodeRecord marshals rec with its hash stored under field.
func encodeRecord(rec Record, field string) ([]byte, error) {
	line, err := json.Marshal(rec)
	if err != nil || field == "" || field == fieldHash {
		return line, err
	}
	obj, err := decodeObject(line)
	if err != nil {
		return nil, err
	}
	delete(obj, fieldHash)
	if rec.Hash != "" {
		obj[field] = rec.Hash
	}
	return json.Marshal(obj)
}

// decodeObject parses one JSON object, keeping numbers exact.
func decodeObject(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("record is not a JSON object")
	}
	return obj, nil
}

// headRecord returns the newest row of path read with the hash under field.
func headRecord(path, field string) (Record, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, ErrEmpty
	}
	if err != nil {
		return Record{}, fmt.Errorf("audit: open journal: %w", err)
	}
	defer f.Close()
	var last []byte
	err = readLines(f, func(line []byte) error {
		last = append(last[:0], line...)
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	if last == nil {
		return Record{}, ErrEmpty
	}
	obj, err := decodeObject(last)
	if err != nil {
		return Record{}, fmt.Errorf("audit: decode journal line: %w", err)
	}
	var rec Record
	if n, ok := obj[fieldSeq].(json.Number); ok {
		if rec.Seq, err = strconv.ParseUint(string(n), 10, 64); err != nil {
			return Record{}, fmt.Errorf("audit: newest record seq %q is not a positive integer", n)
		}
	}
	rec.PrevHash, _ = obj[fieldPrevHash].(string)
	rec.Hash, _ = obj[field].(string)
	if rec.Seq == 0 || rec.Hash == "" {
		return Record{}, fmt.Errorf("%w: newest record has no seq or %s to chain from", ErrInvalidRecord, field)
	}
	return rec, nil
}
