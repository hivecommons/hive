package improve

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Store defaults.
const (
	// DefaultMaxSignals bounds the retained signal ring.
	DefaultMaxSignals = 5000
	// DefaultSignalRetention drops signals older than this.
	DefaultSignalRetention = 45 * 24 * time.Hour
	// DefaultMaxFiled bounds the retained filed-item records.
	DefaultMaxFiled = 300
	// FileName is the store file in the meetings data directory.
	FileName = "improve.json"
	// fileVersion is the on-disk format version.
	fileVersion = 1
	fileMode    = 0o600
	dirMode     = 0o700
)

// Ref identifies a filed item: a GitHub issue, or empty for a local-only
// record.
type Ref struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
	URL    string `json:"url,omitempty"`
}

// Empty reports whether the ref identifies no external item.
func (r Ref) Empty() bool { return r.Repo == "" && r.Number == 0 }

// Measurement is one before/after snapshot of a filed item's question
// cluster.
type Measurement struct {
	MeasuredAt time.Time `json:"measured_at"`
	// BeforeAsks and BeforeNegatives count the theme's signals in the window
	// before the item was filed; After* count them since.
	BeforeAsks      int `json:"before_asks"`
	BeforeNegatives int `json:"before_negatives"`
	AfterAsks       int `json:"after_asks"`
	AfterNegatives  int `json:"after_negatives"`
	// RateBefore and RateAfter are negatives/asks (0 when there were no
	// asks). DeltaPts is (RateAfter-RateBefore)*100.
	RateBefore float64 `json:"rate_before"`
	RateAfter  float64 `json:"rate_after"`
	DeltaPts   float64 `json:"delta_pts"`
	Note       string  `json:"note"`
}

// Filed is one improvement item the loop filed.
type Filed struct {
	Ref            Ref          `json:"ref"`
	Theme          string       `json:"theme"`
	Question       string       `json:"question"`
	Title          string       `json:"title"`
	Recommendation string       `json:"recommendation,omitempty"`
	FiledAt        time.Time    `json:"filed_at"`
	ClosedAt       *time.Time   `json:"closed_at,omitempty"`
	Measurement    *Measurement `json:"measurement,omitempty"`
	Annotated      bool         `json:"annotated,omitempty"`
}

// Status is a filed item's state for the dashboard: "open", "closed" or
// "unknown".
func (f Filed) Status() string {
	if f.ClosedAt != nil {
		return StateClosed
	}
	return StateOpen
}

// StoreOptions configure a Store.
type StoreOptions struct {
	// MaxSignals and Retention bound the signal ring; zero means the
	// defaults.
	MaxSignals int
	Retention  time.Duration
	MaxFiled   int
	Now        func() time.Time
	Logger     *slog.Logger
}

type storeFile struct {
	Version int      `json:"version"`
	Signals []Signal `json:"signals"`
	Filed   []Filed  `json:"filed"`
}

// Store is the bounded, per-hive signal and filed-item store. It is safe for
// concurrent use.
type Store struct {
	mu       sync.Mutex
	path     string
	opts     StoreOptions
	log      *slog.Logger
	signals  []Signal
	filed    []Filed
	lastSave time.Time
}

// saveEvery debounces per-turn persistence: a turn is a hot path, so the
// store is written at most this often while signals arrive.
const saveEvery = 30 * time.Second

// NewStore opens <path>. A missing file is empty; an unreadable one is an
// error so a damaged store is never silently replaced.
func NewStore(path string, opts StoreOptions) (*Store, error) {
	if opts.MaxSignals <= 0 {
		opts.MaxSignals = DefaultMaxSignals
	}
	if opts.Retention <= 0 {
		opts.Retention = DefaultSignalRetention
	}
	if opts.MaxFiled <= 0 {
		opts.MaxFiled = DefaultMaxFiled
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Store{path: path, opts: opts, log: log}
	if path == "" {
		return s, nil
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, dirMode); err != nil {
			return nil, fmt.Errorf("improve: creating dir: %w", err)
		}
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("improve: reading %s: %w", FileName, err)
	}
	var f storeFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("improve: decoding %s: %w", FileName, err)
	}
	s.signals = f.Signals
	s.filed = f.Filed
	s.pruneLocked()
	return s, nil
}

