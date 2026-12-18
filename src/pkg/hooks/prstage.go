package hooks

import (
	"sync"
	"time"
)

// StageChange is one observed move of a pull request's stage: a stage
// transition from the stage pass, a stalled-flag flip, or an operator
// reroute. The emitting site reports it; the installed StageEmitter turns it
// into a pr_stage_changed Payload that the dispatcher fires.
//
// It is deliberately free of dispatcher state so a site that observes a move
// deep inside the sweeps (pkg/github/automerge) or a request handler
// (pkg/dashboard) can report it without holding a dispatcher. The composition
// root installs the emitter (cmd/hive/hookwire.go), and an uninstalled
// emitter makes every report a no-op — a hive with no hooks pays nothing.
type StageChange struct {
	// Repo is owner/name.
	Repo string
	// Number is the PR number, without a "#".
	Number int
	// Title and URL are the PR's title and html_url, "" when unknown.
	Title string
	URL   string
	// Author is the PR author's login, "" when unknown.
	Author string
	// AuthorKind is human, clanker or hive; "" when unknown.
	AuthorKind string
	// From and To are stage slugs ("needs-author", "returned-to-contributor")
	// or the pseudo-stage "stalled" on a stalled-flag flip.
	From string
	To   string
	// EnteredAt is when the stage store recorded the stage in To, zero when
	// unknown.
	EnteredAt time.Time
	// ObservedAt is when the change was observed.
	ObservedAt time.Time
}

// StageChangeEmitter delivers a StageChange. It is called synchronously from
// the observing site, so it must not block on delivery: the installed emitter
// hands the payload to the dispatcher's asynchronous Fire.
type StageChangeEmitter func(StageChange)

var (
	stageEmitterMu sync.RWMutex
	stageEmitter   StageChangeEmitter
)

// SetStageChangeEmitter installs the process-wide stage-change emitter. The
// composition root calls it once at startup, after the hook dispatcher is
// built; passing nil disarms it. It replaces any previous emitter, so tests
// can install a fake and restore the previous one.
func SetStageChangeEmitter(emit StageChangeEmitter) {
	stageEmitterMu.Lock()
	defer stageEmitterMu.Unlock()
	stageEmitter = emit
}

// EmitStageChange reports one observed stage move to the installed emitter.
// It is nil-safe: with no emitter installed (no hooks configured, or a bare
// test embedding) the report is dropped.
func EmitStageChange(change StageChange) {
	stageEmitterMu.RLock()
	emit := stageEmitter
	stageEmitterMu.RUnlock()
	if emit != nil {
		emit(change)
	}
}
