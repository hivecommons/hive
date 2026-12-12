package kickoutcome

// No-progress ledger (hivecommons/hive#22337).
//
// A kick that ends with nothing visible looks identical to one that is still
// working until it is compared with the kicks before it. The governor already
// backs off a continuous re-kick to a cap (governor.continuousBackoffCap), but
// nothing noticed that the SAME prompt against the SAME head was producing the
// SAME no-op outcome over and over: the agent was re-kicked at the cap forever.
//
// The Ledger keeps a bounded, per-agent ring of the last few
// (prompt hash, head SHA, outcome kind) observations. When the trailing run of
// one key reaches EscalateAfter, Observe reports the escalation ONCE for that
// run; the caller parks the agent's item and stops kicking that key. Any key
// change (a new prompt or a new head) or a progressing outcome resets the run,
// and a later run on the same key can escalate again.
//
// The ring is deliberately in-memory: it is a de-duplicator for a live kick
// loop, not a durable ledger. A hive restart forgets it, and the worst that
// costs is one extra escalation for a loop that resumes after the roll.

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// Bounds for the no-progress ledger.
const (
	// DefaultEscalateAfter is how many identical non-progressing outcomes one
	// key may produce before the caller parks the item: three strikes.
	DefaultEscalateAfter = 3
	// DefaultRingCapacity bounds the observations kept per agent. It must be
	// at least DefaultEscalateAfter so a full run is always visible.
	DefaultRingCapacity = 8
	// MaxLedgerAgents bounds the agents the ledger tracks, mirroring
	// MaxAgents for the outcome store.
	MaxLedgerAgents = 256
	// promptHashBytes is how much of the SHA-256 digest the prompt hash keeps.
	promptHashBytes = 16
)

// canaryHeaderEnd closes the harness canary preamble the scheduler prepends to
// a kick (pkg/ioscan.CanaryPreamble). The token inside it is random per kick,
// so hashing the delivered text as-is would make every kick a new key and the
// ledger would never see a repeat. The preamble is harness chrome, not the
// instruction, and is dropped before hashing.
const canaryHeaderEnd = "=== END HIVE HARNESS HEADER ==="

// canaryHeaderPrefix opens the preamble (pkg/ioscan.CanaryPreamblePrefix).
const canaryHeaderPrefix = "=== HIVE HARNESS HEADER"

// Key is the input half of a kick's progress key: the instruction the agent
// received and the head it was pointed at. An empty HeadSHA means the hive did
// not know the head (an issue-scoped kick has none); that is a real value, not
// a wildcard, so two kicks with unknown heads still compare equal.
type Key struct {
	PromptHash string `json:"prompt_hash"`
	HeadSHA    string `json:"head_sha,omitempty"`
}

// ProgressKey is a Key plus the outcome it produced.
type ProgressKey struct {
	Key
	Outcome string `json:"outcome"`
}

// Entry is one observation in an agent's ring.
type Entry struct {
	ProgressKey
	At time.Time `json:"at"`
}

// Escalation reports that one key produced EscalateAfter identical
// non-progressing outcomes in a row. It is emitted once per run.
type Escalation struct {
	Agent string
	ProgressKey
	Count int
	At    time.Time
}

// NonProgressing reports whether an outcome kind is a no-op shape the ledger
// may escalate. The vocabulary spans both the governor's classified turn ends
// (question, no-op) and this package's derived kinds
// (ended_no_visible_action), because a caller may observe either.
//
// "ended" and "stand-down" are deliberately NOT here: "ended" only says no
// no-op signature was recognised (the turn may have produced work), and a
// stand-down is a deliberate policy refusal the governor already records as
// blocked rather than retries.
func NonProgressing(kind string) bool {
	switch kind {
	case KindEndedNoVisibleAction:
		return true
	case "question", "no-op":
		return true
	}
	return false
}

// Progressing reports an outcome that is visible work: a pull request, a
// push, a review, another relay write (a filed issue, a close, a claim, a comment, a
// review request, a pull request edit, a label) or a recorded bead. It resets
// a run. Every other kind (governor "ended" and "stand-down", a refusal) is
// neutral: it neither extends nor clears a run, because it says nothing
// either way.
func Progressing(kind string) bool {
	switch kind {
	case KindOpenedPR, KindPushedCommit, KindReviewed, KindFiledIssue, KindClosed, KindClaimed, KindCommented,
		KindRequestedReview, KindEditedPR, KindLabelled, KindRecordedBeads:
		return true
	}
	return false
}

// PromptHash hashes the instruction a kick carried. The canary preamble is
// stripped first (see canaryHeaderEnd), and surrounding whitespace is ignored.
func PromptHash(message string) string {
	message = stripCanaryPreamble(message)
	sum := sha256.Sum256([]byte(strings.TrimSpace(message)))
	return hex.EncodeToString(sum[:promptHashBytes])
}

