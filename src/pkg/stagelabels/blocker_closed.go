package stagelabels

import "time"

// NoteBlockerClosed records when a block on key's issue was answered: a blocker
// closed (hivecommons/hive#26805), a date passed or the hive took a step. The
// latest time wins, so an old blocker named again never moves it back. A
// worker's blocked report older than it is answered, a newer one is about
// something else. For a closed blocker it is the closing time, not the lift's.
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
