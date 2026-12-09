package dashboard

import (
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/consolediag"
)

// Contributor console diagnostics transport, hub half
// (hivecommons/hive#22607, part of #22604). A relay that declares
// capConsoleDiagnosticsV1 and talks to a hub that advertises it sends:
//
//	console_sharing {state: enabled|disabled}     its consent for THIS hive
//	console_diag    {seq, relay_start, entries}   a bounded batch of records
//
// and the hub answers every console_diag with console_diag_ack {seq, through,
// retry}. "through" is the highest sequence number in the batch the store has
// accounted for (kept, deduplicated, refused over quota or rejected), so the
// relay drops those and replays the rest; "retry" asks it to keep the whole
// batch and send it again later.
//
// Identity comes from the authenticated connection only: the store is given
// the connection's GitHub login, session label and connection id, never a
// name from the frame. A record's task association is kept only when that task
// was assigned to this contributor identity by this hub (consoleTaskLedger);
// otherwise the record is stored without one, so a buffered line can never be
// attributed to somebody else's task, or to a task its relay did not hold.
//
// A relay that does not declare the capability is recorded as an unsupported
// client, so a read for it says so rather than looking merely empty. Ingest
// runs off the read loop, one batch per connection at a time: a slow disk
// costs the relay a retry, never a delayed heartbeat, progress or cancel.

// capConsoleDiagnosticsV1 negotiates the console diagnostics frames in both
// directions. Purely additive: a relay that never declares it sends nothing
// new, and a relay only sends the frames to a hub that advertises it.
const capConsoleDiagnosticsV1 = "console_diagnostics_v1"

const (
	consoleTaskLedgerTTL    = 48 * time.Hour
	consoleTaskLedgerPerID  = 256
	consoleTaskGensPerTask  = 16
	consoleRelayStartMaxLen = 128
)

// consoleTaskLedger remembers which task ids (and generations) this hub
// assigned to which contributor identity, long enough to cover a relay that
// replays a task's lines after reconnecting once the task is over.
type consoleTaskLedger struct {
	mu    sync.Mutex
	byID  map[string]map[string]*consoleTaskMark
	nowFn func() time.Time
}

type consoleTaskMark struct {
	at   time.Time
	gens []uint64
}

func (l *consoleTaskLedger) now() time.Time {
	if l.nowFn != nil {
		return l.nowFn()
	}
	return time.Now()
}

// note records that taskID (generation gen) was assigned to identity.
func (l *consoleTaskLedger) note(identity, taskID string, gen uint64) {
	identity, taskID = strings.TrimSpace(identity), strings.TrimSpace(taskID)
	if identity == "" || taskID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byID == nil {
		l.byID = make(map[string]map[string]*consoleTaskMark)
	}
	now := l.now()
	tasks := l.byID[identity]
	if tasks == nil {
		tasks = make(map[string]*consoleTaskMark)
		l.byID[identity] = tasks
	}
	m := tasks[taskID]
	if m == nil {
		m = &consoleTaskMark{}
		tasks[taskID] = m
	}
	m.at = now
	if gen > 0 {
		seen := false
		for _, g := range m.gens {
			if g == gen {
				seen = true
				break
			}
		}
		if !seen {
			m.gens = append(m.gens, gen)
			if len(m.gens) > consoleTaskGensPerTask {
				m.gens = m.gens[len(m.gens)-consoleTaskGensPerTask:]
			}
		}
	}
	l.pruneLocked(identity, now)
}

func (l *consoleTaskLedger) pruneLocked(identity string, now time.Time) {
	tasks := l.byID[identity]
	for id, m := range tasks {
		if now.Sub(m.at) > consoleTaskLedgerTTL {
			delete(tasks, id)
		}
	}
	for len(tasks) > consoleTaskLedgerPerID {
		var oldestID string
		var oldest time.Time
		for id, m := range tasks {
			if oldestID == "" || m.at.Before(oldest) {
				oldestID, oldest = id, m.at
			}
		}
		delete(tasks, oldestID)
	}
}

// owns reports whether taskID was assigned to identity, and whether gen is
// one of the generations it was assigned with.
func (l *consoleTaskLedger) owns(identity, taskID string, gen uint64) (task, generation bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := l.byID[strings.TrimSpace(identity)][strings.TrimSpace(taskID)]
	if m == nil || l.now().Sub(m.at) > consoleTaskLedgerTTL {
		return false, false
	}
	for _, g := range m.gens {
		if g == gen {
			return true, true
		}
	}
	return true, false
}

// noteConsoleTask is called wherever this hub hands a task to a contributor
// connection. Safe on a nil hub or connection.
func (h *ContributeWSHub) noteConsoleTask(c *ContributorConnection, taskID string, gen uint64) {
	if h == nil || c == nil {
		return
	}
	h.consoleTasks.note(identityOf(c), taskID, gen)
}

// consoleDiagStore returns the hub's console diagnostics store, or nil when
// this hive cannot keep them.
func (h *ContributeWSHub) consoleDiagStore() *consolediag.Store {
	if h == nil {
		return nil
	}
	if h.consoleStoreHook != nil {
		return h.consoleStoreHook()
	}
	if h.server == nil {
		return nil
	}
	store, err := h.server.ConsoleDiagnostics()
	if err != nil {
		return nil
	}
	return store
}

