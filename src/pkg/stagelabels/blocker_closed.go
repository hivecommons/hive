package stagelabels

import "time"

// NoteBlockerClosed records when a blocker of key's issue closed
// (hivecommons/hive#26805). The latest time wins, so an old blocker named
// again never moves it back. Unlike UnblockedAt it is not the time of
// the lift: a worker's blocked report older than it is answered, a newer one
// is about something else.
func (s *Store) NoteBlockerClosed(key string, at time.Time) {
	if at.IsZero() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.items[key]
	if !at.After(r.BlockerClosedAt) {
		return
	}
	r.BlockerClosedAt = at
	if r.LastSeen.IsZero() {
		r.LastSeen = s.now()
	}
	s.items[key] = r
	s.dirty = true
}
