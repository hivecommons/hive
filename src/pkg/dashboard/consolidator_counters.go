package dashboard

import (
	"encoding/json"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Durable consolidator counters (hivecommons/hive#25157).
//
// The consolidator is three mechanisms: dispatch-time work bundling
// (pkg/scheduler/workbundle.go), stack-carried PR recognition
// (pkg/github/workbundle_stack.go) and issue folding (the issue-request
// watcher). requestWatcher.consolidated counts folds since the process
// started, and the audit files rotate, so neither can tell an operator
// "nothing happened" from "this never ran". These counters are bumped once
// per audit row at write time (AuditLog.logRecordAt) and persisted beside
// the PR throughput counters, the same way, so they survive a restart and
// audit log rotation.
//
// Bundling and stack recognition re-run every kick and enumeration. Their
// rows carry an event_key; the counters remember the keys they counted,
// and a row whose key was already counted is dropped from the audit log as
// well, so a restart (whose first pass re-decides everything) neither
// double-counts nor double-writes. Folds carry no key: every fold row is
// its own event.

// consolidatorCountersPath is where the counters persist. A var (not const)
// only so tests can redirect it, mirroring prThroughputCountersPath.
var consolidatorCountersPath = "/data/consolidator-counters.json"

// consolidatorSeenCap bounds the remembered event keys. When it is reached
// the oldest keys are forgotten; a decision that old repeating would count
// again, which is the price of a bounded file.
const consolidatorSeenCap = 8192

// consolidatorActions are the audit actions the counters count.
var consolidatorActions = map[string]bool{
	ghpkg.AuditActionConsolidatorBundleGrouped: true,
	ghpkg.AuditActionConsolidatorBundleSkipped: true,
	ghpkg.AuditActionConsolidatorStackCarried:  true,
	ghpkg.AuditActionConsolidatorStackReleased: true,
	ghpkg.AuditActionAgentIssueFolded:          true,
}

// ConsolidatorCounters are the durable totals behind the /api/status
// consolidator block.
type ConsolidatorCounters struct {
	BundlesGrouped int64 `json:"bundles_grouped"`
	BundlesSkipped int64 `json:"bundles_skipped"`
	StackCarried   int64 `json:"stack_carried"`
	StackReleased  int64 `json:"stack_released"`
	IssuesFolded   int64 `json:"issues_folded"`
	// Since is the RFC3339 timestamp of the oldest event counted.
	Since string `json:"since,omitempty"`
	// Seen maps each counted event_key to the timestamp it was counted at.
	Seen map[string]string `json:"seen,omitempty"`
}

// add counts one audit entry. It reports false only for a consolidator row
// whose event_key was already counted: the caller drops that row.
func (c *ConsolidatorCounters) add(e AuditEntry) bool {
	if !consolidatorActions[e.Action] {
		return true
	}
	if key := strings.TrimSpace(parseAuditDetailAttrs(e.Detail)["event_key"]); key != "" {
		if _, dup := c.Seen[key]; dup {
			return false
		}
		if c.Seen == nil {
			c.Seen = map[string]string{}
		}
		c.Seen[key] = e.Timestamp
		c.pruneSeen()
	}
	switch e.Action {
	case ghpkg.AuditActionConsolidatorBundleGrouped:
		c.BundlesGrouped++
	case ghpkg.AuditActionConsolidatorBundleSkipped:
		c.BundlesSkipped++
	case ghpkg.AuditActionConsolidatorStackCarried:
		c.StackCarried++
	case ghpkg.AuditActionConsolidatorStackReleased:
		c.StackReleased++
	case ghpkg.AuditActionAgentIssueFolded:
		c.IssuesFolded++
	}
	if c.Since == "" || (e.Timestamp != "" && e.Timestamp < c.Since) {
		c.Since = e.Timestamp
	}
	return true
}

// pruneSeen forgets the oldest keys once Seen exceeds consolidatorSeenCap.
func (c *ConsolidatorCounters) pruneSeen() {
	if len(c.Seen) <= consolidatorSeenCap {
		return
	}
	keys := make([]string, 0, len(c.Seen))
	for k := range c.Seen {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if c.Seen[keys[i]] != c.Seen[keys[j]] {
			return c.Seen[keys[i]] < c.Seen[keys[j]]
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys[:len(keys)-consolidatorSeenCap] {
		delete(c.Seen, k)
	}
}

// loadConsolidatorCounters restores the counters from countersPath and makes
// it their persistence target. With no readable file yet they are seeded
// once from the audit files at auditPath and written out; from then on only
// logRecordAt bumps them.
func (a *AuditLog) loadConsolidatorCounters(countersPath, auditPath string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.consolidatorCountersPath = countersPath
	if data, err := os.ReadFile(countersPath); err == nil {
		var c ConsolidatorCounters
		if json.Unmarshal(data, &c) == nil {
			a.consolidatorCounters = c
			return
		}
	}
	var seeded ConsolidatorCounters
	for _, e := range a.actionsSince(time.Time{}, func(action string) bool { return consolidatorActions[action] }, nil, auditPath) {
		seeded.add(e)
	}
	a.consolidatorCounters = seeded
	a.persistConsolidatorCountersLocked()
}

// noteConsolidator counts a consolidator audit entry and persists the
// counters. It reports false when the entry repeats a counted event_key and
// must not be written. Callers must hold a.mu.
func (a *AuditLog) noteConsolidator(e AuditEntry) bool {
	if !consolidatorActions[e.Action] {
		return true
	}
	if !a.consolidatorCounters.add(e) {
		return false
	}
	a.persistConsolidatorCountersLocked()
	return true
}

// persistConsolidatorCountersLocked writes the counters atomically (temp
// file + rename). Callers must hold a.mu.
func (a *AuditLog) persistConsolidatorCountersLocked() {
	if a.consolidatorCountersPath == "" {
		return
	}
	data, err := json.Marshal(a.consolidatorCounters)
	if err != nil {
		return
	}
	tmp := a.consolidatorCountersPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		slog.Error("consolidator counters write failed", "error", err)
		return
	}
	if err := os.Rename(tmp, a.consolidatorCountersPath); err != nil {
		slog.Error("consolidator counters rename failed", "error", err)
	}
}

// ConsolidatorStatus is the /api/status consolidator block: the durable
// counts of every consolidator mechanism (hivecommons/hive#25157).
type ConsolidatorStatus struct {
	// BundlesGrouped counts consolidator_bundle_grouped rows: children
	// grouped into one work package, or late children joining a held one.
	BundlesGrouped int64 `json:"bundles_grouped"`
	// BundlesSkipped counts consolidator_bundle_skipped rows: a family kept
	// separate (root blocked, or a separate directive on the root).
	BundlesSkipped int64 `json:"bundles_skipped"`
	// StackCarried counts consolidator_stack_carried rows.
	StackCarried int64 `json:"stack_carried"`
	// StackReleased counts consolidator_stack_released rows.
	StackReleased int64 `json:"stack_released"`
	// IssuesFolded counts agent_issue_folded rows; unlike
	// requestWatcher.consolidated it does not reset on restart.
	IssuesFolded int64 `json:"issues_folded"`
	// Since is the oldest event counted, "" while nothing has been.
	Since string `json:"since,omitempty"`
	// Durable is false when the counters have no file to persist to (no
	// /data volume): they then count since process start only.
	Durable bool `json:"durable"`
}

// ConsolidatorStatus returns the durable consolidator counts.
func (a *AuditLog) ConsolidatorStatus() ConsolidatorStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.consolidatorCounters
	return ConsolidatorStatus{
		BundlesGrouped: c.BundlesGrouped,
		BundlesSkipped: c.BundlesSkipped,
		StackCarried:   c.StackCarried,
		StackReleased:  c.StackReleased,
		IssuesFolded:   c.IssuesFolded,
		Since:          c.Since,
		Durable:        a.consolidatorCountersPath != "",
	}
}

// consolidatorStatus is the /api/status block; nil without an audit log.
func (s *Server) consolidatorStatus() *ConsolidatorStatus {
	if s == nil || s.audit == nil {
		return nil
	}
	st := s.audit.ConsolidatorStatus()
	return &st
}
