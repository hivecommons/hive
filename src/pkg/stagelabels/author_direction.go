package stagelabels

import "time"

// AuthorDirection is the hub's record of a direction left for a PR's author
// while the PR is parked at 085-needs-decision (hivecommons/hive#24343).
//
// A review swarm that parks a PR with requires_human, or a person who records a
// /hive decision on it, leaves the author an instruction to change the head.
// The fix queue only carries stage-072 rework, and a person's or owner's PR has
// no contributor hive to carry a direction to (hivecommons/hive#15202), so
// before this record existed the instruction lived only in a PR comment: a
// relay that was offline when it was written came back to an empty queue and
// the row stayed parked with nobody assigned.
//
// Text is the instruction, Head the head it was written on, Actor the person or
// delegate who wrote it and At when it was recorded. Count and ClaimedAt bound
// the deliveries for one head the same way ReworkRequeue bounds a lost
// stage-072 delivery: a relay that already has the work is not handed it twice
// inside the interval, and once the budget is spent the row is left to the
// human path instead of looping. A new head is a new direction. The hub owns the
// policy; the store only keeps the record.
type AuthorDirection struct {
	Head      string    `json:"head,omitempty"`
	Text      string    `json:"text,omitempty"`
	Actor     string    `json:"actor,omitempty"`
	At        time.Time `json:"at,omitzero"`
	Count     int       `json:"count,omitempty"`
	ClaimedAt time.Time `json:"claimed_at,omitzero"`
}

// SetAuthorDirection stores key's author direction; the zero value clears it.
// It reports whether the store holds a record for key: a direction with no
// record has nothing to belong to.
func (s *Store) SetAuthorDirection(key string, d AuthorDirection) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return false
	}
	if cur := r.AuthorDirection; cur.Head == d.Head && cur.Text == d.Text && cur.Actor == d.Actor &&
		cur.At.Equal(d.At) && cur.Count == d.Count && cur.ClaimedAt.Equal(d.ClaimedAt) {
		return true
	}
	r.AuthorDirection = d
	s.items[key] = r
	s.dirty = true
	return true
}
