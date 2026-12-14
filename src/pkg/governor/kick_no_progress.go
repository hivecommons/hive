package governor

// No-progress kick ledger (hivecommons/hive#22337).
//
// RecordKickOutcome already classifies how a kicked turn ended, and
// RecordKickFailure backs a continuous re-kick off to continuousBackoffCap.
// Neither compares consecutive kicks, so a model that answered the same
// prompt against the same head with the same no-op outcome was re-kicked at
// the cap indefinitely. This file adds the missing comparison: on delivery the
// governor remembers the kick's (prompt hash, head SHA) and the item refs it
// carried; on turn end it feeds (that key, outcome kind) to a bounded
// kickoutcome.Ledger. When the same non-progressing outcome repeats
// escalate_after times in a row, the governor parks the agent's item through
// the observer (the host labels it needs-human with one comment) and reports
// the key as suppressed so the dispatcher drops an identical message instead
// of typing it into the pane again.
//
// The ledger and the pending key are in-memory. A restart forgets them; the
// doc says so, and the only cost is that a loop resumes for one more run
// before escalating again.

import (
	"fmt"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/kickoutcome"
)

// noProgressBlockedKey is the suppression reason prefix the dispatcher sees.
const noProgressBlockedKey = "no_progress"

// KickKey is the input half of a kick's identity: the instruction it carried
// and the head the agent was pointed at.
type KickKey = kickoutcome.Key

// NoProgressEscalation is one run of identical no-op kicks that crossed the
// threshold. The host parks each Ref (or reports the agent when it has none).
type NoProgressEscalation struct {
	Agent      string
	PromptHash string
	HeadSHA    string
	Outcome    string
	Count      int
	Repo       string
	Refs       []string
	At         time.Time
}

// NoProgressObserver is called once per escalated run, AFTER the governor's
// lock is released. It may block; the governor does not wait on it.
type NoProgressObserver func(NoProgressEscalation)

// kickKeyInfo is the key information recordKickKeyed carries through the
// common recordKick path.
type kickKeyInfo struct {
	hasKey bool
	key    KickKey
	repo   string
	refs   []string
	kickAt time.Time
}

// pendingKickKey is the key of the most recently delivered kick for an agent,
// waiting for its turn-end outcome.
type pendingKickKey struct {
	key    KickKey
	repo   string
	refs   []string
	kickAt time.Time
}

// parkedNoProgress is a key the ledger escalated. Identical kicks are dropped
// until the key changes (a new prompt or head) or a progressing outcome
// arrives.
type parkedNoProgress struct {
	key     KickKey
	outcome string
	count   int
	repo    string
	refs    []string
	at      time.Time
}

// SetKickNoProgressObserver installs the park callback. Safe to call before or
// after the governor starts; the observer runs outside the governor lock.
func (g *Governor) SetKickNoProgressObserver(obs NoProgressObserver) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.noProgressObserver = obs
}

// RecordKickWithKey records a delivered kick together with the key its message
// carried (the prompt hash and the head SHA the scheduler knew) and the item
// refs it named. Callers that have no key keep using RecordKickForRepoAt; those
// kicks simply are not compared by the ledger.
func (g *Governor) RecordKickWithKey(agentName, repo string, key KickKey, refs []string, kickedAt time.Time) {
	g.recordKickKeyed(agentName, repo, "", kickedAt, kickKeyInfo{
		hasKey: key.PromptHash != "",
		key:    key,
		repo:   repo,
		refs:   append([]string(nil), refs...),
	})
}

