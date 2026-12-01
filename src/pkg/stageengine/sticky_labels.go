package stageengine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Sticky label removal (hivecommons/hive#20979): a whose-turn label a person
// takes off an item stays off until the item's state changes or a new commit
// lands. The reconciler remembers, per item, which model labels it saw on the
// item and under which state; a label that was there and is now gone without
// the hive having removed it was taken off by someone else, and is recorded as
// a suppression keyed by (item, label) with that state's fingerprint.

const (
	// StickyLabelFile is the file under the data root that holds the memory.
	StickyLabelFile = "sticky-label-removals.json"
	// StickyLabelTTL is how long an item's memory survives without a pass
	// touching it; older entries are pruned so the file cannot grow forever.
	StickyLabelTTL = 30 * 24 * time.Hour
	// stickyLabelMaxItems caps the number of remembered items.
	stickyLabelMaxItems = 5000
)

// StickyRemoval is one recorded manual removal.
type StickyRemoval struct {
	Fingerprint string    `json:"fingerprint"`
	RemovedAt   time.Time `json:"removed_at"`
}

type stickyItem struct {
	// Applied maps a lower-cased model label the hive saw on the item to the
	// fingerprint it was seen under.
	Applied    map[string]string        `json:"applied,omitempty"`
	Suppressed map[string]StickyRemoval `json:"suppressed,omitempty"`
	SeenAt     time.Time                `json:"seen_at"`
	// WrittenAt is when the hive last wrote this item's labels; facts
	// observed before it may predate the write and are not evidence.
	WrittenAt time.Time `json:"written_at,omitempty"`
}

// StickyLabels persists the manual-removal memory. A nil *StickyLabels is an
// inert store.
type StickyLabels struct {
	path string
	mu   sync.Mutex
	// items is keyed by Ref.Key().
	items map[string]*stickyItem
}

// OpenStickyLabels loads the memory at path ("" keeps it in memory only). A
// missing or unreadable file starts empty.
func OpenStickyLabels(path string) *StickyLabels {
	s := &StickyLabels{path: path, items: map[string]*stickyItem{}}
	if path == "" {
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	var items map[string]*stickyItem
	if json.Unmarshal(data, &items) == nil && items != nil {
		s.items = items
	}
	return s
}

// stickyFingerprint is the state a removal is bound to: the head commit and
// everything the model state is derived from.
func stickyFingerprint(f Facts, d Decision) string {
	head := ""
	if f.PR != nil {
		head = f.PR.HeadSHA
	}
	return fmt.Sprintf("%s|%s|%s|%t|%t|%t", head, d.ModelState, d.Stage, f.Open, f.Merged, f.Draft)
}

// Filter observes one pass for key and returns the labels of want that may be
// written, plus the labels it dropped because a person removed them. current
// is the item's labels as read; fp is the pass's state fingerprint.
func (s *StickyLabels) Filter(key string, merged bool, current, want []string, fp string, observedAt, now time.Time) (allowed, dropped []string) {
	if s == nil {
		return want, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if merged {
		delete(s.items, key)
		s.saveLocked()
		return want, nil
	}
	it := s.items[key]
	if it == nil {
		it = &stickyItem{}
	}
	present := map[string]bool{}
	for _, l := range current {
		present[strings.ToLower(strings.TrimSpace(l))] = true
	}
	changed := false
	if !observedAt.Before(it.WrittenAt) {
		for l, was := range it.Applied {
			if !present[l] && was == fp {
				if it.Suppressed == nil {
					it.Suppressed = map[string]StickyRemoval{}
				}
				it.Suppressed[l] = StickyRemoval{Fingerprint: fp, RemovedAt: now}
				changed = true
			}
		}
	}
	for l, sup := range it.Suppressed {
		if sup.Fingerprint != fp || present[l] {
			delete(it.Suppressed, l)
			changed = true
		}
	}
	for _, l := range want {
		lower := strings.ToLower(strings.TrimSpace(l))
		if _, ok := it.Suppressed[lower]; ok {
			dropped = append(dropped, l)
			continue
		}
		allowed = append(allowed, l)
	}
	// What the hive may expect to find next pass: wanted labels that are on the
	// item now. Labels the hive adds are recorded by Wrote.
	applied := map[string]string{}
	for _, l := range want {
		lower := strings.ToLower(strings.TrimSpace(l))
		if present[lower] {
			applied[lower] = fp
		}
	}
	if len(applied) != len(it.Applied) {
		changed = true
	} else {
		for l, v := range applied {
			if it.Applied[l] != v {
				changed = true
			}
		}
	}
	it.Applied = applied
	it.SeenAt = now
	s.items[key] = it
	if changed {
		s.pruneLocked(now)
		s.saveLocked()
	}
	return allowed, dropped
}

// Wrote records the hive's own write for key: the labels it added are now
// expected on the item, and facts older than the write are not evidence of a
// removal. Removals the hive made never create a suppression because they are
// not in the expected set.
func (s *StickyLabels) Wrote(key, fp string, added, removed []string, now time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	it := s.items[key]
	if it == nil {
		it = &stickyItem{}
		s.items[key] = it
	}
	if it.Applied == nil {
		it.Applied = map[string]string{}
	}
	for _, l := range added {
		it.Applied[strings.ToLower(strings.TrimSpace(l))] = fp
	}
	for _, l := range removed {
		delete(it.Applied, strings.ToLower(strings.TrimSpace(l)))
	}
	it.WrittenAt = now
	it.SeenAt = now
	s.saveLocked()
}

// Suppressed returns the labels currently suppressed on key, for tests and
// diagnostics.
func (s *StickyLabels) Suppressed(key string) map[string]StickyRemoval {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]StickyRemoval{}
	if it := s.items[key]; it != nil {
		for l, v := range it.Suppressed {
			out[l] = v
		}
	}
	return out
}

// Reset forgets everything, used when the setting is turned off so a later
// turn-on starts from what the item looks like then.
func (s *StickyLabels) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		return
	}
	s.items = map[string]*stickyItem{}
	s.saveLocked()
}

func (s *StickyLabels) pruneLocked(now time.Time) {
	for k, it := range s.items {
		if now.Sub(it.SeenAt) > StickyLabelTTL {
			delete(s.items, k)
		}
	}
	for len(s.items) > stickyLabelMaxItems {
		oldest, oldestAt := "", time.Time{}
		for k, it := range s.items {
			if oldest == "" || it.SeenAt.Before(oldestAt) {
				oldest, oldestAt = k, it.SeenAt
			}
		}
		delete(s.items, oldest)
	}
}

func (s *StickyLabels) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.Marshal(s.items)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}
