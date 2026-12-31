package autobalance

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// The Flow panel's change log (hivecommons/hive#28692, plan step 2). Every
// cadence change the panel's Apply made is recorded with who asked for it,
// what moved, from, to and why, and each entry can be undone: undo puts the
// from-values back and is refused when somebody changed a value since. The
// apply and undo routes own that refusal; this file only keeps the record.
//
// It is the panel's own history, not an audit: the audit log keeps one line
// per action for ever, this keeps the whole change with its values for as
// long as the panel can still undo it.

const (
	// FlowChangeRetention is how long an entry stays readable.
	FlowChangeRetention = 30 * 24 * time.Hour
	// flowChangeMax caps the log; one entry is one applied advice.
	flowChangeMax  = 200
	flowChangeFile = "flow-changes.json"
)

// FlowChangeEntry is one applied advice.
type FlowChangeEntry struct {
	// ID names the entry for the undo endpoint. Opaque.
	ID string    `json:"id"`
	At time.Time `json:"at"`
	// Who asked for the change: the person who clicked, by the name the hive
	// authenticated, or flow controller once Auto applies by itself (step 3).
	Who     string   `json:"who"`
	Why     string   `json:"why,omitempty"`
	Changes []Change `json:"changes"`
	// Undone, and by whom and when, after an undo put the values back.
	Undone   bool      `json:"undone,omitempty"`
	UndoneBy string    `json:"undone_by,omitempty"`
	UndoneAt time.Time `json:"undone_at,omitzero"`
}

// FlowChangeLog keeps the entries in a directory; use OpenFlowChangeLog. A
// nil log or one without a directory records nothing and answers nothing.
type FlowChangeLog struct {
	dir string

	mu      sync.Mutex
	entries []FlowChangeEntry // oldest first
}

// OpenFlowChangeLog reads the log from dir. An empty dir keeps it in memory
// only.
func OpenFlowChangeLog(dir string) *FlowChangeLog {
	l := &FlowChangeLog{dir: dir}
	if dir == "" {
		return l
	}
	data, err := os.ReadFile(filepath.Join(dir, flowChangeFile))
	if err == nil {
		var entries []FlowChangeEntry
		if json.Unmarshal(data, &entries) == nil {
			l.entries = entries
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("flow change log unreadable; it starts anew", "error", err)
	}
	return l
}

// Record appends one entry and keeps the log bounded: by count, and by age,
// for an entry nobody can usefully undo any more.
func (l *FlowChangeLog) Record(e FlowChangeEntry) {
	if l == nil || e.ID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, e)
	if cut := len(l.entries) - flowChangeMax; cut > 0 {
		l.entries = append([]FlowChangeEntry{}, l.entries[cut:]...)
	}
	keep := e.At.Add(-FlowChangeRetention)
	for len(l.entries) > 0 && l.entries[0].At.Before(keep) {
		l.entries = l.entries[1:]
	}
	l.save()
}

// Entry copies one entry out by id.
func (l *FlowChangeLog) Entry(id string) (FlowChangeEntry, bool) {
	if l == nil {
		return FlowChangeEntry{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.entries {
		if e.ID == id {
			return e, true
		}
	}
	return FlowChangeEntry{}, false
}

// MarkUndone marks one entry undone. It reports whether there was one.
func (l *FlowChangeLog) MarkUndone(id, who string, at time.Time) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.entries {
		if l.entries[i].ID != id {
			continue
		}
		l.entries[i].Undone, l.entries[i].UndoneBy, l.entries[i].UndoneAt = true, who, at
		l.save()
		return true
	}
	return false
}

// Since lists the entries not older than that, newest first.
func (l *FlowChangeLog) Since(since time.Time) []FlowChangeEntry {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []FlowChangeEntry
	for i := len(l.entries) - 1; i >= 0; i-- {
		if l.entries[i].At.Before(since) {
			break
		}
		out = append(out, l.entries[i])
	}
	return out
}

// save writes the whole log. The caller holds l.mu.
func (l *FlowChangeLog) save() {
	if l.dir == "" {
		return
	}
	data, err := json.Marshal(l.entries)
	if err != nil {
		slog.Warn("flow change log not saved", "error", err)
		return
	}
	if err := os.MkdirAll(l.dir, 0o755); err != nil {
		slog.Warn("flow change log not saved", "error", err)
		return
	}
	if err := atomicfile.WriteFile(filepath.Join(l.dir, flowChangeFile), data, 0o600); err != nil {
		slog.Warn("flow change log not saved", "error", err)
	}
}