// KickNoProgressSuppressed reports whether an identical kick (same prompt, same
// head) was parked for this agent, with a reason suitable for a skip log. A
// different prompt or head is not suppressed: that is the key changing, which
// is exactly how a parked agent resumes.
func (g *Governor) KickNoProgressSuppressed(agentName string, key KickKey) (string, bool) {
	if g == nil || key.PromptHash == "" {
		return "", false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	parked, ok := g.parkedKicks[agentName]
	if !ok {
		return "", false
	}
	if parked.key.PromptHash != key.PromptHash || parked.key.HeadSHA != key.HeadSHA {
		return "", false
	}
	return fmt.Sprintf("%s: %s repeated %d times for prompt %s head %s; parked until the prompt or head changes",
		noProgressBlockedKey, parked.outcome, parked.count, shortHash(key.PromptHash), shortHead(key.HeadSHA)), true
}

// NoProgressState reports the parked key for an agent, if any, for status and
// tests.
func (g *Governor) NoProgressState(agentName string) (NoProgressEscalation, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	parked, ok := g.parkedKicks[agentName]
	if !ok {
		return NoProgressEscalation{}, false
	}
	return NoProgressEscalation{
		Agent:      agentName,
		PromptHash: parked.key.PromptHash,
		HeadSHA:    parked.key.HeadSHA,
		Outcome:    parked.outcome,
		Count:      parked.count,
		Repo:       parked.repo,
		Refs:       append([]string(nil), parked.refs...),
		At:         parked.at,
	}, true
}

// observeNoProgressLocked feeds one turn-end outcome to the ledger and returns
// an escalation when this outcome crossed the threshold. Caller holds g.mu.
func (g *Governor) observeNoProgressLocked(agentName, kind string, kickAt, at time.Time) (NoProgressEscalation, bool) {
	if g.noProgress == nil {
		return NoProgressEscalation{}, false
	}
	pending, ok := g.pendingKickKeys[agentName]
	if !ok || pending.key.PromptHash == "" {
		return NoProgressEscalation{}, false
	}
	// The outcome must describe the kick whose key is pending. A late outcome
	// for an older turn must not be charged to a newer key.
	if !pending.kickAt.IsZero() && !kickAt.IsZero() && kickAt.Sub(pending.kickAt).Abs() > time.Second {
		return NoProgressEscalation{}, false
	}
	if kickoutcome.Progressing(kind) {
		delete(g.parkedKicks, agentName)
	}
	esc, fired := g.noProgress.Observe(agentName, kickoutcome.ProgressKey{Key: pending.key, Outcome: kind}, at)
	if !fired {
		return NoProgressEscalation{}, false
	}
	if g.parkedKicks == nil {
		g.parkedKicks = make(map[string]parkedNoProgress)
	}
	g.parkedKicks[agentName] = parkedNoProgress{
		key:     pending.key,
		outcome: kind,
		count:   esc.Count,
		repo:    pending.repo,
		refs:    append([]string(nil), pending.refs...),
		at:      at,
	}
	return NoProgressEscalation{
		Agent:      agentName,
		PromptHash: pending.key.PromptHash,
		HeadSHA:    pending.key.HeadSHA,
		Outcome:    kind,
		Count:      esc.Count,
		Repo:       pending.repo,
		Refs:       append([]string(nil), pending.refs...),
		At:         at,
	}, true
}

// noteKeyedKickLocked remembers a delivered kick's key and clears a park when
// the key has changed. Caller holds g.mu.
func (g *Governor) noteKeyedKickLocked(agentName string, info kickKeyInfo) {
	if !info.hasKey {
		return
	}
	if g.pendingKickKeys == nil {
		g.pendingKickKeys = make(map[string]pendingKickKey)
	}
	g.pendingKickKeys[agentName] = pendingKickKey{
		key:    info.key,
		repo:   info.repo,
		refs:   info.refs,
		kickAt: info.kickAt,
	}
	if parked, ok := g.parkedKicks[agentName]; ok {
		if parked.key != info.key {
			delete(g.parkedKicks, agentName)
		}
	}
}

// syncNoProgressLocked rebuilds the ledger when the config changes. Caller
// holds g.mu.
func (g *Governor) syncNoProgressLocked(cfg config.KickNoProgressConfig) {
	enabled, escalateAfter := cfg.Effective()
	if !enabled {
		g.noProgress = nil
		g.pendingKickKeys = make(map[string]pendingKickKey)
		g.parkedKicks = make(map[string]parkedNoProgress)
		return
	}
	if g.noProgress == nil || g.noProgress.EscalateAfter() != escalateAfter {
		g.noProgress = kickoutcome.NewLedger(escalateAfter, 0)
	}
}

func shortHash(hash string) string {
	const keep = 12
	if len(hash) <= keep {
		return hash
	}
	return hash[:keep]
}

func shortHead(head string) string {
	if head == "" {
		return "unknown"
	}
	return shortHash(head)
}
