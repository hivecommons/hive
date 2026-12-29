package stagelabels

import "time"

// LentPushWorkflows says the fix for Head needs a change under
// .github/workflows/, reported At by a worker with a lent key. Note is that
// worker's sentence, possibly "".
type LentPushWorkflows struct {
	Head string    `json:"head"`
	Note string    `json:"note,omitempty"`
	At   time.Time `json:"at"`
}

// SetLentPushWorkflows stores v on key's record
// (hivecommons/hive#28151). It reports whether the store holds a record for
// key.
func (s *Store) SetLentPushWorkflows(key string, v LentPushWorkflows) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return false
	}
	r.LentPushWorkflows = v
	s.items[key] = r
	s.dirty = true
	return true
}

// SetLentPushRefusedHead stores the head at which a lent push for key's
// rework was refused (hivecommons/hive#25022); "" clears it. It reports
// whether the store holds a record for key.
func (s *Store) SetLentPushRefusedHead(key, head string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return false
	}
	if r.LentPushRefusedHead == head {
		return true
	}
	r.LentPushRefusedHead = head
	s.items[key] = r
	s.dirty = true
	return true
}
