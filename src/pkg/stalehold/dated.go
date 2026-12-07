package stalehold

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// Dated holds: an issue or PR held until a calendar date ("cut over on
// 2026-11-16") is raised for reconciliation once that date has passed, so
// a person either closes it (the work happened) or re-pins it with a new
// date. Like the rest of this package it is bookkeeping only: it never
// lifts a hold and never writes to a forge.

// pinnedDatePattern matches an ISO calendar date (YYYY-MM-DD) standing on
// its own as a word, not inside a longer run of digits or letters.
var pinnedDatePattern = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2})\b`)

// PinnedDate returns the latest valid ISO date (YYYY-MM-DD, UTC midnight)
// written in text. The latest wins because a hold that names several dates
// lasts until the last of them.
func PinnedDate(text string) (time.Time, bool) {
	var latest time.Time
	for _, m := range pinnedDatePattern.FindAllStringSubmatch(text, -1) {
		d, err := time.Parse(time.DateOnly, m[1])
		if err != nil {
			continue
		}
		if d.After(latest) {
			latest = d
		}
	}
	return latest, !latest.IsZero()
}

// DatedObservation is one held issue or PR from the current pass.
type DatedObservation struct {
	Repo   string
	Number int
	// Type is "issue" or "pr".
	Type   string
	Title  string
	Labels []string
}

// DatedAction raises one held item whose pinned date has passed.
type DatedAction struct {
	Repo   string
	Number int
	Type   string
	Title  string
	Labels []string
	// Pinned is the date the hold names.
	Pinned time.Time
	// Overdue is how long ago the pinned day ended.
	Overdue time.Duration
}

// PinnedKey is the date as the ledger records it.
func (a DatedAction) PinnedKey() string { return a.Pinned.Format(time.DateOnly) }

type datedEntry struct {
	// NotifiedPin is the pinned date a reconciliation was raised for.
	NotifiedPin string    `json:"notified_pin,omitempty"`
	LastSeen    time.Time `json:"last_seen"`
}

// DatedStore is the on-disk ledger of raised dated holds. All methods are
// safe for concurrent use.
type DatedStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]*datedEntry
}

// LoadDated reads the dated-hold ledger at path. A missing or corrupt file
// yields an empty store; an empty path keeps it in memory.
func LoadDated(path string) *DatedStore {
	s := &DatedStore{path: path, entries: map[string]*datedEntry{}}
	if path == "" {
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	var m map[string]*datedEntry
	if json.Unmarshal(data, &m) == nil && m != nil {
		for k, e := range m {
			if e == nil {
				delete(m, k)
			}
		}
		s.entries = m
	}
	return s
}

// Sweep returns every held item whose pinned date has passed and has not
// yet been raised for that date. A pinned day counts as passed once it has
// fully ended in UTC. A new date in the title (a re-pin) re-arms the item.
func (s *DatedStore) Sweep(obs []DatedObservation, now time.Time) []DatedAction {
	s.mu.Lock()
	defer s.mu.Unlock()
	var actions []DatedAction
	changed := false
	for _, o := range obs {
		if o.Number <= 0 || o.Repo == "" {
			continue
		}
		key := Key(o.Repo, o.Number)
		pinned, ok := PinnedDate(o.Title)
		overdue := now.Sub(pinned.Add(24 * time.Hour))
		if !ok || overdue < 0 {
			if _, had := s.entries[key]; had {
				delete(s.entries, key)
				changed = true
			}
			continue
		}
		e := s.entries[key]
		if e == nil {
			e = &datedEntry{}
			s.entries[key] = e
		}
		e.LastSeen = now
		changed = true
		if e.NotifiedPin == pinned.Format(time.DateOnly) {
			continue
		}
		actions = append(actions, DatedAction{
			Repo: o.Repo, Number: o.Number, Type: o.Type, Title: o.Title, Labels: o.Labels,
			Pinned: pinned, Overdue: overdue,
		})
	}
	for k, e := range s.entries {
		if now.Sub(e.LastSeen) > PruneAfter {
			delete(s.entries, k)
			changed = true
		}
	}
	if changed {
		s.saveLocked()
	}
	return actions
}

// MarkNotified records that the reconciliation for pin was delivered.
func (s *DatedStore) MarkNotified(repo string, number int, pin string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[Key(repo, number)]
	if e == nil {
		return
	}
	e.NotifiedPin = pin
	s.saveLocked()
}

func (s *DatedStore) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(s.path), ledgerDirMode) != nil {
		return
	}
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, data, ledgerFileMode) == nil {
		_ = os.Rename(tmp, s.path)
	}
}
