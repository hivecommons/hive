package claims

import (
	"strings"
	"time"
)

// The actor trail extends the claim ledger record (hivecommons/hive#22377)
// with the middle stages of the Spek pipeline. A claim names the holder, but
// the item was also filed by a decomposer and later folded into one PR by the
// consolidator; before this the monitor could only see the agent that pushed
// the commit. The trail is append-only, lives on the same per-issue record the
// claim gate already writes and persists, and is read-only metadata: it never
// changes a claim decision, a merge gate or a lane lease.
const (
	// TrailStageFiled is a child split out of its root.
	TrailStageFiled = "filed"
	// TrailStageClaimed is a holder taking the item.
	TrailStageClaimed = "claimed"
	// TrailStageConsolidated is the consolidator folding children into one
	// work package / PR.
	TrailStageConsolidated = "consolidated"
	// TrailStageCarried is the PR that carries the item.
	TrailStageCarried = "carried"

	// TrailRoleDecomposer is the role that split a child out of its root.
	TrailRoleDecomposer = "decomposer"
	// TrailRoleSpektacular is the role that produced and filed a Spek task.
	TrailRoleSpektacular = "spektacular"
	// TrailRoleClaim is the ordinary claim stage.
	TrailRoleClaim = "claim"
	// TrailRoleConsolidator is the role that folded children into one PR.
	TrailRoleConsolidator = "consolidator"
)

// TrailLimit caps how many entries one issue's trail keeps, oldest dropped
// first. A family is re-evaluated on every kick, so the cap keeps the record
// bounded without losing the stages a reader needs.
const TrailLimit = 24

// TrailEntry is one recorded actor event for an item.
type TrailEntry struct {
	// Stage is one of the TrailStage constants.
	Stage string `json:"stage"`
	// Role is the pipeline role that acted (decomposer, spektacular,
	// consolidator, claim), "" when only the stage is known.
	Role string `json:"role,omitempty"`
	// Actor is the agent, holder or process identity that acted.
	Actor string `json:"actor,omitempty"`
	// At is when the event happened; zero when unknown.
	At time.Time `json:"at,omitempty"`
	// RootRepo / Root name the root RFC a child was filed from.
	RootRepo string `json:"root_repo,omitempty"`
	Root     int    `json:"root,omitempty"`
	// PRRepo / PR name the pull request that consolidated or carried the
	// item.
	PRRepo string `json:"pr_repo,omitempty"`
	PR     int    `json:"pr,omitempty"`
	// Children are the child issue numbers a consolidation folded in.
	Children []int `json:"children,omitempty"`
}

// RecordTrail appends an actor event to the item's ledger record. Malformed
// entries are ignored. An entry identical to one already recorded (same
// stage, role, actor, root and PR) is not appended twice, so a bundle that is
// re-evaluated on every kick does not grow the trail.
func (l *Ledger) RecordTrail(repo string, issue int, e TrailEntry) {
	if l == nil || issue <= 0 {
		return
	}
	repo = strings.TrimSpace(repo)
	e.Stage = strings.TrimSpace(e.Stage)
	if repo == "" || e.Stage == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordTrailLocked(Key(repo, issue), e)
	// The in-memory record still stands when a persist fails, exactly like a
	// claim that did not reach disk. Visibility must never fail a caller.
	_ = l.saveLocked()
}

// Trail returns the item's actor trail, oldest first. A copy is returned so a
// caller cannot mutate the ledger's state.
func (l *Ledger) Trail(repo string, issue int) []TrailEntry {
	if l == nil || issue <= 0 {
		return nil
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.trail[Key(repo, issue)]
	if len(list) == 0 {
		return nil
	}
	return append([]TrailEntry(nil), list...)
}

// recordTrailLocked appends e under key. The caller holds l.mu.
func (l *Ledger) recordTrailLocked(key string, e TrailEntry) {
	if l.trail == nil {
		l.trail = map[string][]TrailEntry{}
	}
	list := l.trail[key]
	for _, have := range list {
		if sameTrailEntry(have, e) {
			return
		}
	}
	list = append(list, e)
	if len(list) > TrailLimit {
		list = list[len(list)-TrailLimit:]
	}
	l.trail[key] = list
}

// sameTrailEntry reports whether two entries describe the same actor event,
// ignoring the timestamp.
func sameTrailEntry(a, b TrailEntry) bool {
	return a.Stage == b.Stage && a.Role == b.Role && a.Actor == b.Actor &&
		a.RootRepo == b.RootRepo && a.Root == b.Root &&
		a.PRRepo == b.PRRepo && a.PR == b.PR
}
