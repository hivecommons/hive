package stagelabels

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
