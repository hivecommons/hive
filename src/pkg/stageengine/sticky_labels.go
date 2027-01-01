package stageengine

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// Sticky label removal (hivecommons/hive#20979): a whose-turn label a person
// takes off an item stays off until the item's state changes or a new commit
// lands. The reconciler remembers, per item, which model labels it saw on the
// item and under which state; a label that was there and is now gone without
// the hive having removed it was taken off by someone else, and is recorded as
// a suppression keyed by (item, label) with that state's fingerprint. The
// record also carries who removed it (read from the item's timeline by the
// injected StickyRemovalActor hook, since comparing label reads cannot tell a
// person from a bot) plus the state and head it was bound to.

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
//
// The record answers the four questions a maintainer asks about a removed
// whose-turn label: who took it off (RemovedBy, or RemovedByBot for an
// automation identity), when (RemovedAt), under which workflow state (State)
// and at which head commit (HeadSHA). State and HeadSHA mirror the two facts
// inside Fingerprint so the record reads on its own; all added fields are
// optional, so a state file written before them loads unchanged.
type StickyRemoval struct {
	Fingerprint string    `json:"fingerprint"`
	RemovedAt   time.Time `json:"removed_at"`
	// RemovedBy is the login of the human whose `unlabeled` event took the
	// label off. Empty when the removal came from automation or could not be
	// attributed; RemovedByBot tells those two apart.
	RemovedBy string `json:"removed_by,omitempty"`
	// RemovedByBot is true when the item's timeline attributes the removal to
	// a bot or GitHub App rather than a person.
	RemovedByBot bool `json:"removed_by_bot,omitempty"`
	// State and HeadSHA are the workflow state and head commit the removal
	// was bound to, copied out of Fingerprint.
	State   string `json:"state,omitempty"`
	HeadSHA string `json:"head_sha,omitempty"`
}

// StickyPass is the item state a manual removal is bound to.
type StickyPass struct {
	// Fingerprint is the opaque key a suppression survives while unchanged.
	Fingerprint string
	// State and HeadSHA mirror the workflow state and head commit inside
	// Fingerprint, for the record.
	State   string
	HeadSHA string
}

// RemovalActor is who an item's label timeline attributes a removal to.
type RemovalActor struct {
	// Login is the actor's login; empty when the timeline did not name one.
	Login string
	// Bot is true when the actor is an automation identity (a GitHub App or
	// a `[bot]` account).
	Bot bool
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
	// seenSaved is each item's SeenAt as last written to (or read from) the
	// file, doubling as the tombstone for keys this process dropped, so a
	// peer pod's stale copy is not merged back (hivecommons/hive#25959).
	seenSaved map[string]time.Time
}

// OpenStickyLabels loads the memory at path ("" keeps it in memory only). A
// missing or unreadable file starts empty.
func OpenStickyLabels(path string) *StickyLabels {
	s := &StickyLabels{path: path, items: map[string]*stickyItem{}, seenSaved: map[string]time.Time{}}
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
	s.markSeenSavedLocked()
	return s
}

// stickyPass is the state a removal is bound to: the head commit and
// everything the model state is derived from.
func stickyPass(f Facts, d Decision) StickyPass {
	head := ""
	if f.PR != nil {
		head = f.PR.HeadSHA
	}
	return StickyPass{
		Fingerprint: fmt.Sprintf("%s|%s|%s|%t|%t|%t", head, d.ModelState, d.Stage, f.Open, f.Merged, f.Draft),
		State:       d.ModelState,
		HeadSHA:     head,
	}
}

