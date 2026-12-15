package dashboard

import (
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
)

// relayRejectSummaryWindow is how long repeated relay_rejected refusals of one
// contributor, session, reason, model and backend are folded into a single
// audit row (hivecommons/hive#24183).
var relayRejectSummaryWindow = time.Minute

// relayRejectKey names one kind of refusal from one relay. A refusal that
// differs in any field gets its own row.
type relayRejectKey struct {
	user    string
	session string
	reason  string
	model   string
	backend string
	effort  string
}

// relayRejectEntry is one key's refusals within the open window.
type relayRejectEntry struct {
	count int
	agent string
	timer *time.Timer
}

// relayRejectTracker rate-limits relay_rejected audit rows for refusals a
// relay cannot fix by retrying (model or effort not accepted). A relay that a
// supervisor restarts every second used to write a row per attempt and push
// every other entry out of the audit log; it now writes one row per window,
// carrying the count. The zero value is ready to use.
type relayRejectTracker struct {
	mu      sync.Mutex
	pending map[relayRejectKey]*relayRejectEntry
}

// relayRejection describes one refusal for recordRelayRejected.
type relayRejection struct {
	user    string
	agent   string
	session string
	reason  string
	model   string
	backend string
	effort  string
}

// recordRelayRejected counts a refusal. The first refusal of a key opens a
// window; one relay_rejected row with the count, model, backend and session is
// written when it closes.
func (h *ContributeWSHub) recordRelayRejected(r relayRejection) {
	if h == nil || r.user == "" {
		return
	}
	key := relayRejectKey{
		user:    r.user,
		session: sanitizeSessionLabel(r.session),
		reason:  r.reason,
		model:   auditRelayText(r.model),
		backend: auditRelayText(r.backend),
		effort:  auditRelayText(r.effort),
	}
	t := &h.relayRejects
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending == nil {
		t.pending = make(map[relayRejectKey]*relayRejectEntry)
	}
	if e, open := t.pending[key]; open {
		e.count++
		if r.agent != "" {
			e.agent = r.agent
		}
		return
	}
	window := relayRejectSummaryWindow
	e := &relayRejectEntry{count: 1, agent: r.agent}
	t.pending[key] = e
	e.timer = time.AfterFunc(window, func() {
		t.mu.Lock()
		done, ok := t.pending[key]
		if ok && done == e {
			delete(t.pending, key)
		}
		t.mu.Unlock()
		if ok && done == e {
			h.writeRelayRejected(key, e, window)
		}
	})
}

// flushRelayRejected writes every open window's row now; the hub calls it on
// Close so a shutdown does not drop the refusals it has counted.
func (h *ContributeWSHub) flushRelayRejected() {
	if h == nil {
		return
	}
	t := &h.relayRejects
	t.mu.Lock()
	pending := t.pending
	t.pending = nil
	for _, e := range pending {
		if e.timer != nil {
			e.timer.Stop()
		}
	}
	t.mu.Unlock()
	for key, e := range pending {
		h.writeRelayRejected(key, e, relayRejectSummaryWindow)
	}
}

// writeRelayRejected records one folded relay_rejected row.
func (h *ContributeWSHub) writeRelayRejected(key relayRejectKey, e *relayRejectEntry, window time.Duration) {
	kv := []any{
		"reason", key.reason,
		"model", orUnknown(key.model),
		"backend", orUnknown(key.backend),
		"session", orUnknown(key.session),
		"count", e.count,
		"window_seconds", int(window / time.Second),
	}
	if key.effort != "" {
		kv = append(kv, "effort", key.effort)
	}
	h.auditRelayAs(key.user, e.agent, agentaudit.AuditRelayRejected, nil, kv...)
}