// consoleIdentity is the store identity bound to an authenticated connection.
func consoleIdentity(c *ContributorConnection) consolediag.Identity {
	return consolediag.Identity{
		Contributor: contributorUsername(c),
		Instance:    c.session,
		Session:     c.connID,
	}
}

func consoleDeclared(c *ContributorConnection) bool {
	return c != nil && c.capabilities != nil && c.capabilities.DeclaresCapability(capConsoleDiagnosticsV1)
}

// noteConsoleClient records, once the connection is authenticated, whether
// its relay can send console diagnostics at all. A relay that can reports its
// own sharing state with console_sharing.
func (h *ContributeWSHub) noteConsoleClient(c *ContributorConnection) {
	if c == nil || consoleDeclared(c) || contributorUsername(c) == "" {
		return
	}
	go h.setConsoleSharing(c, consolediag.SharingUnsupported)
}

// handleConsoleSharing records the relay's consent for this hive.
func (s *wsSession) handleConsoleSharing(msg WSMessage) {
	c := s.contributor
	if c == nil || !consoleDeclared(c) {
		return
	}
	go s.h.setConsoleSharing(c, consoleSharingState(msg.State))
}

// consoleSharingState reads a console_sharing state; anything but "enabled"
// is disabled.
func consoleSharingState(state string) string {
	if strings.EqualFold(strings.TrimSpace(state), consolediag.SharingEnabled) {
		return consolediag.SharingEnabled
	}
	return consolediag.SharingDisabled
}

// setConsoleSharing stores one connection's sharing state. It writes to disk,
// so callers on the read loop run it in a goroutine.
func (h *ContributeWSHub) setConsoleSharing(c *ContributorConnection, state string) {
	store := h.consoleDiagStore()
	if store == nil {
		return
	}
	id := consoleIdentity(c)
	if err := store.SetSharing(id.Contributor, id.Instance, state); err != nil {
		h.logger.Warn("[contribute-ws] console diagnostics: recording the sharing state failed", "username", id.Contributor, "state", state, "error", err)
	}
}

// handleConsoleDiag ingests one batch off the read loop and acknowledges it.
// A second batch while one is still being stored is answered with retry.
func (s *wsSession) handleConsoleDiag(msg WSMessage) {
	c := s.contributor
	if c == nil || !consoleDeclared(c) {
		return
	}
	if !c.consoleBusy.CompareAndSwap(false, true) {
		_ = c.send(WSMessage{Type: "console_diag_ack", Seq: msg.Seq, Retry: true})
		return
	}
	h := s.h
	go func() {
		defer c.consoleBusy.Store(false)
		ack := h.ingestConsoleBatch(c, msg)
		if err := c.send(ack); err != nil {
			h.logger.Debug("[contribute-ws] console diagnostics ack not delivered", "id", c.connID, "error", err)
		}
	}()
}

// ingestConsoleBatch binds msg's entries to c's identity, strips any task
// association c does not own, stores them and returns the ack.
func (h *ContributeWSHub) ingestConsoleBatch(c *ContributorConnection, msg WSMessage) WSMessage {
	ack := WSMessage{Type: "console_diag_ack", Seq: msg.Seq}
	store := h.consoleDiagStore()
	if store == nil {
		ack.Retry = true
		return ack
	}
	entries := msg.ConsoleEntries
	if len(entries) > consolediag.MaxBatchEntries {
		// Acknowledge only what is looked at; the rest is replayed.
		entries = entries[:consolediag.MaxBatchEntries]
	}
	relayStart := clipConsoleField(msg.RelayStart, consoleRelayStartMaxLen)
	identity := identityOf(c)
	var through uint64
	kept := make([]consolediag.Entry, 0, len(entries))
	for _, e := range entries {
		if e.Seq > through {
			through = e.Seq
		}
		// One frame is one relay start: an entry cannot name another.
		if relayStart != "" {
			e.RelayStart = relayStart
		}
		if e.Task != "" {
			gen := uint64(0)
			if e.Generation > 0 {
				gen = uint64(e.Generation)
			}
			ownsTask, ownsGen := h.consoleTasks.owns(identity, e.Task, gen)
			if !ownsTask {
				e.Task, e.Generation = "", 0
			} else if !ownsGen {
				e.Generation = 0
			}
		} else {
			e.Generation = 0
		}
		kept = append(kept, e)
	}
	res, err := store.Ingest(consoleIdentity(c), kept)
	if err != nil {
		h.logger.Warn("[contribute-ws] console diagnostics ingest failed", "username", contributorUsername(c), "error", err)
		ack.Retry = true
		return ack
	}
	if res.QuotaDrops > 0 || res.Rejected > 0 {
		h.logger.Info("[contribute-ws] console diagnostics batch partly refused",
			"username", contributorUsername(c),
			"accepted", res.Accepted, "duplicates", res.Duplicates,
			"quota_drops", res.QuotaDrops, "rejected", res.Rejected)
	}
	ack.Through = through
	return ack
}

func clipConsoleField(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[:n]
	}
	return s
}