// Filter observes one pass for key and returns the labels of want that may be
// written, the labels it dropped because a person removed them, and the
// labels it newly recorded as removed this pass (whose actor the caller may
// still resolve). current is the item's labels as read; pass is the state
// the removals are bound to.
func (s *StickyLabels) Filter(key string, merged bool, current, want []string, pass StickyPass, observedAt, now time.Time) (allowed, dropped, recorded []string) {
	fp := pass.Fingerprint
	if s == nil {
		return want, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if merged {
		s.dropTombstoneLocked(key, now)
		delete(s.items, key)
		s.saveLocked()
		return want, nil, nil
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
				it.Suppressed[l] = StickyRemoval{Fingerprint: fp, RemovedAt: now, State: pass.State, HeadSHA: pass.HeadSHA}
				recorded = append(recorded, l)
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
	return allowed, dropped, recorded
}

// RecordRemover fills in who the item's timeline says took label off key. It
// is called after Filter reports the label as newly recorded, and only
// updates a suppression still bound to pass, so a pass that already cleared
// or re-bound it is never touched. A zero actor (the caller could not resolve
// one) leaves the record as "unknown", which is why it is a no-op.
func (s *StickyLabels) RecordRemover(key, label string, pass StickyPass, actor RemovalActor) {
	if s == nil || (actor.Login == "" && !actor.Bot) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	it := s.items[key]
	if it == nil {
		return
	}
	lower := strings.ToLower(strings.TrimSpace(label))
	sup, ok := it.Suppressed[lower]
	if !ok || sup.Fingerprint != pass.Fingerprint {
		return
	}
	if actor.Bot {
		sup.RemovedBy = ""
		sup.RemovedByBot = true
	} else {
		sup.RemovedBy = actor.Login
		sup.RemovedByBot = false
	}
	it.Suppressed[lower] = sup
	s.saveLocked()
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

// Forget drops what is recorded for key, used when the setting is off for
// that item's workflow only (hivecommons/hive#28680).
func (s *StickyLabels) Forget(key string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[key]; !ok {
		return
	}
	s.dropTombstoneLocked(key, time.Now())
	delete(s.items, key)
	s.saveLocked()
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
	now := time.Now()
	for k := range s.items {
		s.dropTombstoneLocked(k, now)
	}
	s.items = map[string]*stickyItem{}
	s.saveLocked()
}

func (s *StickyLabels) pruneLocked(now time.Time) {
	for k, it := range s.items {
		if now.Sub(it.SeenAt) > StickyLabelTTL {
			s.dropTombstoneLocked(k, now)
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
		s.dropTombstoneLocked(oldest, now)
		delete(s.items, oldest)
	}
}

// Save persists the memory now. It rides the same cross-process-safe write
// as every mutation (see saveLocked), for callers that want the file to
// reflect the in-memory state at a chosen moment.
func (s *StickyLabels) Save() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

// saveLocked writes the memory through the cross-process-safe path
// (hivecommons/hive#25959): a best-effort lock on the store's lock file, a
// re-read and merge of whatever the peer pod on the same ReadWriteMany
// volume persisted since this process's last write, then an atomic replace
// through pkg/atomicfile — a unique temp name, fsync, rename and a
// directory sync, where the old fixed path+".tmp" let two pods rename each
// other's partial write into place. Errors are returned and logged: the
// old silent drop left a failed write indistinguishable from a saved one.
// Callers hold s.mu.
func (s *StickyLabels) saveLocked() error {
	if s == nil || s.path == "" {
		return nil
	}
	unlock := atomicfile.Lock(s.path+".lock", stickyLabelLockWait)
	if unlock == nil {
		slog.Warn("sticky-label store lock unavailable; writing merged state unserialized", "path", s.path)
	} else {
		defer unlock()
	}
	s.mergeFromDiskLocked()
	data, err := json.Marshal(s.items)
	if err != nil {
		slog.Warn("sticky-label store marshal failed", "path", s.path, "error", err)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		slog.Warn("sticky-label store directory unavailable", "path", s.path, "error", err)
		return err
	}
	if err := atomicfile.WriteFile(s.path, data, 0o644); err != nil {
		slog.Warn("sticky-label store write failed", "path", s.path, "error", err)
		return err
	}
	s.markSeenSavedLocked()
	return nil
}

// stickyLabelLockWait bounds how long a save waits for the store's
// cross-process lock: the wait happens under s.mu inside a reconciler pass,
// so a wedged peer pod must not stall it for long.
var stickyLabelLockWait = 2 * time.Second

// mergeFromDiskLocked folds items another pod persisted since this
// process's last write into s.items. Per key: an item we do not hold is
// adopted when it is newer than the SeenAt this process last knew for it
// (seenSaved doubles as the tombstone for dropped keys); an item we both
// hold is replaced by the on-disk copy only when its SeenAt is newer — both
// pods run the same pass over the same items, so the newer observation is
// the one a single writer would have applied last. A missing, unreadable
// or torn file adds nothing; the write that follows replaces it. Callers
// hold s.mu.
func (s *StickyLabels) mergeFromDiskLocked() {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var disk map[string]*stickyItem
	if err := json.Unmarshal(data, &disk); err != nil {
		slog.Warn("sticky-label store file unreadable; rewriting it from memory", "path", s.path, "error", err)
		return
	}
	for k, it := range disk {
		if it == nil {
			continue
		}
		cur, ok := s.items[k]
		if !ok {
			if it.SeenAt.After(s.seenSaved[k]) {
				s.items[k] = it
			}
			continue
		}
		if it.SeenAt.After(cur.SeenAt) {
			s.items[k] = it
		}
	}
}

// markSeenSavedLocked notes the SeenAt the file now holds for every item.
// Keys that have left the store keep their tombstone (see
// dropTombstoneLocked), so a peer pod's stale copy of an item this process
// dropped is not adopted back by the next merge. Callers hold s.mu.
func (s *StickyLabels) markSeenSavedLocked() {
	seen := make(map[string]time.Time, len(s.items)+len(s.seenSaved))
	for k, at := range s.seenSaved {
		if _, live := s.items[k]; !live {
			seen[k] = at
		}
	}
	for k, it := range s.items {
		if it != nil {
			seen[k] = it.SeenAt
		}
	}
	s.seenSaved = seen
}

// dropTombstoneLocked records that key left the store at now, so a peer
// pod's copy of the item — written before this process dropped it — is not
// merged back in by the next save. A copy the peer observed and persisted
// after now is still adopted: the item may genuinely have come back.
// Callers hold s.mu.
func (s *StickyLabels) dropTombstoneLocked(key string, now time.Time) {
	s.seenSaved[key] = now
}
