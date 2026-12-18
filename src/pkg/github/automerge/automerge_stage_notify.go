package automerge

import (
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// StageChangeEmitter is the hooks seam the stage pass reports observed PR
// stage moves through.
type StageChangeEmitter = hooks.StageChangeEmitter

// stageStalledSlug is the pseudo-stage a stalled-flag flip names on its
// stalled side; the other side is the PR's real stage slug.
const stageStalledSlug = "stalled"

// emitStageChange reports one observed PR stage move. An Engine built with its
// own emitter (tests) uses it; otherwise the process-wide emitter installed by
// cmd/hive/hookwire.go delivers it to the hook dispatcher. Both are nil-safe,
// so a hive with no hooks pays nothing.
func (c *Engine) emitStageChange(change hooks.StageChange) {
	if c != nil && c.stageChangeEmitter != nil {
		c.stageChangeEmitter(change)
		return
	}
	hooks.EmitStageChange(change)
}

// stageChangeEvent builds the pr_stage_changed identity for obs. entered_at
// comes from the stage store's record after the observation; a missing record
// leaves it zero rather than guessing.
func stageChangeEvent(obs stageObservation, from, to string, store *stagelabels.Store, now time.Time) hooks.StageChange {
	change := hooks.StageChange{
		Repo:       obs.Display,
		Number:     obs.Number,
		Title:      obs.Title,
		URL:        obs.URL,
		Author:     obs.Author,
		AuthorKind: obs.AuthorKind.String(),
		From:       from,
		To:         to,
		ObservedAt: now,
	}
	if rec, ok := store.Get(stageKey(obs.Owner, obs.Repo, obs.Number)); ok {
		change.EnteredAt = rec.EnteredAt
	}
	return change
}

// stageStallSeen remembers, process-wide, the stalled flag each PR last
// reported to the stage pass so a flip into or out of stalled fires once.
//
// It is process-wide (sharedStageStallSeen) rather than per-Engine because
// every sweep builds a fresh Engine: a per-Engine map would forget every flag
// between passes and either fire on every pass or never. A key's first
// observation is recorded silently, so the first pass after a restart — when
// the map is empty and a stalled PR's flag is simply what it is — fires
// nothing, and only a real flip fires.
type stageStallSeen struct {
	mu   sync.Mutex
	seen map[string]bool
}

func newStageStallSeen() *stageStallSeen {
	return &stageStallSeen{seen: map[string]bool{}}
}

// sharedStageStallSeen is the tracker production uses (see stageStallSeen).
var sharedStageStallSeen = newStageStallSeen()

func (c *Engine) stallSeenOrShared() *stageStallSeen {
	if c != nil && c.stallSeen != nil {
		return c.stallSeen
	}
	return sharedStageStallSeen
}

// flip records stalled for key and reports the previous value and whether the
// key was already known. known is false on the first observation of key, which
// is what suppresses the startup firing.
func (s *stageStallSeen) flip(key string, stalled bool) (prev, known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	prev, known = s.seen[key]
	s.seen[key] = stalled
	return prev, known
}

// forget drops key, so a PR that left the pipeline is seeded afresh if it
// comes back and no stale flag produces a phantom flip.
func (s *stageStallSeen) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seen, key)
}
