package dashboard

import (
	"sort"
	"time"
)

// SessionTurnGrace is how long a session still counts as mid-turn after its
// pane was last seen busy or showing a form. A person usually answers the
// end of a turn with their next Send within seconds; restarting in that gap
// would cut the turn they just started (#24513).
const SessionTurnGrace = 60 * time.Second

// sessionTurn is one session's current turn as the drain sees it.
type sessionTurn struct {
	// since is when the session was first seen mid-turn in this turn.
	since time.Time
	// lastBusy is the last time its pane was seen busy or showing a form.
	lastBusy time.Time
}

// sessionPaneMidTurn reports whether a capture of a session's pane shows its
// agent mid-turn: thinking or working (a spinner or the vendor's busy
// marker), or stopped at a question form or permission dialog waiting for the
// person. A pane at its idle input prompt is not mid-turn, however long the
// session has been open; neither is an empty capture.
func sessionPaneMidTurn(vendor, capture string) bool {
	lines := sessionPaneLines(capture)
	if len(lines) == 0 {
		return false
	}
	return sessionPaneBusy(sessionIdleHeuristicFor(vendor), lines) || sessionPaneShowsForm(capture)
}

// SessionTurnsInFlight returns, oldest first, when the current turn of each
// running Inception (spek) session that is mid-turn began, so a hub-instructed
// self-upgrade can wait for those turns instead of cutting them (#24513). It
// carries no session ids, names or pane content: the drain reports only the
// count and the ages to the hub.
//
// A turn's start is the first time this method saw it mid-turn: the drain
// polls once per heartbeat, so ages are approximate. A session whose pane
// returned to its prompt less than SessionTurnGrace ago still counts. It
// returns nil when sessions are disabled or none is mid-turn; a pane that
// cannot be read is not counted.
func (s *Server) SessionTurnsInFlight(now time.Time) []time.Time {
	rt, ok := s.sessionsRuntime()
	if !ok {
		s.sessionTurnsMu.Lock()
		s.sessionTurns = nil
		s.sessionTurnsMu.Unlock()
		return nil
	}
	st := s.sessionStoreOrNil()
	running := map[string]bool{}
	busy := map[string]bool{}
	for _, rec := range st.list() {
		if rec.Status != sessionStatusRunning {
			continue
		}
		running[rec.ID] = true
		text, err := rt.Capture(rec.ID, sessionIdleCaptureLines)
		if err == nil && sessionPaneMidTurn(rec.Vendor, text) {
			busy[rec.ID] = true
		}
	}

	s.sessionTurnsMu.Lock()
	defer s.sessionTurnsMu.Unlock()
	if s.sessionTurns == nil {
		s.sessionTurns = map[string]sessionTurn{}
	}
	var out []time.Time
	for id := range s.sessionTurns {
		if !running[id] {
			delete(s.sessionTurns, id)
		}
	}
	for id := range running {
		turn, seen := s.sessionTurns[id]
		switch {
		case busy[id]:
			if !seen {
				turn.since = now
			}
			turn.lastBusy = now
			s.sessionTurns[id] = turn
		case seen && now.Sub(turn.lastBusy) < SessionTurnGrace:
			// Back at the prompt only just now: still held.
		default:
			delete(s.sessionTurns, id)
			continue
		}
		out = append(out, turn.since)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}