// RecordTurn records one turn signal.
func (s *Store) RecordTurn(sig Signal) {
	if sig.At.IsZero() {
		sig.At = s.opts.Now()
	}
	if sig.Outcome == "" {
		sig.Outcome = OutcomeAnswered
	}
	sig.Question = NormalizeQuestion(sig.Question)
	now := s.opts.Now()
	s.mu.Lock()
	s.insertLocked(sig)
	s.pruneLocked()
	var err error
	if now.Sub(s.lastSave) >= saveEvery {
		err = s.saveLocked()
		s.lastSave = now
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("[meetings] saving Betty improvement signals", "error", err)
	}
}

// insertLocked keeps the signal ring in chronological order by At, so a
// persist/reload round-trips a deterministic order. The common case is an
// append (the clock moves forward); an out-of-order signal is inserted at
// its sorted position. s.mu is held.
func (s *Store) insertLocked(sig Signal) {
	n := len(s.signals)
	if n == 0 || !sig.At.Before(s.signals[n-1].At) {
		s.signals = append(s.signals, sig)
		return
	}
	i := sort.Search(n, func(i int) bool { return !s.signals[i].At.Before(sig.At) })
	s.signals = append(s.signals, Signal{})
	copy(s.signals[i+1:], s.signals[i:])
	s.signals[i] = sig
}

// Flush writes the store now (a pass boundary or shutdown).
func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.saveLocked()
	s.lastSave = s.opts.Now()
	return err
}

// SignalsSince returns the signals at or after since, oldest first.
func (s *Store) SignalsSince(since time.Time) []Signal {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Signal, 0, len(s.signals))
	for _, sig := range s.signals {
		if !sig.At.Before(since) {
			out = append(out, sig)
		}
	}
	return out
}

// SignalCount returns how many signals are retained.
func (s *Store) SignalCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.signals)
}

// Filed returns the filed items, newest first.
func (s *Store) Filed() []Filed {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Filed, len(s.filed))
	copy(out, s.filed)
	return out
}

// AddFiled records a newly filed item.
func (s *Store) AddFiled(f Filed) {
	if f.FiledAt.IsZero() {
		f.FiledAt = s.opts.Now()
	}
	s.mu.Lock()
	s.filed = append(s.filed, f)
	s.pruneLocked()
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("[meetings] saving filed Betty improvement item", "error", err)
	}
}

// UpdateFiled replaces the record with the same Ref.
func (s *Store) UpdateFiled(f Filed) {
	s.mu.Lock()
	for i := range s.filed {
		if s.filed[i].Ref == f.Ref {
			s.filed[i] = f
			break
		}
	}
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("[meetings] saving Betty improvement measurement", "error", err)
	}
}

// pruneLocked drops old signals and old filed items; s.mu is held.
func (s *Store) pruneLocked() {
	cut := s.opts.Now().Add(-s.opts.Retention)
	kept := s.signals[:0]
	for _, sig := range s.signals {
		if sig.At.Before(cut) {
			continue
		}
		kept = append(kept, sig)
	}
	if len(kept) > s.opts.MaxSignals {
		kept = kept[len(kept)-s.opts.MaxSignals:]
	}
	s.signals = kept
	if len(s.filed) > s.opts.MaxFiled {
		s.filed = s.filed[len(s.filed)-s.opts.MaxFiled:]
	}
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(storeFile{Version: fileVersion, Signals: s.signals, Filed: s.filed}, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.path, data)
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".improve-*")
	if err != nil {
		return fmt.Errorf("improve: temp file: %w", err)
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, fileMode)
	}
	if werr == nil {
		werr = os.Rename(name, path)
	}
	if werr != nil {
		_ = os.Remove(name)
		return fmt.Errorf("improve: writing %s: %w", FileName, werr)
	}
	return nil
}
