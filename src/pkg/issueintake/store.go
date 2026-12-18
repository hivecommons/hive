package issueintake

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// Ledger defaults.
const (
	// DefaultMaxEntries bounds the retained filed-message records; older
	// entries are dropped first. It is hours of phone-typed ideas, not a
	// chat archive.
	DefaultMaxEntries = 1000
	// DefaultRetention drops entries older than this. A replay after this
	// window falls back to CreateIssue's exact-title reuse.
	DefaultRetention = 45 * 24 * time.Hour
)

// LedgerEntry is one filed message.
type LedgerEntry struct {
	// Key is the ledger key: transport and message id.
	Key     string    `json:"key"`
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	URL     string    `json:"url"`
	FiledAt time.Time `json:"filed_at"`
}

// Ledger is the filed-message idempotency store: one entry per transport
// message id, so a retried delivery never files twice. It is a single JSON
// file written atomically; a nil *Ledger keeps entries in memory only.
type Ledger struct {
	mu      sync.Mutex
	path    string
	entries map[string]LedgerEntry
	order   []string
	max     int
	keep    time.Duration
}

// OpenLedger loads the ledger at path, creating it when absent. An empty
// path keeps everything in memory.
func OpenLedger(path string) (*Ledger, error) {
	l := &Ledger{
		path:    path,
		entries: map[string]LedgerEntry{},
		max:     DefaultMaxEntries,
		keep:    DefaultRetention,
	}
	if path == "" {
		return l, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return l, nil
		}
		return nil, fmt.Errorf("intake ledger: read: %w", err)
	}
	if len(data) == 0 {
		return l, nil
	}
	var stored []LedgerEntry
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("intake ledger: parse: %w", err)
	}
	for _, e := range stored {
		if e.Key == "" {
			continue
		}
		if _, seen := l.entries[e.Key]; !seen {
			l.order = append(l.order, e.Key)
		}
		l.entries[e.Key] = e
	}
	return l, nil
}

// ledgerKey is the idempotency key: transport and message id, so two
// transports may reuse an id without colliding.
func ledgerKey(m Message) string {
	return m.Transport + ":" + m.MessageID
}

// lookup returns the entry for a key.
func (l *Ledger) lookup(key string) (LedgerEntry, bool) {
	if l == nil {
		return LedgerEntry{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	return e, ok
}

// record stores an entry, bounds the ledger and writes it through. A nil
// ledger records in memory (a nil ledger records nothing).
func (l *Ledger) record(e LedgerEntry) error {
	if l == nil {
		return nil
	}
	if e.Key == "" {
		return fmt.Errorf("intake ledger: empty key")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, seen := l.entries[e.Key]; !seen {
		l.order = append(l.order, e.Key)
	}
	l.entries[e.Key] = e
	l.compact(time.Now())
	return l.write()
}

// compact drops entries past the retention window, then the oldest past
// max. Caller holds mu.
func (l *Ledger) compact(now time.Time) {
	cut := now.Add(-l.keep)
	keep := make([]string, 0, len(l.order))
	for _, k := range l.order {
		if e, ok := l.entries[k]; ok && e.FiledAt.After(cut) {
			keep = append(keep, k)
			continue
		}
		delete(l.entries, k)
	}
	l.order = keep
	if len(l.order) > l.max {
		drop := l.order[:len(l.order)-l.max]
		for _, k := range drop {
			delete(l.entries, k)
		}
		l.order = append([]string(nil), l.order[len(l.order)-l.max:]...)
	}
}

// write persists the ledger atomically. Caller holds mu.
func (l *Ledger) write() error {
	if l.path == "" {
		return nil
	}
	stored := make([]LedgerEntry, 0, len(l.order))
	for _, k := range l.order {
		stored = append(stored, l.entries[k])
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("intake ledger: marshal: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return fmt.Errorf("intake ledger: dir: %w", err)
	}
	if err := atomicfile.WriteFile(l.path, data, 0o600); err != nil {
		return fmt.Errorf("intake ledger: write: %w", err)
	}
	return nil
}
