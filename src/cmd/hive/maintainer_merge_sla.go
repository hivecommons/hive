package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Maintainer-merge escalation SLA (hivecommons/hive#21367).
//
// merge-eligible.json's needs_maintainer_merge list holds PRs that are green
// and governor-eligible but that the contributor lane refuses to let the
// merge relay land because no lane vouches for the author (tier "none",
// no verified claim). Only agents read that list, so a fix PR for a red
// nightly could sit there for weeks without a person hearing of it. This
// ledger times each PR's wait on the list and raises it to a person once,
// well inside a 48h SLA.

// maintainerMergeSLA is the promise: a PR waiting on a maintainer merge
// reaches a person within this long of first being listed.
const maintainerMergeSLA = 48 * time.Hour

// maintainerMergeEscalateAfter is when the raise is sent: half the SLA, so a
// missed tick, a restart or a slow notifier still lands inside it.
const maintainerMergeEscalateAfter = maintainerMergeSLA / 2

// maintainerMergeForgetAfter is how long a PR may be absent from the list
// before its wait is forgotten. A short absence (a pending head, a lane gate
// that could not be read on one tick) must not restart the clock.
const maintainerMergeForgetAfter = 24 * time.Hour

const maintainerMergeLedgerPath = "/data/metrics/maintainer-merge-sla.json"

// maintainerMergeWaiting is one needs_maintainer_merge row as
// merge-eligible.json records it.
type maintainerMergeWaiting struct {
	Number  int    `json:"number"`
	Repo    string `json:"repo"`
	Title   string `json:"title"`
	HeadSHA string `json:"head_sha,omitempty"`
	Reason  string `json:"reason"`
}

type maintainerMergeEntry struct {
	maintainerMergeWaiting
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	Notified  time.Time `json:"notified,omitempty"`
}

// maintainerMergeDue is a PR whose wait crossed maintainerMergeEscalateAfter
// and has not been raised yet.
type maintainerMergeDue struct {
	maintainerMergeWaiting
	Waited time.Duration
}

type maintainerMergeSLAStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]*maintainerMergeEntry
}

var (
	maintainerMergeStoreOnce sync.Once
	maintainerMergeStore     *maintainerMergeSLAStore
)

func getMaintainerMergeSLAStore() *maintainerMergeSLAStore {
	maintainerMergeStoreOnce.Do(func() {
		maintainerMergeStore = loadMaintainerMergeSLAStore(maintainerMergeLedgerPath)
	})
	return maintainerMergeStore
}

// loadMaintainerMergeSLAStore reads the ledger at path. A missing or corrupt
// file yields an empty store; an empty path keeps it in memory.
func loadMaintainerMergeSLAStore(path string) *maintainerMergeSLAStore {
	s := &maintainerMergeSLAStore{path: path, entries: map[string]*maintainerMergeEntry{}}
	if path == "" {
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	var m map[string]*maintainerMergeEntry
	if json.Unmarshal(data, &m) == nil {
		for k, e := range m {
			if e != nil {
				s.entries[k] = e
			}
		}
	}
	return s
}

func maintainerMergeKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(strings.TrimSpace(repo)), number)
}

// sweep folds this tick's needs_maintainer_merge rows into the ledger and
// returns the PRs due to be raised, marking them raised. Each PR is raised
// once per wait: the blocker is the author's trust, which a new head does
// not change.
func (s *maintainerMergeSLAStore) sweep(rows []maintainerMergeWaiting, now time.Time) []maintainerMergeDue {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []maintainerMergeDue
	for _, row := range rows {
		if strings.TrimSpace(row.Repo) == "" || row.Number <= 0 {
			continue
		}
		key := maintainerMergeKey(row.Repo, row.Number)
		e := s.entries[key]
		if e == nil {
			e = &maintainerMergeEntry{FirstSeen: now}
			s.entries[key] = e
		}
		e.maintainerMergeWaiting = row
		e.LastSeen = now
		if waited := now.Sub(e.FirstSeen); e.Notified.IsZero() && waited >= maintainerMergeEscalateAfter {
			e.Notified = now
			due = append(due, maintainerMergeDue{maintainerMergeWaiting: row, Waited: waited})
		}
	}
	for key, e := range s.entries {
		if now.Sub(e.LastSeen) > maintainerMergeForgetAfter {
			delete(s.entries, key)
		}
	}
	s.saveLocked()
	sort.Slice(due, func(i, j int) bool {
		if due[i].Repo != due[j].Repo {
			return due[i].Repo < due[j].Repo
		}
		return due[i].Number < due[j].Number
	})
	return due
}

func (s *maintainerMergeSLAStore) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(s.path), 0o755) != nil {
		return
	}
	atomicWrite(s.path, data)
}

// readNeedsMaintainerMerge returns the needs_maintainer_merge rows of the
// merge-eligible.json at path, or nil when it cannot be read.
func readNeedsMaintainerMerge(path string) []maintainerMergeWaiting {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var payload struct {
		NeedsMaintainer []maintainerMergeWaiting `json:"needs_maintainer_merge"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return nil
	}
	return payload.NeedsMaintainer
}

// maintainerMergeMessage is the notification a raised PR sends.
func maintainerMergeMessage(d maintainerMergeDue) string {
	return fmt.Sprintf("%s#%d (%s) has been green and merge-eligible for %s, but the contributor lane will not let the hive merge it: %s. "+
		"A maintainer can review and merge it, or a trusted merger can admit the current head with dashboard Approve or `/hive decision approve`.",
		d.Repo, d.Number, d.Title, staleHoldDuration(d.Waited), d.Reason)
}

// runMaintainerMergeSLA raises every PR that has waited on a maintainer
// merge past maintainerMergeEscalateAfter to a person, once. send nil (no
// notification channel) still logs the raise.
func runMaintainerMergeSLA(rows []maintainerMergeWaiting, store *maintainerMergeSLAStore, send func(title, message string), now time.Time, logger *slog.Logger) {
	if store == nil {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	for _, d := range store.sweep(rows, now) {
		if send != nil {
			send("Green PR waiting on a maintainer merge", maintainerMergeMessage(d))
		}
		if logger != nil {
			// Info, not Warn: a policy-refused merge is an expected outcome that
			// already reaches a person via send. A Warn per PR trips the fleet
			// self-report (unclassified_error_repeated) when several cross the
			// threshold together.
			logger.Info("PR waiting on a maintainer merge raised to a person", "repo", d.Repo, "pr", d.Number,
				"head_sha", d.HeadSHA, "waited", staleHoldDuration(d.Waited), "reason", d.Reason)
		}
	}
}
