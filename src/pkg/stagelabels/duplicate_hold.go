package stagelabels

// DuplicateHold says the PR is held as a duplicate of the open PR Winner,
// which fixes the same Issue (0 when the hold did not name one).
//
// The merge queue's `merge-train:duplicate-of` reason is about one head and
// is replaced on the next push, so it cannot keep repairs away. This record
// outlives the head and lasts while the winner does
// (hivecommons/hive#29023).
type DuplicateHold struct {
	Winner int `json:"winner"`
	Issue  int `json:"issue,omitempty"`
}

// SetDuplicateHold stores h on key's record; the zero value clears it. A
// key with no record keeps none: the hold is only ever written for a PR the
// stage pass has seen.
func (s *Store) SetDuplicateHold(key string, h DuplicateHold) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return
	}
	if r.DuplicateHold != h {
		r.DuplicateHold = h
		s.items[key] = r
		s.dirty = true
	}
}

// DuplicateHeldBy returns the number of the PR repo#number is held as a
// duplicate of, or 0. A nil store reads as no hold.
func (s *Store) DuplicateHeldBy(repo string, number int) int {
	if s == nil || number <= 0 {
		return 0
	}
	rec, ok := s.Get(Key(repo, number))
	if !ok {
		return 0
	}
	return rec.DuplicateHold.Winner
}
