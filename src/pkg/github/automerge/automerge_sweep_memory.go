package automerge

import (
	"sync"
	"time"
)

// sweepMemory is what the lanes remember across sweeps about a PR head:
// the merge-forward tried on it, an update-branch or merge-forward GitHub
// refused for lack of the workflows permission, a merge GitHub refused
// (automerge_merge_refusal.go), the holds already logged, and each lane's
// last verdict on the head for the merge train (noteMergeTrainOutcome).
//
// It is shared by every engine built over the same GitHub client, not kept
// on one engine. The hive runs the queued, trusted-author and contributor
// lanes every minute on a one-shot engine (SweepTrustedAuthorAutoMerges,
// SweepContributorLaneAutoMerges, cmd/hive runAutoMergeSweepIfDue), next to
// the long-lived self-authored loop, so a mark on the engine was empty
// again on the next tick: projectbluefin fsdk-containers#508 sent the same
// refused update-branch to GitHub every ~75 s, and the "logged once per
// head" holds were logged every sweep. The merge-train verdicts had the
// same gap: the one-shot contributor lane never saw the long-lived loop's
// `contributor-lane:no-linked-issue` on projectbluefin utah-packages#1222,
// so it seated the PR in a train (080, queued-behind) on the passes the
// other one parked it at 090, and the stage dampener absorbed the flip.
//
// An engine over a transport that does not share state (the sweep's test
// fakes, a nil transport) keeps its own memory, as before. A read-only
// evaluation (IntegrationEligibility) gets its own too, so a probe that
// cannot act never marks a head as tried.
type sweepMemory struct {
	// onceMu guards once and holdsLogged: key -> when it was last used.
	onceMu      sync.Mutex
	once        map[string]time.Time
	holdsLogged map[string]time.Time
	// mergeRefusalsMu guards mergeRefusals (automerge_merge_refusal.go).
	mergeRefusalsMu sync.Mutex
	mergeRefusals   map[string]mergeRefusal
	// mergeTrainVerdictsMu guards mergeTrainVerdicts
	// (automerge_merge_train.go). It is a leaf lock: it may be taken while
	// an engine holds its mergeTrainMu, never the other way round.
	mergeTrainVerdictsMu sync.Mutex
	// mergeTrainVerdicts remembers, per lane and PR, the last head whose
	// verdict keeps it from fronting (or riding) a train.
	mergeTrainVerdicts map[string]mergeTrainVerdict
	// strictBasesMu guards strictBases (automerge_branch_updates.go):
	// owner/repo -> when GitHub last reported one of its pull requests
	// behind, which it does only for a base that requires up-to-date
	// branches.
	strictBasesMu sync.Mutex
	strictBases   map[string]time.Time
	// trainPR is the open train pull requests and their cooldowns
	// (automerge_train_pull_request.go), under its own lock.
	trainPR trainPRState
	// headOutOfSync is when a pull request's head was first seen to differ
	// from its branch's tip (automerge_head_out_of_sync.go), under onceMu.
	headOutOfSync map[string]time.Time
}

// sweepMemoryStateName is the name the memory is kept under on the client
// (hgithub.Client.SharedState).
const sweepMemoryStateName = "automerge.sweep-memory"

// sweepMemoryIdle is how long a once-per-head mark nothing has used stays:
// past it the PR merged, closed or moved to another head long ago.
const sweepMemoryIdle = 24 * time.Hour

// sweepMemoryPruneAt is the entry count at which idle marks are dropped on
// the next insert.
const sweepMemoryPruneAt = 1024

func newSweepMemory() *sweepMemory { return &sweepMemory{} }

// sharedSweepMemory returns the memory the transport keeps for every engine
// built over it, or nil when it keeps none.
func sharedSweepMemory(transport Transport) *sweepMemory {
	provider, ok := transport.(interface {
		SharedState(name string, build func() any) any
	})
	if !ok {
		return nil
	}
	m, _ := provider.SharedState(sweepMemoryStateName, func() any { return newSweepMemory() }).(*sweepMemory)
	return m
}

// memory returns the engine's sweep memory, building a private one for an
// engine not made by New.
func (c *Engine) memory() *sweepMemory {
	c.sweepMemoryOnce.Do(func() {
		if c.sweepMemory == nil {
			c.sweepMemory = newSweepMemory()
		}
	})
	return c.sweepMemory
}

// markOnce records key and reports whether this is its first use.
func (m *sweepMemory) markOnce(key string, now time.Time) bool {
	m.onceMu.Lock()
	defer m.onceMu.Unlock()
	if _, ok := m.once[key]; ok {
		m.once[key] = now
		return false
	}
	m.once = sweepMemoryInsert(m.once, key, now)
	return true
}

// hasOnce reports whether key was recorded.
func (m *sweepMemory) hasOnce(key string, now time.Time) bool {
	m.onceMu.Lock()
	defer m.onceMu.Unlock()
	if _, ok := m.once[key]; !ok {
		return false
	}
	m.once[key] = now
	return true
}

// forgetOnce drops key, so the next markOnce for it is a first use again.
func (m *sweepMemory) forgetOnce(key string) {
	m.onceMu.Lock()
	defer m.onceMu.Unlock()
	delete(m.once, key)
}

// markHoldLogged records a logged hold and reports whether this is its
// first report.
func (m *sweepMemory) markHoldLogged(key string, now time.Time) bool {
	m.onceMu.Lock()
	defer m.onceMu.Unlock()
	if _, ok := m.holdsLogged[key]; ok {
		m.holdsLogged[key] = now
		return false
	}
	m.holdsLogged = sweepMemoryInsert(m.holdsLogged, key, now)
	return true
}

// sweepMemoryInsert adds key to set, first dropping marks idle past
// sweepMemoryIdle once the set is large. The caller holds the lock.
func sweepMemoryInsert(set map[string]time.Time, key string, now time.Time) map[string]time.Time {
	if set == nil {
		set = make(map[string]time.Time)
	}
	if len(set) >= sweepMemoryPruneAt {
		for k, at := range set {
			if now.Sub(at) >= sweepMemoryIdle {
				delete(set, k)
			}
		}
	}
	set[key] = now
	return set
}
