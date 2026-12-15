package stagelabels

import "time"

// ReworkRequeue is the contributor hub's budget for putting a stage-072 PR
// back in its author's fix queue after the fix-pr delivery was lost
// (hivecommons/hive#21890): the head it counts for, how many requeues that
// head has had, and when the last requeue (or fix completion) happened. It
// lives on the record so a hub restart continues the count for an unchanged
// head instead of granting a fresh budget (hivecommons/hive#24092); a new
// head starts over. The hub owns the policy; the store only keeps it.
type ReworkRequeue struct {
	Head  string    `json:"head,omitempty"`
	Count int       `json:"count,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

// SetReworkRequeue stores key's rework requeue budget; the zero value clears
// it. It reports whether the store holds a record for key: a budget with no
// record has nothing to belong to, and the hub only requeues recorded PRs.
func (s *Store) SetReworkRequeue(key string, rq ReworkRequeue) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return false
	}
	if cur := r.ReworkRequeue; cur.Head == rq.Head && cur.Count == rq.Count && cur.At.Equal(rq.At) {
		return true
	}
	r.ReworkRequeue = rq
	s.items[key] = r
	s.dirty = true
	return true
}