func stripCanaryPreamble(message string) string {
	if !strings.HasPrefix(strings.TrimSpace(message), canaryHeaderPrefix) {
		return message
	}
	i := strings.Index(message, canaryHeaderEnd)
	if i < 0 {
		return message
	}
	return message[i+len(canaryHeaderEnd):]
}

// Ledger is the bounded per-agent no-progress ledger. The zero value is not
// usable; construct one with NewLedger. It is safe for its owner to use under
// a single lock (the governor already holds one); it takes no lock itself.
type Ledger struct {
	escalateAfter int
	capacity      int
	rings         map[string][]Entry
	escalated     map[string]ProgressKey
}

// NewLedger returns a ledger that escalates after escalateAfter consecutive
// identical non-progressing outcomes and keeps ringCapacity observations per
// agent. Non-positive values fall back to the defaults.
func NewLedger(escalateAfter, ringCapacity int) *Ledger {
	if escalateAfter <= 0 {
		escalateAfter = DefaultEscalateAfter
	}
	if ringCapacity < escalateAfter {
		ringCapacity = DefaultRingCapacity
		if ringCapacity < escalateAfter {
			ringCapacity = escalateAfter
		}
	}
	return &Ledger{
		escalateAfter: escalateAfter,
		capacity:      ringCapacity,
		rings:         make(map[string][]Entry),
		escalated:     make(map[string]ProgressKey),
	}
}

// EscalateAfter is the threshold the ledger was built with.
func (l *Ledger) EscalateAfter() int {
	if l == nil {
		return 0
	}
	return l.escalateAfter
}

// Capacity is the per-agent ring bound the ledger was built with.
func (l *Ledger) Capacity() int {
	if l == nil {
		return 0
	}
	return l.capacity
}

// Observe records one outcome for agent and reports an escalation when the
// trailing run of key reaches the threshold. A progressing outcome clears the
// agent's ring and any parked escalation.
func (l *Ledger) Observe(agent string, key ProgressKey, at time.Time) (Escalation, bool) {
	if l == nil || agent == "" {
		return Escalation{}, false
	}
	if !NonProgressing(key.Outcome) {
		if Progressing(key.Outcome) {
			delete(l.rings, agent)
			delete(l.escalated, agent)
		}
		return Escalation{}, false
	}
	if _, ok := l.rings[agent]; !ok && len(l.rings) >= MaxLedgerAgents {
		l.evictOneAgent()
	}
	ring := append(l.rings[agent], Entry{ProgressKey: key, At: at})
	if len(ring) > l.capacity {
		ring = ring[len(ring)-l.capacity:]
	}
	l.rings[agent] = ring

	// A new key starts a new run: an escalation recorded for the previous key
	// no longer applies.
	if prev, ok := l.escalated[agent]; ok && prev != key {
		delete(l.escalated, agent)
	}
	run := trailingRun(ring)
	if run < l.escalateAfter {
		return Escalation{}, false
	}
	if prev, ok := l.escalated[agent]; ok && prev == key {
		return Escalation{}, false
	}
	l.escalated[agent] = key
	return Escalation{Agent: agent, ProgressKey: key, Count: run, At: at}, true
}

// Parked reports whether key's run has already escalated for agent. The caller
// uses it to refuse re-kicking the same key.
func (l *Ledger) Parked(agent string, key Key) bool {
	if l == nil {
		return false
	}
	prev, ok := l.escalated[agent]
	return ok && prev.Key == key
}

// Reset forgets everything about agent. A key change and a progressing
// outcome both call it.
func (l *Ledger) Reset(agent string) {
	if l == nil {
		return
	}
	delete(l.rings, agent)
	delete(l.escalated, agent)
}

// RingLen is how many observations agent's ring currently holds.
func (l *Ledger) RingLen(agent string) int {
	if l == nil {
		return 0
	}
	return len(l.rings[agent])
}

// trailingRun counts the entries at the end of ring that share the last key.
func trailingRun(ring []Entry) int {
	if len(ring) == 0 {
		return 0
	}
	last := ring[len(ring)-1]
	n := 0
	for i := len(ring) - 1; i >= 0; i-- {
		if ring[i].ProgressKey != last.ProgressKey {
			break
		}
		n++
	}
	return n
}

// evictOneAgent drops an arbitrary agent when the ledger is at its agent cap.
// The map is unordered, so this is deliberately not LRU: the bound is what
// matters, and a dropped ring can only cost one delayed escalation.
func (l *Ledger) evictOneAgent() {
	for a := range l.rings {
		delete(l.rings, a)
		delete(l.escalated, a)
		return
	}
}
